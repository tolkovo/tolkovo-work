package migrate_test

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/tolkovo/tolkovo/apps/server/internal/platform/dbtest"
	"github.com/tolkovo/tolkovo/apps/server/internal/platform/migrate"
)

// 00055 over existing tasks (ADR-0025): the author becomes the reporter;
// the assignee stays, unless review handed the task to its author, then the
// programmer it came from is the assignee again; review_from is cleared.
// Down puts the first assignee in assignee_id; review_from stays empty.
func TestMigrations_PeopleBackfill(t *testing.T) {
	d := dbtest.New(t)
	ctx := context.Background()
	m, err := migrate.Open(ctx, d.OwnerURL)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = m.Close() }()
	for v, _ := m.Version(ctx); v > 54; v, _ = m.Version(ctx) {
		if err := m.Down(ctx); err != nil {
			t.Fatalf("down: %v", err)
		}
	}
	c, err := pgx.Connect(ctx, d.OwnerURL)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close(ctx) }()
	exec := func(sql string) {
		t.Helper()
		if _, err := c.Exec(ctx, sql); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	const (
		ws      = "'00000000-0000-7000-8000-000000000001'"
		author  = "'00000000-0000-7000-8000-0000000000c1'"
		dev     = "'00000000-0000-7000-8000-0000000000c2'"
		project = "'00000000-0000-7000-8000-0000000000a1'"
	)
	exec(`INSERT INTO workspaces (id, slug, name) VALUES (` + ws + `, 'one', 'One')`)
	exec(`INSERT INTO users (id, email, name) VALUES (` + author + `, 'a@example.test', 'A'), (` + dev + `, 'd@example.test', 'D')`)
	exec(`INSERT INTO memberships (workspace_id, user_id, role_id) VALUES
		(` + ws + `, ` + author + `, '00000000-0000-7000-8000-000000000001'),
		(` + ws + `, ` + dev + `, '00000000-0000-7000-8000-000000000003')`)
	exec(`INSERT INTO task_projects (id, workspace_id, name, key, created_at, updated_at) VALUES (` + project + `, ` + ws + `, 'Tasks', 'TSK', now(), now())`)
	task := func(n int, status, assignee, reviewFrom string) {
		t.Helper()
		exec(`INSERT INTO tasks (id, workspace_id, project_id, number, title, status, created_by, assignee_id, review_from, created_at, updated_at, status_changed_at)
			VALUES ('00000000-0000-7000-8000-0000000000b` + string(rune('0'+n)) + `', ` + ws + `, ` + project + `, ` + string(rune('0'+n)) + `, 'x', '` + status + `', ` + author + `, ` + assignee + `, ` + reviewFrom + `, now(), now(), now())`)
	}
	task(1, "in_progress", dev, "NULL") // a plain assignee
	task(2, "review", author, dev)      // handed to its author for review
	task(3, "verified", author, dev)    // checked, still the author's
	task(4, "open", "NULL", "NULL")     // nobody's
	task(5, "in_progress", author, dev) // back in progress with a stale review_from: the assignee wins
	if _, err := m.Up(ctx); err != nil {
		t.Fatalf("up: %v", err)
	}
	people := func(n int) string {
		t.Helper()
		var out string
		if err := c.QueryRow(ctx, `SELECT coalesce(string_agg(p.role || ':' || u.name, ',' ORDER BY p.role, u.name), '')
			FROM task_people p JOIN users u ON u.id = p.user_id
			WHERE p.task_id = '00000000-0000-7000-8000-0000000000b`+string(rune('0'+n))+`'`).Scan(&out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	assignee := func(n int) string {
		t.Helper()
		var name *string
		var reviewFrom *string
		if err := c.QueryRow(ctx, `SELECT u.name, t.review_from::text FROM tasks t LEFT JOIN users u ON u.id = t.assignee_id
			WHERE t.number = $1`, n).Scan(&name, &reviewFrom); err != nil {
			t.Fatal(err)
		}
		if reviewFrom != nil {
			t.Errorf("task %d keeps review_from", n)
		}
		if name == nil {
			return ""
		}
		return *name
	}
	for n, want := range map[int][2]string{
		1: {"assignee:D,reporter:A", "D"},
		2: {"assignee:D,reporter:A", "D"},
		3: {"assignee:D,reporter:A", "D"},
		4: {"reporter:A", ""},
		5: {"assignee:A,reporter:A", "A"},
	} {
		if got := people(n); got != want[0] {
			t.Errorf("task %d people: %s, want %s", n, got, want[0])
		}
		if got := assignee(n); got != want[1] {
			t.Errorf("task %d assignee_id: %s, want %s", n, got, want[1])
		}
	}

	if err := m.Down(ctx); err != nil {
		t.Fatalf("down again: %v", err)
	}
	var back string
	if err := c.QueryRow(ctx, `SELECT string_agg(t.number || ':' || coalesce(a.name, '-') || '/' || coalesce(r.name, '-'), ',' ORDER BY t.number)
		FROM tasks t LEFT JOIN users a ON a.id = t.assignee_id LEFT JOIN users r ON r.id = t.review_from`).Scan(&back); err != nil {
		t.Fatal(err)
	}
	if back != "1:D/-,2:D/-,3:D/-,4:-/-,5:A/-" {
		t.Fatalf("down: %s", back)
	}
	if _, err := m.Up(ctx); err != nil {
		t.Fatalf("up again: %v", err)
	}
}
