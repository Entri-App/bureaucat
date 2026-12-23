package cli

import (
	"testing"

	"bureaucat/internal/jiraimport"
)

func TestWorkflowPlanLine(t *testing.T) {
	got := workflowPlanLine(jiraimport.WorkflowPlan{Name: "Bugs", IssueTypes: []string{"Bug"}, Transitions: 3, Enforced: true, Default: true})
	if want := `workflow "Bugs" (Bug): 3 allowed moves, enforced, default`; got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
	got = workflowPlanLine(jiraimport.WorkflowPlan{Name: "Old", Transitions: 1})
	if want := `workflow "Old": 1 allowed moves, saved switched off: some of its tasks are in states it does not have`; got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}
