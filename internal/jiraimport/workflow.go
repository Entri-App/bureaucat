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
		if !hasUsedStatus(wf, used) {
			continue
		}
		for _, id := range wf.StatusIDs {
			out[id] = true
		}
	}
	return out
}

func hasUsedStatus(wf Workflow, used map[string]bool) bool {
	for _, id := range wf.StatusIDs {
		if used[id] {
			return true
		}
	}
	return false
}

// typeKey is how issue type names are matched: Bureaucat's type names are unique
// regardless of case.
func typeKey(name string) string { return strings.ToLower(strings.TrimSpace(name)) }

// keptWorkflows returns the Jira workflows the import keeps: those an issue is in,
// through a status it is in or a type the workflow claims.
func keptWorkflows(wfs []Workflow, issues []*Issue) []Workflow {
	used, types := map[string]bool{}, map[string]bool{}
	for _, is := range issues {
		used[is.StatusID] = true
		types[typeKey(is.TypeName)] = true
	}
	var out []Workflow
	for _, wf := range wfs {
		keep := hasUsedStatus(wf, used)
		for _, t := range wf.IssueTypes {
			keep = keep || types[typeKey(t)]
		}
		if keep {
			out = append(out, wf)
		}
	}
	return out
}

// workflowGraph is one Jira workflow in Bureaucat's terms.
type workflowGraph struct {
	statuses map[string]bool           // the workflow's statuses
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

// convertGraph turns a Jira workflow into its graph. A global transition comes from
// every other status of the workflow.
func convertGraph(wf Workflow, storyPoints []string) workflowGraph {
	g := workflowGraph{statuses: map[string]bool{}, required: map[string]requiredFields{}}
	seenEntry := map[string]bool{}
	seenEdge := map[[2]string]bool{}
	seenRule := map[string]bool{}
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
	return g
}

// pickDefaultWorkflow returns the index of the workflow whose issue types own the most
// issues; ties go to the first. issueCountByType counts issues by type name.
func pickDefaultWorkflow(wfs []Workflow, issueCountByType map[string]int) int {
	best, most := 0, -1
	for i, wf := range wfs {
		n := 0
		for _, t := range wf.IssueTypes {
			n += issueCountByType[t]
		}
		if n > most {
			best, most = i, n
		}
	}
	return best
}

// maxWorkflowNameLen is the length of workflows.name.
const maxWorkflowNameLen = 100

// uniqueWorkflowNames names each workflow after its Jira workflow, suffixing repeats,
// as workflow names are unique per project.
func uniqueWorkflowNames(wfs []Workflow) []string {
	out := make([]string, len(wfs))
	taken := map[string]bool{}
	for i, wf := range wfs {
		base := truncateRunes(strings.TrimSpace(wf.Name), maxWorkflowNameLen)
		if base == "" {
			base = "Workflow"
		}
		name := base
		for n := 2; taken[strings.ToLower(name)]; n++ {
			suffix := fmt.Sprintf(" (%d)", n)
			name = truncateRunes(base, maxWorkflowNameLen-len(suffix)) + suffix
		}
		taken[strings.ToLower(name)] = true
		out[i] = name
	}
	return out
}

// workflowImport is how a project's Jira workflows and issue types come over: a
// workflow per Jira workflow in use and a task type per work type, each type
// following the workflow that claims it.
type workflowImport struct {
	workflows []importedWorkflow
	types     []importedType
	issueType map[string]int // issue key -> index in types; absent when the task gets no type
}

// importedType is a task type made from a Jira work type.
type importedType struct {
	name, color string
	workflow    int // index in workflows; -1 when no workflow claims the type
}

// importedWorkflow is a Bureaucat workflow made from one Jira workflow.
type importedWorkflow struct {
	jira      Workflow
	name      string
	graph     workflowGraph
	isDefault bool
	states    []Status          // its statuses that got a state, in board order
	entry     map[string]bool   // status ids new tasks may start in
	edges     [][2]string       // its moves between statuses that got a state
	enabled   bool              // every state its tasks are in is part of it
	names     map[string]string // status id -> state name
}

// typeName is the task type name for a Jira work type: its label name, or for the
// plain sub-task type, which gets no label, its own name.
func typeName(jiraName string) string {
	if name := workTypeLabel(jiraName); name != "" {
		return name
	}
	return truncateRunes(strings.TrimSpace(jiraName), maxLabelLen)
}

// importTypes makes a task type for each work type of a main issue, and for each
// subtask work type a workflow claims, in the order of the project's types, and gives
// each issue its type. As in Jira, a subtask follows the workflow of its own type; a
// subtask whose type no workflow claims takes its parent's type.
func importTypes(p *Project, issues []*Issue, wfs []Workflow) ([]importedType, map[string]int) {
	isSubtask := func(is *Issue) bool { return is.TypeIsSubtask || workTypeLabel(is.TypeName) == "" }
	claim := map[string]int{}
	for i, wf := range wfs {
		for _, t := range wf.IssueTypes {
			if _, ok := claim[typeKey(t)]; !ok {
				claim[typeKey(t)] = i
			}
		}
	}
	// ownType reports whether an issue gets a type of its own work type.
	ownType := func(is *Issue) bool {
		if !isSubtask(is) {
			return true
		}
		_, claimed := claim[typeKey(is.TypeName)]
		return claimed && typeName(is.TypeName) != ""
	}
	used := map[string]bool{}
	for _, is := range issues {
		if ownType(is) {
			used[typeKey(typeName(is.TypeName))] = true
		}
	}
	var types []importedType
	byName := map[string]int{}
	add := func(jiraName string) {
		name := typeName(jiraName)
		k := typeKey(name)
		if _, dup := byName[k]; dup || name == "" || !used[k] {
			return
		}
		wf, ok := claim[typeKey(jiraName)]
		if !ok {
			wf = -1
		}
		byName[k] = len(types)
		types = append(types, importedType{name: name, color: workTypeColor(name), workflow: wf})
	}
	for _, it := range p.IssueTypes {
		add(it.Name)
	}
	for _, is := range issues { // types a snapshot without the project's types still names
		if ownType(is) {
			add(is.TypeName)
		}
	}

	byKey := map[string]*Issue{}
	for _, is := range issues {
		byKey[is.Key] = is
	}
	issueType := map[string]int{}
	for _, is := range issues {
		src := is
		if parent, ok := byKey[is.ParentKey]; ok && !ownType(is) && !isSubtask(parent) {
			src = parent
		}
		if i, ok := byName[typeKey(typeName(src.TypeName))]; ok {
			issueType[is.Key] = i
		}
	}
	return types, issueType
}

// planWorkflows works out the workflows and task types of a project. kept are its
// Jira workflows in use (keptWorkflows), states the statuses that got a state, in
// board order, and def the index of the default state.
func planWorkflows(p *Project, issues []*Issue, kept []Workflow, states []Status, def int, storyPoints []string) workflowImport {
	types, issueType := importTypes(p, issues, kept)
	wi := workflowImport{types: types, issueType: issueType}
	if len(kept) == 0 {
		return wi
	}

	counts := map[string]int{}
	for _, i := range issueType {
		counts[typeKey(types[i].name)]++
	}
	byClaim := map[string]int{}
	for _, wf := range kept {
		for _, t := range wf.IssueTypes {
			byClaim[t] = counts[typeKey(typeName(t))]
		}
	}
	defWorkflow := pickDefaultWorkflow(kept, byClaim)

	names := uniqueStateNames(states)
	hasState := map[string]bool{}
	for _, s := range states {
		hasState[s.ID] = true
	}
	defStatus := ""
	if def < len(states) {
		defStatus = states[def].ID
	}

	// The statuses each workflow's tasks are in. A task whose status got no state is
	// in the default state; one with no type, or a type no workflow claims, follows
	// the default workflow.
	used := make([]map[string]bool, len(kept))
	for i := range used {
		used[i] = map[string]bool{}
	}
	for _, is := range issues {
		w := defWorkflow
		if i, ok := issueType[is.Key]; ok && types[i].workflow >= 0 {
			w = types[i].workflow
		}
		st := is.StatusID
		if !hasState[st] {
			st = defStatus
		}
		used[w][st] = true
	}

	wfNames := uniqueWorkflowNames(kept)
	for i, wf := range kept {
		g := convertGraph(wf, storyPoints)
		w := importedWorkflow{jira: wf, name: wfNames[i], graph: g, isDefault: i == defWorkflow, entry: map[string]bool{}, names: names}
		in := map[string]bool{}
		for _, s := range states {
			// The default workflow keeps the default state, where new tasks start.
			if g.statuses[s.ID] || (w.isDefault && s.ID == defStatus) {
				w.states = append(w.states, s)
				in[s.ID] = true
			}
		}
		for _, id := range g.entries {
			if in[id] {
				w.entry[id] = true
			}
		}
		if w.isDefault {
			w.entry[defStatus] = true
		}
		if len(w.entry) == 0 && len(w.states) > 0 {
			if in[defStatus] {
				w.entry[defStatus] = true
			} else {
				w.entry[w.states[0].ID] = true
			}
		}
		for _, e := range g.edges {
			// A status that got no state (an unused issue type's) takes its moves with it.
			if in[e[0]] && in[e[1]] {
				w.edges = append(w.edges, e)
			}
		}
		// New tasks start in the default state. When the Jira workflow lacks it, it has no
		// way out, so it counts as used and the workflow is saved switched off.
		if w.isDefault && !g.statuses[defStatus] {
			used[i][defStatus] = true
		}
		var usedStates []Status
		for _, s := range states {
			if used[i][s.ID] {
				usedStates = append(usedStates, s)
			}
		}
		w.enabled = workflowEnforceable(g, usedStates)
		wi.workflows = append(wi.workflows, w)
	}
	return wi
}

// result reports what the workflow brings over.
func (w importedWorkflow) result() WorkflowResult {
	r := WorkflowResult{
		Name: w.name, IssueTypes: w.jira.IssueTypes, Transitions: len(w.edges), Enforced: w.enabled,
		RulesNotKept: w.graph.rules, Default: w.isDefault,
	}
	for _, s := range w.states {
		req := w.graph.required[s.ID]
		if req.DueDate {
			r.DueDateStates = append(r.DueDateStates, w.names[s.ID])
		}
		if req.Assignee {
			r.AssigneeStates = append(r.AssigneeStates, w.names[s.ID])
		}
		if req.Estimate {
			r.EstimateStates = append(r.EstimateStates, w.names[s.ID])
		}
	}
	return r
}

// workflowEnforceable reports whether every state the workflow's tasks are in (used) is
// part of it. Enforcing one that misses such a state would leave those tasks with no way out.
func workflowEnforceable(g workflowGraph, used []Status) bool {
	for _, s := range used {
		if !g.statuses[s.ID] {
			return false
		}
	}
	return len(g.edges) > 0
}

// Layout of the workflow editor's "Reset layout": a column per state type.
var workflowTypeColumn = map[string]int{"backlog": 0, "unstarted": 1, "started": 2, "completed": 3, "cancelled": 4}

const workflowColGap, workflowRowGap = 240, 100

// writeWorkflows keeps each of the project's Jira workflows in use as a workflow of its
// own, the one whose types own the most issues being the default. A workflow is
// enforced only when every state its tasks are in is part of it; otherwise it is saved
// switched off. A project without Jira workflows gets none.
func (pl *projectLoad) writeWorkflows(ctx context.Context, tx pgx.Tx) error {
	pl.wfs = planWorkflows(pl.project, pl.issues, pl.kept, pl.stateOrder, pl.defIndex, pl.site.Fields.StoryPoints)
	var wfRows, stateRows, edgeRows [][]any
	for _, w := range pl.wfs.workflows {
		id := uuid.New()
		pl.workflowIDs = append(pl.workflowIDs, id)
		wfRows = append(wfRows, []any{id, pl.projectID, w.name, w.isDefault, w.enabled, pl.now, pl.now})
		rows := map[string]int{}
		for _, s := range w.states {
			t := stateTypeFor(s)
			x, y := workflowTypeColumn[t]*workflowColGap, rows[t]*workflowRowGap
			rows[t]++
			req := w.graph.required[s.ID]
			stateRows = append(stateRows, []any{id, pl.states[s.ID], pl.projectID, w.entry[s.ID], float64(x), float64(y), req.DueDate, req.Assignee, req.Estimate})
		}
		for _, e := range w.edges {
			edgeRows = append(edgeRows, []any{uuid.New(), id, pl.projectID, pl.states[e[0]], pl.states[e[1]]})
		}
		pl.res.Workflows = append(pl.res.Workflows, w.result())
		if !w.enabled {
			pl.logf("%s: workflow %q saved switched off: some of its tasks are in states it does not have", pl.project.Key, w.name)
		}
	}
	if err := copyRows(ctx, tx, "workflows",
		[]string{"id", "project_id", "name", "is_default", "enabled", "created_at", "updated_at"}, wfRows); err != nil {
		return err
	}
	if err := copyRows(ctx, tx, "workflow_states",
		[]string{"workflow_id", "state_id", "project_id", "is_entry", "pos_x", "pos_y", "requires_due_date", "requires_assignee", "requires_estimate"}, stateRows); err != nil {
		return fmt.Errorf("states: %w", err)
	}
	return copyRows(ctx, tx, "workflow_transitions",
		[]string{"id", "workflow_id", "project_id", "from_state_id", "to_state_id"}, edgeRows)
}

// writeTaskTypes adds a task type per work type, following the workflow that claims
// it; a type no workflow claims follows the project's default.
func (pl *projectLoad) writeTaskTypes(ctx context.Context, tx pgx.Tx) error {
	rows := make([][]any, 0, len(pl.wfs.types))
	for i, ty := range pl.wfs.types {
		id := uuid.New()
		pl.typeIDs = append(pl.typeIDs, id)
		var wf *uuid.UUID
		if ty.workflow >= 0 {
			wf = &pl.workflowIDs[ty.workflow]
		}
		rows = append(rows, []any{id, pl.projectID, ty.name, ty.color, wf, int32(i), pl.now})
	}
	pl.res.TaskTypes = len(rows)
	return copyRows(ctx, tx, "task_types", []string{"id", "project_id", "name", "color", "workflow_id", "position", "created_at"}, rows)
}

// taskType is the task type of an issue, or nil.
func (pl *projectLoad) taskType(is *Issue) *uuid.UUID {
	if i, ok := pl.wfs.issueType[is.Key]; ok {
		return &pl.typeIDs[i]
	}
	return nil
}
