package jiraimport

import (
	"context"
	"encoding/json"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"bureaucat/internal/activity"
	"bureaucat/internal/auth"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// historySkipped lists Jira fields (lower case) whose changes stay out of the activity
// log: bookkeeping Jira does by itself (rank, the resolution set with every status
// change, add-on counters), the project move that "key" already records, and comment
// edits, which Bureaucat shows from the comments themselves.
var historySkipped = map[string]bool{
	"rank": true, "resolution": true, "project": true, "workflow": true, "comment": true,
	"checklist progress": true, "checklist progress %": true, "automation status": true,
}

// blockLinkPhrase matches the text Jira writes for a blocking link in history,
// e.g. "This work item is blocked by DB-12", capturing the direction and the key.
var blockLinkPhrase = regexp.MustCompile(`(?i)\b(is blocked by|blocks)\s+([A-Z][A-Z0-9_]*-\d+)\s*$`)

// maxFieldNameLen is the size of activity_log.field_name.
const maxFieldNameLen = 100

// person is how a user appears in assignee activity, as Bureaucat writes it.
type person struct {
	Username, FirstName, LastName string
}

// jsonNull is a JSON null value, which Bureaucat stores for a cleared field;
// a nil value is stored as SQL NULL instead.
var jsonNull = json.RawMessage("null")

// historyRow is one activity_log row before its checksum is computed.
type historyRow struct {
	typ      string
	actor    uuid.UUID
	field    *string
	old, new any
	at       time.Time
}

func isUserField(field string) bool {
	f := strings.ToLower(field)
	return f == "assignee" || f == "reporter"
}

// loadPeople reads the names of every user an imported account maps to.
func (l *loader) loadPeople(ctx context.Context, tx pgx.Tx) error {
	l.people = map[uuid.UUID]person{}
	ids := make([]uuid.UUID, 0, len(l.users))
	for _, id := range l.users {
		ids = append(ids, id)
	}
	rows, err := tx.Query(ctx, `SELECT id, username, first_name, last_name FROM users WHERE id = ANY($1)`, ids)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id uuid.UUID
		var p person
		if err := rows.Scan(&id, &p.Username, &p.FirstName, &p.LastName); err != nil {
			return err
		}
		l.people[id] = p
	}
	return rows.Err()
}

// writeHistory turns each issue's Jira history into the task's activity log: when it
// was created, then every change in order. Rows are chained with the same checksums
// Bureaucat computes, so "Verify Log" accepts them and later edits extend the chain.
func (pl *projectLoad) writeHistory(ctx context.Context, tx pgx.Tx) error {
	titles := map[string]string{}
	for _, is := range pl.issues {
		titles[is.Key] = is.Summary
	}
	var out [][]any
	for _, is := range pl.issues {
		rows := pl.issueHistory(is, titles)
		taskID := pl.tasks[is.Number]
		prev := activity.SeedChecksum
		var last time.Time
		for _, r := range rows {
			// Activity is ordered by time alone, so every row of a task needs its own
			// instant; Postgres keeps microseconds.
			at := r.at.UTC().Truncate(time.Microsecond)
			if !at.After(last) {
				at = last.Add(time.Microsecond)
			}
			last = at
			oldJSON, newJSON := jsonValue(r.old), jsonValue(r.new)
			sum := activity.Checksum(auth.ViaWeb, prev, taskID, r.typ, r.actor, r.field, oldJSON, newJSON, at)
			prev = sum
			out = append(out, []any{taskID, r.typ, r.actor, r.field, oldJSON, newJSON, at, sum, auth.ViaWeb, int16(activity.ChecksumVersion)})
		}
	}
	pl.res.HistoryRows = len(out)
	return copyRows(ctx, tx, "activity_log",
		[]string{"task_id", "activity_type", "actor_id", "field_name", "old_value", "new_value", "created_at", "checksum", "via", "checksum_version"},
		out)
}

func jsonValue(v any) []byte {
	if v == nil {
		return nil
	}
	if raw, ok := v.(json.RawMessage); ok {
		return raw
	}
	data, err := json.Marshal(v)
	if err != nil {
		return nil
	}
	return data
}

// issueHistory lists an issue's activity rows, oldest first.
func (pl *projectLoad) issueHistory(is *Issue, titles map[string]string) []historyRow {
	created := orNow(is.Created, pl.now)
	creator := pl.user(is.ReporterID, is.CreatorID)

	// The task starts in the status and priority the first change moved it away from.
	startStatus, startStatusName, startPriority := is.StatusID, "", is.PriorityName
	if it := firstItem(is.History, "status"); it != nil {
		startStatus, startStatusName = it.From, it.FromString
	}
	if it := firstItem(is.History, "priority"); it != nil {
		startPriority = it.FromString
	}
	createdValue := map[string]any{
		"title":       truncateRunes(firstNonEmpty(strings.TrimSpace(is.Summary), "(no summary)"), maxTitleLen),
		"description": nil,
		"priority":    priorityFor(startPriority),
	}
	if sv := pl.stateValue(startStatus, startStatusName); sv["state_id"] != nil {
		createdValue["state_id"] = sv["state_id"]
	}
	rows := []historyRow{{typ: "task_created", actor: creator, new: createdValue, at: created}}

	for _, ch := range is.History {
		actor := pl.user(ch.AuthorID)
		at := ch.Created
		if at.IsZero() || at.Before(created) {
			at = created
		}
		for _, it := range ch.Items {
			rows = append(rows, pl.changeRows(it, actor, at, titles)...)
		}
	}
	return rows
}

func firstItem(history []Change, field string) *ChangeItem {
	for i := range history {
		for j := range history[i].Items {
			if strings.EqualFold(history[i].Items[j].Field, field) {
				return &history[i].Items[j]
			}
		}
	}
	return nil
}

// changeRows maps one changed Jira field to activity rows in the shapes Bureaucat's own
// handlers write, so the timeline renders them; other fields become "updated <field>".
func (pl *projectLoad) changeRows(it ChangeItem, actor uuid.UUID, at time.Time, titles map[string]string) []historyRow {
	field := strings.ToLower(it.Field)
	if historySkipped[field] {
		return nil
	}
	row := func(typ string, fieldName string, old, new any) historyRow {
		r := historyRow{typ: typ, actor: actor, old: old, new: new, at: at}
		if fieldName != "" {
			name := truncateRunes(fieldName, maxFieldNameLen)
			r.field = &name
		}
		return r
	}
	updated := func(name string, old, new any) []historyRow {
		return []historyRow{row("task_updated", name, old, new)}
	}

	switch {
	case field == "status":
		return []historyRow{row("state_changed", "", pl.stateValue(it.From, it.FromString), pl.stateValue(it.To, it.ToString))}
	case field == "assignee":
		var rows []historyRow
		if v := pl.personValue(it.From); v != nil {
			rows = append(rows, row("assignee_removed", "", v, nil))
		}
		if v := pl.personValue(it.To); v != nil {
			rows = append(rows, row("assignee_added", "", nil, v))
		}
		return rows
	case field == "labels":
		var rows []historyRow
		before, after := strings.Fields(it.FromString), strings.Fields(it.ToString)
		for _, name := range before {
			if !slices.Contains(after, name) {
				rows = append(rows, row("label_removed", "", pl.labelValue(name), nil))
			}
		}
		for _, name := range after {
			if !slices.Contains(before, name) {
				rows = append(rows, row("label_added", "", nil, pl.labelValue(name)))
			}
		}
		return rows
	case field == "issuetype":
		// A work type is a label here, so a change of type is a label swap.
		from, to := workTypeLabel(it.FromString), workTypeLabel(it.ToString)
		if from == to {
			return nil
		}
		var rows []historyRow
		if from != "" {
			rows = append(rows, row("label_removed", "", pl.workTypeValue(from), nil))
		}
		if to != "" {
			rows = append(rows, row("label_added", "", nil, pl.workTypeValue(to)))
		}
		return rows
	case field == "issueparentassociation" || field == "parent" || field == "epic link" || field == "parent link":
		// Moving work between epics or parents; Jira names this field several ways.
		return updated("Parent", textOrNull(it.FromString), textOrNull(it.ToString))
	case field == "summary":
		return updated("title", it.FromString, it.ToString)
	case field == "description":
		return updated("description", textOrNull(it.FromString), textOrNull(it.ToString))
	case field == "priority":
		return updated("priority", priorityFor(it.FromString), priorityFor(it.ToString))
	case field == "duedate":
		return updated("due_date", dateValue(it.From), dateValue(it.To))
	case it.FieldID != "" && it.FieldID == pl.site.Fields.StartDate:
		return updated("start_date", dateValue(it.From), dateValue(it.To))
	case it.FieldID != "" && slices.Contains(pl.site.Fields.StoryPoints, it.FieldID):
		return updated("estimate", estimateValue(it.From), estimateValue(it.To))
	case field == "link":
		if rows := pl.blockerRows(it, row, titles); rows != nil {
			return rows
		}
	}
	return updated(it.Field, textOrNull(it.FromString), textOrNull(it.ToString))
}

// blockerRows maps a blocking link change to blocker activity on this task, or
// returns nil for any other kind of link.
func (pl *projectLoad) blockerRows(it ChangeItem, row func(string, string, any, any) historyRow, titles map[string]string) []historyRow {
	text, adding := it.ToString, true
	if text == "" {
		text, adding = it.FromString, false
	}
	m := blockLinkPhrase.FindStringSubmatch(text)
	if m == nil {
		return nil
	}
	relation := "blocking"
	if strings.EqualFold(m[1], "is blocked by") {
		relation = "blocked_by"
	}
	value := map[string]any{"task_id": m[2], "title": titles[m[2]]}
	if adding {
		return []historyRow{row("blocker_added", relation, nil, value)}
	}
	return []historyRow{row("blocker_removed", relation, value, nil)}
}

// stateValue is a state as Bureaucat records it. A Jira status no task is in any
// more has no state, so only its name is kept.
func (pl *projectLoad) stateValue(statusID, name string) map[string]any {
	if id, ok := pl.states[statusID]; ok && statusID != "" {
		return map[string]any{"state_id": id.String(), "name": firstNonEmpty(pl.stateNames[statusID], name)}
	}
	return map[string]any{"name": firstNonEmpty(name, "Unknown status")}
}

func (pl *projectLoad) personValue(accountID string) map[string]any {
	if accountID == "" {
		return nil
	}
	id, ok := pl.users[accountID]
	if !ok {
		return nil
	}
	p := pl.people[id]
	return map[string]any{"user_id": id.String(), "username": p.Username, "first_name": p.FirstName, "last_name": p.LastName}
}

func (pl *projectLoad) labelValue(name string) map[string]any {
	name = truncateRunes(name, maxLabelLen)
	v := map[string]any{"name": name, "color": firstNonEmpty(pl.labelColors[name], jiraLabelColor)}
	if id, ok := pl.labels[name]; ok {
		v["label_id"] = id.String()
	}
	return v
}

// workTypeValue is a work type label as recorded in activity, coloured like the
// label even when no task has that type any more.
func (pl *projectLoad) workTypeValue(name string) map[string]any {
	v := pl.labelValue(name)
	if _, ok := pl.labels[name]; !ok {
		v["color"] = workTypeColor(name)
	}
	return v
}

func textOrNull(s string) any {
	if s == "" {
		return jsonNull
	}
	return s
}

// dateValue turns a Jira date ("2006-01-02") into the RFC 3339 time Bureaucat records.
func dateValue(s string) any {
	if t, err := time.Parse(time.DateOnly, strings.TrimSpace(s)); err == nil {
		return t.UTC().Format(time.RFC3339)
	}
	if t, ok := parseJiraTime(s); ok {
		return t.UTC().Format(time.RFC3339)
	}
	return jsonNull
}

func estimateValue(s string) any {
	f, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
	if err != nil {
		return jsonNull
	}
	if e := estimateFor(&f); e != nil {
		return *e
	}
	return jsonNull
}
