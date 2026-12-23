package jiraimport

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strings"

	"github.com/jackc/pgx/v5"
)

// boardView is a shared saved view made from a Jira board whose filter narrows the
// project by labels or work types. Each filter is ANDed with the others.
type boardView struct {
	Name    string
	Filters []labelFilter
}

// labelFilter keeps tasks that have any (or none) of the labels.
type labelFilter struct {
	None   bool
	Labels []string
}

var (
	// orderByClause is the ORDER BY tail of a JQL query, which a view does not need.
	orderByClause = regexp.MustCompile(`(?is)\s+order\s+by\s+.*$`)
	// jqlClause matches one simple JQL comparison: field, operator, value or value list.
	jqlClause = regexp.MustCompile(`(?is)^\s*("[^"]+"|[\w.-]+)\s*(!=|=|not\s+in|in)\s*(\(.*\)|"[^"]*"|[^\s()]+)\s*$`)
	// jqlAnd splits top-level AND clauses; jqlOr detects OR, which views cannot express.
	jqlAnd = regexp.MustCompile(`(?i)\s+and\s+`)
	jqlOr  = regexp.MustCompile(`(?i)\s+or\s+`)
)

// boardViews turns the project's boards into saved views. Boards that show the whole
// project need none; boards whose filter cannot be expressed as label filters on this
// project are reported in notKept with the reason. label resolves a label name to the
// project's labels with that name in any letter case, as Jira matches labels.
func boardViews(p *Project, label func(string) []string) (views []boardView, notKept []string) {
	for _, b := range p.Boards {
		if b.FilterJQL == "" || wholeProjectFilter.MatchString(b.FilterJQL) {
			continue
		}
		filters, reason := convertBoardFilter(b.FilterJQL, p, label)
		if reason != "" {
			notKept = append(notKept, fmt.Sprintf("%s (%s)", b.Name, reason))
			continue
		}
		views = append(views, boardView{Name: strings.TrimSpace(b.Name), Filters: filters})
	}
	return views, notKept
}

// convertBoardFilter reads a board filter made only of AND-ed project, labels and
// issuetype comparisons. It returns a reason instead when the filter is anything else.
func convertBoardFilter(jql string, p *Project, label func(string) []string) ([]labelFilter, string) {
	q := strings.TrimSpace(orderByClause.ReplaceAllString(strings.TrimSpace(jql), ""))
	if jqlOr.MatchString(q) {
		return nil, "uses OR"
	}
	var filters []labelFilter
	for _, clause := range jqlAnd.Split(q, -1) {
		m := jqlClause.FindStringSubmatch(clause)
		if m == nil {
			return nil, "filter too complex"
		}
		field := strings.ToLower(strings.Trim(m[1], `"`))
		op := strings.ToLower(strings.Join(strings.Fields(m[2]), " "))
		values := jqlValues(m[3])
		negate := op == "!=" || op == "not in"
		switch field {
		case "project":
			if negate || len(values) != 1 || !isThisProject(values[0], p) {
				return nil, "shows other projects"
			}
		case "labels":
			names := knownLabels(values, label)
			if len(names) == 0 && !negate {
				return nil, "its labels are not used"
			}
			if len(names) > 0 {
				filters = append(filters, labelFilter{None: negate, Labels: names})
			}
		case "issuetype", "type":
			var names []string
			for _, v := range values {
				t := workTypeLabel(v)
				if t == "" {
					return nil, "filters on sub-tasks"
				}
				names = append(names, t)
			}
			names = knownLabels(names, label)
			if len(names) == 0 && !negate {
				return nil, "its work types are not used"
			}
			if len(names) > 0 {
				filters = append(filters, labelFilter{None: negate, Labels: names})
			}
		default:
			return nil, "filters on " + field
		}
	}
	if len(filters) == 0 {
		return nil, "nothing to filter on"
	}
	return mergeNoneFilters(filters), ""
}

// mergeNoneFilters folds "issuetype != A AND issuetype != B" into one has-none filter.
func mergeNoneFilters(filters []labelFilter) []labelFilter {
	var out []labelFilter
	none := -1
	for _, f := range filters {
		if f.None && none >= 0 {
			for _, l := range f.Labels {
				out[none].Labels = appendUnique(out[none].Labels, l)
			}
			continue
		}
		if f.None {
			none = len(out)
		}
		out = append(out, f)
	}
	return out
}

// jqlValues splits a JQL value or parenthesised list, dropping quotes.
func jqlValues(s string) []string {
	s = strings.TrimSpace(s)
	s = strings.TrimSuffix(strings.TrimPrefix(s, "("), ")")
	var out []string
	var cur strings.Builder
	quoted := false
	flush := func() {
		if v := strings.TrimSpace(cur.String()); v != "" {
			out = append(out, v)
		}
		cur.Reset()
	}
	for _, r := range s {
		switch {
		case r == '"':
			quoted = !quoted
		case r == ',' && !quoted:
			flush()
		default:
			cur.WriteRune(r)
		}
	}
	flush()
	return out
}

// isThisProject reports whether a JQL project value names p by key, name or id.
func isThisProject(v string, p *Project) bool {
	return strings.EqualFold(v, p.Key) || strings.EqualFold(v, p.Name) || (p.ID != "" && v == p.ID)
}

// knownLabels keeps the names the project has as labels, in every stored spelling.
func knownLabels(names []string, label func(string) []string) []string {
	var out []string
	for _, n := range names {
		for _, l := range label(n) {
			out = appendUnique(out, l)
		}
	}
	return out
}

// labelLookup resolves a label name to the project's labels that differ from it only
// in letter case, sorted, as Jira matches labels case-insensitively.
func labelLookup(names []string) func(string) []string {
	byLower := map[string][]string{}
	for _, n := range names {
		k := strings.ToLower(n)
		byLower[k] = appendUnique(byLower[k], n)
	}
	for _, v := range byLower {
		sort.Strings(v)
	}
	return func(n string) []string {
		return byLower[strings.ToLower(strings.TrimSpace(n))]
	}
}

// viewSlug makes a view slug the way the views API does: lower case letters and
// digits joined by dashes, at most 48 characters, unique in the project.
func viewSlug(name string, taken map[string]bool) string {
	base := strings.Trim(nonSlugChars.ReplaceAllString(strings.ToLower(strings.TrimSpace(name)), "-"), "-")
	if base == "" {
		base = "view"
	}
	if len(base) > 44 {
		base = base[:44]
	}
	slug := base
	for i := 2; taken[slug]; i++ {
		slug = fmt.Sprintf("%s-%d", base, i)
	}
	taken[slug] = true
	return slug
}

var nonSlugChars = regexp.MustCompile(`[^a-z0-9]+`)

// writeViews saves each narrowed board as a view shared with the project, shown as a board.
func (pl *projectLoad) writeViews(ctx context.Context, tx pgx.Tx) error {
	names := make([]string, 0, len(pl.labels))
	for n := range pl.labels {
		names = append(names, n)
	}
	views, notKept := boardViews(pl.project, labelLookup(names))
	pl.res.BoardsNotKept = notKept
	taken := map[string]bool{}
	for i, v := range views {
		tree, err := pl.viewFilterTree(v)
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx,
			`INSERT INTO project_views (project_id, slug, name, description, visibility, owner_id, filter_tree,
			     group_by, sort_by, sort_dir, default_tab, position, created_at, updated_at)
			 VALUES ($1, $2, $3, $4, 'shared', $5, $6::jsonb, 'state_type', 'created_at', 'desc', 'board', $7, $8, $8)`,
			pl.projectID, viewSlug(v.Name, taken), truncateRunes(v.Name, 120), "From the Jira board "+v.Name,
			pl.adminID, string(tree), int32(i), pl.now)
		if err != nil {
			return err
		}
		pl.res.Views = append(pl.res.Views, v.Name)
	}
	return nil
}

// viewFilterTree builds the view's filter document from its label filters.
func (pl *projectLoad) viewFilterTree(v boardView) ([]byte, error) {
	type predicate struct {
		Field string   `json:"field"`
		Op    string   `json:"op"`
		Value []string `json:"value"`
	}
	type node struct {
		Predicate predicate `json:"predicate"`
	}
	var tree struct {
		Children []node `json:"children"`
	}
	for _, f := range v.Filters {
		op := "has_any"
		if f.None {
			op = "has_none"
		}
		ids := make([]string, 0, len(f.Labels))
		for _, name := range f.Labels {
			ids = append(ids, pl.labels[name].String())
		}
		tree.Children = append(tree.Children, node{predicate{Field: "labels", Op: op, Value: ids}})
	}
	return json.Marshal(tree)
}
