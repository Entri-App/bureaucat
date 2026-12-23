-- Task types are per project. A type may name the workflow its tasks follow; the
-- task_workflows view resolves each task to that workflow, or to the project's default.
CREATE TABLE task_types (
    id          UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    project_id  UUID NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    name        VARCHAR(50) NOT NULL,
    color       VARCHAR(7) NOT NULL DEFAULT '#6b7280',
    workflow_id UUID REFERENCES workflows(id) ON DELETE RESTRICT,
    position    INT NOT NULL DEFAULT 0,
    created_at  TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    UNIQUE (project_id, name)
);

CREATE INDEX idx_task_types_workflow_id ON task_types(workflow_id);

ALTER TABLE tasks ADD COLUMN task_type_id UUID REFERENCES task_types(id) ON DELETE RESTRICT;
CREATE INDEX idx_tasks_task_type_id ON tasks(task_type_id) WHERE task_type_id IS NOT NULL;

CREATE VIEW task_workflows AS
SELECT t.id AS task_id, COALESCE(tt.workflow_id, dw.id) AS workflow_id
FROM tasks t
LEFT JOIN task_types tt ON tt.id = t.task_type_id
LEFT JOIN workflows dw ON dw.project_id = t.project_id AND dw.is_default;

ALTER TYPE activity_type ADD VALUE IF NOT EXISTS 'task_type_changed';
