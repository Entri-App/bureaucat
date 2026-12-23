package jiraimport

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
)

// downloadJob is one attachment to save into the snapshot.
type downloadJob struct {
	att *Attachment
	url string
}

// convertIssue turns a search result into a snapshot Issue, fetching what the search
// does not return in full (long comment threads, and watchers or web links when asked).
// It also returns the issue's sprints and each attachment's download URL.
func (f *projectFetcher) convertIssue(ctx context.Context, ai *apiIssue) (*Issue, []apiSprint, []string, error) {
	raw, err := json.Marshal(ai.Fields)
	if err != nil {
		return nil, nil, nil, err
	}
	var fields apiIssueFields
	if err := json.Unmarshal(raw, &fields); err != nil {
		return nil, nil, nil, err
	}

	issue := &Issue{
		ID:              ai.ID,
		Key:             ai.Key,
		Number:          issueNumber(ai.Key),
		Summary:         fields.Summary,
		DescriptionHTML: ai.RenderedFields.Description,
		TypeName:        fields.IssueType.Name,
		TypeIsSubtask:   fields.IssueType.Subtask,
		TypeLevel:       fields.IssueType.HierarchyLevel,
		StatusID:        fields.Status.ID,
		ReporterID:      f.addUser(fields.Reporter),
		CreatorID:       f.addUser(fields.Creator),
		AssigneeID:      f.addUser(fields.Assignee),
		Labels:          fields.Labels,
		DueDate:         jiraTimePtr(fields.DueDate),
	}
	if issue.Number == 0 {
		return nil, nil, nil, fmt.Errorf("unexpected issue key %q", ai.Key)
	}
	if t, ok := parseJiraTime(fields.Created); ok {
		issue.Created = t
	}
	issue.Updated = issue.Created
	if t, ok := parseJiraTime(fields.Updated); ok {
		issue.Updated = t
	}
	if fields.Priority != nil {
		issue.PriorityName = fields.Priority.Name
	}
	for _, c := range fields.Components {
		issue.Components = append(issue.Components, c.Name)
	}
	for _, v := range fields.FixVersions {
		issue.FixVersionIDs = append(issue.FixVersionIDs, v.ID)
	}
	if fields.Parent != nil {
		issue.ParentKey = fields.Parent.Key
	}
	issue.StoryPoints = f.storyPoints(ai.Fields)
	issue.Fields = fieldValues(ai.Fields, f.site.Fields.Other, f.addUser)
	if id := f.site.Fields.StartDate; id != "" {
		var s string
		if json.Unmarshal(ai.Fields[id], &s) == nil {
			issue.StartDate = jiraTimePtr(s)
		}
	}
	var sprints []apiSprint
	if id := f.site.Fields.Sprint; id != "" && len(ai.Fields[id]) > 0 {
		_ = json.Unmarshal(ai.Fields[id], &sprints)
		for _, s := range sprints {
			issue.SprintIDs = append(issue.SprintIDs, s.ID)
		}
	}

	for _, l := range fields.IssueLinks {
		switch {
		case l.OutwardIssue != nil:
			issue.Links = append(issue.Links, IssueLink{TypeName: l.Type.Name, Phrase: l.Type.Outward, Outward: true, TargetKey: l.OutwardIssue.Key})
		case l.InwardIssue != nil:
			issue.Links = append(issue.Links, IssueLink{TypeName: l.Type.Name, Phrase: l.Type.Inward, Outward: false, TargetKey: l.InwardIssue.Key})
		}
	}

	var urls []string
	for _, a := range fields.Attachment {
		att := Attachment{ID: a.ID, Filename: a.Filename, MimeType: a.MimeType, Size: a.Size, AuthorID: f.addUser(a.Author)}
		if t, ok := parseJiraTime(a.Created); ok {
			att.Created = t
		}
		issue.Attachments = append(issue.Attachments, att)
		urls = append(urls, a.Content)
	}

	if issue.Comments, err = f.comments(ctx, ai, &fields); err != nil {
		return nil, nil, nil, fmt.Errorf("comments: %w", err)
	}
	if f.opts.Watchers {
		var w apiWatchers
		if err := f.c.getJSON(ctx, "/rest/api/3/issue/"+url.PathEscape(ai.ID)+"/watchers", &w); err != nil {
			f.opts.logf("%s: watchers unavailable: %v", ai.Key, err)
		}
		for i := range w.Watchers {
			if id := f.addUser(&w.Watchers[i]); id != "" {
				issue.WatcherIDs = append(issue.WatcherIDs, id)
			}
		}
	}
	if f.opts.RemoteLinks {
		var links []apiRemoteLink
		if err := f.c.getJSON(ctx, "/rest/api/3/issue/"+url.PathEscape(ai.ID)+"/remotelink", &links); err != nil {
			f.opts.logf("%s: web links unavailable: %v", ai.Key, err)
		}
		for _, l := range links {
			if l.Object.URL != "" {
				issue.RemoteLinks = append(issue.RemoteLinks, RemoteLink{URL: l.Object.URL, Title: l.Object.Title})
			}
		}
	}
	return issue, sprints, urls, nil
}

// storyPoints reads the first story point field that holds a number.
func (f *projectFetcher) storyPoints(fields map[string]json.RawMessage) *float64 {
	for _, id := range f.site.Fields.StoryPoints {
		var v *float64
		if json.Unmarshal(fields[id], &v) == nil && v != nil {
			return v
		}
	}
	return nil
}

// comments returns every comment of the issue. Search results carry only the first
// page of a long thread; the rest is read from the issue's comment endpoint.
func (f *projectFetcher) comments(ctx context.Context, ai *apiIssue, fields *apiIssueFields) ([]Comment, error) {
	rendered := map[string]string{}
	for _, c := range ai.RenderedFields.Comment.Comments {
		rendered[c.ID] = c.Body
	}
	list := fields.Comment.Comments
	if fields.Comment.Total > len(list) {
		list = nil
		rendered = map[string]string{}
		for startAt := 0; ; {
			var page apiCommentPage
			q := url.Values{"expand": {"renderedBody"}, "startAt": {strconv.Itoa(startAt)}, "maxResults": {strconv.Itoa(commentPageSize)}, "orderBy": {"created"}}
			if err := f.c.getJSON(ctx, "/rest/api/3/issue/"+url.PathEscape(ai.ID)+"/comment?"+q.Encode(), &page); err != nil {
				return nil, err
			}
			for _, c := range page.Comments {
				rendered[c.ID] = c.RenderedBody
			}
			list = append(list, page.Comments...)
			startAt += len(page.Comments)
			if len(page.Comments) == 0 || startAt >= page.Total {
				break
			}
		}
	}
	out := make([]Comment, 0, len(list))
	for i := range list {
		c := &list[i]
		body := rendered[c.ID]
		if body == "" {
			body = c.RenderedBody
		}
		cm := Comment{ID: c.ID, AuthorID: f.addUser(c.Author), BodyHTML: body}
		if t, ok := parseJiraTime(c.Created); ok {
			cm.Created = t
		}
		cm.Updated = cm.Created
		if t, ok := parseJiraTime(c.Updated); ok {
			cm.Updated = t
		}
		out = append(out, cm)
	}
	return out, nil
}

// downloadAll saves the attachments with a few workers. A file that fails is logged and
// left without File, so the import reports it instead of stopping.
func (f *projectFetcher) downloadAll(ctx context.Context, jobs []downloadJob) {
	ch := make(chan downloadJob)
	var wg sync.WaitGroup
	for range downloadWorkers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for job := range ch {
				rel, err := f.downloadOne(ctx, job)
				if err != nil {
					f.opts.logf("attachment %s (%s): %v", job.att.ID, job.att.Filename, err)
					continue
				}
				job.att.File = rel
			}
		}()
	}
	for _, job := range jobs {
		if ctx.Err() != nil {
			break
		}
		ch <- job
	}
	close(ch)
	wg.Wait()
}

// downloadOne saves one attachment and returns its path relative to the snapshot.
// A file already saved with the expected size is kept.
func (f *projectFetcher) downloadOne(ctx context.Context, job downloadJob) (string, error) {
	name := unsafeFileChars.ReplaceAllString(job.att.Filename, "_")
	if name == "" || name == "." || name == ".." {
		name = "file"
	}
	rel := filepath.Join(attachmentsDir, unsafeFileChars.ReplaceAllString(job.att.ID, "_"), name)
	abs := filepath.Join(f.opts.OutDir, rel)
	if st, err := os.Stat(abs); err == nil && st.Size() == job.att.Size {
		return rel, nil
	}
	if job.url == "" {
		return "", fmt.Errorf("no download link")
	}
	if err := os.MkdirAll(filepath.Dir(abs), 0o700); err != nil {
		return "", err
	}
	body, err := f.c.download(ctx, job.url)
	if err != nil {
		return "", err
	}
	defer body.Close()
	tmp := abs + ".part"
	out, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return "", err
	}
	if _, err := io.Copy(out, body); err != nil {
		out.Close()
		os.Remove(tmp)
		return "", err
	}
	if err := out.Close(); err != nil {
		return "", err
	}
	return rel, os.Rename(tmp, abs)
}

// issueNumber returns the number in an issue key such as ENG-42, or 0.
func issueNumber(key string) int {
	i := strings.LastIndex(key, "-")
	if i < 0 {
		return 0
	}
	n, err := strconv.Atoi(key[i+1:])
	if err != nil || n <= 0 {
		return 0
	}
	return n
}

// projectKeyOf returns the project part of an issue key such as ENG-42.
func projectKeyOf(key string) string {
	i := strings.LastIndex(key, "-")
	if i <= 0 {
		return ""
	}
	return key[:i]
}

func appendUnique(list []string, v string) []string {
	for _, s := range list {
		if s == v {
			return list
		}
	}
	return append(list, v)
}

func writeJSON(path string, v any) error {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func readSite(dir string) (*Site, error) {
	data, err := os.ReadFile(filepath.Join(dir, siteFile))
	if err != nil {
		return nil, err
	}
	var s Site
	if err := json.Unmarshal(data, &s); err != nil {
		return nil, fmt.Errorf("reading %s: %w", siteFile, err)
	}
	if s.Users == nil {
		s.Users = map[string]User{}
	}
	return &s, nil
}

func readProject(dir, key string) (*Project, error) {
	data, err := os.ReadFile(filepath.Join(dir, projectsDir, key, projectFileName))
	if err != nil {
		return nil, err
	}
	var p Project
	if err := json.Unmarshal(data, &p); err != nil {
		return nil, fmt.Errorf("reading project %s: %w", key, err)
	}
	return &p, nil
}

// readIssues streams the saved issues of a project to fn.
func readIssues(dir, key string, fn func(*Issue) error) error {
	file, err := os.Open(filepath.Join(dir, projectsDir, key, issuesFileName))
	if err != nil {
		return err
	}
	defer file.Close()
	dec := json.NewDecoder(bufio.NewReader(file))
	for {
		var issue Issue
		if err := dec.Decode(&issue); err == io.EOF {
			return nil
		} else if err != nil {
			return fmt.Errorf("reading issues of %s: %w", key, err)
		}
		if err := fn(&issue); err != nil {
			return err
		}
	}
}
