package jiraimport

import (
	"fmt"
	"sort"
	"strings"
	"testing"
)

func edgeList(g workflowGraph) string {
	var out []string
	for _, e := range g.edges {
		out = append(out, e[0]+">"+e[1])
	}
	return strings.Join(out, ",")
}

func TestConvertGraphKeepsWorkflowsApart(t *testing.T) {
	work := convertGraph(Workflow{Name: "Work", StatusIDs: []string{"backlog", "doing", "hold", "done"}, Transitions: []Transition{
		{Name: "Create", Initial: true, ToID: "backlog"},
		{Name: "Hold", ToID: "hold"},
		{Name: "Done", FromIDs: []string{"doing"}, ToID: "done", Rules: []string{"fieldRequired duedate,customfield_10026"}},
	}}, nil)
	bugs := convertGraph(Workflow{Name: "Bugs", StatusIDs: []string{"todo", "hold", "done"}, Transitions: []Transition{
		{Name: "Create", Initial: true, ToID: "todo"},
		{Name: "Hold", FromIDs: []string{"todo"}, ToID: "hold"},
	}}, nil)
	// A global transition comes from every other status of its own workflow, never from
	// itself; a status the two share joins nothing.
	if got := edgeList(work); got != "backlog>hold,doing>hold,done>hold,doing>done" {
		t.Fatalf("work edges = %s", got)
	}
	if got := edgeList(bugs); got != "todo>hold" {
		t.Fatalf("bug edges = %s", got)
	}
	if strings.Join(work.entries, ",") != "backlog" || strings.Join(bugs.entries, ",") != "todo" {
		t.Fatalf("entries = %v, %v", work.entries, bugs.entries)
	}
	// The due date is kept, on the state the transition leads to, in the workflow whose
	// transition required it; a field the site does not know as story points is not.
	if strings.Join(work.rules, ",") != "Done: fieldRequired customfield_10026" || work.required["done"] != (requiredFields{DueDate: true}) || len(work.required) != 1 {
		t.Fatalf("work rules = %v, required = %v", work.rules, work.required)
	}
	if len(bugs.rules) != 0 || len(bugs.required) != 0 {
		t.Fatalf("bug rules = %v, required = %v", bugs.rules, bugs.required)
	}
	if !bugs.statuses["todo"] || !bugs.statuses["done"] || bugs.statuses["backlog"] || work.statuses["todo"] {
		t.Fatalf("statuses = %v, %v", work.statuses, bugs.statuses)
	}
}

func TestPickDefaultWorkflow(t *testing.T) {
	wfs := []Workflow{{Name: "Bugs", IssueTypes: []string{"Bug"}}, {Name: "Main", IssueTypes: []string{"Story", "Task"}}}
	if got := pickDefaultWorkflow(wfs, map[string]int{"Story": 5, "Bug": 2}); got != 1 {
		t.Fatalf("default = %d, want the Story workflow", got)
	}
	if got := pickDefaultWorkflow(wfs, map[string]int{"Story": 1, "Task": 1, "Bug": 2}); got != 0 {
		t.Fatalf("default = %d, want the first on a tie", got)
	}
	// Workflows of an old snapshot claim no types: the first wins.
	if got := pickDefaultWorkflow([]Workflow{{Name: "A"}, {Name: "B"}}, map[string]int{"Story": 3}); got != 0 {
		t.Fatalf("default = %d", got)
	}
}

func TestPlanWorkflowsKeepsTypesWithTheirWorkflow(t *testing.T) {
	p := &Project{
		Workflows: []Workflow{
			{Name: "Flow", IssueTypes: []string{"Story", "Task"}, StatusIDs: []string{"todo", "doing", "done"}, Transitions: []Transition{
				{Name: "Create", Initial: true, ToID: "todo"},
				{Name: "Go", ToID: "doing"},
				{Name: "Finish", FromIDs: []string{"doing"}, ToID: "done", Rules: []string{"fieldRequired assignee"}},
			}},
			// The same name again, and a bug workflow without an initial transition.
			{Name: "flow", IssueTypes: []string{"Bug", "QA_Bugs"}, StatusIDs: []string{"triage", "todo", "wontfix"}, Transitions: []Transition{
				{Name: "Won't Fix", ToID: "wontfix"},
			}},
			// No issue is in it, through a status or a type.
			{Name: "Service desk", IssueTypes: []string{"Request"}, StatusIDs: []string{"waiting"}},
		},
		IssueTypes: []IssueType{
			{Name: "Bug"}, {Name: "Story"}, {Name: "Task"}, {Name: "Sub-task", Subtask: true}, {Name: "QA_Bugs", Subtask: true}, {Name: "Request"},
		},
	}
	issues := []*Issue{
		{Key: "P-1", TypeName: "Story", StatusID: "doing"},
		{Key: "P-2", TypeName: "story", StatusID: "todo"}, // the same type in other case
		{Key: "P-3", TypeName: "Bug", StatusID: "wontfix"},
		{Key: "P-4", TypeName: "Sub-task", TypeIsSubtask: true, StatusID: "todo", ParentKey: "P-3"},
		{Key: "P-5", TypeName: "QA_Bugs", TypeIsSubtask: true, StatusID: "todo", ParentKey: "P-1"},
		{Key: "P-6", TypeName: "QA_Bugs", TypeIsSubtask: true, StatusID: "todo"}, // parent not in the project
		{Key: "P-7", TypeName: "Epic", StatusID: "todo"},                         // a type no workflow claims
		{Key: "P-8", TypeName: "Story", StatusID: "todo"},
		{Key: "P-9", TypeName: "Story", StatusID: "todo"},
		{Key: "P-10", TypeName: "Story", StatusID: "todo"},
	}
	kept := keptWorkflows(p.Workflows, issues)
	if len(kept) != 2 {
		t.Fatalf("kept %d workflows, want the two in use", len(kept))
	}
	states := []Status{{ID: "todo", Name: "To Do", Category: "new"}, {ID: "doing", Name: "Doing", Category: "indeterminate"},
		{ID: "done", Name: "Done", Category: "done"}, {ID: "triage", Name: "Triage", Category: "new"}, {ID: "wontfix", Name: "Won't Fix", Category: "done"}}
	wi := planWorkflows(p, issues, kept, states, 0, nil)

	var types []string
	for _, ty := range wi.types {
		wf := ""
		if ty.workflow >= 0 {
			wf = wi.workflows[ty.workflow].name
		}
		types = append(types, ty.name+"="+wf)
	}
	// Types follow the project's type order; the epic, which no workflow claims, follows
	// the default. The claimed subtask type QA_Bugs gets a type; Sub-task, unclaimed, none.
	if got := strings.Join(types, ","); got != "Bug=flow (2),Story=Flow,QA_Bugs=flow (2),Epic=" {
		t.Fatalf("types = %s", got)
	}
	typeOf := func(key string) string {
		if i, ok := wi.issueType[key]; ok {
			return wi.types[i].name
		}
		return ""
	}
	// A subtask of a claimed type keeps it, wherever its parent is; one of an unclaimed
	// type takes its parent's.
	for key, want := range map[string]string{"P-1": "Story", "P-2": "Story", "P-3": "Bug", "P-4": "Bug", "P-5": "QA_Bugs", "P-6": "QA_Bugs", "P-7": "Epic"} {
		if got := typeOf(key); got != want {
			t.Errorf("%s type = %q, want %q", key, got, want)
		}
	}

	flow, bugs := wi.workflows[0], wi.workflows[1]
	if !flow.isDefault || bugs.isDefault {
		t.Fatalf("default: Flow %v, bugs %v", flow.isDefault, bugs.isDefault)
	}
	// Flow's tasks (its stories, and the epic by default) are all in its states.
	if !flow.enabled || strings.Join(statusIDs(flow.states), ",") != "todo,doing,done" || strings.Join(keys(flow.entry), ",") != "todo" {
		t.Fatalf("Flow = enabled %v, states %v, entries %v", flow.enabled, statusIDs(flow.states), keys(flow.entry))
	}
	// Without an initial transition the bug workflow's tasks start in the project's
	// default state, To Do, which it has.
	if !bugs.enabled || strings.Join(statusIDs(bugs.states), ",") != "todo,triage,wontfix" || strings.Join(keys(bugs.entry), ",") != "todo" {
		t.Fatalf("bugs = enabled %v, states %v, entries %v", bugs.enabled, statusIDs(bugs.states), keys(bugs.entry))
	}
	r := flow.result()
	if r.Name != "Flow" || !r.Default || !r.Enforced || r.Transitions != 3 || strings.Join(r.IssueTypes, ",") != "Story,Task" ||
		strings.Join(r.AssigneeStates, ",") != "Done" || len(r.DueDateStates) != 0 {
		t.Fatalf("Flow result = %+v", r)
	}
	if r := bugs.result(); r.Name != "flow (2)" || r.Default || r.Transitions != 2 {
		t.Fatalf("bug result = %+v", r)
	}
}

func TestSubtasksFollowTheirOwnTypesWorkflow(t *testing.T) {
	p := &Project{
		Workflows: []Workflow{
			{Name: "Work", IssueTypes: []string{"Story"}, StatusIDs: []string{"todo", "doing"}, Transitions: []Transition{{Name: "Go", ToID: "doing"}}},
			{Name: "Bugs", IssueTypes: []string{"QA_Bugs", "Sub-task"}, StatusIDs: []string{"todo", "retest"}, Transitions: []Transition{{Name: "Retest", ToID: "retest"}}},
		},
		IssueTypes: []IssueType{{Name: "Story"}, {Name: "QA_Bugs", Subtask: true}, {Name: "Sub-task", Subtask: true}, {Name: "Design", Subtask: true}},
	}
	issues := []*Issue{
		{Key: "P-1", TypeName: "Story", StatusID: "doing"},
		// Claimed subtask types keep their own type, and with it their own workflow.
		{Key: "P-2", TypeName: "QA_Bugs", TypeIsSubtask: true, StatusID: "retest", ParentKey: "P-1"},
		{Key: "P-3", TypeName: "qa_bugs", TypeIsSubtask: true, StatusID: "todo", ParentKey: "P-1"},
		{Key: "P-4", TypeName: "Sub-task", TypeIsSubtask: true, StatusID: "retest", ParentKey: "P-1"},
		// No workflow claims Design: the subtask takes its parent's type.
		{Key: "P-5", TypeName: "Design", TypeIsSubtask: true, StatusID: "todo", ParentKey: "P-1"},
	}
	states := []Status{{ID: "todo", Name: "To Do", Category: "new"}, {ID: "doing", Name: "Doing", Category: "indeterminate"}, {ID: "retest", Name: "Retest", Category: "indeterminate"}}
	wi := planWorkflows(p, issues, keptWorkflows(p.Workflows, issues), states, 0, nil)

	var types []string
	for _, ty := range wi.types {
		types = append(types, ty.name+"="+wi.workflows[ty.workflow].name)
	}
	if got := strings.Join(types, ","); got != "Story=Work,QA_Bugs=Bugs,Sub-task=Bugs" {
		t.Fatalf("types = %s", got)
	}
	for key, want := range map[string]string{"P-1": "Story", "P-2": "QA_Bugs", "P-3": "QA_Bugs", "P-4": "Sub-task", "P-5": "Story"} {
		if i, ok := wi.issueType[key]; !ok || wi.types[i].name != want {
			t.Errorf("%s type = %v, want %s", key, wi.types, want)
		}
	}
	// Retest is only in Bugs: with the subtasks there, both workflows can be enforced.
	if work, bugs := wi.workflows[0], wi.workflows[1]; !work.enabled || !bugs.enabled {
		t.Fatalf("work enabled %v, bugs enabled %v", work.enabled, bugs.enabled)
	}
}

func TestPlanWorkflowsSwitchesOffAWorkflowMissingItsTasksStates(t *testing.T) {
	p := &Project{Workflows: []Workflow{
		{Name: "Work", IssueTypes: []string{"Story"}, StatusIDs: []string{"todo", "done"}, Transitions: []Transition{{Name: "Done", ToID: "done"}}},
		{Name: "Bugs", IssueTypes: []string{"Bug"}, StatusIDs: []string{"todo", "wontfix"}, Transitions: []Transition{{Name: "Won't Fix", ToID: "wontfix"}}},
	}}
	// A story sits in Won't Fix, which only the bug workflow has.
	issues := []*Issue{{Key: "P-1", TypeName: "Story", StatusID: "wontfix"}, {Key: "P-2", TypeName: "Story", StatusID: "todo"}, {Key: "P-3", TypeName: "Bug", StatusID: "todo"}}
	states := []Status{{ID: "todo", Name: "To Do", Category: "new"}, {ID: "done", Name: "Done", Category: "done"}, {ID: "wontfix", Name: "Won't Fix", Category: "done"}}
	wi := planWorkflows(p, issues, keptWorkflows(p.Workflows, issues), states, 0, nil)
	if work, bugs := wi.workflows[0], wi.workflows[1]; !work.isDefault || work.enabled || !bugs.enabled {
		t.Fatalf("work default %v enabled %v, bugs enabled %v", work.isDefault, work.enabled, bugs.enabled)
	}
	// No workflows, no default.
	if wi := planWorkflows(&Project{}, issues, nil, states, 0, nil); len(wi.workflows) != 0 || len(wi.types) != 2 || wi.types[0].workflow != -1 {
		t.Fatalf("without workflows: %+v", wi)
	}
}

func TestDefaultWorkflowWithoutTheDefaultStatusIsSavedOff(t *testing.T) {
	// The board puts the bugs' Triage first, so it is the project's default state, while
	// the story workflow owns the most issues and is the default workflow.
	states := []Status{{ID: "triage", Name: "Triage", Category: "new"}, {ID: "todo", Name: "To Do", Category: "new"}, {ID: "done", Name: "Done", Category: "done"}}
	p := &Project{Workflows: []Workflow{
		{Name: "Work", IssueTypes: []string{"Story"}, StatusIDs: []string{"todo", "done"}, Transitions: []Transition{{Name: "Done", ToID: "done"}}},
		{Name: "Bugs", IssueTypes: []string{"Bug"}, StatusIDs: []string{"triage", "done"}, Transitions: []Transition{{Name: "Done", ToID: "done"}}},
	}}
	issues := []*Issue{{Key: "P-1", TypeName: "Story", StatusID: "todo"}, {Key: "P-2", TypeName: "Story", StatusID: "done"}, {Key: "P-3", TypeName: "Bug", StatusID: "triage"}}
	wi := planWorkflows(p, issues, keptWorkflows(p.Workflows, issues), states, 0, nil)
	// No story is in Triage, but new tasks start there with no way out: Work stays off.
	work := wi.workflows[0]
	if !work.isDefault || work.enabled || !work.entry["triage"] || strings.Join(statusIDs(work.states), ",") != "triage,todo,done" {
		t.Fatalf("work = default %v, enabled %v, entries %v, states %v", work.isDefault, work.enabled, keys(work.entry), statusIDs(work.states))
	}
	if !wi.workflows[1].enabled {
		t.Fatal("bugs should be enforced")
	}

	// Control: when the default workflow has the default status, it is enforced.
	p.Workflows[0].StatusIDs = []string{"triage", "todo", "done"}
	wi = planWorkflows(p, issues, keptWorkflows(p.Workflows, issues), states, 0, nil)
	if work := wi.workflows[0]; !work.isDefault || !work.enabled || !work.entry["triage"] {
		t.Fatalf("work = default %v, enabled %v, entries %v", work.isDefault, work.enabled, keys(work.entry))
	}
}

func statusIDs(ss []Status) []string {
	var out []string
	for _, s := range ss {
		out = append(out, s.ID)
	}
	return out
}

func keys(m map[string]bool) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func TestWorkflowEnforceable(t *testing.T) {
	g := convertGraph(Workflow{Name: "W", StatusIDs: []string{"a", "b"}, Transitions: []Transition{{Name: "B", ToID: "b"}}}, nil)
	cases := []struct {
		states []string
		want   bool
	}{
		{[]string{"a", "b"}, true},
		{[]string{"a"}, true},
		// A state its tasks are in that the workflow lacks would trap them.
		{[]string{"a", "b", "orphan"}, false},
	}
	for _, c := range cases {
		var states []Status
		for _, id := range c.states {
			states = append(states, Status{ID: id})
		}
		if got := workflowEnforceable(g, states); got != c.want {
			t.Errorf("states %v: enforceable = %v, want %v", c.states, got, c.want)
		}
	}
	if workflowEnforceable(convertGraph(Workflow{Name: "Empty", StatusIDs: []string{"a"}}, nil), []Status{{ID: "a"}}) {
		t.Error("a workflow without moves must not be enforced")
	}
}

func TestTransitionRules(t *testing.T) {
	tr := apiTransition{
		Validators: []apiRule{
			{RuleKey: "system:check-permission-validator"},
			{RuleKey: "system:validate-field-value", Parameters: map[string]any{"ruleType": "fieldRequired", "fieldsRequired": "duedate"}},
		},
		Conditions: &apiRuleGroup{
			Conditions:      []apiRule{{RuleKey: "system:restrict-issue-transition"}},
			ConditionGroups: []apiRuleGroup{{Conditions: []apiRule{{RuleKey: "connect:previous-status"}}}},
		},
	}
	got := fmt.Sprint(transitionRules(tr))
	if got != "[fieldRequired duedate restrict-issue-transition connect:previous-status]" {
		t.Fatalf("rules = %s", got)
	}
}

func TestWithWorkflowStatusesKeepsWholeWorkflowsInUse(t *testing.T) {
	wfs := []Workflow{
		{Name: "Bugs", StatusIDs: []string{"todo", "fixing", "retest", "passed"}},
		{Name: "Service desk", StatusIDs: []string{"waiting", "resolved"}},
	}
	got := withWorkflowStatuses(map[string]bool{"todo": true, "elsewhere": true}, wfs)
	for _, id := range []string{"todo", "fixing", "retest", "passed", "elsewhere"} {
		if !got[id] {
			t.Errorf("%s should be kept", id)
		}
	}
	if got["waiting"] || got["resolved"] {
		t.Errorf("an unused workflow's statuses should not be kept: %v", got)
	}
}

func TestKeptRule(t *testing.T) {
	storyPoints := []string{"customfield_10016", "customfield_10026"}
	cases := []struct {
		rule, rest string
		req        requiredFields
	}{
		{"fieldRequired duedate", "", requiredFields{DueDate: true}},
		{"fieldRequired duedate,customfield_10099", "fieldRequired customfield_10099", requiredFields{DueDate: true}},
		{"fieldRequired assignee, customfield_10026", "", requiredFields{Assignee: true, Estimate: true}},
		{"fieldRequired assignee,duedate,customfield_10016,reporter", "fieldRequired reporter", requiredFields{DueDate: true, Assignee: true, Estimate: true}},
		{"restrict-issue-transition", "restrict-issue-transition", requiredFields{}},
	}
	for _, c := range cases {
		if req, rest := keptRule(c.rule, storyPoints); req != c.req || rest != c.rest {
			t.Errorf("keptRule(%q) = %+v, %q; want %+v, %q", c.rule, req, rest, c.req, c.rest)
		}
	}
}
