package jiraimport

import (
	"reflect"
	"testing"
)

func TestBoardViews(t *testing.T) {
	p := &Project{ID: "10200", Key: "MOB", Name: "Mobile", Boards: []Board{
		{Name: "Common Board", FilterJQL: "project = MOB ORDER BY Rank ASC"},
		{Name: "Payments", FilterJQL: `project in (10200) and labels = "Payments" ORDER BY Rank ASC`},
		{Name: "Android", FilterJQL: "project in (10200) AND labels in (Android, android) ORDER BY Rank ASC"},
		{Name: "People", FilterJQL: "project in (10200) AND labels in (HIRING, ONBOARDING, UNUSED) ORDER BY Rank ASC"},
		{Name: "Features", FilterJQL: `Project = "Mobile" AND issuetype != QA_Bugs AND issuetype != Bug ORDER BY created DESC`},
		{Name: "Bugs", FilterJQL: "project = MOB AND issuetype IN (Bug,QA_Bugs) order by created DESC"},
		{Name: "Team", FilterJQL: "project in (MOB, WEB) ORDER BY Rank ASC"},
		{Name: "Design", FilterJQL: "(assignee in (u1) OR Designer in (u2)) AND project = MOB"},
		{Name: "No subtasks", FilterJQL: "project = MOB AND issuetype != Sub-task"},
		{Name: "Gone", FilterJQL: "project = MOB AND labels = retired"},
		{Name: "Mine", FilterJQL: "project = MOB AND assignee = u1"},
	}}
	label := labelLookup([]string{"Payments", "android", "Android", "HIRING", "ONBOARDING", "Bug", "QA_Bugs", "Task"})
	views, notKept := boardViews(p, label)

	want := []boardView{
		{Name: "Payments", Filters: []labelFilter{{Labels: []string{"Payments"}}}},
		{Name: "Android", Filters: []labelFilter{{Labels: []string{"Android", "android"}}}},
		{Name: "People", Filters: []labelFilter{{Labels: []string{"HIRING", "ONBOARDING"}}}},
		{Name: "Features", Filters: []labelFilter{{None: true, Labels: []string{"QA_Bugs", "Bug"}}}},
		{Name: "Bugs", Filters: []labelFilter{{Labels: []string{"Bug", "QA_Bugs"}}}},
	}
	if !reflect.DeepEqual(views, want) {
		t.Fatalf("views = %+v", views)
	}
	wantNotKept := []string{
		"Team (shows other projects)",
		"Design (uses OR)",
		"No subtasks (filters on sub-tasks)",
		"Gone (its labels are not used)",
		"Mine (filters on assignee)",
	}
	if !reflect.DeepEqual(notKept, wantNotKept) {
		t.Fatalf("not kept = %q", notKept)
	}
}

func TestViewSlug(t *testing.T) {
	taken := map[string]bool{}
	for _, c := range []struct{ name, want string }{
		{"Team Alpha", "team-alpha"},
		{"Team  Alpha!", "team-alpha-2"},
		{"***", "view"},
	} {
		if got := viewSlug(c.name, taken); got != c.want {
			t.Fatalf("viewSlug(%q) = %q, want %q", c.name, got, c.want)
		}
	}
}
