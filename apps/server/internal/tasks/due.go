package tasks

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"

	"github.com/tolkovo/tolkovo/apps/server/internal/platform/outbox"
	"github.com/tolkovo/tolkovo/apps/server/internal/tasks/store"
)

// Notices about due dates (Notice.Kind, ADR-0023).
const (
	// NoticeDueSoon: the member's task is due today or tomorrow.
	NoticeDueSoon = "due_soon"
	// NoticeOverdue: the member's task is past its due date.
	NoticeOverdue = "overdue"
)

const (
	// dueNoticeHour: notices go from 09:00 of the workspace's clock, not at night.
	dueNoticeHour = 9
	// dueNoticesBatch bounds the tasks one run looks at; the rest wait for
	// the next run.
	dueNoticesBatch = 1000
)

// What tasks.due_notice holds: the last notice the assignee got.
const (
	dueNoticeSoon    = "soon"
	dueNoticeOverdue = "overdue"
)

// DueNotices tells the assignees and the responsible (ADR-0025) about their
// tasks due soon or overdue, once each (ADR-0023). sys connects as tolkovo_system and only finds the
// candidates (policy system_see_due); each is checked against its
// workspace's clock and noticed in its tenant transaction. A failure is
// logged and retried on the next run.
func (s *Service) DueNotices(ctx context.Context, sys store.DBTX) error {
	// The furthest time zone is UTC+14: no workspace's today is past
	// UTC's tomorrow.
	utcToday := dayOf(s.now())
	soonUntil := utcToday.AddDate(0, 0, 2)
	rows, err := store.New(sys).DueCandidates(ctx, store.DueCandidatesParams{
		SoonUntil: dateOf(&soonUntil), OverdueUntil: dateOf(&utcToday), Lim: dueNoticesBatch,
	})
	if err != nil {
		return fmt.Errorf("tasks: list due tasks: %w", err)
	}
	for _, r := range rows {
		if err := s.dueNotice(ctx, r.WorkspaceID, r.ID); err != nil {
			s.log().Warn("due notice not sent", "workspace_id", r.WorkspaceID, "task_id", r.ID, "error", err)
		}
	}
	return nil
}

// dueNotice tells the people of one task, if its workspace's clock says
// so. A task with nobody to tell is marked all the same, without an event,
// so it does not come back every run; a change of its people forgets the
// mark (keepDueNotice).
func (s *Service) dueNotice(ctx context.Context, workspaceID, taskID uuid.UUID) error {
	return s.db.InTenantTx(ctx, workspaceID, func(tx pgx.Tx) error {
		q := store.New(tx)
		row, err := q.GetTaskForUpdate(ctx, store.GetTaskForUpdateParams{WorkspaceID: workspaceID, ID: taskID})
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if row.ClosedAt != nil || !row.DueOn.Valid {
			return nil
		}
		now, err := s.localNow(ctx, q, workspaceID)
		if err != nil {
			return err
		}
		kind, stored := dueNoticeFor(now, *timeOf(row.DueOn), row.DueNotice)
		if kind == "" {
			return nil
		}
		if err := q.SetDueNotice(ctx, store.SetDueNoticeParams{DueNotice: &stored, WorkspaceID: workspaceID, ID: taskID}); err != nil {
			return err
		}
		people, err := peopleOf(ctx, q, workspaceID, []uuid.UUID{taskID})
		if err != nil {
			return err
		}
		to := dueRecipients(people[taskID])
		if len(to) == 0 {
			return nil
		}
		told := newNotices()
		if err := s.tell(ctx, tx, row, told, kind, to); err != nil {
			return err
		}
		payload, err := eventPayload(ctx, q, row, nil, told)
		if err != nil {
			return err
		}
		payload["assigned"], payload["unblocked"], payload["due_notice"] = false, false, kind
		return outbox.Add(ctx, tx, workspaceID, "task.changed", payload)
	})
}

// dueNoticeFor is the notice a task due on due needs at the workspace's
// wall clock now, given the last one it got: its kind and what due_notice
// stores; "" for none. A task past its date gets «overdue» even if it
// never got «soon».
func dueNoticeFor(now, due time.Time, last *string) (kind, stored string) {
	if now.Hour() < dueNoticeHour {
		return "", ""
	}
	today := dayOf(now)
	switch {
	case today.After(due):
		if last == nil || *last != dueNoticeOverdue {
			return NoticeOverdue, dueNoticeOverdue
		}
	case !today.Before(due.AddDate(0, 0, -1)):
		if last == nil {
			return NoticeDueSoon, dueNoticeSoon
		}
	}
	return "", ""
}

// DueNoticesArgs is the periodic job that sends the notices about due dates.
type DueNoticesArgs struct{}

// Kind implements river.JobArgs.
func (DueNoticesArgs) Kind() string { return "tasks.due_notices" }

type dueNoticesWorker struct {
	river.WorkerDefaults[DueNoticesArgs]
	svc *Service
	sys *pgxpool.Pool
}

// Work implements river.Worker.
func (w *dueNoticesWorker) Work(ctx context.Context, _ *river.Job[DueNoticesArgs]) error {
	return w.svc.DueNotices(ctx, w.sys)
}

// AddDueWorker registers the notices about due dates; sys must connect as
// tolkovo_system. The worker role calls it on a service whose Notifier
// sends them to Telegram.
func (s *Service) AddDueWorker(workers *river.Workers, sys *pgxpool.Pool) {
	river.AddWorker(workers, &dueNoticesWorker{svc: s, sys: sys})
}

// DueNoticesPeriodic schedules the notices every 15 minutes and once at
// start: a notice comes at most a quarter of an hour after 09:00.
func DueNoticesPeriodic() *river.PeriodicJob {
	return river.NewPeriodicJob(
		river.PeriodicInterval(15*time.Minute),
		func() (river.JobArgs, *river.InsertOpts) { return DueNoticesArgs{}, nil },
		&river.PeriodicJobOpts{ID: "tasks.due_notices", RunOnStart: true},
	)
}
