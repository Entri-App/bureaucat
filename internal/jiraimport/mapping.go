package jiraimport

import (
	"fmt"
	"math"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode/utf8"
)

// Bureaucat column limits the importer must respect.
const (
	maxTitleLen        = 500
	maxStateNameLen    = 100
	maxLabelLen        = 50
	maxTemplateNameLen = 100
	maxCycleLen        = 255
	maxFilenameLen     = 255
	maxMimeLen         = 100
	maxUsernameLen     = 50
	maxNameLen         = 100
	maxEstimate        = 999
	// placeholderDomain marks users whose Jira email is hidden; it can never receive mail.
	placeholderDomain = "jira-import.invalid"
	// defaultSprintDays is the length given to a sprint that has no dates yet.
	defaultSprintDays = 14
)

// cancelledStatusName matches done-category statuses that mean the work was dropped
// rather than finished, e.g. "Won't Fix", "Not A Bug", "Duplicate", "Rejected".
var cancelledStatusName = regexp.MustCompile(`(?i)won'?t|cancel|reject|duplicate|not a bug|invalid|declin|obsolete|abandon`)

// backlogStatusName matches to-do statuses that are a backlog rather than ready work.
var backlogStatusName = regexp.MustCompile(`(?i)backlog`)

// usernameChars matches characters not allowed in a generated username.
var usernameChars = regexp.MustCompile(`[^a-z0-9._-]+`)

// stateTypeFor maps a Jira status to a Bureaucat state type using its category and name.
func stateTypeFor(s Status) string {
	switch s.Category {
	case "done":
		if cancelledStatusName.MatchString(s.Name) {
			return "cancelled"
		}
		return "completed"
	case "indeterminate":
		return "started"
	default:
		if backlogStatusName.MatchString(s.Name) {
			return "backlog"
		}
		return "unstarted"
	}
}

// stateColors gives each state type the colour Bureaucat's default states use.
var stateColors = map[string]string{
	"backlog":   "#94A3B8",
	"unstarted": "#6B7280",
	"started":   "#F59E0B",
	"completed": "#22C55E",
	"cancelled": "#EF4444",
}

// categoryRank orders statuses that are not on any board column.
var categoryRank = map[string]int{"new": 0, "indeterminate": 1, "done": 2}

// wholeProjectFilter matches a board filter that selects a single project and nothing
// else, such as `project = LEARN ORDER BY Rank ASC` or `project in (10116)`.
var wholeProjectFilter = regexp.MustCompile(`(?i)^\s*project\s*(=|in)\s*\(?\s*"?[\w-]+"?\s*\)?\s*(order\s+by\b.*)?$`)

// primaryBoard picks the board the team works from. A board that shows the whole project
// wins over one narrowed to some labels or components, since the narrowed ones are side
// views. Among equals it takes the board whose columns place the most of the project's
// statuses, then the oldest. It returns nil when the project has no board.
func primaryBoard(boards []Board) *Board {
	var best *Board
	bestWhole, bestCount := false, -1
	for i := range boards {
		whole := wholeProjectFilter.MatchString(boards[i].FilterJQL)
		n := 0
		for _, c := range boards[i].Columns {
			n += len(c.StatusIDs)
		}
		better := best == nil ||
			(whole && !bestWhole) ||
			(whole == bestWhole && (n > bestCount || (n == bestCount && boards[i].ID < best.ID)))
		if better {
			best, bestWhole, bestCount = &boards[i], whole, n
		}
	}
	return best
}

// orderStatuses returns the statuses to create as states, in board column order.
// It keeps statuses shown on the primary board or used by an issue, so states of
// unused issue types (test plans, service requests) are not created.
func orderStatuses(statuses []Status, boards []Board, used map[string]bool) []Status {
	byID := map[string]Status{}
	for _, s := range statuses {
		byID[s.ID] = s
	}
	var out []Status
	placed := map[string]bool{}
	if b := primaryBoard(boards); b != nil {
		for _, col := range b.Columns {
			for _, id := range col.StatusIDs {
				s, ok := byID[id]
				if !ok || placed[id] {
					continue
				}
				placed[id] = true
				out = append(out, s)
			}
		}
	}
	var rest []Status
	for _, s := range statuses {
		if !placed[s.ID] && used[s.ID] {
			placed[s.ID] = true
			rest = append(rest, s)
		}
	}
	// A status an issue uses but the project's status list lacks (an old workflow) still needs a state.
	for id := range used {
		if !placed[id] {
			placed[id] = true
			rest = append(rest, Status{ID: id, Name: "Jira status " + id, Category: "new"})
		}
	}
	sort.SliceStable(rest, func(i, j int) bool {
		ri, rj := categoryRank[rest[i].Category], categoryRank[rest[j].Category]
		if ri != rj {
			return ri < rj
		}
		return rest[i].Name < rest[j].Name
	})
	return append(out, rest...)
}

// uniqueStateNames gives every status a state name, suffixing repeats: two Jira
// workflows may each have a status called "Review", but state names are unique per project.
func uniqueStateNames(statuses []Status) map[string]string {
	names := map[string]string{}
	taken := map[string]bool{}
	for _, s := range statuses {
		base := truncateRunes(strings.TrimSpace(s.Name), maxStateNameLen)
		if base == "" {
			base = "Status " + s.ID
		}
		name := base
		for i := 2; taken[strings.ToLower(name)]; i++ {
			suffix := fmt.Sprintf(" (%d)", i)
			name = truncateRunes(base, maxStateNameLen-len(suffix)) + suffix
		}
		taken[strings.ToLower(name)] = true
		names[s.ID] = name
	}
	return names
}

// defaultStateIndex is the state new tasks start in: the first backlog or to-do
// state in board order. Board order puts the column new issues land in first;
// a to-do status parked after Done (e.g. "On-Hold") must not win over it.
func defaultStateIndex(statuses []Status) int {
	for i, s := range statuses {
		if t := stateTypeFor(s); t == "backlog" || t == "unstarted" {
			return i
		}
	}
	return 0
}

// lowestPriorityLabel marks issues that had Jira's "Lowest" priority, which shares
// Bureaucat's low level with "Low".
const lowestPriorityLabel = "priority: lowest"

func isLowestPriority(name string) bool {
	return strings.EqualFold(strings.TrimSpace(name), "lowest")
}

// priorityFor maps Jira's priority names (default and common custom schemes) to
// Bureaucat's 0 none, 1 low, 2 medium, 3 high, 4 urgent.
func priorityFor(name string) int32 {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "highest", "blocker", "critical", "urgent", "p0", "p1":
		return 4
	case "high", "major", "p2":
		return 3
	case "medium", "normal", "p3":
		return 2
	case "low", "lowest", "minor", "trivial", "p4", "p5":
		return 1
	}
	return 0
}

// estimateFor rounds story points up to a whole number within Bureaucat's range.
func estimateFor(points *float64) *int32 {
	if points == nil || math.IsNaN(*points) || *points < 0 {
		return nil
	}
	v := math.Ceil(*points)
	if v > maxEstimate {
		v = maxEstimate
	}
	e := int32(v)
	return &e
}

// moduleStatusFor maps a Jira version's release state to a module status.
func moduleStatusFor(v Version, now time.Time) string {
	switch {
	case v.Released:
		return "completed"
	case v.Archived:
		return "cancelled"
	case v.StartDate != nil && !v.StartDate.After(now):
		return "in_progress"
	default:
		return "planned"
	}
}

// cycleDates returns a sprint's start and end dates. Sprints that never started
// get a default window so they can be planned in Bureaucat.
func cycleDates(s Sprint, now time.Time) (time.Time, time.Time) {
	start := now
	if s.StartDate != nil {
		start = *s.StartDate
	}
	end := start.AddDate(0, 0, defaultSprintDays)
	switch {
	case s.CompleteDate != nil && s.State == "closed":
		end = *s.CompleteDate
	case s.EndDate != nil:
		end = *s.EndDate
	}
	start, end = dateOnly(start), dateOnly(end)
	if end.Before(start) {
		end = start
	}
	return start, end
}

// latestSprint picks the sprint that becomes a task's current cycle: a Jira issue keeps
// every sprint it was carried over through, and Bureaucat keeps the others as history.
func latestSprint(ids []int64, sprints map[int64]Sprint) (int64, bool) {
	var best Sprint
	found := false
	for _, id := range ids {
		s, ok := sprints[id]
		if !ok {
			continue
		}
		if !found || sprintAfter(s, best) {
			best, found = s, true
		}
	}
	return best.ID, found
}

// sprintStateRank orders sprints so an open sprint wins over a closed one.
var sprintStateRank = map[string]int{"closed": 0, "active": 1, "future": 2}

func sprintAfter(a, b Sprint) bool {
	if ra, rb := sprintStateRank[a.State], sprintStateRank[b.State]; ra != rb {
		return ra > rb
	}
	if a.StartDate != nil && b.StartDate != nil && !a.StartDate.Equal(*b.StartDate) {
		return a.StartDate.After(*b.StartDate)
	}
	return a.ID > b.ID
}

// splitName splits a display name into first and last name.
func splitName(display string) (string, string) {
	display = strings.Join(strings.Fields(display), " ")
	first, last, _ := strings.Cut(display, " ")
	return truncateRunes(first, maxNameLen), truncateRunes(last, maxNameLen)
}

// placeholderEmail is the email given to a Jira user whose address is hidden.
func placeholderEmail(accountID string) string {
	id := usernameChars.ReplaceAllString(strings.ToLower(accountID), "-")
	return "jira-" + strings.Trim(id, "-") + "@" + placeholderDomain
}

// usernameBase derives a username from an email local part, falling back to the display name.
func usernameBase(email, display string) string {
	base := strings.ToLower(email)
	if at := strings.Index(base, "@"); at > 0 && !strings.HasSuffix(base, "@"+placeholderDomain) {
		base = base[:at]
	} else {
		base = strings.ToLower(strings.Join(strings.Fields(display), "."))
	}
	base = strings.Trim(usernameChars.ReplaceAllString(base, "-"), "-._")
	if base == "" {
		base = "jira-user"
	}
	return truncateRunes(base, maxUsernameLen-4)
}

// uniqueName returns base, or base with the lowest numeric suffix that is not taken, and marks it taken.
func uniqueName(base string, taken map[string]bool) string {
	name := base
	for i := 2; taken[strings.ToLower(name)]; i++ {
		name = fmt.Sprintf("%s%d", base, i)
	}
	taken[strings.ToLower(name)] = true
	return name
}

// labelColors colours labels by where they came from.
const (
	typeLabelColor      = "#8B5CF6"
	componentLabelColor = "#14B8A6"
	jiraLabelColor      = "#3B82F6"
	lowestPriorityColor = "#94A3B8"
)

// workTypeColors gives Jira's common work types (issue types) their own label colour,
// so a Bug stands out from a Task; other types use typeLabelColor.
var workTypeColors = map[string]string{
	"bug":         "#EF4444",
	"task":        "#0EA5E9",
	"story":       "#22C55E",
	"epic":        "#A855F7",
	"improvement": "#F59E0B",
}

// subtaskTypeName matches the names Jira uses for its sub-task work type.
var subtaskTypeName = regexp.MustCompile(`(?i)^sub-?task$`)

// workTypeLabel is the label for a work type. The plain sub-task type gets none, as
// such issues become real Bureaucat subtasks; other subtask types (e.g. "QA_Bugs")
// keep theirs, since the name says what the subtask is.
func workTypeLabel(typeName string) string {
	name := truncateRunes(strings.TrimSpace(typeName), maxLabelLen)
	if subtaskTypeName.MatchString(name) {
		return ""
	}
	return name
}

// isEpic reports whether an issue is an epic: a work type above the standard level.
// Snapshots taken before levels were recorded fall back to the type name.
func isEpic(is *Issue) bool {
	return is.TypeLevel >= 1 || strings.EqualFold(strings.TrimSpace(is.TypeName), "epic")
}

// epicModuleKey is the key of an epic's module in projectLoad.modules, which also
// holds modules made from versions under their Jira version id.
func epicModuleKey(issueKey string) string { return "epic:" + issueKey }

// epicModuleStatus maps an epic's status to a module status.
func epicModuleStatus(s Status) string {
	switch stateTypeFor(s) {
	case "completed":
		return "completed"
	case "cancelled":
		return "cancelled"
	case "started":
		return "in_progress"
	default:
		return "planned"
	}
}

// workTypeColor is the label colour for a work type.
func workTypeColor(name string) string {
	if c, ok := workTypeColors[strings.ToLower(name)]; ok {
		return c
	}
	return typeLabelColor
}

// componentLabel is the label name used for a Jira component.
func componentLabel(name string) string {
	return truncateRunes("component: "+strings.TrimSpace(name), maxLabelLen)
}

func truncateRunes(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	r := []rune(s)
	return string(r[:n])
}

func dateOnly(t time.Time) time.Time {
	y, m, d := t.UTC().Date()
	return time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
}
