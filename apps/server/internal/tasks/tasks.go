package tasks

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/tolkovo/tolkovo/apps/server/internal/conversations"
	"github.com/tolkovo/tolkovo/apps/server/internal/platform/outbox"
	"github.com/tolkovo/tolkovo/apps/server/internal/tasks/store"
)

// Task is a task of the section.
type Task struct {
	ID uuid.UUID
	// ProjectID is the project (ADR-0022); Number counts in it, and Ref,
	// KEY-N, is how people call the task.
	ProjectID  uuid.UUID
	ProjectKey string
	Number     int64
	Ref        string
	QueueID    *uuid.UUID
	// TopicID is the topic of conversations (docs/02 §7.3); a task from a
	// conversation takes the conversation's.
	TopicID  *uuid.UUID
	Title    string
	Body     string
	Status   string
	Priority string
	// AssigneeID is the first of People.Assignee, for the clients that know
	// one assignee only; it goes in R4 of ADR-0025.
	AssigneeID *uuid.UUID
	CreatedBy  *uuid.UUID
	CreatedAt  time.Time
	UpdatedAt  time.Time
	ClosedAt   *time.Time
	// StatusChangedAt is when the task came into its status: the time in
	// its column of the board (ADR-0019).
	StatusChangedAt time.Time
	// BlockedReason marks an open task as blocked, and says by what.
	BlockedReason *string
	Version       int32
	// ConversationIDs are the linked conversations, oldest link first;
	// filled by Get, not by lists.
	ConversationIDs []uuid.UUID
	// ConversationCount is the number of linked conversations, filled by
	// lists and the board as well.
	ConversationCount int
	// Files of the description; filled for one task, not in lists.
	Files []File
	// TagIDs are the task's tags (Tags), in the order they were put on.
	TagIDs []uuid.UUID
	// WaitingOn are the open tasks that block this one (ADR-0022, P3):
	// filled by lists, the board and Get.
	WaitingOn []Blocker
	// DueOn is the day the task is due, at midnight UTC (ADR-0023);
	// DueInDays counts the days from the workspace's today to it, negative
	// when overdue, nil for a closed task or one without a date. It is
	// filled with the epic and the progress (fillViewed).
	DueOn     *time.Time
	DueInDays *int
	// StartOn is the day work starts, at midnight UTC, nil for none: the
	// bar of the Gantt chart runs from it (ADR-0024).
	StartOn *time.Time
	// Kind is KindTask or KindEpic. EpicID is the epic of a task, Epic how
	// the viewer sees it; Progress counts the tasks of an epic.
	Kind     string
	EpicID   *uuid.UUID
	Epic     *EpicRef
	Progress *Progress
	// People are the task's people by role and Turn those whose turn it is
	// (ADR-0025); filled with the epic (fillViewed).
	People People
	Turn   []uuid.UUID
}

// NewTask is a task to create.
type NewTask struct {
	Title string
	Body  string
	// ProjectID, when nil, is the topic's project, or the default one.
	ProjectID *uuid.UUID
	QueueID   *uuid.UUID
	// TopicID, when nil, is the conversation's topic for a task from a
	// conversation; a topic with a task queue gives a task without one
	// that queue.
	TopicID  *uuid.UUID
	Priority string
	// People are the task's people by role; without a reporter the creator
	// is one. AssigneeID, for the clients that know one assignee, is the
	// assignee when People has none and may not come with People.Assignee.
	People     *PeopleChange
	AssigneeID *uuid.UUID
	// ConversationID links the task to the conversation it is created
	// from, which then waits for the fix; nil for a task made by hand.
	ConversationID *uuid.UUID
	// FileIDs are the creator's uploaded files for the description.
	FileIDs []uuid.UUID
	// TagIDs are tags of the workspace to put on the task.
	TagIDs []uuid.UUID
	// DueOn is the day it is due, nil for none (ParseDue); StartOn the day
	// work starts, not after DueOn.
	DueOn   *time.Time
	StartOn *time.Time
	// Kind is KindTask ("" too) or KindEpic; EpicID puts a task in an epic
	// of its project.
	Kind   string
	EpicID *uuid.UUID
}

// Create records a task by the viewer, in a project they see. A task from
// a conversation is linked to it at once.
func (s *Service) Create(ctx context.Context, workspaceID uuid.UUID, v Viewer, in NewTask) (Task, error) {
	actorID := v.UserID
	title, err := validTitle(in.Title)
	if err != nil {
		return Task{}, err
	}
	body, err := validBody(in.Body)
	if err != nil {
		return Task{}, err
	}
	if in.Priority == "" {
		in.Priority = PriorityNormal
	}
	if err := validPriority(in.Priority); err != nil {
		return Task{}, err
	}
	if err := validTagIDs(in.TagIDs); err != nil {
		return Task{}, err
	}
	if in.Kind == "" {
		in.Kind = KindTask
	}
	if err := validKind(in.Kind); err != nil {
		return Task{}, err
	}
	if in.Kind == KindEpic && in.EpicID != nil {
		return Task{}, fmt.Errorf("%w: an epic is not put in an epic", ErrInvalid)
	}
	if err := validPeople(in.People); err != nil {
		return Task{}, err
	}
	if in.People != nil && in.People.Assignee != nil && in.AssigneeID != nil {
		return Task{}, fmt.Errorf("%w: give the assignees in people or assignee_id, not both", ErrInvalid)
	}
	if in.ConversationID != nil && s.opts.Conversations == nil {
		return Task{}, errors.New("tasks: no conversations to link")
	}
	if err := s.checkFiles(ctx, workspaceID, actorID, in.FileIDs); err != nil {
		return Task{}, err
	}
	in.Title, in.Body = title, body
	var out Task
	err = s.db.InTenantTx(ctx, workspaceID, func(tx pgx.Tx) error {
		out, err = s.create(ctx, tx, workspaceID, &v, in)
		return err
	})
	if err != nil {
		return Task{}, dbError(err, "create task")
	}
	return out, nil
}

// CreateFromBot records, in the caller's transaction, a task the AI bot
// collected from the customer in a conversation (ADR-0018), and returns
// its number: nobody created it, it is linked to the conversation and
// takes its topic with the topic's project and queue. It returns the ref,
// KEY-N. While the section is off it creates nothing and returns "".
func (s *Service) CreateFromBot(ctx context.Context, tx pgx.Tx, workspaceID, conversationID uuid.UUID, title, body string) (string, error) {
	title, err := validTitle(title)
	if err != nil {
		return "", err
	}
	if body, err = validBody(body); err != nil {
		return "", err
	}
	if s.opts.Conversations == nil {
		return "", errors.New("tasks: no conversations to link")
	}
	out, err := s.create(ctx, tx, workspaceID, nil, NewTask{Title: title, Body: body, Priority: PriorityNormal, ConversationID: &conversationID})
	if errors.Is(err, ErrDisabled) {
		return "", nil // checked first: nothing was written
	}
	if err != nil {
		return "", dbError(err, "create task from bot")
	}
	return out.Ref, nil
}

// create records a checked task in tx; v is nil for the AI bot, whose
// tasks have no files and go to any project.
func (s *Service) create(ctx context.Context, tx pgx.Tx, workspaceID uuid.UUID, v *Viewer, in NewTask) (Task, error) {
	id, err := uuid.NewV7()
	if err != nil {
		return Task{}, err
	}
	var actor *uuid.UUID
	if v != nil {
		actor = &v.UserID
	}
	q := store.New(tx)
	if err := s.enabled(ctx, q, workspaceID); err != nil {
		return Task{}, err
	}
	if err := s.topicDefaults(ctx, q, workspaceID, &in); err != nil {
		return Task{}, err
	}
	project, err := s.taskProject(ctx, q, workspaceID, v, in.ProjectID)
	if err != nil {
		return Task{}, err
	}
	if err := checkQueue(ctx, q, workspaceID, project.ID, in.QueueID); err != nil {
		return Task{}, err
	}
	people := newPeople(in, actor)
	if in.Kind == "" {
		in.Kind = KindTask
	}
	if err := checkStart(in.StartOn, in.DueOn); err != nil {
		return Task{}, err
	}
	if in.EpicID != nil {
		if err := checkEpic(ctx, q, workspaceID, v, project.ID, *in.EpicID); err != nil {
			return Task{}, err
		}
	}
	n, err := q.NextProjectNumber(ctx, store.NextProjectNumberParams{WorkspaceID: workspaceID, ID: project.ID})
	if err != nil {
		return Task{}, err
	}
	var first *uuid.UUID // setPeople puts newcomers in the order of their ids
	if people.Assignee != nil {
		first = firstOf(slices.SortedFunc(slices.Values(*people.Assignee), func(a, b uuid.UUID) int { return slices.Compare(a[:], b[:]) }))
	}
	row, err := q.InsertTask(ctx, store.InsertTaskParams{
		ID: id, WorkspaceID: workspaceID, ProjectID: project.ID, Number: n, QueueID: in.QueueID, TopicID: in.TopicID, Title: in.Title, Body: in.Body,
		Priority: in.Priority, AssigneeID: first, CreatedBy: actor, CreatedAt: s.now(),
		DueOn: dateOf(in.DueOn), StartOn: dateOf(in.StartOn), Kind: in.Kind, EpicID: in.EpicID,
	})
	if err != nil {
		return Task{}, err
	}
	written, err := setPeople(ctx, q, row, People{}, people, actor, s.now(), true)
	if err != nil {
		return Task{}, err
	}
	if _, err := s.addActivity(ctx, q, row, actor, "created", nil, nil); err != nil {
		return Task{}, err
	}
	out := taskFrom(row)
	out.ProjectKey, out.Ref = project.Key, Ref(project.Key, row.Number)
	if out.TagIDs, _, err = s.setTags(ctx, q, row, in.TagIDs); err != nil {
		return Task{}, err
	}
	var actorID uuid.UUID // uuid.Nil for the bot: nobody is left out of the notices
	if actor != nil {
		actorID = *actor
		if err := s.attachFiles(ctx, q, row, actorID, nil, in.FileIDs); err != nil {
			return Task{}, err
		}
	}
	if out.Files, _, err = taskFiles(ctx, q, workspaceID, id); err != nil {
		return Task{}, err
	}
	if in.ConversationID != nil {
		if err := s.link(ctx, tx, q, row, out.Ref, *in.ConversationID, actor, conversations.EventTaskCreated); err != nil {
			return Task{}, err
		}
		out.ConversationIDs, out.ConversationCount = []uuid.UUID{*in.ConversationID}, 1
	}
	told := newNotices(actorID)
	if err := s.notifyNew(ctx, tx, q, row, written.after, told); err != nil {
		return Task{}, err
	}
	if err := epicChanged(ctx, tx, q, workspaceID, row.EpicID, actor); err != nil {
		return Task{}, err
	}
	viewer := Viewer{All: true}
	if v != nil {
		viewer = *v
	}
	items := []Task{out}
	if err := s.fillViewed(ctx, q, workspaceID, viewer, items); err != nil {
		return Task{}, err
	}
	return items[0], event(ctx, tx, row, actor, row.AssigneeID != nil, false, told)
}

// newPeople is the change that gives a new task its people: the creator
// is the reporter unless People names one, and AssigneeID the assignee
// unless People does.
func newPeople(in NewTask, actor *uuid.UUID) PeopleChange {
	var c PeopleChange
	if in.People != nil {
		c = *in.People
	}
	if c.Reporter == nil && actor != nil {
		c.Reporter = &[]uuid.UUID{*actor}
	}
	if c.Assignee == nil && in.AssigneeID != nil {
		c.Assignee = &[]uuid.UUID{*in.AssigneeID}
	}
	return c
}

// topicDefaults fills what a new task takes from topics: the topic of the
// conversation it is created from, the topic's project for a task without
// one, and the topic's queue for a task of that project without a queue.
// A topic that does not exist is ErrInvalid.
func (s *Service) topicDefaults(ctx context.Context, q *store.Queries, workspaceID uuid.UUID, in *NewTask) error {
	if in.TopicID == nil && in.ConversationID != nil {
		topic, err := q.ConversationTopic(ctx, store.ConversationTopicParams{WorkspaceID: workspaceID, ID: *in.ConversationID})
		if err != nil {
			return err // no rows: the conversation does not exist
		}
		in.TopicID = topic
	}
	if in.TopicID == nil {
		return nil
	}
	t, err := q.TopicQueue(ctx, store.TopicQueueParams{WorkspaceID: workspaceID, ID: *in.TopicID})
	if errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("%w: unknown topic", ErrInvalid)
	}
	if err != nil {
		return err
	}
	if in.ProjectID == nil {
		in.ProjectID = t.TaskProjectID
	}
	if in.QueueID == nil && sameID(in.ProjectID, t.TaskProjectID) {
		in.QueueID = t.TaskQueueID
	}
	return nil
}

// Get returns a task with its linked conversations.
func (s *Service) Get(ctx context.Context, workspaceID uuid.UUID, v Viewer, taskID uuid.UUID) (Task, error) {
	var out Task
	err := s.db.InTenantTx(ctx, workspaceID, func(tx pgx.Tx) error {
		q := store.New(tx)
		var err error
		if out, err = loadTask(ctx, q, workspaceID, taskID); err != nil {
			return err
		}
		items := []Task{out}
		err = s.fillViewed(ctx, q, workspaceID, v, items)
		out = items[0]
		return err
	})
	if err != nil {
		return Task{}, dbError(err, "get task")
	}
	return out, nil
}

// loadTask reads one task with its ref, conversations, files and tags.
func loadTask(ctx context.Context, q *store.Queries, workspaceID, taskID uuid.UUID) (Task, error) {
	row, err := q.GetTask(ctx, store.GetTaskParams{WorkspaceID: workspaceID, ID: taskID})
	if err != nil {
		return Task{}, err
	}
	out := taskFrom(row)
	if err := fillRef(ctx, q, workspaceID, &out); err != nil {
		return Task{}, err
	}
	out.ConversationIDs, err = q.TaskConversationIDs(ctx, store.TaskConversationIDsParams{WorkspaceID: workspaceID, TaskID: taskID})
	if err != nil {
		return Task{}, err
	}
	out.ConversationCount = len(out.ConversationIDs)
	if out.Files, _, err = taskFiles(ctx, q, workspaceID, taskID); err != nil {
		return Task{}, err
	}
	out.TagIDs, err = taskTagIDs(ctx, q, workspaceID, taskID)
	return out, err
}

// Filter narrows the list. Zero values do not filter.
type Filter struct {
	// Viewer sees the tasks of the list (task_visible).
	Viewer Viewer
	// ProjectID keeps the tasks of one project.
	ProjectID *uuid.UUID
	// State is "open" (not done or canceled), "closed" or "" for all.
	State  string
	Status string
	// AssigneeID keeps the tasks with this assignee, Unassigned those with
	// none (ADR-0025).
	AssigneeID *uuid.UUID
	Unassigned bool
	PersonFilter
	QueueID *uuid.UUID
	NoQueue bool
	TopicID *uuid.UUID
	NoTopic bool
	// TagID keeps the tasks with this tag.
	TagID *uuid.UUID
	// Blocked, when set, keeps the blocked tasks or the others.
	Blocked *bool
	// Kind keeps the tasks or the epics; "" both.
	Kind string
	// EpicID keeps the tasks of an epic, NoEpic those out of epics.
	EpicID *uuid.UUID
	NoEpic bool
	// Due is "overdue", "soon" (due today or tomorrow), "none" or "".
	Due string
	// Query matches the title, the number exactly, or the ref KEY-N, an old
	// one of a moved task or a renamed project included.
	Query string
	// Before is the task to continue below; nil starts from the newest.
	Before *uuid.UUID
	Limit  int
	// Flow orders the tasks of Status as its column of the board (Board),
	// continuing after the task at After when set; ClosedDays, when set,
	// then keeps the tasks closed in the last that many days.
	Flow       bool
	After      *FlowKey
	ClosedDays int
}

// Page is one page of tasks; Next is the task to pass as Before for the
// next one, nil on the last page. With Filter.Flow it is NextKey, nil on
// the last page.
type Page struct {
	Items   []Task
	Next    *uuid.UUID
	NextKey *FlowKey
}

// List returns tasks newest first.
func (s *Service) List(ctx context.Context, workspaceID uuid.UUID, f Filter) (Page, error) {
	switch f.State {
	case "", "open", "closed":
	default:
		return Page{}, fmt.Errorf("%w: unknown state %q", ErrInvalid, f.State)
	}
	if f.Status != "" {
		if err := validStatus(f.Status); err != nil {
			return Page{}, err
		}
	}
	if utf8.RuneCountInString(f.Query) > 100 || !validText(f.Query) {
		return Page{}, fmt.Errorf("%w: query must be at most 100 characters", ErrInvalid)
	}
	if f.Kind != "" {
		if err := validKind(f.Kind); err != nil {
			return Page{}, err
		}
	}
	if err := f.valid(); err != nil {
		return Page{}, err
	}
	limit := 50
	if f.Limit > 0 {
		limit = min(f.Limit, pageLimit)
	}
	if f.Flow {
		return s.listFlow(ctx, workspaceID, f, limit)
	}
	var status, kind *string
	if f.Status != "" {
		status = &f.Status
	}
	if f.Kind != "" {
		kind = &f.Kind
	}
	out := Page{Items: []Task{}}
	err := s.db.InTenantTx(ctx, workspaceID, func(tx pgx.Tx) error {
		q := store.New(tx)
		refID, err := s.refQuery(ctx, q, workspaceID, f.Query)
		if err != nil {
			return err
		}
		today, soonUntil, err := s.dueFilter(ctx, q, workspaceID, f.Due)
		if err != nil {
			return err
		}
		rows, err := q.ListTasks(ctx, store.ListTasksParams{
			WorkspaceID: workspaceID, BeforeID: f.Before, ProjectID: f.ProjectID, Viewer: f.Viewer.UserID, SeeAll: f.Viewer.All, OpenOnly: f.State == "open", ClosedOnly: f.State == "closed",
			AssigneeID: f.AssigneeID, Unassigned: f.Unassigned, QueueID: f.QueueID, NoQueue: f.NoQueue, TopicID: f.TopicID, NoTopic: f.NoTopic, Status: status,
			TagID: f.TagID, Blocked: boolOf(f.Blocked), Query: likeEscape(strings.TrimSpace(f.Query)), RefID: refID, Lim: int32(limit + 1), //nolint:gosec // G115: bounded by pageLimit
			Kind: kind, EpicID: f.EpicID, NoEpic: f.NoEpic, Due: f.Due, Today: today, SoonUntil: soonUntil,
			Mine: f.Mine, Person: f.Person, PersonRole: textOf(f.PersonRole),
		})
		if err != nil {
			return err
		}
		for i, r := range rows {
			if i == limit {
				next := rows[limit-1].ID
				out.Next = &next
				break
			}
			out.Items = append(out.Items, taskFrom(r))
		}
		return s.fillLists(ctx, q, workspaceID, f.Viewer, out.Items)
	})
	if err != nil {
		return Page{}, dbError(err, "list tasks")
	}
	return out, nil
}

// PersonFilter narrows tasks by their people (ADR-0025). Mine keeps the
// «мои» of this member: their turn, or they are responsible (task_mine).
// Person keeps the tasks where this member holds PersonRole, or any role
// when it is "".
type PersonFilter struct {
	Mine       *uuid.UUID
	Person     *uuid.UUID
	PersonRole string
}

func (f PersonFilter) valid() error {
	if f.PersonRole == "" {
		return nil
	}
	if f.Person == nil || !slices.Contains(Roles, f.PersonRole) {
		return fmt.Errorf("%w: role %q needs a person and must be one of %v", ErrInvalid, f.PersonRole, Roles)
	}
	return nil
}

// textOf is nil for "".
func textOf(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// Assigned is the «мои» of a member (ADR-0025): in all, and by project for the project tiles.
type Assigned struct {
	Open      int64
	ByProject map[uuid.UUID]ProjectCount
}

// ProjectCount is a member's open tasks in a project; Waiting of them are
// blocked or wait for another task.
type ProjectCount struct {
	Open    int64
	Waiting int64
}

// OpenAssigned counts the «мои» of a member, for the menu.
func (s *Service) OpenAssigned(ctx context.Context, workspaceID, userID uuid.UUID) (Assigned, error) {
	out := Assigned{ByProject: map[uuid.UUID]ProjectCount{}}
	err := s.db.InTenantTx(ctx, workspaceID, func(tx pgx.Tx) error {
		rows, err := store.New(tx).CountOpenAssigned(ctx, store.CountOpenAssignedParams{WorkspaceID: workspaceID, UserID: userID})
		for _, r := range rows {
			out.Open += r.N
			out.ByProject[r.ProjectID] = ProjectCount{Open: r.N, Waiting: r.Waiting}
		}
		return err
	})
	if err != nil {
		return Assigned{}, dbError(err, "count tasks")
	}
	return out, nil
}

// Update is the whole changeable state of a task, read at Version.
type Update struct {
	Version  int32
	Title    string
	Body     string
	Status   string
	Priority string
	QueueID  *uuid.UUID
	TopicID  *uuid.UUID
	// AssigneeID, for the clients that know one assignee, makes it the only
	// assignee when it is not the first one now; the same as now changes
	// nothing. It may differ from the first assignee only without
	// People.Assignee.
	AssigneeID *uuid.UUID
	// People replaces the people of the roles it sets; nil keeps them all.
	People *PeopleChange
	// TagIDs replace the task's tags; nil keeps them, for clients that do
	// not know tags.
	TagIDs *[]uuid.UUID
	// BlockedReason blocks the task with this reason; "" unblocks it and nil
	// keeps the mark, for clients that do not know it. Closing unblocks.
	BlockedReason *string
	// DueOn sets the due date, YYYY-MM-DD; "" takes it off and nil keeps it.
	// StartOn is the start in the same way; it may not be after the due date.
	DueOn   *string
	StartOn *string
	// Kind turns the task into KindTask or KindEpic; "" keeps it.
	Kind string
	// EpicID puts the task in an epic of its project; "" takes it out of
	// its epic and nil keeps it.
	EpicID *string
}

// updateFields are the new due date, kind and epic of an update, read
// against the stored task.
type updateFields struct {
	due   pgtype.Date
	start pgtype.Date
	kind  string
	epic  *uuid.UUID
}

func parseUpdateFields(cur store.Task, in Update) (updateFields, error) {
	f := updateFields{due: cur.DueOn, start: cur.StartOn, kind: cur.Kind, epic: cur.EpicID}
	if in.DueOn != nil {
		d, err := ParseDue(*in.DueOn)
		if err != nil {
			return f, err
		}
		f.due = dateOf(d)
	}
	if in.StartOn != nil {
		d, err := ParseStart(*in.StartOn)
		if err != nil {
			return f, err
		}
		f.start = dateOf(d)
	}
	if err := checkStart(timeOf(f.start), timeOf(f.due)); err != nil {
		return f, err
	}
	if in.Kind != "" {
		if err := validKind(in.Kind); err != nil {
			return f, err
		}
		f.kind = in.Kind
	}
	if in.EpicID != nil {
		f.epic = nil
		if *in.EpicID != "" {
			id, err := uuid.Parse(*in.EpicID)
			if err != nil {
				return f, fmt.Errorf("%w: unknown epic", ErrInvalid)
			}
			f.epic = &id
		}
	}
	if f.kind == KindEpic && f.epic != nil {
		return f, fmt.Errorf("%w: an epic is not put in an epic", ErrInvalid)
	}
	return f, nil
}

// checkUpdateFields checks a new kind and epic of the task in tx.
func checkUpdateFields(ctx context.Context, q *store.Queries, cur store.Task, v Viewer, f updateFields) error {
	if cur.Kind == KindEpic && f.kind == KindTask {
		n, err := q.CountSubtasks(ctx, store.CountSubtasksParams{WorkspaceID: cur.WorkspaceID, EpicID: &cur.ID})
		if err != nil {
			return err
		}
		if n > 0 {
			return ErrEpicHasTasks
		}
	}
	if f.epic != nil && !sameID(f.epic, cur.EpicID) {
		if *f.epic == cur.ID {
			return fmt.Errorf("%w: a task is not its own epic", ErrInvalid)
		}
		return checkEpic(ctx, q, cur.WorkspaceID, &v, cur.ProjectID, *f.epic)
	}
	return nil
}

// Update changes a task by the viewer. Version must be the one the caller
// read, or ErrConflict. A task put in progress without an assignee gets the
// actor as one. Whose turn it is follows from the status (Turn): those
// whose turn comes are told. Closing or reopening a task records it in its conversations:
// done brings them back from waiting for the fix.
func (s *Service) Update(ctx context.Context, workspaceID uuid.UUID, v Viewer, taskID uuid.UUID, in Update) (Task, error) {
	actorID := v.UserID
	title, err := validTitle(in.Title)
	if err != nil {
		return Task{}, err
	}
	body, err := validBody(in.Body)
	if err != nil {
		return Task{}, err
	}
	if err := validStatus(in.Status); err != nil {
		return Task{}, err
	}
	if err := validPriority(in.Priority); err != nil {
		return Task{}, err
	}
	if in.TagIDs != nil {
		if err := validTagIDs(*in.TagIDs); err != nil {
			return Task{}, err
		}
	}
	reason, err := validBlockedReason(in.BlockedReason)
	if err != nil {
		return Task{}, err
	}
	if err := validPeople(in.People); err != nil {
		return Task{}, err
	}
	var out Task
	err = s.db.InTenantTx(ctx, workspaceID, func(tx pgx.Tx) error {
		q := store.New(tx)
		cur, err := q.GetTaskForUpdate(ctx, store.GetTaskForUpdateParams{WorkspaceID: workspaceID, ID: taskID})
		if err != nil {
			return err
		}
		if cur.Version != in.Version {
			return ErrConflict
		}
		fields, err := parseUpdateFields(cur, in)
		if err != nil {
			return err
		}
		if err := checkUpdateFields(ctx, q, cur, v, fields); err != nil {
			return err
		}
		if !sameID(in.QueueID, cur.QueueID) {
			if err := checkQueue(ctx, q, workspaceID, cur.ProjectID, in.QueueID); err != nil {
				return err
			}
		}
		all, err := peopleOf(ctx, q, workspaceID, []uuid.UUID{taskID})
		if err != nil {
			return err
		}
		change, err := updatePeople(all[taskID], cur, in, actorID)
		if err != nil {
			return err
		}
		now := s.now()
		written, err := setPeople(ctx, q, cur, all[taskID], change, &actorID, now, true)
		if err != nil {
			return err
		}
		closedAt := cur.ClosedAt
		switch {
		case closed(in.Status) && (!closed(cur.Status) || cur.Status != in.Status):
			closedAt = &now
		case !closed(in.Status):
			closedAt = nil
		}
		blocked := cur.BlockedReason
		if in.BlockedReason != nil {
			blocked = reason
		}
		if closed(in.Status) {
			blocked = nil
		}
		row, err := q.UpdateTask(ctx, store.UpdateTaskParams{
			QueueID: in.QueueID, TopicID: in.TopicID, Title: title, Body: body, Status: in.Status, Priority: in.Priority,
			AssigneeID: firstOf(written.after.Assignee), ClosedAt: closedAt, UpdatedAt: now, BlockedReason: blocked, ReviewFrom: nil,
			DueOn: fields.due, StartOn: fields.start, Kind: fields.kind, EpicID: fields.epic,
			KeepDueNotice: keepDueNotice(cur, fields.due, written),
			WorkspaceID:   workspaceID, ID: taskID,
		})
		if err != nil {
			return err
		}
		if in.TagIDs != nil {
			added, removed, err := s.setTags(ctx, q, row, *in.TagIDs)
			if err != nil {
				return err
			}
			if len(added)+len(removed) > 0 {
				meta := map[string]any{"tags_added": added, "tags_removed": removed}
				if _, err := s.addActivity(ctx, q, row, &actorID, "tags", nil, meta); err != nil {
					return err
				}
			}
		}
		told := newNotices(actorID)
		if err := s.recordPeople(ctx, tx, q, row, written, &actorID, told); err != nil {
			return err
		}
		if err := s.recordChanges(ctx, tx, q, cur, row, actorID); err != nil {
			return err
		}
		if cur.Status != row.Status {
			if err := s.notifyTurn(ctx, tx, cur.Status, row.Status, row, written.after, told); err != nil {
				return err
			}
		}
		if err := event(ctx, tx, row, &actorID, assignedNow(cur, row), false, told); err != nil {
			return err
		}
		out = taskFrom(row)
		if err := fillRef(ctx, q, workspaceID, &out); err != nil {
			return err
		}
		out.ConversationIDs, err = q.TaskConversationIDs(ctx, store.TaskConversationIDsParams{WorkspaceID: workspaceID, TaskID: taskID})
		if err != nil {
			return err
		}
		out.ConversationCount = len(out.ConversationIDs)
		if out.Files, _, err = taskFiles(ctx, q, workspaceID, taskID); err != nil {
			return err
		}
		if out.TagIDs, err = taskTagIDs(ctx, q, workspaceID, taskID); err != nil {
			return err
		}
		items := []Task{out}
		err = s.fillViewed(ctx, q, workspaceID, v, items)
		out = items[0]
		return err
	})
	if err != nil {
		return Task{}, dbError(err, "update task")
	}
	return out, nil
}

// updatePeople is the change of people an update asks for: People, the
// one assignee of a client that knows one (Update.AssigneeID), and the
// actor as the assignee of a task put in progress without one.
func updatePeople(cur People, row store.Task, in Update, actorID uuid.UUID) (PeopleChange, error) {
	var c PeopleChange
	if in.People != nil {
		c = *in.People
	}
	if !sameID(in.AssigneeID, firstOf(cur.Assignee)) {
		if c.Assignee != nil {
			return c, fmt.Errorf("%w: give the assignees in people or assignee_id, not both", ErrInvalid)
		}
		ids := []uuid.UUID{}
		if in.AssigneeID != nil {
			ids = append(ids, *in.AssigneeID)
		}
		c.Assignee = &ids
	}
	if in.Status == StatusInProgress && row.Status != StatusInProgress {
		next := cur.Assignee
		if c.Assignee != nil {
			next = *c.Assignee
		}
		if len(next) == 0 {
			c.Assignee = &[]uuid.UUID{actorID}
		}
	}
	return c, nil
}

// keepDueNotice says whether the notices about the due date already sent
// still hold: the task was open, and neither the date nor the people told
// (dueRecipients) changed.
func keepDueNotice(cur store.Task, due pgtype.Date, w peopleWrite) bool {
	return cur.ClosedAt == nil && cur.DueOn == due && sameSet(dueRecipients(w.before), dueRecipients(w.after))
}

// recordChanges writes the activity of an update and tells the linked
// conversations about a task closed or reopened. The people are recorded
// by recordPeople.
func (s *Service) recordChanges(ctx context.Context, tx pgx.Tx, q *store.Queries, cur, row store.Task, actorID uuid.UUID) error {
	actor := &actorID
	if cur.Title != row.Title || cur.Body != row.Body {
		var fields []string
		if cur.Title != row.Title {
			fields = append(fields, "title")
		}
		if cur.Body != row.Body {
			fields = append(fields, "body")
		}
		if _, err := s.addActivity(ctx, q, row, actor, "edited", nil, map[string]any{"fields": fields}); err != nil {
			return err
		}
	}
	if cur.Priority != row.Priority {
		if _, err := s.addActivity(ctx, q, row, actor, "priority", nil, map[string]any{"from": cur.Priority, "to": row.Priority}); err != nil {
			return err
		}
	}
	if !sameID(cur.QueueID, row.QueueID) {
		if _, err := s.addActivity(ctx, q, row, actor, "queue", nil, map[string]any{"from": cur.QueueID, "to": row.QueueID}); err != nil {
			return err
		}
	}
	if !sameID(cur.TopicID, row.TopicID) {
		if _, err := s.addActivity(ctx, q, row, actor, "topic", nil, map[string]any{"from": cur.TopicID, "to": row.TopicID}); err != nil {
			return err
		}
	}
	if err := s.recordEpicChanges(ctx, tx, q, cur, row, actor); err != nil {
		return err
	}
	if !sameText(cur.BlockedReason, row.BlockedReason) {
		kind := "unblocked"
		if row.BlockedReason != nil {
			kind = "blocked"
		}
		if _, err := s.addActivity(ctx, q, row, actor, kind, row.BlockedReason, nil); err != nil {
			return err
		}
	}
	if cur.Status != row.Status {
		act, err := s.addActivity(ctx, q, row, actor, "status", nil, map[string]any{"from": cur.Status, "to": row.Status})
		if err != nil {
			return err
		}
		if err := s.recordStatus(ctx, tx, q, cur, row, actorID, act); err != nil {
			return err
		}
		if closed(cur.Status) != closed(row.Status) {
			if err := s.recordBlocks(ctx, tx, q, row, &actorID); err != nil {
				return err
			}
		}
	}
	return nil
}

// assignedNow: the change gave the task a new first assignee.
func assignedNow(cur, row store.Task) bool {
	return row.AssigneeID != nil && !sameID(cur.AssigneeID, row.AssigneeID)
}

// recordStatus tells the linked conversations that the task was closed or
// reopened; act keys the feed lines, so each change writes them once.
func (s *Service) recordStatus(ctx context.Context, tx pgx.Tx, q *store.Queries, cur, row store.Task, actorID, act uuid.UUID) error {
	var typ, reason string
	switch {
	case closed(row.Status) && !closed(cur.Status), closed(row.Status) && closed(cur.Status):
		typ, reason = conversations.EventTaskClosed, conversations.TaskDone
		if row.Status == StatusCanceled {
			reason = conversations.TaskCanceled
		}
	case !closed(row.Status) && closed(cur.Status):
		typ = conversations.EventTaskReopened
	default:
		return nil // open ↔ in progress: the conversations keep waiting
	}
	convs, err := q.TaskConversationIDs(ctx, store.TaskConversationIDsParams{WorkspaceID: row.WorkspaceID, TaskID: row.ID})
	if err != nil || len(convs) == 0 || s.opts.Conversations == nil {
		return err
	}
	ref, err := taskRef(ctx, q, row)
	if err != nil {
		return err
	}
	for _, c := range convs {
		open, err := q.HasOpenTask(ctx, store.HasOpenTaskParams{WorkspaceID: row.WorkspaceID, ConversationID: c})
		if err != nil {
			return err
		}
		if err := s.opts.Conversations.RecordTask(ctx, tx, row.WorkspaceID, c, conversations.TaskNote{
			Type: typ, Task: conversations.TaskRef{TaskID: row.ID, Number: row.Number, Ref: ref, Reason: reason},
			ActorID: &actorID, AwaitingFix: open, Key: act.String(),
		}); err != nil {
			return err
		}
		if err := conversationChanged(ctx, tx, row.WorkspaceID, c); err != nil {
			return err
		}
	}
	return nil
}

// Delete removes a task. Its conversations stop waiting for it first.
func (s *Service) Delete(ctx context.Context, workspaceID, actorID, taskID uuid.UUID) error {
	err := s.db.InTenantTx(ctx, workspaceID, func(tx pgx.Tx) error {
		q := store.New(tx)
		row, err := q.GetTaskForUpdate(ctx, store.GetTaskForUpdateParams{WorkspaceID: workspaceID, ID: taskID})
		if err != nil {
			return err
		}
		convs, err := q.TaskConversationIDs(ctx, store.TaskConversationIDsParams{WorkspaceID: workspaceID, TaskID: taskID})
		if err != nil {
			return err
		}
		for _, c := range convs {
			if err := s.unlink(ctx, tx, q, row, c, actorID); err != nil {
				return err
			}
		}
		// The tasks it blocked wait for it no more: their plates change.
		freed, err := q.BlockedBy(ctx, store.BlockedByParams{WorkspaceID: workspaceID, TaskID: taskID})
		if err != nil {
			return err
		}
		// The tasks of a deleted epic stay, out of any epic (ADR-0023).
		var subtasks []store.Task
		if row.Kind == KindEpic {
			if subtasks, err = q.Subtasks(ctx, store.SubtasksParams{WorkspaceID: workspaceID, EpicID: &taskID}); err != nil {
				return err
			}
		}
		if err := q.DeleteTask(ctx, store.DeleteTaskParams{WorkspaceID: workspaceID, ID: taskID}); err != nil {
			return err
		}
		for _, f := range freed {
			if err := changed(ctx, tx, f.Task, &actorID, false); err != nil {
				return err
			}
		}
		for _, t := range subtasks {
			if err := changed(ctx, tx, t, &actorID, false); err != nil {
				return err
			}
		}
		if err := epicChanged(ctx, tx, q, workspaceID, row.EpicID, &actorID); err != nil {
			return err
		}
		return changed(ctx, tx, row, &actorID, false)
	})
	if err != nil {
		return dbError(err, "delete task")
	}
	return nil
}

// Activity is a line of a task's feed: a comment or a change.
type Activity struct {
	ID      uuid.UUID
	ActorID *uuid.UUID
	// Kind is comment, created, status, assignee (before ADR-0025), people,
	// queue, priority, topic, edited, linked, unlinked, files, tags, blocked,
	// unblocked, link_added, link_removed, moved, due, start, epic or kind.
	Kind string
	// Body is the text of a comment.
	Body string
	// From and To are the values a change moved between: statuses,
	// priorities, member, queue or topic ids ("" for none), the refs of a
	// moved task.
	From string
	To   string
	// Fields are what an edit changed: title, body.
	Fields []string
	// ConversationID is set on linked and unlinked.
	ConversationID *uuid.UUID
	// Files of a comment.
	Files []File
	// FilesAdded and FilesRemoved count the files a "files" line added to
	// the description or took out of it.
	FilesAdded   int
	FilesRemoved int
	// TagsAdded and TagsRemoved are the tags a "tags" line put on the task
	// and took off it.
	TagsAdded   []uuid.UUID
	TagsRemoved []uuid.UUID
	// Link, LinkTaskID and LinkRef are of a link_added or link_removed
	// line: the kind as this task sees it and the other task, its ref ""
	// when the viewer does not see it.
	Link       string
	LinkTaskID *uuid.UUID
	LinkRef    string
	// Role, PeopleAdded and PeopleRemoved are of a "people" line: who
	// joined and who left the role (ADR-0025).
	Role          string
	PeopleAdded   []uuid.UUID
	PeopleRemoved []uuid.UUID
	CreatedAt     time.Time
}

// Activity returns the feed of a task, oldest first.
func (s *Service) Activity(ctx context.Context, workspaceID uuid.UUID, v Viewer, taskID uuid.UUID) ([]Activity, error) {
	out := []Activity{}
	err := s.db.InTenantTx(ctx, workspaceID, func(tx pgx.Tx) error {
		q := store.New(tx)
		if _, err := q.GetTask(ctx, store.GetTaskParams{WorkspaceID: workspaceID, ID: taskID}); err != nil {
			return err
		}
		rows, err := q.ListActivity(ctx, store.ListActivityParams{WorkspaceID: workspaceID, TaskID: taskID})
		if err != nil {
			return err
		}
		_, byComment, err := taskFiles(ctx, q, workspaceID, taskID)
		if err != nil {
			return err
		}
		for _, r := range rows {
			a := activityFrom(r)
			if a.Kind == "comment" {
				a.Files = byComment[a.ID]
				if a.Files == nil {
					a.Files = []File{}
				}
			}
			out = append(out, a)
		}
		return hideLinks(ctx, q, workspaceID, v, out)
	})
	if err != nil {
		return nil, dbError(err, "task activity")
	}
	return out, nil
}

// Comment adds a comment to a task's feed, with the actor's uploaded
// files. A comment of files only may have no text.
func (s *Service) Comment(ctx context.Context, workspaceID, actorID, taskID uuid.UUID, text string, fileIDs []uuid.UUID) (Activity, error) {
	body := strings.TrimSpace(text)
	if (body == "" && len(fileIDs) == 0) || utf8.RuneCountInString(body) > MaxComment || !validText(body) {
		return Activity{}, fmt.Errorf("%w: comment must be 1 to %d characters", ErrInvalid, MaxComment)
	}
	if err := s.checkFiles(ctx, workspaceID, actorID, fileIDs); err != nil {
		return Activity{}, err
	}
	var out Activity
	err := s.db.InTenantTx(ctx, workspaceID, func(tx pgx.Tx) error {
		q := store.New(tx)
		row, err := q.GetTask(ctx, store.GetTaskParams{WorkspaceID: workspaceID, ID: taskID})
		if err != nil {
			return err
		}
		id, err := s.addActivity(ctx, q, row, &actorID, "comment", &body, nil)
		if err != nil {
			return err
		}
		if err := s.attachFiles(ctx, q, row, actorID, &id, fileIDs); err != nil {
			return err
		}
		out = Activity{ID: id, ActorID: &actorID, Kind: "comment", Body: body, CreatedAt: s.now(), Files: []File{}}
		if len(fileIDs) > 0 {
			_, byComment, err := taskFiles(ctx, q, workspaceID, taskID)
			if err != nil {
				return err
			}
			out.Files = byComment[id]
		}
		return changed(ctx, tx, row, &actorID, false)
	})
	if err != nil {
		return Activity{}, dbError(err, "comment task")
	}
	return out, nil
}

// addActivity writes a feed line and returns its id.
func (s *Service) addActivity(
	ctx context.Context, q *store.Queries, row store.Task, actorID *uuid.UUID, kind string, body *string, meta map[string]any,
) (uuid.UUID, error) {
	id, err := uuid.NewV7()
	if err != nil {
		return uuid.Nil, err
	}
	raw := []byte("{}")
	if meta != nil {
		if raw, err = json.Marshal(meta); err != nil {
			return uuid.Nil, fmt.Errorf("encode activity: %w", err)
		}
	}
	return id, q.InsertActivity(ctx, store.InsertActivityParams{
		ID: id, WorkspaceID: row.WorkspaceID, TaskID: row.ID, ActorID: actorID, Kind: kind, Body: body, Meta: raw,
		CreatedAt: s.now(),
	})
}

// notifyNew tells members about a new task: its people by role, and the
// members of its queue when it has no assignee. told skips the creator.
func (s *Service) notifyNew(ctx context.Context, tx pgx.Tx, q *store.Queries, row store.Task, p People, told *notices) error {
	for _, role := range []string{RoleAssignee, RoleResponsible, RoleTester, RoleReporter} {
		if err := s.tell(ctx, tx, row, told, roleNotice[role], p.Of(role)); err != nil {
			return err
		}
	}
	if len(p.Assignee) > 0 {
		return nil
	}
	return s.notifyQueue(ctx, tx, q, row, told)
}

// notifyQueue tells the members of the task's queue about a task without
// an assignee, except those told already.
func (s *Service) notifyQueue(ctx context.Context, tx pgx.Tx, q *store.Queries, row store.Task, told *notices) error {
	if row.QueueID == nil {
		return nil
	}
	ids, err := q.QueueMemberIDs(ctx, store.QueueMemberIDsParams{WorkspaceID: row.WorkspaceID, QueueID: *row.QueueID})
	if err != nil {
		return err
	}
	return s.tell(ctx, tx, row, told, NoticeQueued, ids)
}

func (s *Service) notify(ctx context.Context, tx pgx.Tx, row store.Task, kind string, users []uuid.UUID) error {
	if s.opts.Notifier == nil || len(users) == 0 {
		return nil
	}
	return s.opts.Notifier.TaskNotify(ctx, tx, Notice{WorkspaceID: row.WorkspaceID, TaskID: row.ID, Kind: kind, UserIDs: users})
}

// changed tells clients to fetch the task and the list again; it told
// nobody. actor is nil for the AI bot.
func changed(ctx context.Context, tx pgx.Tx, row store.Task, actor *uuid.UUID, assigned bool) error {
	return event(ctx, tx, row, actor, assigned, false, nil)
}

// event is the task.changed of a change: whose turn it is now and whom the
// change told of what (ADR-0025, R2), besides the fields the panels of
// before read: assigned (a new first assignee) and unblocked (the task
// waits for nothing now, ADR-0022). Call it after the notices.
func event(ctx context.Context, tx pgx.Tx, row store.Task, actor *uuid.UUID, assigned, unblocked bool, told *notices) error {
	payload, err := eventPayload(ctx, store.New(tx), row, actor, told)
	if err != nil {
		return err
	}
	payload["assigned"], payload["unblocked"] = assigned, unblocked
	return outbox.Add(ctx, tx, row.WorkspaceID, "task.changed", payload)
}

// eventPayload holds the fields every task.changed carries: ids only.
func eventPayload(ctx context.Context, q *store.Queries, row store.Task, actor *uuid.UUID, told *notices) (map[string]any, error) {
	people, err := peopleOf(ctx, q, row.WorkspaceID, []uuid.UUID{row.ID})
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"task_id": row.ID, "project_id": row.ProjectID, "assignee_id": row.AssigneeID, "actor_id": actor,
		"turn": orEmpty(Turn(row.Status, people[row.ID])), "notified": told.list(),
	}, nil
}

// projectChanged tells clients to fetch the projects again.
func projectChanged(ctx context.Context, tx pgx.Tx, workspaceID, projectID uuid.UUID) error {
	return outbox.Add(ctx, tx, workspaceID, "task.project_changed", map[string]any{"project_id": projectID})
}

// taskRef is the KEY-N of a stored task.
func taskRef(ctx context.Context, q *store.Queries, row store.Task) (string, error) {
	p, err := q.GetProject(ctx, store.GetProjectParams{WorkspaceID: row.WorkspaceID, ID: row.ProjectID})
	if err != nil {
		return "", err
	}
	return Ref(p.Key, row.Number), nil
}

// conversationChanged tells clients to fetch the conversation's tasks again.
func conversationChanged(ctx context.Context, tx pgx.Tx, workspaceID, conversationID uuid.UUID) error {
	return outbox.Add(ctx, tx, workspaceID, "conversation.tasks_changed", map[string]any{"conversation_id": conversationID})
}

// enabled refuses new tasks while the section is turned off.
func (s *Service) enabled(ctx context.Context, q *store.Queries, workspaceID uuid.UUID) error {
	row, err := q.GetSettings(ctx, workspaceID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if !row.Enabled {
		return ErrDisabled
	}
	return nil
}

func taskFrom(r store.Task) Task {
	return Task{
		ID: r.ID, ProjectID: r.ProjectID, Number: r.Number, QueueID: r.QueueID, TopicID: r.TopicID, Title: r.Title, Body: r.Body, Status: r.Status, Priority: r.Priority,
		AssigneeID: r.AssigneeID, CreatedBy: r.CreatedBy, CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt, ClosedAt: r.ClosedAt,
		StatusChangedAt: r.StatusChangedAt, BlockedReason: r.BlockedReason, Version: r.Version,
		DueOn: timeOf(r.DueOn), StartOn: timeOf(r.StartOn), Kind: r.Kind, EpicID: r.EpicID,
	}
}

func activityFrom(r store.TaskActivity) Activity {
	out := Activity{ID: r.ID, ActorID: r.ActorID, Kind: r.Kind, CreatedAt: r.CreatedAt}
	if r.Body != nil {
		out.Body = *r.Body
	}
	var meta struct {
		From           *string     `json:"from"`
		To             *string     `json:"to"`
		Fields         []string    `json:"fields"`
		ConversationID *uuid.UUID  `json:"conversation_id"`
		Added          int         `json:"added"`
		Removed        int         `json:"removed"`
		TagsAdded      []uuid.UUID `json:"tags_added"`
		TagsRemoved    []uuid.UUID `json:"tags_removed"`
		Link           string      `json:"link"`
		TaskID         *uuid.UUID  `json:"task_id"`
		Ref            string      `json:"ref"`
		Role           string      `json:"role"`
		PeopleAdded    []uuid.UUID `json:"people_added"`
		PeopleRemoved  []uuid.UUID `json:"people_removed"`
	}
	if json.Unmarshal(r.Meta, &meta) == nil {
		out.FilesAdded, out.FilesRemoved = meta.Added, meta.Removed
		out.TagsAdded, out.TagsRemoved = meta.TagsAdded, meta.TagsRemoved
		if meta.From != nil {
			out.From = *meta.From
		}
		if meta.To != nil {
			out.To = *meta.To
		}
		out.Fields, out.ConversationID = meta.Fields, meta.ConversationID
		out.Link, out.LinkTaskID, out.LinkRef = meta.Link, meta.TaskID, meta.Ref
		out.Role, out.PeopleAdded, out.PeopleRemoved = meta.Role, meta.PeopleAdded, meta.PeopleRemoved
	}
	return out
}

// hideLinks clears the refs of the link lines whose other task the viewer
// does not see, or that is gone.
func hideLinks(ctx context.Context, q *store.Queries, workspaceID uuid.UUID, v Viewer, lines []Activity) error {
	var ids []uuid.UUID
	for _, a := range lines {
		if a.LinkTaskID != nil {
			ids = append(ids, *a.LinkTaskID)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	seen, err := q.VisibleTaskIDs(ctx, store.VisibleTaskIDsParams{WorkspaceID: workspaceID, Ids: ids, Viewer: v.UserID, SeeAll: v.All})
	if err != nil {
		return err
	}
	for i, a := range lines {
		if a.LinkTaskID != nil && !slices.Contains(seen, *a.LinkTaskID) {
			lines[i].LinkRef = ""
		}
	}
	return nil
}

func sameText(a, b *string) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func sameID(a, b *uuid.UUID) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

// likeEscape escapes the wildcards of ILIKE in a search query.
func likeEscape(s string) string {
	return strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(s)
}
