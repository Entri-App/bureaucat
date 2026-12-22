package jiraimport

import (
	"strings"
	"testing"
	"time"
)

func TestStateTypeFor(t *testing.T) {
	cases := []struct {
		name, category, want string
	}{
		{"To Do", "new", "unstarted"},
		{"Backlog", "new", "backlog"},
		{"In Progress", "indeterminate", "started"},
		{"QA Failed", "indeterminate", "started"},
		{"Done", "done", "completed"},
		{"Won't Fix", "done", "cancelled"},
		{"Not A Bug", "done", "cancelled"},
		{"Duplicate", "done", "cancelled"},
		{"Design Review Done", "done", "completed"},
		{"Odd", "", "unstarted"},
	}
	for _, c := range cases {
		if got := stateTypeFor(Status{Name: c.name, Category: c.category}); got != c.want {
			t.Errorf("stateTypeFor(%q, %q) = %q, want %q", c.name, c.category, got, c.want)
		}
	}
}

func TestPrimaryBoardPrefersWholeProjectFilter(t *testing.T) {
	cols := func(n int) []BoardColumn {
		var out []BoardColumn
		for i := 0; i < n; i++ {
			out = append(out, BoardColumn{Name: "c", StatusIDs: []string{string(rune('a' + i))}})
		}
		return out
	}
	boards := []Board{
		{ID: 148, Name: "Common Board", Columns: cols(5), FilterJQL: "project = LEARN ORDER BY Rank ASC"},
		{ID: 311, Name: "Mobile", Columns: cols(6), FilterJQL: "project in (10116) AND labels in (Mobile, mobile) ORDER BY Rank ASC"},
		{ID: 377, Name: "Hiring", Columns: cols(13), FilterJQL: "project in (10116) AND labels in (hiring) ORDER BY Rank ASC"},
	}
	if got := primaryBoard(boards); got == nil || got.Name != "Common Board" {
		t.Fatalf("primary board = %+v, want Common Board", got)
	}

	for _, jql := range []string{`project = "LEARN"`, "project in (10116)", "PROJECT = LEARN order by created DESC"} {
		if !wholeProjectFilter.MatchString(jql) {
			t.Errorf("%q should count as the whole project", jql)
		}
	}
	for _, jql := range []string{"", "project = LEARN AND labels = x", "project in (LEARN, DB)", "assignee = currentUser()"} {
		if wholeProjectFilter.MatchString(jql) {
			t.Errorf("%q should not count as the whole project", jql)
		}
	}

	// Without filters (older snapshots) the board placing the most statuses still wins.
	for i := range boards {
		boards[i].FilterJQL = ""
	}
	if got := primaryBoard(boards); got.Name != "Hiring" {
		t.Fatalf("primary board without filters = %s, want Hiring", got.Name)
	}
}

func TestOrderStatusesFollowsPrimaryBoard(t *testing.T) {
	statuses := []Status{
		{ID: "1", Name: "Done", Category: "done"},
		{ID: "2", Name: "In Progress", Category: "indeterminate"},
		{ID: "3", Name: "To Do", Category: "new"},
		{ID: "4", Name: "Test Plan Ready", Category: "new"}, // unused and not on the board
		{ID: "5", Name: "Blocked", Category: "indeterminate"},
	}
	boards := []Board{
		{ID: 9, Name: "small", Columns: []BoardColumn{{Name: "All", StatusIDs: []string{"3"}}}},
		{ID: 2, Name: "main", Columns: []BoardColumn{
			{Name: "To Do", StatusIDs: []string{"3"}},
			{Name: "Doing", StatusIDs: []string{"2"}},
			{Name: "Done", StatusIDs: []string{"1"}},
		}},
	}
	used := map[string]bool{"1": true, "5": true, "77": true}

	got := orderStatuses(statuses, boards, used)
	var names []string
	for _, s := range got {
		names = append(names, s.Name)
	}
	want := "To Do,In Progress,Done,Jira status 77,Blocked"
	if strings.Join(names, ",") != want {
		t.Fatalf("order = %s, want %s", strings.Join(names, ","), want)
	}
	if got[defaultStateIndex(got)].Name != "To Do" {
		t.Fatalf("default state = %q, want To Do", got[defaultStateIndex(got)].Name)
	}
}

func TestDefaultStateIsFirstToDoColumn(t *testing.T) {
	statuses := []Status{
		{ID: "1", Name: "Backlogs", Category: "new"},
		{ID: "2", Name: "In Progress", Category: "indeterminate"},
		{ID: "3", Name: "Done", Category: "done"},
		{ID: "4", Name: "On-Hold", Category: "new"},
	}
	if got := statuses[defaultStateIndex(statuses)].Name; got != "Backlogs" {
		t.Fatalf("default state = %q, want Backlogs", got)
	}
}

func TestOrderStatusesWithoutBoard(t *testing.T) {
	statuses := []Status{
		{ID: "1", Name: "Done", Category: "done"},
		{ID: "2", Name: "Open", Category: "new"},
	}
	got := orderStatuses(statuses, nil, map[string]bool{"1": true, "2": true})
	if got[0].Name != "Open" || got[1].Name != "Done" {
		t.Fatalf("order = %v, want Open before Done", got)
	}
}

func TestUniqueStateNames(t *testing.T) {
	names := uniqueStateNames([]Status{{ID: "1", Name: "Review"}, {ID: "2", Name: "review"}, {ID: "3", Name: ""}})
	if names["1"] != "Review" || names["2"] != "review (2)" || names["3"] != "Status 3" {
		t.Fatalf("names = %v", names)
	}
}

func TestPriorityFor(t *testing.T) {
	for name, want := range map[string]int32{"Highest": 4, "Blocker": 4, "High": 3, "Medium": 2, "Low": 1, "Lowest": 1, "": 0, "Whatever": 0} {
		if got := priorityFor(name); got != want {
			t.Errorf("priorityFor(%q) = %d, want %d", name, got, want)
		}
	}
}

func TestEstimateFor(t *testing.T) {
	f := func(v float64) *float64 { return &v }
	if estimateFor(nil) != nil || estimateFor(f(-1)) != nil {
		t.Fatal("missing or negative points should give no estimate")
	}
	if got := *estimateFor(f(0.5)); got != 1 {
		t.Errorf("0.5 points = %d, want 1", got)
	}
	if got := *estimateFor(f(5000)); got != maxEstimate {
		t.Errorf("5000 points = %d, want %d", got, maxEstimate)
	}
}

func TestCycleDates(t *testing.T) {
	now := time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC)
	start := time.Date(2026, 11, 1, 10, 0, 0, 0, time.UTC)
	end := time.Date(2026, 11, 14, 10, 0, 0, 0, time.UTC)
	done := time.Date(2026, 11, 16, 10, 0, 0, 0, time.UTC)

	s, e := cycleDates(Sprint{State: "closed", StartDate: &start, EndDate: &end, CompleteDate: &done}, now)
	if s.Format("2006-01-02") != "2026-11-01" || e.Format("2006-01-02") != "2026-11-16" {
		t.Errorf("closed sprint = %s..%s", s, e)
	}
	s, e = cycleDates(Sprint{State: "future"}, now)
	if s.Format("2006-01-02") != "2026-12-18" || e.Format("2006-01-02") != "2027-01-01" {
		t.Errorf("future sprint without dates = %s..%s", s, e)
	}
	before := time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)
	s, e = cycleDates(Sprint{State: "active", StartDate: &start, EndDate: &before}, now)
	if e.Before(s) {
		t.Errorf("end %s before start %s", e, s)
	}
}

func TestLatestSprintPrefersOpenSprint(t *testing.T) {
	early := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	late := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	sprints := map[int64]Sprint{
		1: {ID: 1, State: "closed", StartDate: &late},
		2: {ID: 2, State: "active", StartDate: &early},
		3: {ID: 3, State: "closed", StartDate: &early},
	}
	if id, ok := latestSprint([]int64{1, 2, 3, 99}, sprints); !ok || id != 2 {
		t.Fatalf("latestSprint = %d, %v; want 2", id, ok)
	}
	if id, ok := latestSprint([]int64{1, 3}, sprints); !ok || id != 1 {
		t.Fatalf("latestSprint among closed = %d; want the later one, 1", id)
	}
	if _, ok := latestSprint([]int64{99}, sprints); ok {
		t.Fatal("unknown sprint should not be picked")
	}
}

func TestUsers(t *testing.T) {
	if got := placeholderEmail("70121:a8f0-XY"); got != "jira-70121-a8f0-xy@"+placeholderDomain {
		t.Errorf("placeholderEmail = %q", got)
	}
	if got := usernameBase("Ada.L@example.com", "Ada L"); got != "ada.l" {
		t.Errorf("usernameBase from email = %q", got)
	}
	if got := usernameBase(placeholderEmail("x"), "Jira Automation"); got != "jira.automation" {
		t.Errorf("usernameBase from name = %q", got)
	}
	taken := map[string]bool{"ada": true}
	if got := uniqueName("Ada", taken); got != "Ada2" {
		t.Errorf("uniqueName = %q", got)
	}
	if first, last := splitName("  Mary  Ann   Lee "); first != "Mary" || last != "Ann Lee" {
		t.Errorf("splitName = %q %q", first, last)
	}
}

func TestIssueKeys(t *testing.T) {
	if issueNumber("EAND-10245") != 10245 || projectKeyOf("EAND-10245") != "EAND" {
		t.Fatal("bad key parsing")
	}
	if issueNumber("nope") != 0 || issueNumber("A-0") != 0 || projectKeyOf("-1") != "" {
		t.Fatal("bad keys should give zero values")
	}
}

func TestModuleStatusFor(t *testing.T) {
	now := time.Date(2026, 12, 18, 0, 0, 0, 0, time.UTC)
	past := now.AddDate(0, -1, 0)
	if moduleStatusFor(Version{Released: true}, now) != "completed" ||
		moduleStatusFor(Version{Archived: true}, now) != "cancelled" ||
		moduleStatusFor(Version{StartDate: &past}, now) != "in_progress" ||
		moduleStatusFor(Version{}, now) != "planned" {
		t.Fatal("unexpected module status")
	}
}

func TestWorkTypeLabel(t *testing.T) {
	cases := map[string]string{"Bug": "Bug", " Story ": "Story", "Subtask": "", "Sub-task": "", "QA_Bugs": "QA_Bugs"}
	for name, want := range cases {
		if got := workTypeLabel(name); got != want {
			t.Errorf("workTypeLabel(%q) = %q, want %q", name, got, want)
		}
	}
	if !isEpic(&Issue{TypeName: "Workstream", TypeLevel: 1}) || !isEpic(&Issue{TypeName: "Epic"}) || isEpic(&Issue{TypeName: "Story"}) {
		t.Fatal("isEpic")
	}
	if workTypeColor("BUG") != "#EF4444" || workTypeColor("Spike") != typeLabelColor {
		t.Fatal("work type colours")
	}
}
