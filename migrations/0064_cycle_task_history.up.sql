-- A task can stay in the cycles it was carried over from: those memberships are kept as
-- history (is_current false), and only one membership per task is current.
ALTER TABLE cycle_tasks ADD COLUMN is_current BOOLEAN NOT NULL DEFAULT TRUE;
ALTER TABLE cycle_tasks DROP CONSTRAINT cycle_tasks_task_id_key;
CREATE UNIQUE INDEX cycle_tasks_one_current ON cycle_tasks(task_id) WHERE is_current;
