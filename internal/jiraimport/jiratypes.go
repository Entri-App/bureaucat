package jiraimport

import (
	"encoding/json"
	"strings"
	"time"
)

// Jira REST response shapes. Only the parts the importer reads are declared.

// jiraTimeLayouts are the timestamp formats Jira Cloud returns: the platform API
// uses a numeric offset without a colon, the agile API uses RFC 3339.
var jiraTimeLayouts = []string{
	"2006-01-02T15:04:05.000-0700",
	"2006-01-02T15:04:05-0700",
	time.RFC3339Nano,
	time.RFC3339,
	"2006-01-02",
}

// parseJiraTime parses any Jira timestamp or date; ok is false for empty or unknown input.
func parseJiraTime(s string) (time.Time, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return time.Time{}, false
	}
	for _, layout := range jiraTimeLayouts {
		if t, err := time.Parse(layout, s); err == nil {
			return t.UTC(), true
		}
	}
	return time.Time{}, false
}

// jiraTimePtr parses s, returning nil when it is empty or unparsable.
func jiraTimePtr(s string) *time.Time {
	t, ok := parseJiraTime(s)
	if !ok {
		return nil
	}
	return &t
}

type apiUser struct {
	AccountID    string `json:"accountId"`
	DisplayName  string `json:"displayName"`
	EmailAddress string `json:"emailAddress"`
	Active       bool   `json:"active"`
	AccountType  string `json:"accountType"`
}

func (u *apiUser) toUser() User {
	return User{
		AccountID:   u.AccountID,
		DisplayName: u.DisplayName,
		Email:       strings.TrimSpace(u.EmailAddress),
		Active:      u.Active,
		AccountType: u.AccountType,
	}
}

type apiField struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Custom bool   `json:"custom"`
	Schema struct {
		Type   string `json:"type"`
		Custom string `json:"custom"`
	} `json:"schema"`
}

type apiProjectPage struct {
	Values []apiProject `json:"values"`
	IsLast bool         `json:"isLast"`
}

type apiProject struct {
	ID          string   `json:"id"`
	Key         string   `json:"key"`
	Name        string   `json:"name"`
	Description string   `json:"description"`
	Lead        *apiUser `json:"lead"`
}

type apiIssueTypeStatuses struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Subtask  bool   `json:"subtask"`
	Statuses []struct {
		ID             string `json:"id"`
		Name           string `json:"name"`
		StatusCategory struct {
			Key string `json:"key"`
		} `json:"statusCategory"`
	} `json:"statuses"`
}

type apiComponent struct {
	Name string `json:"name"`
}

type apiVersionPage struct {
	Values []struct {
		ID          string `json:"id"`
		Name        string `json:"name"`
		Description string `json:"description"`
		Released    bool   `json:"released"`
		Archived    bool   `json:"archived"`
		StartDate   string `json:"startDate"`
		ReleaseDate string `json:"releaseDate"`
	} `json:"values"`
	IsLast bool `json:"isLast"`
}

type apiBoardPage struct {
	Values []struct {
		ID       int64  `json:"id"`
		Name     string `json:"name"`
		Type     string `json:"type"`
		Location struct {
			ProjectKey string `json:"projectKey"`
		} `json:"location"`
	} `json:"values"`
	IsLast bool `json:"isLast"`
}

type apiBoardConfig struct {
	Filter struct {
		ID string `json:"id"`
	} `json:"filter"`
	ColumnConfig struct {
		Columns []struct {
			Name     string `json:"name"`
			Statuses []struct {
				ID string `json:"id"`
			} `json:"statuses"`
		} `json:"columns"`
	} `json:"columnConfig"`
}

type apiSprint struct {
	ID           int64  `json:"id"`
	Name         string `json:"name"`
	Goal         string `json:"goal"`
	State        string `json:"state"`
	BoardID      int64  `json:"boardId"`
	OriginBoard  int64  `json:"originBoardId"`
	StartDate    string `json:"startDate"`
	EndDate      string `json:"endDate"`
	CompleteDate string `json:"completeDate"`
}

func (s *apiSprint) toSprint() Sprint {
	board := s.OriginBoard
	if board == 0 {
		board = s.BoardID
	}
	return Sprint{
		ID:           s.ID,
		BoardID:      board,
		Name:         s.Name,
		Goal:         s.Goal,
		State:        strings.ToLower(s.State),
		StartDate:    jiraTimePtr(s.StartDate),
		EndDate:      jiraTimePtr(s.EndDate),
		CompleteDate: jiraTimePtr(s.CompleteDate),
	}
}

type apiSprintPage struct {
	Values []apiSprint `json:"values"`
	IsLast bool        `json:"isLast"`
}

type apiSearchRequest struct {
	JQL           string   `json:"jql"`
	Fields        []string `json:"fields"`
	Expand        string   `json:"expand,omitempty"`
	MaxResults    int      `json:"maxResults"`
	NextPageToken string   `json:"nextPageToken,omitempty"`
}

type apiSearchPage struct {
	Issues        []apiIssue `json:"issues"`
	NextPageToken string     `json:"nextPageToken"`
	IsLast        bool       `json:"isLast"`
}

type apiIssue struct {
	ID             string                     `json:"id"`
	Key            string                     `json:"key"`
	Fields         map[string]json.RawMessage `json:"fields"`
	RenderedFields struct {
		Description string `json:"description"`
		Comment     struct {
			Comments []struct {
				ID   string `json:"id"`
				Body string `json:"body"`
			} `json:"comments"`
		} `json:"comment"`
	} `json:"renderedFields"`
}

// apiIssueFields are the standard issue fields, decoded from apiIssue.Fields.
type apiIssueFields struct {
	Summary   string `json:"summary"`
	IssueType struct {
		Name           string `json:"name"`
		Subtask        bool   `json:"subtask"`
		HierarchyLevel int    `json:"hierarchyLevel"`
	} `json:"issuetype"`
	Status struct {
		ID string `json:"id"`
	} `json:"status"`
	Priority *struct {
		Name string `json:"name"`
	} `json:"priority"`
	Reporter    *apiUser       `json:"reporter"`
	Creator     *apiUser       `json:"creator"`
	Assignee    *apiUser       `json:"assignee"`
	Labels      []string       `json:"labels"`
	Components  []apiComponent `json:"components"`
	FixVersions []struct {
		ID string `json:"id"`
	} `json:"fixVersions"`
	Parent *struct {
		Key string `json:"key"`
	} `json:"parent"`
	Created    string         `json:"created"`
	Updated    string         `json:"updated"`
	DueDate    string         `json:"duedate"`
	IssueLinks []apiIssueLink `json:"issuelinks"`
	Attachment []struct {
		ID       string   `json:"id"`
		Filename string   `json:"filename"`
		MimeType string   `json:"mimeType"`
		Size     int64    `json:"size"`
		Author   *apiUser `json:"author"`
		Created  string   `json:"created"`
		Content  string   `json:"content"`
	} `json:"attachment"`
	Comment struct {
		Comments []apiComment `json:"comments"`
		Total    int          `json:"total"`
	} `json:"comment"`
}

type apiIssueLink struct {
	Type struct {
		Name    string `json:"name"`
		Inward  string `json:"inward"`
		Outward string `json:"outward"`
	} `json:"type"`
	InwardIssue *struct {
		Key string `json:"key"`
	} `json:"inwardIssue"`
	OutwardIssue *struct {
		Key string `json:"key"`
	} `json:"outwardIssue"`
}

type apiComment struct {
	ID           string   `json:"id"`
	Author       *apiUser `json:"author"`
	RenderedBody string   `json:"renderedBody"`
	Created      string   `json:"created"`
	Updated      string   `json:"updated"`
}

type apiCommentPage struct {
	Comments   []apiComment `json:"comments"`
	StartAt    int          `json:"startAt"`
	MaxResults int          `json:"maxResults"`
	Total      int          `json:"total"`
}

type apiWatchers struct {
	Watchers []apiUser `json:"watchers"`
}

type apiRemoteLink struct {
	Object struct {
		URL   string `json:"url"`
		Title string `json:"title"`
	} `json:"object"`
}

type apiFilter struct {
	JQL string `json:"jql"`
}

// apiWorkflowPage is a page of GET /rest/api/3/workflows/search.
type apiWorkflowPage struct {
	IsLast bool `json:"isLast"`
	// Statuses resolves the statusReference the workflows use to a status id.
	Statuses []struct {
		ID              string `json:"id"`
		StatusReference string `json:"statusReference"`
	} `json:"statuses"`
	Values []apiWorkflow `json:"values"`
}

type apiWorkflow struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Statuses []struct {
		StatusReference string `json:"statusReference"`
	} `json:"statuses"`
	Transitions []apiTransition `json:"transitions"`
}

type apiTransition struct {
	Name              string `json:"name"`
	Type              string `json:"type"` // INITIAL, GLOBAL, DIRECTED
	ToStatusReference string `json:"toStatusReference"`
	Links             []struct {
		FromStatusReference string `json:"fromStatusReference"`
	} `json:"links"`
	Validators []apiRule     `json:"validators"`
	Conditions *apiRuleGroup `json:"conditions"`
}

type apiRule struct {
	RuleKey    string         `json:"ruleKey"`
	Parameters map[string]any `json:"parameters"`
}

type apiRuleGroup struct {
	Conditions      []apiRule      `json:"conditions"`
	ConditionGroups []apiRuleGroup `json:"conditionGroups"`
}

// apiIssueTypeUsagePage is a page of GET /rest/api/3/workflow/{workflowId}/project/{projectId}/issueTypeUsages.
type apiIssueTypeUsagePage struct {
	IssueTypes struct {
		NextPageToken string `json:"nextPageToken"`
		Values        []struct {
			ID string `json:"id"`
		} `json:"values"`
	} `json:"issueTypes"`
}
