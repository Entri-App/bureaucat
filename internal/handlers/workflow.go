package handlers

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"slices"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/labstack/echo/v5"

	"bureaucat/internal/activity"
	"bureaucat/internal/auth"
	"bureaucat/internal/store"
	"bureaucat/internal/workflow"
)

// WorkflowStateConfig is a state's node in the workflow graph.
type WorkflowStateConfig struct {
	StateID         uuid.UUID   `json:"state_id"`
	IsEntry         bool        `json:"is_entry"`
	PosX            float64     `json:"pos_x"`
	PosY            float64     `json:"pos_y"`
	AddAssignees    []uuid.UUID `json:"add_assignees"`
	RemoveAssignees []uuid.UUID `json:"remove_assignees"`
	// RequiresDueDate, RequiresAssignee and RequiresEstimate keep tasks missing that field out of the state.
	RequiresDueDate  bool `json:"requires_due_date"`
	RequiresAssignee bool `json:"requires_assignee"`
	RequiresEstimate bool `json:"requires_estimate"`
}

// WorkflowTransitionConfig is an allowed transition and who may make it. An
// automatic one is never made by hand: it fires once RequiredStateIDs are all visited.
type WorkflowTransitionConfig struct {
	FromStateID      uuid.UUID   `json:"from_state_id"`
	ToStateID        uuid.UUID   `json:"to_state_id"`
	AllowAssignees   bool        `json:"allow_assignees"`
	AllowCreator     bool        `json:"allow_creator"`
	MoverIDs         []uuid.UUID `json:"mover_ids"`
	IsAuto           bool        `json:"is_auto"`
	RequiredStateIDs []uuid.UUID `json:"required_state_ids"`
}

// WorkflowResponse is a project's workflow configuration.
type WorkflowResponse struct {
	Configured  bool                       `json:"configured"`
	Enabled     bool                       `json:"enabled"`
	States      []WorkflowStateConfig      `json:"states"`
	Transitions []WorkflowTransitionConfig `json:"transitions"`
}

// SaveWorkflowRequest replaces a project's workflow graph.
type SaveWorkflowRequest struct {
	States      []WorkflowStateConfig      `json:"states"`
	Transitions []WorkflowTransitionConfig `json:"transitions"`
}

// SetWorkflowEnabledRequest toggles workflow enforcement.
type SetWorkflowEnabledRequest struct {
	Enabled bool `json:"enabled"`
}

// GetWorkflow returns the project's workflow configuration.
//
//	@Summary		Get workflow
//	@Description	Get the project's workflow states, transitions and rules.
//	@Tags			Workflow
//	@Produce		json
//	@Param			projectKey	path		string	true	"Project key"
//	@Success		200			{object}	WorkflowResponse
//	@Security		BearerAuth
//	@Router			/projects/{projectKey}/workflow [get]
func (h *TaskHandler) GetWorkflow(c *echo.Context) error {
	projectID, err := uuid.Parse(c.Request().Header.Get(auth.HeaderProjectID))
	if err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, "invalid project ID in context")
	}
	ctx := c.Request().Context()
	wf, err := workflow.Default(ctx, h.store, projectID)
	if err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, "failed to load workflow")
	}
	resp, err := h.loadWorkflowByID(ctx, wf)
	if err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, "failed to load workflow")
	}
	return c.JSON(http.StatusOK, resp)
}

// loadWorkflowByID reads wf's graph. The zero Workflow reads as not configured.
func (h *TaskHandler) loadWorkflowByID(ctx context.Context, wf workflow.Workflow) (WorkflowResponse, error) {
	return loadWorkflowGraph(ctx, h.store, wf)
}

// loadWorkflowGraph reads wf's graph through q, which may be a transaction.
func loadWorkflowGraph(ctx context.Context, q store.Querier, wf workflow.Workflow) (WorkflowResponse, error) {
	resp := WorkflowResponse{
		States:      []WorkflowStateConfig{},
		Transitions: []WorkflowTransitionConfig{},
	}
	if wf.ID == uuid.Nil {
		return resp, nil
	}
	resp.Configured = true
	resp.Enabled = wf.Enabled

	states, err := q.ListWorkflowStates(ctx, wf.ID)
	if err != nil {
		return resp, err
	}
	actions, err := q.ListWorkflowStateActions(ctx, wf.ID)
	if err != nil {
		return resp, err
	}
	stateIdx := map[uuid.UUID]int{}
	for _, s := range states {
		stateIdx[s.StateID] = len(resp.States)
		resp.States = append(resp.States, WorkflowStateConfig{
			StateID: s.StateID, IsEntry: s.IsEntry, PosX: s.PosX, PosY: s.PosY, RequiresDueDate: s.RequiresDueDate,
			RequiresAssignee: s.RequiresAssignee, RequiresEstimate: s.RequiresEstimate,
			AddAssignees: []uuid.UUID{}, RemoveAssignees: []uuid.UUID{},
		})
	}
	for _, a := range actions {
		i, ok := stateIdx[a.StateID]
		if !ok {
			continue
		}
		if a.Action == workflow.ActionAddAssignee {
			resp.States[i].AddAssignees = append(resp.States[i].AddAssignees, a.UserID)
		} else {
			resp.States[i].RemoveAssignees = append(resp.States[i].RemoveAssignees, a.UserID)
		}
	}

	transitions, err := q.ListWorkflowTransitions(ctx, wf.ID)
	if err != nil {
		return resp, err
	}
	movers, err := q.ListWorkflowTransitionMovers(ctx, wf.ID)
	if err != nil {
		return resp, err
	}
	requirements, err := q.ListWorkflowTransitionRequirements(ctx, wf.ID)
	if err != nil {
		return resp, err
	}
	trIdx := map[uuid.UUID]int{}
	for _, t := range transitions {
		trIdx[t.ID] = len(resp.Transitions)
		resp.Transitions = append(resp.Transitions, WorkflowTransitionConfig{
			FromStateID: t.FromStateID, ToStateID: t.ToStateID,
			AllowAssignees: t.AllowAssignees, AllowCreator: t.AllowCreator,
			MoverIDs: []uuid.UUID{}, IsAuto: t.IsAuto, RequiredStateIDs: []uuid.UUID{},
		})
	}
	for _, m := range movers {
		if i, ok := trIdx[m.TransitionID]; ok {
			resp.Transitions[i].MoverIDs = append(resp.Transitions[i].MoverIDs, m.UserID)
		}
	}
	for _, r := range requirements {
		if i, ok := trIdx[r.TransitionID]; ok {
			resp.Transitions[i].RequiredStateIDs = append(resp.Transitions[i].RequiredStateIDs, r.StateID)
		}
	}
	return resp, nil
}

// SaveWorkflow replaces the project's workflow graph atomically.
//
//	@Summary		Save workflow
//	@Description	Replace the project's workflow states, transitions and rules. Enforcement is unchanged.
//	@Tags			Workflow
//	@Accept			json
//	@Produce		json
//	@Param			projectKey	path		string				true	"Project key"
//	@Param			body		body		SaveWorkflowRequest	true	"Workflow graph"
//	@Success		200			{object}	WorkflowResponse
//	@Failure		400			{object}	ErrorResponse
//	@Security		BearerAuth
//	@Router			/projects/{projectKey}/workflow [put]
func (h *TaskHandler) SaveWorkflow(c *echo.Context) error {
	projectID, err := uuid.Parse(c.Request().Header.Get(auth.HeaderProjectID))
	if err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, "invalid project ID in context")
	}
	var req SaveWorkflowRequest
	if err := c.Bind(&req); err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, "invalid request body")
	}
	ctx := c.Request().Context()
	if err := h.validateWorkflowRequest(ctx, projectID, req); err != nil {
		return err
	}

	tx, err := h.pool.Begin(ctx)
	if err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, "failed to save workflow")
	}
	defer tx.Rollback(ctx)
	q := store.New(tx)
	w, err := lockOrCreateDefaultWorkflow(ctx, q, projectID)
	if err != nil {
		return err
	}
	if err := saveWorkflowTx(ctx, q, projectID, w.ID, req); err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, "failed to save workflow")
	}
	if err := tx.Commit(ctx); err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, "failed to save workflow")
	}
	// The workflow just saved, even if another became the default since.
	wf := engineWorkflow(w)
	h.catchUpAutoTransitions(c, projectID, wf)

	resp, err := h.loadWorkflowByID(ctx, wf)
	if err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, "failed to load workflow")
	}
	return c.JSON(http.StatusOK, resp)
}

// lockDefaultWorkflow row-locks the project's default workflow; found is false when
// the project has none. It reads twice, because a default swap committed while the
// first read waited hides both the old default and the new one from that read.
func lockDefaultWorkflow(ctx context.Context, q *store.Queries, projectID uuid.UUID) (w store.Workflow, found bool, err error) {
	for range 2 {
		w, err = q.GetDefaultWorkflowForUpdate(ctx, projectID)
		if err == nil {
			return w, true, nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return w, false, err
		}
	}
	return store.Workflow{}, false, nil
}

// lockOrCreateDefaultWorkflow row-locks the project's default workflow for the old
// single-workflow endpoints, creating it as "Default" on a project with no workflow.
// A project with workflows always has a default, so the create only races with
// another first save; the loser reads the winner's default.
func lockOrCreateDefaultWorkflow(ctx context.Context, q *store.Queries, projectID uuid.UUID) (store.Workflow, error) {
	fail := echo.NewHTTPError(http.StatusInternalServerError, "failed to save workflow")
	w, found, err := lockDefaultWorkflow(ctx, q, projectID)
	if err != nil {
		return w, fail
	}
	if found {
		return w, nil
	}
	w, err = q.CreateDefaultWorkflowIfMissing(ctx, projectID)
	if err == nil {
		return w, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return w, fail
	}
	w, found, err = lockDefaultWorkflow(ctx, q, projectID)
	if err != nil {
		return w, fail
	}
	if !found {
		return w, echo.NewHTTPError(http.StatusConflict, `the project has a workflow named "Default" but no default workflow; choose a default workflow first`)
	}
	return w, nil
}

// validateWorkflowRequest checks a graph against the project's states and members.
func (h *TaskHandler) validateWorkflowRequest(ctx context.Context, projectID uuid.UUID, req SaveWorkflowRequest) error {
	projectStates, err := h.store.ListProjectStates(ctx, projectID)
	if err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, "failed to load states")
	}
	validStates := map[uuid.UUID]bool{}
	for _, s := range projectStates {
		validStates[s.ID] = true
	}
	members, err := h.store.ListProjectMembers(ctx, projectID)
	if err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, "failed to load members")
	}
	validUsers := map[uuid.UUID]bool{}
	for _, m := range members {
		validUsers[m.UserID] = true
	}
	usersValid := func(ids []uuid.UUID) bool {
		for _, id := range ids {
			if !validUsers[id] {
				return false
			}
		}
		return true
	}

	hasEntry := false
	seenStates := map[uuid.UUID]bool{}
	for _, s := range req.States {
		if !validStates[s.StateID] || seenStates[s.StateID] {
			return echo.NewHTTPError(http.StatusBadRequest, "invalid or duplicate state in workflow")
		}
		seenStates[s.StateID] = true
		if !usersValid(s.AddAssignees) || !usersValid(s.RemoveAssignees) {
			return echo.NewHTTPError(http.StatusBadRequest, "on-enter actions may only reference project members")
		}
		hasEntry = hasEntry || s.IsEntry
	}
	if !hasEntry {
		return echo.NewHTTPError(http.StatusBadRequest, "mark at least one state as an entry state")
	}
	seenEdges := map[[2]uuid.UUID]bool{}
	for _, t := range req.Transitions {
		key := [2]uuid.UUID{t.FromStateID, t.ToStateID}
		if t.FromStateID == t.ToStateID || !seenStates[t.FromStateID] || !seenStates[t.ToStateID] || seenEdges[key] {
			return echo.NewHTTPError(http.StatusBadRequest, "invalid or duplicate transition in workflow")
		}
		seenEdges[key] = true
		if !usersValid(t.MoverIDs) {
			return echo.NewHTTPError(http.StatusBadRequest, "transition movers must be project members")
		}
	}
	if msg := validateAutoTransitions(req.Transitions, seenStates); msg != "" {
		return echo.NewHTTPError(http.StatusBadRequest, msg)
	}
	return nil
}

// validateAutoTransitions returns why the automatic transitions are invalid, or "".
func validateAutoTransitions(transitions []WorkflowTransitionConfig, inWorkflow map[uuid.UUID]bool) string {
	autoFrom := map[uuid.UUID]bool{}
	for _, t := range transitions {
		if !t.IsAuto {
			if len(t.RequiredStateIDs) > 0 {
				return "only automatic transitions can have required states"
			}
			continue
		}
		if autoFrom[t.FromStateID] {
			return "a state can have only one automatic transition"
		}
		autoFrom[t.FromStateID] = true
		if len(t.MoverIDs) > 0 || t.AllowAssignees || t.AllowCreator {
			return "automatic transitions cannot be limited to movers"
		}
		if len(t.RequiredStateIDs) == 0 {
			return "automatic transitions need at least one required state"
		}
		for i, id := range t.RequiredStateIDs {
			if !inWorkflow[id] || slices.Contains(t.RequiredStateIDs[:i], id) {
				return "required states must be distinct states in the workflow"
			}
		}
	}
	return ""
}

// saveWorkflowTx replaces the graph of workflow workflowID, which belongs to projectID.
func saveWorkflowTx(ctx context.Context, q *store.Queries, projectID, workflowID uuid.UUID, req SaveWorkflowRequest) error {
	if err := q.TouchWorkflow(ctx, workflowID); err != nil {
		return err
	}
	if err := q.DeleteWorkflowTransitions(ctx, workflowID); err != nil {
		return err
	}
	if err := q.DeleteWorkflowStates(ctx, workflowID); err != nil {
		return err
	}
	for _, s := range req.States {
		if err := q.CreateWorkflowState(ctx, store.CreateWorkflowStateParams{
			WorkflowID: workflowID, StateID: s.StateID, ProjectID: projectID, IsEntry: s.IsEntry, PosX: s.PosX, PosY: s.PosY,
			RequiresDueDate: s.RequiresDueDate, RequiresAssignee: s.RequiresAssignee, RequiresEstimate: s.RequiresEstimate,
		}); err != nil {
			return err
		}
		for action, ids := range map[string][]uuid.UUID{
			workflow.ActionAddAssignee:    s.AddAssignees,
			workflow.ActionRemoveAssignee: s.RemoveAssignees,
		} {
			for _, id := range ids {
				if err := q.AddWorkflowStateAction(ctx, store.AddWorkflowStateActionParams{WorkflowID: workflowID, StateID: s.StateID, Action: action, UserID: id}); err != nil {
					return err
				}
			}
		}
	}
	for _, t := range req.Transitions {
		id, err := q.CreateWorkflowTransition(ctx, store.CreateWorkflowTransitionParams{
			WorkflowID: workflowID, ProjectID: projectID, FromStateID: t.FromStateID, ToStateID: t.ToStateID,
			AllowAssignees: t.AllowAssignees, AllowCreator: t.AllowCreator, IsAuto: t.IsAuto,
		})
		if err != nil {
			return err
		}
		for _, uid := range t.MoverIDs {
			if err := q.AddWorkflowTransitionMover(ctx, store.AddWorkflowTransitionMoverParams{TransitionID: id, UserID: uid}); err != nil {
				return err
			}
		}
		for _, sid := range t.RequiredStateIDs {
			if err := q.AddWorkflowTransitionRequirement(ctx, store.AddWorkflowTransitionRequirementParams{TransitionID: id, StateID: sid}); err != nil {
				return err
			}
		}
	}
	return nil
}

// SetWorkflowEnabled switches workflow enforcement on or off, keeping the configuration.
//
//	@Summary		Toggle workflow
//	@Description	Enable or disable workflow enforcement. A workflow must be saved before it can be enabled.
//	@Tags			Workflow
//	@Accept			json
//	@Produce		json
//	@Param			projectKey	path		string						true	"Project key"
//	@Param			body		body		SetWorkflowEnabledRequest	true	"Enabled flag"
//	@Success		200			{object}	WorkflowResponse
//	@Failure		400			{object}	ErrorResponse
//	@Security		BearerAuth
//	@Router			/projects/{projectKey}/workflow/enabled [put]
func (h *TaskHandler) SetWorkflowEnabled(c *echo.Context) error {
	projectID, err := uuid.Parse(c.Request().Header.Get(auth.HeaderProjectID))
	if err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, "invalid project ID in context")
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
	w, found, err := lockDefaultWorkflow(ctx, q, projectID)
	if err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, "failed to update workflow")
	}
	if !found {
		if req.Enabled {
			return echo.NewHTTPError(http.StatusBadRequest, "save a workflow before enabling it")
		}
		return c.JSON(http.StatusOK, WorkflowResponse{States: []WorkflowStateConfig{}, Transitions: []WorkflowTransitionConfig{}})
	}
	if err := setWorkflowEnabledTx(ctx, q, w, req.Enabled); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, "failed to update workflow")
	}
	wf := workflow.Workflow{ID: w.ID, Name: w.Name, Enabled: req.Enabled}
	if req.Enabled {
		h.catchUpAutoTransitions(c, projectID, wf)
	}
	resp, err := h.loadWorkflowByID(ctx, wf)
	if err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, "failed to load workflow")
	}
	return c.JSON(http.StatusOK, resp)
}

// setWorkflowEnabledTx switches enforcement of w, which the caller has row-locked.
// A workflow with no states would refuse every task, so it cannot be enabled.
func setWorkflowEnabledTx(ctx context.Context, q *store.Queries, w store.Workflow, enabled bool) error {
	if enabled {
		n, err := q.CountWorkflowStates(ctx, w.ID)
		if err != nil {
			return echo.NewHTTPError(http.StatusInternalServerError, "failed to update workflow")
		}
		if n == 0 {
			return echo.NewHTTPError(http.StatusBadRequest, fmt.Sprintf("add states to the %q workflow before enabling it", w.Name))
		}
	}
	if _, err := q.SetWorkflowEnabled(ctx, store.SetWorkflowEnabledParams{ID: w.ID, Enabled: enabled}); err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, "failed to update workflow")
	}
	return nil
}

// catchUpAutoTransitions advances tasks that follow wf and are already parked in a
// state whose automatic transition in wf is now satisfied (e.g. the edge was added
// after they arrived), silently. Only saving or enabling wf calls it: pointing a task
// type at another workflow, or switching the default, does not move tasks, so tasks
// that then follow a workflow with a satisfied automatic edge out of their state stay
// put until they next change state or that workflow is saved again.
func (h *TaskHandler) catchUpAutoTransitions(c *echo.Context, projectID uuid.UUID, wf workflow.Workflow) {
	if wf.ID == uuid.Nil {
		return
	}
	actorID, err := uuid.Parse(c.Request().Header.Get(auth.HeaderUserID))
	if err != nil {
		return
	}
	ctx := activity.WithoutNotifications(c.Request().Context())
	tasks, err := h.store.ListTasksInAutoTransitionStates(ctx, wf.ID)
	if err != nil {
		log.Printf("workflow: failed to list tasks for auto transitions in workflow %s: %v", wf.ID, err)
		return
	}
	projectKey := c.Request().Header.Get(auth.HeaderProjectKey)
	for _, t := range tasks {
		h.applyWorkflowAutoAdvance(ctx, requestBaseURL(c), wf, projectID, projectKey, t.ID, int(t.TaskNumber), t.Title, t.StateID, actorID)
	}
}
