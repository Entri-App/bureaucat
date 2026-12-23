package jiraimport

import (
	"encoding/json"
	"fmt"
	"html"
	"math"
	"sort"
	"strconv"
	"strings"
)

// otherAssigneesField is the Jira field whose people become extra task assignees;
// the people in any other people field follow the task.
const otherAssigneesField = "other assignees"

// computedFieldTypes are custom field types that Jira fills in by itself, or that the
// importer already maps elsewhere (sprints, epics, parents, rank, story points), so
// they are not copied onto tasks.
var computedFieldTypes = map[string]bool{
	"timeinstatus": true, "firstresponsedate": true, "gh-sprint": true, "gh-epic-link": true,
	"gh-epic-label": true, "gh-epic-status": true, "gh-epic-color": true, "gh-lexo-rank": true,
	"jsw-issue-color": true, "jpo-custom-field-parent": true, "jsw-story-points": true,
	"devsummarycf": true, "count-insights": true,
}

// systemExtraFields are Jira system fields Bureaucat has no column for. They are
// fetched with every issue and listed on the task under these names.
var systemExtraFields = []FieldDef{
	{ID: "versions", Name: "Affects versions"},
	{ID: "environment", Name: "Environment"},
	{ID: "timeoriginalestimate", Name: "Original estimate"},
	{ID: "timespent", Name: "Time spent"},
	{ID: "votes", Name: "Votes"},
}

// otherFieldDefs picks the custom fields to copy onto tasks: every custom field
// except the computed ones and those the importer already reads, sorted by name.
func otherFieldDefs(fields []apiField, used SiteFields) []FieldDef {
	skip := map[string]bool{used.StartDate: true, used.Sprint: true}
	for _, id := range used.StoryPoints {
		skip[id] = true
	}
	var out []FieldDef
	for _, f := range fields {
		if !f.Custom || skip[f.ID] || computedFieldTypes[fieldTypeName(f.Schema.Custom)] {
			continue
		}
		out = append(out, FieldDef{ID: f.ID, Name: strings.TrimSpace(f.Name)})
	}
	sort.SliceStable(out, func(i, j int) bool { return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name) })
	return out
}

// fieldTypeName is the part of a Jira custom field type after the plugin key,
// e.g. "gh-sprint" for "com.pyxis.greenhopper.jira:gh-sprint".
func fieldTypeName(custom string) string {
	if i := strings.LastIndex(custom, ":"); i >= 0 {
		return custom[i+1:]
	}
	return custom
}

// fieldValues reads the issue's values for the system extras and the other custom
// fields, skipping empty ones. addUser records people and returns their account id.
func fieldValues(raw map[string]json.RawMessage, other []FieldDef, addUser func(*apiUser) string) []FieldValue {
	var out []FieldValue
	for _, def := range systemExtraFields {
		var text string
		switch def.ID {
		case "timeoriginalestimate", "timespent":
			var secs *float64
			if json.Unmarshal(raw[def.ID], &secs) == nil && secs != nil && *secs > 0 {
				text = formatDuration(*secs)
			}
		case "votes":
			var v struct {
				Votes int `json:"votes"`
			}
			if json.Unmarshal(raw[def.ID], &v) == nil && v.Votes > 0 {
				text = strconv.Itoa(v.Votes)
			}
		default:
			text, _ = fieldText(raw[def.ID], addUser)
		}
		if text != "" {
			out = append(out, FieldValue{Name: def.Name, Text: text})
		}
	}
	for _, def := range other {
		text, users := fieldText(raw[def.ID], addUser)
		if text != "" {
			out = append(out, FieldValue{Name: def.Name, Text: text, UserIDs: users})
		}
	}
	return out
}

// fieldText renders a Jira field value as plain text: people by name, options by
// their value, rich text (Atlassian document format) as its words, lists joined by
// commas. It also returns the account ids of any people in the value.
func fieldText(raw json.RawMessage, addUser func(*apiUser) string) (string, []string) {
	var v any
	if len(raw) == 0 || json.Unmarshal(raw, &v) != nil || v == nil {
		return "", nil
	}
	var users []string
	var render func(any) string
	render = func(v any) string {
		switch t := v.(type) {
		case string:
			return strings.TrimSpace(t)
		case float64:
			return strconv.FormatFloat(t, 'f', -1, 64)
		case bool:
			if t {
				return "Yes"
			}
			return "No"
		case []any:
			parts := make([]string, 0, len(t))
			for _, item := range t {
				if s := render(item); s != "" {
					parts = append(parts, s)
				}
			}
			return strings.Join(parts, ", ")
		case map[string]any:
			if id, ok := t["accountId"].(string); ok && id != "" {
				name, _ := t["displayName"].(string)
				if addUser != nil {
					active, _ := t["active"].(bool)
					accountType, _ := t["accountType"].(string)
					email, _ := t["emailAddress"].(string)
					addUser(&apiUser{AccountID: id, DisplayName: name, EmailAddress: email, Active: active, AccountType: accountType})
				}
				users = append(users, id)
				return strings.TrimSpace(name)
			}
			if t["type"] == "doc" {
				return strings.TrimSpace(adfText(t))
			}
			for _, k := range []string{"value", "name", "displayName", "title", "key"} {
				if s, ok := t[k].(string); ok && strings.TrimSpace(s) != "" {
					if child, ok := t["child"].(map[string]any); ok { // cascading select
						if c := render(child); c != "" {
							return strings.TrimSpace(s) + " / " + c
						}
					}
					return strings.TrimSpace(s)
				}
			}
		}
		return ""
	}
	return render(v), users
}

// adfText joins the words of an Atlassian document, one line per block.
func adfText(node map[string]any) string {
	var b strings.Builder
	var walk func(map[string]any)
	walk = func(n map[string]any) {
		if s, ok := n["text"].(string); ok {
			b.WriteString(s)
		}
		if n["type"] == "hardBreak" {
			b.WriteString("\n")
		}
		children, _ := n["content"].([]any)
		for _, c := range children {
			if m, ok := c.(map[string]any); ok {
				walk(m)
			}
		}
		switch n["type"] {
		case "paragraph", "heading", "listItem", "codeBlock", "blockquote":
			b.WriteString("\n")
		}
	}
	walk(node)
	return strings.TrimSpace(b.String())
}

// formatDuration writes Jira time tracking seconds as hours and minutes, e.g. "10h 30m".
func formatDuration(secs float64) string {
	mins := int(math.Round(secs / 60))
	h, m := mins/60, mins%60
	switch {
	case h > 0 && m > 0:
		return fmt.Sprintf("%dh %dm", h, m)
	case h > 0:
		return fmt.Sprintf("%dh", h)
	default:
		return fmt.Sprintf("%dm", m)
	}
}

// taskFieldRows lists what the task shows under "Jira fields": the fetched values,
// plus the exact story points when Bureaucat's whole-number estimate rounds them.
func taskFieldRows(is *Issue) []FieldValue {
	rows := append([]FieldValue(nil), is.Fields...)
	if p := is.StoryPoints; p != nil && *p >= 0 && *p != math.Trunc(*p) {
		rows = append(rows, FieldValue{Name: "Story points (exact)", Text: strconv.FormatFloat(*p, 'f', -1, 64)})
	}
	return rows
}

// fieldsTableHTML renders the rows as a table appended to the task description.
func fieldsTableHTML(rows []FieldValue) string {
	if len(rows) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("<h3>Jira fields</h3><table><tbody><tr><th>Field</th><th>Value</th></tr>")
	for _, r := range rows {
		fmt.Fprintf(&b, "<tr><td>%s</td><td>%s</td></tr>",
			html.EscapeString(r.Name), strings.ReplaceAll(html.EscapeString(r.Text), "\n", "<br>"))
	}
	b.WriteString("</tbody></table>")
	return b.String()
}

// isOtherAssignees reports whether a field's people are extra assignees.
func isOtherAssignees(name string) bool {
	return strings.EqualFold(strings.TrimSpace(name), otherAssigneesField)
}
