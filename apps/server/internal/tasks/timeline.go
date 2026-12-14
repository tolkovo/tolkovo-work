package tasks

import (
	"context"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/tolkovo/tolkovo/apps/server/internal/tasks/store"
)

const (
	// TimelineLimit is how many tasks the Gantt chart shows at most
	// (ADR-0024).
	TimelineLimit = 500
	// MaxTimelineDays is the widest window of the chart.
	MaxTimelineDays = 366
)

// TimelineFilter is the window of the Gantt chart and the board's filters.
type TimelineFilter struct {
	// From and To are the first and the last day of the window, at
	// midnight UTC (ParseDue).
	From, To time.Time
	// All adds the closed tasks to the open ones.
	All bool
	// The rest narrows the chart like BoardFilter narrows the board; EpicID
	// keeps the epic as well as its tasks.
	Viewer     Viewer
	ProjectID  *uuid.UUID
	AssigneeID *uuid.UUID
	Unassigned bool
	PersonFilter
	QueueID *uuid.UUID
	NoQueue bool
	TopicID *uuid.UUID
	NoTopic bool
	TagID   *uuid.UUID
	Blocked *bool
	EpicID  *uuid.UUID
	NoEpic  bool
	Query   string
}

// BlockLink is a blocks link between two tasks of the chart: From blocks
// To.
type BlockLink struct {
	From, To uuid.UUID
}

// Timeline is the Gantt chart: its tasks, the blocks links among them, the
// workspace's today and whether there were more tasks than TimelineLimit.
type Timeline struct {
	Tasks     []Task
	Links     []BlockLink
	Today     time.Time
	Truncated bool
}

// Timeline returns the tasks and epics with a due date whose bar, from
// their start or the day they were created to the due date, touches the
// window, in the order of their due dates, with the blocks links between
// them (ADR-0024).
func (s *Service) Timeline(ctx context.Context, workspaceID uuid.UUID, f TimelineFilter) (Timeline, error) {
	if err := f.valid(); err != nil {
		return Timeline{}, err
	}
	if f.To.Before(f.From) {
		return Timeline{}, fmt.Errorf("%w: the window ends before it starts", ErrInvalid)
	}
	if days := int(f.To.Sub(f.From).Hours()/24) + 1; days > MaxTimelineDays {
		return Timeline{}, fmt.Errorf("%w: the window is at most %d days", ErrInvalid, MaxTimelineDays)
	}
	if utf8.RuneCountInString(f.Query) > 100 || !validText(f.Query) {
		return Timeline{}, fmt.Errorf("%w: query must be at most 100 characters", ErrInvalid)
	}
	out := Timeline{Tasks: []Task{}, Links: []BlockLink{}}
	err := s.db.InTenantTx(ctx, workspaceID, func(tx pgx.Tx) error {
		q := store.New(tx)
		now, err := s.localNow(ctx, q, workspaceID)
		if err != nil {
			return err
		}
		out.Today = time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
		refID, err := s.refQuery(ctx, q, workspaceID, f.Query)
		if err != nil {
			return err
		}
		rows, err := q.TimelineTasks(ctx, store.TimelineTasksParams{
			WorkspaceID: workspaceID, FromDay: dateOf(&f.From), ToDay: dateOf(&f.To), AllStates: f.All,
			ProjectID: f.ProjectID, Viewer: f.Viewer.UserID, SeeAll: f.Viewer.All,
			AssigneeID: f.AssigneeID, Unassigned: f.Unassigned, Mine: f.Mine, Person: f.Person, PersonRole: textOf(f.PersonRole), QueueID: f.QueueID, NoQueue: f.NoQueue, TopicID: f.TopicID, NoTopic: f.NoTopic,
			Blocked: boolOf(f.Blocked), EpicID: f.EpicID, NoEpic: f.NoEpic, TagID: f.TagID,
			Query: likeEscape(strings.TrimSpace(f.Query)), RefID: refID, Lim: TimelineLimit + 1,
		})
		if err != nil {
			return err
		}
		if len(rows) > TimelineLimit {
			rows, out.Truncated = rows[:TimelineLimit], true
		}
		ids := make([]uuid.UUID, 0, len(rows))
		for _, r := range rows {
			out.Tasks = append(out.Tasks, taskFrom(r))
			ids = append(ids, r.ID)
		}
		if len(ids) == 0 {
			return nil
		}
		if err := s.fillLists(ctx, q, workspaceID, f.Viewer, out.Tasks); err != nil {
			return err
		}
		links, err := q.BlocksAmong(ctx, store.BlocksAmongParams{WorkspaceID: workspaceID, Ids: ids})
		if err != nil {
			return err
		}
		for _, l := range links {
			out.Links = append(out.Links, BlockLink{From: l.FromTaskID, To: l.ToTaskID})
		}
		return nil
	})
	if err != nil {
		return Timeline{}, dbError(err, "timeline")
	}
	return out, nil
}
