DROP VIEW IF EXISTS task_workflows;
DROP INDEX IF EXISTS idx_tasks_task_type_id;
ALTER TABLE tasks DROP COLUMN IF EXISTS task_type_id;
DROP TABLE IF EXISTS task_types;
-- Postgres cannot drop enum values, so task_type_changed remains in activity_type.
