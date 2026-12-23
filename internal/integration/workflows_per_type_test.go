//go:build integration

package integration

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

type workflowSummary struct {
	ID          uuid.UUID   `json:"id"`
	Name        string      `json:"name"`
	IsDefault   bool        `json:"is_default"`
	Enabled     bool        `json:"enabled"`
	TaskTypeIDs []uuid.UUID `json:"task_type_ids"`
	StateCount  int         `json:"state_count"`
}

type workflowGraphState struct {
	StateID      uuid.UUID   `json:"state_id"`
	IsEntry      bool        `json:"is_entry"`
	AddAssignees []uuid.UUID `json:"add_assignees"`
}

type workflowGraphTransition struct {
	FromStateID      uuid.UUID   `json:"from_state_id"`
	ToStateID        uuid.UUID   `json:"to_state_id"`
	AllowAssignees   bool        `json:"allow_assignees"`
	MoverIDs         []uuid.UUID `json:"mover_ids"`
	IsAuto           bool        `json:"is_auto"`
	RequiredStateIDs []uuid.UUID `json:"required_state_ids"`
}

type workflowDetail struct {
	ID          uuid.UUID                 `json:"id"`
	Name        string                    `json:"name"`
	IsDefault   bool                      `json:"is_default"`
	Enabled     bool                      `json:"enabled"`
	Configured  bool                      `json:"configured"`
	TaskTypeIDs []uuid.UUID               `json:"task_type_ids"`
	States      []workflowGraphState      `json:"states"`
	Transitions []workflowGraphTransition `json:"transitions"`
}

// graphKey renders a workflow graph in a stable order, so two graphs compare as strings.
func (d workflowDetail) graphKey() string {
	var parts []string
	for _, s := range d.States {
		ids := slices.Clone(s.AddAssignees)
		slices.SortFunc(ids, func(a, b uuid.UUID) int { return strings.Compare(a.String(), b.String()) })
		parts = append(parts, fmt.Sprintf("S %s entry=%v add=%v", s.StateID, s.IsEntry, ids))
	}
	for _, tr := range d.Transitions {
		req := slices.Clone(tr.RequiredStateIDs)
		slices.SortFunc(req, func(a, b uuid.UUID) int { return strings.Compare(a.String(), b.String()) })
		parts = append(parts, fmt.Sprintf("T %s>%s assignees=%v movers=%v auto=%v req=%v",
			tr.FromStateID, tr.ToStateID, tr.AllowAssignees, tr.MoverIDs, tr.IsAuto, req))
	}
	slices.Sort(parts)
	return strings.Join(parts, "\n")
}

// stateIDs returns the project's states by name, adding a "Review" state.
func stateIDs(t *testing.T, p project) map[string]uuid.UUID {
	t.Helper()
	env.admin.must(t, http.MethodPost, p.path("/states"), map[string]any{
		"state_type": "started", "name": "Review", "color": "#123456",
	}, http.StatusCreated, nil)
	var states []struct {
		ID   uuid.UUID `json:"id"`
		Name string    `json:"name"`
	}
	env.admin.must(t, http.MethodGet, p.path("/states"), nil, http.StatusOK, &states)
	out := map[string]uuid.UUID{}
	for _, s := range states {
		out[s.Name] = s.ID
	}
	return out
}

// linearGraph is a workflow body with the given states in order, the first an entry
// state, and an edge from each to the next.
func linearGraph(states ...uuid.UUID) map[string]any {
	var ss, ts []map[string]any
	for i, id := range states {
		ss = append(ss, map[string]any{"state_id": id, "is_entry": i == 0})
		if i > 0 {
			ts = append(ts, map[string]any{"from_state_id": states[i-1], "to_state_id": id})
		}
	}
	return map[string]any{"states": ss, "transitions": ts}
}

func listWorkflows(t *testing.T, c *client, p project) []workflowSummary {
	t.Helper()
	var out []workflowSummary
	c.must(t, http.MethodGet, p.path("/workflows"), nil, http.StatusOK, &out)
	return out
}

func getWorkflow(t *testing.T, p project, id uuid.UUID) workflowDetail {
	t.Helper()
	var d workflowDetail
	env.admin.must(t, http.MethodGet, p.path("/workflows/%s", id), nil, http.StatusOK, &d)
	return d
}

func findWorkflow(t *testing.T, list []workflowSummary, id uuid.UUID) workflowSummary {
	t.Helper()
	for _, w := range list {
		if w.ID == id {
			return w
		}
	}
	t.Fatalf("workflow %s not in list %+v", id, list)
	return workflowSummary{}
}

// expectError asserts the status and that the error message contains want.
func expectError(t *testing.T, c *client, method, path string, body any, status int, want string) {
	t.Helper()
	got, res := c.call(method, path, body)
	if got != status || !strings.Contains(string(res), want) {
		t.Fatalf("%s %s: got %d %s, want %d containing %q", method, path, got, res, status, want)
	}
}

func TestWorkflowCRUD(t *testing.T) {
	t.Parallel()
	p := newProject(t)
	alice := newUser(t)
	p.addMember(t, alice, "member")
	s := stateIDs(t, p)

	if list := listWorkflows(t, alice, p); len(list) != 0 {
		t.Fatalf("new project lists workflows %+v", list)
	}
	alice.expect(t, http.MethodPost, p.path("/workflows"), map[string]any{"name": "Nope"}, http.StatusForbidden)

	bugGraph := map[string]any{
		"states": []map[string]any{
			{"state_id": s["Backlog"], "is_entry": true, "add_assignees": []uuid.UUID{alice.User.ID}},
			{"state_id": s["Todo"]},
			{"state_id": s["In Progress"]},
			{"state_id": s["Done"]},
		},
		"transitions": []map[string]any{
			{"from_state_id": s["Backlog"], "to_state_id": s["Todo"], "allow_assignees": true, "mover_ids": []uuid.UUID{alice.User.ID}},
			{"from_state_id": s["Todo"], "to_state_id": s["In Progress"]},
			{"from_state_id": s["In Progress"], "to_state_id": s["Done"], "is_auto": true, "required_state_ids": []uuid.UUID{s["Todo"], s["In Progress"]}},
		},
	}
	bug := p.createWorkflow(t, "Bug", bugGraph)
	bugDetail := getWorkflow(t, p, bug)
	if bugDetail.Name != "Bug" || !bugDetail.IsDefault || bugDetail.Enabled || len(bugDetail.States) != 4 || len(bugDetail.Transitions) != 3 {
		t.Fatalf("Bug = %+v", bugDetail)
	}

	story := p.createWorkflow(t, "Story", nil)
	if d := getWorkflow(t, p, story); d.IsDefault || d.Name != "Story" || len(d.States) != 0 {
		t.Fatalf("Story = %+v", d)
	}
	expectError(t, env.admin, http.MethodPost, p.path("/workflows"), map[string]any{"name": "Story"}, http.StatusConflict, "Story")
	env.admin.expect(t, http.MethodPost, p.path("/workflows"), map[string]any{"name": "  "}, http.StatusBadRequest)

	var copied workflowDetail
	env.admin.must(t, http.MethodPost, p.path("/workflows"), map[string]any{"name": "Bug copy", "copy_from_id": bug}, http.StatusCreated, &copied)
	if copied.IsDefault || copied.Enabled || copied.Name != "Bug copy" || copied.ID == bug {
		t.Fatalf("copy = %+v", copied)
	}
	if copied.graphKey() != bugDetail.graphKey() {
		t.Fatalf("copy graph differs:\n%s\nwant\n%s", copied.graphKey(), bugDetail.graphKey())
	}
	if got := getWorkflow(t, p, copied.ID); got.graphKey() != bugDetail.graphKey() {
		t.Fatalf("reloaded copy graph differs:\n%s", got.graphKey())
	}

	// Renaming through PUT replaces the graph too.
	body := linearGraph(s["Backlog"], s["Review"], s["Done"])
	body["name"] = "Feature"
	var renamed workflowDetail
	env.admin.must(t, http.MethodPut, p.path("/workflows/%s", story), body, http.StatusOK, &renamed)
	if renamed.Name != "Feature" || len(renamed.States) != 3 || len(renamed.Transitions) != 2 || renamed.IsDefault {
		t.Fatalf("renamed = %+v", renamed)
	}
	alice.expect(t, http.MethodPut, p.path("/workflows/%s", story), body, http.StatusForbidden)
	expectError(t, env.admin, http.MethodPut, p.path("/workflows/%s", story), map[string]any{"name": "Bug"}, http.StatusConflict, "Bug")

	var bugType taskTypeBody
	env.admin.must(t, http.MethodPost, p.path("/task-types"), map[string]any{"name": "Bug", "workflow_id": bug}, http.StatusCreated, &bugType)

	list := listWorkflows(t, alice, p)
	if len(list) != 3 {
		t.Fatalf("list = %+v", list)
	}
	if w := findWorkflow(t, list, bug); !w.IsDefault || w.StateCount != 4 || !slices.Equal(w.TaskTypeIDs, []uuid.UUID{bugType.ID}) {
		t.Fatalf("Bug in list = %+v", w)
	}
	if w := findWorkflow(t, list, story); w.IsDefault || w.Name != "Feature" || w.StateCount != 3 || len(w.TaskTypeIDs) != 0 {
		t.Fatalf("Feature in list = %+v", w)
	}

	alice.expect(t, http.MethodPut, p.path("/workflows/%s/default", story), nil, http.StatusForbidden)
	var def workflowDetail
	env.admin.must(t, http.MethodPut, p.path("/workflows/%s/default", story), nil, http.StatusOK, &def)
	if !def.IsDefault || def.ID != story {
		t.Fatalf("set default = %+v", def)
	}
	list = listWorkflows(t, alice, p)
	if findWorkflow(t, list, bug).IsDefault || !findWorkflow(t, list, story).IsDefault {
		t.Fatalf("default not swapped: %+v", list)
	}

	var enabled workflowDetail
	env.admin.must(t, http.MethodPut, p.path("/workflows/%s/enabled", bug), map[string]bool{"enabled": true}, http.StatusOK, &enabled)
	if !enabled.Enabled || enabled.ID != bug {
		t.Fatalf("enable = %+v", enabled)
	}
	if !findWorkflow(t, listWorkflows(t, alice, p), bug).Enabled {
		t.Fatal("Bug not enabled in list")
	}

	// A workflow with no states cannot be enforced.
	empty := p.createWorkflow(t, "Empty", nil)
	expectError(t, env.admin, http.MethodPut, p.path("/workflows/%s/enabled", empty), map[string]bool{"enabled": true}, http.StatusBadRequest, "Empty")

	// Any number of concurrent default swaps leaves exactly one default.
	ids := []uuid.UUID{bug, story, copied.ID, empty}
	var wg sync.WaitGroup
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func(id uuid.UUID) {
			defer wg.Done()
			if status, res := env.admin.call(http.MethodPut, p.path("/workflows/%s/default", id), nil); status != http.StatusOK {
				t.Errorf("concurrent set default: %d %s", status, res)
			}
		}(ids[i%len(ids)])
	}
	wg.Wait()
	defaults := 0
	for _, w := range listWorkflows(t, alice, p) {
		if w.IsDefault {
			defaults++
		}
	}
	if defaults != 1 {
		t.Fatalf("%d defaults after concurrent swaps", defaults)
	}
}

func TestWorkflowDeleteAndRemapGuards(t *testing.T) {
	t.Parallel()
	p := newProject(t)
	s := stateIDs(t, p)

	bug := p.createWorkflow(t, "Bug", linearGraph(s["Backlog"], s["Todo"], s["Done"]))
	story := p.createWorkflow(t, "Story", linearGraph(s["Backlog"], s["Review"], s["Done"]))

	expectError(t, env.admin, http.MethodDelete, p.path("/workflows/%s", bug), nil, http.StatusBadRequest, "choose another default workflow first")

	var bugType, storyType, plainType taskTypeBody
	env.admin.must(t, http.MethodPost, p.path("/task-types"), map[string]any{"name": "Bug", "workflow_id": bug}, http.StatusCreated, &bugType)
	env.admin.must(t, http.MethodPost, p.path("/task-types"), map[string]any{"name": "Story", "workflow_id": story}, http.StatusCreated, &storyType)
	env.admin.must(t, http.MethodPost, p.path("/task-types"), map[string]any{"name": "Chore"}, http.StatusCreated, &plainType)

	env.admin.must(t, http.MethodPut, p.path("/workflows/%s/default", story), nil, http.StatusOK, nil)
	expectError(t, env.admin, http.MethodDelete, p.path("/workflows/%s", bug), nil, http.StatusConflict, "1 task type uses this workflow")

	env.admin.createTask(t, p, map[string]any{"task_type_id": storyType.ID.String(), "state_id": s["Review"].String()})
	env.admin.createTask(t, p, map[string]any{"task_type_id": plainType.ID.String(), "state_id": s["Review"].String()})

	// Story tasks in Review cannot follow the Bug workflow, which has no Review.
	env.admin.must(t, http.MethodPut, p.path("/workflows/%s/enabled", bug), map[string]bool{"enabled": true}, http.StatusOK, nil)
	expectError(t, env.admin, http.MethodPatch, p.path("/task-types/%s", storyType.ID), map[string]any{"workflow_id": bug}, http.StatusConflict, "1 task")
	expectError(t, env.admin, http.MethodPatch, p.path("/task-types/%s", storyType.ID), map[string]any{"workflow_id": bug}, http.StatusConflict, "Bug")
	// The same holds for a type that followed the default workflow until now.
	expectError(t, env.admin, http.MethodPatch, p.path("/task-types/%s", plainType.ID), map[string]any{"workflow_id": bug}, http.StatusConflict, "1 task")

	// A disabled workflow enforces nothing, so the remap goes through.
	env.admin.must(t, http.MethodPut, p.path("/workflows/%s/enabled", bug), map[string]bool{"enabled": false}, http.StatusOK, nil)
	var remapped taskTypeBody
	env.admin.must(t, http.MethodPatch, p.path("/task-types/%s", storyType.ID), map[string]any{"workflow_id": bug}, http.StatusOK, &remapped)
	if remapped.WorkflowID == nil || *remapped.WorkflowID != bug {
		t.Fatalf("remapped = %+v", remapped)
	}

	// Clearing a type's workflow moves its tasks to the default, which is guarded too.
	env.admin.must(t, http.MethodPatch, p.path("/task-types/%s", plainType.ID), map[string]any{"workflow_id": story}, http.StatusOK, nil)
	env.admin.must(t, http.MethodPut, p.path("/workflows/%s/enabled", bug), map[string]bool{"enabled": true}, http.StatusOK, nil)
	env.admin.must(t, http.MethodPut, p.path("/workflows/%s/default", bug), nil, http.StatusOK, nil)
	expectError(t, env.admin, http.MethodPatch, p.path("/task-types/%s", plainType.ID), map[string]any{"workflow_id": nil}, http.StatusConflict, "1 task")
	// Story already follows Bug explicitly; following it as the default changes nothing.
	env.admin.must(t, http.MethodPatch, p.path("/task-types/%s", storyType.ID), map[string]any{"workflow_id": nil}, http.StatusOK, nil)

	// A workflow no type uses can be deleted.
	spare := p.createWorkflow(t, "Spare", nil)
	env.admin.expect(t, http.MethodDelete, p.path("/workflows/%s", spare), nil, http.StatusNoContent)
	env.admin.expect(t, http.MethodGet, p.path("/workflows/%s", spare), nil, http.StatusNotFound)
	alice := newUser(t)
	p.addMember(t, alice, "member")
	alice.expect(t, http.MethodDelete, p.path("/workflows/%s", story), nil, http.StatusForbidden)
}

func TestOldWorkflowEndpointIsTheDefault(t *testing.T) {
	t.Parallel()
	p := newProject(t)
	s := stateIDs(t, p)

	env.admin.must(t, http.MethodPut, p.path("/workflow"), linearGraph(s["Backlog"], s["Todo"]), http.StatusOK, nil)
	list := listWorkflows(t, env.admin, p)
	if len(list) != 1 || !list[0].IsDefault || list[0].Name != "Default" || list[0].StateCount != 2 {
		t.Fatalf("list after PUT /workflow = %+v", list)
	}

	env.admin.must(t, http.MethodPut, p.path("/workflows/%s", list[0].ID), linearGraph(s["Backlog"], s["Review"], s["Done"]), http.StatusOK, nil)
	var old workflowDetail
	env.admin.must(t, http.MethodGet, p.path("/workflow"), nil, http.StatusOK, &old)
	if !old.Configured || len(old.States) != 3 || len(old.Transitions) != 2 {
		t.Fatalf("GET /workflow after PUT /workflows/:id = %+v", old)
	}

	env.admin.must(t, http.MethodPut, p.path("/workflow/enabled"), map[string]bool{"enabled": true}, http.StatusOK, nil)
	if !listWorkflows(t, env.admin, p)[0].Enabled {
		t.Fatal("PUT /workflow/enabled did not enable the default")
	}

	// A new default takes over the old endpoints.
	other := p.createWorkflow(t, "Other", linearGraph(s["Todo"]))
	env.admin.must(t, http.MethodPut, p.path("/workflows/%s/default", other), nil, http.StatusOK, nil)
	env.admin.must(t, http.MethodGet, p.path("/workflow"), nil, http.StatusOK, &old)
	if len(old.States) != 1 || old.States[0].StateID != s["Todo"] || old.Enabled {
		t.Fatalf("GET /workflow after swap = %+v", old)
	}

	// Concurrent first saves on a project with no workflow create one default.
	fresh := newProject(t)
	var freshStates []struct {
		ID uuid.UUID `json:"id"`
	}
	env.admin.must(t, http.MethodGet, fresh.path("/states"), nil, http.StatusOK, &freshStates)
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if status, res := env.admin.call(http.MethodPut, fresh.path("/workflow"), linearGraph(freshStates[0].ID)); status != http.StatusOK {
				t.Errorf("concurrent first save: %d %s", status, res)
			}
		}()
	}
	wg.Wait()
	if list := listWorkflows(t, env.admin, fresh); len(list) != 1 || !list[0].IsDefault {
		t.Fatalf("after concurrent first saves: %+v", list)
	}
}

func TestWorkflowFromOtherProject404(t *testing.T) {
	t.Parallel()
	p, other := newProject(t), newProject(t)
	s := stateIDs(t, other)
	foreign := other.createWorkflow(t, "Foreign", linearGraph(s["Backlog"]))
	p.createWorkflow(t, "Mine", nil)

	env.admin.expect(t, http.MethodGet, p.path("/workflows/%s", foreign), nil, http.StatusNotFound)
	env.admin.expect(t, http.MethodPut, p.path("/workflows/%s", foreign), map[string]any{"name": "Taken"}, http.StatusNotFound)
	env.admin.expect(t, http.MethodPut, p.path("/workflows/%s/enabled", foreign), map[string]bool{"enabled": false}, http.StatusNotFound)
	env.admin.expect(t, http.MethodPut, p.path("/workflows/%s/default", foreign), nil, http.StatusNotFound)
	env.admin.expect(t, http.MethodDelete, p.path("/workflows/%s", foreign), nil, http.StatusNotFound)
	env.admin.expect(t, http.MethodGet, p.path("/workflows/%s", uuid.New()), nil, http.StatusNotFound)
	env.admin.expect(t, http.MethodGet, p.path("/workflows/not-a-uuid"), nil, http.StatusNotFound)
	env.admin.expect(t, http.MethodPost, p.path("/workflows"), map[string]any{"name": "Copy", "copy_from_id": foreign}, http.StatusBadRequest)
	env.admin.expect(t, http.MethodPost, p.path("/task-types"), map[string]any{"name": "X", "workflow_id": foreign}, http.StatusBadRequest)

	if d := getWorkflow(t, other, foreign); d.Name != "Foreign" || !d.IsDefault {
		t.Fatalf("foreign workflow changed: %+v", d)
	}
}

func TestSetDefaultGuard(t *testing.T) {
	t.Parallel()
	p := newProject(t)
	s := stateIDs(t, p)

	p.createWorkflow(t, "Story", linearGraph(s["Backlog"], s["Review"], s["Done"]))
	var chore taskTypeBody
	env.admin.must(t, http.MethodPost, p.path("/task-types"), map[string]any{"name": "Chore"}, http.StatusCreated, &chore)
	env.admin.createTask(t, p, map[string]any{"state_id": s["Review"].String()})
	env.admin.createTask(t, p, map[string]any{"state_id": s["Review"].String(), "task_type_id": chore.ID.String()})

	bug := p.createWorkflow(t, "Bug", linearGraph(s["Backlog"], s["Todo"], s["Done"]))
	env.admin.must(t, http.MethodPut, p.path("/workflows/%s/enabled", bug), map[string]bool{"enabled": true}, http.StatusOK, nil)
	expectError(t, env.admin, http.MethodPut, p.path("/workflows/%s/default", bug), nil, http.StatusConflict,
		`2 tasks without a workflow of their own are in states the \"Bug\" workflow does not use`)
	if w := findWorkflow(t, listWorkflows(t, env.admin, p), bug); w.IsDefault {
		t.Fatal("refused swap still made Bug the default")
	}

	// A type with a workflow of its own keeps its tasks out of the count.
	other := p.createWorkflow(t, "Other", linearGraph(s["Backlog"], s["Review"]))
	env.admin.must(t, http.MethodPatch, p.path("/task-types/%s", chore.ID), map[string]any{"workflow_id": other}, http.StatusOK, nil)
	expectError(t, env.admin, http.MethodPut, p.path("/workflows/%s/default", bug), nil, http.StatusConflict,
		`1 task without a workflow of its own is in a state the \"Bug\" workflow does not use`)

	env.admin.must(t, http.MethodPut, p.path("/workflows/%s/enabled", bug), map[string]bool{"enabled": false}, http.StatusOK, nil)
	env.admin.must(t, http.MethodPut, p.path("/workflows/%s/default", bug), nil, http.StatusOK, nil)
}

func TestTaskWithDeletedTypeIsRefused(t *testing.T) {
	t.Parallel()
	p := newProject(t)
	// Tasks given a type while it is deleted get a 4xx, never a 500.
	for round := 0; round < 5; round++ {
		var tt taskTypeBody
		env.admin.must(t, http.MethodPost, p.path("/task-types"), map[string]any{"name": fmt.Sprintf("Doomed %d", round)}, http.StatusCreated, &tt)
		target := env.admin.createTask(t, p, map[string]any{})
		var wg sync.WaitGroup
		check := func(what string, status int, res []byte, ok ...int) {
			if !slices.Contains(ok, status) {
				t.Errorf("%s: %d %s", what, status, res)
			}
		}
		for i := 0; i < 10; i++ {
			wg.Add(2)
			go func() {
				defer wg.Done()
				status, res := env.admin.call(http.MethodPost, p.path("/tasks"), map[string]any{"title": "x", "task_type_id": tt.ID.String()})
				check("create", status, res, http.StatusCreated, http.StatusBadRequest, http.StatusConflict)
			}()
			go func() {
				defer wg.Done()
				status, res := env.admin.call(http.MethodPatch, p.path("/tasks/%d", target.TaskNumber), map[string]any{"task_type_id": tt.ID.String()})
				check("update", status, res, http.StatusOK, http.StatusBadRequest, http.StatusConflict)
			}()
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			status, res := env.admin.call(http.MethodDelete, p.path("/task-types/%s", tt.ID), nil)
			check("delete type", status, res, http.StatusNoContent, http.StatusConflict)
		}()
		wg.Wait()
	}
}

func TestRemapRacesDefaultSwap(t *testing.T) {
	t.Parallel()
	p := newProject(t)
	s := stateIDs(t, p)
	var all []uuid.UUID
	for _, id := range s {
		all = append(all, id)
	}

	// Two enabled workflows that use every state, so neither guard refuses. D has the
	// lower id: swapping to T locks D then T, the order a NULL→T remap must not invert.
	a := p.createWorkflow(t, "A", linearGraph(all...))
	b := p.createWorkflow(t, "B", linearGraph(all...))
	d, tw := a, b
	if strings.Compare(b.String(), a.String()) < 0 {
		d, tw = b, a
	}
	for _, id := range []uuid.UUID{d, tw} {
		env.admin.must(t, http.MethodPut, p.path("/workflows/%s/enabled", id), map[string]bool{"enabled": true}, http.StatusOK, nil)
	}

	const n = 10
	types := make([]uuid.UUID, n)
	for i := range types {
		var tt taskTypeBody
		env.admin.must(t, http.MethodPost, p.path("/task-types"), map[string]any{"name": fmt.Sprintf("Type %d", i)}, http.StatusCreated, &tt)
		types[i] = tt.ID
		env.admin.createTask(t, p, map[string]any{"task_type_id": tt.ID.String(), "state_id": all[0].String()})
	}

	ok := func(what string, status int, res []byte) {
		if status == http.StatusOK || (status == http.StatusConflict && strings.Contains(string(res), "workflow does not use")) {
			return
		}
		t.Errorf("%s: %d %s", what, status, res)
	}
	for round := 0; round < 3; round++ {
		env.admin.must(t, http.MethodPut, p.path("/workflows/%s/default", d), nil, http.StatusOK, nil)
		for _, id := range types {
			env.admin.must(t, http.MethodPatch, p.path("/task-types/%s", id), map[string]any{"workflow_id": nil}, http.StatusOK, nil)
		}
		var wg sync.WaitGroup
		for i := 0; i < n; i++ {
			wg.Add(2)
			go func(typeID uuid.UUID) {
				defer wg.Done()
				status, res := env.admin.call(http.MethodPatch, p.path("/task-types/%s", typeID), map[string]any{"workflow_id": tw})
				ok("remap", status, res)
			}(types[i])
			go func(target uuid.UUID) {
				defer wg.Done()
				status, res := env.admin.call(http.MethodPut, p.path("/workflows/%s/default", target), nil)
				ok("set default", status, res)
			}([]uuid.UUID{tw, d}[i%2])
		}
		wg.Wait()
	}
}

// typedFixture is a project with Story and Bug types, each mapped to an enabled
// workflow of its own, and an unconfigured default workflow.
type typedFixture struct {
	p                  project
	s                  map[string]uuid.UUID
	def, story, bug    uuid.UUID
	storyType, bugType taskTypeBody
}

// storyGraph is Todo→Review→Done, starting in Todo.
func storyGraph(s map[string]uuid.UUID) map[string]any {
	return linearGraph(s["Todo"], s["Review"], s["Done"])
}

// bugGraph is Todo→Done, starting in Todo; Done requires a due date.
func bugGraph(s map[string]uuid.UUID) map[string]any {
	return map[string]any{
		"states": []map[string]any{
			{"state_id": s["Todo"], "is_entry": true},
			{"state_id": s["Done"], "requires_due_date": true},
		},
		"transitions": []map[string]any{{"from_state_id": s["Todo"], "to_state_id": s["Done"]}},
	}
}

// newTypedFixture builds the fixture; nil graphs take storyGraph and bugGraph.
func newTypedFixture(t *testing.T, story, bug func(map[string]uuid.UUID) map[string]any) typedFixture {
	t.Helper()
	if story == nil {
		story = storyGraph
	}
	if bug == nil {
		bug = bugGraph
	}
	f := typedFixture{p: newProject(t)}
	f.s = stateIDs(t, f.p)
	// The first workflow becomes the default; it stays unconfigured.
	f.def = f.p.createWorkflow(t, "Default", nil)
	f.story = f.p.createWorkflow(t, "Story", story(f.s))
	f.bug = f.p.createWorkflow(t, "Bug", bug(f.s))
	for _, id := range []uuid.UUID{f.story, f.bug} {
		env.admin.must(t, http.MethodPut, f.p.path("/workflows/%s/enabled", id), map[string]bool{"enabled": true}, http.StatusOK, nil)
	}
	env.admin.must(t, http.MethodPost, f.p.path("/task-types"), map[string]any{"name": "Story"}, http.StatusCreated, &f.storyType)
	env.admin.must(t, http.MethodPost, f.p.path("/task-types"), map[string]any{"name": "Bug"}, http.StatusCreated, &f.bugType)
	env.admin.must(t, http.MethodPatch, f.p.path("/task-types/%s", f.storyType.ID), map[string]any{"workflow_id": f.story}, http.StatusOK, nil)
	env.admin.must(t, http.MethodPatch, f.p.path("/task-types/%s", f.bugType.ID), map[string]any{"workflow_id": f.bug}, http.StatusOK, nil)
	return f
}

// newTask creates a task of the given type (nil: untyped) in state.
func (f typedFixture) newTask(t *testing.T, tt *taskTypeBody, state string) task {
	t.Helper()
	body := map[string]any{"state_id": f.s[state].String()}
	if tt != nil {
		body["task_type_id"] = tt.ID.String()
	}
	return env.admin.createTask(t, f.p, body)
}

func (f typedFixture) expectState(t *testing.T, num int, state string) {
	t.Helper()
	if got := env.admin.getTask(t, f.p, num); got.StateID != f.s[state] {
		t.Fatalf("task %d in %q, want %q", num, got.StateName, state)
	}
}

func TestTaskFollowsItsTypesWorkflow(t *testing.T) {
	t.Parallel()
	f := newTypedFixture(t, nil, nil)
	story := f.newTask(t, &f.storyType, "Todo")
	bug := f.newTask(t, &f.bugType, "Todo")

	expectError(t, env.admin, http.MethodPatch, f.p.path("/tasks/%d", story.TaskNumber), map[string]any{"state_id": f.s["Done"]},
		http.StatusUnprocessableEntity, `\"Story\"`)
	env.admin.expect(t, http.MethodPatch, f.p.path("/tasks/%d", bug.TaskNumber), map[string]any{"state_id": f.s["Done"], "due_date": time.Now().Add(72 * time.Hour)}, http.StatusOK)
	f.expectState(t, story.TaskNumber, "Todo")
	f.expectState(t, bug.TaskNumber, "Done")
}

func TestRulesComeFromTheTasksOwnWorkflow(t *testing.T) {
	t.Parallel()
	// Both workflows reach Done; only the Bug workflow requires a due date there.
	f := newTypedFixture(t, nil, nil)
	story := f.newTask(t, &f.storyType, "Todo")
	bug := f.newTask(t, &f.bugType, "Todo")

	env.admin.expect(t, http.MethodPatch, f.p.path("/tasks/%d", story.TaskNumber), map[string]any{"state_id": f.s["Review"]}, http.StatusOK)
	env.admin.expect(t, http.MethodPatch, f.p.path("/tasks/%d", story.TaskNumber), map[string]any{"state_id": f.s["Done"]}, http.StatusOK)
	expectError(t, env.admin, http.MethodPatch, f.p.path("/tasks/%d", bug.TaskNumber), map[string]any{"state_id": f.s["Done"]},
		http.StatusUnprocessableEntity, "add a due date")
	f.expectState(t, story.TaskNumber, "Done")
	f.expectState(t, bug.TaskNumber, "Todo")
}

func TestAutoEdgeFiresOnlyForItsWorkflow(t *testing.T) {
	t.Parallel()
	// The Bug workflow uses Review too, with a manual edge out of it.
	f := newTypedFixture(t, nil, func(s map[string]uuid.UUID) map[string]any {
		return linearGraph(s["Todo"], s["Review"], s["Done"])
	})
	story := f.newTask(t, &f.storyType, "Todo")
	bug := f.newTask(t, &f.bugType, "Todo")
	for _, tk := range []task{story, bug} {
		env.admin.expect(t, http.MethodPatch, f.p.path("/tasks/%d", tk.TaskNumber), map[string]any{"state_id": f.s["Review"]}, http.StatusOK)
	}

	// Saving an automatic Review→Done edge in Story catches up Story tasks only.
	env.admin.must(t, http.MethodPut, f.p.path("/workflows/%s", f.story), map[string]any{
		"states": []map[string]any{
			{"state_id": f.s["Todo"], "is_entry": true},
			{"state_id": f.s["Review"]},
			{"state_id": f.s["Done"]},
		},
		"transitions": []map[string]any{
			{"from_state_id": f.s["Todo"], "to_state_id": f.s["Review"]},
			{"from_state_id": f.s["Review"], "to_state_id": f.s["Done"], "is_auto": true, "required_state_ids": []uuid.UUID{f.s["Todo"], f.s["Review"]}},
		},
	}, http.StatusOK, nil)
	f.expectState(t, story.TaskNumber, "Done")
	f.expectState(t, bug.TaskNumber, "Review")
}

func TestAutoEdgeRefusalNamesTheWorkflow(t *testing.T) {
	t.Parallel()
	// Review→Done is automatic and waits for Done itself, so it never fires here.
	f := newTypedFixture(t, func(s map[string]uuid.UUID) map[string]any {
		return map[string]any{
			"states": []map[string]any{
				{"state_id": s["Todo"], "is_entry": true},
				{"state_id": s["Review"]},
				{"state_id": s["Done"]},
			},
			"transitions": []map[string]any{
				{"from_state_id": s["Todo"], "to_state_id": s["Review"]},
				{"from_state_id": s["Review"], "to_state_id": s["Done"], "is_auto": true, "required_state_ids": []uuid.UUID{s["Done"]}},
			},
		}
	}, nil)
	story := f.newTask(t, &f.storyType, "Todo")
	env.admin.expect(t, http.MethodPatch, f.p.path("/tasks/%d", story.TaskNumber), map[string]any{"state_id": f.s["Review"]}, http.StatusOK)
	expectError(t, env.admin, http.MethodPatch, f.p.path("/tasks/%d", story.TaskNumber), map[string]any{"state_id": f.s["Done"]},
		http.StatusUnprocessableEntity, `the \"Story\" workflow moves tasks from \"Review\" to \"Done\" automatically`)
}

func TestChangingTypeNeedsAStateOfTheNewWorkflow(t *testing.T) {
	t.Parallel()
	f := newTypedFixture(t, nil, nil)
	story := f.newTask(t, &f.storyType, "Todo")
	env.admin.expect(t, http.MethodPatch, f.p.path("/tasks/%d", story.TaskNumber), map[string]any{"state_id": f.s["Review"]}, http.StatusOK)

	// The Bug workflow has no Review.
	expectError(t, env.admin, http.MethodPatch, f.p.path("/tasks/%d", story.TaskNumber), map[string]any{"task_type_id": f.bugType.ID},
		http.StatusUnprocessableEntity, `the \"Bug\" workflow does not use the state \"Review\"; pick one of its start states`)
	// Done is in it, but is not a start state.
	expectError(t, env.admin, http.MethodPatch, f.p.path("/tasks/%d", story.TaskNumber), map[string]any{"task_type_id": f.bugType.ID, "state_id": f.s["Done"], "due_date": time.Now().Add(72 * time.Hour)},
		http.StatusUnprocessableEntity, `\"Done\" is not a start state of the \"Bug\" workflow; pick one of its start states`)
	if got := getTypedTask(t, env.admin, f.p, story.TaskNumber); got.TaskType == nil || got.TaskType.ID != f.storyType.ID {
		t.Fatalf("refused type change still applied: %+v", got.TaskType)
	}

	// With a start state of the new workflow it goes through: Review→Todo is no Story edge, and that's fine.
	var changed typedTask
	env.admin.must(t, http.MethodPatch, f.p.path("/tasks/%d", story.TaskNumber), map[string]any{"task_type_id": f.bugType.ID, "state_id": f.s["Todo"]}, http.StatusOK, &changed)
	if changed.TaskType == nil || changed.TaskType.ID != f.bugType.ID {
		t.Fatalf("task_type after change = %+v", changed.TaskType)
	}
	f.expectState(t, story.TaskNumber, "Todo")

	// A disabled workflow takes any state.
	other := f.newTask(t, &f.storyType, "Todo")
	env.admin.expect(t, http.MethodPatch, f.p.path("/tasks/%d", other.TaskNumber), map[string]any{"state_id": f.s["Review"]}, http.StatusOK)
	env.admin.must(t, http.MethodPut, f.p.path("/workflows/%s/enabled", f.bug), map[string]bool{"enabled": false}, http.StatusOK, nil)
	env.admin.expect(t, http.MethodPatch, f.p.path("/tasks/%d", other.TaskNumber), map[string]any{"task_type_id": f.bugType.ID}, http.StatusOK)

	// No type: the unconfigured default enforces nothing.
	env.admin.must(t, http.MethodPut, f.p.path("/workflows/%s/enabled", f.bug), map[string]bool{"enabled": true}, http.StatusOK, nil)
	third := f.newTask(t, &f.storyType, "Todo")
	env.admin.expect(t, http.MethodPatch, f.p.path("/tasks/%d", third.TaskNumber), map[string]any{"state_id": f.s["Review"]}, http.StatusOK)
	env.admin.expect(t, http.MethodPatch, f.p.path("/tasks/%d", third.TaskNumber), map[string]any{"task_type_id": nil}, http.StatusOK)
	f.expectState(t, third.TaskNumber, "Review")
}

func TestUntypedTaskUsesDefaultWorkflow(t *testing.T) {
	t.Parallel()
	f := newTypedFixture(t, nil, nil)
	env.admin.must(t, http.MethodPut, f.p.path("/workflows/%s", f.def), linearGraph(f.s["Todo"], f.s["Done"]), http.StatusOK, nil)
	env.admin.must(t, http.MethodPut, f.p.path("/workflows/%s/enabled", f.def), map[string]bool{"enabled": true}, http.StatusOK, nil)

	untyped := f.newTask(t, nil, "Todo")
	expectError(t, env.admin, http.MethodPatch, f.p.path("/tasks/%d", untyped.TaskNumber), map[string]any{"state_id": f.s["Review"]},
		http.StatusUnprocessableEntity, `\"Default\"`)
	// A Story task follows its own workflow, which has Todo→Review.
	story := f.newTask(t, &f.storyType, "Todo")
	env.admin.expect(t, http.MethodPatch, f.p.path("/tasks/%d", story.TaskNumber), map[string]any{"state_id": f.s["Review"]}, http.StatusOK)
}

func TestDefaultWorkflowKeepsOldRules(t *testing.T) {
	t.Parallel()
	f := newTypedFixture(t, nil, nil)
	due := time.Now().Add(72 * time.Hour)
	env.admin.must(t, http.MethodPut, f.p.path("/workflow"), map[string]any{
		"states": []map[string]any{
			{"state_id": f.s["Todo"], "is_entry": true},
			{"state_id": f.s["Review"]},
			{"state_id": f.s["Done"], "requires_due_date": true},
		},
		"transitions": []map[string]any{
			{"from_state_id": f.s["Todo"], "to_state_id": f.s["Review"]},
			{"from_state_id": f.s["Review"], "to_state_id": f.s["Done"]},
		},
	}, http.StatusOK, nil)
	env.admin.must(t, http.MethodPut, f.p.path("/workflow/enabled"), map[string]bool{"enabled": true}, http.StatusOK, nil)

	// Entry states, edges and required fields, as for a project with one workflow.
	expectError(t, env.admin, http.MethodPost, f.p.path("/tasks"), map[string]any{"title": "x", "state_id": f.s["Review"]},
		http.StatusUnprocessableEntity, `the \"Default\" workflow does not allow new tasks to start in \"Review\"`)
	a := f.newTask(t, nil, "Todo")
	expectError(t, env.admin, http.MethodPatch, f.p.path("/tasks/%d", a.TaskNumber), map[string]any{"state_id": f.s["Done"]},
		http.StatusUnprocessableEntity, `the \"Default\" workflow does not allow moving from \"Todo\" to \"Done\"`)
	env.admin.expect(t, http.MethodPatch, f.p.path("/tasks/%d", a.TaskNumber), map[string]any{"state_id": f.s["Review"]}, http.StatusOK)
	expectError(t, env.admin, http.MethodPatch, f.p.path("/tasks/%d", a.TaskNumber), map[string]any{"state_id": f.s["Done"]},
		http.StatusUnprocessableEntity, "add a due date")
	env.admin.expect(t, http.MethodPatch, f.p.path("/tasks/%d", a.TaskNumber), map[string]any{"state_id": f.s["Done"], "due_date": due}, http.StatusOK)

	// Saving an automatic edge through the old endpoint catches up untyped tasks, and
	// leaves a Story task parked in the same state alone.
	b := f.newTask(t, nil, "Todo")
	env.admin.expect(t, http.MethodPatch, f.p.path("/tasks/%d", b.TaskNumber), map[string]any{"state_id": f.s["Review"]}, http.StatusOK)
	story := f.newTask(t, &f.storyType, "Todo")
	env.admin.expect(t, http.MethodPatch, f.p.path("/tasks/%d", story.TaskNumber), map[string]any{"state_id": f.s["Review"]}, http.StatusOK)
	env.admin.must(t, http.MethodPut, f.p.path("/workflow"), map[string]any{
		"states": []map[string]any{
			{"state_id": f.s["Todo"], "is_entry": true},
			{"state_id": f.s["Review"]},
			{"state_id": f.s["Done"]},
		},
		"transitions": []map[string]any{
			{"from_state_id": f.s["Todo"], "to_state_id": f.s["Review"]},
			{"from_state_id": f.s["Review"], "to_state_id": f.s["Done"], "is_auto": true, "required_state_ids": []uuid.UUID{f.s["Todo"], f.s["Review"]}},
		},
	}, http.StatusOK, nil)
	f.expectState(t, b.TaskNumber, "Done")
	f.expectState(t, story.TaskNumber, "Review")
}

func TestMoveMapsTypeByName(t *testing.T) {
	t.Parallel()
	f := newTypedFixture(t, nil, nil)
	dst := newProject(t)
	ds := stateIDs(t, dst)
	// dst's default starts tasks in Todo; its "bug" type starts them in Review.
	dstDefault := dst.createWorkflow(t, "Default", linearGraph(ds["Todo"], ds["Done"]))
	triage := dst.createWorkflow(t, "Triage", linearGraph(ds["Review"], ds["Done"]))
	for _, id := range []uuid.UUID{dstDefault, triage} {
		env.admin.must(t, http.MethodPut, dst.path("/workflows/%s/enabled", id), map[string]bool{"enabled": true}, http.StatusOK, nil)
	}
	var dstBug taskTypeBody
	env.admin.must(t, http.MethodPost, dst.path("/task-types"), map[string]any{"name": "bug", "workflow_id": triage}, http.StatusCreated, &dstBug)

	bug := f.newTask(t, &f.bugType, "Todo")
	// A Story subtask: dst has no such type, so it lands untyped, in the default's start state.
	env.admin.createTask(t, f.p, map[string]any{"title": "child", "state_id": f.s["Todo"].String(), "task_type_id": f.storyType.ID.String(), "parent_task_number": bug.TaskNumber})

	var moved task
	env.admin.must(t, http.MethodPost, f.p.path("/tasks/%d/move", bug.TaskNumber), map[string]string{"target_project_key": dst.Key}, http.StatusOK, &moved)
	if got := env.admin.getTask(t, dst, moved.TaskNumber); got.StateID != ds["Review"] {
		t.Fatalf("moved bug in %q, want Review", got.StateName)
	}
	if got := getTypedTask(t, env.admin, dst, moved.TaskNumber); got.TaskType == nil || got.TaskType.Name != "bug" || got.TaskType.ID != dstBug.ID {
		t.Fatalf("moved bug task_type = %+v", got.TaskType)
	}

	var children []task
	env.admin.must(t, http.MethodGet, dst.path("/tasks/%d/subtasks", moved.TaskNumber), nil, http.StatusOK, &children)
	if len(children) != 1 {
		t.Fatalf("subtasks after move = %+v", children)
	}
	if children[0].StateID != ds["Todo"] {
		t.Fatalf("moved subtask in %q, want Todo", children[0].StateName)
	}
	if got := getTypedTask(t, env.admin, dst, children[0].TaskNumber); got.TaskType != nil {
		t.Fatalf("moved subtask task_type = %+v, want none", got.TaskType)
	}
}

func TestCreateTaskChecksTypesEntryState(t *testing.T) {
	t.Parallel()
	f := newTypedFixture(t, nil, nil)
	expectError(t, env.admin, http.MethodPost, f.p.path("/tasks"), map[string]any{"title": "x", "state_id": f.s["Review"], "task_type_id": f.bugType.ID},
		http.StatusUnprocessableEntity, `the \"Bug\" workflow does not allow new tasks to start in \"Review\"`)
	expectError(t, env.admin, http.MethodPost, f.p.path("/tasks"), map[string]any{"title": "x", "state_id": f.s["Review"], "task_type_id": f.storyType.ID},
		http.StatusUnprocessableEntity, `\"Story\"`)
	// Untyped tasks follow the unconfigured default, so anything goes.
	f.newTask(t, nil, "Review")
	f.newTask(t, &f.bugType, "Todo")
}

func TestCreateTypedTaskWithoutStateUsesEntryState(t *testing.T) {
	t.Parallel()
	// The Bug workflow starts only in Review, not in the project default (Todo).
	f := newTypedFixture(t, nil, func(s map[string]uuid.UUID) map[string]any {
		return map[string]any{
			"states": []map[string]any{
				{"state_id": s["Review"], "is_entry": true},
				{"state_id": s["Done"]},
			},
			"transitions": []map[string]any{
				{"from_state_id": s["Review"], "to_state_id": s["Done"]},
			},
		}
	})
	typed := env.admin.createTask(t, f.p, map[string]any{"title": "x", "task_type_id": f.bugType.ID.String()})
	f.expectState(t, typed.TaskNumber, "Review")
	untyped := env.admin.createTask(t, f.p, map[string]any{"title": "y"})
	f.expectState(t, untyped.TaskNumber, "Backlog")
}

func TestTypeChangeCannotBypassStartStates(t *testing.T) {
	t.Parallel()
	f := newTypedFixture(t, nil, nil)
	story := f.newTask(t, &f.storyType, "Todo")
	env.admin.expect(t, http.MethodPatch, f.p.path("/tasks/%d", story.TaskNumber), map[string]any{"state_id": f.s["Review"]}, http.StatusOK)
	// Clear the type (the default workflow is unenforced), move freely, set the type back.
	env.admin.expect(t, http.MethodPatch, f.p.path("/tasks/%d", story.TaskNumber), map[string]any{"task_type_id": nil}, http.StatusOK)
	env.admin.expect(t, http.MethodPatch, f.p.path("/tasks/%d", story.TaskNumber), map[string]any{"state_id": f.s["Done"]}, http.StatusOK)
	expectError(t, env.admin, http.MethodPatch, f.p.path("/tasks/%d", story.TaskNumber), map[string]any{"task_type_id": f.storyType.ID},
		http.StatusUnprocessableEntity, `\"Done\" is not a start state of the \"Story\" workflow; pick one of its start states`)
	f.expectState(t, story.TaskNumber, "Done")
	// A start state in the same PATCH is fine.
	env.admin.expect(t, http.MethodPatch, f.p.path("/tasks/%d", story.TaskNumber), map[string]any{"task_type_id": f.storyType.ID, "state_id": f.s["Todo"]}, http.StatusOK)
}

func TestTypeChangeWithinSameWorkflowKeepsState(t *testing.T) {
	t.Parallel()
	f := newTypedFixture(t, nil, nil)
	var second taskTypeBody
	env.admin.must(t, http.MethodPost, f.p.path("/task-types"), map[string]any{"name": "Epic"}, http.StatusCreated, &second)
	env.admin.must(t, http.MethodPatch, f.p.path("/task-types/%s", second.ID), map[string]any{"workflow_id": f.story}, http.StatusOK, nil)
	story := f.newTask(t, &f.storyType, "Todo")
	env.admin.expect(t, http.MethodPatch, f.p.path("/tasks/%d", story.TaskNumber), map[string]any{"state_id": f.s["Review"]}, http.StatusOK)
	env.admin.expect(t, http.MethodPatch, f.p.path("/tasks/%d", story.TaskNumber), map[string]any{"task_type_id": second.ID}, http.StatusOK)
	f.expectState(t, story.TaskNumber, "Review")
}

// TestRequiredFieldsFollowTheTasksWorkflow checks that the ways into a state that
// requires fields use the workflow of the task's type, not the project's default
// (left unconfigured here, so it would let everything through).
func TestRequiredFieldsFollowTheTasksWorkflow(t *testing.T) {
	t.Parallel()
	// Story: Todo→Review, then on to Done by itself once the task has a due date and an assignee.
	f := newTypedFixture(t, func(s map[string]uuid.UUID) map[string]any {
		return map[string]any{
			"states": []map[string]any{
				{"state_id": s["Todo"], "is_entry": true},
				{"state_id": s["Review"]},
				{"state_id": s["Done"], "requires_due_date": true, "requires_assignee": true},
			},
			"transitions": []map[string]any{
				{"from_state_id": s["Todo"], "to_state_id": s["Review"]},
				{"from_state_id": s["Review"], "to_state_id": s["Done"], "is_auto": true, "required_state_ids": []uuid.UUID{s["Todo"], s["Review"]}},
			},
		}
	}, nil)
	due := time.Now().Add(72 * time.Hour)

	// The automatic move waits for both fields, whichever comes last.
	assignedLast := f.newTask(t, &f.storyType, "Todo")
	datedLast := f.newTask(t, &f.storyType, "Todo")
	for _, tk := range []task{assignedLast, datedLast} {
		env.admin.expect(t, http.MethodPatch, f.p.path("/tasks/%d", tk.TaskNumber), map[string]any{"state_id": f.s["Review"]}, http.StatusOK)
		f.expectState(t, tk.TaskNumber, "Review")
	}
	env.admin.expect(t, http.MethodPatch, f.p.path("/tasks/%d", assignedLast.TaskNumber), map[string]any{"due_date": due}, http.StatusOK)
	f.expectState(t, assignedLast.TaskNumber, "Review")
	env.admin.must(t, http.MethodPost, f.p.path("/tasks/%d/assignees", assignedLast.TaskNumber), map[string]any{"user_id": env.admin.User.ID}, http.StatusCreated, nil)
	f.expectState(t, assignedLast.TaskNumber, "Done")

	env.admin.must(t, http.MethodPost, f.p.path("/tasks/%d/assignees", datedLast.TaskNumber), map[string]any{"user_id": env.admin.User.ID}, http.StatusCreated, nil)
	f.expectState(t, datedLast.TaskNumber, "Review")
	env.admin.expect(t, http.MethodPatch, f.p.path("/tasks/%d", datedLast.TaskNumber), map[string]any{"due_date": due}, http.StatusOK)
	f.expectState(t, datedLast.TaskNumber, "Done")

	// A move lands a task in the start state of its type's workflow in the target
	// project, and that state's required fields apply; untyped tasks follow the
	// target's unconfigured default.
	dst := newTypedFixture(t, nil, func(s map[string]uuid.UUID) map[string]any {
		return map[string]any{
			"states":      []map[string]any{{"state_id": s["Todo"], "is_entry": true, "requires_due_date": true}},
			"transitions": []map[string]any{},
		}
	})
	bug := env.admin.createTask(t, f.p, map[string]any{"title": "bug", "task_type_id": f.bugType.ID.String()})
	expectError(t, env.admin, http.MethodPost, f.p.path("/tasks/%d/move", bug.TaskNumber), map[string]string{"target_project_key": dst.p.Key},
		http.StatusUnprocessableEntity, "add a due date")
	untyped := env.admin.createTask(t, f.p, map[string]any{"title": "untyped"})
	env.admin.expect(t, http.MethodPost, f.p.path("/tasks/%d/move", untyped.TaskNumber), map[string]string{"target_project_key": dst.p.Key}, http.StatusOK)

	// A type change that keeps the state runs no on-enter actions, so a start state
	// that assigns on entry does not stand in for the assignee it requires.
	g := newTypedFixture(t, nil, func(s map[string]uuid.UUID) map[string]any {
		return map[string]any{
			"states": []map[string]any{
				{"state_id": s["Todo"], "is_entry": true, "requires_assignee": true, "add_assignees": []uuid.UUID{env.admin.User.ID}},
			},
			"transitions": []map[string]any{},
		}
	})
	story := g.newTask(t, &g.storyType, "Todo")
	expectError(t, env.admin, http.MethodPatch, g.p.path("/tasks/%d", story.TaskNumber), map[string]any{"task_type_id": g.bugType.ID},
		http.StatusUnprocessableEntity, "add an assignee")
	env.admin.must(t, http.MethodPost, g.p.path("/tasks/%d/assignees", story.TaskNumber), map[string]any{"user_id": env.admin.User.ID}, http.StatusCreated, nil)
	env.admin.expect(t, http.MethodPatch, g.p.path("/tasks/%d", story.TaskNumber), map[string]any{"task_type_id": g.bugType.ID}, http.StatusOK)
	// Created straight into that state, the on-enter action counts.
	g.newTask(t, &g.bugType, "Todo")
}

func TestTypeChangeWithinSameWorkflowChecksTheMove(t *testing.T) {
	t.Parallel()
	f := newTypedFixture(t, nil, nil)
	var epic taskTypeBody
	env.admin.must(t, http.MethodPost, f.p.path("/task-types"), map[string]any{"name": "Epic", "workflow_id": f.story}, http.StatusCreated, &epic)

	// Story and Epic both follow the Story workflow, which has no Todo→Done edge.
	story := f.newTask(t, &f.storyType, "Todo")
	expectError(t, env.admin, http.MethodPatch, f.p.path("/tasks/%d", story.TaskNumber), map[string]any{"task_type_id": epic.ID, "state_id": f.s["Done"]},
		http.StatusUnprocessableEntity, `the \"Story\" workflow does not allow moving from \"Todo\" to \"Done\"`)
	f.expectState(t, story.TaskNumber, "Todo")
	if got := getTypedTask(t, env.admin, f.p, story.TaskNumber); got.TaskType == nil || got.TaskType.ID != f.storyType.ID {
		t.Fatalf("refused type change still applied: %+v", got.TaskType)
	}
	env.admin.expect(t, http.MethodPatch, f.p.path("/tasks/%d", story.TaskNumber), map[string]any{"task_type_id": epic.ID, "state_id": f.s["Review"]}, http.StatusOK)
	f.expectState(t, story.TaskNumber, "Review")

	// An untyped task and a type with no workflow of its own both follow the default.
	env.admin.must(t, http.MethodPut, f.p.path("/workflows/%s", f.def), linearGraph(f.s["Todo"], f.s["Review"], f.s["Done"]), http.StatusOK, nil)
	env.admin.must(t, http.MethodPut, f.p.path("/workflows/%s/enabled", f.def), map[string]bool{"enabled": true}, http.StatusOK, nil)
	var chore taskTypeBody
	env.admin.must(t, http.MethodPost, f.p.path("/task-types"), map[string]any{"name": "Chore"}, http.StatusCreated, &chore)
	untyped := f.newTask(t, nil, "Todo")
	expectError(t, env.admin, http.MethodPatch, f.p.path("/tasks/%d", untyped.TaskNumber), map[string]any{"task_type_id": chore.ID, "state_id": f.s["Done"]},
		http.StatusUnprocessableEntity, `the \"Default\" workflow does not allow moving from \"Todo\" to \"Done\"`)
	f.expectState(t, untyped.TaskNumber, "Todo")
	env.admin.expect(t, http.MethodPatch, f.p.path("/tasks/%d", untyped.TaskNumber), map[string]any{"task_type_id": chore.ID, "state_id": f.s["Review"]}, http.StatusOK)
	f.expectState(t, untyped.TaskNumber, "Review")
}

func TestTypeChangeWithinSameWorkflowSkipsRequiredFields(t *testing.T) {
	t.Parallel()
	f := newTypedFixture(t, nil, nil)
	var epic taskTypeBody
	env.admin.must(t, http.MethodPost, f.p.path("/task-types"), map[string]any{"name": "Epic", "workflow_id": f.story}, http.StatusCreated, &epic)
	story := f.newTask(t, &f.storyType, "Todo")
	env.admin.expect(t, http.MethodPatch, f.p.path("/tasks/%d", story.TaskNumber), map[string]any{"state_id": f.s["Review"]}, http.StatusOK)

	// Review starts requiring an assignee after the task got there.
	env.admin.must(t, http.MethodPut, f.p.path("/workflows/%s", f.story), map[string]any{
		"states": []map[string]any{
			{"state_id": f.s["Todo"], "is_entry": true},
			{"state_id": f.s["Review"], "requires_assignee": true},
			{"state_id": f.s["Done"]},
		},
		"transitions": []map[string]any{
			{"from_state_id": f.s["Todo"], "to_state_id": f.s["Review"]},
			{"from_state_id": f.s["Review"], "to_state_id": f.s["Done"]},
		},
	}, http.StatusOK, nil)

	// The task stays in Review in the same workflow, so it is not moving anywhere.
	env.admin.expect(t, http.MethodPatch, f.p.path("/tasks/%d", story.TaskNumber), map[string]any{"task_type_id": epic.ID}, http.StatusOK)
	f.expectState(t, story.TaskNumber, "Review")
	if got := getTypedTask(t, env.admin, f.p, story.TaskNumber); got.TaskType == nil || got.TaskType.ID != epic.ID {
		t.Fatalf("task_type after change = %+v", got.TaskType)
	}
}

func TestMoveResponseCarriesTaskType(t *testing.T) {
	t.Parallel()
	f := newTypedFixture(t, nil, nil)
	dst := newProject(t)
	var dstBug taskTypeBody
	env.admin.must(t, http.MethodPost, dst.path("/task-types"), map[string]any{"name": "Bug"}, http.StatusCreated, &dstBug)
	bug := f.newTask(t, &f.bugType, "Todo")

	var moved typedTask
	env.admin.must(t, http.MethodPost, f.p.path("/tasks/%d/move", bug.TaskNumber), map[string]string{"target_project_key": dst.Key}, http.StatusOK, &moved)
	if moved.TaskType == nil || moved.TaskType.ID != dstBug.ID || moved.TaskType.Name != "Bug" {
		t.Fatalf("move response task_type = %+v, want %s", moved.TaskType, dstBug.ID)
	}
}

// duringTx sends req while a transaction made by setup is open on its own connection,
// and commits that transaction once req has finished or has waited a second for it.
func duringTx(t *testing.T, setup func(pgx.Tx) error, req func() (int, []byte)) (int, []byte) {
	t.Helper()
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, env.dbURL)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if err := setup(tx); err != nil {
		t.Fatal(err)
	}
	type result struct {
		status int
		body   []byte
	}
	done := make(chan result, 1)
	go func() {
		status, body := req()
		done <- result{status, body}
	}()
	var r result
	select {
	case r = <-done:
	case <-time.After(time.Second):
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if r.status == 0 {
		r = <-done
	}
	return r.status, r.body
}

// remapTx points a task type at another workflow, as a remap that passed its guard does.
func remapTx(typeID, workflowID uuid.UUID) func(pgx.Tx) error {
	return func(tx pgx.Tx) error {
		ctx := context.Background()
		if _, err := tx.Exec(ctx, `SELECT 1 FROM task_types WHERE id = $1 FOR UPDATE`, typeID); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE task_types SET workflow_id = $2 WHERE id = $1`, typeID, workflowID)
		return err
	}
}

// TestTaskWritesWaitForTypeRemapAndDefaultSwap checks that a task's workflow is read
// after a concurrent remap of its type, or a default swap, has committed, so neither
// can strand the task in a state its workflow does not use.
func TestTaskWritesWaitForTypeRemapAndDefaultSwap(t *testing.T) {
	t.Parallel()
	f := newTypedFixture(t, nil, nil)
	triage := f.p.createWorkflow(t, "Triage", linearGraph(f.s["Review"], f.s["Done"]))
	env.admin.must(t, http.MethodPut, f.p.path("/workflows/%s/enabled", triage), map[string]bool{"enabled": true}, http.StatusOK, nil)
	newType := func(name string) taskTypeBody {
		var tt taskTypeBody
		env.admin.must(t, http.MethodPost, f.p.path("/task-types"), map[string]any{"name": name, "workflow_id": f.story}, http.StatusCreated, &tt)
		return tt
	}

	// A state change: Todo→Review is a Story edge, but Triage does not use Todo.
	moving := newType("Moving")
	tk := f.newTask(t, &moving, "Todo")
	status, body := duringTx(t, remapTx(moving.ID, triage), func() (int, []byte) {
		return env.admin.call(http.MethodPatch, f.p.path("/tasks/%d", tk.TaskNumber), map[string]any{"state_id": f.s["Review"]})
	})
	if status != http.StatusUnprocessableEntity {
		t.Fatalf("state change during remap: got %d %s, want 422", status, body)
	}
	f.expectState(t, tk.TaskNumber, "Todo")

	// A type change onto a type being remapped.
	changing := newType("Changing")
	untyped := f.newTask(t, nil, "Todo")
	status, body = duringTx(t, remapTx(changing.ID, triage), func() (int, []byte) {
		return env.admin.call(http.MethodPatch, f.p.path("/tasks/%d", untyped.TaskNumber), map[string]any{"task_type_id": changing.ID})
	})
	if status != http.StatusUnprocessableEntity {
		t.Fatalf("type change during remap: got %d %s, want 422", status, body)
	}
	if got := getTypedTask(t, env.admin, f.p, untyped.TaskNumber); got.TaskType != nil {
		t.Fatalf("refused type change still applied: %+v", got.TaskType)
	}

	// A create of a type being remapped.
	creating := newType("Creating")
	status, body = duringTx(t, remapTx(creating.ID, triage), func() (int, []byte) {
		return env.admin.call(http.MethodPost, f.p.path("/tasks"), map[string]any{"title": "x", "task_type_id": creating.ID, "state_id": f.s["Todo"]})
	})
	if status != http.StatusUnprocessableEntity {
		t.Fatalf("create during remap: got %d %s, want 422", status, body)
	}

	// Clearing the type while Triage becomes the default.
	story := f.newTask(t, &f.storyType, "Todo")
	status, body = duringTx(t, func(tx pgx.Tx) error {
		ctx := context.Background()
		if _, err := tx.Exec(ctx, `SELECT id FROM workflows WHERE project_id = $1 ORDER BY id FOR UPDATE`, f.p.ID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE workflows SET is_default = FALSE WHERE project_id = $1 AND is_default`, f.p.ID); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE workflows SET is_default = TRUE WHERE id = $1`, triage)
		return err
	}, func() (int, []byte) {
		return env.admin.call(http.MethodPatch, f.p.path("/tasks/%d", story.TaskNumber), map[string]any{"task_type_id": nil})
	})
	if status != http.StatusUnprocessableEntity {
		t.Fatalf("clearing the type during a default swap: got %d %s, want 422", status, body)
	}
	if got := getTypedTask(t, env.admin, f.p, story.TaskNumber); got.TaskType == nil || got.TaskType.ID != f.storyType.ID {
		t.Fatalf("refused type change still applied: %+v", got.TaskType)
	}
}
