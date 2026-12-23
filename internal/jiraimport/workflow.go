package jiraimport

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// convertWorkflows turns a page of Jira workflows into the snapshot's form, with
// status references resolved to status ids.
func convertWorkflows(page apiWorkflowPage) []Workflow {
	ids := map[string]string{}
	for _, s := range page.Statuses {
		if s.ID != "" {
			ids[s.StatusReference] = s.ID
		}
	}
	id := func(ref string) string {
		if v, ok := ids[ref]; ok {
			return v
		}
		return ref
	}

	out := make([]Workflow, 0, len(page.Values))
	for _, w := range page.Values {
		wf := Workflow{ID: w.ID, Name: w.Name}
		for _, s := range w.Statuses {
			wf.StatusIDs = append(wf.StatusIDs, id(s.StatusReference))
		}
		for _, t := range w.Transitions {
			tr := Transition{Name: t.Name, Initial: t.Type == "INITIAL", ToID: id(t.ToStatusReference), Rules: transitionRules(t)}
			if !tr.Initial && t.Type != "GLOBAL" {
				for _, l := range t.Links {
					if l.FromStatusReference != "" {
						tr.FromIDs = append(tr.FromIDs, id(l.FromStatusReference))
					}
				}
				// A directed transition drawn from no status can never be taken.
				if len(tr.FromIDs) == 0 {
					continue
				}
			}
			if tr.ToID != "" {
				wf.Transitions = append(wf.Transitions, tr)
			}
		}
		out = append(out, wf)
	}
	return out
}

// transitionRules describes a transition's validators and conditions. The permission
// check every transition carries is left out: Bureaucat's project roles cover it.
func transitionRules(t apiTransition) []string {
	var out []string
	add := func(r apiRule) {
		key := strings.TrimPrefix(r.RuleKey, "system:")
		if key == "" || key == "check-permission-validator" {
			return
		}
		if rt, ok := r.Parameters["ruleType"].(string); ok && rt != "" {
			key = rt
		}
		if f, ok := r.Parameters["fieldsRequired"].(string); ok && f != "" {
			key += " " + f
		}
		out = append(out, key)
	}
	for _, v := range t.Validators {
		add(v)
	}
	var walk func(g *apiRuleGroup)
	walk = func(g *apiRuleGroup) {
		if g == nil {
			return
		}
		for _, c := range g.Conditions {
			add(c)
		}
		for i := range g.ConditionGroups {
			walk(&g.ConditionGroups[i])
		}
	}
	walk(t.Conditions)
	return out
}

// withWorkflowStatuses adds to used every status of a workflow that has a used one, so
// a workflow comes over whole: a step no issue is in today is still on the way through it.
// A workflow none of whose statuses is used belongs to an issue type nobody uses.
func withWorkflowStatuses(used map[string]bool, wfs []Workflow) map[string]bool {
	out := maps.Clone(used)
	for _, wf := range wfs {
		inUse := false
		for _, id := range wf.StatusIDs {
			if used[id] {
				inUse = true
				break
			}
		}
		if !inUse {
			continue
		}
		for _, id := range wf.StatusIDs {
			out[id] = true
		}
	}
	return out
}

// workflowGraph is a project's Jira workflows merged into one, since a Bureaucat
// project has a single workflow. A status two workflows share joins them, so the
// merged graph allows every move Jira allows and may allow a few more.
type workflowGraph struct {
	statuses map[string]bool           // statuses that are in some workflow
	entries  []string                  // statuses new issues start in
	edges    [][2]string               // from, to status ids, in first-seen order
	required map[string]requiredFields // fields a transition into a status requires
	rules    []string                  // "<transition>: <rule>" for rules Bureaucat does not keep
}

// requiredFields are the fields a Bureaucat state can require before a task enters it.
type requiredFields struct {
	DueDate, Assignee, Estimate bool
}

func (r requiredFields) any() bool { return r.DueDate || r.Assignee || r.Estimate }

func (r requiredFields) or(o requiredFields) requiredFields {
	return requiredFields{DueDate: r.DueDate || o.DueDate, Assignee: r.Assignee || o.Assignee, Estimate: r.Estimate || o.Estimate}
}

// keptRule splits off the part of a rule Bureaucat keeps: a required due date, assignee
// or story points (one of storyPoints, the site's story point field ids) becomes a
// requirement of the state the transition leads to. rest is the part left behind.
func keptRule(rule string, storyPoints []string) (req requiredFields, rest string) {
	fields, ok := strings.CutPrefix(rule, "fieldRequired ")
	if !ok {
		return requiredFields{}, rule
	}
	var others []string
	for _, f := range strings.Split(fields, ",") {
		switch f = strings.TrimSpace(f); {
		case f == "duedate":
			req.DueDate = true
		case f == "assignee":
			req.Assignee = true
		case slices.Contains(storyPoints, f):
			req.Estimate = true
		case f != "":
			others = append(others, f)
		}
	}
	if len(others) == 0 {
		return req, ""
	}
	return req, "fieldRequired " + strings.Join(others, ",")
}

func mergeWorkflows(wfs []Workflow, storyPoints []string) workflowGraph {
	g := workflowGraph{statuses: map[string]bool{}, required: map[string]requiredFields{}}
	seenEntry := map[string]bool{}
	seenEdge := map[[2]string]bool{}
	seenRule := map[string]bool{}
	for _, wf := range wfs {
		for _, id := range wf.StatusIDs {
			g.statuses[id] = true
		}
		for _, t := range wf.Transitions {
			if t.Initial {
				if !seenEntry[t.ToID] {
					seenEntry[t.ToID] = true
					g.entries = append(g.entries, t.ToID)
				}
				continue
			}
			from := t.FromIDs
			if len(from) == 0 {
				from = wf.StatusIDs
			}
			for _, f := range from {
				e := [2]string{f, t.ToID}
				if f == t.ToID || seenEdge[e] {
					continue
				}
				seenEdge[e] = true
				g.edges = append(g.edges, e)
			}
			for _, r := range t.Rules {
				req, rest := keptRule(r, storyPoints)
				if req.any() {
					g.required[t.ToID] = g.required[t.ToID].or(req)
				}
				if rest == "" {
					continue
				}
				k := t.Name + ": " + rest
				if !seenRule[k] {
					seenRule[k] = true
					g.rules = append(g.rules, k)
				}
			}
		}
	}
	return g
}

// workflowEnforceable reports whether every state is in the workflow. Enforcing one
// that misses a state would leave that state's tasks with no way out.
func workflowEnforceable(g workflowGraph, states []Status) bool {
	for _, s := range states {
		if !g.statuses[s.ID] {
			return false
		}
	}
	return len(g.edges) > 0
}

// Layout of the workflow editor's "Reset layout": a column per state type.
var workflowTypeColumn = map[string]int{"backlog": 0, "unstarted": 1, "started": 2, "completed": 3, "cancelled": 4}

const workflowColGap, workflowRowGap = 240, 100

// writeWorkflow keeps the project's Jira workflows as its Bureaucat workflow. It is
// enforced only when every state is part of it; otherwise it is saved switched off.
func (pl *projectLoad) writeWorkflow(ctx context.Context, tx pgx.Tx) error {
	if len(pl.project.Workflows) == 0 {
		return nil
	}
	g := mergeWorkflows(pl.project.Workflows, pl.site.Fields.StoryPoints)
	workflowID := uuid.New() // the project's default workflow

	entry := map[uuid.UUID]bool{pl.defState: true} // new tasks start in the default state
	for _, id := range g.entries {
		if st, ok := pl.states[id]; ok {
			entry[st] = true
		}
	}
	rows := map[string]int{}
	var stateRows [][]any
	for _, s := range pl.stateOrder {
		st := pl.states[s.ID]
		if !g.statuses[s.ID] && st != pl.defState {
			continue
		}
		t := stateTypeFor(s)
		x, y := workflowTypeColumn[t]*workflowColGap, rows[t]*workflowRowGap
		rows[t]++
		req := g.required[s.ID]
		stateRows = append(stateRows, []any{workflowID, st, pl.projectID, entry[st], float64(x), float64(y), req.DueDate, req.Assignee, req.Estimate})
		if req.DueDate {
			pl.res.WorkflowDueDateStates = append(pl.res.WorkflowDueDateStates, pl.stateNames[s.ID])
		}
		if req.Assignee {
			pl.res.WorkflowAssigneeStates = append(pl.res.WorkflowAssigneeStates, pl.stateNames[s.ID])
		}
		if req.Estimate {
			pl.res.WorkflowEstimateStates = append(pl.res.WorkflowEstimateStates, pl.stateNames[s.ID])
		}
	}

	var edgeRows [][]any
	for _, e := range g.edges {
		from, ok1 := pl.states[e[0]]
		to, ok2 := pl.states[e[1]]
		// A status that got no state (an unused issue type's) takes its moves with it.
		if ok1 && ok2 && from != to {
			edgeRows = append(edgeRows, []any{uuid.New(), workflowID, pl.projectID, from, to})
		}
	}

	enabled := workflowEnforceable(g, pl.stateOrder)
	pl.res.WorkflowTransitions = len(edgeRows)
	pl.res.WorkflowEnforced = enabled
	pl.res.WorkflowRulesNotKept = g.rules
	if !enabled {
		pl.logf("%s: workflow saved switched off: some states are in no Jira workflow", pl.project.Key)
	}

	if _, err := tx.Exec(ctx,
		`INSERT INTO workflows (id, project_id, name, is_default, enabled, created_at, updated_at) VALUES ($1, $2, 'Default', TRUE, $3, $4, $4)`,
		workflowID, pl.projectID, enabled, pl.now); err != nil {
		return err
	}
	if err := copyRows(ctx, tx, "workflow_states",
		[]string{"workflow_id", "state_id", "project_id", "is_entry", "pos_x", "pos_y", "requires_due_date", "requires_assignee", "requires_estimate"}, stateRows); err != nil {
		return fmt.Errorf("states: %w", err)
	}
	return copyRows(ctx, tx, "workflow_transitions",
		[]string{"id", "workflow_id", "project_id", "from_state_id", "to_state_id"}, edgeRows)
}
