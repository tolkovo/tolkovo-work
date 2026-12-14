-- name: TimelineTasks :many
-- The Gantt chart (ADR-0024): tasks and epics with a due date whose bar,
-- from start_on or the day the task was created to due_on, touches the
-- window [from_day, to_day]; open ones only unless all_states. The filters
-- are those of BoardTasks. Ordered by due date, then number; lim is one
-- more than the chart shows, to tell it was cut.
SELECT t.* FROM tasks t
WHERE t.workspace_id = @workspace_id AND t.due_on IS NOT NULL
  AND t.due_on >= @from_day::date
  AND coalesce(t.start_on, (t.created_at AT TIME ZONE 'UTC')::date) <= @to_day::date
  AND (@all_states::boolean OR t.closed_at IS NULL)
  AND (sqlc.narg(project_id)::uuid IS NULL OR t.project_id = sqlc.narg(project_id)::uuid)
  AND task_visible(t.workspace_id, t.project_id, t.id, t.created_by, @viewer::uuid, @see_all::boolean)
  AND (sqlc.narg(assignee_id)::uuid IS NULL OR task_person(t.workspace_id, t.id, sqlc.narg(assignee_id)::uuid, 'assignee'))
  AND (NOT @unassigned::boolean OR NOT task_person(t.workspace_id, t.id, NULL, 'assignee'))
  AND (sqlc.narg(mine)::uuid IS NULL OR task_mine(t.workspace_id, t.id, t.status, sqlc.narg(mine)::uuid))
  AND (sqlc.narg(person)::uuid IS NULL OR task_person(t.workspace_id, t.id, sqlc.narg(person)::uuid, sqlc.narg(person_role)::text))
  AND (sqlc.narg(queue_id)::uuid IS NULL OR t.queue_id = sqlc.narg(queue_id)::uuid)
  AND (NOT @no_queue::boolean OR t.queue_id IS NULL)
  AND (sqlc.narg(topic_id)::uuid IS NULL OR t.topic_id = sqlc.narg(topic_id)::uuid)
  AND (NOT @no_topic::boolean OR t.topic_id IS NULL)
  AND (sqlc.narg(blocked)::boolean IS NULL OR (t.blocked_reason IS NOT NULL OR task_waiting(t.workspace_id, t.id)) = sqlc.narg(blocked)::boolean)
  AND (sqlc.narg(epic_id)::uuid IS NULL OR t.epic_id = sqlc.narg(epic_id)::uuid OR t.id = sqlc.narg(epic_id)::uuid)
  AND (NOT @no_epic::boolean OR (t.epic_id IS NULL AND t.kind = 'task'))
  AND (sqlc.narg(tag_id)::uuid IS NULL OR EXISTS (
       SELECT 1 FROM task_tag_links l
       WHERE l.workspace_id = t.workspace_id AND l.task_id = t.id AND l.tag_id = sqlc.narg(tag_id)::uuid))
  AND (@query::text = '' OR t.title ILIKE '%' || @query::text || '%' OR t.number::text = @query::text OR t.id = sqlc.narg(ref_id)::uuid)
ORDER BY t.due_on, t.number, t.id
LIMIT @lim;

-- name: BlocksAmong :many
-- The blocks links between tasks of the chart, both ends among ids.
SELECT from_task_id, to_task_id FROM task_links
WHERE workspace_id = @workspace_id AND kind = 'blocks'
  AND from_task_id = ANY(@ids::uuid[]) AND to_task_id = ANY(@ids::uuid[])
ORDER BY from_task_id, to_task_id;
