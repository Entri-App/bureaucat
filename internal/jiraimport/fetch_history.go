package jiraimport

import (
	"context"
	"encoding/json"
	"sort"
	"strconv"
	"time"
)

// historyPageSize is how many change entries one bulk changelog request asks for.
const historyPageSize = 1000

type apiChangelogRequest struct {
	IssueIDsOrKeys []string `json:"issueIdsOrKeys"`
	MaxResults     int      `json:"maxResults"`
	NextPageToken  string   `json:"nextPageToken,omitempty"`
}

type apiChangelogPage struct {
	IssueChangeLogs []struct {
		IssueID         string             `json:"issueId"`
		ChangeHistories []apiChangeHistory `json:"changeHistories"`
	} `json:"issueChangeLogs"`
	NextPageToken string `json:"nextPageToken"`
}

type apiChangeHistory struct {
	ID      string          `json:"id"`
	Author  *apiUser        `json:"author"`
	Created json.RawMessage `json:"created"`
	Items   []struct {
		Field      string  `json:"field"`
		FieldID    string  `json:"fieldId"`
		FieldType  string  `json:"fieldtype"`
		From       *string `json:"from"`
		FromString *string `json:"fromString"`
		To         *string `json:"to"`
		ToString   *string `json:"toString"`
	} `json:"items"`
}

// history fills in the change history of a page of issues with Jira's bulk
// changelog endpoint, which pages over the changes of all the issues at once.
func (f *projectFetcher) history(ctx context.Context, issues []*Issue) error {
	if len(issues) == 0 {
		return nil
	}
	byID := make(map[string]*Issue, len(issues))
	req := apiChangelogRequest{MaxResults: historyPageSize}
	for _, issue := range issues {
		byID[issue.ID] = issue
		issue.History = nil
		req.IssueIDsOrKeys = append(req.IssueIDsOrKeys, issue.ID)
	}
	for {
		var page apiChangelogPage
		if err := f.c.postJSON(ctx, "/rest/api/3/changelog/bulkfetch", req, &page); err != nil {
			return err
		}
		for _, log := range page.IssueChangeLogs {
			issue := byID[log.IssueID]
			if issue == nil {
				continue
			}
			for i := range log.ChangeHistories {
				issue.History = append(issue.History, f.convertChange(&log.ChangeHistories[i]))
			}
		}
		if page.NextPageToken == "" || page.NextPageToken == req.NextPageToken {
			break
		}
		req.NextPageToken = page.NextPageToken
	}
	for _, issue := range issues {
		sort.SliceStable(issue.History, func(i, j int) bool {
			return issue.History[i].Created.Before(issue.History[j].Created)
		})
	}
	return nil
}

func (f *projectFetcher) convertChange(h *apiChangeHistory) Change {
	ch := Change{ID: h.ID, AuthorID: f.addUser(h.Author), Created: changeTime(h.Created)}
	for _, it := range h.Items {
		ch.Items = append(ch.Items, ChangeItem{
			Field:      it.Field,
			FieldID:    it.FieldID,
			FieldType:  it.FieldType,
			From:       deref(it.From),
			FromString: deref(it.FromString),
			To:         deref(it.To),
			ToString:   deref(it.ToString),
		})
	}
	return ch
}

// changeTime reads a change's time, which the bulk endpoint gives in epoch
// milliseconds and the per-issue endpoint as a Jira timestamp string.
func changeTime(raw json.RawMessage) time.Time {
	var ms int64
	if json.Unmarshal(raw, &ms) == nil && ms > 0 {
		return time.UnixMilli(ms).UTC()
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		if n, err := strconv.ParseInt(s, 10, 64); err == nil && n > 0 {
			return time.UnixMilli(n).UTC()
		}
		if t, ok := parseJiraTime(s); ok {
			return t.UTC()
		}
	}
	return time.Time{}
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}
