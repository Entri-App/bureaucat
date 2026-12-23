-- ==================== CYCLES ====================

-- name: CreateCycle :one
INSERT INTO cycles (project_id, title, description, start_date, end_date, created_by)
VALUES ($1, $2, $3, $4, $5, $6)
RETURNING id, project_id, title, description, start_date, end_date, created_by, created_at, updated_at, deleted_at;

-- name: GetCycleByID :one
SELECT c.id, c.project_id, c.title, c.description, c.start_date, c.end_date,
       c.created_by, c.created_at, c.updated_at, c.deleted_at,
       p.project_key, p.name AS project_name
FROM cycles c
JOIN projects p ON c.project_id = p.id
WHERE c.id = $1 AND c.deleted_at IS NULL;

-- name: UpdateCycle :one
UPDATE cycles
SET title       = COALESCE(sqlc.narg('title'), title),
    description = COALESCE(sqlc.narg('description'), description),
    start_date  = COALESCE(sqlc.narg('start_date'), start_date),
    end_date    = COALESCE(sqlc.narg('end_date'), end_date),
    updated_at  = NOW()
WHERE id = $1 AND deleted_at IS NULL
RETURNING id, project_id, title, description, start_date, end_date, created_by, created_at, updated_at, deleted_at;

-- name: SoftDeleteCycle :exec
UPDATE cycles
SET deleted_at = NOW(), updated_at = NOW()
WHERE id = $1 AND deleted_at IS NULL;

-- name: ListProjectCycles :many
SELECT c.id, c.project_id, c.title, c.description, c.start_date, c.end_date,
       c.created_by, c.created_at, c.updated_at,
       COALESCE(stats.total_tasks, 0)::int     AS total_tasks,
       COALESCE(stats.completed_tasks, 0)::int AS completed_tasks
FROM cycles c
LEFT JOIN LATERAL (
    -- A task carried over to a later cycle counts here but never as completed.
    SELECT COUNT(*)                                                          AS total_tasks,
           COUNT(*) FILTER (WHERE ps.state_type = 'completed' AND ct.is_current) AS completed_tasks
    FROM cycle_tasks ct
    JOIN tasks t ON ct.task_id = t.id AND t.deleted_at IS NULL
    JOIN project_states ps ON t.state_id = ps.id
    WHERE ct.cycle_id = c.id
) stats ON TRUE
WHERE c.project_id = $1 AND c.deleted_at IS NULL
ORDER BY c.start_date DESC, c.created_at DESC
LIMIT $2 OFFSET $3;

-- name: CountProjectCycles :one
SELECT COUNT(*)
FROM cycles
WHERE project_id = $1 AND deleted_at IS NULL;

-- name: ListProjectCyclesAll :many
SELECT c.id, c.title, c.start_date, c.end_date
FROM cycles c
WHERE c.project_id = $1 AND c.deleted_at IS NULL
ORDER BY c.start_date DESC;

-- name: ListActiveCyclesForUser :many
SELECT c.id, c.project_id, c.title, c.description, c.start_date, c.end_date,
       c.created_by, c.created_at, c.updated_at,
       p.project_key, p.name AS project_name,
       COALESCE(stats.total_tasks, 0)::int     AS total_tasks,
       COALESCE(stats.completed_tasks, 0)::int AS completed_tasks
FROM cycles c
JOIN projects p ON c.project_id = p.id AND p.deleted_at IS NULL
JOIN project_access pa ON pa.project_id = p.id AND pa.user_id = $1
LEFT JOIN LATERAL (
    SELECT COUNT(*)                                                          AS total_tasks,
           COUNT(*) FILTER (WHERE ps.state_type = 'completed' AND ct.is_current) AS completed_tasks
    FROM cycle_tasks ct
    JOIN tasks t ON ct.task_id = t.id AND t.deleted_at IS NULL
    JOIN project_states ps ON t.state_id = ps.id
    WHERE ct.cycle_id = c.id
) stats ON TRUE
WHERE c.deleted_at IS NULL
  AND CURRENT_DATE BETWEEN c.start_date AND c.end_date
  AND (sqlc.narg('allowed_project_ids')::uuid[] IS NULL OR p.id = ANY(sqlc.narg('allowed_project_ids')::uuid[]))
ORDER BY c.end_date ASC, p.name ASC;

-- name: CheckCycleOverlap :one
SELECT COUNT(*)::int AS overlap_count
FROM cycles
WHERE project_id = $1
  AND deleted_at IS NULL
  AND NOT (end_date < sqlc.arg('start_date')::date OR start_date > sqlc.arg('end_date')::date)
  AND (sqlc.narg('exclude_id')::uuid IS NULL OR id <> sqlc.narg('exclude_id')::uuid);

-- ==================== CYCLE TASKS ====================

-- name: EndPastCycleMemberships :exec
-- Keeps a task's membership in a cycle that has ended as history, so the task can join
-- another cycle: Jira's carry-over of unfinished work.
UPDATE cycle_tasks ct
SET is_current = FALSE
FROM cycles c
WHERE ct.cycle_id = c.id
  AND ct.task_id = ANY(sqlc.arg('task_ids')::uuid[])
  AND ct.cycle_id <> sqlc.arg('cycle_id')::uuid
  AND ct.is_current
  AND c.end_date < sqlc.arg('today')::date;

-- name: AddTasksToCycle :execrows
-- Makes each task current in the cycle, unless it is current in another one: a task
-- the cycle kept as history becomes current again. Returns how many tasks are now
-- current in the cycle; the one-current index refuses a concurrent add elsewhere.
INSERT INTO cycle_tasks (cycle_id, task_id, added_by)
SELECT sqlc.arg('cycle_id')::uuid, ids.tid, sqlc.arg('added_by')::uuid
FROM unnest(sqlc.arg('task_ids')::uuid[]) AS ids(tid)
WHERE NOT EXISTS (
    SELECT 1 FROM cycle_tasks other
    WHERE other.task_id = ids.tid AND other.is_current AND other.cycle_id <> sqlc.arg('cycle_id')::uuid
)
ON CONFLICT (cycle_id, task_id) DO UPDATE
SET is_current = TRUE,
    added_by = CASE WHEN cycle_tasks.is_current THEN cycle_tasks.added_by ELSE EXCLUDED.added_by END,
    added_at = CASE WHEN cycle_tasks.is_current THEN cycle_tasks.added_at ELSE NOW() END;

-- name: RemoveTaskFromCycle :exec
DELETE FROM cycle_tasks
WHERE cycle_id = $1 AND task_id = $2;

-- name: GetTaskCycleID :one
SELECT cycle_id FROM cycle_tasks WHERE task_id = $1 AND is_current;

-- name: ListTaskPastCycles :many
-- The cycles a task was carried over from, latest first.
SELECT c.id, c.title
FROM cycle_tasks ct
JOIN cycles c ON c.id = ct.cycle_id AND c.deleted_at IS NULL
WHERE ct.task_id = $1 AND NOT ct.is_current
ORDER BY c.start_date DESC;

-- name: ListCycleTasks :many
SELECT t.id, t.project_id, t.task_number, t.title, t.description, t.state_id, t.priority, t.estimate,
       t.start_date, t.due_date, t.created_by, t.created_at, t.updated_at,
       u.first_name AS creator_first_name, u.last_name AS creator_last_name, u.avatar_url AS creator_avatar_url,
       p.project_key,
       ps.name AS state_name, ps.state_type, ps.color AS state_color
FROM cycle_tasks ct
JOIN tasks t ON ct.task_id = t.id AND t.deleted_at IS NULL
JOIN projects p ON t.project_id = p.id
JOIN project_states ps ON t.state_id = ps.id
JOIN users u ON t.created_by = u.id
WHERE ct.cycle_id = $1
  AND (sqlc.narg('assignee_id')::uuid IS NULL OR EXISTS (
      SELECT 1 FROM task_assignees ta
      WHERE ta.task_id = t.id AND ta.user_id = sqlc.narg('assignee_id')::uuid
  ))
ORDER BY ps.position ASC, t.created_at DESC;

-- name: ListUnassignedProjectTasks :many
SELECT t.id, t.project_id, t.task_number, t.title, t.state_id, t.priority,
       p.project_key, ps.name AS state_name, ps.state_type, ps.color AS state_color
FROM tasks t
JOIN projects p ON t.project_id = p.id
JOIN project_states ps ON t.state_id = ps.id
WHERE t.project_id = $1 AND t.deleted_at IS NULL
  -- A task whose cycle has ended can be carried over to another.
  AND NOT EXISTS (
      SELECT 1 FROM cycle_tasks ct JOIN cycles c ON c.id = ct.cycle_id
      WHERE ct.task_id = t.id AND ct.is_current AND c.end_date >= sqlc.arg('today')::date
  )
  AND (sqlc.narg('search')::text IS NULL
       OR t.title ILIKE '%' || sqlc.narg('search') || '%')
ORDER BY t.created_at DESC
LIMIT $2;

-- name: GetCycleMetrics :one
SELECT
    COUNT(*)::int                                                         AS total,
    COUNT(*) FILTER (WHERE ps.state_type = 'completed' AND ct.is_current)::int             AS completed,
    COUNT(*) FILTER (WHERE ps.state_type = 'started' AND ct.is_current)::int               AS in_progress,
    COUNT(*) FILTER (WHERE ps.state_type IN ('backlog', 'unstarted') AND ct.is_current)::int AS todo,
    COUNT(*) FILTER (WHERE ps.state_type = 'cancelled' AND ct.is_current)::int             AS cancelled,
    -- Carried over to a later cycle: not finished in this one, whatever their state now.
    COUNT(*) FILTER (WHERE NOT ct.is_current)::int                       AS carried_over
FROM cycle_tasks ct
JOIN tasks t ON ct.task_id = t.id AND t.deleted_at IS NULL
JOIN project_states ps ON t.state_id = ps.id
WHERE ct.cycle_id = $1;

-- name: GetCycleStateBreakdown :many
SELECT ps.id AS state_id, ps.name AS state_name, ps.color AS state_color,
       ps.state_type, ps.position,
       COUNT(t.id)::int AS task_count
FROM cycle_tasks ct
JOIN tasks t ON ct.task_id = t.id AND t.deleted_at IS NULL
JOIN project_states ps ON t.state_id = ps.id
WHERE ct.cycle_id = $1 AND ct.is_current
GROUP BY ps.id, ps.name, ps.color, ps.state_type, ps.position
ORDER BY ps.position ASC;

-- name: ListCycleAssignees :many
SELECT u.id AS user_id, u.username, u.first_name, u.last_name, u.avatar_url,
       COUNT(DISTINCT t.id)::int AS task_count
FROM cycle_tasks ct
JOIN tasks t ON ct.task_id = t.id AND t.deleted_at IS NULL
JOIN task_assignees ta ON t.id = ta.task_id
JOIN users u ON ta.user_id = u.id
WHERE ct.cycle_id = $1
GROUP BY u.id, u.username, u.first_name, u.last_name, u.avatar_url
ORDER BY task_count DESC, u.first_name ASC;

-- ==================== GLOBAL SEARCH ====================

-- name: SearchUserCycles :many
-- Matches cycles by title across projects the user is a member of.
SELECT c.id, c.title, c.start_date, c.end_date,
       p.id AS project_id, p.project_key, p.name AS project_name
FROM cycles c
JOIN projects p ON c.project_id = p.id
WHERE EXISTS (SELECT 1 FROM project_access pa WHERE pa.project_id = p.id AND pa.user_id = @user_id::uuid)
  AND c.deleted_at IS NULL AND p.deleted_at IS NULL
  AND c.title ILIKE '%' || @query::text || '%'
  AND (sqlc.narg('allowed_project_ids')::uuid[] IS NULL OR p.id = ANY(sqlc.narg('allowed_project_ids')::uuid[]))
ORDER BY
  CASE WHEN c.title ILIKE @query::text || '%' THEN 0 ELSE 1 END,
  c.start_date DESC
LIMIT @limit_count;

-- name: SearchAllCycles :many
-- Admin variant: matches across all projects.
SELECT c.id, c.title, c.start_date, c.end_date,
       p.id AS project_id, p.project_key, p.name AS project_name
FROM cycles c
JOIN projects p ON c.project_id = p.id
WHERE c.deleted_at IS NULL AND p.deleted_at IS NULL
  AND c.title ILIKE '%' || @query::text || '%'
  AND (sqlc.narg('allowed_project_ids')::uuid[] IS NULL OR p.id = ANY(sqlc.narg('allowed_project_ids')::uuid[]))
ORDER BY
  CASE WHEN c.title ILIKE @query::text || '%' THEN 0 ELSE 1 END,
  c.start_date DESC
LIMIT @limit_count;
