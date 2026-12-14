// Command tolkovo is the single server binary.
//
//	tolkovo serve [--role=all|api|realtime|worker]
//	tolkovo migrate up|down|reset|version
//	tolkovo keygen
//	tolkovo healthcheck
//	tolkovo version
package main

import (
	"context"
	"crypto/rand"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
	"github.com/riverqueue/river"
	"golang.org/x/sync/errgroup"

	"github.com/tolkovo/tolkovo/apps/server/internal/ai"
	"github.com/tolkovo/tolkovo/apps/server/internal/api"
	"github.com/tolkovo/tolkovo/apps/server/internal/auth"
	"github.com/tolkovo/tolkovo/apps/server/internal/channels"
	"github.com/tolkovo/tolkovo/apps/server/internal/channels/telegram"
	"github.com/tolkovo/tolkovo/apps/server/internal/conversations"
	"github.com/tolkovo/tolkovo/apps/server/internal/ingest"
	"github.com/tolkovo/tolkovo/apps/server/internal/integrations"
	"github.com/tolkovo/tolkovo/apps/server/internal/integrations/github"
	"github.com/tolkovo/tolkovo/apps/server/internal/notifications"
	"github.com/tolkovo/tolkovo/apps/server/internal/platform/clamav"
	"github.com/tolkovo/tolkovo/apps/server/internal/platform/config"
	"github.com/tolkovo/tolkovo/apps/server/internal/platform/crypto"
	"github.com/tolkovo/tolkovo/apps/server/internal/platform/db"
	"github.com/tolkovo/tolkovo/apps/server/internal/platform/httpx"
	"github.com/tolkovo/tolkovo/apps/server/internal/platform/jobs"
	"github.com/tolkovo/tolkovo/apps/server/internal/platform/logging"
	"github.com/tolkovo/tolkovo/apps/server/internal/platform/mail"
	"github.com/tolkovo/tolkovo/apps/server/internal/platform/migrate"
	"github.com/tolkovo/tolkovo/apps/server/internal/platform/outbox"
	"github.com/tolkovo/tolkovo/apps/server/internal/platform/rdb"
	"github.com/tolkovo/tolkovo/apps/server/internal/platform/storage"
	"github.com/tolkovo/tolkovo/apps/server/internal/realtime"
	"github.com/tolkovo/tolkovo/apps/server/internal/routing"
	"github.com/tolkovo/tolkovo/apps/server/internal/tasks"
	"github.com/tolkovo/tolkovo/apps/server/internal/tenancy"
	"github.com/tolkovo/tolkovo/apps/server/internal/widget"
)

// version is set at build time: -ldflags "-X main.version=v0.1.0".
var version = "dev"

const usage = `usage:
  tolkovo serve [--role=all|api|realtime|worker]
  tolkovo migrate up|down|reset|version
  tolkovo keygen
  tolkovo healthcheck
  tolkovo version`

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Args[1:], os.Stdout, os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, "tolkovo:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		return errors.New(usage)
	}
	switch args[0] {
	case "version":
		_, err := fmt.Fprintln(stdout, version)
		return err
	case "serve":
		return serve(ctx, args[1:], stderr)
	case "migrate":
		return runMigrate(ctx, args[1:], stdout)
	case "healthcheck":
		return healthcheck(ctx, os.Getenv(config.Prefix+"HTTP_ADDR"))
	case "keygen":
		// A new TOLKOVO_MASTER_KEY (docs/02 §13.3). Printed only to stdout,
		// never logged.
		key, err := crypto.GenerateKey()
		if err != nil {
			return err
		}
		_, err = fmt.Fprintln(stdout, key)
		return err
	default:
		return fmt.Errorf("unknown command %q\n%s", args[0], usage)
	}
}

// healthcheck asks the server in this container for /healthz: the image has
// no shell or curl, so Docker's HEALTHCHECK runs the binary itself. addr is
// TOLKOVO_HTTP_ADDR; only its port is used.
func healthcheck(ctx context.Context, addr string) error {
	if addr == "" {
		addr = ":8080"
	}
	i := strings.LastIndex(addr, ":")
	port, err := strconv.Atoi(addr[i+1:])
	if i < 0 || err != nil || port < 1 || port > 65535 {
		return fmt.Errorf("%sHTTP_ADDR has no port: %q", config.Prefix, addr)
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, fmt.Sprintf("http://127.0.0.1:%d/healthz", port), nil) //nolint:gosec // G704: fixed loopback host, numeric port
	if err != nil {
		return err
	}
	resp, err := http.DefaultClient.Do(req) //nolint:gosec // G704: see above
	if err != nil {
		return err
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("healthz: %s", resp.Status)
	}
	return nil
}

func serve(ctx context.Context, args []string, stderr io.Writer) error {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	fs.SetOutput(stderr)
	role := fs.String("role", "all", "process role: all, api, realtime or worker")
	if err := fs.Parse(args); err != nil {
		return err
	}
	var runREST, runRealtime, runWorker bool
	switch *role {
	case "all":
		runREST, runRealtime, runWorker = true, true, true
	case "api":
		runREST = true
	case "realtime":
		runRealtime = true
	case "worker":
		runWorker = true
	default:
		return fmt.Errorf("unknown role %q", *role)
	}

	cfg, err := config.Load()
	if err != nil {
		return err
	}
	if runWorker && cfg.SystemDatabaseURL == "" {
		return fmt.Errorf("%sSYSTEM_DATABASE_URL is required for role %q", config.Prefix, *role)
	}
	log := logging.New(stderr, cfg.LogLevel, cfg.LogFormat)

	store, closeStore, err := openStorage(cfg, log)
	if err != nil {
		return err
	}
	defer closeStore()

	pool, err := db.Open(ctx, cfg.DatabaseURL.Reveal())
	if err != nil {
		return err
	}
	defer pool.Close()

	// Every role needs Redis: sessions (api, realtime), fan-out (realtime,
	// and the worker's relay publishes to it).
	redisClient, err := rdb.Open(ctx, cfg.RedisURL.Reveal())
	if err != nil {
		return err
	}
	defer func() { _ = redisClient.Close() }()

	g, gctx := errgroup.WithContext(ctx)
	if runWorker {
		sys, err := db.Open(ctx, cfg.SystemDatabaseURL.Reveal())
		if err != nil {
			return fmt.Errorf("system database: %w", err)
		}
		defer sys.Close()
		if err := startWorker(gctx, g, cfg, log, pool, sys, redisClient, store, realtime.NewPublisher(redisClient, "")); err != nil {
			return err
		}
	}
	if runREST || runRealtime {
		deps, err := apiDeps(ctx, cfg, log, pool, redisClient, store)
		if err != nil {
			return err
		}
		var gw *realtime.Gateway
		if runRealtime {
			gw = realtime.New(pool, redisClient, log, realtime.Options{
				TrustedOrigins: deps.TrustedOrigins,
				OnReplyTyping:  deps.Channels.ReplyTyping,
				// Open panels are operator presence for the router (Q-02).
				OnPresence: deps.Routing.Seen,
			})
			g.Go(func() error { return gw.Run(gctx) })
			deps.Realtime = gw
			deps.RealtimeOnly = !runREST
		}
		if !runREST {
			deps.Files = nil
		}
		startHTTP(gctx, g, cfg, log, deps, gw, *role)
	}
	log.Info("started", "role", *role, "version", version, "env", cfg.Env)

	err = g.Wait()
	if err != nil {
		return err
	}
	log.Info("stopped")
	return nil
}

// startWorker runs River workers, the outbox relay and the channel
// receivers until ctx is done. The relay publishes events to the realtime
// fan-out (ADR-0005).
func startWorker(
	ctx context.Context, g *errgroup.Group, cfg config.Config, log *slog.Logger, pool, sys *db.DB,
	redisClient *redis.Client, store storage.Storage, pub outbox.Publisher,
) error {
	relay := outbox.NewRelay(sys.Pool(), pub, log)
	if err := relay.CheckRole(ctx); err != nil {
		return err
	}

	// Personal Telegram accounts and bots without a webhook (T-02), replies
	// to every channel (T-03).
	convs, router, err := conversationsService(cfg, log, pool, store)
	if err != nil {
		return err
	}
	chans, err := channelsService(cfg, log, pool, redisClient, convs, store)
	if err != nil {
		return err
	}

	// Reports from company apps become conversations; unfinished ones and
	// files past their retention are removed (AP-03).
	reportOpts := ingest.Options{Files: store, Keys: chans, Redis: redisClient, Inbox: convs, Log: log}
	if cfg.ClamAVAddr != "" {
		reportOpts.Scanner = clamav.New(cfg.ClamAVAddr, 0)
	} else {
		log.Info("TOLKOVO_CLAMAV_ADDR is not set: files of app reports are checked by type only")
	}
	reports := ingest.New(pool, reportOpts)
	// Issues confirmed in the panel are created on GitHub (GH-02).
	sealer, err := newSealer(cfg)
	if err != nil {
		return err
	}
	integ := integrations.New(pool, integrationsOptions(cfg, sealer, convs, nil, nil, log))
	// A conversation waits for the fix on issues and tasks (ADR-0015).
	convs.AddFixWaiter(conversations.FixSourceIssues, integ.HasOpenIssue)
	worktasks := tasks.New(pool, tasks.Options{Conversations: convs, Files: store, Log: log})
	convs.AddFixWaiter(conversations.FixSourceTasks, worktasks.HasOpenTask)
	// The AI bot answers customers here (ADR-0018): its turns run in this
	// role, and its replies, like messages the receivers store, are queued
	// for their channels.
	inserter, err := jobs.New(pool.Pool(), jobs.Options{Log: log})
	if err != nil {
		return fmt.Errorf("jobs: %w", err)
	}
	chans.SetJobs(inserter)
	convs.SetDeliverer(chans)
	aiSvc := ai.New(pool, aiOptions(cfg, sealer))
	aiSvc.SetJobs(inserter)
	convs.SetBot(aiSvc)

	workers := river.NewWorkers()
	river.AddWorker(workers, outbox.NewPruneWorker(sys.Pool(), cfg.OutboxRetention))
	river.AddWorker(workers, channels.NewPruneLoginsWorker(sys.Pool()))
	river.AddWorker(workers, widget.NewPruneSessionsWorker(sys.Pool()))
	// Masked texts of AI calls are kept 30 days (AI-01).
	river.AddWorker(workers, ai.NewClearTextsWorker(sys.Pool()))
	aiSvc.AddBotWorker(workers, convs, worktasks)
	// Visitors' files no message took are deleted (W-02).
	widget.New(pool, widget.Options{Inbox: convs, Files: store, Log: log}).AddWorkers(workers, sys.Pool())
	// Files of tasks no task holds are deleted.
	worktasks.AddWorkers(workers, sys.Pool())
	// Assignees hear of tasks due soon or overdue (ADR-0023): in the panel,
	// and in Telegram through the notifications bot. Its own service: the
	// tasks the bot creates here notify nobody in Telegram, as before.
	dueOpts := tasks.Options{Log: log}
	if sealer != nil {
		dueNotifs := notifications.New(pool, nil)
		dueNotifs.SetTelegram(notifications.TelegramOptions{Sealer: sealer, Jobs: inserter, Log: log})
		dueOpts.Notifier = dueNotifs
	}
	tasks.New(pool, dueOpts).AddDueWorker(workers, sys.Pool())
	chans.AddWorkers(workers)
	reports.AddWorkers(workers, sys.Pool())
	integ.AddWorkers(workers)
	// Messages about tasks go to members' Telegram through the workspace's
	// notifications bot (TK-02).
	if err := addTelegramWorkers(workers, cfg, pool, sealer, log); err != nil {
		return err
	}
	// The queue is distributed among operators (Q-01).
	router.AddWorkers(workers, convs)
	periodic := []*river.PeriodicJob{
		outbox.PrunePeriodic(), channels.PruneLoginsPeriodic(), ingest.CleanupPeriodic(), widget.PruneSessionsPeriodic(),
		widget.CleanupUploadsPeriodic(), ai.ClearTextsPeriodic(), tasks.CleanupFilesPeriodic(),
		tasks.DueNoticesPeriodic(),
	}
	if err := addMailWorkers(workers, cfg, pool, redisClient, log); err != nil {
		return err
	}
	client, err := jobs.New(pool.Pool(), jobs.Options{
		Log:         log,
		Workers:     workers,
		Periodic:    periodic,
		StopTimeout: cfg.ShutdownTimeout,
	})
	if err != nil {
		return fmt.Errorf("jobs: %w", err)
	}
	// River stops on its own when its start context is cancelled; Stop
	// below waits for running jobs, bounded by SoftStopTimeout.
	if err := client.Start(ctx); err != nil {
		return fmt.Errorf("start jobs: %w", err)
	}
	g.Go(func() error { return relay.Run(ctx) })
	g.Go(func() error {
		return chans.RunReceivers(ctx, channels.ReceiverOptions{System: sys.Pool(), Redis: redisClient})
	})
	g.Go(func() error {
		<-ctx.Done()
		stopCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cfg.ShutdownTimeout+5*time.Second)
		defer cancel()
		if err := client.Stop(stopCtx); err != nil {
			return fmt.Errorf("stop jobs: %w", err)
		}
		return nil
	})
	return nil
}

// addTelegramWorkers registers the job that sends messages about tasks
// through the notifications bots. Without TOLKOVO_MASTER_KEY no bot can be
// stored, so there is nothing to send.
func addTelegramWorkers(workers *river.Workers, cfg config.Config, pool *db.DB, sealer *crypto.Sealer, log *slog.Logger) error {
	if sealer == nil {
		return nil
	}
	svc := notifications.New(pool, nil)
	svc.SetTelegram(notifications.TelegramOptions{Sealer: sealer, Bots: telegram.NewBotAPI(cfg.Telegram.BotAPIURL, nil), Log: log})
	tenants := tenancy.New(pool)
	router := routing.New(pool, nil)
	return notifications.AddTelegramWorkers(workers, notifications.TelegramWorkerOptions{
		Service: svc, Tasks: tasks.New(pool, tasks.Options{Log: log}), PanelURL: cfg.PanelBaseURL(),
		Conversations: conversations.New(pool, nil),
		// An open panel tells its member itself: Telegram only while it is closed.
		Panels: func(ctx context.Context, workspaceID uuid.UUID) (map[uuid.UUID]bool, error) {
			presences, err := router.Presences(ctx, workspaceID)
			open := make(map[uuid.UUID]bool, len(presences))
			for id, p := range presences {
				open[id] = p != routing.PresenceOffline
			}
			return open, err
		},
		Locale: func(ctx context.Context, workspaceID, userID uuid.UUID) (string, error) {
			m, err := tenants.Membership(ctx, workspaceID, userID)
			return m.User.Locale, err
		},
	})
}

// addMailWorkers registers the auth emails (invitations, password reset,
// email confirmation) and the emails about missed messages when outgoing
// email is configured. Without it the api queues no email jobs.
func addMailWorkers(workers *river.Workers, cfg config.Config, pool *db.DB, redisClient *redis.Client, log *slog.Logger) error {
	if !cfg.MailEnabled() {
		log.Warn("TOLKOVO_SMTP_HOST is not set: no email is sent; invitation links are shown to admins, password reset is off")
		return nil
	}
	sender, err := mail.NewSMTP(mail.SMTPOptions{
		Host: cfg.SMTP.Host, Port: cfg.SMTP.Port, Username: cfg.SMTP.User, Password: cfg.SMTP.Password.Reveal(),
		From: cfg.SMTP.From, TLS: cfg.SMTP.TLS, Timeout: cfg.SMTP.Timeout,
	})
	if err != nil {
		return err
	}
	tenants := tenancy.New(pool)
	if err := auth.AddMailWorkers(workers, auth.MailOptions{
		Tenancy: tenants, Redis: redisClient, Sender: sender, PanelURL: cfg.PanelBaseURL(),
	}); err != nil {
		return err
	}
	// The worker reads conversations only, it never signs file links.
	return notifications.AddWorkers(workers, notifications.WorkerOptions{
		Service: notifications.New(pool, nil), Tenancy: tenants, Conversations: conversations.New(pool, nil),
		Sender: sender, PanelURL: cfg.PanelBaseURL(),
	})
}

// apiDeps wires the modules the HTTP layer needs.
func apiDeps(
	ctx context.Context, cfg config.Config, log *slog.Logger, pool *db.DB, redisClient *redis.Client, store storage.Storage,
) (api.Deps, error) {
	tenants := tenancy.New(pool)
	// Insert-only: the api queues email jobs, the worker role sends them.
	inserter, err := jobs.New(pool.Pool(), jobs.Options{Log: log})
	if err != nil {
		return api.Deps{}, fmt.Errorf("jobs: %w", err)
	}
	authSvc, err := auth.New(ctx, tenants, redisClient, auth.Options{
		SessionIdleTimeout: cfg.SessionIdleTimeout,
		SessionMaxAge:      cfg.SessionMaxAge,
		HashConcurrency:    runtime.GOMAXPROCS(0),
		Jobs:               inserter,
		MailEnabled:        cfg.MailEnabled(),
		PanelURL:           cfg.PanelBaseURL(),
		Registration:       cfg.RegistrationMode(),
	})
	if err != nil {
		return api.Deps{}, err
	}
	// The api queues the emails about missed messages only when the worker
	// can send them.
	var mailJobs *jobs.Client
	if cfg.MailEnabled() {
		mailJobs = inserter
	}
	notifs := notifications.New(pool, mailJobs)
	convs := conversations.New(pool, store)
	convs.SetNotifier(notifs)
	// The router's job runs in the worker (Q-01).
	router := routing.New(pool, inserter)
	convs.SetRouter(router)
	sealer, err := newSealer(cfg)
	if err != nil {
		return api.Deps{}, err
	}
	chans, err := channelsService(cfg, log, pool, redisClient, convs, store)
	if err != nil {
		return api.Deps{}, err
	}
	// Replies are queued here and sent by the worker (T-03).
	chans.SetJobs(inserter)
	convs.SetDeliverer(chans)
	// Visitors' files are checked when a message takes them (W-02).
	widgetOpts := widget.Options{Channels: chans, Inbox: convs, Presence: router, Redis: redisClient, Files: store, Log: log}
	if cfg.ClamAVAddr != "" {
		widgetOpts.Scanner = clamav.New(cfg.ClamAVAddr, 0)
	}
	aiSvc := ai.New(pool, aiOptions(cfg, sealer))
	// New conversations of channels the AI bot is on go to it, and customer
	// messages queue its turns for the worker (ADR-0018).
	aiSvc.SetJobs(inserter)
	convs.SetBot(aiSvc)
	integ := integrations.New(pool, integrationsOptions(cfg, sealer, convs, inserter, aiSvc, log))
	// Task drafts come from the workspace's model too (ADR-0015).
	// Files of tasks are checked by type, and by ClamAV when it is set.
	taskOpts := tasks.Options{Conversations: convs, Drafter: aiSvc, Files: store, Log: log}
	if cfg.ClamAVAddr != "" {
		taskOpts.Scanner = clamav.New(cfg.ClamAVAddr, 0)
	}
	tasksSvc := tasks.New(pool, taskOpts)
	// Messages about tasks are queued here and sent to Telegram by the worker (TK-02).
	notifs.SetTelegram(notifications.TelegramOptions{
		Sealer: sealer, Bots: telegram.NewBotAPI(cfg.Telegram.BotAPIURL, nil), Channels: chans, Jobs: inserter, Log: log,
	})
	tasksSvc.SetNotifier(notifs)
	// A member whose role changes or who leaves hands over their
	// conversations, tasks and Telegram link in the same transaction (ADR-0020).
	tenants.AddMemberHook(api.MemberHandOver(convs, tasksSvc, notifs))
	// A conversation waits for the fix on issues and tasks (ADR-0015).
	convs.AddFixWaiter(conversations.FixSourceIssues, integ.HasOpenIssue)
	convs.AddFixWaiter(conversations.FixSourceTasks, tasksSvc.HasOpenTask)
	deps := api.Deps{
		Log: log, DB: pool, Version: version,
		Redis:         pingFunc(func(ctx context.Context) error { return redisClient.Ping(ctx).Err() }),
		Tenancy:       tenants,
		Auth:          authSvc,
		Conversations: convs,
		Notifications: notifs,
		Channels:      chans,
		// Reports from company apps (AP-02): keys come from the channels
		// module; complete queues ingest.process for the worker (AP-03); the
		// app user reads replies and writes back through convs (AP-06).
		// Issues are recorded here and created on GitHub by the worker (GH-02).
		Ingest: ingest.New(pool, ingest.Options{Files: store, Keys: chans, Redis: redisClient, Jobs: inserter, Inbox: convs}),
		// Issue drafts come from the workspace's model when AI is on (AI-02).
		Integrations: integ,
		// Visitors of chat widgets write through the channels module and
		// read their chat from convs (W-01).
		Widget:        widget.New(pool, widgetOpts),
		Routing:       router,
		AI:            aiSvc, // the workspace's model, key and budget (AI-01)
		Tasks:         tasksSvc,
		SecureCookies: cfg.SecureCookies(),
		SessionMaxAge: cfg.SessionMaxAge,
		// The public URL is where browsers reach the api, also behind a
		// proxy that rewrites Host, so its origin is always trusted.
		TrustedOrigins: append(cfg.PublicOrigins(), cfg.TrustedOrigins...),
		TrustedProxies: cfg.TrustedProxyPrefixes(),
	}
	// Only the fs driver needs the api to carry file bytes; s3 clients go
	// straight to the bucket.
	if fsStore, ok := store.(*storage.FS); ok {
		deps.Files = fsStore
	}
	if cfg.PanelDir != "" {
		panel := os.DirFS(cfg.PanelDir)
		if err := api.CheckPanel(panel); err != nil {
			return api.Deps{}, fmt.Errorf("%sPANEL_DIR has no built panel: %w", config.Prefix, err)
		}
		deps.Panel = panel
	}
	return deps, nil
}

// conversationsService is the conversations module of the worker: it
// stores received messages and the delivery of replies, queues the router
// for new conversations (Q-01) and, when email is configured, the
// reminders about them (I-05).
func conversationsService(
	cfg config.Config, log *slog.Logger, pool *db.DB, store storage.Storage,
) (*conversations.Service, *routing.Service, error) {
	convs := conversations.New(pool, store)
	inserter, err := jobs.New(pool.Pool(), jobs.Options{Log: log})
	if err != nil {
		return nil, nil, fmt.Errorf("jobs: %w", err)
	}
	var mailJobs *jobs.Client
	if cfg.MailEnabled() {
		mailJobs = inserter
	}
	// Received messages and new conversations are told in Telegram too
	// (docs/06 I-06): the jobs are queued here and sent by the worker.
	notifs := notifications.New(pool, mailJobs)
	notifs.SetTelegram(notifications.TelegramOptions{Jobs: inserter, Log: log})
	convs.SetNotifier(notifs)
	router := routing.New(pool, inserter)
	convs.SetRouter(router)
	return convs, router, nil
}

// channelsService wires Telegram into the channels module (T-01–T-03,
// ADR-0014). Without TOLKOVO_MASTER_KEY (development only) nothing can be
// connected; without a Telegram application personal accounts are off.
func channelsService(
	cfg config.Config, log *slog.Logger, pool *db.DB, redisClient *redis.Client, inbox channels.Inbox, files storage.Storage,
) (*channels.Service, error) {
	opts := channels.Options{
		Bots:        telegram.NewBotAPI(cfg.Telegram.BotAPIURL, nil),
		HookBaseURL: cfg.PublicURL,
		Inbox:       inbox,
		Files:       files,
		Log:         log,
		Redis:       redisClient,
		// An operator's typing reaches a widget visitor through the
		// realtime fan-out (W-01).
		Visitors: realtime.NewPublisher(redisClient, ""),
	}
	sealer, err := newSealer(cfg)
	if err != nil {
		return nil, err
	}
	if sealer == nil {
		log.Warn("TOLKOVO_MASTER_KEY is not set: channels and integrations cannot be connected (generate a key with `tolkovo keygen`)")
	}
	opts.Sealer = sealer
	if cfg.TelegramUserEnabled() {
		opts.Users = telegram.NewUserAuth(cfg.Telegram.APIID, cfg.Telegram.APIHash.Reveal(), version)
	}
	return channels.New(pool, opts), nil
}

// newSealer seals the secrets of channels and integrations; nil without
// TOLKOVO_MASTER_KEY (development only).
func newSealer(cfg config.Config) (*crypto.Sealer, error) {
	if cfg.MasterKey.Key == "" {
		return nil, nil
	}
	keys, err := crypto.ParseLocalKeys(cfg.MasterKey.Key.Reveal(), cfg.MasterKey.Version, cfg.MasterKey.Retired.Reveal())
	if err != nil {
		return nil, err
	}
	return crypto.NewSealer(keys)
}

// integrationsOptions wires GitHub into the integrations module (GH-01)
// and issues into conversations (GH-02); jobs is nil in the worker, which
// runs github.create_issue instead of queueing it. Requests go through the
// SafeClient; a GitHub Enterprise Server on a private network needs
// TOLKOVO_EGRESS_ALLOW_PRIVATE.
func integrationsOptions(
	cfg config.Config, sealer *crypto.Sealer, convs *conversations.Service, jobs integrations.Jobs,
	drafter integrations.Drafter, log *slog.Logger,
) integrations.Options {
	hc := httpx.NewSafeClient(httpx.Options{Timeout: 20 * time.Second, AllowPrivate: cfg.EgressAllowPrivatePrefixes()})
	return integrations.Options{
		Sealer:        sealer,
		GitHub:        github.New(cfg.GitHub.APIURL, cfg.GitHub.WebURL, hc),
		PublicURL:     cfg.PublicURL,
		PanelURL:      cfg.PanelBaseURL(),
		Conversations: convs,
		Jobs:          jobs,
		Drafter:       drafter,
		Log:           log,
	}
}

// aiOptions wires model providers into the ai module (AI-01). Requests go
// through the SafeClient; a local Ollama or vLLM needs
// TOLKOVO_EGRESS_ALLOW_PRIVATE.
func aiOptions(cfg config.Config, sealer *crypto.Sealer) ai.Options {
	allow := cfg.EgressAllowPrivatePrefixes()
	return ai.Options{
		Sealer:       sealer,
		HTTP:         httpx.NewSafeClient(httpx.Options{Timeout: ai.DefaultTimeout, AllowPrivate: allow}),
		AllowPrivate: allow,
	}
}

// pingFunc adapts a function to api.Pinger.
type pingFunc func(ctx context.Context) error

func (f pingFunc) Ping(ctx context.Context) error { return f(ctx) }

// startHTTP serves the API until ctx is done, then drains connections.
// http.Server.Shutdown does not track hijacked WebSocket connections, so
// the gateway (nil without role realtime) is shut down alongside.
func startHTTP(
	ctx context.Context, g *errgroup.Group, cfg config.Config, log *slog.Logger, deps api.Deps, gw *realtime.Gateway, role string,
) {
	srv := &http.Server{
		Addr:              cfg.HTTPAddr,
		Handler:           api.NewRouter(deps),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      60 * time.Second,
		IdleTimeout:       120 * time.Second,
		ErrorLog:          slog.NewLogLogger(log.Handler(), slog.LevelWarn),
	}
	g.Go(func() error {
		log.Info("http server listening", "addr", cfg.HTTPAddr, "role", role)
		if err := srv.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
			return fmt.Errorf("http server: %w", err)
		}
		return nil
	})
	g.Go(func() error {
		<-ctx.Done()
		log.Info("shutting down", "timeout", cfg.ShutdownTimeout)
		shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cfg.ShutdownTimeout)
		defer cancel()
		var sg errgroup.Group
		sg.Go(func() error {
			if err := srv.Shutdown(shutdownCtx); err != nil {
				return fmt.Errorf("graceful shutdown: %w", err)
			}
			return nil
		})
		if gw != nil {
			sg.Go(func() error {
				if err := gw.Shutdown(shutdownCtx); err != nil {
					return fmt.Errorf("realtime shutdown: %w", err)
				}
				return nil
			})
		}
		return sg.Wait()
	})
}

// openStorage builds the file storage driver from the configuration
// (docs/adr/0009-file-storage.md). It makes no network calls.
func openStorage(cfg config.Config, log *slog.Logger) (storage.Storage, func(), error) {
	sc := cfg.Storage
	if sc.Driver == config.StorageS3 {
		s, err := storage.NewS3(storage.S3Options{
			Endpoint: sc.S3Endpoint, Region: sc.S3Region, Bucket: sc.S3Bucket,
			AccessKeyID: sc.S3AccessKeyID, SecretAccessKey: sc.S3SecretAccessKey.Reveal(),
			UsePathStyle: sc.S3PathStyle, TTL: sc.URLTTL,
		})
		if err != nil {
			return nil, nil, err
		}
		return s, func() {}, nil
	}
	key := []byte(sc.SigningKey.Reveal())
	if len(key) == 0 {
		// Config allows this only in development (it fails in production).
		key = make([]byte, storage.MinSigningKeyLen)
		if _, err := rand.Read(key); err != nil {
			return nil, nil, fmt.Errorf("generate storage signing key: %w", err)
		}
		log.Warn("TOLKOVO_STORAGE_SIGNING_KEY is not set: using a random key, file links stop working after restart")
	}
	s, err := storage.NewFS(storage.FSOptions{
		Root: sc.FSRoot, LinkBaseURL: strings.TrimRight(cfg.PublicURL, "/") + api.FilesPath,
		SigningKey: key, TTL: sc.URLTTL,
	})
	if err != nil {
		return nil, nil, err
	}
	return s, func() { _ = s.Close() }, nil
}

func runMigrate(ctx context.Context, args []string, stdout io.Writer) error {
	if len(args) != 1 {
		return errors.New(usage)
	}
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	m, err := migrate.Open(ctx, cfg.MigrateDatabaseURL.Reveal())
	if err != nil {
		return err
	}
	defer func() { _ = m.Close() }()

	switch args[0] {
	case "up":
		n, err := m.Up(ctx)
		if err != nil {
			return err
		}
		_, err = fmt.Fprintf(stdout, "applied %d migration(s)\n", n)
		return err
	case "down":
		return m.Down(ctx)
	case "reset":
		return m.Reset(ctx)
	case "version":
		v, err := m.Version(ctx)
		if err != nil {
			return err
		}
		_, err = fmt.Fprintln(stdout, v)
		return err
	default:
		return fmt.Errorf("unknown migrate command %q\n%s", args[0], usage)
	}
}
