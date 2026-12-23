-- A state can require a due date: tasks without one cannot enter it.
ALTER TABLE workflow_states ADD COLUMN requires_due_date BOOLEAN NOT NULL DEFAULT FALSE;
