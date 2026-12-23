-- ==================== WORKFLOW ENGINE ====================

-- name: GetDefaultWorkflow :one
-- The project's default workflow: the one tasks follow until task types pick another.
SELECT id, project_id, name, is_default, enabled, created_at, updated_at
FROM workflows
WHERE project_id = sqlc.arg('project_id') AND is_default;

-- name: GetWorkflow :one
SELECT id, project_id, name, is_default, enabled, created_at, updated_at
FROM workflows
WHERE id = sqlc.arg('id');

-- name: UpsertDefaultWorkflow :one
INSERT INTO workflows (project_id, name, is_default)
VALUES (sqlc.arg('project_id'), 'Default', TRUE)
ON CONFLICT (project_id) WHERE is_default DO UPDATE SET updated_at = NOW()
RETURNING id;

-- name: SetWorkflowEnabled :execrows
UPDATE workflows
SET enabled = sqlc.arg('enabled'), updated_at = NOW()
WHERE id = sqlc.arg('id');

-- name: ListWorkflowStates :many
SELECT state_id, project_id, is_entry, pos_x, pos_y, requires_due_date, requires_assignee, requires_estimate, workflow_id
FROM workflow_states
WHERE workflow_id = sqlc.arg('workflow_id');

-- name: GetWorkflowState :one
SELECT state_id, project_id, is_entry, pos_x, pos_y, requires_due_date, requires_assignee, requires_estimate, workflow_id
FROM workflow_states
WHERE workflow_id = sqlc.arg('workflow_id') AND state_id = sqlc.arg('state_id');

-- name: DeleteWorkflowStates :exec
DELETE FROM workflow_states WHERE workflow_id = sqlc.arg('workflow_id');

-- name: CreateWorkflowState :exec
INSERT INTO workflow_states (workflow_id, state_id, project_id, is_entry, pos_x, pos_y, requires_due_date, requires_assignee, requires_estimate)
VALUES (sqlc.arg('workflow_id'), sqlc.arg('state_id'), sqlc.arg('project_id'), sqlc.arg('is_entry'), sqlc.arg('pos_x'), sqlc.arg('pos_y'),
        sqlc.arg('requires_due_date'), sqlc.arg('requires_assignee'), sqlc.arg('requires_estimate'));

-- name: GetTaskRequiredFields :one
-- Which of the fields a workflow state can require the task has now.
SELECT (t.due_date IS NOT NULL)::boolean AS has_due_date,
       (t.estimate IS NOT NULL)::boolean AS has_estimate,
       ARRAY(SELECT ta.user_id FROM task_assignees ta WHERE ta.task_id = t.id)::uuid[] AS assignee_ids
FROM tasks t
WHERE t.id = $1;

-- name: ListWorkflowTransitions :many
SELECT id, project_id, from_state_id, to_state_id, allow_assignees, allow_creator, is_auto, workflow_id
FROM workflow_transitions
WHERE workflow_id = sqlc.arg('workflow_id');

-- name: GetWorkflowTransition :one
SELECT id, project_id, from_state_id, to_state_id, allow_assignees, allow_creator, is_auto, workflow_id
FROM workflow_transitions
WHERE workflow_id = sqlc.arg('workflow_id')
  AND from_state_id = sqlc.arg('from_state_id') AND to_state_id = sqlc.arg('to_state_id');

-- name: GetAutoWorkflowTransition :one
SELECT id, to_state_id
FROM workflow_transitions
WHERE workflow_id = sqlc.arg('workflow_id') AND from_state_id = sqlc.arg('from_state_id') AND is_auto;

-- name: DeleteWorkflowTransitions :exec
DELETE FROM workflow_transitions WHERE workflow_id = sqlc.arg('workflow_id');

-- name: CreateWorkflowTransition :one
INSERT INTO workflow_transitions (workflow_id, project_id, from_state_id, to_state_id, allow_assignees, allow_creator, is_auto)
VALUES (sqlc.arg('workflow_id'), sqlc.arg('project_id'), sqlc.arg('from_state_id'), sqlc.arg('to_state_id'), sqlc.arg('allow_assignees'), sqlc.arg('allow_creator'), sqlc.arg('is_auto'))
RETURNING id;

-- name: ListWorkflowTransitionMovers :many
SELECT m.transition_id, m.user_id
FROM workflow_transition_movers m
JOIN workflow_transitions t ON t.id = m.transition_id
WHERE t.workflow_id = sqlc.arg('workflow_id');

-- name: ListTransitionMoverIDs :many
SELECT user_id FROM workflow_transition_movers WHERE transition_id = $1;

-- name: AddWorkflowTransitionMover :exec
INSERT INTO workflow_transition_movers (transition_id, user_id)
VALUES (sqlc.arg('transition_id'), sqlc.arg('user_id'))
ON CONFLICT DO NOTHING;

-- name: ListWorkflowTransitionRequirements :many
SELECT r.transition_id, r.state_id
FROM workflow_transition_requirements r
JOIN workflow_transitions t ON t.id = r.transition_id
WHERE t.workflow_id = sqlc.arg('workflow_id');

-- name: ListTransitionRequiredStateIDs :many
SELECT state_id FROM workflow_transition_requirements WHERE transition_id = $1;

-- name: AddWorkflowTransitionRequirement :exec
INSERT INTO workflow_transition_requirements (transition_id, state_id)
VALUES (sqlc.arg('transition_id'), sqlc.arg('state_id'))
ON CONFLICT DO NOTHING;

-- name: CountVisitedStates :one
SELECT COUNT(DISTINCT new_value->>'state_id')
FROM activity_log
WHERE task_id = sqlc.arg('task_id')
  AND activity_type IN ('task_created', 'state_changed', 'task_moved')
  AND new_value->>'state_id' = ANY(sqlc.arg('state_ids')::text[]);

-- name: ListWorkflowStateActions :many
SELECT state_id, action, user_id, workflow_id
FROM workflow_state_actions
WHERE workflow_id = sqlc.arg('workflow_id');

-- name: ListStateActions :many
SELECT action, user_id
FROM workflow_state_actions
WHERE workflow_id = sqlc.arg('workflow_id') AND state_id = sqlc.arg('state_id');

-- name: AddWorkflowStateAction :exec
INSERT INTO workflow_state_actions (workflow_id, state_id, action, user_id)
VALUES (sqlc.arg('workflow_id'), sqlc.arg('state_id'), sqlc.arg('action'), sqlc.arg('user_id'))
ON CONFLICT DO NOTHING;

-- name: ListTasksInAutoTransitionStates :many
-- Tasks parked in the source state of one of the workflow's automatic transitions.
SELECT t.id, t.task_number, t.title, t.state_id
FROM workflows w
JOIN workflow_transitions wt ON wt.workflow_id = w.id AND wt.is_auto
JOIN tasks t ON t.project_id = w.project_id AND t.state_id = wt.from_state_id
WHERE w.id = sqlc.arg('workflow_id') AND t.deleted_at IS NULL;
