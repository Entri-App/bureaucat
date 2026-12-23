package jiraimport

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// projectLoad holds one project's id maps while it is written.
type projectLoad struct {
	*loader
	project     *Project
	issues      []*Issue
	projectID   uuid.UUID
	states      map[string]uuid.UUID // Jira status id -> state
	stateNames  map[string]string    // Jira status id -> state name
	stateOrder  []Status             // the statuses that got a state, in position order
	defState    uuid.UUID
	defIndex    int        // the default state's index in stateOrder
	kept        []Workflow // the Jira workflows in use
	wfs         workflowImport
	workflowIDs []uuid.UUID          // index in wfs.workflows -> workflow
	typeIDs     []uuid.UUID          // index in wfs.types -> task type
	labels      map[string]uuid.UUID // label name -> label
	labelColors map[string]string    // label name -> colour
	workTypes   []string             // work type labels, in first-seen order
	modules     map[string]uuid.UUID // Jira version id -> module
	cycles      map[int64]uuid.UUID  // Jira sprint id -> cycle
	sprints     map[int64]Sprint
	tasks       map[int]uuid.UUID // issue number -> task
	uploadURL   map[string]string // Jira attachment id -> Bureaucat upload URL
	saved       []savedUpload
	members     map[uuid.UUID]bool
	res         ProjectResult
}

// loadProject writes one project in a single transaction. Attachments are put in the
// bucket first, because descriptions link to them, and removed again if the project fails.
func (l *loader) loadProject(ctx context.Context, key string) (*ProjectResult, error) {
	p, err := readProject(l.opts.SnapshotDir, key)
	if err != nil {
		return nil, err
	}
	pl := &projectLoad{
		loader: l, project: p, projectID: uuid.New(),
		states: map[string]uuid.UUID{}, labels: map[string]uuid.UUID{}, modules: map[string]uuid.UUID{},
		cycles: map[int64]uuid.UUID{}, sprints: map[int64]Sprint{}, tasks: map[int]uuid.UUID{},
		uploadURL: map[string]string{}, members: map[uuid.UUID]bool{},
		res: ProjectResult{Key: key},
	}
	if err := readIssues(l.opts.SnapshotDir, key, func(is *Issue) error {
		pl.issues = append(pl.issues, is)
		return nil
	}); err != nil {
		return nil, err
	}

	if pl.saved, err = l.saveAttachments(pl.issues, &pl.res); err != nil {
		return nil, err
	}
	for _, s := range pl.saved {
		pl.uploadURL[s.att.ID] = "/api/v1/uploads/" + s.id.String()
	}

	if err := pl.write(ctx); err != nil {
		l.deleteUploads(pl.saved)
		return nil, err
	}
	return &pl.res, nil
}

func (pl *projectLoad) write(ctx context.Context) error {
	tx, err := pl.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)

	steps := []struct {
		name string
		fn   func(context.Context, pgx.Tx) error
	}{
		{"project", pl.writeProject},
		{"states", pl.writeStates},
		{"workflows", pl.writeWorkflows},
		{"task types", pl.writeTaskTypes},
		{"labels", pl.writeLabels},
		{"templates", pl.writeTemplates},
		{"views", pl.writeViews},
		{"modules", pl.writeModules},
		{"cycles", pl.writeCycles},
		{"uploads", pl.writeUploads},
		{"tasks", pl.writeTasks},
		{"task details", pl.writeTaskDetails},
		{"comments", pl.writeComments},
		{"history", pl.writeHistory},
		{"members", pl.writeMembers},
	}
	for _, s := range steps {
		if err := s.fn(ctx, tx); err != nil {
			return fmt.Errorf("%s: %w", s.name, err)
		}
	}
	return tx.Commit(ctx)
}

func (pl *projectLoad) writeProject(ctx context.Context, tx pgx.Tx) error {
	created := pl.now
	for _, is := range pl.issues {
		if !is.Created.IsZero() && is.Created.Before(created) {
			created = is.Created
		}
	}
	var desc *string
	if d := strings.TrimSpace(pl.project.Description); d != "" {
		desc = &d
	}
	name := truncateRunes(firstNonEmpty(pl.project.Name, pl.project.Key), 255)
	_, err := tx.Exec(ctx,
		`INSERT INTO projects (id, project_key, name, description, created_by, workspace_id, is_private, created_at, updated_at)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)`,
		pl.projectID, pl.project.Key, name, desc, pl.adminID, pl.wsID, pl.opts.Private, created, pl.now)
	return err
}

func (pl *projectLoad) writeStates(ctx context.Context, tx pgx.Tx) error {
	used := map[string]bool{}
	for _, is := range pl.issues {
		used[is.StatusID] = true
	}
	pl.kept = keptWorkflows(pl.project.Workflows, pl.issues)
	if !hasIssueTypeUsage(pl.project.Workflows) {
		pl.logf("%s: %s", pl.project.Key, noIssueTypeUsage)
	}
	ordered := orderStatuses(pl.project.Statuses, pl.project.Boards, withWorkflowStatuses(used, pl.kept))
	if len(ordered) == 0 {
		ordered = []Status{{ID: "", Name: "To Do", Category: "new"}}
	}
	names := uniqueStateNames(ordered)
	pl.stateNames = names
	pl.stateOrder = ordered
	def := defaultStateIndex(ordered)
	pl.defIndex = def

	rows := make([][]any, 0, len(ordered))
	for i, s := range ordered {
		id := uuid.New()
		pl.states[s.ID] = id
		if i == def {
			pl.defState = id
		}
		t := stateTypeFor(s)
		rows = append(rows, []any{id, pl.projectID, t, names[s.ID], stateColors[t], int32(i), i == def, pl.now})
	}
	pl.res.States = len(rows)
	return copyRows(ctx, tx, "project_states",
		[]string{"id", "project_id", "state_type", "name", "color", "position", "is_default", "created_at"}, rows)
}

// writeTemplates adds a task template per work type, applying its label, and makes
// the project require one, so new tasks get a work type the way Jira asks for one.
// Bureaucat has no work type field.
func (pl *projectLoad) writeTemplates(ctx context.Context, tx pgx.Tx) error {
	rows := make([][]any, 0, len(pl.workTypes))
	for _, name := range pl.workTypes {
		rows = append(rows, []any{uuid.New(), pl.projectID, truncateRunes(name, maxTemplateNameLen), pl.adminID,
			[]uuid.UUID{pl.labels[name]}, pl.now, pl.now})
	}
	pl.res.Templates = len(rows)
	if len(rows) == 0 {
		return nil
	}
	if err := copyRows(ctx, tx, "task_templates",
		[]string{"id", "project_id", "name", "created_by", "default_labels", "created_at", "updated_at"}, rows); err != nil {
		return err
	}
	// As Jira asks for a work type, new tasks must start from a work type template.
	_, err := tx.Exec(ctx, `UPDATE projects SET require_template = TRUE WHERE id = $1`, pl.projectID)
	return err
}

// issueLabels lists an issue's label names: its type, components and Jira labels.
func issueLabels(is *Issue) []string {
	var out []string
	if t := workTypeLabel(is.TypeName); t != "" {
		out = append(out, t)
	}
	for _, c := range is.Components {
		out = append(out, componentLabel(c))
	}
	for _, l := range is.Labels {
		if l = truncateRunes(strings.TrimSpace(l), maxLabelLen); l != "" {
			out = append(out, l)
		}
	}
	if isLowestPriority(is.PriorityName) {
		out = append(out, lowestPriorityLabel)
	}
	return out
}

func (pl *projectLoad) writeLabels(ctx context.Context, tx pgx.Tx) error {
	colors := map[string]string{}
	var order, workTypes []string
	add := func(name, color string) {
		if _, ok := colors[name]; !ok {
			colors[name] = color
			order = append(order, name)
		}
	}
	for _, is := range pl.issues {
		if t := workTypeLabel(is.TypeName); t != "" {
			add(t, workTypeColor(t))
			if !is.TypeIsSubtask {
				workTypes = appendUnique(workTypes, t) // templates are for main tasks only
			}
		}
		for _, c := range is.Components {
			add(componentLabel(c), componentLabelColor)
		}
		for _, name := range is.Labels {
			if name = truncateRunes(strings.TrimSpace(name), maxLabelLen); name != "" {
				add(name, jiraLabelColor)
			}
		}
		if isLowestPriority(is.PriorityName) {
			add(lowestPriorityLabel, lowestPriorityColor)
		}
	}
	pl.labelColors = colors
	pl.workTypes = workTypes
	rows := make([][]any, 0, len(order))
	for _, name := range order {
		id := uuid.New()
		pl.labels[name] = id
		rows = append(rows, []any{id, pl.projectID, name, colors[name], pl.now})
	}
	pl.res.Labels = len(rows)
	return copyRows(ctx, tx, "project_labels", []string{"id", "project_id", "name", "color", "created_at"}, rows)
}

func (pl *projectLoad) writeModules(ctx context.Context, tx pgx.Tx) error {
	rows := make([][]any, 0, len(pl.project.Versions))
	for _, v := range pl.project.Versions {
		id := uuid.New()
		pl.modules[v.ID] = id
		var desc *string
		if d := strings.TrimSpace(v.Description); d != "" {
			desc = &d
		}
		start, end := datePtr(v.StartDate), datePtr(v.ReleaseDate)
		if start != nil && end != nil && end.Before(*start) {
			end = start
		}
		rows = append(rows, []any{id, pl.projectID, truncateRunes(v.Name, 255), desc, moduleStatusFor(v, pl.now), start, end, (*uuid.UUID)(nil), pl.adminID, pl.now, pl.now})
	}

	// Each epic becomes a module that groups the work under it. The epic stays a task
	// too (see writeTaskDetails), keeping its description, comments and history.
	statuses := map[string]Status{}
	for _, s := range pl.project.Statuses {
		statuses[s.ID] = s
	}
	for _, is := range pl.issues {
		if !isEpic(is) {
			continue
		}
		id := uuid.New()
		pl.modules[epicModuleKey(is.Key)] = id
		desc := "Jira epic " + is.Key
		start, end := datePtr(is.StartDate), datePtr(is.DueDate)
		if start != nil && end != nil && end.Before(*start) {
			end = start
		}
		var lead *uuid.UUID
		if uid, ok := pl.users[is.AssigneeID]; ok {
			lead = &uid
		}
		title := truncateRunes(firstNonEmpty(strings.TrimSpace(is.Summary), is.Key), 255)
		created := orNow(is.Created, pl.now)
		rows = append(rows, []any{id, pl.projectID, title, &desc, epicModuleStatus(statuses[is.StatusID]), start, end, lead,
			pl.user(is.ReporterID, is.CreatorID), created, orNow(is.Updated, created)})
		pl.res.EpicModules++
	}
	pl.res.Modules = len(rows)
	return copyRows(ctx, tx, "modules",
		[]string{"id", "project_id", "title", "description", "status", "start_date", "end_date", "lead_id", "created_by", "created_at", "updated_at"}, rows)
}

// writeCycles creates a cycle for every sprint of the project's own boards and every
// sprint one of its issues was in, so sprints of shared boards follow their issues.
func (pl *projectLoad) writeCycles(ctx context.Context, tx pgx.Tx) error {
	ownBoard := map[int64]bool{}
	for _, b := range pl.project.Boards {
		ownBoard[b.ID] = true
	}
	referenced := map[int64]bool{}
	for _, is := range pl.issues {
		for _, id := range is.SprintIDs {
			referenced[id] = true
		}
	}
	var rows [][]any
	for _, s := range pl.project.Sprints {
		if !referenced[s.ID] && !ownBoard[s.BoardID] {
			continue
		}
		if _, dup := pl.cycles[s.ID]; dup {
			continue
		}
		id := uuid.New()
		pl.cycles[s.ID] = id
		pl.sprints[s.ID] = s
		start, end := cycleDates(s, pl.now)
		var goal *string
		if g := strings.TrimSpace(s.Goal); g != "" {
			goal = &g
		}
		rows = append(rows, []any{id, pl.projectID, truncateRunes(firstNonEmpty(s.Name, "Sprint"), maxCycleLen), goal, start, end, pl.adminID, pl.now, pl.now})
	}
	pl.res.Cycles = len(rows)
	return copyRows(ctx, tx, "cycles",
		[]string{"id", "project_id", "title", "description", "start_date", "end_date", "created_by", "created_at", "updated_at"}, rows)
}

func (pl *projectLoad) writeUploads(ctx context.Context, tx pgx.Tx) error {
	rows := make([][]any, 0, len(pl.saved))
	for _, s := range pl.saved {
		created := s.att.Created
		if created.IsZero() {
			created = pl.now
		}
		mime := firstNonEmpty(truncateRunes(s.att.MimeType, maxMimeLen), "application/octet-stream")
		name := truncateRunes(firstNonEmpty(s.att.Filename, "file"), maxFilenameLen)
		rows = append(rows, []any{s.id, name, s.storedName, mime, s.att.Size, pl.user(s.att.AuthorID), created})
	}
	return copyRows(ctx, tx, "uploads",
		[]string{"id", "filename", "stored_name", "mime_type", "size_bytes", "uploaded_by", "created_at"}, rows)
}

func (pl *projectLoad) rewriter() *htmlRewriter {
	return &htmlRewriter{
		siteURL: pl.siteURL,
		attachmentURL: func(id string) (string, bool) {
			u, ok := pl.uploadURL[id]
			return u, ok
		},
		taskURL: func(key string) (string, bool) {
			if !pl.inSnap[projectKeyOf(key)] || issueNumber(key) == 0 {
				return "", false
			}
			return fmt.Sprintf("/projects/%s/tasks/%d", projectKeyOf(key), issueNumber(key)), true
		},
	}
}

func (pl *projectLoad) writeTasks(ctx context.Context, tx pgx.Tx) error {
	rw := pl.rewriter()
	rows := make([][]any, 0, len(pl.issues))
	for _, is := range pl.issues {
		id := uuid.New()
		pl.tasks[is.Number] = id
		state, ok := pl.states[is.StatusID]
		if !ok {
			state = pl.defState
		}
		var desc *string
		if d := rw.Rewrite(is.DescriptionHTML) + fieldsTableHTML(taskFieldRows(is)); d != "" {
			desc = &d
		}
		title := truncateRunes(firstNonEmpty(strings.TrimSpace(is.Summary), "(no summary)"), maxTitleLen)
		created := orNow(is.Created, pl.now)
		rows = append(rows, []any{
			id, pl.projectID, int32(is.Number), title, desc, state, priorityFor(is.PriorityName),
			pl.user(is.ReporterID, is.CreatorID), created, orNow(is.Updated, created),
			timePtr(is.StartDate), timePtr(is.DueDate), estimateFor(is.StoryPoints), pl.taskType(is),
		})
	}
	pl.res.Tasks = len(rows)
	if err := copyRows(ctx, tx, "tasks",
		[]string{"id", "project_id", "task_number", "title", "description", "state_id", "priority", "created_by", "created_at", "updated_at", "start_date", "due_date", "estimate", "task_type_id"},
		rows); err != nil {
		return err
	}

	// Parents in the same project become subtask links; parents elsewhere become
	// task links once every project is in (see loadRelations).
	var ids, parents []string
	for _, is := range pl.issues {
		if is.ParentKey == "" || projectKeyOf(is.ParentKey) != pl.project.Key {
			continue
		}
		if _, epic := pl.modules[epicModuleKey(is.ParentKey)]; epic {
			continue // work under an epic goes in the epic's module instead
		}
		parent, ok := pl.tasks[issueNumber(is.ParentKey)]
		if !ok || parent == pl.tasks[is.Number] {
			continue
		}
		ids = append(ids, pl.tasks[is.Number].String())
		parents = append(parents, parent.String())
	}
	if len(ids) == 0 {
		return nil
	}
	_, err := tx.Exec(ctx,
		`UPDATE tasks SET parent_task_id = v.parent_id
		 FROM (SELECT unnest($1::uuid[]) AS id, unnest($2::uuid[]) AS parent_id) v
		 WHERE tasks.id = v.id`,
		ids, parents)
	return err
}

// writeTaskDetails writes assignees, labels, modules, cycles, followers, attachments and web links.
func (pl *projectLoad) writeTaskDetails(ctx context.Context, tx pgx.Tx) error {
	var assignees, taskLabels, moduleTasks, cycleTasks, followers, attachments, links [][]any
	for _, is := range pl.issues {
		taskID := pl.tasks[is.Number]
		created := orNow(is.Created, pl.now)
		by := pl.user(is.ReporterID, is.CreatorID)
		pl.members[by] = true

		// Other Assignees join the assignee; people in other people fields (QA / Tester,
		// Code Reviewer, Designer...) follow the task, as Bureaucat has no such fields.
		assigneeIDs, followerIDs := []string{is.AssigneeID}, []string{is.ReporterID, is.AssigneeID}
		for _, fv := range is.Fields {
			if isOtherAssignees(fv.Name) {
				assigneeIDs = append(assigneeIDs, fv.UserIDs...)
			}
			followerIDs = append(followerIDs, fv.UserIDs...)
			for _, accountID := range fv.UserIDs {
				if uid, ok := pl.users[accountID]; ok {
					pl.members[uid] = true
				}
			}
		}
		seenAssignee := map[uuid.UUID]bool{}
		for _, accountID := range assigneeIDs {
			if uid, ok := pl.users[accountID]; ok && !seenAssignee[uid] {
				seenAssignee[uid] = true
				assignees = append(assignees, []any{taskID, uid, created, by})
				pl.members[uid] = true
			}
		}

		seenLabel := map[uuid.UUID]bool{}
		for _, name := range issueLabels(is) {
			if lid, ok := pl.labels[name]; ok && !seenLabel[lid] {
				seenLabel[lid] = true
				taskLabels = append(taskLabels, []any{taskID, lid, created, by})
			}
		}

		seenModule := map[uuid.UUID]bool{}
		for _, key := range []string{epicModuleKey(is.Key), epicModuleKey(is.ParentKey)} {
			if mid, ok := pl.modules[key]; ok && !seenModule[mid] {
				seenModule[mid] = true
				moduleTasks = append(moduleTasks, []any{mid, taskID, created, by})
			}
		}
		for _, vid := range is.FixVersionIDs {
			if mid, ok := pl.modules[vid]; ok && !seenModule[mid] {
				seenModule[mid] = true
				moduleTasks = append(moduleTasks, []any{mid, taskID, created, by})
			}
		}

		// The latest sprint is the task's cycle; the sprints it was carried over from stay as history.
		if latest, ok := latestSprint(is.SprintIDs, pl.sprints); ok {
			seenCycle := map[uuid.UUID]bool{}
			for _, sid := range is.SprintIDs {
				if cid, ok := pl.cycles[sid]; ok && !seenCycle[cid] {
					seenCycle[cid] = true
					cycleTasks = append(cycleTasks, []any{cid, taskID, created, by, sid == latest})
				}
			}
		}

		seenFollower := map[uuid.UUID]bool{}
		for _, accountID := range append(followerIDs, is.WatcherIDs...) {
			if uid, ok := pl.users[accountID]; ok && !seenFollower[uid] {
				seenFollower[uid] = true
				followers = append(followers, []any{taskID, uid, created})
			}
		}

		seenURL := map[string]bool{}
		addLink := func(u, title string) {
			if u == "" || seenURL[u] {
				return
			}
			seenURL[u] = true
			links = append(links, []any{uuid.New(), taskID, u, truncateRunes(title, 255), by, created})
		}
		if pl.opts.JiraLinks {
			addLink(pl.jiraURL(is.Key), "Jira "+is.Key)
		}
		for _, rl := range is.RemoteLinks {
			if strings.HasPrefix(rl.URL, "https://") || strings.HasPrefix(rl.URL, "http://") {
				addLink(rl.URL, firstNonEmpty(rl.Title, rl.URL))
			}
		}
	}
	for _, s := range pl.saved {
		created := orNow(s.att.Created, pl.now)
		attachments = append(attachments, []any{s.id, "task", pl.tasks[s.taskNumber], pl.user(s.att.AuthorID), created})
	}
	pl.res.Attachments = len(attachments)

	inserts := []struct {
		table string
		cols  []string
		rows  [][]any
	}{
		{"task_assignees", []string{"task_id", "user_id", "assigned_at", "assigned_by"}, assignees},
		{"task_labels", []string{"task_id", "label_id", "added_at", "added_by"}, taskLabels},
		{"module_tasks", []string{"module_id", "task_id", "added_at", "added_by"}, moduleTasks},
		{"cycle_tasks", []string{"cycle_id", "task_id", "added_at", "added_by", "is_current"}, cycleTasks},
		{"task_followers", []string{"task_id", "user_id", "followed_at"}, followers},
		{"attachments", []string{"upload_id", "entity_type", "entity_id", "created_by", "created_at"}, attachments},
		{"task_links", []string{"id", "task_id", "url", "title", "created_by", "created_at"}, links},
	}
	for _, in := range inserts {
		if err := copyRows(ctx, tx, in.table, in.cols, in.rows); err != nil {
			return err
		}
	}
	return nil
}

func (pl *projectLoad) writeComments(ctx context.Context, tx pgx.Tx) error {
	rw := pl.rewriter()
	var rows [][]any
	for _, is := range pl.issues {
		taskID := pl.tasks[is.Number]
		for _, c := range is.Comments {
			body := rw.Rewrite(c.BodyHTML)
			if body == "" {
				continue
			}
			author := pl.user(c.AuthorID)
			pl.members[author] = true
			created := orNow(c.Created, pl.now)
			rows = append(rows, []any{uuid.New(), taskID, body, author, created, orNow(c.Updated, created)})
		}
	}
	pl.res.Comments = len(rows)
	return copyRows(ctx, tx, "comments", []string{"id", "task_id", "content", "created_by", "created_at", "updated_at"}, rows)
}

// writeMembers makes everyone who worked on the project a member, the Jira project lead
// and the importing admin project admins, and all of them workspace members.
func (pl *projectLoad) writeMembers(ctx context.Context, tx pgx.Tx) error {
	roles := map[uuid.UUID]string{}
	for uid := range pl.members {
		roles[uid] = "member"
	}
	if lead, ok := pl.users[pl.project.LeadID]; ok {
		roles[lead] = "admin"
	}
	roles[pl.adminID] = "admin"

	rows := make([][]any, 0, len(roles))
	userIDs := make([]string, 0, len(roles))
	for uid, role := range roles {
		rows = append(rows, []any{uuid.New(), pl.projectID, uid, role, pl.now})
		userIDs = append(userIDs, uid.String())
	}
	if err := copyRows(ctx, tx, "project_members", []string{"id", "project_id", "user_id", "role", "joined_at"}, rows); err != nil {
		return err
	}
	_, err := tx.Exec(ctx,
		`INSERT INTO workspace_members (workspace_id, user_id)
		 SELECT $1, unnest($2::uuid[])
		 ON CONFLICT (workspace_id, user_id) DO NOTHING`,
		pl.wsID, userIDs)
	return err
}

func orNow(t, fallback time.Time) time.Time {
	if t.IsZero() {
		return fallback
	}
	return t
}

func timePtr(t *time.Time) *time.Time {
	if t == nil || t.IsZero() {
		return nil
	}
	v := t.UTC()
	return &v
}

func datePtr(t *time.Time) *time.Time {
	if t == nil || t.IsZero() {
		return nil
	}
	v := dateOnly(*t)
	return &v
}
