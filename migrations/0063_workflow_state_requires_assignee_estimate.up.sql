-- A workflow state can require an assignee and an estimate before a task enters it.
ALTER TABLE workflow_states
    ADD COLUMN requires_assignee BOOLEAN NOT NULL DEFAULT FALSE,
    ADD COLUMN requires_estimate BOOLEAN NOT NULL DEFAULT FALSE;
