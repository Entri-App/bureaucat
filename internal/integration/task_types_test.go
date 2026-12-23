//go:build integration

package integration

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

type taskTypeBody struct {
	ID         uuid.UUID  `json:"id"`
	Name       string     `json:"name"`
	Color      string     `json:"color"`
	Position   int        `json:"position"`
	WorkflowID *uuid.UUID `json:"workflow_id"`
	TaskCount  int        `json:"task_count"`
}

type typedTask struct {
	TaskNumber int `json:"task_number"`
	TaskType   *struct {
		ID    uuid.UUID `json:"id"`
		Name  string    `json:"name"`
		Color string    `json:"color"`
	} `json:"task_type"`
}

func getTypedTask(t *testing.T, c *client, p project, num int) typedTask {
	t.Helper()
	var tk typedTask
	c.must(t, http.MethodGet, p.path("/tasks/%d", num), nil, http.StatusOK, &tk)
	return tk
}

func TestTaskTypeCRUD(t *testing.T) {
	t.Parallel()
	p := newProject(t)

	var bug taskTypeBody
	env.admin.must(t, http.MethodPost, p.path("/task-types"), map[string]any{"name": "Bug", "color": "#ef4444"}, http.StatusCreated, &bug)
	if bug.Name != "Bug" || bug.Color != "#ef4444" {
		t.Fatalf("created %+v", bug)
	}

	var list []taskTypeBody
	env.admin.must(t, http.MethodGet, p.path("/task-types"), nil, http.StatusOK, &list)
	if len(list) != 1 || list[0].ID != bug.ID || list[0].TaskCount != 0 {
		t.Fatalf("list = %+v", list)
	}

	env.admin.expect(t, http.MethodPost, p.path("/task-types"), map[string]any{"name": "bug"}, http.StatusConflict)

	var renamed taskTypeBody
	env.admin.must(t, http.MethodPatch, p.path("/task-types/%s", bug.ID), map[string]any{"name": "Defect"}, http.StatusOK, &renamed)
	if renamed.Name != "Defect" || renamed.Color != "#ef4444" {
		t.Fatalf("renamed %+v", renamed)
	}

	env.admin.expect(t, http.MethodDelete, p.path("/task-types/%s", bug.ID), nil, http.StatusNoContent)
	env.admin.must(t, http.MethodGet, p.path("/task-types"), nil, http.StatusOK, &list)
	if len(list) != 0 {
		t.Fatalf("list after delete = %+v", list)
	}
}

func TestTaskTypeOnTasks(t *testing.T) {
	t.Parallel()
	p := newProject(t)
	other := newProject(t)

	var bug, foreign taskTypeBody
	env.admin.must(t, http.MethodPost, p.path("/task-types"), map[string]any{"name": "Bug", "color": "#ef4444"}, http.StatusCreated, &bug)
	env.admin.must(t, http.MethodPost, other.path("/task-types"), map[string]any{"name": "Bug"}, http.StatusCreated, &foreign)

	var created typedTask
	env.admin.must(t, http.MethodPost, p.path("/tasks"), map[string]any{"title": "typed", "task_type_id": bug.ID.String()}, http.StatusCreated, &created)
	if created.TaskType == nil || created.TaskType.Name != "Bug" {
		t.Fatalf("created task_type = %+v", created.TaskType)
	}
	if got := getTypedTask(t, env.admin, p, created.TaskNumber); got.TaskType == nil || got.TaskType.Name != "Bug" || got.TaskType.Color != "#ef4444" {
		t.Fatalf("get task_type = %+v", got.TaskType)
	}

	// An untouched type survives an unrelated update.
	env.admin.must(t, http.MethodPatch, p.path("/tasks/%d", created.TaskNumber), map[string]any{"title": "renamed"}, http.StatusOK, nil)
	if got := getTypedTask(t, env.admin, p, created.TaskNumber); got.TaskType == nil {
		t.Fatal("task_type dropped by an unrelated update")
	}

	// A type from another project is refused on update and on create.
	env.admin.expect(t, http.MethodPatch, p.path("/tasks/%d", created.TaskNumber), map[string]any{"task_type_id": foreign.ID.String()}, http.StatusBadRequest)
	env.admin.expect(t, http.MethodPost, p.path("/tasks"), map[string]any{"title": "x", "task_type_id": foreign.ID.String()}, http.StatusBadRequest)

	// The list endpoint carries the type too.
	var page struct {
		Tasks []typedTask `json:"tasks"`
	}
	env.admin.must(t, http.MethodGet, p.path("/tasks"), nil, http.StatusOK, &page)
	if len(page.Tasks) != 1 || page.Tasks[0].TaskType == nil || page.Tasks[0].TaskType.Name != "Bug" {
		t.Fatalf("list tasks = %+v", page.Tasks)
	}

	var cleared typedTask
	env.admin.must(t, http.MethodPatch, p.path("/tasks/%d", created.TaskNumber), map[string]any{"task_type_id": nil}, http.StatusOK, &cleared)
	if cleared.TaskType != nil {
		t.Fatalf("task_type after null = %+v", cleared.TaskType)
	}
	if got := getTypedTask(t, env.admin, p, created.TaskNumber); got.TaskType != nil {
		t.Fatalf("task_type after reload = %+v", got.TaskType)
	}

	var set typedTask
	env.admin.must(t, http.MethodPatch, p.path("/tasks/%d", created.TaskNumber), map[string]any{"task_type_id": bug.ID.String()}, http.StatusOK, &set)
	if set.TaskType == nil || set.TaskType.ID != bug.ID {
		t.Fatalf("task_type after set = %+v", set.TaskType)
	}
}

func TestTaskTypeDeleteInUse(t *testing.T) {
	t.Parallel()
	p := newProject(t)
	var bug taskTypeBody
	env.admin.must(t, http.MethodPost, p.path("/task-types"), map[string]any{"name": "Bug"}, http.StatusCreated, &bug)
	env.admin.createTask(t, p, map[string]any{"task_type_id": bug.ID.String()})

	status, body := env.admin.call(http.MethodDelete, p.path("/task-types/%s", bug.ID), nil)
	if status != http.StatusConflict || !strings.Contains(string(body), "1 task") {
		t.Fatalf("delete in use: %d %s", status, body)
	}
	var list []taskTypeBody
	env.admin.must(t, http.MethodGet, p.path("/task-types"), nil, http.StatusOK, &list)
	if len(list) != 1 || list[0].TaskCount != 1 {
		t.Fatalf("list = %+v", list)
	}
}

func TestTaskTypeAdminOnly(t *testing.T) {
	t.Parallel()
	p := newProject(t)
	alice := newUser(t)
	p.addMember(t, alice, "member")

	alice.expect(t, http.MethodPost, p.path("/task-types"), map[string]any{"name": "Bug"}, http.StatusForbidden)
	alice.expect(t, http.MethodGet, p.path("/task-types"), nil, http.StatusOK)
}

func TestTaskTypeChangeIsLogged(t *testing.T) {
	t.Parallel()
	p := newProject(t)
	var bug taskTypeBody
	env.admin.must(t, http.MethodPost, p.path("/task-types"), map[string]any{"name": "Bug"}, http.StatusCreated, &bug)
	tk := env.admin.createTask(t, p, map[string]any{})
	env.admin.must(t, http.MethodPatch, p.path("/tasks/%d", tk.TaskNumber), map[string]any{"task_type_id": bug.ID.String()}, http.StatusOK, nil)

	status, body := env.admin.call(http.MethodGet, p.path("/tasks/%d/activity", tk.TaskNumber), nil)
	if status != http.StatusOK || !strings.Contains(string(body), "task_type_changed") {
		t.Fatalf("activity: %d %s", status, body)
	}
}

func TestTaskTypeInCycleAndModuleLists(t *testing.T) {
	t.Parallel()
	p := newProject(t)

	var bug taskTypeBody
	env.admin.must(t, http.MethodPost, p.path("/task-types"), map[string]any{"name": "Bug", "color": "#ef4444"}, http.StatusCreated, &bug)
	typed := env.admin.createTask(t, p, map[string]any{"task_type_id": bug.ID.String()})
	plain := env.admin.createTask(t, p, map[string]any{})

	var cycle, module struct {
		ID uuid.UUID `json:"id"`
	}
	env.admin.must(t, http.MethodPost, p.path("/cycles"), map[string]any{
		"title":      "C",
		"start_date": time.Now().AddDate(0, 0, -1).Format("2006-01-02"),
		"end_date":   time.Now().AddDate(0, 0, 7).Format("2006-01-02"),
	}, http.StatusCreated, &cycle)
	env.admin.must(t, http.MethodPost, p.path("/modules"), map[string]any{"title": "M"}, http.StatusCreated, &module)
	body := map[string]any{"task_ids": []uuid.UUID{typed.ID, plain.ID}}
	env.admin.must(t, http.MethodPost, p.path("/cycles/%s/tasks", cycle.ID), body, http.StatusOK, nil)
	env.admin.must(t, http.MethodPost, p.path("/modules/%s/tasks", module.ID), body, http.StatusOK, nil)

	check := func(what, path string) {
		var rows []struct {
			ID       uuid.UUID `json:"id"`
			TaskType *struct {
				ID   uuid.UUID `json:"id"`
				Name string    `json:"name"`
			} `json:"task_type"`
		}
		env.admin.must(t, http.MethodGet, path, nil, http.StatusOK, &rows)
		if len(rows) != 2 {
			t.Fatalf("%s: %d rows", what, len(rows))
		}
		for _, r := range rows {
			switch r.ID {
			case typed.ID:
				if r.TaskType == nil || r.TaskType.ID != bug.ID || r.TaskType.Name != "Bug" {
					t.Fatalf("%s: typed task_type = %+v", what, r.TaskType)
				}
			case plain.ID:
				if r.TaskType != nil {
					t.Fatalf("%s: untyped task_type = %+v", what, r.TaskType)
				}
			}
		}
	}
	check("cycle", p.path("/cycles/%s/tasks", cycle.ID))
	check("module", p.path("/modules/%s/tasks", module.ID))
}

func TestTaskTypeInSubtaskList(t *testing.T) {
	t.Parallel()
	p := newProject(t)

	var bug taskTypeBody
	env.admin.must(t, http.MethodPost, p.path("/task-types"), map[string]any{"name": "Bug", "color": "#ef4444"}, http.StatusCreated, &bug)
	parent := env.admin.createTask(t, p, map[string]any{})
	typed := env.admin.createTask(t, p, map[string]any{"task_type_id": bug.ID.String(), "parent_task_number": parent.TaskNumber})
	plain := env.admin.createTask(t, p, map[string]any{"parent_task_number": parent.TaskNumber})

	var rows []struct {
		ID       uuid.UUID `json:"id"`
		TaskType *struct {
			ID   uuid.UUID `json:"id"`
			Name string    `json:"name"`
		} `json:"task_type"`
	}
	env.admin.must(t, http.MethodGet, p.path("/tasks/%d/subtasks", parent.TaskNumber), nil, http.StatusOK, &rows)
	if len(rows) != 2 {
		t.Fatalf("%d subtasks", len(rows))
	}
	for _, r := range rows {
		switch r.ID {
		case typed.ID:
			if r.TaskType == nil || r.TaskType.ID != bug.ID || r.TaskType.Name != "Bug" {
				t.Fatalf("typed subtask task_type = %+v", r.TaskType)
			}
		case plain.ID:
			if r.TaskType != nil {
				t.Fatalf("untyped subtask task_type = %+v", r.TaskType)
			}
		default:
			t.Fatalf("unexpected subtask %s", r.ID)
		}
	}
}
