package tasks

import (
	"context"
	"fmt"
	"slices"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/tolkovo/tolkovo/apps/server/internal/tasks/store"
)

// HandOver gives the open tasks a member who leaves the team works on as an
// assignee to to, or to nobody when to is nil, as changes by actorID, takes
// the member out of every other role (ADR-0025), and out of the queues and
// the projects (ADR-0020, ADR-0022). It runs in the caller's tenant
// transaction tx; the caller checked that to may edit tasks.
func (s *Service) HandOver(ctx context.Context, tx pgx.Tx, workspaceID, actorID, userID uuid.UUID, to *uuid.UUID) error {
	q := store.New(tx)
	if err := q.RemoveQueueMember(ctx, store.RemoveQueueMemberParams{WorkspaceID: workspaceID, UserID: userID}); err != nil {
		return fmt.Errorf("hand over tasks: %w", err)
	}
	if err := q.RemoveProjectMember(ctx, store.RemoveProjectMemberParams{WorkspaceID: workspaceID, UserID: userID}); err != nil {
		return fmt.Errorf("hand over tasks: %w", err)
	}
	rows, err := q.LockOpenTasksOf(ctx, store.LockOpenTasksOfParams{WorkspaceID: workspaceID, UserID: userID})
	if err != nil {
		return fmt.Errorf("hand over tasks: %w", err)
	}
	ids := make([]uuid.UUID, len(rows))
	for i, r := range rows {
		ids[i] = r.ID
	}
	people, err := peopleOf(ctx, q, workspaceID, ids)
	if err != nil {
		return fmt.Errorf("hand over tasks: %w", err)
	}
	for _, cur := range rows {
		next := slices.DeleteFunc(slices.Clone(people[cur.ID].Assignee), func(id uuid.UUID) bool { return id == userID })
		if to != nil && !slices.Contains(next, *to) {
			next = append(next, *to)
		}
		// The one who takes over may work outside the project: the admin chose them.
		written, err := setPeople(ctx, q, cur, people[cur.ID], PeopleChange{Assignee: &next}, &actorID, s.now(), false)
		if err != nil {
			return fmt.Errorf("hand over tasks: %w", err)
		}
		row, err := q.SetTaskAssignee(ctx, store.SetTaskAssigneeParams{AssigneeID: firstOf(written.after.Assignee), UpdatedAt: s.now(), WorkspaceID: workspaceID, ID: cur.ID})
		if err != nil {
			return fmt.Errorf("hand over tasks: %w", err)
		}
		if err := s.recordPeople(ctx, tx, q, row, written, &actorID, map[uuid.UUID]bool{}); err != nil {
			return fmt.Errorf("hand over tasks: %w", err)
		}
		if err := changed(ctx, tx, row, &actorID, !sameID(cur.AssigneeID, row.AssigneeID) && row.AssigneeID != nil); err != nil {
			return fmt.Errorf("hand over tasks: %w", err)
		}
	}
	if err := q.RemovePersonEverywhere(ctx, store.RemovePersonEverywhereParams{WorkspaceID: workspaceID, UserID: userID}); err != nil {
		return fmt.Errorf("hand over tasks: %w", err)
	}
	return nil
}
