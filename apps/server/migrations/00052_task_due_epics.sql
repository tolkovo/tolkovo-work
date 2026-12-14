-- Due dates and epics of tasks (ADR-0023). Owned by internal/tasks.
--
-- due_on: the day a task is due; it is overdue once that day is over in
-- the workspace's time zone. due_notice: what the assignee was told about
-- the current due date (soon, then overdue), so each notice goes once.
-- kind: a task or an epic; epic_id: the epic a task belongs to, in the same
-- project (checked by the server). An epic is never in an epic.

-- +goose Up

ALTER TABLE tasks ADD COLUMN due_on date;
ALTER TABLE tasks ADD COLUMN due_notice text;
ALTER TABLE tasks ADD CONSTRAINT tasks_due_on_check CHECK (due_on BETWEEN DATE '2000-01-01' AND DATE '2100-12-31') NOT VALID;
ALTER TABLE tasks VALIDATE CONSTRAINT tasks_due_on_check;
ALTER TABLE tasks ADD CONSTRAINT tasks_due_notice_check CHECK (due_notice IN ('soon', 'overdue')) NOT VALID;
ALTER TABLE tasks VALIDATE CONSTRAINT tasks_due_notice_check;

ALTER TABLE tasks ADD COLUMN kind text NOT NULL DEFAULT 'task';
ALTER TABLE tasks ADD COLUMN epic_id uuid;
ALTER TABLE tasks ADD CONSTRAINT tasks_kind_check CHECK (kind IN ('task', 'epic')) NOT VALID;
ALTER TABLE tasks VALIDATE CONSTRAINT tasks_kind_check;
ALTER TABLE tasks ADD CONSTRAINT tasks_epic_kind_check CHECK (kind = 'task' OR epic_id IS NULL) NOT VALID;
ALTER TABLE tasks VALIDATE CONSTRAINT tasks_epic_kind_check;
ALTER TABLE tasks ADD CONSTRAINT tasks_epic_self_check CHECK (epic_id <> id) NOT VALID;
ALTER TABLE tasks VALIDATE CONSTRAINT tasks_epic_self_check;
ALTER TABLE tasks ADD CONSTRAINT tasks_epic_fk
    FOREIGN KEY (workspace_id, epic_id) REFERENCES tasks (workspace_id, id) ON DELETE SET NULL (epic_id) NOT VALID;
ALTER TABLE tasks VALIDATE CONSTRAINT tasks_epic_fk;

-- The worker finds the open assigned tasks due soon in every workspace
-- (ids and dates only) and tells each assignee in its tenant transaction.
CREATE POLICY system_see_due ON tasks FOR SELECT TO tolkovo_system
    USING (due_on IS NOT NULL AND closed_at IS NULL AND assignee_id IS NOT NULL);
GRANT SELECT (id, workspace_id, due_on, due_notice, closed_at, assignee_id) ON tasks TO tolkovo_system;

-- The feed says the due date, the epic or the kind changed.
ALTER TABLE task_activity DROP CONSTRAINT task_activity_kind_check;
ALTER TABLE task_activity ADD CONSTRAINT task_activity_kind_check
    CHECK (kind IN ('comment', 'created', 'status', 'assignee', 'queue', 'priority', 'edited', 'linked', 'unlinked', 'files', 'topic', 'tags',
                    'blocked', 'unblocked', 'link_added', 'link_removed', 'moved', 'due', 'epic', 'kind'));

-- +goose Down

ALTER TABLE task_activity NO FORCE ROW LEVEL SECURITY;
DELETE FROM task_activity WHERE kind IN ('due', 'epic', 'kind');
ALTER TABLE task_activity FORCE ROW LEVEL SECURITY;
ALTER TABLE task_activity DROP CONSTRAINT task_activity_kind_check;
ALTER TABLE task_activity ADD CONSTRAINT task_activity_kind_check
    CHECK (kind IN ('comment', 'created', 'status', 'assignee', 'queue', 'priority', 'edited', 'linked', 'unlinked', 'files', 'topic', 'tags',
                    'blocked', 'unblocked', 'link_added', 'link_removed', 'moved'));
REVOKE SELECT (id, workspace_id, due_on, due_notice, closed_at, assignee_id) ON tasks FROM tolkovo_system;
DROP POLICY system_see_due ON tasks;
ALTER TABLE tasks DROP CONSTRAINT tasks_epic_fk;
ALTER TABLE tasks DROP COLUMN epic_id;
ALTER TABLE tasks DROP COLUMN kind;
ALTER TABLE tasks DROP COLUMN due_notice;
ALTER TABLE tasks DROP COLUMN due_on;
