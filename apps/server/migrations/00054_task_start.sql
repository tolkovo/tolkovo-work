-- The start of a task, for the Gantt chart (ADR-0024). Owned by
-- internal/tasks.
--
-- start_on: the day work on a task starts; the bar of the chart runs from
-- it, or from the day the task was created, to due_on. A start may stand
-- without a due date, never after it.

-- +goose Up

ALTER TABLE tasks ADD COLUMN start_on date;
ALTER TABLE tasks ADD CONSTRAINT tasks_start_on_check CHECK (start_on BETWEEN DATE '2000-01-01' AND DATE '2100-12-31') NOT VALID;
ALTER TABLE tasks VALIDATE CONSTRAINT tasks_start_on_check;
ALTER TABLE tasks ADD CONSTRAINT tasks_start_due_check CHECK (start_on <= due_on) NOT VALID;
ALTER TABLE tasks VALIDATE CONSTRAINT tasks_start_due_check;

-- The feed says the start changed.
ALTER TABLE task_activity DROP CONSTRAINT task_activity_kind_check;
ALTER TABLE task_activity ADD CONSTRAINT task_activity_kind_check
    CHECK (kind IN ('comment', 'created', 'status', 'assignee', 'queue', 'priority', 'edited', 'linked', 'unlinked', 'files', 'topic', 'tags',
                    'blocked', 'unblocked', 'link_added', 'link_removed', 'moved', 'due', 'epic', 'kind', 'start'));

-- +goose Down

ALTER TABLE task_activity NO FORCE ROW LEVEL SECURITY;
DELETE FROM task_activity WHERE kind = 'start';
ALTER TABLE task_activity FORCE ROW LEVEL SECURITY;
ALTER TABLE task_activity DROP CONSTRAINT task_activity_kind_check;
ALTER TABLE task_activity ADD CONSTRAINT task_activity_kind_check
    CHECK (kind IN ('comment', 'created', 'status', 'assignee', 'queue', 'priority', 'edited', 'linked', 'unlinked', 'files', 'topic', 'tags',
                    'blocked', 'unblocked', 'link_added', 'link_removed', 'moved', 'due', 'epic', 'kind'));
ALTER TABLE tasks DROP COLUMN start_on;
