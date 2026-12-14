-- name: WorkspaceClock :one
-- The workspace's wall clock at now: «today» of due dates is its date.
-- workspaces belongs to tenancy; tasks only reads the time zone.
SELECT (sqlc.arg(at)::timestamptz AT TIME ZONE timezone)::timestamp AS local_now
FROM workspaces WHERE id = @workspace_id;

-- name: GetEpicForShare :one
-- The epic a task goes into, locked so it stays an epic until the change
-- is committed.
SELECT * FROM tasks WHERE workspace_id = @workspace_id AND id = @id FOR SHARE;

-- name: CountSubtasks :one
SELECT count(*) FROM tasks WHERE workspace_id = @workspace_id AND epic_id = @epic_id;

-- name: Subtasks :many
-- The subtasks of an epic, to tell their clients it is gone.
SELECT * FROM tasks WHERE workspace_id = @workspace_id AND epic_id = @epic_id ORDER BY id;

-- name: EpicsOf :many
-- The epics of a page of tasks, and whether the viewer sees each
-- (task_visible): a hidden one shows by its id only.
SELECT e.id, p.key AS project_key, e.number, e.title,
       task_visible(e.workspace_id, e.project_id, e.created_by, e.assignee_id, @viewer::uuid, @see_all::boolean)::boolean AS visible
FROM tasks e
JOIN task_projects p ON p.workspace_id = e.workspace_id AND p.id = e.project_id
WHERE e.workspace_id = @workspace_id AND e.id = ANY(@ids::uuid[]);

-- name: EpicProgress :many
-- How many subtasks the epics of a page have, and how many are closed;
-- hidden ones count too (ADR-0022 shows them as a number).
SELECT epic_id::uuid AS epic_id, count(*) AS total, count(*) FILTER (WHERE closed_at IS NOT NULL) AS closed
FROM tasks
WHERE workspace_id = @workspace_id AND epic_id = ANY(@epic_ids::uuid[])
GROUP BY epic_id;

-- name: DueCandidates :many
-- Runs as tolkovo_system (policy system_see_due): the open assigned tasks
-- in every workspace that may need a notice: not told yet and due by
-- soon_until, or told «soon» and due by overdue_until. The bounds hold for
-- every time zone's today; each task is checked by its workspace's clock
-- in its tenant transaction.
SELECT id, workspace_id FROM tasks
WHERE due_on IS NOT NULL AND closed_at IS NULL AND assignee_id IS NOT NULL
  AND ((due_notice IS NULL AND due_on <= @soon_until::date) OR (due_notice = 'soon' AND due_on <= @overdue_until::date))
ORDER BY due_on, id
LIMIT @lim;

-- name: SetDueNotice :exec
UPDATE tasks SET due_notice = @due_notice WHERE workspace_id = @workspace_id AND id = @id;
