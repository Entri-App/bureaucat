//go:build integration

package integration

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"bureaucat/internal/jiraimport"
	"bureaucat/internal/uploads"
)

// writeSnapshot writes a snapshot the way jiraimport.Fetch lays it out.
func writeSnapshot(t *testing.T, dir string, site jiraimport.Site, projects map[string]jiraimport.Project, issues map[string][]jiraimport.Issue) {
	t.Helper()
	write := func(path string, v any) {
		data, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(dir, "site.json"), site)
	for key, p := range projects {
		write(filepath.Join(dir, "projects", key, "project.json"), p)
		var lines []string
		for _, is := range issues[key] {
			b, err := json.Marshal(is)
			if err != nil {
				t.Fatal(err)
			}
			lines = append(lines, string(b))
		}
		if err := os.WriteFile(filepath.Join(dir, "projects", key, "issues.jsonl"), []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func TestJiraImport(t *testing.T) {
	n := next()
	eng, ops := fmt.Sprintf("JE%d", n), fmt.Sprintf("JO%d", n)
	key := func(p string, num int) string { return fmt.Sprintf("%s-%d", p, num) }
	ada, hidden, qa := fmt.Sprintf("ada%d", n), fmt.Sprintf("u2-%d", n), fmt.Sprintf("qa%d", n)
	adaEmail := fmt.Sprintf("ada-%d@example.test", n)

	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "attachments", "900"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "attachments", "900", "shot.png"), []byte("PNGDATA"), 0o600); err != nil {
		t.Fatal(err)
	}

	day := func(d int) time.Time { return time.Date(2026, 11, d, 9, 0, 0, 0, time.UTC) }
	sprintStart, sprintEnd := day(1), day(15)
	oldStart, oldEnd := day(-14), day(0)
	points := 2.5
	site := jiraimport.Site{
		BaseURL:   "https://acme.atlassian.net",
		FetchedAt: time.Now(),
		Projects:  []string{eng, ops},
		Fields:    jiraimport.SiteFields{StoryPoints: []string{"customfield_10026"}},
		Users: map[string]jiraimport.User{
			ada:    {AccountID: ada, DisplayName: "Ada Lead", Email: adaEmail, Active: true},
			hidden: {AccountID: hidden, DisplayName: "Bo Dev", Active: true},
			qa:     {AccountID: qa, DisplayName: "Quinn Tester", Email: fmt.Sprintf("qa-%d@example.test", n), Active: true},
		},
	}
	projects := map[string]jiraimport.Project{
		eng: {
			Key: eng, Name: "Engineering", LeadID: ada, Complete: true,
			Statuses: []jiraimport.Status{
				{ID: "10", Name: "To Do", Category: "new"}, {ID: "11", Name: "In Progress", Category: "indeterminate"},
				{ID: "12", Name: "Done", Category: "done"}, {ID: "13", Name: "Won't Fix", Category: "done"},
			},
			Boards: []jiraimport.Board{{ID: 7, Name: "board", Type: "scrum", Columns: []jiraimport.BoardColumn{
				{Name: "Todo", StatusIDs: []string{"10"}}, {Name: "Doing", StatusIDs: []string{"11"}}, {Name: "Done", StatusIDs: []string{"12", "13"}},
			}},
				// A board narrowed to bugs becomes a shared view; one spanning projects cannot.
				{ID: 8, Name: "Bugs only", Type: "kanban", FilterJQL: fmt.Sprintf("project = %s AND issuetype in (Bug) ORDER BY Rank ASC", eng)},
				{ID: 9, Name: "Everyone", Type: "kanban", FilterJQL: fmt.Sprintf("project in (%s, %s) ORDER BY Rank ASC", eng, ops)},
			},
			Sprints: []jiraimport.Sprint{
				{ID: 30, BoardID: 7, Name: "Sprint 30", State: "closed", StartDate: &oldStart, EndDate: &oldEnd},
				{ID: 31, BoardID: 7, Name: "Sprint 31", State: "active", StartDate: &sprintStart, EndDate: &sprintEnd},
			},
			Versions: []jiraimport.Version{{ID: "500", Name: "v1.0", Released: true}},
			// A work workflow and a bug workflow that share To Do.
			Workflows: []jiraimport.Workflow{
				{Name: "Work", IssueTypes: []string{"Epic", "Story", "Task"}, StatusIDs: []string{"10", "11", "12"}, Transitions: []jiraimport.Transition{
					{Name: "Create", Initial: true, ToID: "10"},
					{Name: "Start", ToID: "11", Rules: []string{"fieldRequired duedate"}},
					{Name: "Finish", FromIDs: []string{"11"}, ToID: "12", Rules: []string{"fieldRequired assignee,customfield_10026"}},
				}},
				{Name: "Bugs", IssueTypes: []string{"Bug", "QA_Bugs"}, StatusIDs: []string{"10", "13"}, Transitions: []jiraimport.Transition{
					{Name: "Create", Initial: true, ToID: "10"},
					{Name: "Won't Fix", ToID: "13"},
				}},
			},
			IssueTypes: []jiraimport.IssueType{
				{ID: "1", Name: "Story"}, {ID: "2", Name: "Task"}, {ID: "3", Name: "Bug"}, {ID: "4", Name: "Epic", Level: 1},
				{ID: "5", Name: "Sub-task", Subtask: true, Level: -1}, {ID: "6", Name: "QA_Bugs", Subtask: true, Level: -1},
			},
		},
		ops: {
			Key: ops, Name: "Ops", Complete: true,
			Statuses: []jiraimport.Status{{ID: "20", Name: "Open", Category: "new"}},
		},
	}
	issues := map[string][]jiraimport.Issue{
		eng: {
			{
				ID: "1001", Key: key(eng, 1), Number: 1, Summary: "Epic one", TypeName: "Epic", StatusID: "11",
				PriorityName: "High", ReporterID: ada, Labels: []string{"backend"}, Components: []string{"API"},
				FixVersionIDs: []string{"500"}, SprintIDs: []int64{30, 31}, StoryPoints: &points, Created: day(1), Updated: day(3),
				DescriptionHTML: `<p>See <img src="/rest/api/3/attachment/content/900" alt="shot.png"> and <a href="/browse/` + key(ops, 1) + `">ops</a></p>`,
				Links: []jiraimport.IssueLink{
					{TypeName: "Blocks", Phrase: "blocks", Outward: true, TargetKey: key(eng, 2)},
					{TypeName: "Relates", Phrase: "relates to", Outward: true, TargetKey: key(ops, 1)},
				},
				Comments:    []jiraimport.Comment{{ID: "c1", AuthorID: ada, BodyHTML: "<p>first!</p>", Created: day(2), Updated: day(2)}},
				Attachments: []jiraimport.Attachment{{ID: "900", Filename: "shot.png", MimeType: "image/png", Size: 7, AuthorID: ada, Created: day(1), File: "attachments/900/shot.png"}},
				History: []jiraimport.Change{
					// Two changes at the same instant must still chain in order.
					{ID: "h1", AuthorID: hidden, Created: day(2), Items: []jiraimport.ChangeItem{
						{Field: "status", From: "10", FromString: "To Do", To: "11", ToString: "In Progress"},
						{Field: "Rank", ToString: "Ranked higher"},
					}},
					{ID: "h2", AuthorID: ada, Created: day(2), Items: []jiraimport.ChangeItem{
						{Field: "labels", ToString: "backend"},
						{Field: "Sprint", ToString: "Sprint 31"},
					}},
				},
			},
			{
				ID: "1002", Key: key(eng, 2), Number: 2, Summary: "Story", TypeName: "Story", StatusID: "10",
				AssigneeID: hidden, ParentKey: key(eng, 1), Created: day(2), PriorityName: "Lowest",
				Fields: []jiraimport.FieldValue{
					{Name: "Other Assignees", Text: "Ada Lead", UserIDs: []string{ada}},
					{Name: "QA / Tester", Text: "Quinn Tester", UserIDs: []string{qa}},
					{Name: "Release Note title", Text: "Faster <login>"},
				},
				Links: []jiraimport.IssueLink{
					{TypeName: "Blocks", Phrase: "is blocked by", Outward: false, TargetKey: key(eng, 1)},
					// Would close a cycle with the link above, so it must become a task link.
					{TypeName: "Blocks", Phrase: "blocks", Outward: true, TargetKey: key(eng, 1)},
				},
			},
			{ID: "1005", Key: key(eng, 5), Number: 5, Summary: "Dropped", TypeName: "Bug", StatusID: "13", ParentKey: key(ops, 1), Created: day(4)},
			{ID: "1006", Key: key(eng, 6), Number: 6, Summary: "Write tests", TypeName: "Sub-task", TypeIsSubtask: true, TypeLevel: -1, StatusID: "10", ParentKey: key(eng, 2), Created: day(3)},
			{ID: "1007", Key: key(eng, 7), Number: 7, Summary: "Login fails", TypeName: "QA_Bugs", TypeIsSubtask: true, TypeLevel: -1, StatusID: "10", ParentKey: key(eng, 2), Created: day(3)},
			{ID: "1008", Key: key(eng, 8), Number: 8, Summary: "Crash on start", TypeName: "Bug", StatusID: "10", Created: day(5)},
			{ID: "1009", Key: key(eng, 9), Number: 9, Summary: "Profile page", TypeName: "Story", StatusID: "10", Created: day(5)},
		},
		ops: {{ID: "2001", Key: key(ops, 1), Number: 1, Summary: "Ops thing", TypeName: "Task", StatusID: "20", Created: day(1)}},
	}
	writeSnapshot(t, dir, site, projects, issues)

	pool, err := pgxpool.New(context.Background(), env.dbURL)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	files, err := uploads.NewService(uploads.Config{
		S3Endpoint: os.Getenv("S3_ENDPOINT"), BucketName: os.Getenv("FILES_BUCKET_NAME"),
		AccessKeyID: os.Getenv("FILES_BUCKET_ACCESS_KEY_ID"), SecretKey: os.Getenv("FILES_BUCKET_SECRET_ACCESS_KEY"),
		Region: os.Getenv("S3_REGION"),
	})
	if err != nil {
		t.Fatal(err)
	}
	opts := jiraimport.LoadOptions{
		SnapshotDir: dir, AdminEmail: "admin@example.test", WorkspaceKey: fmt.Sprintf("JW%d", n),
		AppURL: env.baseURL, JiraLinks: true, Files: files,
	}
	res, err := jiraimport.Load(context.Background(), pool, opts)
	if err != nil {
		t.Fatal(err)
	}
	if res.UsersCreated != 3 || len(res.Projects) != 2 || res.Blockers != 1 {
		t.Fatalf("result = %+v", res)
	}
	if pr := res.Projects[0]; pr.Key != eng || strings.Join(pr.Views, ",") != "Bugs only" ||
		strings.Join(pr.BoardsNotKept, ",") != "Everyone (shows other projects)" {
		t.Fatalf("eng views = %v, not kept = %v", pr.Views, pr.BoardsNotKept)
	}

	admin := env.admin
	var one struct {
		Title       string  `json:"title"`
		Description *string `json:"description"`
		StateName   string  `json:"state_name"`
		StateType   string  `json:"state_type"`
		Priority    int     `json:"priority"`
		Estimate    *int    `json:"estimate"`
		CycleTitle  *string `json:"cycle_title"`
		PastCycles  []struct {
			Title string `json:"title"`
		} `json:"past_cycles"`
		CreatedAt time.Time `json:"created_at"`
		Labels    []struct {
			Name string `json:"name"`
		} `json:"labels"`
		Modules []struct {
			Title string `json:"title"`
		} `json:"modules"`
	}
	admin.must(t, http.MethodGet, fmt.Sprintf("/projects/%s/tasks/1", eng), nil, http.StatusOK, &one)
	if one.Title != "Epic one" || one.StateName != "In Progress" || one.StateType != "started" || one.Priority != 3 ||
		one.Estimate == nil || *one.Estimate != 3 || one.CycleTitle == nil || *one.CycleTitle != "Sprint 31" || !one.CreatedAt.Equal(day(1)) ||
		len(one.PastCycles) != 1 || one.PastCycles[0].Title != "Sprint 30" {
		t.Fatalf("task 1 = %+v", one)
	}
	var labels []string
	for _, l := range one.Labels {
		labels = append(labels, l.Name)
	}
	if got := strings.Join(labels, ","); !strings.Contains(got, "Epic") || !strings.Contains(got, "backend") || !strings.Contains(got, "component: API") {
		t.Fatalf("labels = %s", got)
	}
	if len(one.Modules) != 2 || !slices.ContainsFunc(one.Modules, func(m struct {
		Title string `json:"title"`
	}) bool {
		return m.Title == "Epic one"
	}) {
		t.Fatalf("modules = %+v", one.Modules)
	}
	if one.Description == nil || !strings.Contains(*one.Description, `src="/api/v1/uploads/`) ||
		!strings.Contains(*one.Description, "<td>Story points (exact)</td><td>2.5</td>") ||
		!strings.Contains(*one.Description, fmt.Sprintf(`href="/projects/%s/tasks/1"`, ops)) {
		t.Fatalf("description = %v", one.Description)
	}

	var acts []struct {
		Type      string    `json:"activity_type"`
		Username  string    `json:"username"`
		Field     *string   `json:"field_name"`
		NewValue  string    `json:"new_value"` // JSON text
		CreatedAt time.Time `json:"created_at"`
	}
	admin.must(t, http.MethodGet, fmt.Sprintf("/projects/%s/tasks/1/activity", eng), nil, http.StatusOK, &acts)
	var types []string
	for _, a := range acts {
		types = append(types, a.Type)
		var nv map[string]any
		_ = json.Unmarshal([]byte(a.NewValue), &nv)
		if a.Type == "state_changed" && (nv["name"] != "In Progress" || nv["state_id"] == nil || !a.CreatedAt.Equal(day(2))) {
			t.Fatalf("state change = %+v", a)
		}
	}
	slices.Sort(types)
	if got := strings.Join(types, ","); got != "label_added,state_changed,task_created,task_updated" {
		t.Fatalf("activity types = %s (rank must be left out)", got)
	}
	verify := func(when string) {
		var v struct {
			Valid bool `json:"valid"`
		}
		admin.must(t, http.MethodGet, fmt.Sprintf("/projects/%s/tasks/1/activity/verify", eng), nil, http.StatusOK, &v)
		if !v.Valid {
			t.Fatalf("activity chain invalid %s", when)
		}
	}
	verify("after import")

	var templates []struct {
		Name          string      `json:"name"`
		DefaultLabels []uuid.UUID `json:"default_labels"`
	}
	admin.must(t, http.MethodGet, fmt.Sprintf("/projects/%s/templates", eng), nil, http.StatusOK, &templates)
	var tnames []string
	for _, tp := range templates {
		tnames = append(tnames, tp.Name)
		if len(tp.DefaultLabels) != 1 {
			t.Fatalf("template %s labels = %v, want its work type label", tp.Name, tp.DefaultLabels)
		}
	}
	slices.Sort(tnames)
	if got := strings.Join(tnames, ","); got != "Bug,Epic,Story" {
		t.Fatalf("templates = %s, want one per work type", got)
	}
	admin.must(t, http.MethodPatch, fmt.Sprintf("/projects/%s/tasks/1", eng), map[string]any{"priority": 1}, http.StatusOK, nil)
	verify("after a live edit")

	var atts []struct {
		Filename string `json:"filename"`
		URL      string `json:"url"`
	}
	admin.must(t, http.MethodGet, fmt.Sprintf("/projects/%s/tasks/1/attachments", eng), nil, http.StatusOK, &atts)
	if len(atts) != 1 || atts[0].Filename != "shot.png" {
		t.Fatalf("attachments = %+v", atts)
	}
	if status, body := admin.call(http.MethodGet, strings.TrimPrefix(atts[0].URL, "/api/v1"), nil); status != http.StatusOK || string(body) != "PNGDATA" {
		t.Fatalf("attachment download = %d %q", status, body)
	}

	var comments []struct {
		Content   string `json:"content"`
		FirstName string `json:"first_name"`
	}
	admin.must(t, http.MethodGet, fmt.Sprintf("/projects/%s/tasks/1/comments", eng), nil, http.StatusOK, &comments)
	if len(comments) != 1 || comments[0].Content != "<p>first!</p>" || comments[0].FirstName != "Ada" {
		t.Fatalf("comments = %+v", comments)
	}

	var two struct {
		ParentTaskNumber *int    `json:"parent_task_number"`
		Description      *string `json:"description"`
		Priority         int     `json:"priority"`
		Assignees        []struct {
			FirstName string `json:"first_name"`
		} `json:"assignees"`
		Modules []struct {
			Title string `json:"title"`
		} `json:"modules"`
		Labels []struct {
			Name string `json:"name"`
		} `json:"labels"`
	}
	admin.must(t, http.MethodGet, fmt.Sprintf("/projects/%s/tasks/2", eng), nil, http.StatusOK, &two)
	// Work under an epic goes in the epic's module, not under the epic as a subtask.
	var assigneeNames []string
	for _, a := range two.Assignees {
		assigneeNames = append(assigneeNames, a.FirstName)
	}
	slices.Sort(assigneeNames)
	if two.ParentTaskNumber != nil || strings.Join(assigneeNames, ",") != "Ada,Bo" || len(two.Modules) != 1 || two.Modules[0].Title != "Epic one" {
		t.Fatalf("task 2 = %+v (Other Assignees must join the assignee)", two)
	}
	if two.Priority != 1 || len(two.Labels) != 2 || !slices.ContainsFunc(two.Labels, func(l struct {
		Name string `json:"name"`
	}) bool {
		return l.Name == "priority: lowest"
	}) {
		t.Fatalf("task 2 priority %d, labels %+v: Lowest must be low plus a label", two.Priority, two.Labels)
	}
	if two.Description == nil || !strings.Contains(*two.Description, "<h3>Jira fields</h3>") ||
		!strings.Contains(*two.Description, "<td>QA / Tester</td><td>Quinn Tester</td>") ||
		!strings.Contains(*two.Description, "<td>Release Note title</td><td>Faster &lt;login&gt;</td>") {
		t.Fatalf("task 2 description = %v", two.Description)
	}
	var qaFollows, requireTemplate bool
	if err := pool.QueryRow(context.Background(),
		`SELECT EXISTS (SELECT 1 FROM task_followers f JOIN tasks t ON t.id = f.task_id JOIN projects p ON p.id = t.project_id
		                JOIN users u ON u.id = f.user_id
		                WHERE p.project_key = $1 AND t.task_number = 2 AND u.email = $2),
		        (SELECT require_template FROM projects WHERE project_key = $1)`,
		eng, fmt.Sprintf("qa-%d@example.test", n)).Scan(&qaFollows, &requireTemplate); err != nil {
		t.Fatal(err)
	}
	if !qaFollows || !requireTemplate {
		t.Fatalf("QA / Tester follows task 2: %v; project requires a template: %v", qaFollows, requireTemplate)
	}

	var views []struct {
		Name       string          `json:"name"`
		Visibility string          `json:"visibility"`
		DefaultTab string          `json:"default_tab"`
		FilterTree json.RawMessage `json:"filter_tree"`
		Slug       string          `json:"slug"`
	}
	admin.must(t, http.MethodGet, fmt.Sprintf("/projects/%s/views", eng), nil, http.StatusOK, &views)
	if len(views) != 1 || views[0].Name != "Bugs only" || views[0].Visibility != "shared" || views[0].DefaultTab != "board" {
		t.Fatalf("views = %+v", views)
	}
	var viewTasks struct {
		Tasks []struct {
			TaskNumber int `json:"task_number"`
		} `json:"tasks"`
	}
	admin.must(t, http.MethodGet, fmt.Sprintf("/projects/%s/tasks?view=%s", eng, views[0].Slug), nil, http.StatusOK, &viewTasks)
	var viewNums []int
	for _, vt := range viewTasks.Tasks {
		viewNums = append(viewNums, vt.TaskNumber)
	}
	slices.Sort(viewNums)
	if !slices.Equal(viewNums, []int{5, 8}) {
		t.Fatalf("view tasks = %v, want only the bugs (tasks 5 and 8)", viewNums)
	}
	for num, wantLabel := range map[int]string{6: "", 7: "QA_Bugs"} {
		var sub struct {
			ParentTaskNumber *int `json:"parent_task_number"`
			Labels           []struct {
				Name string `json:"name"`
			} `json:"labels"`
		}
		admin.must(t, http.MethodGet, fmt.Sprintf("/projects/%s/tasks/%d", eng, num), nil, http.StatusOK, &sub)
		var got string
		if len(sub.Labels) > 0 {
			got = sub.Labels[0].Name
		}
		if sub.ParentTaskNumber == nil || *sub.ParentTaskNumber != 2 || len(sub.Labels) > 1 || got != wantLabel {
			t.Fatalf("subtask %d = %+v, want under task 2 with label %q", num, sub, wantLabel)
		}
	}

	var blockers struct {
		BlockedBy []struct {
			TaskNumber int `json:"task_number"`
		} `json:"blocked_by"`
		Blocking []struct {
			TaskNumber int `json:"task_number"`
		} `json:"blocking"`
	}
	admin.must(t, http.MethodGet, fmt.Sprintf("/projects/%s/tasks/1/blockers", eng), nil, http.StatusOK, &blockers)
	if len(blockers.Blocking) != 1 || blockers.Blocking[0].TaskNumber != 2 || len(blockers.BlockedBy) != 0 {
		t.Fatalf("blockers of task 1 = %+v", blockers)
	}

	links := func(num int) map[string]string {
		var out []struct {
			URL   string `json:"url"`
			Title string `json:"title"`
		}
		admin.must(t, http.MethodGet, fmt.Sprintf("/projects/%s/tasks/%d/links", eng, num), nil, http.StatusOK, &out)
		m := map[string]string{}
		for _, l := range out {
			m[l.URL] = l.Title
		}
		return m
	}
	opsTask := fmt.Sprintf("%s/projects/%s/tasks/1", env.baseURL, ops)
	if l := links(1); l[opsTask] != "relates to "+key(ops, 1) || l["https://acme.atlassian.net/browse/"+key(eng, 1)] != "Jira "+key(eng, 1) {
		t.Fatalf("links of task 1 = %v", l)
	}
	if l := links(2); l[fmt.Sprintf("%s/projects/%s/tasks/1", env.baseURL, eng)] != "blocks "+key(eng, 1) {
		t.Fatalf("links of task 2 = %v (the cyclic blocker should be a link)", l)
	}
	if l := links(5); l[opsTask] != "parent "+key(ops, 1) {
		t.Fatalf("links of task 5 = %v", l)
	}

	var five struct {
		StateType string `json:"state_type"`
	}
	admin.must(t, http.MethodGet, fmt.Sprintf("/projects/%s/tasks/5", eng), nil, http.StatusOK, &five)
	if five.StateType != "cancelled" {
		t.Fatalf("task 5 state type = %q", five.StateType)
	}

	var deactivated bool
	if err := pool.QueryRow(context.Background(),
		`SELECT deactivated_at IS NOT NULL FROM users WHERE email = $1`, "jira-"+hidden+"@jira-import.invalid",
	).Scan(&deactivated); err != nil || !deactivated {
		t.Fatalf("hidden-email user should be deactivated: %v %v", deactivated, err)
	}

	// Each Jira workflow becomes a workflow of its own. Work, whose types own the most
	// issues (four to Bugs' three), is the default: Start reaches In Progress from To Do
	// and Done and Finish leads on to Done. In Bugs, Won't Fix comes from To Do.
	var states []struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	}
	admin.must(t, http.MethodGet, fmt.Sprintf("/projects/%s/states", eng), nil, http.StatusOK, &states)
	stateID, stateName := map[string]string{}, map[string]string{}
	for _, s := range states {
		stateID[s.Name], stateName[s.ID] = s.ID, s.Name
	}
	var wfs []struct {
		ID          string   `json:"id"`
		Name        string   `json:"name"`
		IsDefault   bool     `json:"is_default"`
		Enabled     bool     `json:"enabled"`
		TaskTypeIDs []string `json:"task_type_ids"`
	}
	admin.must(t, http.MethodGet, fmt.Sprintf("/projects/%s/workflows", eng), nil, http.StatusOK, &wfs)
	var taskTypes []struct {
		ID         string  `json:"id"`
		Name       string  `json:"name"`
		Color      string  `json:"color"`
		WorkflowID *string `json:"workflow_id"`
		TaskCount  int     `json:"task_count"`
	}
	admin.must(t, http.MethodGet, fmt.Sprintf("/projects/%s/task-types", eng), nil, http.StatusOK, &taskTypes)
	wfName, typeName := map[string]string{}, map[string]string{}
	for _, w := range wfs {
		wfName[w.ID] = w.Name
	}
	// One type per main work type an issue has, and per subtask type a workflow claims.
	// Each type follows the workflow that claims it.
	var typeList []string
	for _, ty := range taskTypes {
		typeName[ty.ID] = ty.Name
		wf := ""
		if ty.WorkflowID != nil {
			wf = wfName[*ty.WorkflowID]
		}
		typeList = append(typeList, fmt.Sprintf("%s=%s/%d", ty.Name, wf, ty.TaskCount))
	}
	if got := strings.Join(typeList, ","); got != "Story=Work/3,Bug=Bugs/2,Epic=Work/1,QA_Bugs=Bugs/1" {
		t.Fatalf("task types = %s (name=workflow/tasks)", got)
	}
	if len(taskTypes) != 4 || taskTypes[1].Color != "#EF4444" {
		t.Fatalf("task types = %+v", taskTypes)
	}
	// As in Jira, a subtask follows its own type's workflow: QA_Bugs is a type of its
	// own. A plain sub-task, whose type no workflow claims, takes its parent's type.
	for num, want := range map[int]string{1: "Epic", 2: "Story", 5: "Bug", 6: "Story", 7: "QA_Bugs", 8: "Bug", 9: "Story"} {
		var task struct {
			TaskType *struct {
				Name string `json:"name"`
			} `json:"task_type"`
		}
		admin.must(t, http.MethodGet, fmt.Sprintf("/projects/%s/tasks/%d", eng, num), nil, http.StatusOK, &task)
		if task.TaskType == nil || task.TaskType.Name != want {
			t.Fatalf("task %d type = %+v, want %s", num, task.TaskType, want)
		}
	}

	type wfState struct {
		StateID          string `json:"state_id"`
		IsEntry          bool   `json:"is_entry"`
		RequiresDueDate  bool   `json:"requires_due_date"`
		RequiresAssignee bool   `json:"requires_assignee"`
		RequiresEstimate bool   `json:"requires_estimate"`
	}
	type wfDetail struct {
		Name        string    `json:"name"`
		IsDefault   bool      `json:"is_default"`
		Enabled     bool      `json:"enabled"`
		Configured  bool      `json:"configured"`
		States      []wfState `json:"states"`
		Transitions []struct {
			From string `json:"from_state_id"`
			To   string `json:"to_state_id"`
		} `json:"transitions"`
	}
	// describe renders a workflow as "default enabled | states | entries | moves | requirements".
	describe := func(d wfDetail) string {
		var ss, entries, moves, reqs []string
		for _, st := range d.States {
			name := stateName[st.StateID]
			ss = append(ss, name)
			if st.IsEntry {
				entries = append(entries, name)
			}
			if st.RequiresDueDate {
				reqs = append(reqs, name+" due date")
			}
			if st.RequiresAssignee {
				reqs = append(reqs, name+" assignee")
			}
			if st.RequiresEstimate {
				reqs = append(reqs, name+" estimate")
			}
		}
		for _, tr := range d.Transitions {
			moves = append(moves, stateName[tr.From]+">"+stateName[tr.To])
		}
		for _, l := range [][]string{ss, entries, moves, reqs} {
			slices.Sort(l)
		}
		return fmt.Sprintf("%v %v | %s | %s | %s | %s", d.IsDefault, d.Enabled && d.Configured,
			strings.Join(ss, ","), strings.Join(entries, ","), strings.Join(moves, ","), strings.Join(reqs, ","))
	}
	want := map[string]string{
		// Jira's due date rule on Start becomes In Progress requiring a due date; the assignee
		// and story points rule on Finish becomes Done requiring an assignee and an estimate.
		"Work": "true true | Done,In Progress,To Do | To Do | Done>In Progress,In Progress>Done,To Do>In Progress | " +
			"Done assignee,Done estimate,In Progress due date",
		"Bugs": "false true | To Do,Won't Fix | To Do | To Do>Won't Fix | ",
	}
	if len(wfs) != 2 {
		t.Fatalf("workflows = %+v", wfs)
	}
	for _, w := range wfs {
		var d wfDetail
		admin.must(t, http.MethodGet, fmt.Sprintf("/projects/%s/workflows/%s", eng, w.ID), nil, http.StatusOK, &d)
		if got := describe(d); got != want[w.Name] {
			t.Fatalf("workflow %s = %s, want %s", w.Name, got, want[w.Name])
		}
	}
	if r := res.Projects[0]; len(r.Workflows) != 2 || r.TaskTypes != 4 ||
		r.Workflows[0].Name != "Work" || !r.Workflows[0].Default || !r.Workflows[0].Enforced || r.Workflows[0].Transitions != 3 ||
		strings.Join(r.Workflows[0].IssueTypes, ",") != "Epic,Story,Task" || len(r.Workflows[0].RulesNotKept) != 0 ||
		strings.Join(r.Workflows[0].DueDateStates, ",") != "In Progress" ||
		strings.Join(r.Workflows[0].AssigneeStates, ",") != "Done" || strings.Join(r.Workflows[0].EstimateStates, ",") != "Done" ||
		r.Workflows[1].Name != "Bugs" || r.Workflows[1].Default || !r.Workflows[1].Enforced || r.Workflows[1].Transitions != 1 ||
		strings.Join(r.Workflows[1].IssueTypes, ",") != "Bug,QA_Bugs" || len(r.Workflows[1].DueDateStates) != 0 {
		t.Fatalf("workflow results = %+v, task types %d", r.Workflows, r.TaskTypes)
	}

	move := func(num int, body map[string]any, status int, msg string) {
		t.Helper()
		expectError(t, admin, http.MethodPatch, fmt.Sprintf("/projects/%s/tasks/%d", eng, num), body, status, msg)
	}
	// A story follows Work: it cannot jump from To Do to Done, nor go to Won't Fix,
	// which the merged import allowed.
	move(2, map[string]any{"state_id": stateID["Done"]}, http.StatusUnprocessableEntity, `the \"Work\" workflow does not allow moving from \"To Do\" to \"Done\"`)
	move(2, map[string]any{"state_id": stateID["Won't Fix"]}, http.StatusUnprocessableEntity, `the \"Work\" workflow does not allow moving from \"To Do\" to \"Won't Fix\"`)
	// Work's requirements: the epic has an estimate but no assignee for Done; the
	// subtask (a story by its parent) needs a due date for In Progress.
	move(1, map[string]any{"state_id": stateID["Done"]}, http.StatusUnprocessableEntity, `add an assignee before moving the task to \"Done\"`)
	move(6, map[string]any{"state_id": stateID["In Progress"]}, http.StatusUnprocessableEntity, `add a due date before moving the task to \"In Progress\"`)
	move(6, map[string]any{"state_id": stateID["In Progress"], "due_date": day(20)}, http.StatusOK, "")
	// Clearing the due date of a task already in the state is allowed, as in Jira.
	move(6, map[string]any{"due_date": nil}, http.StatusOK, "")
	// A bug follows Bugs: To Do to Won't Fix needs nothing, and In Progress is not its.
	move(8, map[string]any{"state_id": stateID["In Progress"]}, http.StatusUnprocessableEntity, `the \"Bugs\" workflow does not allow moving from \"To Do\" to \"In Progress\"`)
	move(8, map[string]any{"state_id": stateID["Won't Fix"]}, http.StatusOK, "")
	// The QA bug subtask follows Bugs too, though its parent is a story.
	move(7, map[string]any{"state_id": stateID["Won't Fix"]}, http.StatusOK, "")

	// A project without Jira workflows gets none, so nothing is enforced.
	var opsWorkflows []struct {
		ID string `json:"id"`
	}
	admin.must(t, http.MethodGet, fmt.Sprintf("/projects/%s/workflows", ops), nil, http.StatusOK, &opsWorkflows)
	if len(opsWorkflows) != 0 {
		t.Fatalf("a project without Jira workflows should get none: %+v", opsWorkflows)
	}
	var opsTypes []struct {
		Name       string  `json:"name"`
		WorkflowID *string `json:"workflow_id"`
	}
	admin.must(t, http.MethodGet, fmt.Sprintf("/projects/%s/task-types", ops), nil, http.StatusOK, &opsTypes)
	if len(opsTypes) != 1 || opsTypes[0].Name != "Task" || opsTypes[0].WorkflowID != nil {
		t.Fatalf("ops task types = %+v", opsTypes)
	}

	// Rerunning skips the projects that are already in.
	again, err := jiraimport.Load(context.Background(), pool, opts)
	if err != nil {
		t.Fatal(err)
	}
	if len(again.Projects) != 0 || len(again.Skipped) != 2 || again.UsersMatched != 3 {
		t.Fatalf("rerun = %+v", again)
	}
}
