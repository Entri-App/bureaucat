package jiraimport

import (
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
	Key                string      `json:"key"`
	Name               string      `json:"name"`
	Issues             int         `json:"issues"`
	Comments           int         `json:"comments"`
	Attachments        int         `json:"attachments"`
	AttachmentBytes    int64       `json:"attachment_bytes"`
	MissingAttachments int         `json:"missing_attachments"`
	HistoryChanges     int         `json:"history_changes"`        // Jira change entries
	HistorySkipped     int         `json:"history_skipped_fields"` // changed fields left out (rank, resolution, ...)
	BoardUsed          string      `json:"board_used,omitempty"`
	BoardViews         []string    `json:"board_views,omitempty"` // narrowed boards saved as shared views
	BoardsNotKept      []string    `json:"boards_not_kept,omitempty"`
	States             []StatePlan `json:"states"`
	Workflows          []string    `json:"workflows,omitempty"` // Jira workflows, merged into one
	WorkflowMoves      int         `json:"workflow_transitions"`
	WorkflowEnforced   bool        `json:"workflow_enforced"`
	WorkflowRules      []string    `json:"workflow_rules_not_kept,omitempty"`
	WorkflowDueDate    []string    `json:"workflow_due_date_states,omitempty"`
	WorkflowAssignee   []string    `json:"workflow_assignee_states,omitempty"`
	WorkflowEstimate   []string    `json:"workflow_estimate_states,omitempty"`
	Cycles             int         `json:"cycles"`
	Modules            int         `json:"modules"`
	Labels             int         `json:"labels"`
	Subtasks           int         `json:"subtasks"`
	Epics              int         `json:"epics"`    // each becomes a module plus a task
	InEpics            int         `json:"in_epics"` // work items placed in an epic's module
	ParentsElsewhere   int         `json:"parents_in_other_projects"`
	BlockLinks         int         `json:"block_links"`
	OtherLinks         int         `json:"other_links"`
}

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
		ordered := orderStatuses(p.Statuses, p.Boards, withWorkflowStatuses(used, p.Workflows))
		names := uniqueStateNames(ordered)
		def := defaultStateIndex(ordered)
		for i, s := range ordered {
			pp.States = append(pp.States, StatePlan{
				JiraStatus: s.Name, State: names[s.ID], Type: stateTypeFor(s),
				Default: i == def, Issues: perStatus[s.ID],
			})
		}
		if len(p.Workflows) > 0 {
			g := mergeWorkflows(p.Workflows, site.Fields.StoryPoints)
			kept := map[string]bool{}
			for _, s := range ordered {
				kept[s.ID] = true
			}
			for _, wf := range p.Workflows {
				pp.Workflows = append(pp.Workflows, wf.Name)
			}
			for _, e := range g.edges {
				if kept[e[0]] && kept[e[1]] {
					pp.WorkflowMoves++
				}
			}
			pp.WorkflowEnforced = workflowEnforceable(g, ordered)
			for _, st := range ordered {
				req := g.required[st.ID]
				if req.DueDate {
					pp.WorkflowDueDate = append(pp.WorkflowDueDate, names[st.ID])
				}
				if req.Assignee {
					pp.WorkflowAssignee = append(pp.WorkflowAssignee, names[st.ID])
				}
				if req.Estimate {
					pp.WorkflowEstimate = append(pp.WorkflowEstimate, names[st.ID])
				}
			}
			pp.WorkflowRules = g.rules
		}
		rep.Projects = append(rep.Projects, pp)
	}
	return rep, nil
}
