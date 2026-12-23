// Package jiraimport migrates a Jira Cloud site into Bureaucat in two steps:
// Fetch copies everything needed from the Jira REST APIs into a local snapshot
// directory, and Load writes a snapshot into the Bureaucat database and file
// bucket. Keeping the steps apart lets a snapshot be reviewed (see Plan) and
// loaded into a staging instance before the real cutover, without calling Jira
// again.
package jiraimport

import "time"

// Snapshot file layout inside the snapshot directory.
const (
	siteFile        = "site.json"
	projectsDir     = "projects"
	attachmentsDir  = "attachments"
	projectFileName = "project.json"
	issuesFileName  = "issues.jsonl"
)

// Site is the site-wide part of a snapshot.
type Site struct {
	BaseURL   string          `json:"base_url"`
	FetchedAt time.Time       `json:"fetched_at"`
	Users     map[string]User `json:"users"` // by Jira accountId
	Fields    SiteFields      `json:"fields"`
	Projects  []string        `json:"projects"` // project keys, in fetch order
}

// SiteFields holds the ids of the custom fields the importer reads. Ids differ per site.
type SiteFields struct {
	StoryPoints []string `json:"story_points,omitempty"`
	StartDate   string   `json:"start_date,omitempty"`
	Sprint      string   `json:"sprint,omitempty"`
	// Other are the remaining custom fields that hold team data. Bureaucat has no custom
	// fields, so their values are listed on the task (see Issue.Fields).
	Other []FieldDef `json:"other,omitempty"`
}

// FieldDef is a Jira custom field the importer copies onto tasks as text.
type FieldDef struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// User is a Jira account. Email is empty when the account hides it.
type User struct {
	AccountID   string `json:"account_id"`
	DisplayName string `json:"display_name"`
	Email       string `json:"email,omitempty"`
	Active      bool   `json:"active"`
	AccountType string `json:"account_type,omitempty"` // atlassian, app, customer
}

// Project is one Jira project with its configuration.
type Project struct {
	ID          string    `json:"id"`
	Key         string    `json:"key"`
	Name        string    `json:"name"`
	Description string    `json:"description,omitempty"`
	LeadID      string    `json:"lead_id,omitempty"`
	Statuses    []Status  `json:"statuses"`
	Boards      []Board   `json:"boards"`
	Sprints     []Sprint  `json:"sprints"`
	Versions    []Version `json:"versions"`
	Components  []string  `json:"components"`
	// Workflows are the Jira workflows the project's issue types use; nil when Jira would not list them.
	Workflows []Workflow `json:"workflows,omitempty"`
	// IssueTypes are the project's issue types with the statuses each one allows.
	IssueTypes []IssueType `json:"issue_types,omitempty"`
	IssueCount int         `json:"issue_count"`
	FetchedAt  time.Time   `json:"fetched_at"`
	Complete   bool        `json:"complete"` // false until every issue and attachment is saved
}

// Status is a Jira status available in a project.
type Status struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Category string `json:"category"` // new, indeterminate, done
}

// Board is a Jira board located in a project.
type Board struct {
	ID      int64         `json:"id"`
	Name    string        `json:"name"`
	Type    string        `json:"type"` // scrum, kanban, simple
	Columns []BoardColumn `json:"columns"`
	// FilterJQL is the JQL of the board's saved filter, which decides the issues it shows.
	FilterJQL string `json:"filter_jql,omitempty"`
}

// IssueType is a Jira issue type of a project, with the ids of the statuses it can be in.
type IssueType struct {
	ID        string   `json:"id"`
	Name      string   `json:"name"`
	Subtask   bool     `json:"subtask,omitempty"`
	Level     int      `json:"level,omitempty"` // 0 when the statuses endpoint gives no hierarchy
	StatusIDs []string `json:"status_ids"`
}

// Workflow is a Jira workflow: its statuses and the transitions between them.
type Workflow struct {
	ID   string `json:"id,omitempty"`
	Name string `json:"name"`
	// IssueTypes are the names of the project's issue types that use this workflow, sorted.
	IssueTypes  []string     `json:"issue_types,omitempty"`
	StatusIDs   []string     `json:"status_ids"`
	Transitions []Transition `json:"transitions"`
}

// Transition is a Jira workflow transition. A global transition has no FromIDs:
// it leads to ToID from every status of its workflow. The initial transition
// names the status new issues start in.
type Transition struct {
	Name    string   `json:"name"`
	Initial bool     `json:"initial,omitempty"`
	FromIDs []string `json:"from_ids,omitempty"`
	ToID    string   `json:"to_id"`
	// Rules are the transition's validators and conditions, such as "fieldRequired duedate".
	// Bureaucat workflows only say which moves are allowed, so these are reported, not kept.
	Rules []string `json:"rules,omitempty"`
}

// BoardColumn is a board column and the status ids it shows.
type BoardColumn struct {
	Name      string   `json:"name"`
	StatusIDs []string `json:"status_ids"`
}

// Sprint is a sprint of one of the project's boards.
type Sprint struct {
	ID           int64      `json:"id"`
	BoardID      int64      `json:"board_id"`
	Name         string     `json:"name"`
	Goal         string     `json:"goal,omitempty"`
	State        string     `json:"state"` // future, active, closed
	StartDate    *time.Time `json:"start_date,omitempty"`
	EndDate      *time.Time `json:"end_date,omitempty"`
	CompleteDate *time.Time `json:"complete_date,omitempty"`
}

// Version is a Jira project version (release).
type Version struct {
	ID          string     `json:"id"`
	Name        string     `json:"name"`
	Description string     `json:"description,omitempty"`
	Released    bool       `json:"released"`
	Archived    bool       `json:"archived"`
	StartDate   *time.Time `json:"start_date,omitempty"`
	ReleaseDate *time.Time `json:"release_date,omitempty"`
}

// Issue is one Jira issue with everything the importer keeps.
type Issue struct {
	ID              string       `json:"id"`
	Key             string       `json:"key"`
	Number          int          `json:"number"`
	Summary         string       `json:"summary"`
	DescriptionHTML string       `json:"description_html,omitempty"`
	TypeName        string       `json:"type_name"`
	TypeIsSubtask   bool         `json:"type_is_subtask"`
	TypeLevel       int          `json:"type_level,omitempty"` // Jira hierarchy: 1 epic, 0 standard, -1 subtask
	StatusID        string       `json:"status_id"`
	PriorityName    string       `json:"priority_name,omitempty"`
	ReporterID      string       `json:"reporter_id,omitempty"`
	CreatorID       string       `json:"creator_id,omitempty"`
	AssigneeID      string       `json:"assignee_id,omitempty"`
	Labels          []string     `json:"labels,omitempty"`
	Components      []string     `json:"components,omitempty"`
	FixVersionIDs   []string     `json:"fix_version_ids,omitempty"`
	ParentKey       string       `json:"parent_key,omitempty"`
	SprintIDs       []int64      `json:"sprint_ids,omitempty"`
	StoryPoints     *float64     `json:"story_points,omitempty"`
	StartDate       *time.Time   `json:"start_date,omitempty"`
	DueDate         *time.Time   `json:"due_date,omitempty"`
	Created         time.Time    `json:"created"`
	Updated         time.Time    `json:"updated"`
	WatcherIDs      []string     `json:"watcher_ids,omitempty"`
	Links           []IssueLink  `json:"links,omitempty"`
	RemoteLinks     []RemoteLink `json:"remote_links,omitempty"`
	Comments        []Comment    `json:"comments,omitempty"`
	Attachments     []Attachment `json:"attachments,omitempty"`
	History         []Change     `json:"history,omitempty"` // oldest first
	Fields          []FieldValue `json:"fields,omitempty"`  // values of fields Bureaucat has no column for
}

// FieldValue is one field value shown on the task. UserIDs are set for people
// fields, so those people can also follow the task (or be assigned, for Other Assignees).
type FieldValue struct {
	Name    string   `json:"name"`
	Text    string   `json:"text"`
	UserIDs []string `json:"user_ids,omitempty"`
}

// IssueLink is an outward or inward link to another issue, seen from this issue.
// Phrase is how Jira describes it from this side, e.g. "blocks" or "is blocked by".
type IssueLink struct {
	TypeName  string `json:"type_name"`
	Phrase    string `json:"phrase"`
	Outward   bool   `json:"outward"`
	TargetKey string `json:"target_key"`
}

// RemoteLink is a web link attached to an issue.
type RemoteLink struct {
	URL   string `json:"url"`
	Title string `json:"title"`
}

// Change is one entry of an issue's Jira history: who changed what, and when.
type Change struct {
	ID       string       `json:"id"`
	AuthorID string       `json:"author_id,omitempty"`
	Created  time.Time    `json:"created"`
	Items    []ChangeItem `json:"items"`
}

// ChangeItem is one field changed by a Change. From and To are Jira's raw values
// (ids for statuses, users and links); FromString and ToString are what Jira shows.
type ChangeItem struct {
	Field      string `json:"field"`
	FieldID    string `json:"field_id,omitempty"`
	FieldType  string `json:"field_type,omitempty"`
	From       string `json:"from,omitempty"`
	FromString string `json:"from_string,omitempty"`
	To         string `json:"to,omitempty"`
	ToString   string `json:"to_string,omitempty"`
}

// Comment is a Jira comment rendered as HTML.
type Comment struct {
	ID       string    `json:"id"`
	AuthorID string    `json:"author_id,omitempty"`
	BodyHTML string    `json:"body_html"`
	Created  time.Time `json:"created"`
	Updated  time.Time `json:"updated"`
}

// Attachment is a file on an issue. File is its path inside the snapshot
// directory, empty when it could not be downloaded.
type Attachment struct {
	ID       string    `json:"id"`
	Filename string    `json:"filename"`
	MimeType string    `json:"mime_type"`
	Size     int64     `json:"size"`
	AuthorID string    `json:"author_id,omitempty"`
	Created  time.Time `json:"created"`
	File     string    `json:"file,omitempty"`
}
