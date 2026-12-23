-- A project can hold several workflows. A workflows row owns what project_workflows
-- held, and every workflow rule table is keyed by workflow_id. Each existing project
-- keeps its one workflow as its default, named "Default", so nothing changes for it.
CREATE TABLE workflows (
    id         UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    project_id UUID NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    name       VARCHAR(100) NOT NULL,
    is_default BOOLEAN NOT NULL DEFAULT FALSE,
    enabled    BOOLEAN NOT NULL DEFAULT FALSE,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    UNIQUE (project_id, name)
);

CREATE UNIQUE INDEX idx_workflows_one_default ON workflows(project_id) WHERE is_default;

INSERT INTO workflows (project_id, name, is_default, enabled, updated_at)
SELECT project_id, 'Default', TRUE, enabled, updated_at
FROM project_workflows;

-- The state actions' key points at workflow_states(state_id), which is about to stop
-- being unique on its own; it comes back below as (workflow_id, state_id).
ALTER TABLE workflow_state_actions DROP CONSTRAINT workflow_state_actions_state_id_fkey;

-- States. Rows of a project that never saved a workflow had no effect; they are dropped.
ALTER TABLE workflow_states ADD COLUMN workflow_id UUID REFERENCES workflows(id) ON DELETE CASCADE;
UPDATE workflow_states s SET workflow_id = w.id FROM workflows w WHERE w.project_id = s.project_id;
DELETE FROM workflow_states WHERE workflow_id IS NULL;
ALTER TABLE workflow_states ALTER COLUMN workflow_id SET NOT NULL;
ALTER TABLE workflow_states DROP CONSTRAINT workflow_states_pkey;
ALTER TABLE workflow_states ADD CONSTRAINT workflow_states_pkey PRIMARY KEY (workflow_id, state_id);
CREATE INDEX idx_workflow_states_state_id ON workflow_states(state_id);

-- On-enter actions follow their state's workflow.
ALTER TABLE workflow_state_actions ADD COLUMN workflow_id UUID;
UPDATE workflow_state_actions a SET workflow_id = s.workflow_id FROM workflow_states s WHERE s.state_id = a.state_id;
DELETE FROM workflow_state_actions WHERE workflow_id IS NULL;
ALTER TABLE workflow_state_actions ALTER COLUMN workflow_id SET NOT NULL;
ALTER TABLE workflow_state_actions DROP CONSTRAINT workflow_state_actions_pkey;
ALTER TABLE workflow_state_actions ADD CONSTRAINT workflow_state_actions_pkey PRIMARY KEY (workflow_id, state_id, action, user_id);
ALTER TABLE workflow_state_actions ADD CONSTRAINT workflow_state_actions_workflow_state_fkey
    FOREIGN KEY (workflow_id, state_id) REFERENCES workflow_states(workflow_id, state_id) ON DELETE CASCADE;

-- Transitions: an edge, and a state's one automatic edge, are unique per workflow.
ALTER TABLE workflow_transitions ADD COLUMN workflow_id UUID REFERENCES workflows(id) ON DELETE CASCADE;
UPDATE workflow_transitions t SET workflow_id = w.id FROM workflows w WHERE w.project_id = t.project_id;
DELETE FROM workflow_transitions WHERE workflow_id IS NULL;
ALTER TABLE workflow_transitions ALTER COLUMN workflow_id SET NOT NULL;
ALTER TABLE workflow_transitions DROP CONSTRAINT workflow_transitions_from_state_id_to_state_id_key;
ALTER TABLE workflow_transitions ADD CONSTRAINT workflow_transitions_workflow_edge_key UNIQUE (workflow_id, from_state_id, to_state_id);
DROP INDEX idx_workflow_transitions_one_auto;
CREATE UNIQUE INDEX idx_workflow_transitions_one_auto ON workflow_transitions(workflow_id, from_state_id) WHERE is_auto;

DROP TABLE project_workflows;
