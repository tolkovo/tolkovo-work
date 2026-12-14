-- name: InsertTask :one
INSERT INTO tasks (id, workspace_id, project_id, number, queue_id, topic_id, title, body, status, priority, assignee_id, created_by, created_at, updated_at, status_changed_at,
                   due_on, start_on, kind, epic_id)
VALUES (@id, @workspace_id, @project_id, @number, sqlc.narg(queue_id), sqlc.narg(topic_id), @title, @body, 'open', @priority, sqlc.narg(assignee_id), sqlc.narg(created_by), @created_at, @created_at, @created_at,
        sqlc.narg(due_on), sqlc.narg(start_on), @kind, sqlc.narg(epic_id))
RETURNING *;

-- name: GetTask :one
SELECT * FROM tasks WHERE workspace_id = @workspace_id AND id = @id;

-- name: TaskIDByNumber :one
SELECT id FROM tasks WHERE workspace_id = @workspace_id AND project_id = @project_id AND number = @number;

-- name: TaskIDByAlias :one
-- A task moved out of the project under this number (ADR-0022, P4).
SELECT task_id FROM task_ref_aliases WHERE workspace_id = @workspace_id AND project_id = @project_id AND number = @number;

-- name: InsertRefAlias :exec
INSERT INTO task_ref_aliases (workspace_id, project_id, number, task_id, created_at)
VALUES (@workspace_id, @project_id, @number, @task_id, @created_at);

-- name: MoveTask :one
-- Puts the task in another project under a new number, with its queue and
-- first assignee there (ADR-0025), out of its epic (ADR-0023); the rest
-- stays. due_notice as in UpdateTask.
UPDATE tasks
SET project_id = @project_id, number = @number, queue_id = sqlc.narg(queue_id), assignee_id = sqlc.narg(assignee_id), epic_id = NULL,
    due_notice = CASE WHEN @keep_due_notice::boolean THEN due_notice END,
    updated_at = @updated_at, version = version + 1
WHERE workspace_id = @workspace_id AND id = @id
RETURNING *;

-- name: GetTaskForUpdate :one
SELECT * FROM tasks WHERE workspace_id = @workspace_id AND id = @id FOR UPDATE;

-- name: UpdateTask :one
-- status_changed_at moves only when the status does: the board counts the
-- time in a column from it. due_notice is kept only when keep_due_notice:
-- the server forgets it when the due date or the people told about it
-- (assignees and responsible, ADR-0025) change or a closed task opens, so
-- the notices of ADR-0023 go again.
UPDATE tasks
SET queue_id = sqlc.narg(queue_id), topic_id = sqlc.narg(topic_id), title = @title, body = @body, status = @status, priority = @priority,
    assignee_id = sqlc.narg(assignee_id), closed_at = sqlc.narg(closed_at), updated_at = @updated_at,
    blocked_reason = sqlc.narg(blocked_reason), review_from = sqlc.narg(review_from),
    status_changed_at = CASE WHEN status = @status THEN status_changed_at ELSE @updated_at END,
    due_on = sqlc.narg(due_on), start_on = sqlc.narg(start_on), kind = sqlc.arg(kind), epic_id = sqlc.narg(epic_id),
    due_notice = CASE WHEN @keep_due_notice::boolean THEN due_notice END,
    version = version + 1
WHERE workspace_id = @workspace_id AND id = @id
RETURNING *;

-- name: DeleteTask :exec
DELETE FROM tasks WHERE workspace_id = @workspace_id AND id = @id;

-- name: ListTasks :many
-- A page of the tasks the viewer sees (task_visible), newest first, before
-- the task before_id (NULL: from the newest); ids are UUIDv7, so they
-- order by creation, and numbers repeat across projects. open_only and closed_only pick the state; assignee_id (an
-- assignee of the task, ADR-0025), queue_id and topic_id filter when set;
-- unassigned (no assignee), no_queue and no_topic ask for none; mine keeps
-- the «мои» of a member (task_mine), person the tasks where a member holds
-- person_role, or any role when it is NULL; tag_id keeps the tasks with that tag. epic_id keeps the
-- subtasks of an epic, no_epic the tasks out of epics; due is overdue,
-- soon (today or tomorrow, today the workspace's) or none (ADR-0023).
SELECT t.* FROM tasks t
WHERE t.workspace_id = @workspace_id
  AND (sqlc.narg(before_id)::uuid IS NULL OR t.id < sqlc.narg(before_id)::uuid)
  AND (sqlc.narg(project_id)::uuid IS NULL OR t.project_id = sqlc.narg(project_id)::uuid)
  AND task_visible(t.workspace_id, t.project_id, t.id, t.created_by, @viewer::uuid, @see_all::boolean)
  AND (NOT @open_only::boolean OR t.closed_at IS NULL)
  AND (NOT @closed_only::boolean OR t.closed_at IS NOT NULL)
  AND (sqlc.narg(assignee_id)::uuid IS NULL OR task_person(t.workspace_id, t.id, sqlc.narg(assignee_id)::uuid, 'assignee'))
  AND (NOT @unassigned::boolean OR NOT task_person(t.workspace_id, t.id, NULL, 'assignee'))
  AND (sqlc.narg(mine)::uuid IS NULL OR task_mine(t.workspace_id, t.id, t.status, sqlc.narg(mine)::uuid))
  AND (sqlc.narg(person)::uuid IS NULL OR task_person(t.workspace_id, t.id, sqlc.narg(person)::uuid, sqlc.narg(person_role)::text))
  AND (sqlc.narg(queue_id)::uuid IS NULL OR t.queue_id = sqlc.narg(queue_id)::uuid)
  AND (NOT @no_queue::boolean OR t.queue_id IS NULL)
  AND (sqlc.narg(topic_id)::uuid IS NULL OR t.topic_id = sqlc.narg(topic_id)::uuid)
  AND (NOT @no_topic::boolean OR t.topic_id IS NULL)
  AND (sqlc.narg(blocked)::boolean IS NULL OR (t.blocked_reason IS NOT NULL OR task_waiting(t.workspace_id, t.id)) = sqlc.narg(blocked)::boolean)
  AND (sqlc.narg(status)::text IS NULL OR t.status = sqlc.narg(status)::text)
  AND (sqlc.narg(kind)::text IS NULL OR t.kind = sqlc.narg(kind)::text)
  AND (sqlc.narg(epic_id)::uuid IS NULL OR t.epic_id = sqlc.narg(epic_id)::uuid)
  AND (NOT @no_epic::boolean OR t.epic_id IS NULL)
  AND (@due::text = ''
       OR (@due::text = 'overdue' AND t.closed_at IS NULL AND t.due_on < @today::date)
       OR (@due::text = 'soon' AND t.closed_at IS NULL AND t.due_on BETWEEN @today::date AND @soon_until::date)
       OR (@due::text = 'none' AND t.due_on IS NULL))
  AND (sqlc.narg(tag_id)::uuid IS NULL OR EXISTS (
       SELECT 1 FROM task_tag_links l
       WHERE l.workspace_id = t.workspace_id AND l.task_id = t.id AND l.tag_id = sqlc.narg(tag_id)::uuid))
  AND (@query::text = '' OR t.title ILIKE '%' || @query::text || '%' OR t.number::text = @query::text OR t.id = sqlc.narg(ref_id)::uuid)
ORDER BY t.id DESC
LIMIT @lim;

-- name: BoardTasks :many
-- The board (ADR-0019): the first per_column tasks of every status in the
-- order of its column, with the size of the column. An open column puts the
-- most urgent first, then the one standing longest in it; done and canceled
-- hold the tasks closed since closed_since, the latest first, and canceled
-- only when asked. The filters are those of ListTasks; epics are not on
-- the board (ADR-0023).
WITH ranked AS (
    SELECT t.id,
           count(*) OVER (PARTITION BY t.status) AS column_count,
           row_number() OVER (PARTITION BY t.status ORDER BY
               CASE WHEN t.closed_at IS NULL THEN CASE t.priority WHEN 'urgent' THEN 0 WHEN 'high' THEN 1 WHEN 'normal' THEN 2 ELSE 3 END END,
               CASE WHEN t.closed_at IS NULL THEN t.status_changed_at END,
               CASE WHEN t.closed_at IS NULL THEN t.id END,
               t.status_changed_at DESC, t.id DESC) AS pos
    FROM tasks t
    WHERE t.workspace_id = @workspace_id AND t.kind = 'task'
      AND (t.closed_at IS NULL OR (t.status_changed_at >= @closed_since::timestamptz AND (t.status = 'done' OR @canceled::boolean)))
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
      AND (sqlc.narg(epic_id)::uuid IS NULL OR t.epic_id = sqlc.narg(epic_id)::uuid)
      AND (NOT @no_epic::boolean OR t.epic_id IS NULL)
      AND (@due::text = ''
           OR (@due::text = 'overdue' AND t.closed_at IS NULL AND t.due_on < @today::date)
           OR (@due::text = 'soon' AND t.closed_at IS NULL AND t.due_on BETWEEN @today::date AND @soon_until::date)
           OR (@due::text = 'none' AND t.due_on IS NULL))
      AND (sqlc.narg(tag_id)::uuid IS NULL OR EXISTS (
           SELECT 1 FROM task_tag_links l
           WHERE l.workspace_id = t.workspace_id AND l.task_id = t.id AND l.tag_id = sqlc.narg(tag_id)::uuid))
      AND (@query::text = '' OR t.title ILIKE '%' || @query::text || '%' OR t.number::text = @query::text OR t.id = sqlc.narg(ref_id)::uuid)
)
SELECT sqlc.embed(t), r.column_count
FROM ranked r
JOIN tasks t ON t.workspace_id = @workspace_id AND t.id = r.id
WHERE r.pos <= @per_column::bigint
ORDER BY t.status, r.pos;

-- name: ListTasksFlow :many
-- A page of one column of the board (BoardTasks order) after the task at
-- (after_rank, after_changed, after_id); after_id NULL starts from the
-- top. closed_order is the order of done and canceled, latest first;
-- closed_since, when set, keeps the tasks closed since then.
SELECT t.* FROM tasks t
WHERE t.workspace_id = @workspace_id AND t.status = @status AND t.kind = 'task'
  AND (sqlc.narg(closed_since)::timestamptz IS NULL OR t.closed_at IS NULL OR t.status_changed_at >= sqlc.narg(closed_since)::timestamptz)
  AND (sqlc.narg(after_id)::uuid IS NULL OR CASE WHEN @closed_order::boolean
       THEN (t.status_changed_at, t.id) < (@after_changed::timestamptz, sqlc.narg(after_id)::uuid)
       ELSE (CASE t.priority WHEN 'urgent' THEN 0 WHEN 'high' THEN 1 WHEN 'normal' THEN 2 ELSE 3 END, t.status_changed_at, t.id)
            > (@after_rank::int, @after_changed::timestamptz, sqlc.narg(after_id)::uuid) END)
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
  AND (sqlc.narg(epic_id)::uuid IS NULL OR t.epic_id = sqlc.narg(epic_id)::uuid)
  AND (NOT @no_epic::boolean OR t.epic_id IS NULL)
  AND (@due::text = ''
       OR (@due::text = 'overdue' AND t.closed_at IS NULL AND t.due_on < @today::date)
       OR (@due::text = 'soon' AND t.closed_at IS NULL AND t.due_on BETWEEN @today::date AND @soon_until::date)
       OR (@due::text = 'none' AND t.due_on IS NULL))
  AND (sqlc.narg(tag_id)::uuid IS NULL OR EXISTS (
       SELECT 1 FROM task_tag_links l
       WHERE l.workspace_id = t.workspace_id AND l.task_id = t.id AND l.tag_id = sqlc.narg(tag_id)::uuid))
  AND (@query::text = '' OR t.title ILIKE '%' || @query::text || '%' OR t.number::text = @query::text OR t.id = sqlc.narg(ref_id)::uuid)
ORDER BY
  CASE WHEN NOT @closed_order::boolean THEN CASE t.priority WHEN 'urgent' THEN 0 WHEN 'high' THEN 1 WHEN 'normal' THEN 2 ELSE 3 END END,
  CASE WHEN NOT @closed_order::boolean THEN t.status_changed_at END,
  CASE WHEN NOT @closed_order::boolean THEN t.id END,
  t.status_changed_at DESC, t.id DESC
LIMIT @lim;

-- name: ConversationCounts :many
-- The number of linked conversations of a page of tasks in one query.
SELECT task_id, count(*) AS n FROM task_conversations
WHERE workspace_id = @workspace_id AND task_id = ANY(@task_ids::uuid[])
GROUP BY task_id;

-- name: CountOpenAssigned :many
-- The member's «мои» (task_mine, ADR-0025) by project, for the counters in
-- the menu (ADR-0022), and how many of them are blocked or wait for another
-- task.
SELECT project_id, count(*) AS n,
       count(*) FILTER (WHERE blocked_reason IS NOT NULL OR task_waiting(workspace_id, id)) AS waiting
FROM tasks
WHERE workspace_id = @workspace_id AND closed_at IS NULL AND task_mine(workspace_id, id, status, @user_id::uuid)
GROUP BY project_id
ORDER BY project_id;

-- name: ListQueues :many
SELECT q.id, q.project_id, q.name, q.created_at,
       coalesce((SELECT array_agg(m.user_id ORDER BY m.user_id) FROM task_queue_members m
                 WHERE m.workspace_id = q.workspace_id AND m.queue_id = q.id), '{}')::uuid[] AS member_ids,
       (SELECT count(*) FROM tasks t WHERE t.workspace_id = q.workspace_id AND t.queue_id = q.id AND t.closed_at IS NULL) AS open_tasks
FROM task_queues q
WHERE q.workspace_id = @workspace_id
  AND (sqlc.narg(project_id)::uuid IS NULL OR q.project_id = sqlc.narg(project_id)::uuid)
ORDER BY lower(q.name), q.id;

-- name: GetQueue :one
SELECT * FROM task_queues WHERE workspace_id = @workspace_id AND id = @id;

-- name: CountQueues :one
SELECT count(*) FROM task_queues WHERE workspace_id = @workspace_id AND project_id = @project_id;

-- name: InsertQueue :one
INSERT INTO task_queues (id, workspace_id, project_id, name, created_at)
VALUES (@id, @workspace_id, @project_id, @name, @created_at)
RETURNING *;

-- name: RenameQueue :one
UPDATE task_queues SET name = @name
WHERE workspace_id = @workspace_id AND id = @id
RETURNING *;

-- name: DeleteQueue :execrows
DELETE FROM task_queues WHERE workspace_id = @workspace_id AND id = @id;

-- name: ClearQueueMembers :exec
DELETE FROM task_queue_members WHERE workspace_id = @workspace_id AND queue_id = @queue_id;

-- name: AddQueueMember :exec
INSERT INTO task_queue_members (workspace_id, queue_id, user_id)
VALUES (@workspace_id, @queue_id, @user_id)
ON CONFLICT DO NOTHING;

-- name: QueueMemberIDs :many
SELECT user_id FROM task_queue_members
WHERE workspace_id = @workspace_id AND queue_id = @queue_id
ORDER BY user_id;

-- name: InsertActivity :exec
INSERT INTO task_activity (id, workspace_id, task_id, actor_id, kind, body, meta, created_at)
VALUES (@id, @workspace_id, @task_id, sqlc.narg(actor_id), @kind, sqlc.narg(body), @meta, @created_at);

-- name: ListActivity :many
-- The latest 500 lines of the feed, oldest first.
SELECT a.* FROM (
    SELECT * FROM task_activity
    WHERE workspace_id = @workspace_id AND task_id = @task_id
    ORDER BY id DESC
    LIMIT 500
) a
ORDER BY a.id;

-- name: LinkConversation :execrows
INSERT INTO task_conversations (workspace_id, task_id, conversation_id, created_by, created_at)
VALUES (@workspace_id, @task_id, @conversation_id, sqlc.narg(created_by), @created_at)
ON CONFLICT DO NOTHING;

-- name: UnlinkConversation :execrows
DELETE FROM task_conversations
WHERE workspace_id = @workspace_id AND task_id = @task_id AND conversation_id = @conversation_id;

-- name: TaskConversationIDs :many
SELECT conversation_id FROM task_conversations
WHERE workspace_id = @workspace_id AND task_id = @task_id
ORDER BY conversation_id; -- one order for every task: no deadlock between two tasks sharing conversations

-- name: ConversationTasks :many
-- The tasks of a conversation, oldest link first, and whether the viewer
-- sees each (task_visible): the others are only counted.
SELECT sqlc.embed(t),
       task_visible(t.workspace_id, t.project_id, t.id, t.created_by, @viewer::uuid, @see_all::boolean)::boolean AS visible
FROM tasks t
JOIN task_conversations l ON l.workspace_id = t.workspace_id AND l.task_id = t.id
WHERE l.workspace_id = @workspace_id AND l.conversation_id = @conversation_id
ORDER BY l.created_at, t.id;

-- name: HasOpenTask :one
-- Whether a task of the conversation is open: it waits for the fix.
SELECT EXISTS (
    SELECT 1 FROM tasks t
    JOIN task_conversations l ON l.workspace_id = t.workspace_id AND l.task_id = t.id
    WHERE l.workspace_id = @workspace_id AND l.conversation_id = @conversation_id AND t.closed_at IS NULL
);

-- name: DoneTask :many
-- The task of the conversation done most recently: the reply is drafted
-- from it.
SELECT t.* FROM tasks t
JOIN task_conversations l ON l.workspace_id = t.workspace_id AND l.task_id = t.id
WHERE l.workspace_id = @workspace_id AND l.conversation_id = @conversation_id AND t.status = 'done'
ORDER BY t.closed_at DESC, t.id DESC
LIMIT 1;

-- name: GetSettings :one
SELECT * FROM task_settings WHERE workspace_id = @workspace_id;

-- name: UpsertSettings :one
INSERT INTO task_settings (workspace_id, enabled, conversation_button, reply_ru, reply_en, updated_at)
VALUES (@workspace_id, @enabled, @conversation_button, sqlc.narg(reply_ru), sqlc.narg(reply_en), @updated_at)
ON CONFLICT (workspace_id) DO UPDATE
SET enabled = EXCLUDED.enabled, conversation_button = EXCLUDED.conversation_button,
    reply_ru = EXCLUDED.reply_ru, reply_en = EXCLUDED.reply_en, updated_at = EXCLUDED.updated_at
RETURNING *;

-- Files of tasks (migration 00033).

-- name: InsertTaskFile :one
INSERT INTO task_files (id, workspace_id, storage_key, file_name, content_type, size, uploaded_by, created_at)
VALUES (@id, @workspace_id, @storage_key, @file_name, @content_type, @size, @uploaded_by, @created_at)
RETURNING *;

-- name: LooseTaskFiles :many
-- Files of the member not taken yet, among ids.
SELECT * FROM task_files
WHERE workspace_id = @workspace_id AND id = ANY(@ids::uuid[]) AND uploaded_by = @uploaded_by
  AND task_id IS NULL AND attached_at IS NULL
ORDER BY id;

-- name: AttachTaskFiles :execrows
UPDATE task_files SET task_id = @task_id, activity_id = sqlc.narg(activity_id), attached_at = @attached_at
WHERE workspace_id = @workspace_id AND id = ANY(@ids::uuid[]) AND uploaded_by = @uploaded_by
  AND task_id IS NULL AND attached_at IS NULL;

-- name: TaskFiles :many
-- The files of a task, in the order they came.
SELECT * FROM task_files
WHERE workspace_id = @workspace_id AND task_id = @task_id
ORDER BY created_at, id;

-- name: CountTaskFiles :one
SELECT count(*) FROM task_files WHERE workspace_id = @workspace_id AND task_id = @task_id;

-- name: GetTaskFile :one
SELECT * FROM task_files WHERE workspace_id = @workspace_id AND id = @id;

-- name: DetachTaskFile :execrows
-- Removes a file from a task's description; the cleanup deletes it.
UPDATE task_files SET task_id = NULL
WHERE workspace_id = @workspace_id AND id = @id AND task_id = @task_id AND activity_id IS NULL;

-- name: DeleteTaskFile :exec
DELETE FROM task_files WHERE workspace_id = @workspace_id AND id = @id;

-- name: LooseTaskFilesToClean :many
-- Runs as tolkovo_system (policy system_see_loose): files a task gave up,
-- and files nobody took within the upload's lifetime.
SELECT id, workspace_id FROM task_files
WHERE task_id IS NULL AND (attached_at IS NOT NULL OR created_at < @before)
ORDER BY created_at
LIMIT @lim;

-- Tags of tasks (migration 00037).

-- name: ListTaskTags :many
-- Every tag of the workspace by name; the number is bounded by MaxTags.
SELECT * FROM task_tags
WHERE workspace_id = @workspace_id
ORDER BY lower(name), id;

-- name: CountTaskTags :one
SELECT count(*) FROM task_tags WHERE workspace_id = @workspace_id;

-- name: InsertTaskTag :one
INSERT INTO task_tags (id, workspace_id, name, color, created_by, created_at)
VALUES (@id, @workspace_id, @name, @color, sqlc.narg(created_by), @created_at)
RETURNING *;

-- name: UpdateTaskTag :one
UPDATE task_tags SET name = @name, color = @color
WHERE workspace_id = @workspace_id AND id = @id
RETURNING *;

-- name: DeleteTaskTag :execrows
DELETE FROM task_tags WHERE workspace_id = @workspace_id AND id = @id;

-- name: CountTaskTagsByID :one
SELECT count(*) FROM task_tags WHERE workspace_id = @workspace_id AND id = ANY(@ids::uuid[]);

-- name: TagsOfTasks :many
-- The tags of a page of tasks in one query, in the order they were put on.
SELECT task_id, tag_id FROM task_tag_links
WHERE workspace_id = @workspace_id AND task_id = ANY(@task_ids::uuid[])
ORDER BY task_id, created_at, tag_id;

-- name: AddTaskTags :many
-- Puts the tags on the task; returns the ones it did not have.
INSERT INTO task_tag_links (workspace_id, task_id, tag_id, created_at)
SELECT @workspace_id, @task_id, t, @created_at
FROM unnest(@tag_ids::uuid[]) AS t
ON CONFLICT DO NOTHING
RETURNING tag_id;

-- name: RemoveTaskTags :many
-- Takes every tag of the task not in keep off it; returns them.
DELETE FROM task_tag_links
WHERE workspace_id = @workspace_id AND task_id = @task_id
  AND NOT (tag_id = ANY(@keep::uuid[]))
RETURNING tag_id;

-- name: TopicQueue :one
-- A topic of the workspace and the project and queue of its tasks (topics
-- belongs to conversations; tasks only reads it). No row: no such topic.
SELECT id, task_project_id, task_queue_id FROM topics WHERE workspace_id = @workspace_id AND id = @id;

-- name: ConversationTopic :one
-- The topic of a conversation a task is created from.
SELECT topic_id FROM conversations WHERE workspace_id = @workspace_id AND id = @id;

-- name: ListColumnRules :many
-- The rules of the board's columns: the workspace's (queue_id NULL) and the
-- queues'.
SELECT * FROM task_column_rules
WHERE workspace_id = @workspace_id
ORDER BY queue_id NULLS FIRST, status;

-- name: DeleteColumnRules :exec
DELETE FROM task_column_rules WHERE workspace_id = @workspace_id;

-- name: InsertColumnRule :exec
INSERT INTO task_column_rules (workspace_id, queue_id, status, wip_limit, age_days)
VALUES (@workspace_id, sqlc.narg(queue_id), @status, sqlc.narg(wip_limit), sqlc.narg(age_days));

-- name: LockOpenTasksOf :many
-- The open tasks a member who leaves the team works on as an assignee
-- (ADR-0020, ADR-0025).
SELECT * FROM tasks
WHERE workspace_id = @workspace_id AND closed_at IS NULL AND task_person(workspace_id, id, @user_id::uuid, 'assignee')
ORDER BY id
FOR UPDATE;

-- name: SetTaskAssignee :one
-- assignee_id is the first assignee until R4 of ADR-0025.
UPDATE tasks
SET assignee_id = sqlc.narg(assignee_id), updated_at = @updated_at, version = version + 1
WHERE workspace_id = @workspace_id AND id = @id
RETURNING *;

-- name: RemoveQueueMember :exec
-- A member who left the team is told about no queue.
DELETE FROM task_queue_members WHERE workspace_id = @workspace_id AND user_id = @user_id;

-- name: IsLinked :one
-- Whether a task the viewer sees, open or closed, is linked to the
-- conversation: the programmer sees such conversations only (ADR-0020,
-- ADR-0022).
SELECT EXISTS (
    SELECT 1 FROM task_conversations l
    JOIN tasks t ON t.workspace_id = l.workspace_id AND t.id = l.task_id
    WHERE l.workspace_id = @workspace_id AND l.conversation_id = @conversation_id
      AND task_visible(t.workspace_id, t.project_id, t.id, t.created_by, @viewer::uuid, @see_all::boolean)
);

-- name: FlowTasks :many
-- The tasks the flow metrics read (ADR-0019, K3): open ones and those
-- closed since the period began, the newest first, with the filters and
-- the visibility of BoardTasks. Epics are not on the board (ADR-0023).
SELECT t.id, t.project_id, t.number, t.title, t.status, t.created_at, t.status_changed_at, t.closed_at,
       (t.blocked_reason IS NOT NULL OR task_waiting(t.workspace_id, t.id))::boolean AS blocked
FROM tasks t
WHERE t.workspace_id = @workspace_id AND t.kind = 'task'
  AND (t.closed_at IS NULL OR t.closed_at >= @since::timestamptz)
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
  AND (sqlc.narg(tag_id)::uuid IS NULL OR EXISTS (
       SELECT 1 FROM task_tag_links l
       WHERE l.workspace_id = t.workspace_id AND l.task_id = t.id AND l.tag_id = sqlc.narg(tag_id)::uuid))
ORDER BY t.id DESC
LIMIT @lim;

-- name: FlowStatusChanges :many
-- The history of statuses of these tasks, oldest first.
SELECT a.task_id, coalesce(a.meta->>'from', '')::text AS from_status, coalesce(a.meta->>'to', '')::text AS to_status, a.created_at
FROM task_activity a
WHERE a.workspace_id = @workspace_id AND a.kind = 'status' AND a.task_id = ANY(@task_ids::uuid[])
ORDER BY a.task_id, a.created_at, a.id;

-- name: WorkspaceTimezone :one
-- The days of the flow metrics follow the workspace's clock (workspaces
-- belongs to tenancy; read only).
SELECT timezone FROM workspaces WHERE id = @workspace_id;
