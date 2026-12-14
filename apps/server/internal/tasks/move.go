package tasks

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/tolkovo/tolkovo/apps/server/internal/tasks/store"
)

// Moving a task to another project (ADR-0022, P4).

// Move is where a task goes: the project, its queue there (nil: none) and
// its assignee there (nil: none): when it is not the first assignee now, it
// becomes the only one; the same keeps the assignees (ADR-0025). A person of
// the task who does not work in a project closed to the team is refused,
// unless AddAssignee asks to add them all to it, which only a viewer who
// sees every project (tasks.manage) may.
type Move struct {
	ProjectID   uuid.UUID
	QueueID     *uuid.UUID
	AssigneeID  *uuid.UUID
	AddAssignee bool
	Version     int32
}

// Move puts the task in another project under its next number. The old ref
// stays an alias, so CRM-46 still opens what is APP-19 now; conversations,
// links, comments, files, tags, status, priority, the due date and the
// block stay with the task; it leaves its epic, and an epic with tasks does
// not move (ErrEpicHasTasks). The viewer must work in the target project or see every
// project.
func (s *Service) Move(ctx context.Context, workspaceID uuid.UUID, v Viewer, taskID uuid.UUID, in Move) (Task, error) {
	var out Task
	err := s.db.InTenantTx(ctx, workspaceID, func(tx pgx.Tx) error {
		q := store.New(tx)
		cur, err := q.GetTaskForUpdate(ctx, store.GetTaskForUpdateParams{WorkspaceID: workspaceID, ID: taskID})
		if err != nil {
			return err
		}
		if cur.Version != in.Version {
			return ErrConflict
		}
		if cur.ProjectID == in.ProjectID {
			return fmt.Errorf("%w: the task is in this project already", ErrInvalid)
		}
		// An epic goes alone; its tasks stay in their project (ADR-0023).
		if cur.Kind == KindEpic {
			n, err := q.CountSubtasks(ctx, store.CountSubtasksParams{WorkspaceID: workspaceID, EpicID: &taskID})
			if err != nil {
				return err
			}
			if n > 0 {
				return ErrEpicHasTasks
			}
		}
		from, err := q.GetProject(ctx, store.GetProjectParams{WorkspaceID: workspaceID, ID: cur.ProjectID})
		if err != nil {
			return err
		}
		to, err := s.taskProject(ctx, q, workspaceID, &v, &in.ProjectID)
		if err != nil {
			return err
		}
		if err := checkQueue(ctx, q, workspaceID, to.ID, in.QueueID); err != nil {
			return err
		}
		all, err := peopleOf(ctx, q, workspaceID, []uuid.UUID{taskID})
		if err != nil {
			return err
		}
		var change PeopleChange
		if !sameID(in.AssigneeID, firstOf(all[taskID].Assignee)) {
			ids := []uuid.UUID{}
			if in.AssigneeID != nil {
				ids = append(ids, *in.AssigneeID)
			}
			change.Assignee = &ids
		}
		actor := v.UserID
		written, err := setPeople(ctx, q, cur, all[taskID], change, &actor, s.now(), false)
		if err != nil {
			return err
		}
		if err := s.movePeople(ctx, q, workspaceID, v, to.ID, written.after, in.AddAssignee); err != nil {
			return err
		}
		n, err := q.NextProjectNumber(ctx, store.NextProjectNumberParams{WorkspaceID: workspaceID, ID: to.ID})
		if err != nil {
			return err
		}
		if err := q.InsertRefAlias(ctx, store.InsertRefAliasParams{
			WorkspaceID: workspaceID, ProjectID: cur.ProjectID, Number: cur.Number, TaskID: taskID, CreatedAt: s.now(),
		}); err != nil {
			return err
		}
		row, err := q.MoveTask(ctx, store.MoveTaskParams{
			ProjectID: to.ID, Number: n, QueueID: in.QueueID, AssigneeID: firstOf(written.after.Assignee), UpdatedAt: s.now(),
			KeepDueNotice: keepDueNotice(cur, cur.DueOn, written), WorkspaceID: workspaceID, ID: taskID,
		})
		if err != nil {
			return err
		}
		meta := map[string]any{"from": Ref(from.Key, cur.Number), "to": Ref(to.Key, n)}
		if _, err := s.addActivity(ctx, q, row, &actor, "moved", nil, meta); err != nil {
			return err
		}
		// The people and queue lines, the newcomers' notices and the event;
		// a task left without an assignee is news to its new queue.
		told := newNotices(actor)
		if err := s.recordPeople(ctx, tx, q, row, written, &actor, told); err != nil {
			return err
		}
		if err := s.recordChanges(ctx, tx, q, cur, row, actor); err != nil {
			return err
		}
		if len(written.after.Assignee) == 0 && !closed(row.Status) {
			if err := s.notifyQueue(ctx, tx, q, row, told); err != nil {
				return err
			}
		}
		if err := event(ctx, tx, row, &actor, assignedNow(cur, row), false, told); err != nil {
			return err
		}
		if out, err = loadTask(ctx, q, workspaceID, taskID); err != nil {
			return err
		}
		items := []Task{out}
		err = s.fillViewed(ctx, q, workspaceID, v, items)
		out = items[0]
		return err
	})
	if err != nil {
		return Task{}, dbError(err, "move task")
	}
	return out, nil
}

// movePeople checks the people of a moving task against its new project,
// adding the ones who do not work in it when asked and allowed.
func (s *Service) movePeople(ctx context.Context, q *store.Queries, workspaceID uuid.UUID, v Viewer, projectID uuid.UUID, p People, add bool) error {
	var outside []uuid.UUID
	for _, role := range Roles {
		for _, id := range p.Of(role) {
			if slices.Contains(outside, id) {
				continue
			}
			if err := checkAssignee(ctx, q, workspaceID, projectID, &id); errors.Is(err, ErrMember) {
				outside = append(outside, id)
			} else if err != nil {
				return err
			}
		}
	}
	if len(outside) == 0 {
		return nil
	}
	if !add {
		return fmt.Errorf("%w: a person of the task is not a member of the project", ErrMember)
	}
	if !v.All {
		return fmt.Errorf("%w: only who manages tasks adds members to a project", ErrInvalid)
	}
	return s.setProjectMembers(ctx, q, workspaceID, projectID, outside)
}
