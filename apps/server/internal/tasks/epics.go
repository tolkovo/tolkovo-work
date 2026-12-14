package tasks

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/tolkovo/tolkovo/apps/server/internal/tasks/store"
)

// Due dates and epics (ADR-0023).

// Kinds of a task: an epic gathers tasks of its project, one level deep.
const (
	KindTask = "task"
	KindEpic = "epic"
)

// MaxSubtasks bounds the tasks of one epic.
const MaxSubtasks = 200

// ErrEpicHasTasks means an epic with tasks may not become a task or leave its
// project.
var ErrEpicHasTasks = errors.New("tasks: the epic has tasks")

// Bounds of a due date, those of the column's check.
var (
	minDue = time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)
	maxDue = time.Date(2100, 12, 31, 0, 0, 0, 0, time.UTC)
)

// EpicRef is the epic of a task as a viewer sees it: Ref and Title are ""
// when they do not see the epic.
type EpicRef struct {
	ID    uuid.UUID
	Ref   string
	Title string
}

// Progress is how many tasks an epic has and how many of them are closed.
type Progress struct {
	Total  int64
	Closed int64
}

// ParseDue reads a due date, YYYY-MM-DD; "" is no date (nil).
func ParseDue(s string) (*time.Time, error) {
	if s == "" {
		return nil, nil
	}
	d, err := time.Parse(time.DateOnly, s)
	if err != nil || d.Before(minDue) || d.After(maxDue) {
		return nil, fmt.Errorf("%w: due date must be a day from 2000-01-01 to 2100-12-31 as YYYY-MM-DD", ErrInvalid)
	}
	return &d, nil
}

// ParseStart reads the start of a task as ParseDue reads a due date
// (ADR-0024).
func ParseStart(s string) (*time.Time, error) {
	d, err := ParseDue(s)
	if err != nil {
		return nil, fmt.Errorf("%w: start date must be a day from 2000-01-01 to 2100-12-31 as YYYY-MM-DD", ErrInvalid)
	}
	return d, nil
}

// checkStart refuses a start after the due date.
func checkStart(start, due *time.Time) error {
	if start != nil && due != nil && start.After(*due) {
		return fmt.Errorf("%w: the start may not be after the due date", ErrInvalid)
	}
	return nil
}

func validKind(k string) error {
	if k != KindTask && k != KindEpic {
		return fmt.Errorf("%w: kind must be task or epic", ErrInvalid)
	}
	return nil
}

func dateOf(t *time.Time) pgtype.Date {
	if t == nil {
		return pgtype.Date{}
	}
	return pgtype.Date{Time: *t, Valid: true}
}

func timeOf(d pgtype.Date) *time.Time {
	if !d.Valid {
		return nil
	}
	t := time.Date(d.Time.Year(), d.Time.Month(), d.Time.Day(), 0, 0, 0, 0, time.UTC)
	return &t
}

func sameDate(a, b pgtype.Date) bool {
	return a.Valid == b.Valid && (!a.Valid || a.Time.Equal(b.Time))
}

// dueText is a due date as the feed writes it; "" for none.
func dueText(d pgtype.Date) string {
	if t := timeOf(d); t != nil {
		return t.Format(time.DateOnly)
	}
	return ""
}

// localNow is the workspace's wall clock: its date is «today» of due dates.
func (s *Service) localNow(ctx context.Context, q *store.Queries, workspaceID uuid.UUID) (time.Time, error) {
	ts, err := q.WorkspaceClock(ctx, store.WorkspaceClockParams{At: s.now(), WorkspaceID: workspaceID})
	if err != nil {
		return time.Time{}, fmt.Errorf("workspace clock: %w", err)
	}
	return ts.Time, nil
}

// dayOf is the date of a wall clock time, at midnight UTC.
func dayOf(t time.Time) time.Time {
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
}

// dueFilter returns the bounds of a due filter of lists and the board:
// today and the last day of «soon».
func (s *Service) dueFilter(ctx context.Context, q *store.Queries, workspaceID uuid.UUID, due string) (pgtype.Date, pgtype.Date, error) {
	switch due {
	case "":
		return pgtype.Date{}, pgtype.Date{}, nil
	case "overdue", "soon", "none":
	default:
		return pgtype.Date{}, pgtype.Date{}, fmt.Errorf("%w: due must be overdue, soon or none", ErrInvalid)
	}
	now, err := s.localNow(ctx, q, workspaceID)
	if err != nil {
		return pgtype.Date{}, pgtype.Date{}, err
	}
	today := dayOf(now)
	tomorrow := today.AddDate(0, 0, 1)
	return dateOf(&today), dateOf(&tomorrow), nil
}

// fillViewed fills what a viewer reads of tasks besides the row: what they
// wait for, their epics and the progress of epics, and how many days are
// left until they are due.
func (s *Service) fillViewed(ctx context.Context, q *store.Queries, workspaceID uuid.UUID, v Viewer, items []Task) error {
	if len(items) == 0 {
		return nil
	}
	if err := fillWaiting(ctx, q, workspaceID, v, items); err != nil {
		return err
	}
	if err := fillEpics(ctx, q, workspaceID, v, items); err != nil {
		return err
	}
	if err := fillPeople(ctx, q, workspaceID, items); err != nil {
		return err
	}
	now, err := s.localNow(ctx, q, workspaceID)
	if err != nil {
		return err
	}
	fillDue(items, dayOf(now))
	return nil
}

// fillDue writes DueInDays of the open tasks with a due date.
func fillDue(items []Task, today time.Time) {
	for i := range items {
		items[i].DueInDays = nil
		if items[i].DueOn == nil || items[i].ClosedAt != nil {
			continue
		}
		n := int(items[i].DueOn.Sub(today).Hours() / 24)
		items[i].DueInDays = &n
	}
}

// fillEpics writes the epics of tasks, hidden ones by id only, and the
// progress of epics, in two queries for the page.
func fillEpics(ctx context.Context, q *store.Queries, workspaceID uuid.UUID, v Viewer, items []Task) error {
	var epicIDs, parentIDs []uuid.UUID
	for i := range items {
		items[i].Epic, items[i].Progress = nil, nil
		if items[i].Kind == KindEpic {
			epicIDs = append(epicIDs, items[i].ID)
			items[i].Progress = &Progress{}
		}
		if items[i].EpicID != nil && !slices.Contains(parentIDs, *items[i].EpicID) {
			parentIDs = append(parentIDs, *items[i].EpicID)
		}
	}
	if len(parentIDs) > 0 {
		rows, err := q.EpicsOf(ctx, store.EpicsOfParams{Viewer: v.UserID, SeeAll: v.All, WorkspaceID: workspaceID, Ids: parentIDs})
		if err != nil {
			return err
		}
		refs := make(map[uuid.UUID]EpicRef, len(rows))
		for _, r := range rows {
			e := EpicRef{ID: r.ID}
			if r.Visible {
				e.Ref, e.Title = Ref(r.ProjectKey, r.Number), r.Title
			}
			refs[r.ID] = e
		}
		for i := range items {
			if items[i].EpicID == nil {
				continue
			}
			if e, ok := refs[*items[i].EpicID]; ok {
				items[i].Epic = &e
			}
		}
	}
	if len(epicIDs) == 0 {
		return nil
	}
	rows, err := q.EpicProgress(ctx, store.EpicProgressParams{WorkspaceID: workspaceID, EpicIds: epicIDs})
	if err != nil {
		return err
	}
	for _, r := range rows {
		for i := range items {
			if items[i].ID == r.EpicID {
				items[i].Progress = &Progress{Total: r.Total, Closed: r.Closed}
			}
		}
	}
	return nil
}

// checkEpic checks that epicID can take a task of projectID by the viewer:
// an epic of that project they see, with room for one more task, locked
// until the change is committed. It is ErrInvalid otherwise; v nil (the AI
// bot) sees every epic.
func checkEpic(ctx context.Context, q *store.Queries, workspaceID uuid.UUID, v *Viewer, projectID, epicID uuid.UUID) error {
	epic, err := q.GetEpicForShare(ctx, store.GetEpicForShareParams{WorkspaceID: workspaceID, ID: epicID})
	if errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("%w: unknown epic", ErrInvalid)
	}
	if err != nil {
		return err
	}
	if v != nil {
		seen, err := q.VisibleTaskIDs(ctx, store.VisibleTaskIDsParams{WorkspaceID: workspaceID, Ids: []uuid.UUID{epicID}, Viewer: v.UserID, SeeAll: v.All})
		if err != nil {
			return err
		}
		if len(seen) == 0 {
			return fmt.Errorf("%w: unknown epic", ErrInvalid)
		}
	}
	switch {
	case epic.Kind != KindEpic:
		return fmt.Errorf("%w: the task is not an epic", ErrInvalid)
	case epic.ProjectID != projectID:
		return fmt.Errorf("%w: the epic is in another project", ErrInvalid)
	}
	n, err := q.CountSubtasks(ctx, store.CountSubtasksParams{WorkspaceID: workspaceID, EpicID: &epicID})
	if err != nil {
		return err
	}
	if n >= MaxSubtasks {
		return fmt.Errorf("%w: an epic holds at most %d tasks", ErrInvalid, MaxSubtasks)
	}
	return nil
}

// epicChanged tells the clients of an epic that its progress may have
// changed: a task came in or left, or closed or opened.
func epicChanged(ctx context.Context, tx pgx.Tx, q *store.Queries, workspaceID uuid.UUID, epicID *uuid.UUID, actor *uuid.UUID) error {
	if epicID == nil {
		return nil
	}
	epic, err := q.GetTask(ctx, store.GetTaskParams{WorkspaceID: workspaceID, ID: *epicID})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	return changed(ctx, tx, epic, actor, false)
}

// recordEpicChanges writes the feed lines of a new due date, start, kind or epic,
// and tells the clients of the epics whose progress changed: the old and
// the new epic of a task that moved between them, its epic when it closed
// or opened.
func (s *Service) recordEpicChanges(ctx context.Context, tx pgx.Tx, q *store.Queries, cur, row store.Task, actor *uuid.UUID) error {
	if !sameDate(cur.DueOn, row.DueOn) {
		if _, err := s.addActivity(ctx, q, row, actor, "due", nil, map[string]any{"from": dueText(cur.DueOn), "to": dueText(row.DueOn)}); err != nil {
			return err
		}
	}
	if !sameDate(cur.StartOn, row.StartOn) {
		if _, err := s.addActivity(ctx, q, row, actor, "start", nil, map[string]any{"from": dueText(cur.StartOn), "to": dueText(row.StartOn)}); err != nil {
			return err
		}
	}
	if cur.Kind != row.Kind {
		if _, err := s.addActivity(ctx, q, row, actor, "kind", nil, map[string]any{"from": cur.Kind, "to": row.Kind}); err != nil {
			return err
		}
	}
	if !sameID(cur.EpicID, row.EpicID) {
		if _, err := s.addActivity(ctx, q, row, actor, "epic", nil, map[string]any{"from": cur.EpicID, "to": row.EpicID}); err != nil {
			return err
		}
		if err := epicChanged(ctx, tx, q, row.WorkspaceID, cur.EpicID, actor); err != nil {
			return err
		}
		return epicChanged(ctx, tx, q, row.WorkspaceID, row.EpicID, actor)
	}
	if closed(cur.Status) != closed(row.Status) {
		return epicChanged(ctx, tx, q, row.WorkspaceID, row.EpicID, actor)
	}
	return nil
}
