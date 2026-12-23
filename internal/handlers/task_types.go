package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/labstack/echo/v5"

	"bureaucat/internal/store"
)

const defaultTaskTypeColor = "#6b7280"

var taskTypeColorRe = regexp.MustCompile(`^#[0-9a-fA-F]{6}$`)

// NullableUUID distinguishes an absent JSON key from an explicit null.
type NullableUUID struct {
	Set   bool
	Value *uuid.UUID
}

func (n *NullableUUID) UnmarshalJSON(b []byte) error {
	n.Set = true
	if string(b) == "null" {
		n.Value = nil
		return nil
	}
	var id uuid.UUID
	if err := json.Unmarshal(b, &id); err != nil {
		return err
	}
	n.Value = &id
	return nil
}

func uuidPtrToPgtype(id *uuid.UUID) pgtype.UUID {
	if id == nil {
		return pgtype.UUID{}
	}
	return pgtype.UUID{Bytes: *id, Valid: true}
}

// TaskTypeResponse represents a project task type in API responses.
type TaskTypeResponse struct {
	ID         uuid.UUID  `json:"id"`
	Name       string     `json:"name"`
	Color      string     `json:"color"`
	Position   int        `json:"position"`
	WorkflowID *uuid.UUID `json:"workflow_id"`
	TaskCount  int        `json:"task_count"`
}

// TaskTypeInfo is the type shown on a task.
type TaskTypeInfo struct {
	ID    uuid.UUID `json:"id"`
	Name  string    `json:"name"`
	Color string    `json:"color"`
}

// CreateTaskTypeRequest represents the request to create a task type.
type CreateTaskTypeRequest struct {
	Name       string     `json:"name"`
	Color      string     `json:"color"`
	Position   int        `json:"position"`
	WorkflowID *uuid.UUID `json:"workflow_id"`
}

// UpdateTaskTypeRequest represents the request to update a task type.
type UpdateTaskTypeRequest struct {
	Name       *string      `json:"name"`
	Color      *string      `json:"color"`
	Position   *int         `json:"position"`
	WorkflowID NullableUUID `json:"workflow_id"`
}

func taskTypeResponse(t store.TaskType, count int) TaskTypeResponse {
	return TaskTypeResponse{
		ID:         t.ID,
		Name:       t.Name,
		Color:      t.Color,
		Position:   int(t.Position),
		WorkflowID: pgUUIDToUUIDPtr(t.WorkflowID),
		TaskCount:  count,
	}
}

// checkTaskTypeName trims and validates a task type name.
func checkTaskTypeName(name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return "", echo.NewHTTPError(http.StatusBadRequest, "name is required")
	}
	if len([]rune(name)) > 50 {
		return "", echo.NewHTTPError(http.StatusBadRequest, "name must be at most 50 characters")
	}
	return name, nil
}

func checkTaskTypeColor(color string) error {
	if !taskTypeColorRe.MatchString(color) {
		return echo.NewHTTPError(http.StatusBadRequest, "color must be a hex value like #6b7280")
	}
	return nil
}

// checkTaskTypeNameFree refuses a name another type of the project already has, ignoring case.
func (h *ProjectHandler) checkTaskTypeNameFree(ctx context.Context, projectID, selfID uuid.UUID, name string) error {
	other, err := h.store.GetTaskTypeByName(ctx, store.GetTaskTypeByNameParams{ProjectID: projectID, Name: name})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, "failed to check task type name")
	}
	if other.ID != selfID {
		return echo.NewHTTPError(http.StatusConflict, "a task type with this name already exists")
	}
	return nil
}

// checkWorkflowInProject refuses a workflow that belongs to another project.
func (h *ProjectHandler) checkWorkflowInProject(ctx context.Context, projectID uuid.UUID, id *uuid.UUID) error {
	if id == nil {
		return nil
	}
	wf, err := h.store.GetWorkflow(ctx, *id)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && wf.ProjectID != projectID) {
		return echo.NewHTTPError(http.StatusBadRequest, "workflow not in this project")
	}
	if err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, "failed to load workflow")
	}
	return nil
}

// shareDefaultWorkflow share-locks the project's default workflow. Like
// lockDefaultWorkflow it reads twice, since a default swap committed while the first
// read waited hides both defaults from it.
func shareDefaultWorkflow(ctx context.Context, q *store.Queries, projectID uuid.UUID) (store.Workflow, error) {
	w, err := q.GetDefaultWorkflowForShare(ctx, projectID)
	if errors.Is(err, pgx.ErrNoRows) {
		w, err = q.GetDefaultWorkflowForShare(ctx, projectID)
	}
	return w, err
}

// checkTaskTypeRemap refuses pointing tt at target (nil: the project's default
// workflow) while tasks of the type sit in states that workflow does not use, if it
// is enabled. It runs in the caller's transaction, with tt row-locked, and
// share-locks the target so it can't be disabled, deleted or swapped meanwhile.
func checkTaskTypeRemap(ctx context.Context, q *store.Queries, projectID uuid.UUID, tt store.TaskType, target *uuid.UUID) error {
	current := pgUUIDToUUIDPtr(tt.WorkflowID)
	if (current == nil && target == nil) || (current != nil && target != nil && *current == *target) {
		return nil
	}
	fail := echo.NewHTTPError(http.StatusInternalServerError, "failed to update task type")
	var wf store.Workflow
	var err error
	if target != nil {
		wf, err = q.GetWorkflowForShare(ctx, *target)
		if errors.Is(err, pgx.ErrNoRows) {
			return echo.NewHTTPError(http.StatusBadRequest, "workflow not in this project")
		}
	} else {
		wf, err = shareDefaultWorkflow(ctx, q, projectID)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
	}
	if err != nil {
		return fail
	}
	if !wf.Enabled {
		return nil
	}
	// Tasks already follow the target when it is the type's workflow either way.
	if current != nil && *current == wf.ID {
		return nil
	}
	if current == nil {
		def, err := shareDefaultWorkflow(ctx, q, projectID)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return fail
		}
		if err == nil && def.ID == wf.ID {
			return nil
		}
	}
	n, err := q.CountTasksOfTypeOutsideWorkflow(ctx, store.CountTasksOfTypeOutsideWorkflowParams{
		TaskTypeID: uuidPtrToPgtype(&tt.ID),
		WorkflowID: wf.ID,
	})
	if err != nil {
		return fail
	}
	if n == 1 {
		return echo.NewHTTPError(http.StatusConflict, fmt.Sprintf("1 task of this type is in a state the %q workflow does not use", wf.Name))
	}
	if n > 1 {
		return echo.NewHTTPError(http.StatusConflict, fmt.Sprintf("%d tasks of this type are in states the %q workflow does not use", n, wf.Name))
	}
	return nil
}

// loadProjectTaskType fetches the type in the URL and ensures it belongs to the project.
func (h *ProjectHandler) loadProjectTaskType(c *echo.Context, projectID uuid.UUID) (store.TaskType, error) {
	id, err := uuid.Parse(c.Param("typeId"))
	if err != nil {
		return store.TaskType{}, echo.NewHTTPError(http.StatusBadRequest, "invalid task type ID")
	}
	tt, err := h.store.GetTaskType(c.Request().Context(), id)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && tt.ProjectID != projectID) {
		return store.TaskType{}, echo.NewHTTPError(http.StatusNotFound, "task type not found")
	}
	if err != nil {
		return store.TaskType{}, echo.NewHTTPError(http.StatusInternalServerError, "failed to load task type")
	}
	return tt, nil
}

// ListTaskTypes returns the project's task types.
//
//	@Summary		List task types
//	@Description	Returns all task types for a project with the number of tasks using each.
//	@Tags			Task Types
//	@Produce		json
//	@Param			projectKey	path		string	true	"Project key"
//	@Success		200			{array}		TaskTypeResponse
//	@Failure		500			{object}	ErrorResponse
//	@Security		BearerAuth
//	@Router			/projects/{projectKey}/task-types [get]
func (h *ProjectHandler) ListTaskTypes(c *echo.Context) error {
	projectID, err := templateProjectID(c)
	if err != nil {
		return err
	}
	rows, err := h.store.ListTaskTypes(c.Request().Context(), projectID)
	if err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, "failed to list task types")
	}
	out := make([]TaskTypeResponse, len(rows))
	for i, r := range rows {
		out[i] = TaskTypeResponse{
			ID:         r.ID,
			Name:       r.Name,
			Color:      r.Color,
			Position:   int(r.Position),
			WorkflowID: pgUUIDToUUIDPtr(r.WorkflowID),
			TaskCount:  int(r.TaskCount),
		}
	}
	return c.JSON(http.StatusOK, out)
}

// CreateTaskType creates a task type.
//
//	@Summary		Create task type
//	@Description	Create a project task type. Requires project admin role.
//	@Tags			Task Types
//	@Accept			json
//	@Produce		json
//	@Param			projectKey	path		string					true	"Project key"
//	@Param			body		body		CreateTaskTypeRequest	true	"Task type details"
//	@Success		201			{object}	TaskTypeResponse
//	@Failure		400			{object}	ErrorResponse
//	@Failure		409			{object}	ErrorResponse
//	@Failure		500			{object}	ErrorResponse
//	@Security		BearerAuth
//	@Router			/projects/{projectKey}/task-types [post]
func (h *ProjectHandler) CreateTaskType(c *echo.Context) error {
	projectID, err := templateProjectID(c)
	if err != nil {
		return err
	}
	var req CreateTaskTypeRequest
	if err := c.Bind(&req); err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, "invalid request body")
	}
	name, err := checkTaskTypeName(req.Name)
	if err != nil {
		return err
	}
	if req.Color == "" {
		req.Color = defaultTaskTypeColor
	}
	if err := checkTaskTypeColor(req.Color); err != nil {
		return err
	}
	ctx := c.Request().Context()
	if err := h.checkWorkflowInProject(ctx, projectID, req.WorkflowID); err != nil {
		return err
	}

	if err := h.checkTaskTypeNameFree(ctx, projectID, uuid.Nil, name); err != nil {
		return err
	}

	tt, err := h.store.CreateTaskType(ctx, store.CreateTaskTypeParams{
		ProjectID:  projectID,
		Name:       name,
		Color:      req.Color,
		WorkflowID: uuidPtrToPgtype(req.WorkflowID),
		Position:   int32(req.Position),
	})
	if isUniqueViolation(err) {
		return echo.NewHTTPError(http.StatusConflict, "a task type with this name already exists")
	}
	if isForeignKeyViolation(err) {
		return echo.NewHTTPError(http.StatusBadRequest, "workflow not in this project")
	}
	if err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, "failed to create task type")
	}
	return c.JSON(http.StatusCreated, taskTypeResponse(tt, 0))
}

// UpdateTaskType updates a task type.
//
//	@Summary		Update task type
//	@Description	Update a project task type. Requires project admin role.
//	@Tags			Task Types
//	@Accept			json
//	@Produce		json
//	@Param			projectKey	path		string					true	"Project key"
//	@Param			typeId		path		string					true	"Task type ID"
//	@Param			body		body		UpdateTaskTypeRequest	true	"Fields to update"
//	@Success		200			{object}	TaskTypeResponse
//	@Failure		400			{object}	ErrorResponse
//	@Failure		404			{object}	ErrorResponse
//	@Failure		409			{object}	ErrorResponse
//	@Failure		500			{object}	ErrorResponse
//	@Security		BearerAuth
//	@Router			/projects/{projectKey}/task-types/{typeId} [patch]
func (h *ProjectHandler) UpdateTaskType(c *echo.Context) error {
	projectID, err := templateProjectID(c)
	if err != nil {
		return err
	}
	existing, err := h.loadProjectTaskType(c, projectID)
	if err != nil {
		return err
	}
	var req UpdateTaskTypeRequest
	if err := c.Bind(&req); err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, "invalid request body")
	}
	var name *string
	if req.Name != nil {
		n, err := checkTaskTypeName(*req.Name)
		if err != nil {
			return err
		}
		name = &n
		if err := h.checkTaskTypeNameFree(c.Request().Context(), projectID, existing.ID, n); err != nil {
			return err
		}
	}
	if req.Color != nil {
		if err := checkTaskTypeColor(*req.Color); err != nil {
			return err
		}
	}
	ctx := c.Request().Context()
	if req.WorkflowID.Set {
		if err := h.checkWorkflowInProject(ctx, projectID, req.WorkflowID.Value); err != nil {
			return err
		}
	}
	var position pgtype.Int4
	if req.Position != nil {
		position = pgtype.Int4{Int32: int32(*req.Position), Valid: true}
	}

	fail := echo.NewHTTPError(http.StatusInternalServerError, "failed to update task type")
	tx, err := h.pool.Begin(ctx)
	if err != nil {
		return fail
	}
	defer tx.Rollback(ctx)
	q := store.New(tx)
	locked, err := q.GetTaskTypeForUpdate(ctx, existing.ID)
	if errors.Is(err, pgx.ErrNoRows) {
		return echo.NewHTTPError(http.StatusNotFound, "task type not found")
	}
	if err != nil {
		return fail
	}
	if req.WorkflowID.Set {
		if err := checkTaskTypeRemap(ctx, q, projectID, locked, req.WorkflowID.Value); err != nil {
			return err
		}
	}
	tt, err := q.UpdateTaskType(ctx, store.UpdateTaskTypeParams{
		ID:          existing.ID,
		Name:        stringToPgtypeText(name),
		Color:       stringToPgtypeText(req.Color),
		Position:    position,
		SetWorkflow: req.WorkflowID.Set,
		WorkflowID:  uuidPtrToPgtype(req.WorkflowID.Value),
	})
	if isUniqueViolation(err) {
		return echo.NewHTTPError(http.StatusConflict, "a task type with this name already exists")
	}
	if isForeignKeyViolation(err) {
		return echo.NewHTTPError(http.StatusBadRequest, "workflow not in this project")
	}
	if err != nil {
		return fail
	}
	if err := tx.Commit(ctx); err != nil {
		return fail
	}
	count, err := h.store.CountTasksOfType(ctx, pgtype.UUID{Bytes: tt.ID, Valid: true})
	if err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, "failed to update task type")
	}
	return c.JSON(http.StatusOK, taskTypeResponse(tt, int(count)))
}

// DeleteTaskType deletes a task type no task uses.
//
//	@Summary		Delete task type
//	@Description	Delete a project task type. Refused with 409 while tasks use it. Requires project admin role.
//	@Tags			Task Types
//	@Param			projectKey	path	string	true	"Project key"
//	@Param			typeId		path	string	true	"Task type ID"
//	@Success		204
//	@Failure		404	{object}	ErrorResponse
//	@Failure		409	{object}	ErrorResponse
//	@Failure		500	{object}	ErrorResponse
//	@Security		BearerAuth
//	@Router			/projects/{projectKey}/task-types/{typeId} [delete]
func (h *ProjectHandler) DeleteTaskType(c *echo.Context) error {
	projectID, err := templateProjectID(c)
	if err != nil {
		return err
	}
	tt, err := h.loadProjectTaskType(c, projectID)
	if err != nil {
		return err
	}
	ctx := c.Request().Context()
	fail := echo.NewHTTPError(http.StatusInternalServerError, "failed to delete task type")
	tx, err := h.pool.Begin(ctx)
	if err != nil {
		return fail
	}
	defer tx.Rollback(ctx)
	q := store.New(tx)
	// The row lock waits out tasks being given the type, so the count holds until commit.
	if _, err := q.GetTaskTypeForUpdate(ctx, tt.ID); errors.Is(err, pgx.ErrNoRows) {
		return echo.NewHTTPError(http.StatusNotFound, "task type not found")
	} else if err != nil {
		return fail
	}
	typeID := pgtype.UUID{Bytes: tt.ID, Valid: true}
	count, err := q.CountTasksOfType(ctx, typeID)
	if err != nil {
		return fail
	}
	if count > 0 {
		return tasksUseType(int(count))
	}
	// Deleted tasks do not count as users, but their foreign key would block the delete.
	if err := q.ClearTaskTypeOnDeletedTasks(ctx, typeID); err != nil {
		return fail
	}
	if _, err := q.DeleteTaskType(ctx, tt.ID); err != nil {
		if isForeignKeyViolation(err) {
			// Release the connection before counting through the pool.
			tx.Rollback(ctx)
			count, cerr := h.store.CountTasksOfType(ctx, typeID)
			if cerr != nil || count == 0 {
				return echo.NewHTTPError(http.StatusConflict, "tasks use this type")
			}
			return tasksUseType(int(count))
		}
		return fail
	}
	if err := tx.Commit(ctx); err != nil {
		return fail
	}
	return c.NoContent(http.StatusNoContent)
}

// taskTypeFKey is the foreign key from tasks to their type. A write that trips it
// gave a task a type deleted after the request checked it.
const taskTypeFKey = "tasks_task_type_id_fkey"

func taskTypeDeleted() error {
	return echo.NewHTTPError(http.StatusConflict, "task type was deleted")
}

func tasksUseType(count int) error {
	noun := "tasks use"
	if count == 1 {
		noun = "task uses"
	}
	return echo.NewHTTPError(http.StatusConflict, fmt.Sprintf("%d %s this type", count, noun))
}

// typesForTasks batch-loads the task type of each task that has one.
func typesForTasks(ctx context.Context, q store.Querier, ids []uuid.UUID) (map[uuid.UUID]TaskTypeInfo, error) {
	out := make(map[uuid.UUID]TaskTypeInfo, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := q.ListTaskTypesForTasks(ctx, ids)
	if err != nil {
		return nil, err
	}
	for _, r := range rows {
		out[r.TaskID] = TaskTypeInfo{ID: r.TaskTypeID, Name: r.Name, Color: r.Color}
	}
	return out, nil
}

// taskTypeOf returns the task's type, or nil when it has none.
func taskTypeOf(ctx context.Context, q store.Querier, taskID uuid.UUID) (*TaskTypeInfo, error) {
	m, err := typesForTasks(ctx, q, []uuid.UUID{taskID})
	if err != nil {
		return nil, err
	}
	if info, ok := m[taskID]; ok {
		return &info, nil
	}
	return nil, nil
}

// taskTypeInProject loads a type by id and refuses one from another project.
func taskTypeInProject(ctx context.Context, q store.Querier, projectID, id uuid.UUID) (store.TaskType, error) {
	tt, err := q.GetTaskType(ctx, id)
	if err != nil || tt.ProjectID != projectID {
		return store.TaskType{}, echo.NewHTTPError(http.StatusBadRequest, "task type not in this project")
	}
	return tt, nil
}
