package api

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/tolkovo/tolkovo/apps/server/internal/api/oapi"
	"github.com/tolkovo/tolkovo/apps/server/internal/tenancy"
)

// noticeKinds lists the notices of a task as kind:member, member by name.
func noticeKinds(e *env, task uuid.UUID, name map[uuid.UUID]string) []string {
	var out []string
	for _, n := range e.notices.of(task) {
		for _, u := range n.UserIDs {
			out = append(out, n.Kind+":"+name[u])
		}
	}
	return out
}

// The people of a task (ADR-0025): roles of several members, whose turn it
// is by the status, the notices of a role and of a turn, and the legacy
// assignee_id beside them.
func TestTaskPeople_TurnAndNotices(t *testing.T) {
	in := setupInbox(t)
	op, opID := in.op, in.sop.User.Id
	dev, devID := in.joinAs(t, "dev@example.test", "dev-home", tenancy.RoleProgrammer)
	qa, qaID := in.joinAs(t, "qa@example.test", "qa-home", tenancy.RoleProgrammer)
	ownerID := in.so.User.Id
	name := map[uuid.UUID]string{opID: "op", devID: "dev", qaID: "qa", ownerID: "owner"}

	// The author is the reporter; the assignee is told and has the turn.
	task := decode[oapi.Task](t, op.do(http.MethodPost, "/api/v1/tasks", map[string]any{"title": "Кнопка оплаты", "assignee_id": devID}))
	if !slices.Equal(task.People.Reporter, []uuid.UUID{opID}) || !slices.Equal(task.People.Assignee, []uuid.UUID{devID}) ||
		len(task.People.Tester) != 0 || len(task.People.Responsible) != 0 || !slices.Equal(task.Turn, []uuid.UUID{devID}) {
		t.Fatalf("created: %+v turn %v", task.People, task.Turn)
	}
	if got := noticeKinds(in.e, task.Id, name); !slices.Equal(got, []string{"assigned:dev"}) {
		t.Fatalf("notices of a new task: %v", got)
	}
	base := "/api/v1/tasks/" + task.Id.String()
	put := func(c *client, cur oapi.Task, edit func(map[string]any)) oapi.Task {
		t.Helper()
		rec := c.do(http.MethodPut, base, taskUpdate(cur, edit))
		if rec.Code != http.StatusOK {
			t.Fatalf("update: %d %s", rec.Code, rec.Body)
		}
		return decode[oapi.Task](t, rec)
	}

	// Review without testers: the reporter checks it, the assignee stays.
	task = put(dev, task, func(b map[string]any) { b["status"] = "in_progress" })
	task = put(dev, task, func(b map[string]any) { b["status"] = "review" })
	if task.AssigneeId == nil || *task.AssigneeId != devID || !slices.Equal(task.Turn, []uuid.UUID{opID}) {
		t.Fatalf("review: assignee %v turn %v", task.AssigneeId, task.Turn)
	}
	// The check failed: back in progress, the assignee's turn again.
	task = put(op, task, func(b map[string]any) { b["status"] = "in_progress" })
	if !slices.Equal(task.Turn, []uuid.UUID{devID}) {
		t.Fatalf("returned: %v", task.Turn)
	}
	if got := noticeKinds(in.e, task.Id, name); !slices.Equal(got, []string{"assigned:dev", "review:op", "returned:dev"}) {
		t.Fatalf("turn notices: %v", got)
	}

	// A tester and a responsible: told of their role; review is the tester's.
	task = put(op, task, func(b map[string]any) {
		b["people"] = map[string]any{"tester": []uuid.UUID{qaID}, "responsible": []uuid.UUID{ownerID}}
	})
	if !slices.Equal(task.People.Tester, []uuid.UUID{qaID}) || !slices.Equal(task.People.Responsible, []uuid.UUID{ownerID}) {
		t.Fatalf("people: %+v", task.People)
	}
	task = put(dev, task, func(b map[string]any) { b["status"] = "review" })
	if !slices.Equal(task.Turn, []uuid.UUID{qaID}) {
		t.Fatalf("review with a tester: %v", task.Turn)
	}
	// The event of that change carries the turn and whom it told, and only one event.
	if n := in.e.ownerCount(`SELECT count(*) FROM outbox_events WHERE topic = 'task.changed' AND payload->>'task_id' = $1
		AND payload->'turn' = $2::jsonb AND payload->'notified' = $3::jsonb`, task.Id.String(),
		`["`+qaID.String()+`"]`, `[{"user_id":"`+qaID.String()+`","kind":"review"}]`); n != 1 {
		t.Fatalf("review event: %d", n)
	}
	task = put(qa, task, func(b map[string]any) { b["status"] = "verified" })
	if !slices.Equal(task.Turn, []uuid.UUID{devID}) {
		t.Fatalf("verified: %v", task.Turn)
	}
	want := []string{"assigned:dev", "review:op", "returned:dev", "tester:qa", "responsible:owner", "review:qa"}
	if got := noticeKinds(in.e, task.Id, name); !slices.Equal(got, want) {
		t.Fatalf("role notices: %v", got)
	}

	// Two assignees; the legacy field is the first of them.
	task = put(op, task, func(b map[string]any) { b["people"] = map[string]any{"assignee": []uuid.UUID{devID, qaID}} })
	if !slices.Equal(task.People.Assignee, []uuid.UUID{devID, qaID}) || *task.AssigneeId != devID ||
		!slices.Equal(task.Turn, []uuid.UUID{devID, qaID}) {
		t.Fatalf("two assignees: %+v %v %v", task.People, task.AssigneeId, task.Turn)
	}
	// assignee_id as read keeps them; another value replaces them; both at
	// once disagree.
	task = put(op, task, func(b map[string]any) { b["title"] = "Кнопка оплаты на iOS" })
	if len(task.People.Assignee) != 2 {
		t.Fatalf("assignee_id as read: %+v", task.People)
	}
	wantProblem(t, op.do(http.MethodPut, base, taskUpdate(task, func(b map[string]any) {
		b["assignee_id"] = ownerID
		b["people"] = map[string]any{"assignee": []uuid.UUID{devID}}
	})), http.StatusBadRequest, "invalid_request")
	task = put(op, task, func(b map[string]any) { b["assignee_id"] = qaID })
	if !slices.Equal(task.People.Assignee, []uuid.UUID{qaID}) {
		t.Fatalf("legacy assignee: %+v", task.People)
	}
	task = put(op, task, func(b map[string]any) { b["assignee_id"] = nil })
	if len(task.People.Assignee) != 0 || task.AssigneeId != nil || len(task.Turn) != 0 {
		t.Fatalf("legacy unassign: %+v %v", task.People, task.Turn)
	}

	// Bad people: too many, a stranger, both fields on create.
	eleven := make([]uuid.UUID, 11)
	for i := range eleven {
		eleven[i] = uuid.New()
	}
	wantProblem(t, op.do(http.MethodPut, base, taskUpdate(task, func(b map[string]any) { b["people"] = map[string]any{"tester": eleven} })),
		http.StatusBadRequest, "invalid_request")
	wantProblem(t, op.do(http.MethodPut, base, taskUpdate(task, func(b map[string]any) { b["people"] = map[string]any{"tester": []uuid.UUID{uuid.New()}} })),
		http.StatusBadRequest, "invalid_request")
	wantProblem(t, op.do(http.MethodPost, "/api/v1/tasks", map[string]any{
		"title": "x", "assignee_id": devID, "people": map[string]any{"assignee": []uuid.UUID{qaID}},
	}), http.StatusBadRequest, "invalid_request")

	// The feed has a line for each role changed.
	feed := decode[oapi.TaskActivityList](t, op.do(http.MethodGet, base+"/activity", nil)).Items
	var lines []string
	for _, a := range feed {
		if a.Kind != "people" {
			continue
		}
		var added, removed []string
		for _, id := range deref(a.PeopleAdded) {
			added = append(added, name[id])
		}
		for _, id := range deref(a.PeopleRemoved) {
			removed = append(removed, name[id])
		}
		lines = append(lines, fmt.Sprintf("%s+%s-%s", *a.Role, strings.Join(added, ","), strings.Join(removed, ",")))
	}
	// A new task records its people in the «created» line, not here.
	wantLines := []string{
		"tester+qa-", "responsible+owner-", "assignee+qa-", "assignee+-dev", "assignee+-qa",
	}
	if !slices.Equal(lines, wantLines) {
		t.Fatalf("feed: %v", lines)
	}

	// Closed, it is nobody's turn.
	task = put(op, task, func(b map[string]any) { b["status"] = "done" })
	if len(task.Turn) != 0 {
		t.Fatalf("closed: %v", task.Turn)
	}
}

// «Мои» (ADR-0025): the tasks whose turn is the caller's and those they
// answer for; person and role pick a member's tasks by role.
func TestTaskPeople_MineAndFilters(t *testing.T) {
	in := setupInbox(t)
	owner, op, opID := in.owner, in.op, in.sop.User.Id
	ownerID := in.so.User.Id
	_, devID := in.joinAs(t, "dev@example.test", "dev-home", tenancy.RoleProgrammer)

	create := func(title string, people map[string]any) oapi.Task {
		t.Helper()
		return decode[oapi.Task](t, owner.do(http.MethodPost, "/api/v1/tasks", map[string]any{"title": title, "people": people}))
	}
	mine := create("Моя", map[string]any{"assignee": []uuid.UUID{opID, devID}})
	review := create("На проверке у меня", map[string]any{"assignee": []uuid.UUID{devID}, "tester": []uuid.UUID{opID}})
	notYet := create("Проверю потом", map[string]any{"assignee": []uuid.UUID{devID}, "tester": []uuid.UUID{opID}})
	answer := create("Отвечаю", map[string]any{"assignee": []uuid.UUID{devID}, "responsible": []uuid.UUID{opID}})
	create("Чужая", map[string]any{"assignee": []uuid.UUID{devID}})
	decode[oapi.Task](t, owner.do(http.MethodPut, "/api/v1/tasks/"+review.Id.String(),
		taskUpdate(review, func(b map[string]any) { b["status"] = "review" })))

	titles := func(path string) []string {
		t.Helper()
		var out []string
		for _, x := range decode[oapi.TaskPage](t, op.do(http.MethodGet, path, nil)).Items {
			out = append(out, x.Title)
		}
		slices.Sort(out)
		return out
	}
	if got := titles("/api/v1/tasks?mine=true"); !slices.Equal(got, []string{mine.Title, review.Title, answer.Title}) {
		t.Fatalf("mine: %v", got)
	}
	if got := titles("/api/v1/tasks?person=" + opID.String()); !slices.Equal(got, []string{mine.Title, review.Title, answer.Title, notYet.Title}) {
		t.Fatalf("any role: %v", got)
	}
	if got := titles("/api/v1/tasks?person=" + opID.String() + "&role=tester"); !slices.Equal(got, []string{review.Title, notYet.Title}) {
		t.Fatalf("tester: %v", got)
	}
	// The assignee filter counts every assignee.
	if got := titles("/api/v1/tasks?assignee=me"); !slices.Equal(got, []string{mine.Title}) {
		t.Fatalf("assignee=me: %v", got)
	}
	if got := titles("/api/v1/tasks?person=" + ownerID.String() + "&role=reporter"); len(got) != 5 {
		t.Fatalf("the author reports: %v", got)
	}
	wantProblem(t, op.do(http.MethodGet, "/api/v1/tasks?role=tester", nil), http.StatusBadRequest, "invalid_request")
	wantProblem(t, op.do(http.MethodGet, "/api/v1/tasks/board?role=tester", nil), http.StatusBadRequest, "invalid_request")

	// The board and the timeline read the same filter.
	b := decode[oapi.TaskBoard](t, op.do(http.MethodGet, "/api/v1/tasks/board?mine=true", nil))
	if col := boardColumn(t, b, oapi.TaskStatusOpen); col.Count != 2 {
		t.Fatalf("board mine open: %+v", col)
	}
	if col := boardColumn(t, b, oapi.TaskStatusReview); col.Count != 1 || col.Items[0].Id != review.Id {
		t.Fatalf("board mine review: %+v", col)
	}

	// The summary counts «Мои».
	if s := decode[oapi.TaskSummary](t, op.do(http.MethodGet, "/api/v1/tasks/summary", nil)); s.AssignedOpen != 3 {
		t.Fatalf("summary: %+v", s)
	}
}

// In a closed project every person of a task is a member of it, and a
// person of a task sees it (ADR-0025).
func TestTaskPeople_ClosedProject(t *testing.T) {
	in := setupInbox(t)
	owner, op, opID := in.owner, in.op, in.sop.User.Id
	ownerID := in.so.User.Id
	crm := decode[oapi.TaskProject](t, owner.do(http.MethodPost, "/api/v1/task-projects",
		map[string]any{"name": "CRM", "key": "crm", "access": "members", "member_ids": []uuid.UUID{ownerID}}))

	wantProblem(t, owner.do(http.MethodPost, "/api/v1/tasks", map[string]any{
		"title": "Секрет", "project_id": crm.Id, "people": map[string]any{"tester": []uuid.UUID{opID}},
	}), http.StatusBadRequest, "invalid_request")
	task := decode[oapi.Task](t, owner.do(http.MethodPost, "/api/v1/tasks", map[string]any{"title": "Секрет", "project_id": crm.Id}))
	wantProblem(t, op.do(http.MethodGet, "/api/v1/tasks/"+task.Id.String(), nil), http.StatusNotFound, "not_found")

	// Made a member and a tester, then out of the project: the task stays theirs to see.
	decode[oapi.TaskProject](t, owner.do(http.MethodPut, "/api/v1/task-projects/"+crm.Id.String(),
		map[string]any{"name": "CRM", "access": "members", "member_ids": []uuid.UUID{ownerID, opID}}))
	task = decode[oapi.Task](t, owner.do(http.MethodPut, "/api/v1/tasks/"+task.Id.String(),
		taskUpdate(task, func(b map[string]any) { b["people"] = map[string]any{"tester": []uuid.UUID{opID}} })))
	decode[oapi.TaskProject](t, owner.do(http.MethodPut, "/api/v1/task-projects/"+crm.Id.String(),
		map[string]any{"name": "CRM", "access": "members", "member_ids": []uuid.UUID{ownerID}}))
	if got := decode[oapi.Task](t, op.do(http.MethodGet, "/api/v1/tasks/"+task.Id.String(), nil)); got.Id != task.Id {
		t.Fatalf("tester sees: %+v", got)
	}
}

// Moved to a closed project, every person of the task must work in it;
// add_assignee_to_project adds them all. A member who leaves hands their
// assignments to tasks_to and loses their other roles (ADR-0025).
func TestTaskPeople_MoveAndHandOver(t *testing.T) {
	in := setupInbox(t)
	owner, op, opID := in.owner, in.op, in.sop.User.Id
	ownerID := in.so.User.Id
	_, devID := in.joinAs(t, "dev@example.test", "dev-home", tenancy.RoleProgrammer)
	_, qaID := in.joinAs(t, "qa@example.test", "qa-home", tenancy.RoleProgrammer)

	task := decode[oapi.Task](t, op.do(http.MethodPost, "/api/v1/tasks", map[string]any{
		"title": "Отчёт", "people": map[string]any{"assignee": []uuid.UUID{opID, devID}, "tester": []uuid.UUID{qaID}},
	}))
	crm := decode[oapi.TaskProject](t, owner.do(http.MethodPost, "/api/v1/task-projects",
		map[string]any{"name": "CRM", "key": "crm", "access": "members", "member_ids": []uuid.UUID{ownerID, opID, devID}}))
	move := func(c *client, x oapi.Task, add bool) *httptest.ResponseRecorder {
		return c.do(http.MethodPost, "/api/v1/tasks/"+x.Id.String()+"/move", map[string]any{
			"version": x.Version, "project_id": crm.Id, "queue_id": nil, "assignee_id": x.AssigneeId, "add_assignee_to_project": add,
		})
	}
	// The tester does not work in CRM.
	wantProblem(t, move(owner, task, false), http.StatusBadRequest, "invalid_request")
	moved := decode[oapi.Task](t, move(owner, task, true))
	if moved.ProjectId != crm.Id || !slices.Equal(moved.People.Tester, []uuid.UUID{qaID}) || len(moved.People.Assignee) != 2 {
		t.Fatalf("moved: %+v", moved)
	}
	for _, p := range decode[oapi.TaskProjectList](t, owner.do(http.MethodGet, "/api/v1/task-projects", nil)).Items {
		if p.Id == crm.Id && !slices.Contains(p.MemberIds, qaID) {
			t.Fatalf("the tester joined: %v", p.MemberIds)
		}
	}

	// The operator leaves: their place among the assignees goes to the owner;
	// the reporter's role is gone.
	if rec := owner.do(http.MethodPost, "/api/v1/members/"+opID.String()+"/deactivate", map[string]any{"tasks_to": ownerID}); rec.Code != http.StatusNoContent {
		t.Fatalf("deactivate: %d %s", rec.Code, rec.Body)
	}
	got := decode[oapi.Task](t, owner.do(http.MethodGet, "/api/v1/tasks/"+task.Id.String(), nil))
	if !slices.Equal(got.People.Assignee, []uuid.UUID{devID, ownerID}) || len(got.People.Reporter) != 0 || *got.AssigneeId != devID {
		t.Fatalf("handed over: %+v %v", got.People, got.AssigneeId)
	}
}
