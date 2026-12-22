//go:build integration

package integration

import (
	"fmt"
	"net/http"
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
