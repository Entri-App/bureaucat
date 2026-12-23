//go:build integration

package integration

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestSavingAutoTransitionAdvancesParkedTasks(t *testing.T) {
	t.Parallel()
	p := newProject(t)
	alice := newUser(t)
	p.addMember(t, alice, "member")

	var states []struct {
		ID uuid.UUID `json:"id"`
	}
	env.admin.must(t, http.MethodGet, p.path("/states"), nil, http.StatusOK, &states)
	if len(states) < 3 {
		t.Fatalf("need 3 states, project has %d", len(states))
	}
	entry, review, done := states[0].ID, states[1].ID, states[2].ID

	graph := func(auto bool) map[string]any {
		transitions := []map[string]any{{"from_state_id": entry, "to_state_id": review}}
		if auto {
			transitions = append(transitions, map[string]any{
				"from_state_id": review, "to_state_id": done, "is_auto": true, "required_state_ids": []uuid.UUID{entry, review},
			})
		}
		return map[string]any{
			"states": []map[string]any{
				{"state_id": entry, "is_entry": true},
				{"state_id": review},
				{"state_id": done},
			},
			"transitions": transitions,
		}
	}
	env.admin.must(t, http.MethodPut, p.path("/workflow"), graph(false), http.StatusOK, nil)
	env.admin.must(t, http.MethodPut, p.path("/workflow/enabled"), map[string]bool{"enabled": true}, http.StatusOK, nil)

	tk := alice.createTask(t, p, map[string]any{"state_id": entry.String()})
	alice.must(t, http.MethodPatch, p.path("/tasks/%d", tk.TaskNumber), map[string]any{"state_id": review.String()}, http.StatusOK, nil)
	if got := alice.getTask(t, p, tk.TaskNumber); got.StateID != review {
		t.Fatalf("task in %s before the auto edge exists, want %s", got.StateID, review)
	}

	env.admin.must(t, http.MethodPut, p.path("/workflow"), graph(true), http.StatusOK, nil)
	if got := alice.getTask(t, p, tk.TaskNumber); got.StateID != done {
		t.Fatalf("parked task in %s after saving the auto edge, want %s", got.StateID, done)
	}
}

func TestMoveInFiresSatisfiedAutoTransition(t *testing.T) {
	t.Parallel()
	src, dst := newProject(t), newProject(t)

	var states []struct {
		ID uuid.UUID `json:"id"`
	}
	env.admin.must(t, http.MethodGet, dst.path("/states"), nil, http.StatusOK, &states)
	if len(states) < 2 {
		t.Fatalf("need 2 states, project has %d", len(states))
	}
	entry, next := states[0].ID, states[1].ID
	env.admin.must(t, http.MethodPut, dst.path("/workflow"), map[string]any{
		"states": []map[string]any{{"state_id": entry, "is_entry": true}, {"state_id": next}},
		"transitions": []map[string]any{{
			"from_state_id": entry, "to_state_id": next, "is_auto": true, "required_state_ids": []uuid.UUID{entry},
		}},
	}, http.StatusOK, nil)
	env.admin.must(t, http.MethodPut, dst.path("/workflow/enabled"), map[string]bool{"enabled": true}, http.StatusOK, nil)

	tk := env.admin.createTask(t, src, map[string]any{})
	var moved task
	env.admin.must(t, http.MethodPost, src.path("/tasks/%d/move", tk.TaskNumber), map[string]string{"target_project_key": dst.Key}, http.StatusOK, &moved)
	if got := env.admin.getTask(t, dst, moved.TaskNumber); got.StateID != next {
		t.Fatalf("moved-in task in %s, want auto-advanced to %s", got.StateID, next)
	}
}

func TestWorkflowStateRequiresDueDate(t *testing.T) {
	t.Parallel()
	p := newProject(t)
	conn := newGitHubConnection(t, p)
	done := completedState(t, p)
	due := time.Now().Add(72 * time.Hour)

	tk := env.admin.createTask(t, p, map[string]any{})
	start := tk.StateID
	env.admin.must(t, http.MethodPut, p.path("/workflow"), map[string]any{
		"states": []map[string]any{
			{"state_id": start, "is_entry": true},
			{"state_id": done, "is_entry": true, "requires_due_date": true},
		},
		"transitions": []map[string]any{{"from_state_id": start, "to_state_id": done}},
	}, http.StatusOK, nil)
	env.admin.must(t, http.MethodPut, p.path("/workflow/enabled"), map[string]bool{"enabled": true}, http.StatusOK, nil)

	var wf struct {
		States []struct {
			StateID         uuid.UUID `json:"state_id"`
			RequiresDueDate bool      `json:"requires_due_date"`
		} `json:"states"`
	}
	env.admin.must(t, http.MethodGet, p.path("/workflow"), nil, http.StatusOK, &wf)
	for _, s := range wf.States {
		if s.RequiresDueDate != (s.StateID == done) {
			t.Fatalf("state %s requires due date = %v", s.StateID, s.RequiresDueDate)
		}
	}

	// Moving in needs a due date, which the same change may set.
	env.admin.expect(t, http.MethodPatch, p.path("/tasks/%d", tk.TaskNumber), map[string]any{"state_id": done}, http.StatusUnprocessableEntity)
	other := env.admin.createTask(t, p, map[string]any{})
	env.admin.expect(t, http.MethodPatch, p.path("/tasks/%d", other.TaskNumber), map[string]any{"state_id": done, "due_date": due}, http.StatusOK)

	// So does starting there.
	env.admin.expect(t, http.MethodPost, p.path("/tasks"), map[string]any{"title": "No due date", "state_id": done}, http.StatusUnprocessableEntity)
	env.admin.createTask(t, p, map[string]any{"state_id": done, "due_date": due})

	// Git auto-close is held to it too, and records why it could not move the task.
	env.admin.must(t, http.MethodPut, p.path("/git/settings"), map[string]any{"auto_close": true, "close_state_id": done}, http.StatusOK, nil)
	sendGitHubPR(t, conn, githubEvent{Number: 9, Title: fmt.Sprintf("%s-%d", p.Key, tk.TaskNumber), Branch: "b", State: "closed", Merged: true, At: time.Now()})
	if got := env.admin.getTask(t, p, tk.TaskNumber); got.StateID == done {
		t.Fatal("auto-close moved a task without a due date")
	}
	var settings struct {
		Errors []struct {
			TaskID  string `json:"task_id"`
			Message string `json:"message"`
		} `json:"errors"`
	}
	env.admin.must(t, http.MethodGet, p.path("/git/settings"), nil, http.StatusOK, &settings)
	if len(settings.Errors) != 1 || settings.Errors[0].TaskID != tk.TaskID {
		t.Fatalf("want one auto-close error for %s, got %+v", tk.TaskID, settings.Errors)
	}
}

func TestWorkflowStateRequiresAssigneeAndEstimate(t *testing.T) {
	t.Parallel()
	p := newProject(t)
	var states []struct {
		ID uuid.UUID `json:"id"`
	}
	env.admin.must(t, http.MethodGet, p.path("/states"), nil, http.StatusOK, &states)
	if len(states) < 3 {
		t.Fatalf("need 3 states, project has %d", len(states))
	}
	entry, review, done := states[0].ID, states[1].ID, states[2].ID
	env.admin.must(t, http.MethodPut, p.path("/workflow"), map[string]any{
		"states": []map[string]any{
			{"state_id": entry, "is_entry": true},
			{"state_id": review},
			{"state_id": done, "is_entry": true, "requires_assignee": true, "requires_estimate": true},
		},
		"transitions": []map[string]any{
			{"from_state_id": entry, "to_state_id": review},
			{"from_state_id": entry, "to_state_id": done},
			// Leaving review moves the task on by itself, unless done's fields are missing.
			{"from_state_id": review, "to_state_id": done, "is_auto": true, "required_state_ids": []uuid.UUID{entry, review}},
		},
	}, http.StatusOK, nil)
	env.admin.must(t, http.MethodPut, p.path("/workflow/enabled"), map[string]bool{"enabled": true}, http.StatusOK, nil)

	var wf struct {
		States []struct {
			StateID          uuid.UUID `json:"state_id"`
			RequiresAssignee bool      `json:"requires_assignee"`
			RequiresEstimate bool      `json:"requires_estimate"`
		} `json:"states"`
	}
	env.admin.must(t, http.MethodGet, p.path("/workflow"), nil, http.StatusOK, &wf)
	for _, s := range wf.States {
		if s.RequiresAssignee != (s.StateID == done) || s.RequiresEstimate != (s.StateID == done) {
			t.Fatalf("state %s requires assignee %v, estimate %v", s.StateID, s.RequiresAssignee, s.RequiresEstimate)
		}
	}

	// Moving in needs both; the refusal names what is missing.
	tk := env.admin.createTask(t, p, map[string]any{"state_id": entry})
	status, body := env.admin.call(http.MethodPatch, p.path("/tasks/%d", tk.TaskNumber), map[string]any{"state_id": done})
	if status != http.StatusUnprocessableEntity || !strings.Contains(string(body), "add an assignee and an estimate") {
		t.Fatalf("move without both = %d %s", status, body)
	}
	// The same change may set the estimate; the assignee is still missing.
	status, body = env.admin.call(http.MethodPatch, p.path("/tasks/%d", tk.TaskNumber), map[string]any{"state_id": done, "estimate": 3})
	if status != http.StatusUnprocessableEntity || !strings.Contains(string(body), "add an assignee before") {
		t.Fatalf("move without an assignee = %d %s", status, body)
	}
	env.admin.must(t, http.MethodPost, p.path("/tasks/%d/assignees", tk.TaskNumber), map[string]any{"user_id": env.admin.User.ID}, http.StatusCreated, nil)
	env.admin.expect(t, http.MethodPatch, p.path("/tasks/%d", tk.TaskNumber), map[string]any{"state_id": done, "estimate": 3}, http.StatusOK)
	// Clearing the estimate once inside stays allowed.
	env.admin.expect(t, http.MethodPatch, p.path("/tasks/%d", tk.TaskNumber), map[string]any{"estimate": nil}, http.StatusOK)

	// Starting there needs both too.
	env.admin.expect(t, http.MethodPost, p.path("/tasks"), map[string]any{"title": "Bare", "state_id": done}, http.StatusUnprocessableEntity)
	env.admin.createTask(t, p, map[string]any{"state_id": done, "estimate": 2, "assignees": []string{env.admin.User.ID.String()}})

	// An automatic move holds the task back until the fields are there.
	held := env.admin.createTask(t, p, map[string]any{"state_id": entry})
	env.admin.expect(t, http.MethodPatch, p.path("/tasks/%d", held.TaskNumber), map[string]any{"state_id": review}, http.StatusOK)
	if got := env.admin.getTask(t, p, held.TaskNumber); got.StateID != review {
		t.Fatalf("auto-advance moved a task without an assignee or estimate into %s", got.StateID)
	}
}
