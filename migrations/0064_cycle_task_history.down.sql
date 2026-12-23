DELETE FROM cycle_tasks WHERE NOT is_current;
DROP INDEX cycle_tasks_one_current;
ALTER TABLE cycle_tasks ADD CONSTRAINT cycle_tasks_task_id_key UNIQUE (task_id);
ALTER TABLE cycle_tasks DROP COLUMN is_current;
