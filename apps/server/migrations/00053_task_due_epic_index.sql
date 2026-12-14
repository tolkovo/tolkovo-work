-- Indexes of due dates and epics (ADR-0023): the subtasks of an epic, and
-- the open tasks with a due date, which the worker scans for notices.
--
-- NO TRANSACTION: the indexes are built CONCURRENTLY, which cannot run
-- inside a transaction, so writers of tasks are never blocked (docs/00 §6.6).

-- +goose NO TRANSACTION

-- +goose Up
CREATE INDEX CONCURRENTLY IF NOT EXISTS tasks_epic_idx ON tasks (workspace_id, epic_id) WHERE epic_id IS NOT NULL;
CREATE INDEX CONCURRENTLY IF NOT EXISTS tasks_due_idx ON tasks (due_on) WHERE due_on IS NOT NULL AND closed_at IS NULL;

-- +goose Down
DROP INDEX CONCURRENTLY IF EXISTS tasks_due_idx;
DROP INDEX CONCURRENTLY IF EXISTS tasks_epic_idx;
