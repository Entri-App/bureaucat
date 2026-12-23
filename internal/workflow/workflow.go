// Package workflow enforces a workflow's opt-in state transition rules.
package workflow

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"bureaucat/internal/store"
)

const (
	ActionAddAssignee    = "add_assignee"
	ActionRemoveAssignee = "remove_assignee"
)

// Error is a rule violation; Status is the HTTP status handlers should return.
type Error struct {
	Status  int
	Message string
}

func (e *Error) Error() string { return e.Message }

// Workflow is the workflow whose rules apply to a task. The zero value (ID ==
// uuid.Nil) means there is no workflow, so nothing is enforced.
type Workflow struct {
	ID      uuid.UUID
	Name    string
	Enabled bool
}

// Default returns the project's default workflow, or the zero Workflow when the
// project has none.
func Default(ctx context.Context, q store.Querier, projectID uuid.UUID) (Workflow, error) {
	w, err := q.GetDefaultWorkflow(ctx, projectID)
	if errors.Is(err, pgx.ErrNoRows) {
		return Workflow{}, nil
	}
	if err != nil {
		return Workflow{}, err
	}
	return Workflow{ID: w.ID, Name: w.Name, Enabled: w.Enabled}, nil
}

// ForTask returns the workflow the task follows: its type's, else the project's
// default; the zero Workflow when there is none. Inside a transaction pass the
// transaction's querier.
func ForTask(ctx context.Context, q store.Querier, taskID uuid.UUID) (Workflow, error) {
	w, err := q.GetTaskWorkflow(ctx, taskID)
	if errors.Is(err, pgx.ErrNoRows) {
		return Workflow{}, nil
	}
	if err != nil {
		return Workflow{}, err
	}
	return Workflow{ID: w.ID, Name: w.Name, Enabled: w.Enabled}, nil
}

// ForType returns the workflow a task of typeID (invalid: no type) in the project
// follows: the type's, else the project's default; the zero Workflow when there is none.
func ForType(ctx context.Context, q store.Querier, projectID uuid.UUID, typeID uuid.NullUUID) (Workflow, error) {
	w, err := q.ResolveWorkflow(ctx, store.ResolveWorkflowParams{
		ProjectID:  projectID,
		TaskTypeID: pgtype.UUID{Bytes: typeID.UUID, Valid: typeID.Valid},
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return Workflow{}, nil
	}
	if err != nil {
		return Workflow{}, err
	}
	return Workflow{ID: w.ID, Name: w.Name, Enabled: w.Enabled}, nil
}

// CheckTransition verifies actorID may move the task from fromID to toID.
func CheckTransition(ctx context.Context, q store.Querier, wf Workflow, taskID, createdBy, fromID, toID, actorID uuid.UUID) error {
	if fromID == toID || wf.ID == uuid.Nil || !wf.Enabled {
		return nil
	}

	from, _ := q.GetProjectStateByID(ctx, fromID)
	to, _ := q.GetProjectStateByID(ctx, toID)

	tr, err := q.GetWorkflowTransition(ctx, store.GetWorkflowTransitionParams{WorkflowID: wf.ID, FromStateID: fromID, ToStateID: toID})
	if errors.Is(err, pgx.ErrNoRows) {
		return &Error{http.StatusUnprocessableEntity, fmt.Sprintf("the %q workflow does not allow moving from %q to %q", wf.Name, from.Name, to.Name)}
	}
	if err != nil {
		return err
	}
	if tr.IsAuto {
		return &Error{http.StatusUnprocessableEntity, fmt.Sprintf("the %q workflow moves tasks from %q to %q automatically once the required states have been visited", wf.Name, from.Name, to.Name)}
	}

	movers, err := q.ListTransitionMoverIDs(ctx, tr.ID)
	if err != nil {
		return err
	}
	if len(movers) == 0 && !tr.AllowAssignees && !tr.AllowCreator {
		return nil
	}
	for _, id := range movers {
		if id == actorID {
			return nil
		}
	}
	if tr.AllowCreator && createdBy == actorID {
		return nil
	}
	if tr.AllowAssignees {
		assigned, err := q.IsTaskAssignee(ctx, store.IsTaskAssigneeParams{TaskID: taskID, UserID: actorID})
		if err != nil {
			return err
		}
		if assigned {
			return nil
		}
	}
	return &Error{http.StatusForbidden, fmt.Sprintf("you are not allowed to move tasks from %q to %q", from.Name, to.Name)}
}

// CheckEntry verifies a new task may start in stateID.
func CheckEntry(ctx context.Context, q store.Querier, wf Workflow, stateID uuid.UUID) error {
	if wf.ID == uuid.Nil || !wf.Enabled {
		return nil
	}
	ws, err := q.GetWorkflowState(ctx, store.GetWorkflowStateParams{WorkflowID: wf.ID, StateID: stateID})
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	if err == nil && ws.IsEntry {
		return nil
	}
	st, _ := q.GetProjectStateByID(ctx, stateID)
	return &Error{http.StatusUnprocessableEntity, fmt.Sprintf("the %q workflow does not allow new tasks to start in %q", wf.Name, st.Name)}
}

// CheckTypeChange verifies a task may switch to wf, the new type's workflow, in
// stateID (the state it ends up in): when wf is enforced that must be one of its
// start states. The caller skips it when the task already follows wf. The task
// re-enters there, so no transition is checked.
func CheckTypeChange(ctx context.Context, q store.Querier, wf Workflow, stateID uuid.UUID) error {
	if wf.ID == uuid.Nil || !wf.Enabled {
		return nil
	}
	ws, err := q.GetWorkflowState(ctx, store.GetWorkflowStateParams{WorkflowID: wf.ID, StateID: stateID})
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	if err == nil && ws.IsEntry {
		return nil
	}
	st, _ := q.GetProjectStateByID(ctx, stateID)
	if err == nil {
		return &Error{http.StatusUnprocessableEntity, fmt.Sprintf("%q is not a start state of the %q workflow; pick one of its start states", st.Name, wf.Name)}
	}
	return &Error{http.StatusUnprocessableEntity, fmt.Sprintf("the %q workflow does not use the state %q; pick one of its start states", wf.Name, st.Name)}
}

// TaskFields describes the fields a state can require, as the task will have them
// after the change being checked.
type TaskFields struct {
	DueDate, Estimate bool
	Assignees         []uuid.UUID
	// StaysInState is set when the task is already in the state and stays there (a
	// type change that keeps the state): the state's on-enter actions do not run then,
	// so only the task's own assignees count.
	StaysInState bool
}

// CurrentTaskFields reads which required fields the task has now.
func CurrentTaskFields(ctx context.Context, q store.Querier, taskID uuid.UUID) (TaskFields, error) {
	r, err := q.GetTaskRequiredFields(ctx, taskID)
	if err != nil {
		return TaskFields{}, err
	}
	return TaskFields{DueDate: r.HasDueDate, Estimate: r.HasEstimate, Assignees: r.AssigneeIds}, nil
}

// CheckRequiredFields verifies a task may enter stateID: a state that requires a due
// date, an assignee or an estimate turns away a task missing any of them. The state's
// own on-enter actions count, as ApplyOnEnter will run them: one that assigns someone
// gives the task an assignee, and one that unassigns everyone leaves it without. They
// do not count when has.StaysInState.
func CheckRequiredFields(ctx context.Context, q store.Querier, wf Workflow, stateID uuid.UUID, has TaskFields) error {
	if wf.ID == uuid.Nil || !wf.Enabled {
		return nil
	}
	ws, err := q.GetWorkflowState(ctx, store.GetWorkflowStateParams{WorkflowID: wf.ID, StateID: stateID})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	var missing []string
	if ws.RequiresDueDate && !has.DueDate {
		missing = append(missing, "a due date")
	}
	if ws.RequiresAssignee {
		assigned := len(has.Assignees) > 0
		if !has.StaysInState {
			if assigned, err = assignedAfterEntry(ctx, q, wf, stateID, has.Assignees); err != nil {
				return err
			}
		}
		if !assigned {
			missing = append(missing, "an assignee")
		}
	}
	if ws.RequiresEstimate && !has.Estimate {
		missing = append(missing, "an estimate")
	}
	if len(missing) == 0 {
		return nil
	}
	st, _ := q.GetProjectStateByID(ctx, stateID)
	return &Error{http.StatusUnprocessableEntity, fmt.Sprintf("add %s before moving the task to %q", joinAnd(missing), st.Name)}
}

// assignedAfterEntry reports whether a task with these assignees has at least one once
// stateID's on-enter actions in wf have run, skipping, as ApplyOnEnter does, people it
// cannot assign. wf belongs to the project the task is entering, so its project decides
// who can be assigned.
func assignedAfterEntry(ctx context.Context, q store.Querier, wf Workflow, stateID uuid.UUID, assignees []uuid.UUID) (bool, error) {
	actions, err := q.ListStateActions(ctx, store.ListStateActionsParams{WorkflowID: wf.ID, StateID: stateID})
	if err != nil {
		return false, err
	}
	var projectID uuid.UUID
	if len(actions) > 0 {
		w, err := q.GetWorkflow(ctx, wf.ID)
		if err != nil {
			return false, err
		}
		projectID = w.ProjectID
	}
	after := make(map[uuid.UUID]bool, len(assignees))
	for _, id := range assignees {
		after[id] = true
	}
	for _, a := range actions {
		switch a.Action {
		case ActionAddAssignee:
			member, err := q.IsAssignableProjectMember(ctx, store.IsAssignableProjectMemberParams{ProjectID: projectID, UserID: a.UserID})
			if err != nil {
				return false, err
			}
			if member {
				after[a.UserID] = true
			}
		case ActionRemoveAssignee:
			delete(after, a.UserID)
		}
	}
	return len(after) > 0, nil
}

// joinAnd lists items as "a", "a and b" or "a, b and c".
func joinAnd(items []string) string {
	if len(items) == 1 {
		return items[0]
	}
	return strings.Join(items[:len(items)-1], ", ") + " and " + items[len(items)-1]
}

// AutoAdvance returns the target of stateID's automatic transition when the task
// has visited every state it requires; ok is false when nothing should happen.
func AutoAdvance(ctx context.Context, q store.Querier, wf Workflow, taskID, stateID uuid.UUID) (to uuid.UUID, ok bool, err error) {
	if wf.ID == uuid.Nil || !wf.Enabled {
		return uuid.Nil, false, nil
	}
	tr, err := q.GetAutoWorkflowTransition(ctx, store.GetAutoWorkflowTransitionParams{WorkflowID: wf.ID, FromStateID: stateID})
	if errors.Is(err, pgx.ErrNoRows) {
		return uuid.Nil, false, nil
	}
	if err != nil {
		return uuid.Nil, false, err
	}
	required, err := q.ListTransitionRequiredStateIDs(ctx, tr.ID)
	if err != nil || len(required) == 0 {
		return uuid.Nil, false, err
	}
	ids := make([]string, len(required))
	for i, id := range required {
		ids[i] = id.String()
	}
	visited, err := q.CountVisitedStates(ctx, store.CountVisitedStatesParams{TaskID: taskID, StateIds: ids})
	if err != nil || visited != int64(len(required)) {
		return uuid.Nil, false, err
	}
	// An automatic move must not take the task into a state whose required fields it lacks.
	has, err := CurrentTaskFields(ctx, q, taskID)
	if err != nil {
		return uuid.Nil, false, err
	}
	var refused *Error
	if err := CheckRequiredFields(ctx, q, wf, tr.ToStateID, has); errors.As(err, &refused) {
		return uuid.Nil, false, nil
	} else if err != nil {
		return uuid.Nil, false, err
	}
	return tr.ToStateID, true, nil
}

// ApplyOnEnter runs stateID's on-enter actions for the task and returns the
// users it assigned and unassigned. Users no longer in the task's project are skipped.
func ApplyOnEnter(ctx context.Context, q store.Querier, wf Workflow, taskID, stateID, actorID uuid.UUID) (added, removed []uuid.UUID, err error) {
	if wf.ID == uuid.Nil || !wf.Enabled {
		return nil, nil, nil
	}
	actions, err := q.ListStateActions(ctx, store.ListStateActionsParams{WorkflowID: wf.ID, StateID: stateID})
	if err != nil || len(actions) == 0 {
		return nil, nil, err
	}
	// The task's project decides who can be assigned.
	t, err := q.GetTaskByID(ctx, taskID)
	if err != nil {
		return nil, nil, err
	}
	// Git-driven moves have no actor; assigned_by must name a user, so credit the task creator.
	assignedBy := actorID
	if assignedBy == uuid.Nil {
		assignedBy = t.CreatedBy
	}
	for _, a := range actions {
		assigned, err := q.IsTaskAssignee(ctx, store.IsTaskAssigneeParams{TaskID: taskID, UserID: a.UserID})
		if err != nil {
			return added, removed, err
		}
		switch a.Action {
		case ActionAddAssignee:
			if assigned {
				continue
			}
			member, err := q.IsAssignableProjectMember(ctx, store.IsAssignableProjectMemberParams{ProjectID: t.ProjectID, UserID: a.UserID})
			if err != nil {
				return added, removed, err
			}
			if !member {
				continue
			}
			if _, err := q.AddTaskAssignee(ctx, store.AddTaskAssigneeParams{TaskID: taskID, UserID: a.UserID, AssignedBy: assignedBy}); err != nil {
				return added, removed, err
			}
			added = append(added, a.UserID)
		case ActionRemoveAssignee:
			if !assigned {
				continue
			}
			if err := q.RemoveTaskAssignee(ctx, store.RemoveTaskAssigneeParams{TaskID: taskID, UserID: a.UserID}); err != nil {
				return added, removed, err
			}
			removed = append(removed, a.UserID)
		}
	}
	return added, removed, nil
}
