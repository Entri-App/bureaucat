package jiraimport

import (
	"slices"
	"strings"
	"time"
)

// PlanReport describes what Load would create from a snapshot, without touching Bureaucat.
type PlanReport struct {
	Site     string        `json:"site"`
	Fetched  time.Time     `json:"fetched_at"`
	Users    UserPlan      `json:"users"`
	Projects []ProjectPlan `json:"projects"`
}

// UserPlan summarises the Jira accounts the selected projects mention.
type UserPlan struct {
	Referenced  int `json:"referenced"`
	WithEmail   int `json:"with_email"`
	HiddenEmail int `json:"hidden_email"`
	Inactive    int `json:"inactive"`
	Bots        int `json:"bots"`
}

// ProjectPlan summarises one project.
type ProjectPlan struct {
	Key                string         `json:"key"`
	Name               string         `json:"name"`
	Issues             int            `json:"issues"`
	Comments           int            `json:"comments"`
	Attachments        int            `json:"attachments"`
	AttachmentBytes    int64          `json:"attachment_bytes"`
	MissingAttachments int            `json:"missing_attachments"`
	HistoryChanges     int            `json:"history_changes"`        // Jira change entries
	HistorySkipped     int            `json:"history_skipped_fields"` // changed fields left out (rank, resolution, ...)
	BoardUsed          string         `json:"board_used,omitempty"`
	BoardViews         []string       `json:"board_views,omitempty"` // narrowed boards saved as shared views
	BoardsNotKept      []string       `json:"boards_not_kept,omitempty"`
	States             []StatePlan    `json:"states"`
	Workflows          []WorkflowPlan `json:"workflows,omitempty"` // one per Jira workflow in use
	TaskTypes          []string       `json:"task_types,omitempty"`
	Warnings           []string       `json:"warnings,omitempty"`
	Cycles             int            `json:"cycles"`
	Modules            int            `json:"modules"`
	Labels             int            `json:"labels"`
	Subtasks           int            `json:"subtasks"`
	Epics              int            `json:"epics"`    // each becomes a module plus a task
	InEpics            int            `json:"in_epics"` // work items placed in an epic's module
	ParentsElsewhere   int            `json:"parents_in_other_projects"`
	BlockLinks         int            `json:"block_links"`
	OtherLinks         int            `json:"other_links"`
}

// noIssueTypeUsage warns that a snapshot predates issue type usage: every type then
// follows the project's default workflow.
const noIssueTypeUsage = "snapshot has no issue type usage; re-run fetch for per-type workflows"

// hasIssueTypeUsage reports whether the snapshot recorded which issue types use the
// workflows; a project without workflows needs none.
func hasIssueTypeUsage(wfs []Workflow) bool {
	return len(wfs) == 0 || slices.ContainsFunc(wfs, func(wf Workflow) bool { return len(wf.IssueTypes) > 0 })
}

// WorkflowPlan describes a workflow made from a Jira workflow; see WorkflowResult.
type WorkflowPlan WorkflowResult

// StatePlan shows how one Jira status becomes a state.
type StatePlan struct {
	JiraStatus string `json:"jira_status"`
	State      string `json:"state"`
	Type       string `json:"type"`
	Default    bool   `json:"default,omitempty"`
	Issues     int    `json:"issues"`
}

// Plan reads a snapshot and reports what Load would create.
func Plan(dir string, projects []string) (*PlanReport, error) {
	site, err := readSite(dir)
	if err != nil {
		return nil, err
	}
	keys, err := selectProjects(dir, site, projects)
	if err != nil {
		return nil, err
	}
	rep := &PlanReport{Site: site.BaseURL, Fetched: site.FetchedAt}

	refs, err := referencedUsers(dir, keys)
	if err != nil {
		return nil, err
	}
	for id := range refs {
		u := site.Users[id]
		rep.Users.Referenced++
		switch {
		case u.AccountType == "app":
			rep.Users.Bots++
		case u.Email == "":
			rep.Users.HiddenEmail++
		default:
			rep.Users.WithEmail++
		}
		if !u.Active {
			rep.Users.Inactive++
		}
	}

	for _, key := range keys {
		p, err := readProject(dir, key)
		if err != nil {
			return nil, err
		}
		pp := ProjectPlan{Key: key, Name: p.Name, Modules: len(p.Versions)}
		used := map[string]bool{}
		perStatus := map[string]int{}
		labels := map[string]bool{}
		sprints := map[int64]bool{}
		epicKeys := map[string]bool{}
		var typed []*Issue // what the workflows and task types need of each issue
		if err := readIssues(dir, key, func(is *Issue) error {
			if isEpic(is) {
				epicKeys[is.Key] = true
			}
			return nil
		}); err != nil {
			return nil, err
		}
		err = readIssues(dir, key, func(is *Issue) error {
			pp.Issues++
			typed = append(typed, &Issue{Key: is.Key, TypeName: is.TypeName, TypeIsSubtask: is.TypeIsSubtask, StatusID: is.StatusID, ParentKey: is.ParentKey})
			pp.Comments += len(is.Comments)
			pp.HistoryChanges += len(is.History)
			for _, ch := range is.History {
				for _, it := range ch.Items {
					if historySkipped[strings.ToLower(it.Field)] {
						pp.HistorySkipped++
					}
				}
			}
			used[is.StatusID] = true
			perStatus[is.StatusID]++
			for _, a := range is.Attachments {
				pp.Attachments++
				pp.AttachmentBytes += a.Size
				if a.File == "" {
					pp.MissingAttachments++
				}
			}
			for _, name := range issueLabels(is) {
				labels[name] = true
			}
			for _, id := range is.SprintIDs {
				sprints[id] = true
			}
			if isEpic(is) {
				pp.Epics++
			}
			if is.ParentKey != "" {
				if projectKeyOf(is.ParentKey) != key {
					pp.ParentsElsewhere++
				} else if epicKeys[is.ParentKey] {
					pp.InEpics++
				} else {
					pp.Subtasks++
				}
			}
			for _, l := range is.Links {
				if strings.EqualFold(l.TypeName, "blocks") {
					pp.BlockLinks++
				} else {
					pp.OtherLinks++
				}
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
		pp.Labels = len(labels)
		ownBoard := map[int64]bool{}
		for _, b := range p.Boards {
			ownBoard[b.ID] = true
		}
		// Same rule as writeCycles: sprints of the project's boards plus sprints its issues were in.
		for _, s := range p.Sprints {
			if sprints[s.ID] || ownBoard[s.BoardID] {
				pp.Cycles++
			}
		}

		if b := primaryBoard(p.Boards); b != nil {
			pp.BoardUsed = b.Name
		}
		labelNames := make([]string, 0, len(labels))
		for name := range labels {
			labelNames = append(labelNames, name)
		}
		views, notKept := boardViews(p, labelLookup(labelNames))
		for _, v := range views {
			pp.BoardViews = append(pp.BoardViews, v.Name)
		}
		pp.BoardsNotKept = notKept
		kept := keptWorkflows(p.Workflows, typed)
		ordered := orderStatuses(p.Statuses, p.Boards, withWorkflowStatuses(used, kept))
		names := uniqueStateNames(ordered)
		def := defaultStateIndex(ordered)
		for i, s := range ordered {
			pp.States = append(pp.States, StatePlan{
				JiraStatus: s.Name, State: names[s.ID], Type: stateTypeFor(s),
				Default: i == def, Issues: perStatus[s.ID],
			})
		}
		wi := planWorkflows(p, typed, kept, ordered, def, site.Fields.StoryPoints)
		if !hasIssueTypeUsage(p.Workflows) {
			pp.Warnings = append(pp.Warnings, noIssueTypeUsage)
		}
		for _, w := range wi.workflows {
			pp.Workflows = append(pp.Workflows, WorkflowPlan(w.result()))
		}
		for _, ty := range wi.types {
			pp.TaskTypes = append(pp.TaskTypes, ty.name)
		}
		rep.Projects = append(rep.Projects, pp)
	}
	return rep, nil
}
