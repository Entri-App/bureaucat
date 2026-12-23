package jiraimport

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestFieldText(t *testing.T) {
	cases := []struct {
		name, raw, want string
		users           int
	}{
		{"empty", `null`, "", 0},
		{"text", `" Release 2 "`, "Release 2", 0},
		{"number", `3.5`, "3.5", 0},
		{"bool", `true`, "Yes", 0},
		{"option", `{"value":"High"}`, "High", 0},
		{"options", `[{"value":"Public"},{"value":"Internal"}]`, "Public, Internal", 0},
		{"cascading", `{"value":"Web","child":{"value":"Chrome"}}`, "Web / Chrome", 0},
		{"user", `{"accountId":"u1","displayName":"Ada"}`, "Ada", 1},
		{"users", `[{"accountId":"u1","displayName":"Ada"},{"accountId":"u2","displayName":"Bo"}]`, "Ada, Bo", 2},
		{"version", `[{"name":"1.0"},{"name":"1.1"}]`, "1.0, 1.1", 0},
		{"rich text", `{"type":"doc","content":[{"type":"paragraph","content":[{"type":"text","text":"one"}]},{"type":"paragraph","content":[{"type":"text","text":"two"}]}]}`, "one\ntwo", 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var added []string
			got, users := fieldText(json.RawMessage(c.raw), func(u *apiUser) string { added = append(added, u.AccountID); return u.AccountID })
			if got != c.want || len(users) != c.users || len(added) != c.users {
				t.Fatalf("got %q, users %v, added %v; want %q with %d users", got, users, added, c.want, c.users)
			}
		})
	}
}

func TestOtherFieldDefs(t *testing.T) {
	var fields []apiField
	raw := `[
		{"id":"summary","name":"Summary","custom":false},
		{"id":"customfield_1","name":"Zeta","custom":true,"schema":{"custom":"x:textfield"}},
		{"id":"customfield_2","name":"Alpha","custom":true,"schema":{"custom":"x:select"}},
		{"id":"customfield_3","name":"Sprint","custom":true,"schema":{"custom":"com.pyxis.greenhopper.jira:gh-sprint"}},
		{"id":"customfield_4","name":"Story Points","custom":true,"schema":{"custom":"x:float"}},
		{"id":"customfield_5","name":"Rank","custom":true,"schema":{"custom":"com.pyxis.greenhopper.jira:gh-lexo-rank"}}
	]`
	if err := json.Unmarshal([]byte(raw), &fields); err != nil {
		t.Fatal(err)
	}
	defs := otherFieldDefs(fields, SiteFields{StoryPoints: []string{"customfield_4"}, Sprint: "customfield_3"})
	if len(defs) != 2 || defs[0].Name != "Alpha" || defs[1].Name != "Zeta" {
		t.Fatalf("defs = %+v", defs)
	}
}

func TestFieldValuesTimeTracking(t *testing.T) {
	raw := map[string]json.RawMessage{
		"timeoriginalestimate": json.RawMessage(`7200`),
		"timespent":            json.RawMessage(`1800`),
		"votes":                json.RawMessage(`{"votes":0}`),
	}
	got := fieldValues(raw, nil, nil)
	if len(got) != 2 || got[0].Text != "2h" || got[1].Text != "30m" {
		t.Fatalf("values = %+v (zero votes must be left out)", got)
	}
}

func TestFieldsTableHTML(t *testing.T) {
	if fieldsTableHTML(nil) != "" {
		t.Fatal("no rows must add nothing")
	}
	pts := 0.5
	rows := taskFieldRows(&Issue{StoryPoints: &pts, Fields: []FieldValue{{Name: "Release <note>", Text: "a\nb"}}})
	got := fieldsTableHTML(rows)
	for _, want := range []string{"<h3>Jira fields</h3>", "<td>Release &lt;note&gt;</td><td>a<br>b</td>", "<td>Story points (exact)</td><td>0.5</td>"} {
		if !strings.Contains(got, want) {
			t.Fatalf("table %q lacks %q", got, want)
		}
	}
	whole := 3.0
	if rows := taskFieldRows(&Issue{StoryPoints: &whole}); len(rows) != 0 {
		t.Fatalf("whole story points need no exact row: %+v", rows)
	}
}
