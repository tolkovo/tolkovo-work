package tasks

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/tolkovo/tolkovo/apps/server/internal/tasks/store"
)

// People of a task by role (ADR-0025).

// The roles of a task.
const (
	// RoleReporter (постановщик) set the task; the author by default.
	RoleReporter = "reporter"
	// RoleAssignee (исполнитель) does it.
	RoleAssignee = "assignee"
	// RoleTester (тестировщик) checks it on review.
	RoleTester = "tester"
	// RoleResponsible (ответственный) answers for the due date.
	RoleResponsible = "responsible"
)

// Roles are the roles in the order the API and the feed list them.
var Roles = []string{RoleReporter, RoleAssignee, RoleTester, RoleResponsible}

// MaxPeople bounds the people of one role.
const MaxPeople = 10

// What else a notice is about (Notice.Kind), besides NoticeAssigned for a
// new assignee.
const (
	// NoticeReporter, NoticeTester, NoticeResponsible: the member was put in
	// that role.
	NoticeReporter    = "reporter"
	NoticeTester      = "tester"
	NoticeResponsible = "responsible"
	// NoticeReview: the task came to the member for checking.
	NoticeReview = "review"
	// NoticeReturned: the check failed and the task came back to work.
	NoticeReturned = "returned"
)

// People are the people of a task by role, each in the order they came.
type People struct {
	Reporter    []uuid.UUID
	Assignee    []uuid.UUID
	Tester      []uuid.UUID
	Responsible []uuid.UUID
}

// Of returns the people of a role.
func (p People) Of(role string) []uuid.UUID {
	switch role {
	case RoleReporter:
		return p.Reporter
	case RoleAssignee:
		return p.Assignee
	case RoleTester:
		return p.Tester
	case RoleResponsible:
		return p.Responsible
	}
	return nil
}

func (p *People) set(role string, ids []uuid.UUID) {
	switch role {
	case RoleReporter:
		p.Reporter = ids
	case RoleAssignee:
		p.Assignee = ids
	case RoleTester:
		p.Tester = ids
	case RoleResponsible:
		p.Responsible = ids
	}
}

// PeopleChange replaces the people of the roles that are set; a nil role
// stays as it is, an empty one is cleared.
type PeopleChange struct {
	Reporter    *[]uuid.UUID
	Assignee    *[]uuid.UUID
	Tester      *[]uuid.UUID
	Responsible *[]uuid.UUID
}

func (c PeopleChange) of(role string) *[]uuid.UUID {
	switch role {
	case RoleReporter:
		return c.Reporter
	case RoleAssignee:
		return c.Assignee
	case RoleTester:
		return c.Tester
	case RoleResponsible:
		return c.Responsible
	}
	return nil
}

// validPeople checks the size of each role and that nobody is in a role
// twice.
func validPeople(c *PeopleChange) error {
	if c == nil {
		return nil
	}
	for _, role := range Roles {
		ids := c.of(role)
		if ids == nil {
			continue
		}
		if len(*ids) > MaxPeople {
			return fmt.Errorf("%w: at most %d people in a role", ErrInvalid, MaxPeople)
		}
		for i, id := range *ids {
			if id == uuid.Nil || slices.Contains((*ids)[:i], id) {
				return fmt.Errorf("%w: people of a role must be unique members", ErrInvalid)
			}
		}
	}
	return nil
}

// Turn is whose turn it is with the task (ADR-0025): the assignees while it
// is open, in progress or verified, the testers on review or the reporters
// when it has none; nobody's when it is closed. task_mine in SQL says the
// same.
func Turn(status string, p People) []uuid.UUID {
	switch status {
	case StatusOpen, StatusInProgress, StatusVerified:
		return p.Assignee
	case StatusReview:
		if len(p.Tester) > 0 {
			return p.Tester
		}
		return p.Reporter
	}
	return nil
}

// dueRecipients are told about the due date: the assignees and the
// responsible, each once.
func dueRecipients(p People) []uuid.UUID {
	out := slices.Clone(p.Assignee)
	for _, id := range p.Responsible {
		if !slices.Contains(out, id) {
			out = append(out, id)
		}
	}
	return out
}

func firstOf(ids []uuid.UUID) *uuid.UUID {
	if len(ids) == 0 {
		return nil
	}
	id := ids[0]
	return &id
}

// peopleOf reads the people of tasks in one query.
func peopleOf(ctx context.Context, q *store.Queries, workspaceID uuid.UUID, ids []uuid.UUID) (map[uuid.UUID]People, error) {
	out := make(map[uuid.UUID]People, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := q.PeopleOfTasks(ctx, store.PeopleOfTasksParams{WorkspaceID: workspaceID, TaskIds: ids})
	if err != nil {
		return nil, err
	}
	for _, r := range rows {
		p := out[r.TaskID]
		p.set(r.Role, append(p.Of(r.Role), r.UserID))
		out[r.TaskID] = p
	}
	return out, nil
}

// fillPeople writes the people and the turn of a page of tasks.
func fillPeople(ctx context.Context, q *store.Queries, workspaceID uuid.UUID, items []Task) error {
	ids := make([]uuid.UUID, len(items))
	for i := range items {
		ids[i] = items[i].ID
	}
	people, err := peopleOf(ctx, q, workspaceID, ids)
	if err != nil {
		return err
	}
	for i := range items {
		p := people[items[i].ID]
		items[i].People = People{
			Reporter: orEmpty(p.Reporter), Assignee: orEmpty(p.Assignee), Tester: orEmpty(p.Tester), Responsible: orEmpty(p.Responsible),
		}
		items[i].Turn = orEmpty(Turn(items[i].Status, p))
	}
	return nil
}

func orEmpty(ids []uuid.UUID) []uuid.UUID {
	if ids == nil {
		return []uuid.UUID{}
	}
	return ids
}

// roleDiff is who joined and who left a role in a change.
type roleDiff struct {
	role           string
	added, removed []uuid.UUID
}

// peopleWrite is a change of people being written: the task's people
// before and after, and the roles that changed.
type peopleWrite struct {
	before, after People
	diffs         []roleDiff
}

// setPeople applies change to the stored people of the task (cur): it
// checks that the newcomers are active members of the workspace and, when
// checkProject, of a project closed to the team, then writes the rows.
// Newcomers come after the people who stay, in the order of their ids.
func setPeople(
	ctx context.Context, q *store.Queries, row store.Task, cur People, change PeopleChange, actor *uuid.UUID, now time.Time, checkProject bool,
) (peopleWrite, error) {
	w := peopleWrite{before: cur, after: cur}
	var added []uuid.UUID
	for _, role := range Roles {
		want := change.of(role)
		if want == nil {
			continue
		}
		have := cur.Of(role)
		d := roleDiff{role: role}
		var next []uuid.UUID
		for _, id := range have {
			if slices.Contains(*want, id) {
				next = append(next, id)
			} else {
				d.removed = append(d.removed, id)
			}
		}
		for _, id := range *want {
			if !slices.Contains(have, id) {
				d.added = append(d.added, id)
			}
		}
		if len(d.added)+len(d.removed) == 0 {
			continue
		}
		slices.SortFunc(d.added, func(a, b uuid.UUID) int { return slices.Compare(a[:], b[:]) })
		w.after.set(role, append(next, d.added...))
		w.diffs = append(w.diffs, d)
		for _, id := range d.added {
			if !slices.Contains(added, id) {
				added = append(added, id)
			}
		}
	}
	if len(added) > 0 {
		members, err := q.ActiveMembersAmong(ctx, store.ActiveMembersAmongParams{WorkspaceID: row.WorkspaceID, UserIds: added})
		if err != nil {
			return w, err
		}
		if len(members) != len(added) {
			return w, fmt.Errorf("%w: a person of the task is not a member of the workspace", ErrMember)
		}
		if checkProject {
			for _, id := range added {
				if err := checkAssignee(ctx, q, row.WorkspaceID, row.ProjectID, &id); err != nil {
					return w, err
				}
			}
		}
	}
	for _, d := range w.diffs {
		if len(d.removed) > 0 {
			if err := q.RemovePeople(ctx, store.RemovePeopleParams{WorkspaceID: row.WorkspaceID, TaskID: row.ID, Role: d.role, UserIds: d.removed}); err != nil {
				return w, err
			}
		}
		if len(d.added) > 0 {
			if err := q.AddPeople(ctx, store.AddPeopleParams{
				WorkspaceID: row.WorkspaceID, TaskID: row.ID, Role: d.role, UserIds: d.added, AddedAt: now, AddedBy: actor,
			}); err != nil {
				return w, err
			}
		}
	}
	return w, nil
}

// notices collects what one change tells whom (ADR-0025, R2): a member
// gets one notice, the first; those skipped (the actor) get none. The
// task.changed event carries the list, so each panel shows its member's.
type notices struct {
	skip map[uuid.UUID]bool
	sent []Told
}

// Told is one notice of a change: the member and what it is about.
type Told struct {
	UserID uuid.UUID `json:"user_id"`
	Kind   string    `json:"kind"`
}

// newNotices leaves skip out of the notices; uuid.Nil (the bot) skips nobody.
func newNotices(skip ...uuid.UUID) *notices {
	n := &notices{skip: map[uuid.UUID]bool{}}
	for _, id := range skip {
		if id != uuid.Nil {
			n.skip[id] = true
		}
	}
	return n
}

// take marks those of ids not told yet as told of kind and returns them.
func (n *notices) take(kind string, ids []uuid.UUID) []uuid.UUID {
	var out []uuid.UUID
	for _, id := range ids {
		if n.skip[id] {
			continue
		}
		n.skip[id] = true
		n.sent = append(n.sent, Told{UserID: id, Kind: kind})
		out = append(out, id)
	}
	return out
}

// list is what the event carries; empty, never nil.
func (n *notices) list() []Told {
	if n == nil || n.sent == nil {
		return []Told{}
	}
	return n.sent
}

// tell sends kind to those of ids the change has not told yet.
func (s *Service) tell(ctx context.Context, tx pgx.Tx, row store.Task, told *notices, kind string, ids []uuid.UUID) error {
	return s.notify(ctx, tx, row, kind, told.take(kind, ids))
}

// roleNotice is the notice of a member put in a role.
var roleNotice = map[string]string{
	RoleReporter: NoticeReporter, RoleAssignee: NoticeAssigned, RoleTester: NoticeTester, RoleResponsible: NoticeResponsible,
}

// recordPeople writes a feed line for each role that changed and tells
// the newcomers of an open task; told skips the actor and tells a member
// once a change.
func (s *Service) recordPeople(
	ctx context.Context, tx pgx.Tx, q *store.Queries, row store.Task, w peopleWrite, actor *uuid.UUID, told *notices,
) error {
	for _, d := range w.diffs {
		meta := map[string]any{"role": d.role, "people_added": orEmpty(d.added), "people_removed": orEmpty(d.removed)}
		if _, err := s.addActivity(ctx, q, row, actor, "people", nil, meta); err != nil {
			return err
		}
		if closed(row.Status) {
			continue
		}
		if err := s.tell(ctx, tx, row, told, roleNotice[d.role], d.added); err != nil {
			return err
		}
	}
	return nil
}

// notifyTurn tells the people whose turn came with a change of status:
// the checkers when the task goes to review, the assignees when it comes
// back to work from review or verified. The actor and those told already
// are left out.
func (s *Service) notifyTurn(ctx context.Context, tx pgx.Tx, from, to string, row store.Task, p People, told *notices) error {
	var kind string
	switch {
	case to == StatusReview && from != StatusReview:
		kind = NoticeReview
	case to == StatusInProgress && (from == StatusReview || from == StatusVerified):
		kind = NoticeReturned
	default:
		return nil
	}
	return s.tell(ctx, tx, row, told, kind, Turn(to, p))
}

// sameSet reports whether a and b hold the same ids.
func sameSet(a, b []uuid.UUID) bool {
	if len(a) != len(b) {
		return false
	}
	for _, id := range a {
		if !slices.Contains(b, id) {
			return false
		}
	}
	return true
}
