package api

import (
	"fmt"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/tolkovo/tolkovo/apps/server/internal/api/oapi"
)

// The start of a task (ADR-0024): set at creation and by a change, kept
// without the field, taken off with ""; never after the due date; a feed
// line for each change.
func TestTasks_Start(t *testing.T) {
	in := setupInbox(t)
	op := in.op
	zone, today := awakeZone()
	in.e.ownerExec("UPDATE workspaces SET timezone = $2 WHERE id = $1", in.so.Workspace.Id, zone)

	wantProblem(t, op.do(http.MethodPost, "/api/v1/tasks", map[string]any{"title": "x", "start_on": day(today, 3), "due_on": day(today, 2)}),
		http.StatusBadRequest, "invalid_request")
	wantProblem(t, op.do(http.MethodPost, "/api/v1/tasks", map[string]any{"title": "x", "start_on": "1999-01-01"}),
		http.StatusBadRequest, "invalid_request")
	rec := op.do(http.MethodPost, "/api/v1/tasks", map[string]any{"title": "Вёрстка", "start_on": day(today, 1), "due_on": day(today, 4)})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", rec.Code, rec.Body)
	}
	task := decode[oapi.Task](t, rec)
	if task.StartOn == nil || task.StartOn.Format(time.DateOnly) != day(today, 1) {
		t.Fatalf("start: %+v", task.StartOn)
	}
	base := "/api/v1/tasks/" + task.Id.String()

	// The due date may not move before the start, nor the start after it.
	wantProblem(t, op.do(http.MethodPut, base, taskUpdate(task, func(b map[string]any) { b["due_on"] = day(today, 0) })),
		http.StatusBadRequest, "invalid_request")
	wantProblem(t, op.do(http.MethodPut, base, taskUpdate(task, func(b map[string]any) { b["start_on"] = day(today, 5) })),
		http.StatusBadRequest, "invalid_request")

	kept := decode[oapi.Task](t, op.do(http.MethodPut, base, taskUpdate(task, func(b map[string]any) { b["title"] = "Вёрстка формы" })))
	if kept.StartOn == nil || kept.StartOn.Format(time.DateOnly) != day(today, 1) {
		t.Fatalf("kept: %+v", kept.StartOn)
	}
	// Both move together, as a dragged bar moves them.
	both := decode[oapi.Task](t, op.do(http.MethodPut, base, taskUpdate(kept, func(b map[string]any) {
		b["start_on"], b["due_on"] = day(today, 6), day(today, 9)
	})))
	if both.StartOn.Format(time.DateOnly) != day(today, 6) || both.DueOn.Format(time.DateOnly) != day(today, 9) {
		t.Fatalf("both: %+v %+v", both.StartOn, both.DueOn)
	}
	// A start without a due date stands.
	alone := decode[oapi.Task](t, op.do(http.MethodPut, base, taskUpdate(both, func(b map[string]any) { b["due_on"] = "" })))
	if alone.StartOn == nil || alone.DueOn != nil {
		t.Fatalf("alone: %+v %+v", alone.StartOn, alone.DueOn)
	}
	cleared := decode[oapi.Task](t, op.do(http.MethodPut, base, taskUpdate(alone, func(b map[string]any) { b["start_on"] = "" })))
	if cleared.StartOn != nil {
		t.Fatalf("cleared: %+v", cleared.StartOn)
	}

	var lines []string
	for _, a := range decode[oapi.TaskActivityList](t, op.do(http.MethodGet, base+"/activity", nil)).Items {
		if a.Kind == oapi.TaskActivityKindStart {
			lines = append(lines, fmt.Sprintf("%s→%s", deref(a.From), deref(a.To)))
		}
	}
	if want := []string{day(today, 1) + "→" + day(today, 6), day(today, 6) + "→"}; !slices.Equal(lines, want) {
		t.Fatalf("start lines: %v, want %v", lines, want)
	}
}

// The Gantt chart (ADR-0024): the tasks whose bar touches the window, open
// ones unless state=all, the blocks links among them only, the epic with
// its tasks, nothing hidden from the viewer or of another workspace.
func TestTasks_Timeline(t *testing.T) {
	in := setupInbox(t)
	e, owner, op := in.e, in.owner, in.op
	ownerID := in.so.User.Id
	zone, today := awakeZone()
	e.ownerExec("UPDATE workspaces SET timezone = $2 WHERE id = $1", in.so.Workspace.Id, zone)

	create := func(c *client, body map[string]any) oapi.Task {
		t.Helper()
		rec := c.do(http.MethodPost, "/api/v1/tasks", body)
		if rec.Code != http.StatusCreated {
			t.Fatalf("create %v: %d %s", body, rec.Code, rec.Body)
		}
		return decode[oapi.Task](t, rec)
	}
	a := create(op, map[string]any{"title": "A", "start_on": day(today, 1), "due_on": day(today, 3)}) // TSK-1
	b := create(op, map[string]any{"title": "B", "due_on": day(today, 10)})                           // TSK-2: from today, created
	create(op, map[string]any{"title": "Давно", "due_on": day(today, -20)})                           // ends before the window
	create(op, map[string]any{"title": "D", "start_on": day(today, 20), "due_on": day(today, 30)})    // TSK-4: starts after it
	create(op, map[string]any{"title": "Без срока"})
	f := create(op, map[string]any{"title": "F", "due_on": day(today, 2)})
	decode[oapi.Task](t, op.do(http.MethodPut, "/api/v1/tasks/"+f.Id.String(), taskUpdate(f, func(m map[string]any) { m["status"] = "done" })))
	epic := create(op, map[string]any{"title": "Эпик", "kind": "epic", "due_on": day(today, 4)})
	create(op, map[string]any{"title": "G", "due_on": day(today, 2), "epic_id": epic.Id})
	for _, blocked := range []string{"TSK-2", "TSK-4"} {
		if rec := op.do(http.MethodPost, "/api/v1/tasks/"+a.Id.String()+"/links", map[string]any{"kind": "blocks", "task": blocked}); rec.Code != http.StatusCreated {
			t.Fatalf("link to %s: %d %s", blocked, rec.Code, rec.Body)
		}
	}

	window := fmt.Sprintf("from=%s&to=%s", day(today, 0), day(today, 5))
	chart := func(c *client, query string) oapi.TaskTimeline {
		t.Helper()
		rec := c.do(http.MethodGet, "/api/v1/tasks/timeline?"+query, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("timeline %s: %d %s", query, rec.Code, rec.Body)
		}
		return decode[oapi.TaskTimeline](t, rec)
	}
	titles := func(tl oapi.TaskTimeline) []string {
		out := make([]string, 0, len(tl.Tasks))
		for _, x := range tl.Tasks {
			out = append(out, x.Title)
		}
		return out
	}

	tl := chart(op, window)
	// By due date, then number.
	if got, want := titles(tl), []string{"G", "A", "Эпик", "B"}; !slices.Equal(got, want) {
		t.Fatalf("chart: %v, want %v", got, want)
	}
	if tl.Today.Format(time.DateOnly) != day(today, 0) || tl.Truncated {
		t.Fatalf("today %s, truncated %v", tl.Today, tl.Truncated)
	}
	// A blocks D too, but D is out of the window: only A→B.
	if len(tl.Links) != 1 || tl.Links[0].From != a.Id || tl.Links[0].To != b.Id {
		t.Fatalf("links: %+v", tl.Links)
	}
	if got := titles(chart(op, window+"&state=all")); !slices.Contains(got, "F") {
		t.Fatalf("all: %v", got)
	}
	// An epic keeps itself and its tasks.
	if got, want := titles(chart(op, window+"&epic="+epic.Id.String())), []string{"G", "Эпик"}; !slices.Equal(got, want) {
		t.Fatalf("epic: %v, want %v", got, want)
	}
	if got := titles(chart(op, window+"&epic=none")); slices.Contains(got, "G") || slices.Contains(got, "Эпик") {
		t.Fatalf("out of epics: %v", got)
	}
	if got, want := titles(chart(op, fmt.Sprintf("from=%s&to=%s", day(today, 25), day(today, 40)))), []string{"D"}; !slices.Equal(got, want) {
		t.Fatalf("later window: %v, want %v", got, want)
	}

	// Windows: reversed, too wide, missing.
	for _, q := range []string{
		fmt.Sprintf("from=%s&to=%s", day(today, 5), day(today, 0)),
		fmt.Sprintf("from=%s&to=%s", day(today, 0), day(today, 366)),
		"from=" + day(today, 0),
		window + "&state=closed",
	} {
		if rec := op.do(http.MethodGet, "/api/v1/tasks/timeline?"+q, nil); rec.Code != http.StatusBadRequest {
			t.Errorf("%s: %d", q, rec.Code)
		}
	}
	if rec := op.do(http.MethodGet, fmt.Sprintf("/api/v1/tasks/timeline?from=%s&to=%s", day(today, 0), day(today, 365)), nil); rec.Code != http.StatusOK {
		t.Fatalf("366 days: %d %s", rec.Code, rec.Body)
	}

	// A project the operator is not in: its task is not on their chart, and
	// a link to it is not drawn.
	secret := decode[oapi.TaskProject](t, owner.do(http.MethodPost, "/api/v1/task-projects",
		map[string]any{"name": "Секрет", "key": "SEC", "access": "members", "member_ids": []uuid.UUID{ownerID}}))
	hidden := create(owner, map[string]any{"title": "Скрытая", "due_on": day(today, 2), "project_id": secret.Id})
	if rec := owner.do(http.MethodPost, "/api/v1/tasks/"+hidden.Id.String()+"/links", map[string]any{"kind": "blocks", "task": "TSK-2"}); rec.Code != http.StatusCreated {
		t.Fatalf("hidden link: %d %s", rec.Code, rec.Body)
	}
	if got := chart(op, window); slices.Contains(titles(got), "Скрытая") || len(got.Links) != 1 {
		t.Fatalf("operator sees %v, %+v", titles(got), got.Links)
	}
	if got := chart(owner, window); !slices.Contains(titles(got), "Скрытая") || len(got.Links) != 2 {
		t.Fatalf("owner sees %v, %+v", titles(got), got.Links)
	}

	// Another workspace sees none of it.
	other, _ := e.register("other@example.test", "other-home")
	if got := chart(other, window); len(got.Tasks) != 0 || len(got.Links) != 0 {
		t.Fatalf("other workspace: %v", titles(got))
	}
}
