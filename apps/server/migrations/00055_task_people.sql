-- The people of a task by role (ADR-0025, R1). Owned by internal/tasks.
--
-- task_people: one row a person holds in a role of a task — reporter
-- (постановщик), assignee (исполнитель), tester (тестировщик), responsible
-- (ответственный); up to 10 people a role, checked by the server. Whose
-- turn it is follows from the status (task_turn): the rows do not move when
-- the status changes, so review_from is no longer written.
-- tasks.assignee_id stays until R4 as the first assignee, for the clients
-- of the API that read it.

-- +goose Up

CREATE TABLE task_people (
    workspace_id  uuid NOT NULL,
    task_id       uuid NOT NULL,
    role          text NOT NULL CHECK (role IN ('reporter', 'assignee', 'tester', 'responsible')),
    user_id       uuid NOT NULL,
    added_at      timestamptz NOT NULL,
    added_by      uuid,
    PRIMARY KEY (workspace_id, task_id, role, user_id),
    FOREIGN KEY (workspace_id, task_id) REFERENCES tasks (workspace_id, id) ON DELETE CASCADE,
    -- A member who leaves the team leaves every role (ADR-0020).
    FOREIGN KEY (workspace_id, user_id) REFERENCES memberships (workspace_id, user_id) ON DELETE CASCADE,
    FOREIGN KEY (workspace_id, added_by) REFERENCES memberships (workspace_id, user_id) ON DELETE SET NULL (added_by)
);
-- «Мои», «Участвую» and the filters by person.
CREATE INDEX task_people_user_idx ON task_people (workspace_id, user_id, role);

-- The tasks of today: the reporter is the author; the assignee is the one
-- who worked on it — on review the old hand-back (ADR-0020) gave the task
-- to its author and kept the worker in review_from.
ALTER TABLE tasks NO FORCE ROW LEVEL SECURITY;
INSERT INTO task_people (workspace_id, task_id, role, user_id, added_at)
SELECT workspace_id, id, 'reporter', created_by, created_at FROM tasks WHERE created_by IS NOT NULL;
INSERT INTO task_people (workspace_id, task_id, role, user_id, added_at)
SELECT workspace_id, id, 'assignee',
       CASE WHEN status IN ('review', 'verified') AND review_from IS NOT NULL THEN review_from ELSE assignee_id END,
       updated_at
FROM tasks
WHERE CASE WHEN status IN ('review', 'verified') AND review_from IS NOT NULL THEN review_from ELSE assignee_id END IS NOT NULL;
UPDATE tasks SET assignee_id = review_from WHERE status IN ('review', 'verified') AND review_from IS NOT NULL;
UPDATE tasks SET review_from = NULL WHERE review_from IS NOT NULL;
ALTER TABLE tasks FORCE ROW LEVEL SECURITY;

ALTER TABLE task_people ENABLE ROW LEVEL SECURITY;
ALTER TABLE task_people FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON task_people
    USING (workspace_id = app_current_workspace())
    WITH CHECK (workspace_id = app_current_workspace());
GRANT SELECT, INSERT, DELETE ON task_people TO tolkovo_app;

-- Whether p_user holds p_role in the task; p_user NULL: anyone does,
-- p_role NULL: any role.
CREATE FUNCTION task_person(p_ws uuid, p_task uuid, p_user uuid, p_role text) RETURNS boolean
    LANGUAGE sql STABLE
    AS $$ SELECT EXISTS (SELECT 1 FROM task_people p
                         WHERE p.workspace_id = p_ws AND p.task_id = p_task
                           AND (p_user IS NULL OR p.user_id = p_user)
                           AND (p_role IS NULL OR p.role = p_role)) $$;
GRANT EXECUTE ON FUNCTION task_person(uuid, uuid, uuid, text) TO tolkovo_app;

-- Whether the task is «mine» for p_user (ADR-0025): it is their turn — the
-- assignees' while open, in progress or verified, the testers' on review,
-- or the reporters' on review without testers — or they answer for it as
-- responsible while it is open. internal/tasks.Turn says the same in Go.
CREATE FUNCTION task_mine(p_ws uuid, p_task uuid, p_status text, p_user uuid) RETURNS boolean
    LANGUAGE sql STABLE
    AS $$ SELECT EXISTS (SELECT 1 FROM task_people p
                         WHERE p.workspace_id = p_ws AND p.task_id = p_task AND p.user_id = p_user
                           AND ((p.role = 'assignee' AND p_status IN ('open', 'in_progress', 'verified'))
                                OR (p.role = 'tester' AND p_status = 'review')
                                OR (p.role = 'reporter' AND p_status = 'review'
                                    AND NOT task_person(p_ws, p_task, NULL, 'tester'))
                                OR (p.role = 'responsible' AND p_status NOT IN ('done', 'canceled')))) $$;
GRANT EXECUTE ON FUNCTION task_mine(uuid, uuid, text, uuid) TO tolkovo_app;

-- Visibility (ADR-0022) now counts every person of the task, not only the
-- assignee: the task's id replaces p_assignee.
DROP FUNCTION task_visible(uuid, uuid, uuid, uuid, uuid, boolean);
CREATE FUNCTION task_visible(p_ws uuid, p_project uuid, p_task uuid, p_author uuid, p_viewer uuid, p_all boolean) RETURNS boolean
    LANGUAGE sql STABLE
    AS $$ SELECT coalesce(p_all, false)
              OR coalesce(p_viewer = p_author, false)
              OR task_person(p_ws, p_task, p_viewer, NULL)
              OR EXISTS (SELECT 1 FROM task_projects p
                         WHERE p.workspace_id = p_ws AND p.id = p_project AND p.access = 'team')
              OR EXISTS (SELECT 1 FROM task_project_members m
                         WHERE m.workspace_id = p_ws AND m.project_id = p_project AND m.user_id = p_viewer) $$;
GRANT EXECUTE ON FUNCTION task_visible(uuid, uuid, uuid, uuid, uuid, boolean) TO tolkovo_app;

-- Due notices go to the assignees and the responsible (ADR-0025): the worker
-- lists every open task with a due date; the tenant transaction picks the
-- people.
DROP POLICY system_see_due ON tasks;
CREATE POLICY system_see_due ON tasks FOR SELECT TO tolkovo_system
    USING (due_on IS NOT NULL AND closed_at IS NULL);

-- The feed says who joined or left a role.
ALTER TABLE task_activity DROP CONSTRAINT task_activity_kind_check;
ALTER TABLE task_activity ADD CONSTRAINT task_activity_kind_check
    CHECK (kind IN ('comment', 'created', 'status', 'assignee', 'queue', 'priority', 'edited', 'linked', 'unlinked', 'files', 'topic', 'tags',
                    'blocked', 'unblocked', 'link_added', 'link_removed', 'moved', 'due', 'epic', 'kind', 'start', 'people'));

-- +goose Down

ALTER TABLE task_activity NO FORCE ROW LEVEL SECURITY;
DELETE FROM task_activity WHERE kind = 'people';
ALTER TABLE task_activity FORCE ROW LEVEL SECURITY;
ALTER TABLE task_activity DROP CONSTRAINT task_activity_kind_check;
ALTER TABLE task_activity ADD CONSTRAINT task_activity_kind_check
    CHECK (kind IN ('comment', 'created', 'status', 'assignee', 'queue', 'priority', 'edited', 'linked', 'unlinked', 'files', 'topic', 'tags',
                    'blocked', 'unblocked', 'link_added', 'link_removed', 'moved', 'due', 'epic', 'kind', 'start'));

DROP POLICY system_see_due ON tasks;
CREATE POLICY system_see_due ON tasks FOR SELECT TO tolkovo_system
    USING (due_on IS NOT NULL AND closed_at IS NULL AND assignee_id IS NOT NULL);

DROP FUNCTION task_visible(uuid, uuid, uuid, uuid, uuid, boolean);
CREATE FUNCTION task_visible(p_ws uuid, p_project uuid, p_author uuid, p_assignee uuid, p_viewer uuid, p_all boolean) RETURNS boolean
    LANGUAGE sql STABLE
    AS $$ SELECT coalesce(p_all, false)
              OR coalesce(p_viewer = p_author, false)
              OR coalesce(p_viewer = p_assignee, false)
              OR EXISTS (SELECT 1 FROM task_projects p
                         WHERE p.workspace_id = p_ws AND p.id = p_project AND p.access = 'team')
              OR EXISTS (SELECT 1 FROM task_project_members m
                         WHERE m.workspace_id = p_ws AND m.project_id = p_project AND m.user_id = p_viewer) $$;
GRANT EXECUTE ON FUNCTION task_visible(uuid, uuid, uuid, uuid, uuid, boolean) TO tolkovo_app;
DROP FUNCTION task_mine(uuid, uuid, text, uuid);
DROP FUNCTION task_person(uuid, uuid, uuid, text);

-- The first assignee goes back to tasks.assignee_id; testers, the
-- responsible and changed reporters are lost.
ALTER TABLE tasks NO FORCE ROW LEVEL SECURITY;
UPDATE tasks t SET assignee_id = (
    SELECT p.user_id FROM task_people p
    WHERE p.workspace_id = t.workspace_id AND p.task_id = t.id AND p.role = 'assignee'
    ORDER BY p.added_at, p.user_id LIMIT 1);
ALTER TABLE tasks FORCE ROW LEVEL SECURITY;
DROP TABLE task_people;
