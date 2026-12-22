package jiraimport

import (
	"encoding/json"
	"testing"
	"time"

	"bureaucat/internal/activity"
	"bureaucat/internal/auth"

	"github.com/google/uuid"
)

func historyTestLoad() (*projectLoad, map[string]uuid.UUID) {
	ids := map[string]uuid.UUID{
		"todo": uuid.New(), "doing": uuid.New(), "admin": uuid.New(), "ada": uuid.New(), "bo": uuid.New(), "bug": uuid.New(),
	}
	l := &loader{
		adminID: ids["admin"],
		users:   map[string]uuid.UUID{"acc-ada": ids["ada"], "acc-bo": ids["bo"]},
		people: map[uuid.UUID]person{
			ids["ada"]: {Username: "ada", FirstName: "Ada", LastName: "Lovelace"},
			ids["bo"]:  {Username: "bo", FirstName: "Bo", LastName: "Dev"},
		},
		site: &Site{Fields: SiteFields{StoryPoints: []string{"customfield_10016"}, StartDate: "customfield_10015"}},
		now:  time.Date(2026, 12, 18, 0, 0, 0, 0, time.UTC),
	}
	pl := &projectLoad{
		loader:      l,
		states:      map[string]uuid.UUID{"1": ids["todo"], "3": ids["doing"]},
		stateNames:  map[string]string{"1": "To Do", "3": "In Progress"},
		labels:      map[string]uuid.UUID{"bug": ids["bug"]},
		labelColors: map[string]string{"bug": "#EF4444"},
	}
	return pl, ids
}

func TestIssueHistoryRows(t *testing.T) {
	pl, ids := historyTestLoad()
	day := func(d int) time.Time { return time.Date(2026, 1, d, 9, 0, 0, 0, time.UTC) }
	is := &Issue{
		Key: "DB-7", Summary: "Fix login", StatusID: "3", PriorityName: "High", ReporterID: "acc-ada", Created: day(1),
		History: []Change{
			{AuthorID: "acc-bo", Created: day(2), Items: []ChangeItem{
				{Field: "status", From: "1", FromString: "To Do", To: "3", ToString: "In Progress"},
				{Field: "resolution", To: "10000", ToString: "Done"},
				{Field: "assignee", From: "acc-ada", To: "acc-bo"},
			}},
			{AuthorID: "acc-gone", Created: day(3), Items: []ChangeItem{
				{Field: "labels", FromString: "bug old", ToString: "bug new"},
				{Field: "priority", FromString: "Medium", ToString: "High"},
				{Field: "duedate", To: "2026-02-01"},
				{Field: "Story Points", FieldID: "customfield_10016", From: "3", To: "5"},
				{Field: "Link", ToString: "This work item is blocked by DB-2"},
				{Field: "Link", ToString: "This work item relates to DB-3"},
				{Field: "Sprint", ToString: "Sprint 4"},
				{Field: "status", From: "3", FromString: "In Progress", To: "99", ToString: "Archived"},
			}},
		},
	}
	rows := pl.issueHistory(is, map[string]string{"DB-2": "Session store"})

	type want struct{ typ, field string }
	wants := []want{
		{"task_created", ""}, {"state_changed", ""}, {"assignee_removed", ""}, {"assignee_added", ""},
		{"label_removed", ""}, {"label_added", ""}, {"task_updated", "priority"}, {"task_updated", "due_date"},
		{"task_updated", "estimate"}, {"blocker_added", "blocked_by"}, {"task_updated", "Link"},
		{"task_updated", "Sprint"}, {"state_changed", ""},
	}
	if len(rows) != len(wants) {
		t.Fatalf("got %d rows, want %d: %+v", len(rows), len(wants), rows)
	}
	for i, w := range wants {
		field := ""
		if rows[i].field != nil {
			field = *rows[i].field
		}
		if rows[i].typ != w.typ || field != w.field {
			t.Fatalf("row %d = %s %q, want %s %q", i, rows[i].typ, field, w.typ, w.field)
		}
	}

	js := func(v any) string { return string(jsonValue(v)) }
	if got := js(rows[0].new); got != `{"description":null,"priority":2,"state_id":"`+ids["todo"].String()+`","title":"Fix login"}` {
		t.Fatalf("created = %s (must start in the first change's From status and priority)", got)
	}
	if rows[0].actor != ids["ada"] || rows[1].actor != ids["bo"] || rows[4].actor != ids["admin"] {
		t.Fatalf("actors = %v %v %v; unknown authors fall back to the admin", rows[0].actor, rows[1].actor, rows[4].actor)
	}
	if got := js(rows[1].new); got != `{"name":"In Progress","state_id":"`+ids["doing"].String()+`"}` {
		t.Fatalf("state change = %s", got)
	}
	if got := js(rows[3].new); got != `{"first_name":"Bo","last_name":"Dev","user_id":"`+ids["bo"].String()+`","username":"bo"}` || rows[3].old != nil {
		t.Fatalf("assignee added = %s old %v", got, rows[3].old)
	}
	if got := js(rows[4].old); got != `{"color":"#8B5CF6","name":"old"}` && got != `{"color":"`+jiraLabelColor+`","name":"old"}` {
		t.Fatalf("removed label = %s", got)
	}
	if got := js(rows[7].old) + js(rows[7].new); got != `null"2026-02-01T00:00:00Z"` {
		t.Fatalf("due date = %s", got)
	}
	if got := js(rows[9].new); got != `{"task_id":"DB-2","title":"Session store"}` {
		t.Fatalf("blocker = %s", got)
	}
	if got := js(rows[12].new); got != `{"name":"Archived"}` {
		t.Fatalf("status without a state = %s, want name only", got)
	}
}

func TestWorkTypeChangeIsLabelSwap(t *testing.T) {
	pl, _ := historyTestLoad()
	change := func(from, to string) []historyRow {
		return pl.changeRows(ChangeItem{Field: "issuetype", FromString: from, ToString: to}, uuid.Nil, time.Now(), nil)
	}
	rows := change("Bug", "Task")
	if len(rows) != 2 || rows[0].typ != "label_removed" || rows[1].typ != "label_added" {
		t.Fatalf("Bug -> Task = %+v", rows)
	}
	if got := string(jsonValue(rows[0].old)); got != `{"color":"#EF4444","name":"Bug"}` {
		t.Fatalf("removed type label = %s", got)
	}
	if rows := change("Task", "Task"); len(rows) != 0 {
		t.Fatalf("same type must log nothing, got %+v", rows)
	}
	if rows := change("Sub-task", "Bug"); len(rows) != 1 || rows[0].typ != "label_added" {
		t.Fatalf("subtask -> Bug = %+v, want only Bug added", rows)
	}
}

func TestHistoryChecksumsChain(t *testing.T) {
	taskID := uuid.New()
	actor := uuid.New()
	field := "title"
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	old, new := jsonValue("a"), jsonValue("b")
	first := activity.Checksum(auth.ViaWeb, activity.SeedChecksum, taskID, "task_updated", actor, &field, old, new, at)
	// What the database gives back (re-encoded JSON, UTC) must hash the same.
	var v any
	_ = json.Unmarshal(new, &v)
	again, _ := json.Marshal(v)
	if activity.Checksum(auth.ViaWeb, activity.SeedChecksum, taskID, "task_updated", actor, &field, old, again, at.In(time.FixedZone("IST", 19800))) != first {
		t.Fatal("checksum changed with JSON re-encoding or time zone")
	}
}
