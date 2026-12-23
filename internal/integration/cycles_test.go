//go:build integration

package integration

import (
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
)

// TestCycleCarryOver checks that a task in a cycle that has ended can join another
// cycle, and that the ended cycle keeps it as history.
func TestCycleCarryOver(t *testing.T) {
	t.Parallel()
	p := newProject(t)
	day := func(d int) string { return time.Now().AddDate(0, 0, d).Format("2006-01-02") }
	newCycle := func(title string, from, to int) uuid.UUID {
		var c struct {
			ID uuid.UUID `json:"id"`
		}
		env.admin.must(t, http.MethodPost, p.path("/cycles"), map[string]any{"title": title, "start_date": day(from), "end_date": day(to)}, http.StatusCreated, &c)
		return c.ID
	}
	ended, current, next := newCycle("Ended", -20, -7), newCycle("Current", -6, 7), newCycle("Next", 8, 21)
	add := func(cycle uuid.UUID, tk task) {
		env.admin.must(t, http.MethodPost, p.path("/cycles/%s/tasks", cycle), map[string]any{"task_ids": []uuid.UUID{tk.ID}}, http.StatusOK, nil)
	}
	cycleTasks := func(cycle uuid.UUID) []string {
		var rows []struct {
			TaskID string `json:"task_id"`
		}
		env.admin.must(t, http.MethodGet, p.path("/cycles/%s/tasks", cycle), nil, http.StatusOK, &rows)
		ids := make([]string, len(rows))
		for i, r := range rows {
			ids[i] = r.TaskID
		}
		return ids
	}
	pickable := func(tk task) bool {
		var rows []struct {
			ID uuid.UUID `json:"id"`
		}
		env.admin.must(t, http.MethodGet, p.path("/cycles/unassigned-tasks?limit=100"), nil, http.StatusOK, &rows)
		for _, r := range rows {
			if r.ID == tk.ID {
				return true
			}
		}
		return false
	}
	type taskCycles struct {
		CycleID    *uuid.UUID `json:"cycle_id"`
		PastCycles []struct {
			ID    uuid.UUID `json:"id"`
			Title string    `json:"title"`
		} `json:"past_cycles"`
	}
	get := func(tk task) taskCycles {
		var out taskCycles
		env.admin.must(t, http.MethodGet, p.path("/tasks/%d", tk.TaskNumber), nil, http.StatusOK, &out)
		return out
	}

	carried := env.admin.createTask(t, p, map[string]any{})
	add(ended, carried)
	if !pickable(carried) {
		t.Fatal("a task whose cycle has ended should be offered for another cycle")
	}
	add(current, carried)
	if got := get(carried); got.CycleID == nil || *got.CycleID != current || len(got.PastCycles) != 1 || got.PastCycles[0].ID != ended {
		t.Fatalf("carried task cycles = %+v", got)
	}
	if ids := cycleTasks(ended); len(ids) != 1 || ids[0] != carried.TaskID {
		t.Fatalf("the ended cycle should keep the carried task, has %v", ids)
	}

	// A cycle that has not ended still holds its task: adding it elsewhere changes nothing.
	if pickable(carried) {
		t.Fatal("a task in a running cycle should not be offered")
	}
	add(next, carried)
	if got := get(carried); *got.CycleID != current || len(cycleTasks(next)) != 0 {
		t.Fatalf("task moved out of a running cycle: %+v", got)
	}

	// Removing it from its current cycle keeps its history.
	env.admin.must(t, http.MethodDelete, p.path("/cycles/%s/tasks/%s", current, carried.ID), nil, http.StatusOK, nil)
	if got := get(carried); got.CycleID != nil || len(got.PastCycles) != 1 {
		t.Fatalf("after removal cycles = %+v", got)
	}
}
