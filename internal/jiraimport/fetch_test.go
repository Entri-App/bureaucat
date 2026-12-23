package jiraimport

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// fakeJira serves a one-project site: ENG with three issues over two search pages,
// one long comment thread, one attachment and a board with a sprint.
type fakeJira struct {
	t          *testing.T
	srv        *httptest.Server
	searches   atomic.Int32
	rateLimits atomic.Int32 // remaining 429 answers before the first search succeeds
	// usageStatus, when set, is the HTTP status of the issue type usage endpoint.
	usageStatus int
	usageCalls  atomic.Int32
	// extraType adds an Epic whose statuses match no workflow.
	extraType bool
}

func newFakeJira(t *testing.T) *fakeJira {
	f := &fakeJira{t: t}
	f.rateLimits.Store(1)
	mux := http.NewServeMux()
	user := func(id, name, email string) map[string]any {
		return map[string]any{"accountId": id, "displayName": name, "emailAddress": email, "active": true, "accountType": "atlassian"}
	}
	reply := func(w http.ResponseWriter, v any) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(v)
	}
	mux.HandleFunc("GET /rest/api/3/field", func(w http.ResponseWriter, r *http.Request) {
		reply(w, []map[string]any{
			{"id": "customfield_10026", "name": "Story Points", "custom": true, "schema": map[string]any{"type": "number"}},
			{"id": "customfield_10020", "name": "Sprint", "custom": true, "schema": map[string]any{"type": "array", "custom": "com.pyxis.greenhopper.jira:gh-sprint"}},
			{"id": "customfield_10015", "name": "Start date", "custom": true, "schema": map[string]any{"type": "date"}},
			{"id": "customfield_10031", "name": "QA / Tester", "custom": true, "schema": map[string]any{"type": "array", "custom": "com.atlassian.jira.plugin.system.customfieldtypes:multiuserpicker"}},
			{"id": "customfield_10106", "name": "Release Note Visibility", "custom": true, "schema": map[string]any{"type": "array", "custom": "com.atlassian.jira.plugin.system.customfieldtypes:multiselect"}},
			{"id": "customfield_10025", "name": "[CHART] Time in Status", "custom": true, "schema": map[string]any{"type": "any", "custom": "com.atlassian.jira.ext.charting:timeinstatus"}},
		})
	})
	mux.HandleFunc("GET /rest/api/3/project/search", func(w http.ResponseWriter, r *http.Request) {
		reply(w, map[string]any{"isLast": true, "values": []any{
			map[string]any{"id": "1", "key": "ENG", "name": "Engineering", "description": "Main", "lead": user("u1", "Ada Lead", "ada@example.com")},
			map[string]any{"id": "2", "key": "OPS", "name": "Ops"},
		}})
	})
	mux.HandleFunc("GET /rest/api/3/project/ENG/statuses", func(w http.ResponseWriter, r *http.Request) {
		st := func(id, name, cat string) map[string]any {
			return map[string]any{"id": id, "name": name, "statusCategory": map[string]any{"key": cat}}
		}
		main := []any{st("10", "To Do", "new"), st("11", "In Progress", "indeterminate"), st("12", "Done", "done")}
		bugs := []any{st("10", "To Do", "new"), st("13", "Won't Fix", "done")}
		types := []any{
			map[string]any{"id": "1", "name": "Story", "subtask": false, "statuses": main},
			map[string]any{"id": "2", "name": "Task", "subtask": false, "statuses": main},
			map[string]any{"id": "3", "name": "Bug", "subtask": false, "statuses": bugs},
		}
		if f.extraType {
			types = append(types, map[string]any{"id": "4", "name": "Epic", "subtask": false, "statuses": []any{st("10", "To Do", "new"), st("12", "Done", "done")}})
		}
		reply(w, types)
	})
	mux.HandleFunc("GET /rest/api/3/project/ENG/components", func(w http.ResponseWriter, r *http.Request) {
		reply(w, []any{map[string]any{"name": "API"}})
	})
	mux.HandleFunc("GET /rest/api/3/project/ENG/version", func(w http.ResponseWriter, r *http.Request) {
		reply(w, map[string]any{"isLast": true, "values": []any{
			map[string]any{"id": "500", "name": "v1.0", "released": true, "releaseDate": "2026-10-01"},
		}})
	})
	mux.HandleFunc("GET /rest/agile/1.0/board", func(w http.ResponseWriter, r *http.Request) {
		reply(w, map[string]any{"isLast": true, "values": []any{
			map[string]any{"id": 7, "name": "ENG board", "type": "scrum", "location": map[string]any{"projectKey": "ENG"}},
			map[string]any{"id": 8, "name": "Elsewhere", "type": "kanban", "location": map[string]any{"projectKey": "OPS"}},
		}})
	})
	mux.HandleFunc("GET /rest/agile/1.0/board/7/configuration", func(w http.ResponseWriter, r *http.Request) {
		col := func(name string, ids ...string) map[string]any {
			var st []any
			for _, id := range ids {
				st = append(st, map[string]any{"id": id})
			}
			return map[string]any{"name": name, "statuses": st}
		}
		reply(w, map[string]any{"filter": map[string]any{"id": "900"}, "columnConfig": map[string]any{"columns": []any{col("Todo", "10"), col("Doing", "11"), col("Done", "12", "13")}}})
	})
	mux.HandleFunc("GET /rest/api/3/filter/900", func(w http.ResponseWriter, r *http.Request) {
		reply(w, map[string]any{"id": "900", "jql": "project = ENG ORDER BY Rank ASC"})
	})
	// Two workflows sharing "To Do", as a project with a separate bug workflow has. They
	// name statuses by reference; the page's status list resolves references to ids.
	mux.HandleFunc("GET /rest/api/3/workflows/search", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("projectId") != "1" {
			http.Error(w, "unexpected project", http.StatusBadRequest)
			return
		}
		ref := func(ids ...string) []any {
			var out []any
			for _, id := range ids {
				out = append(out, map[string]any{"statusReference": "ref-" + id})
			}
			return out
		}
		from := func(ids ...string) []any {
			var out []any
			for _, id := range ids {
				out = append(out, map[string]any{"fromStatusReference": "ref-" + id})
			}
			return out
		}
		tr := func(name, typ, to string, links []any, validators ...any) map[string]any {
			return map[string]any{"name": name, "type": typ, "toStatusReference": "ref-" + to, "links": links, "validators": validators}
		}
		required := map[string]any{"ruleKey": "system:validate-field-value", "parameters": map[string]any{"ruleType": "fieldRequired", "fieldsRequired": "duedate"}}
		permission := map[string]any{"ruleKey": "system:check-permission-validator", "parameters": map[string]any{"permissionKey": "CREATE_ISSUES"}}
		var statuses []any
		for _, id := range []string{"10", "11", "12", "13"} {
			statuses = append(statuses, map[string]any{"id": id, "statusReference": "ref-" + id})
		}
		reply(w, map[string]any{"isLast": true, "statuses": statuses, "values": []any{
			map[string]any{"id": "wf-main", "name": "Main", "statuses": ref("10", "11", "12"), "transitions": []any{
				tr("Create", "INITIAL", "10", []any{map[string]any{"fromStatusReference": nil}}, permission),
				tr("Start", "GLOBAL", "11", []any{}, required),
				tr("Finish", "DIRECTED", "12", from("11")),
				tr("Orphan", "DIRECTED", "12", []any{}),
			}},
			map[string]any{"id": "wf-bugs", "name": "Bugs", "statuses": ref("10", "13"), "transitions": []any{
				tr("Create", "INITIAL", "10", []any{}),
				tr("Won't Fix", "GLOBAL", "13", nil),
			}},
		}})
	})
	// Which issue types use each workflow; Main's list comes in two pages.
	mux.HandleFunc("GET /rest/api/3/workflow/{wf}/project/{pid}/issueTypeUsages", func(w http.ResponseWriter, r *http.Request) {
		f.usageCalls.Add(1)
		if f.usageStatus != 0 {
			http.Error(w, "forbidden", f.usageStatus)
			return
		}
		if r.PathValue("pid") != "1" {
			http.Error(w, "unexpected project", http.StatusBadRequest)
			return
		}
		ids := func(token string, ids ...string) map[string]any {
			var vals []any
			for _, id := range ids {
				vals = append(vals, map[string]any{"id": id})
			}
			return map[string]any{"projectId": "1", "workflowId": r.PathValue("wf"), "issueTypes": map[string]any{"nextPageToken": token, "values": vals}}
		}
		switch {
		case r.PathValue("wf") == "wf-main" && r.URL.Query().Get("nextPageToken") == "":
			reply(w, ids("page2", "1"))
		case r.PathValue("wf") == "wf-main" && r.URL.Query().Get("nextPageToken") == "page2":
			reply(w, ids("", "2"))
		case r.PathValue("wf") == "wf-bugs":
			reply(w, ids("", "3"))
		default:
			http.Error(w, "unexpected workflow", http.StatusNotFound)
		}
	})
	mux.HandleFunc("GET /rest/agile/1.0/board/7/sprint", func(w http.ResponseWriter, r *http.Request) {
		reply(w, map[string]any{"isLast": true, "values": []any{
			map[string]any{"id": 31, "name": "Sprint 31", "state": "active", "originBoardId": 7, "startDate": "2026-12-01T05:00:00.000Z", "endDate": "2026-12-15T05:00:00.000Z"},
		}})
	})
	mux.HandleFunc("POST /rest/api/3/search/jql", func(w http.ResponseWriter, r *http.Request) {
		if f.rateLimits.Add(-1) >= 0 {
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		f.searches.Add(1)
		var req apiSearchRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Errorf("search body: %v", err)
		}
		if !strings.Contains(req.JQL, `project = "ENG"`) {
			t.Errorf("unexpected JQL %q", req.JQL)
		}
		if req.NextPageToken == "" {
			reply(w, map[string]any{"nextPageToken": "p2", "isLast": false, "issues": []any{f.issue1(), f.issue2()}})
			return
		}
		reply(w, map[string]any{"isLast": true, "issues": []any{f.issue3()}})
	})
	mux.HandleFunc("POST /rest/api/3/changelog/bulkfetch", func(w http.ResponseWriter, r *http.Request) {
		var req apiChangelogRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Errorf("changelog body: %v", err)
		}
		item := func(field, from, fromS, to, toS string) map[string]any {
			return map[string]any{"field": field, "fieldId": field, "fieldtype": "jira", "from": from, "fromString": fromS, "to": to, "toString": toS}
		}
		hist := func(id string, created any, items ...any) map[string]any {
			return map[string]any{"id": id, "author": map[string]any{"accountId": "u2", "displayName": "Bo Dev"}, "created": created, "items": items}
		}
		if !slices.Contains(req.IssueIDsOrKeys, "1001") {
			reply(w, map[string]any{"issueChangeLogs": []any{}})
			return
		}
		if req.NextPageToken == "" {
			reply(w, map[string]any{"nextPageToken": "h2", "issueChangeLogs": []any{
				map[string]any{"issueId": "1001", "changeHistories": []any{
					hist("71", int64(1767225600000), item("status", "1", "To Do", "3", "In Progress")),
					hist("70", int64(1767139200000), item("assignee", "", "", "u1", "Ada Lovelace")),
				}},
			}})
			return
		}
		reply(w, map[string]any{"issueChangeLogs": []any{
			map[string]any{"issueId": "1001", "changeHistories": []any{hist("72", "2026-01-02T10:00:00.000+0000", item("labels", "", "", "", "backend"))}},
			map[string]any{"issueId": "9999", "changeHistories": []any{hist("1", int64(1), item("status", "", "", "", ""))}},
		}})
	})
	mux.HandleFunc("GET /rest/api/3/issue/1002/comment", func(w http.ResponseWriter, r *http.Request) {
		var comments []any
		for i := 1; i <= 3; i++ {
			comments = append(comments, map[string]any{
				"id": fmt.Sprint(i), "author": user("u2", "Bo Dev", ""), "renderedBody": fmt.Sprintf("<p>comment %d</p>", i),
				"created": "2026-11-02T10:00:00.000+0530", "updated": "2026-11-02T10:00:00.000+0530",
			})
		}
		reply(w, map[string]any{"startAt": 0, "maxResults": 100, "total": 3, "comments": comments})
	})
	mux.HandleFunc("GET /files/900", func(w http.ResponseWriter, r *http.Request) {
		if u, p, ok := r.BasicAuth(); !ok || u != "me@example.com" || p != "secret" {
			t.Errorf("attachment download without credentials")
		}
		w.Write([]byte("PNGDATA"))
	})
	f.srv = httptest.NewServer(mux)
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeJira) issue1() map[string]any {
	return map[string]any{
		"id": "1001", "key": "ENG-1",
		"fields": map[string]any{
			"summary": "Epic one", "issuetype": map[string]any{"name": "Epic"}, "status": map[string]any{"id": "11"},
			"priority": map[string]any{"name": "High"},
			"reporter": map[string]any{"accountId": "u1", "displayName": "Ada Lead", "emailAddress": "ada@example.com", "active": true},
			"labels":   []string{"backend"}, "components": []any{map[string]any{"name": "API"}},
			"fixVersions": []any{map[string]any{"id": "500"}},
			"created":     "2026-11-01T09:30:00.000+0530", "updated": "2026-11-03T09:30:00.000+0530",
			"customfield_10026": 2.5, "customfield_10015": "2026-11-05",
			"customfield_10031":    []any{map[string]any{"accountId": "u9", "displayName": "Quinn Tester", "active": true}},
			"customfield_10106":    []any{map[string]any{"value": "Public"}, map[string]any{"value": "Internal"}},
			"customfield_10025":    "10_*:*_1_*:*_0",
			"timeoriginalestimate": 37800, "versions": []any{map[string]any{"name": "1.0"}},
			"environment":       map[string]any{"type": "doc", "content": []any{map[string]any{"type": "paragraph", "content": []any{map[string]any{"type": "text", "text": "Android 14"}}}}},
			"customfield_10020": []any{map[string]any{"id": 31, "name": "Sprint 31", "state": "active", "boardId": 7}},
			"attachment": []any{map[string]any{
				"id": "900", "filename": "shot one.png", "mimeType": "image/png", "size": 7,
				"author": map[string]any{"accountId": "u1"}, "created": "2026-11-01T09:31:00.000+0530",
				"content": f.srv.URL + "/files/900",
			}},
			"issuelinks": []any{map[string]any{
				"type":         map[string]any{"name": "Blocks", "inward": "is blocked by", "outward": "blocks"},
				"outwardIssue": map[string]any{"key": "ENG-2"},
			}},
			"comment": map[string]any{"total": 1, "comments": []any{map[string]any{
				"id": "c1", "author": map[string]any{"accountId": "u1"}, "created": "2026-11-01T10:00:00.000+0530", "updated": "2026-11-01T10:00:00.000+0530",
			}}},
		},
		"renderedFields": map[string]any{
			"description": `<p>See <img src="/rest/api/3/attachment/content/900" alt="shot one.png"></p>`,
			"comment":     map[string]any{"comments": []any{map[string]any{"id": "c1", "body": "<p>first!</p>"}}},
		},
	}
}

func (f *fakeJira) issue2() map[string]any {
	return map[string]any{
		"id": "1002", "key": "ENG-2",
		"fields": map[string]any{
			"summary": "Story", "issuetype": map[string]any{"name": "Story"}, "status": map[string]any{"id": "10"},
			"assignee": map[string]any{"accountId": "u2", "displayName": "Bo Dev", "active": true},
			"parent":   map[string]any{"key": "ENG-1"},
			"created":  "2026-11-02T09:30:00.000+0530",
			// Search returns only the first comment of a long thread.
			"comment": map[string]any{"total": 3, "comments": []any{map[string]any{"id": "1"}}},
		},
	}
}

func (f *fakeJira) issue3() map[string]any {
	return map[string]any{
		"id": "1003", "key": "ENG-5",
		"fields": map[string]any{
			"summary": "Dropped", "issuetype": map[string]any{"name": "Bug", "subtask": false}, "status": map[string]any{"id": "13"},
			"parent":  map[string]any{"key": "OPS-9"},
			"created": "2026-11-04T09:30:00.000+0530",
		},
	}
}

func testClient(t *testing.T, f *fakeJira) *Client {
	t.Helper()
	c, err := NewClient(f.srv.URL, "me@example.com", "secret")
	if err != nil {
		t.Fatal(err)
	}
	c.sleep = func(context.Context, time.Duration) error { return nil }
	return c
}

func TestFetchFallsBackToStatusSets(t *testing.T) {
	f := newFakeJira(t)
	f.usageStatus = http.StatusForbidden
	f.extraType = true
	dir := t.TempDir()
	if _, err := Fetch(context.Background(), testClient(t, f), FetchOptions{OutDir: dir, Projects: []string{"eng"}}); err != nil {
		t.Fatal(err)
	}
	p, err := readProject(dir, "ENG")
	if err != nil {
		t.Fatal(err)
	}
	if f.usageCalls.Load() != 1 {
		t.Fatalf("usage endpoint called %d times, want once before giving up", f.usageCalls.Load())
	}
	if got := strings.Join(p.Workflows[0].IssueTypes, ","); got != "Story,Task" {
		t.Fatalf("main issue types = %q", got)
	}
	if got := strings.Join(p.Workflows[1].IssueTypes, ","); got != "Bug" {
		t.Fatalf("bugs issue types = %q (Epic matches no workflow)", got)
	}
	if len(p.IssueTypes) != 4 {
		t.Fatalf("project issue types = %+v", p.IssueTypes)
	}
}

func TestFetchWritesSnapshot(t *testing.T) {
	f := newFakeJira(t)
	dir := t.TempDir()
	site, err := Fetch(context.Background(), testClient(t, f), FetchOptions{OutDir: dir, Projects: []string{"eng"}, Attachments: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(site.Projects) != 1 || site.Projects[0] != "ENG" {
		t.Fatalf("projects = %v", site.Projects)
	}
	if site.Fields.Sprint != "customfield_10020" || site.Fields.StartDate != "customfield_10015" || len(site.Fields.StoryPoints) != 1 {
		t.Fatalf("fields = %+v", site.Fields)
	}
	if len(site.Fields.Other) != 2 || site.Fields.Other[0].Name != "QA / Tester" || site.Fields.Other[1].Name != "Release Note Visibility" {
		t.Fatalf("other fields = %+v (computed Time in Status must be left out)", site.Fields.Other)
	}
	if site.Users["u1"].Email != "ada@example.com" || site.Users["u2"].DisplayName != "Bo Dev" {
		t.Fatalf("users = %+v", site.Users)
	}

	p, err := readProject(dir, "ENG")
	if err != nil {
		t.Fatal(err)
	}
	if !p.Complete || p.IssueCount != 3 || len(p.Statuses) != 4 || len(p.Versions) != 1 || len(p.Sprints) != 1 {
		t.Fatalf("project = %+v", p)
	}
	if len(p.Boards) != 1 || p.Boards[0].Name != "ENG board" || len(p.Boards[0].Columns) != 3 || p.Boards[0].FilterJQL != "project = ENG ORDER BY Rank ASC" {
		t.Fatalf("boards = %+v (the board located in OPS must be left out)", p.Boards)
	}
	if len(p.Workflows) != 2 || p.Workflows[0].Name != "Main" || strings.Join(p.Workflows[0].StatusIDs, ",") != "10,11,12" {
		t.Fatalf("workflows = %+v", p.Workflows)
	}
	if got := strings.Join(p.Workflows[0].IssueTypes, ","); got != "Story,Task" || p.Workflows[0].ID != "wf-main" {
		t.Fatalf("main issue types = %q, id %q", got, p.Workflows[0].ID)
	}
	if got := strings.Join(p.Workflows[1].IssueTypes, ","); got != "Bug" {
		t.Fatalf("bugs issue types = %q", got)
	}
	if len(p.IssueTypes) != 3 || p.IssueTypes[0].Name != "Story" || p.IssueTypes[0].ID != "1" || strings.Join(p.IssueTypes[2].StatusIDs, ",") != "10,13" {
		t.Fatalf("project issue types = %+v", p.IssueTypes)
	}
	main := p.Workflows[0].Transitions
	if len(main) != 3 || !main[0].Initial || main[0].ToID != "10" || len(main[0].Rules) != 0 {
		t.Fatalf("main transitions = %+v (the orphan transition must be dropped, the permission check left out)", main)
	}
	if main[1].FromIDs != nil || main[1].ToID != "11" || strings.Join(main[1].Rules, ",") != "fieldRequired duedate" {
		t.Fatalf("global transition = %+v", main[1])
	}
	if strings.Join(main[2].FromIDs, ",") != "11" || main[2].ToID != "12" {
		t.Fatalf("directed transition = %+v", main[2])
	}

	var issues []*Issue
	if err := readIssues(dir, "ENG", func(is *Issue) error { issues = append(issues, is); return nil }); err != nil {
		t.Fatal(err)
	}
	if len(issues) != 3 {
		t.Fatalf("got %d issues", len(issues))
	}
	one, two := issues[0], issues[1]
	if one.Number != 1 || one.PriorityName != "High" || *one.StoryPoints != 2.5 || one.StartDate == nil || len(one.SprintIDs) != 1 {
		t.Fatalf("issue 1 = %+v", one)
	}
	want := []FieldValue{
		{Name: "Affects versions", Text: "1.0"},
		{Name: "Environment", Text: "Android 14"},
		{Name: "Original estimate", Text: "10h 30m"},
		{Name: "QA / Tester", Text: "Quinn Tester", UserIDs: []string{"u9"}},
		{Name: "Release Note Visibility", Text: "Public, Internal"},
	}
	if !reflect.DeepEqual(one.Fields, want) {
		t.Fatalf("fields = %+v", one.Fields)
	}
	if site.Users["u9"].DisplayName != "Quinn Tester" {
		t.Fatalf("people in custom fields must be recorded as users: %+v", site.Users["u9"])
	}
	if len(one.Links) != 1 || !one.Links[0].Outward || one.Links[0].Phrase != "blocks" || one.Links[0].TargetKey != "ENG-2" {
		t.Fatalf("links = %+v", one.Links)
	}
	if len(one.Comments) != 1 || one.Comments[0].BodyHTML != "<p>first!</p>" {
		t.Fatalf("comments = %+v", one.Comments)
	}
	att := one.Attachments[0]
	data, err := os.ReadFile(filepath.Join(dir, att.File))
	if err != nil || string(data) != "PNGDATA" {
		t.Fatalf("attachment file %q: %v %q", att.File, err, data)
	}
	if len(two.Comments) != 3 || two.Comments[2].BodyHTML != "<p>comment 3</p>" || two.ParentKey != "ENG-1" {
		t.Fatalf("issue 2 = %+v", two)
	}
	if f.searches.Load() != 2 {
		t.Fatalf("searches = %d, want 2 pages after the rate limit", f.searches.Load())
	}

	// A second run keeps the complete project instead of fetching it again.
	if _, err := Fetch(context.Background(), testClient(t, f), FetchOptions{OutDir: dir, Projects: []string{"ENG"}}); err != nil {
		t.Fatal(err)
	}
	if f.searches.Load() != 2 {
		t.Fatalf("rerun searched again: %d", f.searches.Load())
	}
}

func TestFetchHistory(t *testing.T) {
	f := newFakeJira(t)
	dir := t.TempDir()
	if _, err := Fetch(context.Background(), testClient(t, f), FetchOptions{OutDir: dir, Projects: []string{"ENG"}, History: true}); err != nil {
		t.Fatal(err)
	}
	var issues []*Issue
	if err := readIssues(dir, "ENG", func(is *Issue) error { issues = append(issues, is); return nil }); err != nil {
		t.Fatal(err)
	}
	h := issues[0].History
	if len(h) != 3 || h[0].ID != "70" || h[1].ID != "71" || h[2].ID != "72" {
		t.Fatalf("history = %+v, want 70, 71, 72 oldest first across both pages", h)
	}
	if h[0].AuthorID != "u2" || !h[0].Created.Equal(time.UnixMilli(1767139200000)) {
		t.Fatalf("first change = %+v", h[0])
	}
	it := h[1].Items[0]
	if it.Field != "status" || it.From != "1" || it.ToString != "In Progress" {
		t.Fatalf("status item = %+v", it)
	}
	if h[2].Created.Year() != 2026 || h[2].Items[0].ToString != "backend" {
		t.Fatalf("string-dated change = %+v", h[2])
	}
	if len(issues[1].History) != 0 || len(issues[2].History) != 0 {
		t.Fatalf("issues without changes got history")
	}
}

func TestFetchUnknownProject(t *testing.T) {
	f := newFakeJira(t)
	_, err := Fetch(context.Background(), testClient(t, f), FetchOptions{OutDir: t.TempDir(), Projects: []string{"NOPE"}})
	if err == nil || !strings.Contains(err.Error(), "NOPE") {
		t.Fatalf("err = %v", err)
	}
}

func TestPlanFromSnapshot(t *testing.T) {
	f := newFakeJira(t)
	dir := t.TempDir()
	if _, err := Fetch(context.Background(), testClient(t, f), FetchOptions{OutDir: dir, Attachments: true, Projects: []string{"ENG"}}); err != nil {
		t.Fatal(err)
	}
	rep, err := Plan(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	p := rep.Projects[0]
	if p.Issues != 3 || p.Comments != 4 || p.Attachments != 1 || p.MissingAttachments != 0 || p.Cycles != 1 || p.Modules != 1 {
		t.Fatalf("plan = %+v", p)
	}
	if p.Epics != 1 || p.InEpics != 1 || p.Subtasks != 0 || p.ParentsElsewhere != 1 || p.BlockLinks != 1 || p.BoardUsed != "ENG board" {
		t.Fatalf("plan relations = %+v", p)
	}
	var got []string
	for _, s := range p.States {
		got = append(got, s.JiraStatus+"="+s.Type)
	}
	if strings.Join(got, ",") != "To Do=unstarted,In Progress=started,Done=completed,Won't Fix=cancelled" {
		t.Fatalf("states = %v", got)
	}
	// Each Jira workflow stays apart. In Main, Start reaches In Progress from To Do and
	// Done and Finish leads on to Done; Start's required due date is kept as In Progress
	// requiring one. In Bugs, the global Won't Fix comes from To Do. Main's types own the
	// most issues, so it is the default.
	if len(p.Workflows) != 2 {
		t.Fatalf("plan workflows = %+v", p.Workflows)
	}
	if w := p.Workflows[0]; w.Name != "Main" || strings.Join(w.IssueTypes, ",") != "Story,Task" || !w.Default || w.Transitions != 3 ||
		!w.Enforced || len(w.RulesNotKept) != 0 || strings.Join(w.DueDateStates, ",") != "In Progress" {
		t.Fatalf("main workflow = %+v", w)
	}
	if w := p.Workflows[1]; w.Name != "Bugs" || strings.Join(w.IssueTypes, ",") != "Bug" || w.Default || w.Transitions != 1 ||
		!w.Enforced || len(w.DueDateStates) != 0 {
		t.Fatalf("bug workflow = %+v", w)
	}
	if len(p.Warnings) != 0 {
		t.Fatalf("warnings = %v", p.Warnings)
	}
	if rep.Users.Referenced != 3 || rep.Users.HiddenEmail != 2 { // u9 is in a custom field
		t.Fatalf("users = %+v", rep.Users)
	}
}

func TestPlanWarnsAboutASnapshotWithoutIssueTypeUsage(t *testing.T) {
	f := newFakeJira(t)
	dir := t.TempDir()
	if _, err := Fetch(context.Background(), testClient(t, f), FetchOptions{OutDir: dir, Projects: []string{"ENG"}}); err != nil {
		t.Fatal(err)
	}
	// A snapshot fetched before issue type usage was recorded.
	p, err := readProject(dir, "ENG")
	if err != nil {
		t.Fatal(err)
	}
	for i := range p.Workflows {
		p.Workflows[i].IssueTypes = nil
	}
	if err := writeJSON(filepath.Join(dir, projectsDir, "ENG", projectFileName), p); err != nil {
		t.Fatal(err)
	}
	rep, err := Plan(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	pp := rep.Projects[0]
	if strings.Join(pp.Warnings, "|") != "snapshot has no issue type usage; re-run fetch for per-type workflows" {
		t.Fatalf("warnings = %v", pp.Warnings)
	}
	// It still imports: the first workflow is the default.
	if len(pp.Workflows) != 2 || !pp.Workflows[0].Default {
		t.Fatalf("workflows = %+v", pp.Workflows)
	}
}
