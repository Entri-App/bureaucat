-- ==================== WORKFLOW ENGINE ====================

-- name: GetDefaultWorkflow :one
-- The project's default workflow: the one tasks follow until task types pick another.
SELECT id, project_id, name, is_default, enabled, created_at, updated_at
FROM workflows
WHERE project_id = sqlc.arg('project_id') AND is_default;

-- name: GetTaskWorkflow :one
-- The workflow a task follows: its type's, else the project's default. No row when
-- there is none.
SELECT w.id, w.name, w.enabled
FROM task_workflows tw
JOIN workflows w ON w.id = tw.workflow_id
WHERE tw.task_id = sqlc.arg('task_id');

-- name: ResolveWorkflow :one
-- The workflow a task of the given type (NULL: no type) in the project follows: the
-- type's, else the project's default. No row when there is none.
SELECT w.id, w.name, w.enabled
FROM workflows w
WHERE w.id = COALESCE(
    (SELECT tt.workflow_id FROM task_types tt
     WHERE tt.id = sqlc.narg('task_type_id')::uuid AND tt.project_id = sqlc.arg('project_id')),
    (SELECT d.id FROM workflows d WHERE d.project_id = sqlc.arg('project_id') AND d.is_default));

-- name: GetWorkflow :one
SELECT id, project_id, name, is_default, enabled, created_at, updated_at
FROM workflows
WHERE id = sqlc.arg('id');

-- name: GetWorkflowForUpdate :one
SELECT id, project_id, name, is_default, enabled, created_at, updated_at
FROM workflows
WHERE id = sqlc.arg('id')
FOR UPDATE;

-- name: GetDefaultWorkflowForUpdate :one
SELECT id, project_id, name, is_default, enabled, created_at, updated_at
FROM workflows
WHERE project_id = sqlc.arg('project_id') AND is_default
FOR UPDATE;

-- name: GetWorkflowForShare :one
-- Keeps the workflow from being disabled, deleted or swapped as default until commit.
SELECT id, project_id, name, is_default, enabled, created_at, updated_at
FROM workflows
WHERE id = sqlc.arg('id')
FOR SHARE;

-- name: ShareProjectWorkflows :many
-- Share-locks every workflow of the project in the same id order LockProjectWorkflows
-- uses, so a reader holding several of them can't deadlock with a default swap.
-- Rows read after waiting are their latest versions, so is_default is current.
SELECT id, project_id, name, is_default, enabled, created_at, updated_at
FROM workflows
WHERE project_id = sqlc.arg('project_id')
ORDER BY id
FOR SHARE;

-- name: LockProjectWorkflows :many
-- Row-locks every workflow of the project, in a fixed order, for a default swap.
SELECT id FROM workflows
WHERE project_id = sqlc.arg('project_id')
ORDER BY id
FOR UPDATE;

-- name: CreateDefaultWorkflowIfMissing :one
-- The old single-workflow endpoints' first save. No row when a concurrent save won.
INSERT INTO workflows (project_id, name, is_default)
VALUES (sqlc.arg('project_id'), 'Default', TRUE)
ON CONFLICT DO NOTHING
RETURNING id, project_id, name, is_default, enabled, created_at, updated_at;

-- name: CreateWorkflow :one
-- The first workflow of a project becomes its default.
INSERT INTO workflows (project_id, name, is_default)
VALUES (sqlc.arg('project_id'), sqlc.arg('name'),
        NOT EXISTS (SELECT 1 FROM workflows w WHERE w.project_id = sqlc.arg('project_id') AND w.is_default))
RETURNING id, project_id, name, is_default, enabled, created_at, updated_at;

-- name: RenameWorkflow :exec
UPDATE workflows
SET name = sqlc.arg('name'), updated_at = NOW()
WHERE id = sqlc.arg('id');

-- name: TouchWorkflow :exec
UPDATE workflows SET updated_at = NOW() WHERE id = sqlc.arg('id');

-- name: ListWorkflows :many
SELECT w.id, w.name, w.is_default, w.enabled,
       COALESCE((SELECT array_agg(tt.id ORDER BY tt.position, tt.name) FROM task_types tt WHERE tt.workflow_id = w.id),
                '{}')::uuid[] AS task_type_ids,
       (SELECT COUNT(*) FROM workflow_states ws WHERE ws.workflow_id = w.id)::int AS state_count
FROM workflows w
WHERE w.project_id = sqlc.arg('project_id')
ORDER BY w.created_at, w.name;

-- name: ListTaskTypeIDsForWorkflow :many
SELECT id FROM task_types
WHERE workflow_id = sqlc.arg('workflow_id')
ORDER BY position, name;

-- name: ClearDefaultWorkflow :exec
UPDATE workflows
SET is_default = FALSE, updated_at = NOW()
WHERE project_id = sqlc.arg('project_id') AND is_default;

-- name: SetDefaultWorkflow :execrows
UPDATE workflows
SET is_default = TRUE, updated_at = NOW()
WHERE id = sqlc.arg('id');

-- name: DeleteWorkflow :execrows
DELETE FROM workflows WHERE id = sqlc.arg('id');

-- name: CountTaskTypesForWorkflow :one
SELECT COUNT(*)::int FROM task_types WHERE workflow_id = sqlc.arg('workflow_id');

-- name: CountWorkflowStates :one
SELECT COUNT(*)::int FROM workflow_states WHERE workflow_id = sqlc.arg('workflow_id');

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
-- Tasks that follow the workflow and are parked in the source state of one of its
-- automatic transitions.
SELECT t.id, t.task_number, t.title, t.state_id
FROM workflows w
JOIN workflow_transitions wt ON wt.workflow_id = w.id AND wt.is_auto
JOIN tasks t ON t.project_id = w.project_id AND t.state_id = wt.from_state_id
JOIN task_workflows tw ON tw.task_id = t.id AND tw.workflow_id = w.id
WHERE w.id = sqlc.arg('workflow_id') AND t.deleted_at IS NULL;

-- name: CountDefaultFollowersOutsideWorkflow :one
-- Live tasks that follow the project's default workflow (no type, or a type with no
-- workflow) whose state the given workflow does not use.
SELECT COUNT(*)::int FROM tasks t
LEFT JOIN task_types tt ON tt.id = t.task_type_id
WHERE t.project_id = sqlc.arg('project_id') AND t.deleted_at IS NULL
  AND tt.workflow_id IS NULL
  AND NOT EXISTS (
      SELECT 1 FROM workflow_states ws
      WHERE ws.workflow_id = sqlc.arg('workflow_id') AND ws.state_id = t.state_id
  );
