package jiraimport

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	// searchPageSize is the issues requested per search page; Jira may return fewer.
	searchPageSize = 100
	// commentPageSize is the comments requested per page for issues with long threads.
	commentPageSize = 100
	// downloadWorkers is how many attachments are downloaded at once.
	downloadWorkers = 4
)

// unsafeFileChars matches characters replaced in attachment file names saved to disk.
var unsafeFileChars = regexp.MustCompile(`[^A-Za-z0-9._-]+`)

// FetchOptions configures Fetch.
type FetchOptions struct {
	// OutDir is the snapshot directory; it is created if missing.
	OutDir string
	// Projects limits the fetch to these project keys; empty means every visible project.
	Projects []string
	// Attachments downloads attachment files. Without it only their metadata is kept.
	Attachments bool
	// History fetches each issue's change history (one bulk request per page of issues).
	History bool
	// Watchers fetches each issue's watchers (one extra request per issue).
	Watchers bool
	// RemoteLinks fetches each issue's web links (one extra request per issue).
	RemoteLinks bool
	// Refresh fetches projects again even when the snapshot already holds them complete.
	Refresh bool
	// Logf reports progress; nil discards it.
	Logf func(format string, args ...any)
}

func (o *FetchOptions) logf(format string, args ...any) {
	if o.Logf != nil {
		o.Logf(format, args...)
	}
}

// Fetch copies the selected Jira projects into a snapshot directory. It can be run
// again after an interruption: complete projects and downloaded files are kept.
func Fetch(ctx context.Context, c *Client, opts FetchOptions) (*Site, error) {
	if opts.OutDir == "" {
		return nil, errors.New("an output directory is required")
	}
	if err := os.MkdirAll(filepath.Join(opts.OutDir, projectsDir), 0o700); err != nil {
		return nil, err
	}

	site, err := readSite(opts.OutDir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	if site == nil {
		site = &Site{Users: map[string]User{}}
	}
	site.BaseURL = c.BaseURL()

	if site.Fields, err = discoverFields(ctx, c); err != nil {
		return nil, fmt.Errorf("reading Jira fields: %w", err)
	}
	opts.logf("fields: story points %v, start date %q, sprint %q, %d other custom fields",
		site.Fields.StoryPoints, site.Fields.StartDate, site.Fields.Sprint, len(site.Fields.Other))

	projects, err := listProjects(ctx, c, opts.Projects)
	if err != nil {
		return nil, fmt.Errorf("listing Jira projects: %w", err)
	}
	opts.logf("%d projects to fetch", len(projects))

	for _, ap := range projects {
		if !opts.Refresh {
			if existing, err := readProject(opts.OutDir, ap.Key); err == nil && existing.Complete {
				opts.logf("%s: already in the snapshot, skipping (use refresh to fetch again)", ap.Key)
				site.Projects = appendUnique(site.Projects, ap.Key)
				continue
			}
		}
		f := &projectFetcher{c: c, site: site, opts: &opts}
		if err := f.fetch(ctx, ap); err != nil {
			return nil, fmt.Errorf("project %s: %w", ap.Key, err)
		}
		site.Projects = appendUnique(site.Projects, ap.Key)
		site.FetchedAt = time.Now().UTC()
		if err := writeJSON(filepath.Join(opts.OutDir, siteFile), site); err != nil {
			return nil, err
		}
	}
	site.FetchedAt = time.Now().UTC()
	return site, writeJSON(filepath.Join(opts.OutDir, siteFile), site)
}

// discoverFields finds the site-specific ids of the custom fields the importer reads.
func discoverFields(ctx context.Context, c *Client) (SiteFields, error) {
	var fields []apiField
	if err := c.getJSON(ctx, "/rest/api/3/field", &fields); err != nil {
		return SiteFields{}, err
	}
	var out SiteFields
	for _, f := range fields {
		name := strings.ToLower(strings.TrimSpace(f.Name))
		switch {
		case f.Schema.Custom == "com.pyxis.greenhopper.jira:gh-sprint":
			out.Sprint = f.ID
		case name == "story points" || name == "story point estimate":
			out.StoryPoints = append(out.StoryPoints, f.ID)
		case name == "start date" && f.Schema.Type == "date" && out.StartDate == "":
			out.StartDate = f.ID
		}
	}
	sort.Strings(out.StoryPoints)
	out.Other = otherFieldDefs(fields, out)
	return out, nil
}

func listProjects(ctx context.Context, c *Client, only []string) ([]apiProject, error) {
	want := map[string]bool{}
	for _, k := range only {
		want[strings.ToUpper(strings.TrimSpace(k))] = true
	}
	var out []apiProject
	for startAt := 0; ; {
		var page apiProjectPage
		q := url.Values{"expand": {"description,lead"}, "startAt": {strconv.Itoa(startAt)}, "maxResults": {"50"}}
		if err := c.getJSON(ctx, "/rest/api/3/project/search?"+q.Encode(), &page); err != nil {
			return nil, err
		}
		for _, p := range page.Values {
			if len(want) == 0 || want[p.Key] {
				out = append(out, p)
			}
		}
		startAt += len(page.Values)
		if page.IsLast || len(page.Values) == 0 {
			break
		}
	}
	for k := range want {
		found := false
		for _, p := range out {
			found = found || p.Key == k
		}
		if !found {
			return nil, fmt.Errorf("project %s was not found or is not visible to this account", k)
		}
	}
	return out, nil
}

type projectFetcher struct {
	c    *Client
	site *Site
	opts *FetchOptions
	mu   sync.Mutex // guards site.Users while attachments download
}

func (f *projectFetcher) addUser(u *apiUser) string {
	if u == nil || u.AccountID == "" {
		return ""
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	nu := u.toUser()
	if old, ok := f.site.Users[u.AccountID]; ok {
		// Some payloads carry only the account id; never let them blank out a full record.
		if nu.DisplayName == "" {
			return u.AccountID
		}
		if nu.Email == "" {
			nu.Email = old.Email
		}
	}
	f.site.Users[u.AccountID] = nu
	return u.AccountID
}

func (f *projectFetcher) fetch(ctx context.Context, ap apiProject) error {
	key := ap.Key
	p := &Project{ID: ap.ID, Key: key, Name: ap.Name, Description: strings.TrimSpace(ap.Description)}
	p.LeadID = f.addUser(ap.Lead)
	f.opts.logf("%s: fetching configuration", key)

	var err error
	if p.Statuses, p.IssueTypes, err = f.statuses(ctx, key); err != nil {
		return fmt.Errorf("statuses: %w", err)
	}
	if p.Components, err = f.components(ctx, key); err != nil {
		return fmt.Errorf("components: %w", err)
	}
	if p.Versions, err = f.versions(ctx, key); err != nil {
		return fmt.Errorf("versions: %w", err)
	}
	// Boards and sprints come from the agile API, which some accounts cannot read;
	// without them the import still works, ordering states by status category.
	if p.Boards, p.Sprints, err = f.boards(ctx, key); err != nil {
		f.opts.logf("%s: boards unavailable, continuing without them: %v", key, err)
	}
	// Without workflows the import still works; tasks can then move between any states.
	if p.Workflows, err = f.workflows(ctx, ap.ID); err != nil {
		p.Workflows = nil
		f.opts.logf("%s: workflows unavailable, continuing without them: %v", key, err)
	}
	f.assignIssueTypes(ctx, p)

	dir := filepath.Join(f.opts.OutDir, projectsDir, key)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmpPath := filepath.Join(dir, issuesFileName+".tmp")
	file, err := os.OpenFile(tmpPath, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer file.Close()
	w := bufio.NewWriter(file)
	enc := json.NewEncoder(w)

	sprints := map[int64]bool{}
	for _, s := range p.Sprints {
		sprints[s.ID] = true
	}

	count, err := f.issues(ctx, key, func(issue *Issue, issueSprints []apiSprint) error {
		for _, s := range issueSprints {
			if !sprints[s.ID] {
				sprints[s.ID] = true
				p.Sprints = append(p.Sprints, s.toSprint())
			}
		}
		return enc.Encode(issue)
	})
	if err != nil {
		return err
	}
	if err := w.Flush(); err != nil {
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, filepath.Join(dir, issuesFileName)); err != nil {
		return err
	}

	p.IssueCount = count
	p.FetchedAt = time.Now().UTC()
	p.Complete = true
	f.opts.logf("%s: %d issues saved", key, count)
	return writeJSON(filepath.Join(dir, projectFileName), p)
}

func (f *projectFetcher) statuses(ctx context.Context, key string) ([]Status, []IssueType, error) {
	var types []apiIssueTypeStatuses
	if err := f.c.getJSON(ctx, "/rest/api/3/project/"+url.PathEscape(key)+"/statuses", &types); err != nil {
		return nil, nil, err
	}
	seen := map[string]bool{}
	var out []Status
	var issueTypes []IssueType
	for _, t := range types {
		it := IssueType{ID: t.ID, Name: t.Name, Subtask: t.Subtask}
		for _, s := range t.Statuses {
			it.StatusIDs = append(it.StatusIDs, s.ID)
			if seen[s.ID] {
				continue
			}
			seen[s.ID] = true
			out = append(out, Status{ID: s.ID, Name: s.Name, Category: s.StatusCategory.Key})
		}
		issueTypes = append(issueTypes, it)
	}
	return out, issueTypes, nil
}

// assignIssueTypes fills Workflow.IssueTypes with the names of the issue types using
// each workflow. The primary source is the issue type usage endpoint, which needs the
// Administer Jira permission; when Jira refuses it, a type is matched to the workflow
// whose status set equals the type's own. A type matching zero or several workflows
// gets none. Failures leave IssueTypes empty rather than failing the import.
func (f *projectFetcher) assignIssueTypes(ctx context.Context, p *Project) {
	if len(p.Workflows) == 0 {
		return
	}
	names := map[string]string{}
	for _, it := range p.IssueTypes {
		names[it.ID] = it.Name
	}
	useFallback := false
	for i := range p.Workflows {
		wf := &p.Workflows[i]
		if wf.ID == "" {
			continue
		}
		ids, err := f.workflowIssueTypes(ctx, wf.ID, p.ID)
		if err != nil {
			var se *statusError
			if errors.As(err, &se) && (se.Status == http.StatusUnauthorized || se.Status == http.StatusForbidden) {
				f.opts.logf("%s: issue type usage unavailable, matching issue types to workflows by status set: %v", p.Key, err)
				useFallback = true
				break
			}
			f.opts.logf("%s: issue types of workflow %s unavailable, continuing without them: %v", p.Key, wf.Name, err)
			continue
		}
		for _, id := range ids {
			if n, ok := names[id]; ok {
				wf.IssueTypes = append(wf.IssueTypes, n)
			}
		}
		sort.Strings(wf.IssueTypes)
	}
	if !useFallback {
		return
	}
	for i := range p.Workflows {
		p.Workflows[i].IssueTypes = nil
	}
	for _, it := range p.IssueTypes {
		match := -1
		count := 0
		for i, wf := range p.Workflows {
			if sameSet(wf.StatusIDs, it.StatusIDs) {
				match = i
				count++
			}
		}
		if count == 1 {
			p.Workflows[match].IssueTypes = append(p.Workflows[match].IssueTypes, it.Name)
		}
	}
	for i := range p.Workflows {
		sort.Strings(p.Workflows[i].IssueTypes)
	}
}

// workflowIssueTypes pages through the ids of the issue types of a project that use a workflow.
func (f *projectFetcher) workflowIssueTypes(ctx context.Context, workflowID, projectID string) ([]string, error) {
	var out []string
	token := ""
	for {
		q := url.Values{"maxResults": {"50"}}
		if token != "" {
			q.Set("nextPageToken", token)
		}
		var page apiIssueTypeUsagePage
		path := "/rest/api/3/workflow/" + url.PathEscape(workflowID) + "/project/" + url.PathEscape(projectID) + "/issueTypeUsages?" + q.Encode()
		if err := f.c.getJSON(ctx, path, &page); err != nil {
			return nil, err
		}
		for _, v := range page.IssueTypes.Values {
			out = append(out, v.ID)
		}
		token = page.IssueTypes.NextPageToken
		if token == "" || len(page.IssueTypes.Values) == 0 {
			return out, nil
		}
	}
}

func sameSet(a, b []string) bool {
	set := map[string]bool{}
	for _, s := range a {
		set[s] = true
	}
	other := map[string]bool{}
	for _, s := range b {
		other[s] = true
	}
	if len(set) != len(other) {
		return false
	}
	for s := range set {
		if !other[s] {
			return false
		}
	}
	return true
}

func (f *projectFetcher) components(ctx context.Context, key string) ([]string, error) {
	var comps []apiComponent
	if err := f.c.getJSON(ctx, "/rest/api/3/project/"+url.PathEscape(key)+"/components", &comps); err != nil {
		return nil, err
	}
	out := make([]string, 0, len(comps))
	for _, c := range comps {
		out = append(out, c.Name)
	}
	return out, nil
}

func (f *projectFetcher) versions(ctx context.Context, key string) ([]Version, error) {
	var out []Version
	for startAt := 0; ; {
		var page apiVersionPage
		q := url.Values{"startAt": {strconv.Itoa(startAt)}, "maxResults": {"50"}}
		if err := f.c.getJSON(ctx, "/rest/api/3/project/"+url.PathEscape(key)+"/version?"+q.Encode(), &page); err != nil {
			return nil, err
		}
		for _, v := range page.Values {
			out = append(out, Version{
				ID: v.ID, Name: v.Name, Description: v.Description,
				Released: v.Released, Archived: v.Archived,
				StartDate: jiraTimePtr(v.StartDate), ReleaseDate: jiraTimePtr(v.ReleaseDate),
			})
		}
		startAt += len(page.Values)
		if page.IsLast || len(page.Values) == 0 {
			return out, nil
		}
	}
}

// boards returns the boards located in the project, each with its column layout, and their sprints.
func (f *projectFetcher) boards(ctx context.Context, key string) ([]Board, []Sprint, error) {
	var boards []Board
	var sprints []Sprint
	seenSprint := map[int64]bool{}
	for startAt := 0; ; {
		var page apiBoardPage
		q := url.Values{"projectKeyOrId": {key}, "startAt": {strconv.Itoa(startAt)}, "maxResults": {"50"}}
		if err := f.c.getJSON(ctx, "/rest/agile/1.0/board?"+q.Encode(), &page); err != nil {
			return boards, sprints, err
		}
		for _, b := range page.Values {
			// projectKeyOrId also matches boards elsewhere whose filter mentions the project;
			// a board belongs to the project it is located in.
			if b.Location.ProjectKey != key {
				continue
			}
			board := Board{ID: b.ID, Name: b.Name, Type: b.Type}
			var cfg apiBoardConfig
			if err := f.c.getJSON(ctx, fmt.Sprintf("/rest/agile/1.0/board/%d/configuration", b.ID), &cfg); err != nil {
				f.opts.logf("%s: board %d configuration unavailable: %v", key, b.ID, err)
			}
			for _, col := range cfg.ColumnConfig.Columns {
				bc := BoardColumn{Name: col.Name}
				for _, s := range col.Statuses {
					bc.StatusIDs = append(bc.StatusIDs, s.ID)
				}
				board.Columns = append(board.Columns, bc)
			}
			if cfg.Filter.ID != "" {
				var flt apiFilter
				if err := f.c.getJSON(ctx, "/rest/api/3/filter/"+url.PathEscape(cfg.Filter.ID)+"?expand=jql", &flt); err != nil {
					f.opts.logf("%s: filter of board %d unavailable: %v", key, b.ID, err)
				}
				board.FilterJQL = flt.JQL
			}
			boards = append(boards, board)

			if b.Type != "scrum" {
				continue
			}
			bs, err := f.boardSprints(ctx, b.ID)
			if err != nil {
				f.opts.logf("%s: sprints of board %d unavailable: %v", key, b.ID, err)
			}
			for _, s := range bs {
				if !seenSprint[s.ID] {
					seenSprint[s.ID] = true
					sprints = append(sprints, s)
				}
			}
		}
		startAt += len(page.Values)
		if page.IsLast || len(page.Values) == 0 {
			break
		}
	}
	sort.Slice(boards, func(i, j int) bool { return boards[i].ID < boards[j].ID })
	return boards, sprints, nil
}

// workflows lists the workflows the project's issue types use. This endpoint, unlike
// the workflow scheme ones, needs only browse permission on the project.
func (f *projectFetcher) workflows(ctx context.Context, projectID string) ([]Workflow, error) {
	var out []Workflow
	for startAt := 0; ; {
		var page apiWorkflowPage
		q := url.Values{"projectId": {projectID}, "expand": {"values.transitions"},
			"startAt": {strconv.Itoa(startAt)}, "maxResults": {"50"}}
		if err := f.c.getJSON(ctx, "/rest/api/3/workflows/search?"+q.Encode(), &page); err != nil {
			return nil, err
		}
		out = append(out, convertWorkflows(page)...)
		startAt += len(page.Values)
		if page.IsLast || len(page.Values) == 0 {
			break
		}
	}
	return out, nil
}

func (f *projectFetcher) boardSprints(ctx context.Context, boardID int64) ([]Sprint, error) {
	var out []Sprint
	for startAt := 0; ; {
		var page apiSprintPage
		q := url.Values{"startAt": {strconv.Itoa(startAt)}, "maxResults": {"50"}}
		if err := f.c.getJSON(ctx, fmt.Sprintf("/rest/agile/1.0/board/%d/sprint?%s", boardID, q.Encode()), &page); err != nil {
			return out, err
		}
		for i := range page.Values {
			out = append(out, page.Values[i].toSprint())
		}
		startAt += len(page.Values)
		if page.IsLast || len(page.Values) == 0 {
			return out, nil
		}
	}
}

func (f *projectFetcher) searchFields() []string {
	fields := []string{
		"summary", "description", "issuetype", "status", "priority", "reporter", "creator", "assignee",
		"labels", "components", "fixVersions", "parent", "created", "updated", "duedate",
		"issuelinks", "attachment", "comment",
	}
	fields = append(fields, f.site.Fields.StoryPoints...)
	if f.site.Fields.StartDate != "" {
		fields = append(fields, f.site.Fields.StartDate)
	}
	if f.site.Fields.Sprint != "" {
		fields = append(fields, f.site.Fields.Sprint)
	}
	for _, def := range systemExtraFields {
		fields = append(fields, def.ID)
	}
	for _, def := range f.site.Fields.Other {
		fields = append(fields, def.ID)
	}
	return fields
}

// issues pages through every issue of the project in key order and hands each to emit.
func (f *projectFetcher) issues(ctx context.Context, key string, emit func(*Issue, []apiSprint) error) (int, error) {
	req := apiSearchRequest{
		JQL:        fmt.Sprintf("project = %q ORDER BY key ASC", key),
		Fields:     f.searchFields(),
		Expand:     "renderedFields",
		MaxResults: searchPageSize,
	}
	count := 0
	for {
		var page apiSearchPage
		if err := f.c.postJSON(ctx, "/rest/api/3/search/jql", req, &page); err != nil {
			return count, err
		}
		// A whole page is converted and its files downloaded before any issue is
		// written, because downloads fill in Attachment.File.
		issues := make([]*Issue, len(page.Issues))
		issueSprints := make([][]apiSprint, len(page.Issues))
		var jobs []downloadJob
		for i := range page.Issues {
			issue, sprints, urls, err := f.convertIssue(ctx, &page.Issues[i])
			if err != nil {
				return count, fmt.Errorf("issue %s: %w", page.Issues[i].Key, err)
			}
			issues[i], issueSprints[i] = issue, sprints
			for j := range issue.Attachments {
				jobs = append(jobs, downloadJob{att: &issue.Attachments[j], url: urls[j]})
			}
		}
		if f.opts.History {
			if err := f.history(ctx, issues); err != nil {
				return count, fmt.Errorf("history: %w", err)
			}
		}
		if f.opts.Attachments {
			f.downloadAll(ctx, jobs)
			if err := ctx.Err(); err != nil {
				return count, err
			}
		}
		for i, issue := range issues {
			if err := emit(issue, issueSprints[i]); err != nil {
				return count, err
			}
			count++
		}
		f.opts.logf("%s: %d issues", key, count)
		if page.IsLast || page.NextPageToken == "" || len(page.Issues) == 0 {
			return count, nil
		}
		req.NextPageToken = page.NextPageToken
	}
}
