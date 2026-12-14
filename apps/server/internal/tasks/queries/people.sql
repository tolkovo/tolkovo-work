-- People of tasks by role (migration 00055, ADR-0025).

-- name: PeopleOfTasks :many
-- The people of a page of tasks in one query: by task, by role, in the
-- order they came.
SELECT task_id, role, user_id FROM task_people
WHERE workspace_id = @workspace_id AND task_id = ANY(@task_ids::uuid[])
ORDER BY task_id, role, added_at, user_id;

-- name: AddPeople :exec
INSERT INTO task_people (workspace_id, task_id, role, user_id, added_at, added_by)
SELECT @workspace_id, @task_id, @role, u, @added_at, sqlc.narg(added_by)
FROM unnest(@user_ids::uuid[]) AS u
ON CONFLICT DO NOTHING;

-- name: RemovePeople :exec
DELETE FROM task_people
WHERE workspace_id = @workspace_id AND task_id = @task_id AND role = @role AND user_id = ANY(@user_ids::uuid[]);

-- name: RemovePersonEverywhere :exec
-- A member who leaves the team leaves every role of every task (ADR-0020);
-- their open tasks as an assignee were handed over first.
DELETE FROM task_people WHERE workspace_id = @workspace_id AND user_id = @user_id;

-- name: ActiveMembersAmong :many
-- Which of these users are members of the workspace: the others are no
-- one to put in a role. memberships belongs to tenancy; read only.
SELECT user_id FROM memberships
WHERE workspace_id = @workspace_id AND user_id = ANY(@user_ids::uuid[]) AND is_active
ORDER BY user_id;
