package handlers

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/labstack/echo/v5"

	"bureaucat/internal/auth"
	"bureaucat/internal/store"
	"bureaucat/internal/workflow"
)

// WorkflowSummary is one of a project's workflows in the list.
type WorkflowSummary struct {
	ID          uuid.UUID   `json:"id"`
	Name        string      `json:"name"`
	IsDefault   bool        `json:"is_default"`
	Enabled     bool        `json:"enabled"`
	TaskTypeIDs []uuid.UUID `json:"task_type_ids"`
	StateCount  int         `json:"state_count"`
}

// WorkflowDetail is a workflow with its graph and the task types that follow it.
type WorkflowDetail struct {
	WorkflowResponse
	ID          uuid.UUID   `json:"id"`
	Name        string      `json:"name"`
	IsDefault   bool        `json:"is_default"`
	TaskTypeIDs []uuid.UUID `json:"task_type_ids"`
}

// CreateWorkflowRequest adds a workflow, empty or copied from another of the project.
type CreateWorkflowRequest struct {
	Name       string     `json:"name"`
	CopyFromID *uuid.UUID `json:"copy_from_id"`
}

// UpdateWorkflowRequest renames a workflow and/or replaces its graph. Leaving out
// both states and transitions keeps the graph.
type UpdateWorkflowRequest struct {
	SaveWorkflowRequest
	Name *string `json:"name"`
}

const maxWorkflowNameLen = 100

// checkWorkflowName trims and validates a workflow name.
func checkWorkflowName(name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return "", echo.NewHTTPError(http.StatusBadRequest, "name is required")
	}
	if len([]rune(name)) > maxWorkflowNameLen {
		return "", echo.NewHTTPError(http.StatusBadRequest, fmt.Sprintf("name must be at most %d characters", maxWorkflowNameLen))
	}
	return name, nil
}

func workflowNameTaken(name string) error {
	return echo.NewHTTPError(http.StatusConflict, fmt.Sprintf("a workflow named %q already exists", name))
}

func workflowNotFound() error {
	return echo.NewHTTPError(http.StatusNotFound, "workflow not found")
}

func workflowProjectID(c *echo.Context) (uuid.UUID, error) {
	id, err := uuid.Parse(c.Request().Header.Get(auth.HeaderProjectID))
	if err != nil {
		return uuid.Nil, echo.NewHTTPError(http.StatusInternalServerError, "invalid project ID in context")
	}
	return id, nil
}

// loadProjectWorkflow fetches the workflow in the URL; one of another project is not found.
func (h *TaskHandler) loadProjectWorkflow(c *echo.Context, projectID uuid.UUID) (store.Workflow, error) {
	id, err := uuid.Parse(c.Param("workflowId"))
	if err != nil {
		return store.Workflow{}, workflowNotFound()
	}
	w, err := h.store.GetWorkflow(c.Request().Context(), id)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && w.ProjectID != projectID) {
		return store.Workflow{}, workflowNotFound()
	}
	if err != nil {
		return store.Workflow{}, echo.NewHTTPError(http.StatusInternalServerError, "failed to load workflow")
	}
	return w, nil
}

func engineWorkflow(w store.Workflow) workflow.Workflow {
	return workflow.Workflow{ID: w.ID, Name: w.Name, Enabled: w.Enabled}
}

// workflowDetail reads w's graph and task types through q.
func workflowDetail(ctx context.Context, q store.Querier, w store.Workflow) (WorkflowDetail, error) {
	graph, err := loadWorkflowGraph(ctx, q, engineWorkflow(w))
	if err != nil {
		return WorkflowDetail{}, err
	}
	typeIDs, err := q.ListTaskTypeIDsForWorkflow(ctx, uuidPtrToPgtype(&w.ID))
	if err != nil {
		return WorkflowDetail{}, err
	}
	if typeIDs == nil {
		typeIDs = []uuid.UUID{}
	}
	return WorkflowDetail{WorkflowResponse: graph, ID: w.ID, Name: w.Name, IsDefault: w.IsDefault, TaskTypeIDs: typeIDs}, nil
}

// respondWorkflow reloads workflow id and returns it with status.
func (h *TaskHandler) respondWorkflow(c *echo.Context, status int, id uuid.UUID) error {
	ctx := c.Request().Context()
	w, err := h.store.GetWorkflow(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return workflowNotFound()
	}
	if err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, "failed to load workflow")
	}
	d, err := workflowDetail(ctx, h.store, w)
	if err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, "failed to load workflow")
	}
	return c.JSON(status, d)
}

// ListWorkflows returns the project's workflows.
//
//	@Summary		List workflows
//	@Description	List the project's workflows with the task types that follow each. Tasks of no type, or of a type with no workflow, follow the default.
//	@Tags			Workflow
//	@Produce		json
//	@Param			projectKey	path		string	true	"Project key"
//	@Success		200			{array}		WorkflowSummary
//	@Security		BearerAuth
//	@Router			/projects/{projectKey}/workflows [get]
func (h *TaskHandler) ListWorkflows(c *echo.Context) error {
	projectID, err := workflowProjectID(c)
	if err != nil {
		return err
	}
	rows, err := h.store.ListWorkflows(c.Request().Context(), projectID)
	if err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, "failed to list workflows")
	}
	out := make([]WorkflowSummary, len(rows))
	for i, r := range rows {
		ids := r.TaskTypeIds
		if ids == nil {
			ids = []uuid.UUID{}
		}
		out[i] = WorkflowSummary{ID: r.ID, Name: r.Name, IsDefault: r.IsDefault, Enabled: r.Enabled, TaskTypeIDs: ids, StateCount: int(r.StateCount)}
	}
	return c.JSON(http.StatusOK, out)
}

// CreateWorkflow adds a workflow to the project.
//
//	@Summary		Create workflow
//	@Description	Add a disabled workflow, empty or a copy of another workflow's states, transitions and rules. The project's first workflow becomes its default.
//	@Tags			Workflow
//	@Accept			json
//	@Produce		json
//	@Param			projectKey	path		string					true	"Project key"
//	@Param			body		body		CreateWorkflowRequest	true	"Name and optional workflow to copy"
//	@Success		201			{object}	WorkflowDetail
//	@Failure		400			{object}	ErrorResponse
//	@Failure		409			{object}	ErrorResponse
//	@Security		BearerAuth
//	@Router			/projects/{projectKey}/workflows [post]
func (h *TaskHandler) CreateWorkflow(c *echo.Context) error {
	projectID, err := workflowProjectID(c)
	if err != nil {
		return err
	}
	var req CreateWorkflowRequest
	if err := c.Bind(&req); err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, "invalid request body")
	}
	name, err := checkWorkflowName(req.Name)
	if err != nil {
		return err
	}
	ctx := c.Request().Context()
	if req.CopyFromID != nil {
		src, err := h.store.GetWorkflow(ctx, *req.CopyFromID)
		if errors.Is(err, pgx.ErrNoRows) || (err == nil && src.ProjectID != projectID) {
			return echo.NewHTTPError(http.StatusBadRequest, "workflow to copy is not in this project")
		}
		if err != nil {
			return echo.NewHTTPError(http.StatusInternalServerError, "failed to load workflow")
		}
	}

	// Two first workflows created at once both try to be the default; the loser
	// retries and sees the winner's.
	var id uuid.UUID
	for attempt := 0; ; attempt++ {
		id, err = h.createWorkflowTx(ctx, projectID, name, req.CopyFromID)
		if attempt == 0 && violatesConstraint(err, "idx_workflows_one_default") {
			continue
		}
		break
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return echo.NewHTTPError(http.StatusBadRequest, "workflow to copy is not in this project")
	}
	if isUniqueViolation(err) {
		return workflowNameTaken(name)
	}
	if err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, "failed to create workflow")
	}
	return h.respondWorkflow(c, http.StatusCreated, id)
}

// createWorkflowTx creates the workflow and copies copyFrom's graph into it.
func (h *TaskHandler) createWorkflowTx(ctx context.Context, projectID uuid.UUID, name string, copyFrom *uuid.UUID) (uuid.UUID, error) {
	tx, err := h.pool.Begin(ctx)
	if err != nil {
		return uuid.Nil, err
	}
	defer tx.Rollback(ctx)
	q := store.New(tx)
	w, err := q.CreateWorkflow(ctx, store.CreateWorkflowParams{ProjectID: projectID, Name: name})
	if err != nil {
		return uuid.Nil, err
	}
	if copyFrom != nil {
		// Shared lock: a save of the source can't land between reading its parts.
		src, err := q.GetWorkflowForShare(ctx, *copyFrom)
		if err != nil {
			return uuid.Nil, err
		}
		graph, err := loadWorkflowGraph(ctx, q, engineWorkflow(src))
		if err != nil {
			return uuid.Nil, err
		}
		if err := saveWorkflowTx(ctx, q, projectID, w.ID, SaveWorkflowRequest{States: graph.States, Transitions: graph.Transitions}); err != nil {
			return uuid.Nil, err
		}
	}
	return w.ID, tx.Commit(ctx)
}

// GetWorkflowByID returns one workflow with its graph.
//
//	@Summary		Get a workflow
//	@Description	Get one of the project's workflows: its states, transitions, rules and the task types that follow it.
//	@Tags			Workflow
//	@Produce		json
//	@Param			projectKey	path		string	true	"Project key"
//	@Param			workflowId	path		string	true	"Workflow ID"
//	@Success		200			{object}	WorkflowDetail
//	@Failure		404			{object}	ErrorResponse
//	@Security		BearerAuth
//	@Router			/projects/{projectKey}/workflows/{workflowId} [get]
func (h *TaskHandler) GetWorkflowByID(c *echo.Context) error {
	projectID, err := workflowProjectID(c)
	if err != nil {
		return err
	}
	w, err := h.loadProjectWorkflow(c, projectID)
	if err != nil {
		return err
	}
	d, err := workflowDetail(c.Request().Context(), h.store, w)
	if err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, "failed to load workflow")
	}
	return c.JSON(http.StatusOK, d)
}

// UpdateWorkflow renames a workflow and/or replaces its graph.
//
//	@Summary		Save a workflow
//	@Description	Rename a workflow and/or replace its states, transitions and rules atomically. A body without both states and transitions keeps the graph and only renames. Enforcement is unchanged.
//	@Tags			Workflow
//	@Accept			json
//	@Produce		json
//	@Param			projectKey	path		string					true	"Project key"
//	@Param			workflowId	path		string					true	"Workflow ID"
//	@Param			body		body		UpdateWorkflowRequest	true	"Name and/or workflow graph"
//	@Success		200			{object}	WorkflowDetail
//	@Failure		400			{object}	ErrorResponse
//	@Failure		404			{object}	ErrorResponse
//	@Failure		409			{object}	ErrorResponse
//	@Security		BearerAuth
//	@Router			/projects/{projectKey}/workflows/{workflowId} [put]
func (h *TaskHandler) UpdateWorkflow(c *echo.Context) error {
	projectID, err := workflowProjectID(c)
	if err != nil {
		return err
	}
	existing, err := h.loadProjectWorkflow(c, projectID)
	if err != nil {
		return err
	}
	var req UpdateWorkflowRequest
	if err := c.Bind(&req); err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, "invalid request body")
	}
	var name string
	if req.Name != nil {
		if name, err = checkWorkflowName(*req.Name); err != nil {
			return err
		}
	}
	ctx := c.Request().Context()
	saveGraph := req.States != nil || req.Transitions != nil
	if saveGraph {
		if err := h.validateWorkflowRequest(ctx, projectID, req.SaveWorkflowRequest); err != nil {
			return err
		}
	}

	tx, err := h.pool.Begin(ctx)
	if err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, "failed to save workflow")
	}
	defer tx.Rollback(ctx)
	q := store.New(tx)
	w, err := q.GetWorkflowForUpdate(ctx, existing.ID)
	if errors.Is(err, pgx.ErrNoRows) {
		return workflowNotFound()
	}
	if err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, "failed to save workflow")
	}
	if req.Name != nil {
		err := q.RenameWorkflow(ctx, store.RenameWorkflowParams{ID: w.ID, Name: name})
		if isUniqueViolation(err) {
			return workflowNameTaken(name)
		}
		if err != nil {
			return echo.NewHTTPError(http.StatusInternalServerError, "failed to save workflow")
		}
		w.Name = name
	}
	if saveGraph {
		if err := saveWorkflowTx(ctx, q, projectID, w.ID, req.SaveWorkflowRequest); err != nil {
			return echo.NewHTTPError(http.StatusInternalServerError, "failed to save workflow")
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, "failed to save workflow")
	}
	if saveGraph {
		h.catchUpAutoTransitions(c, projectID, engineWorkflow(w))
	}
	return h.respondWorkflow(c, http.StatusOK, w.ID)
}

// SetWorkflowEnabledByID switches enforcement of one workflow, keeping its configuration.
//
//	@Summary		Toggle a workflow
//	@Description	Enable or disable enforcement of one workflow. A workflow needs states before it can be enabled.
//	@Tags			Workflow
//	@Accept			json
//	@Produce		json
//	@Param			projectKey	path		string						true	"Project key"
//	@Param			workflowId	path		string						true	"Workflow ID"
//	@Param			body		body		SetWorkflowEnabledRequest	true	"Enabled flag"
//	@Success		200			{object}	WorkflowDetail
//	@Failure		400			{object}	ErrorResponse
//	@Failure		404			{object}	ErrorResponse
//	@Security		BearerAuth
//	@Router			/projects/{projectKey}/workflows/{workflowId}/enabled [put]
func (h *TaskHandler) SetWorkflowEnabledByID(c *echo.Context) error {
	projectID, err := workflowProjectID(c)
	if err != nil {
		return err
	}
	existing, err := h.loadProjectWorkflow(c, projectID)
	if err != nil {
		return err
	}
	var req SetWorkflowEnabledRequest
	if err := c.Bind(&req); err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, "invalid request body")
	}
	ctx := c.Request().Context()
	tx, err := h.pool.Begin(ctx)
	if err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, "failed to update workflow")
	}
	defer tx.Rollback(ctx)
	q := store.New(tx)
	w, err := q.GetWorkflowForUpdate(ctx, existing.ID)
	if errors.Is(err, pgx.ErrNoRows) {
		return workflowNotFound()
	}
	if err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, "failed to update workflow")
	}
	if err := setWorkflowEnabledTx(ctx, q, w, req.Enabled); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, "failed to update workflow")
	}
	if req.Enabled {
		w.Enabled = true
		h.catchUpAutoTransitions(c, projectID, engineWorkflow(w))
	}
	return h.respondWorkflow(c, http.StatusOK, w.ID)
}

// SetDefaultWorkflow makes a workflow the project's default.
//
//	@Summary		Set the default workflow
//	@Description	Make a workflow the project's default: the one tasks of no type, or of a type with no workflow, follow. The old workflow endpoints act on it. Refused with 409 while the workflow is enabled and such tasks sit in states it does not use.
//	@Tags			Workflow
//	@Produce		json
//	@Param			projectKey	path		string	true	"Project key"
//	@Param			workflowId	path		string	true	"Workflow ID"
//	@Success		200			{object}	WorkflowDetail
//	@Failure		404			{object}	ErrorResponse
//	@Failure		409			{object}	ErrorResponse
//	@Security		BearerAuth
//	@Router			/projects/{projectKey}/workflows/{workflowId}/default [put]
func (h *TaskHandler) SetDefaultWorkflow(c *echo.Context) error {
	projectID, err := workflowProjectID(c)
	if err != nil {
		return err
	}
	existing, err := h.loadProjectWorkflow(c, projectID)
	if err != nil {
		return err
	}
	ctx := c.Request().Context()
	fail := echo.NewHTTPError(http.StatusInternalServerError, "failed to set the default workflow")
	tx, err := h.pool.Begin(ctx)
	if err != nil {
		return fail
	}
	defer tx.Rollback(ctx)
	q := store.New(tx)
	// Locking every workflow of the project serializes swaps, so one default remains.
	locked, err := q.LockProjectWorkflows(ctx, projectID)
	if err != nil {
		return fail
	}
	found := false
	for _, id := range locked {
		found = found || id == existing.ID
	}
	if !found {
		return workflowNotFound()
	}
	// Read after the locks, so enabled and is_default are current.
	target, err := q.GetWorkflow(ctx, existing.ID)
	if err != nil {
		return fail
	}
	if target.IsDefault {
		// Release the locks and the connection before reading through the pool.
		tx.Rollback(ctx)
		return h.respondWorkflow(c, http.StatusOK, target.ID)
	}
	// Tasks without a workflow of their own move to the new default; an enabled one
	// must use every state they are in.
	if target.Enabled {
		n, err := q.CountDefaultFollowersOutsideWorkflow(ctx, store.CountDefaultFollowersOutsideWorkflowParams{
			ProjectID: projectID, WorkflowID: target.ID,
		})
		if err != nil {
			return fail
		}
		if n == 1 {
			return echo.NewHTTPError(http.StatusConflict, fmt.Sprintf("1 task without a workflow of its own is in a state the %q workflow does not use", target.Name))
		}
		if n > 1 {
			return echo.NewHTTPError(http.StatusConflict, fmt.Sprintf("%d tasks without a workflow of their own are in states the %q workflow does not use", n, target.Name))
		}
	}
	// The partial unique index allows one default, so the old one goes first.
	if err := q.ClearDefaultWorkflow(ctx, projectID); err != nil {
		return fail
	}
	if _, err := q.SetDefaultWorkflow(ctx, existing.ID); err != nil {
		return fail
	}
	if err := tx.Commit(ctx); err != nil {
		return fail
	}
	return h.respondWorkflow(c, http.StatusOK, existing.ID)
}

// DeleteWorkflow deletes a workflow that is not the default and no task type follows.
//
//	@Summary		Delete a workflow
//	@Description	Delete a workflow. Refused with 400 for the default and with 409 while task types follow it.
//	@Tags			Workflow
//	@Param			projectKey	path	string	true	"Project key"
//	@Param			workflowId	path	string	true	"Workflow ID"
//	@Success		204
//	@Failure		400	{object}	ErrorResponse
//	@Failure		404	{object}	ErrorResponse
//	@Failure		409	{object}	ErrorResponse
//	@Security		BearerAuth
//	@Router			/projects/{projectKey}/workflows/{workflowId} [delete]
func (h *TaskHandler) DeleteWorkflow(c *echo.Context) error {
	projectID, err := workflowProjectID(c)
	if err != nil {
		return err
	}
	existing, err := h.loadProjectWorkflow(c, projectID)
	if err != nil {
		return err
	}
	ctx := c.Request().Context()
	fail := echo.NewHTTPError(http.StatusInternalServerError, "failed to delete workflow")
	tx, err := h.pool.Begin(ctx)
	if err != nil {
		return fail
	}
	defer tx.Rollback(ctx)
	q := store.New(tx)
	// The row lock waits out a default swap or a type being pointed at it.
	w, err := q.GetWorkflowForUpdate(ctx, existing.ID)
	if errors.Is(err, pgx.ErrNoRows) {
		return workflowNotFound()
	}
	if err != nil {
		return fail
	}
	if w.IsDefault {
		return echo.NewHTTPError(http.StatusBadRequest, "choose another default workflow first")
	}
	n, err := q.CountTaskTypesForWorkflow(ctx, uuidPtrToPgtype(&w.ID))
	if err != nil {
		return fail
	}
	if n > 0 {
		return typesUseWorkflow(int(n))
	}
	if _, err := q.DeleteWorkflow(ctx, w.ID); err != nil {
		if isForeignKeyViolation(err) {
			return echo.NewHTTPError(http.StatusConflict, "task types use this workflow")
		}
		return fail
	}
	if err := tx.Commit(ctx); err != nil {
		return fail
	}
	return c.NoContent(http.StatusNoContent)
}

func typesUseWorkflow(n int) error {
	if n == 1 {
		return echo.NewHTTPError(http.StatusConflict, "1 task type uses this workflow")
	}
	return echo.NewHTTPError(http.StatusConflict, fmt.Sprintf("%d task types use this workflow", n))
}
