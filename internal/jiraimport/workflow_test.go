package jiraimport

import (
	"fmt"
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

func TestMergeWorkflowsExpandsGlobalsAndJoinsSharedStatuses(t *testing.T) {
	g := mergeWorkflows([]Workflow{
		{Name: "Work", StatusIDs: []string{"backlog", "doing", "hold", "done"}, Transitions: []Transition{
			{Name: "Create", Initial: true, ToID: "backlog"},
			{Name: "Hold", ToID: "hold"},
			{Name: "Done", FromIDs: []string{"doing"}, ToID: "done", Rules: []string{"fieldRequired duedate,customfield_10026"}},
		}},
		{Name: "Bugs", StatusIDs: []string{"todo", "hold", "done"}, Transitions: []Transition{
			{Name: "Create", Initial: true, ToID: "todo"},
			{Name: "Hold", ToID: "hold"},
			{Name: "Done", FromIDs: []string{"doing"}, ToID: "done", Rules: []string{"fieldRequired duedate"}},
		}},
	}, nil)
	// A global transition comes from every other status of its own workflow, never from itself;
	// the bug workflow's repeat of Done adds no second edge or rule.
	if got := edgeList(g); got != "backlog>hold,doing>hold,done>hold,doing>done,todo>hold" {
		t.Fatalf("edges = %s", got)
	}
	if strings.Join(g.entries, ",") != "backlog,todo" {
		t.Fatalf("entries = %v", g.entries)
	}
	// The due date is kept, on the state the transition leads to; a field the site does
	// not know as story points is not.
	if strings.Join(g.rules, ",") != "Done: fieldRequired customfield_10026" || g.required["done"] != (requiredFields{DueDate: true}) || len(g.required) != 1 {
		t.Fatalf("rules = %v, required = %v", g.rules, g.required)
	}
	if !g.statuses["todo"] || !g.statuses["backlog"] || g.statuses["other"] {
		t.Fatalf("statuses = %v", g.statuses)
	}
}

func TestWorkflowEnforceable(t *testing.T) {
	g := mergeWorkflows([]Workflow{{Name: "W", StatusIDs: []string{"a", "b"}, Transitions: []Transition{{Name: "B", ToID: "b"}}}}, nil)
	cases := []struct {
		states []string
		want   bool
	}{
		{[]string{"a", "b"}, true},
		{[]string{"a"}, true},
		// A state no workflow has, such as one made for a status an old workflow left
		// behind, would trap its tasks.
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
	if workflowEnforceable(mergeWorkflows([]Workflow{{Name: "Empty", StatusIDs: []string{"a"}}}, nil), []Status{{ID: "a"}}) {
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
