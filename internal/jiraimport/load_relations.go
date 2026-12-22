package jiraimport

import (
	"context"
	"fmt"
	"strings"

	"github.com/google/uuid"
)

// taskRef locates an imported task.
type taskRef struct {
	id        uuid.UUID
	projectID uuid.UUID
}

// blockerEdge says blocker blocks blocked.
type blockerEdge struct{ blocked, blocker uuid.UUID }

// relationSet collects the links between tasks before they are written.
type relationSet struct {
	blockers  []blockerEdge
	seenEdge  map[blockerEdge]bool
	graph     map[uuid.UUID][]uuid.UUID // blocker -> tasks it blocks
	linkTask  []string
	linkURL   []string
	linkTitle []string
	seenLink  map[string]bool
}

func newRelationSet() *relationSet {
	return &relationSet{seenEdge: map[blockerEdge]bool{}, graph: map[uuid.UUID][]uuid.UUID{}, seenLink: map[string]bool{}}
}

// addBlocker records a blocker unless it already exists or would close a cycle,
// which Bureaucat does not allow. It reports whether the blocker was kept.
func (r *relationSet) addBlocker(e blockerEdge) bool {
	if e.blocked == e.blocker {
		return false
	}
	if r.seenEdge[e] {
		return true
	}
	if r.reaches(e.blocked, e.blocker) {
		return false
	}
	r.seenEdge[e] = true
	r.blockers = append(r.blockers, e)
	r.graph[e.blocker] = append(r.graph[e.blocker], e.blocked)
	return true
}

// reaches reports whether from already blocks to, directly or through other tasks.
func (r *relationSet) reaches(from, to uuid.UUID) bool {
	seen := map[uuid.UUID]bool{}
	stack := []uuid.UUID{from}
	for len(stack) > 0 {
		n := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if n == to {
			return true
		}
		if seen[n] {
			continue
		}
		seen[n] = true
		stack = append(stack, r.graph[n]...)
	}
	return false
}

func (r *relationSet) addLink(task uuid.UUID, url, title string) {
	k := task.String() + " " + url
	if r.seenLink[k] {
		return
	}
	r.seenLink[k] = true
	r.linkTask = append(r.linkTask, task.String())
	r.linkURL = append(r.linkURL, url)
	r.linkTitle = append(r.linkTitle, truncateRunes(title, 255))
}

// loadRelations links the tasks of the newly imported projects: "blocks" links within
// a project become blockers, and parents in other projects, other issue links and
// blockers that cannot be kept become task links. It runs after every project is in,
// so links reach tasks of projects imported in the same run or before.
func (l *loader) loadRelations(ctx context.Context, loaded []string, res *LoadResult) error {
	refs, err := l.taskRefs(ctx)
	if err != nil {
		return err
	}
	rel := newRelationSet()
	for _, key := range loaded {
		err := readIssues(l.opts.SnapshotDir, key, func(is *Issue) error {
			self, ok := refs[is.Key]
			if !ok {
				return nil
			}
			if is.ParentKey != "" && projectKeyOf(is.ParentKey) != key {
				l.linkTo(rel, refs, self.id, is.ParentKey, "parent")
			}
			for _, link := range is.Links {
				l.addIssueLink(rel, refs, self, link)
			}
			return nil
		})
		if err != nil {
			return err
		}
	}

	tx, err := l.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if len(rel.blockers) > 0 {
		blocked := make([]string, len(rel.blockers))
		blocker := make([]string, len(rel.blockers))
		for i, e := range rel.blockers {
			blocked[i], blocker[i] = e.blocked.String(), e.blocker.String()
		}
		tag, err := tx.Exec(ctx,
			`INSERT INTO task_blockers (task_id, blocker_task_id)
			 SELECT unnest($1::uuid[]), unnest($2::uuid[])
			 ON CONFLICT (task_id, blocker_task_id) DO NOTHING`,
			blocked, blocker)
		if err != nil {
			return fmt.Errorf("blockers: %w", err)
		}
		res.Blockers = int(tag.RowsAffected())
	}
	if len(rel.linkTask) > 0 {
		tag, err := tx.Exec(ctx,
			`INSERT INTO task_links (task_id, url, title, created_by)
			 SELECT unnest($1::uuid[]), unnest($2::text[]), unnest($3::text[]), $4
			 ON CONFLICT (task_id, url) DO NOTHING`,
			rel.linkTask, rel.linkURL, rel.linkTitle, l.adminID)
		if err != nil {
			return fmt.Errorf("task links: %w", err)
		}
		res.TaskLinks = int(tag.RowsAffected())
	}
	return tx.Commit(ctx)
}

// taskRefs maps the keys of every imported task of the snapshot's projects to the task.
func (l *loader) taskRefs(ctx context.Context) (map[string]taskRef, error) {
	rows, err := l.pool.Query(ctx,
		`SELECT p.project_key, t.task_number, t.id, t.project_id
		 FROM tasks t JOIN projects p ON p.id = t.project_id
		 WHERE p.project_key = ANY($1) AND t.deleted_at IS NULL AND p.deleted_at IS NULL`,
		l.site.Projects)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	refs := map[string]taskRef{}
	for rows.Next() {
		var key string
		var num int32
		var ref taskRef
		if err := rows.Scan(&key, &num, &ref.id, &ref.projectID); err != nil {
			return nil, err
		}
		refs[fmt.Sprintf("%s-%d", key, num)] = ref
	}
	return refs, rows.Err()
}

func (l *loader) addIssueLink(rel *relationSet, refs map[string]taskRef, self taskRef, link IssueLink) {
	target, imported := refs[link.TargetKey]
	if strings.EqualFold(link.TypeName, "blocks") && imported && target.projectID == self.projectID {
		e := blockerEdge{blocked: target.id, blocker: self.id}
		if !link.Outward {
			e = blockerEdge{blocked: self.id, blocker: target.id}
		}
		if rel.addBlocker(e) {
			return
		}
	}
	l.linkTo(rel, refs, self.id, link.TargetKey, firstNonEmpty(link.Phrase, strings.ToLower(link.TypeName), "linked to"))
}

// linkTo adds a task link from task to the issue key, pointing at the imported task
// or, when that issue was not imported, at Jira.
func (l *loader) linkTo(rel *relationSet, refs map[string]taskRef, task uuid.UUID, key, phrase string) {
	url := l.jiraURL(key)
	if _, ok := refs[key]; ok {
		url = l.taskURL(key)
	}
	rel.addLink(task, url, phrase+" "+key)
}
