-- Back to one workflow per project: only each project's default workflow fits, so the
-- rules of every other workflow are dropped (movers and requirements go with their transitions).
DELETE FROM workflow_state_actions a USING workflows w WHERE w.id = a.workflow_id AND NOT w.is_default;
DELETE FROM workflow_transitions t USING workflows w WHERE w.id = t.workflow_id AND NOT w.is_default;
DELETE FROM workflow_states s USING workflows w WHERE w.id = s.workflow_id AND NOT w.is_default;

CREATE TABLE project_workflows (
    project_id UUID PRIMARY KEY REFERENCES projects(id) ON DELETE CASCADE,
    enabled    BOOLEAN NOT NULL DEFAULT FALSE,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

INSERT INTO project_workflows (project_id, enabled, updated_at)
SELECT project_id, enabled, updated_at
FROM workflows
WHERE is_default;

-- Transitions
DROP INDEX idx_workflow_transitions_one_auto;
CREATE UNIQUE INDEX idx_workflow_transitions_one_auto ON workflow_transitions(from_state_id) WHERE is_auto;
ALTER TABLE workflow_transitions DROP CONSTRAINT workflow_transitions_workflow_edge_key;
ALTER TABLE workflow_transitions ADD CONSTRAINT workflow_transitions_from_state_id_to_state_id_key UNIQUE (from_state_id, to_state_id);
ALTER TABLE workflow_transitions DROP COLUMN workflow_id;

-- State actions
ALTER TABLE workflow_state_actions DROP CONSTRAINT workflow_state_actions_workflow_state_fkey;
ALTER TABLE workflow_state_actions DROP CONSTRAINT workflow_state_actions_pkey;
ALTER TABLE workflow_state_actions ADD CONSTRAINT workflow_state_actions_pkey PRIMARY KEY (state_id, action, user_id);
ALTER TABLE workflow_state_actions DROP COLUMN workflow_id;

-- States
DROP INDEX idx_workflow_states_state_id;
ALTER TABLE workflow_states DROP CONSTRAINT workflow_states_pkey;
ALTER TABLE workflow_states ADD CONSTRAINT workflow_states_pkey PRIMARY KEY (state_id);
ALTER TABLE workflow_states DROP COLUMN workflow_id;

ALTER TABLE workflow_state_actions ADD CONSTRAINT workflow_state_actions_state_id_fkey
    FOREIGN KEY (state_id) REFERENCES workflow_states(state_id) ON DELETE CASCADE;

DROP TABLE workflows;
