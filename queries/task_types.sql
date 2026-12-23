-- ==================== TASK TYPES ====================

-- name: ListTaskTypes :many
SELECT tt.id, tt.project_id, tt.name, tt.color, tt.workflow_id, tt.position, tt.created_at,
       (SELECT COUNT(*) FROM tasks t WHERE t.task_type_id = tt.id AND t.deleted_at IS NULL)::int AS task_count
FROM task_types tt
WHERE tt.project_id = sqlc.arg('project_id')
ORDER BY tt.position, tt.name;

-- name: GetTaskType :one
SELECT id, project_id, name, color, workflow_id, position, created_at
FROM task_types
WHERE id = sqlc.arg('id');

-- name: GetTaskTypeForUpdate :one
SELECT id, project_id, name, color, workflow_id, position, created_at
FROM task_types
WHERE id = sqlc.arg('id')
FOR UPDATE;

-- name: ShareTaskType :one
-- Keeps the type from being pointed at another workflow or deleted until commit.
-- Taken before ShareProjectWorkflows, the order a remap locks them in.
SELECT id FROM task_types
WHERE id = sqlc.arg('id')
FOR SHARE;

-- name: GetTaskTypeByName :one
SELECT id, project_id, name, color, workflow_id, position, created_at
FROM task_types
WHERE project_id = sqlc.arg('project_id') AND LOWER(name) = LOWER(sqlc.arg('name')::text);

-- name: CreateTaskType :one
INSERT INTO task_types (project_id, name, color, workflow_id, position)
VALUES (sqlc.arg('project_id'), sqlc.arg('name'), sqlc.arg('color'), sqlc.narg('workflow_id'), sqlc.arg('position'))
RETURNING id, project_id, name, color, workflow_id, position, created_at;

-- name: UpdateTaskType :one
UPDATE task_types
SET name = COALESCE(sqlc.narg('name'), name),
    color = COALESCE(sqlc.narg('color'), color),
    position = COALESCE(sqlc.narg('position')::int, position),
    workflow_id = CASE WHEN sqlc.arg('set_workflow')::bool THEN sqlc.narg('workflow_id')::uuid ELSE workflow_id END
WHERE id = sqlc.arg('id')
RETURNING id, project_id, name, color, workflow_id, position, created_at;

-- name: DeleteTaskType :execrows
DELETE FROM task_types WHERE id = sqlc.arg('id');

-- name: CountTasksOfType :one
SELECT COUNT(*)::int FROM tasks
WHERE task_type_id = sqlc.arg('task_type_id') AND deleted_at IS NULL;

-- name: ListTaskTypesForTasks :many
SELECT t.id AS task_id, tt.id AS task_type_id, tt.name, tt.color
FROM tasks t
JOIN task_types tt ON tt.id = t.task_type_id
WHERE t.id = ANY(@task_ids::uuid[]);

-- name: ClearTaskTypeOnDeletedTasks :exec
-- Soft-deleted tasks no longer count as users of a type, but still hold its foreign key.
UPDATE tasks SET task_type_id = NULL
WHERE task_type_id = sqlc.arg('task_type_id') AND deleted_at IS NOT NULL;

-- name: CountTasksOfTypeOutsideWorkflow :one
-- Live tasks of the type whose state the workflow does not use.
SELECT COUNT(*)::int FROM tasks t
WHERE t.task_type_id = sqlc.arg('task_type_id') AND t.deleted_at IS NULL
  AND NOT EXISTS (
      SELECT 1 FROM workflow_states ws
      WHERE ws.workflow_id = sqlc.arg('workflow_id') AND ws.state_id = t.state_id
  );
