package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/tolkovo/tolkovo/apps/server/internal/api/oapi"
)

// awakeZone is a time zone where it is now between 09:00 and 22:59, and
// its today: due notices go then, and the day does not turn during a test.
func awakeZone() (string, time.Time) {
	now := time.Now().UTC()
	for off := 14; off >= -12; off-- {
		local := now.Add(time.Duration(off) * time.Hour)
		if local.Hour() < 9 || local.Hour() > 22 {
			continue
		}
		name := "Etc/GMT"
		if off > 0 {
			name = fmt.Sprintf("Etc/GMT-%d", off) // the sign of Etc zones is inverted
		} else if off < 0 {
			name = fmt.Sprintf("Etc/GMT+%d", -off)
		}
		return name, time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, time.UTC)
	}
	panic("no awake zone")
}

func day(t time.Time, add int) string { return t.AddDate(0, 0, add).Format(time.DateOnly) }

// Due dates (ADR-0023): set, kept, cleared; days left by the workspace's
// clock; the due filter of the list and the board; the feed line.
func TestTasks_DueDates(t *testing.T) {
	in := setupInbox(t)
	e, op := in.e, in.op
	ws, opID := in.so.Workspace.Id, in.sop.User.Id
	zone, today := awakeZone()
	e.ownerExec("UPDATE workspaces SET timezone = $2 WHERE id = $1", ws, zone)

	create := func(body map[string]any) oapi.Task {
		t.Helper()
		rec := op.do(http.MethodPost, "/api/v1/tasks", body)
		if rec.Code != http.StatusCreated {
			t.Fatalf("create %v: %d %s", body, rec.Code, rec.Body)
		}
		return decode[oapi.Task](t, rec)
	}
	late := create(map[string]any{"title": "Просрочена", "due_on": day(today, -2), "assignee_id": opID})
	soon := create(map[string]any{"title": "Завтра", "due_on": day(today, 1)})
	later := create(map[string]any{"title": "Через неделю", "due_on": day(today, 7)})
	none := create(map[string]any{"title": "Без срока"})
	if late.DueOn == nil || late.DueOn.Format(time.DateOnly) != day(today, -2) || late.DueInDays == nil || *late.DueInDays != -2 {
		t.Fatalf("late: %+v %+v", late.DueOn, late.DueInDays)
	}
	if soon.DueInDays == nil || *soon.DueInDays != 1 || none.DueOn != nil || none.DueInDays != nil {
		t.Fatalf("soon %+v, none %+v", soon.DueInDays, none.DueOn)
	}
	// Out of range or not a day: refused.
	wantProblem(t, op.do(http.MethodPost, "/api/v1/tasks", map[string]any{"title": "x", "due_on": "1999-12-31"}), http.StatusBadRequest, "invalid_request")
	base := "/api/v1/tasks/" + later.Id.String()
	wantProblem(t, op.do(http.MethodPut, base, taskUpdate(later, func(b map[string]any) { b["due_on"] = "15.12.2026" })),
		http.StatusBadRequest, "invalid_request")

	// A change without due_on keeps it; "" takes it off; the feed has both.
	kept := decode[oapi.Task](t, op.do(http.MethodPut, base, taskUpdate(later, func(b map[string]any) { b["title"] = "Через неделю!" })))
	if kept.DueOn == nil || kept.DueOn.Format(time.DateOnly) != day(today, 7) {
		t.Fatalf("kept: %+v", kept.DueOn)
	}
	moved := decode[oapi.Task](t, op.do(http.MethodPut, base, taskUpdate(kept, func(b map[string]any) { b["due_on"] = day(today, 0) })))
	if moved.DueInDays == nil || *moved.DueInDays != 0 {
		t.Fatalf("moved: %+v", moved.DueInDays)
	}
	cleared := decode[oapi.Task](t, op.do(http.MethodPut, base, taskUpdate(moved, func(b map[string]any) { b["due_on"] = "" })))
	if cleared.DueOn != nil || cleared.DueInDays != nil {
		t.Fatalf("cleared: %+v", cleared.DueOn)
	}
	var lines []string
	for _, a := range decode[oapi.TaskActivityList](t, op.do(http.MethodGet, base+"/activity", nil)).Items {
		if a.Kind == oapi.TaskActivityKindDue {
			lines = append(lines, fmt.Sprintf("%s→%s", deref(a.From), deref(a.To)))
		}
	}
	// The date given at creation is in the «created» line.
	if want := []string{day(today, 7) + "→" + day(today, 0), day(today, 0) + "→"}; !slices.Equal(lines, want) {
		t.Fatalf("due lines: %v, want %v", lines, want)
	}

	// A closed task is not overdue any more, and has no days left.
	list := func(query string) []string {
		t.Helper()
		var titles []string
		for _, x := range decode[oapi.TaskPage](t, op.do(http.MethodGet, "/api/v1/tasks?"+query, nil)).Items {
			titles = append(titles, x.Title)
		}
		slices.Sort(titles)
		return titles
	}
	if got := list("due=overdue"); !slices.Equal(got, []string{"Просрочена"}) {
		t.Fatalf("overdue: %v", got)
	}
	if got := list("due=soon"); !slices.Equal(got, []string{"Завтра"}) {
		t.Fatalf("soon: %v", got)
	}
	if got := list("due=none"); !slices.Equal(got, []string{"Без срока", "Через неделю!"}) {
		t.Fatalf("none: %v", got)
	}
	wantProblem(t, op.do(http.MethodGet, "/api/v1/tasks?due=later", nil), http.StatusBadRequest, "invalid_request")
	b := decode[oapi.TaskBoard](t, op.do(http.MethodGet, "/api/v1/tasks/board?due=overdue", nil))
	if col := boardColumn(t, b, oapi.TaskStatusOpen); col.Count != 1 || col.Items[0].Id != late.Id {
		t.Fatalf("board overdue: %+v", col)
	}
	done := decode[oapi.Task](t, op.do(http.MethodPut, "/api/v1/tasks/"+late.Id.String(),
		taskUpdate(late, func(b map[string]any) { b["status"] = "done" })))
	if done.DueOn == nil || done.DueInDays != nil {
		t.Fatalf("done: %+v %+v", done.DueOn, done.DueInDays)
	}
	if got := list("due=overdue"); len(got) != 0 {
		t.Fatalf("overdue after done: %v", got)
	}
}

// Notices about due dates (ADR-0023): once «soon», once «overdue», to the
// assignees and the responsible (ADR-0025), after 09:00 of the workspace; a new date or assignee
// notices again; other workspaces' tasks are their own.
func TestTasks_DueNotices(t *testing.T) {
	in := setupInbox(t)
	e, owner := in.e, in.owner
	ws, opID := in.so.Workspace.Id, in.sop.User.Id
	zone, today := awakeZone()
	e.ownerExec("UPDATE workspaces SET timezone = $2 WHERE id = $1", ws, zone)

	create := func(body map[string]any) oapi.Task {
		t.Helper()
		return decode[oapi.Task](t, owner.do(http.MethodPost, "/api/v1/tasks", body))
	}
	soon := create(map[string]any{"title": "Завтра", "due_on": day(today, 1), "assignee_id": opID})
	late := create(map[string]any{"title": "Просрочена", "due_on": day(today, -3), "assignee_id": opID})
	far := create(map[string]any{"title": "Нескоро", "due_on": day(today, 5), "assignee_id": opID})
	nobody := create(map[string]any{"title": "Ничья", "due_on": day(today, -1)})
	closed := create(map[string]any{"title": "Закрыта", "due_on": day(today, -1), "assignee_id": opID})
	decode[oapi.Task](t, owner.do(http.MethodPut, "/api/v1/tasks/"+closed.Id.String(), taskUpdate(closed, func(b map[string]any) { b["status"] = "done" })))
	// Another workspace, still at night: its task waits for its morning.
	otherC, other := e.register("other@example.test", "other-home")
	night := "Etc/GMT"
	for off := 14; off >= -12; off-- {
		if h := time.Now().UTC().Add(time.Duration(off) * time.Hour).Hour(); h >= 1 && h < 8 {
			night = fmt.Sprintf("Etc/GMT%+d", -off)
			break
		}
	}
	e.ownerExec("UPDATE workspaces SET timezone = $2 WHERE id = $1", other.Workspace.Id, night)
	foreign := decode[oapi.Task](t, otherC.do(http.MethodPost, "/api/v1/tasks",
		map[string]any{"title": "Чужая", "due_on": day(today, -10), "assignee_id": other.User.Id})).Id

	run := func() {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := e.tasks.DueNotices(ctx, e.db.OpenSystem(t).Pool()); err != nil { //nolint:forbidigo // the system pool is what the worker passes in cmd
			t.Fatalf("due notices: %v", err)
		}
	}
	notice := func(id uuid.UUID) string {
		var n *string
		e.ownerScan(&n, "SELECT due_notice FROM tasks WHERE id = $1", id)
		return deref(n)
	}
	events := func(id uuid.UUID) []string {
		var kinds []string
		e.ownerScan(&kinds, `SELECT coalesce(array_agg(payload->>'due_notice' ORDER BY id), '{}') FROM outbox_events
			WHERE topic = 'task.changed' AND payload->>'task_id' = $1 AND payload ? 'due_notice'`, id.String())
		return kinds
	}

	run()
	run() // once each
	for _, c := range []struct {
		task   oapi.Task
		notice string
		events []string
	}{
		{soon, "soon", []string{"due_soon"}},
		{late, "overdue", []string{"overdue"}},
		{far, "", nil},
		{nobody, "overdue", nil}, // marked, nobody told (ADR-0025)
		{closed, "", nil},
	} {
		if got := notice(c.task.Id); got != c.notice {
			t.Errorf("%s: notice %q, want %q", c.task.Title, got, c.notice)
		}
		if got := events(c.task.Id); !slices.Equal(got, c.events) && (len(got) != 0 || len(c.events) != 0) {
			t.Errorf("%s: events %v, want %v", c.task.Title, got, c.events)
		}
	}
	if got := notice(foreign); got != "" {
		t.Fatalf("a task at night was noticed: %q", got)
	}

	// The date moves back: the notice goes again, now «overdue».
	cur := decode[oapi.Task](t, owner.do(http.MethodGet, "/api/v1/tasks/"+soon.Id.String(), nil))
	decode[oapi.Task](t, owner.do(http.MethodPut, "/api/v1/tasks/"+soon.Id.String(),
		taskUpdate(cur, func(b map[string]any) { b["due_on"] = day(today, -1) })))
	if got := notice(soon.Id); got != "" {
		t.Fatalf("a new date kept the notice: %q", got)
	}
	run()
	if got := events(soon.Id); !slices.Equal(got, []string{"due_soon", "overdue"}) {
		t.Fatalf("after a new date: %v", got)
	}
	// Each notice names the assignee and no actor: nobody made it.
	if n := e.ownerCount(`SELECT count(*) FROM outbox_events WHERE workspace_id = $1 AND payload ? 'due_notice'
		AND (payload->>'assignee_id' IS DISTINCT FROM $2 OR payload->>'actor_id' IS NOT NULL)`, ws, opID.String()); n != 0 {
		t.Fatalf("notices not for the assignee: %d", n)
	}
}

// Epics (ADR-0023): a task of kind epic groups tasks of its project, one
// level; it shows their progress, stays off the board, keeps its kind while
// it holds tasks; a hidden epic shows by id only; other workspaces do not
// reach it.
func TestTasks_Epics(t *testing.T) {
	in := setupInbox(t)
	e, owner, op := in.e, in.owner, in.op
	ownerID, opID := in.so.User.Id, in.sop.User.Id

	create := func(c *client, body map[string]any) oapi.Task {
		t.Helper()
		rec := c.do(http.MethodPost, "/api/v1/tasks", body)
		if rec.Code != http.StatusCreated {
			t.Fatalf("create %v: %d %s", body, rec.Code, rec.Body)
		}
		return decode[oapi.Task](t, rec)
	}
	get := func(c *client, id uuid.UUID) oapi.Task {
		t.Helper()
		return decode[oapi.Task](t, c.do(http.MethodGet, "/api/v1/tasks/"+id.String(), nil))
	}
	put := func(c *client, x oapi.Task, edit func(map[string]any)) *httptest.ResponseRecorder {
		t.Helper()
		return c.do(http.MethodPut, "/api/v1/tasks/"+x.Id.String(), taskUpdate(x, edit))
	}
	progress := func(id uuid.UUID) string {
		t.Helper()
		p := get(owner, id).EpicProgress
		if p == nil {
			return "none"
		}
		return fmt.Sprintf("%d/%d", p.Closed, p.Total)
	}

	epic := create(owner, map[string]any{"title": "Оплата картой", "kind": "epic"}) // TSK-1
	if epic.Kind != oapi.TaskKindEpic || epic.Epic != nil || epic.EpicProgress == nil || epic.EpicProgress.Total != 0 {
		t.Fatalf("epic: %+v %+v %+v", epic.Kind, epic.Epic, epic.EpicProgress)
	}
	a := create(op, map[string]any{"title": "Форма карты", "epic_id": epic.Id}) // TSK-2
	if a.Kind != oapi.TaskKindTask || a.Epic == nil || a.Epic.Id != epic.Id || deref(a.Epic.Ref) != "TSK-1" ||
		deref(a.Epic.Title) != "Оплата картой" || a.EpicProgress != nil {
		t.Fatalf("subtask: %+v", a.Epic)
	}
	b := create(op, map[string]any{"title": "Чек"}) // TSK-3
	b = decode[oapi.Task](t, put(op, b, func(m map[string]any) { m["epic_id"] = epic.Id.String() }))
	if b.Epic == nil || b.Epic.Id != epic.Id || progress(epic.Id) != "0/2" {
		t.Fatalf("put in: %+v, progress %s", b.Epic, progress(epic.Id))
	}
	feed := decode[oapi.TaskActivityList](t, op.do(http.MethodGet, "/api/v1/tasks/"+b.Id.String()+"/activity", nil)).Items
	if l := feed[len(feed)-1]; l.Kind != oapi.TaskActivityKindEpic || deref(l.From) != "" || deref(l.To) != epic.Id.String() {
		t.Fatalf("epic line: %+v", l)
	}
	b = decode[oapi.Task](t, put(op, b, func(m map[string]any) { m["status"] = "done" }))
	if progress(epic.Id) != "1/2" {
		t.Fatalf("after done: %s", progress(epic.Id))
	}
	// Its clients hear of it: the epic changed when tasks came in and closed.
	if n := e.ownerCount(`SELECT count(*) FROM outbox_events WHERE topic = 'task.changed' AND payload->>'task_id' = $1`, epic.Id.String()); n < 4 {
		t.Fatalf("events of the epic: %d", n)
	}

	// One level, an epic only, of the same project.
	wantProblem(t, op.do(http.MethodPost, "/api/v1/tasks", map[string]any{"title": "x", "kind": "epic", "epic_id": epic.Id}),
		http.StatusBadRequest, "invalid_request")
	wantProblem(t, op.do(http.MethodPost, "/api/v1/tasks", map[string]any{"title": "x", "epic_id": a.Id}),
		http.StatusBadRequest, "invalid_request")
	wantProblem(t, put(op, get(op, epic.Id), func(m map[string]any) { m["epic_id"] = epic.Id.String() }),
		http.StatusBadRequest, "invalid_request")
	app := decode[oapi.TaskProject](t, owner.do(http.MethodPost, "/api/v1/task-projects",
		map[string]any{"name": "Приложение", "key": "APP", "access": "members", "member_ids": []uuid.UUID{ownerID, opID}}))
	wantProblem(t, op.do(http.MethodPost, "/api/v1/tasks", map[string]any{"title": "x", "project_id": app.Id, "epic_id": epic.Id}),
		http.StatusBadRequest, "invalid_request")

	// Filters; epics are not on the board.
	list := func(query string) []string {
		t.Helper()
		var refs []string
		for _, x := range decode[oapi.TaskPage](t, op.do(http.MethodGet, "/api/v1/tasks?"+query, nil)).Items {
			refs = append(refs, x.Ref)
		}
		slices.Sort(refs)
		return refs
	}
	if got := list("epic=" + epic.Id.String()); !slices.Equal(got, []string{"TSK-2", "TSK-3"}) {
		t.Fatalf("epic filter: %v", got)
	}
	if got := list("kind=epic"); !slices.Equal(got, []string{"TSK-1"}) {
		t.Fatalf("kind filter: %v", got)
	}
	if got := list("epic=none&kind=task"); len(got) != 0 {
		t.Fatalf("out of epics: %v", got)
	}
	wantProblem(t, op.do(http.MethodGet, "/api/v1/tasks?epic=nope", nil), http.StatusBadRequest, "invalid_request")
	board := decode[oapi.TaskBoard](t, op.do(http.MethodGet, "/api/v1/tasks/board", nil))
	open := boardColumn(t, board, oapi.TaskStatusOpen)
	if open.Count != 1 || open.Items[0].Id != a.Id || open.Items[0].Epic == nil || open.Items[0].Epic.Id != epic.Id {
		t.Fatalf("board: %+v", open)
	}
	byEpic := boardColumn(t, decode[oapi.TaskBoard](t, op.do(http.MethodGet, "/api/v1/tasks/board?epic="+epic.Id.String(), nil)), oapi.TaskStatusOpen)
	if byEpic.Count != 1 {
		t.Fatalf("board of the epic: %+v", byEpic)
	}

	// An epic with tasks keeps its kind and its project.
	wantProblem(t, put(owner, get(owner, epic.Id), func(m map[string]any) { m["kind"] = "task" }), http.StatusConflict, "epic_has_tasks")
	cur := get(owner, epic.Id)
	wantProblem(t, owner.do(http.MethodPost, "/api/v1/tasks/"+epic.Id.String()+"/move",
		map[string]any{"version": cur.Version, "project_id": app.Id, "queue_id": nil, "assignee_id": nil}), http.StatusConflict, "epic_has_tasks")
	// A task moved to another project leaves its epic.
	cur = get(op, a.Id)
	moved := decode[oapi.Task](t, op.do(http.MethodPost, "/api/v1/tasks/"+a.Id.String()+"/move",
		map[string]any{"version": cur.Version, "project_id": app.Id, "queue_id": nil, "assignee_id": nil}))
	if moved.Epic != nil || progress(epic.Id) != "1/1" {
		t.Fatalf("moved: %+v, progress %s", moved.Epic, progress(epic.Id))
	}

	// A hidden epic: the member who left the project still sees their own
	// task in it, and its epic by id only.
	crm := decode[oapi.TaskProject](t, owner.do(http.MethodPost, "/api/v1/task-projects",
		map[string]any{"name": "CRM", "key": "CRM", "access": "members", "member_ids": []uuid.UUID{ownerID, opID}}))
	crmEpic := create(owner, map[string]any{"title": "Импорт клиентов", "kind": "epic", "project_id": crm.Id})
	mine := create(op, map[string]any{"title": "Файл CSV", "project_id": crm.Id, "epic_id": crmEpic.Id})
	e.ownerExec("DELETE FROM task_project_members WHERE project_id = $1 AND user_id = $2", crm.Id, opID)
	seen := get(op, mine.Id)
	if seen.Epic == nil || seen.Epic.Id != crmEpic.Id || seen.Epic.Ref != nil || seen.Epic.Title != nil {
		t.Fatalf("hidden epic: %+v", seen.Epic)
	}
	wantProblem(t, op.do(http.MethodGet, "/api/v1/tasks/"+crmEpic.Id.String(), nil), http.StatusNotFound, "not_found")
	// Their changes keep the epic they do not see.
	if kept := decode[oapi.Task](t, put(op, seen, func(m map[string]any) { m["title"] = "Файл CSV и XLSX" })); kept.Epic == nil {
		t.Fatal("a change took the hidden epic off")
	}

	// Another workspace does not reach the epic.
	other, _ := e.register("other@example.test", "other-home")
	wantProblem(t, other.do(http.MethodGet, "/api/v1/tasks/"+epic.Id.String(), nil), http.StatusNotFound, "not_found")
	wantProblem(t, other.do(http.MethodPost, "/api/v1/tasks", map[string]any{"title": "x", "epic_id": epic.Id}),
		http.StatusBadRequest, "invalid_request")
	if page := decode[oapi.TaskPage](t, other.do(http.MethodGet, "/api/v1/tasks?epic="+epic.Id.String(), nil)); len(page.Items) != 0 {
		t.Fatalf("other workspace: %+v", page.Items)
	}

	// Without tasks an epic becomes a task; a deleted epic lets its tasks go.
	if rec := owner.do(http.MethodDelete, "/api/v1/tasks/"+crmEpic.Id.String(), nil); rec.Code != http.StatusNoContent {
		t.Fatalf("delete: %d %s", rec.Code, rec.Body)
	}
	if left := get(owner, mine.Id); left.Epic != nil {
		t.Fatalf("after the epic was deleted: %+v", left.Epic)
	}
	b = get(op, b.Id)
	decode[oapi.Task](t, put(op, b, func(m map[string]any) { m["epic_id"] = "" }))
	plain := decode[oapi.Task](t, put(owner, get(owner, epic.Id), func(m map[string]any) { m["kind"] = "task" }))
	if plain.Kind != oapi.TaskKindTask || plain.EpicProgress != nil {
		t.Fatalf("epic to task: %+v %+v", plain.Kind, plain.EpicProgress)
	}
}
