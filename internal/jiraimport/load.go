package jiraimport

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"bureaucat/internal/uploads"
)

// keyPattern matches a valid Bureaucat project or workspace key.
var keyPattern = regexp.MustCompile(`^[A-Z][A-Z0-9]{0,9}$`)

// FileStore saves imported attachments; *uploads.Service implements it.
type FileStore interface {
	SaveReader(r io.Reader, filename, mimeType string, size int64) (*uploads.UploadResult, error)
	DeleteFile(storedName string) error
}

// LoadOptions configures Load.
type LoadOptions struct {
	// SnapshotDir is a directory written by Fetch.
	SnapshotDir string
	// AdminEmail is an existing Bureaucat admin; imported projects are created by them.
	AdminEmail string
	// WorkspaceKey and WorkspaceName name the workspace the projects go into; it is created if missing.
	WorkspaceKey  string
	WorkspaceName string
	// AppURL is Bureaucat's public URL, used for links between imported tasks.
	AppURL string
	// Projects limits the import to these keys; empty means every project in the snapshot.
	Projects []string
	// Private makes imported projects visible only to their members instead of the whole workspace.
	Private bool
	// JiraLinks adds a link from each task to its original Jira issue.
	JiraLinks bool
	// Files stores attachments; nil imports tasks without their attachments.
	Files FileStore
	// Logf reports progress; nil discards it.
	Logf func(format string, args ...any)
}

// LoadResult reports what Load wrote.
type LoadResult struct {
	UsersCreated int             `json:"users_created"`
	UsersMatched int             `json:"users_matched"`
	Projects     []ProjectResult `json:"projects"`
	Skipped      []string        `json:"skipped,omitempty"`
	Blockers     int             `json:"blockers"`
	TaskLinks    int             `json:"task_links"`
}

// ProjectResult counts what one project import wrote.
type ProjectResult struct {
	Key                string `json:"key"`
	States             int    `json:"states"`
	Labels             int    `json:"labels"`
	Templates          int    `json:"templates"`
	Cycles             int    `json:"cycles"`
	Modules            int    `json:"modules"`
	EpicModules        int    `json:"epic_modules"`
	Tasks              int    `json:"tasks"`
	Comments           int    `json:"comments"`
	Attachments        int    `json:"attachments"`
	MissingAttachments int    `json:"missing_attachments"`
	HistoryRows        int    `json:"history_rows"`
	// Workflows are the workflows made from the project's Jira workflows, one each;
	// TaskTypes counts the task types made from its work types.
	Workflows []WorkflowResult `json:"workflows,omitempty"`
	TaskTypes int              `json:"task_types"`
	// Views are the shared views made from boards that narrow the project;
	// BoardsNotKept are the boards no view could be made from, with the reason.
	Views         []string `json:"views,omitempty"`
	BoardsNotKept []string `json:"boards_not_kept,omitempty"`
}

// WorkflowResult describes a workflow made from a Jira workflow.
type WorkflowResult struct {
	Name string `json:"name"`
	// IssueTypes are the Jira issue types that use the workflow.
	IssueTypes []string `json:"issue_types,omitempty"`
	// Transitions counts the moves it allows; Enforced says whether it was switched on.
	Transitions int  `json:"transitions"`
	Enforced    bool `json:"enforced"`
	// RulesNotKept lists Jira rules left behind.
	RulesNotKept []string `json:"rules_not_kept,omitempty"`
	// DueDateStates, AssigneeStates and EstimateStates are the states that, as in Jira,
	// need a due date, an assignee or an estimate (story points) to enter.
	DueDateStates  []string `json:"due_date_states,omitempty"`
	AssigneeStates []string `json:"assignee_states,omitempty"`
	EstimateStates []string `json:"estimate_states,omitempty"`
	// Default marks the project's default workflow, which tasks of other types follow.
	Default bool `json:"default,omitempty"`
}

type loader struct {
	pool    *pgxpool.Pool
	opts    LoadOptions
	site    *Site
	siteURL *url.URL
	adminID uuid.UUID
	users   map[string]uuid.UUID // Jira accountId -> Bureaucat user
	people  map[uuid.UUID]person // Bureaucat user -> names shown in activity
	wsID    uuid.UUID
	now     time.Time
	inSnap  map[string]bool // every project key in the snapshot
}

func (l *loader) logf(format string, args ...any) {
	if l.opts.Logf != nil {
		l.opts.Logf(format, args...)
	}
}

// Load writes a snapshot into Bureaucat. Users and the workspace are created first,
// then each project in its own transaction, then the links between tasks. A project
// whose key already exists is skipped, so a failed run can be repeated.
func Load(ctx context.Context, pool *pgxpool.Pool, opts LoadOptions) (*LoadResult, error) {
	opts.WorkspaceKey = strings.ToUpper(strings.TrimSpace(opts.WorkspaceKey))
	if !keyPattern.MatchString(opts.WorkspaceKey) {
		return nil, fmt.Errorf("workspace key %q must be 1-10 uppercase letters or digits, starting with a letter", opts.WorkspaceKey)
	}
	if opts.WorkspaceName == "" {
		opts.WorkspaceName = opts.WorkspaceKey
	}
	appURL, err := url.Parse(strings.TrimRight(opts.AppURL, "/"))
	if err != nil || (appURL.Scheme != "http" && appURL.Scheme != "https") || appURL.Host == "" {
		return nil, fmt.Errorf("app URL %q must be Bureaucat's public http(s) URL", opts.AppURL)
	}
	opts.AppURL = appURL.String()

	site, err := readSite(opts.SnapshotDir)
	if err != nil {
		return nil, fmt.Errorf("reading snapshot: %w", err)
	}
	siteURL, err := url.Parse(site.BaseURL)
	if err != nil {
		return nil, fmt.Errorf("snapshot site URL: %w", err)
	}
	keys, err := selectProjects(opts.SnapshotDir, site, opts.Projects)
	if err != nil {
		return nil, err
	}

	l := &loader{pool: pool, opts: opts, site: site, siteURL: siteURL, now: time.Now().UTC(), inSnap: map[string]bool{}}
	for _, k := range site.Projects {
		l.inSnap[k] = true
	}
	if err := pool.QueryRow(ctx,
		`SELECT id FROM users WHERE lower(email) = lower($1) AND user_type = 'admin' AND deactivated_at IS NULL`,
		opts.AdminEmail,
	).Scan(&l.adminID); err != nil {
		return nil, fmt.Errorf("no active Bureaucat admin with email %q: %w", opts.AdminEmail, err)
	}

	res := &LoadResult{}
	refs, err := referencedUsers(opts.SnapshotDir, keys)
	if err != nil {
		return nil, err
	}
	if err := l.loadUsers(ctx, refs, res); err != nil {
		return nil, fmt.Errorf("importing users: %w", err)
	}
	l.logf("users: %d created, %d matched existing accounts", res.UsersCreated, res.UsersMatched)
	if l.wsID, err = l.ensureWorkspace(ctx); err != nil {
		return nil, fmt.Errorf("preparing workspace: %w", err)
	}

	var loaded []string
	for _, key := range keys {
		var exists bool
		if err := pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM projects WHERE project_key = $1)`, key).Scan(&exists); err != nil {
			return res, err
		}
		if exists {
			msg := fmt.Sprintf("%s: a project with this key already exists, skipped", key)
			l.logf("%s", msg)
			res.Skipped = append(res.Skipped, msg)
			continue
		}
		pr, err := l.loadProject(ctx, key)
		if err != nil {
			return res, fmt.Errorf("project %s: %w", key, err)
		}
		res.Projects = append(res.Projects, *pr)
		loaded = append(loaded, key)
		l.logf("%s: %d tasks, %d comments, %d attachments imported", key, pr.Tasks, pr.Comments, pr.Attachments)
	}

	if len(loaded) > 0 {
		if err := l.loadRelations(ctx, loaded, res); err != nil {
			return res, fmt.Errorf("linking tasks: %w", err)
		}
		l.logf("links: %d blockers, %d task links", res.Blockers, res.TaskLinks)
	}
	return res, nil
}

// selectProjects returns the snapshot projects to import, refusing incomplete ones.
func selectProjects(dir string, site *Site, only []string) ([]string, error) {
	keys := site.Projects
	if len(only) > 0 {
		keys = nil
		for _, k := range only {
			k = strings.ToUpper(strings.TrimSpace(k))
			found := false
			for _, s := range site.Projects {
				found = found || s == k
			}
			if !found {
				return nil, fmt.Errorf("project %s is not in the snapshot", k)
			}
			keys = append(keys, k)
		}
	}
	for _, k := range keys {
		p, err := readProject(dir, k)
		if err != nil {
			return nil, err
		}
		if !p.Complete {
			return nil, fmt.Errorf("project %s was not fetched completely; run the fetch again", k)
		}
		if !keyPattern.MatchString(k) {
			return nil, fmt.Errorf("project key %s cannot be used in Bureaucat (1-10 uppercase letters or digits)", k)
		}
	}
	return keys, nil
}

// referencedUsers returns the Jira accounts the selected projects mention.
func referencedUsers(dir string, keys []string) (map[string]bool, error) {
	refs := map[string]bool{}
	add := func(ids ...string) {
		for _, id := range ids {
			if id != "" {
				refs[id] = true
			}
		}
	}
	for _, key := range keys {
		p, err := readProject(dir, key)
		if err != nil {
			return nil, err
		}
		add(p.LeadID)
		err = readIssues(dir, key, func(is *Issue) error {
			add(is.ReporterID, is.CreatorID, is.AssigneeID)
			add(is.WatcherIDs...)
			for _, fv := range is.Fields {
				add(fv.UserIDs...)
			}
			for _, c := range is.Comments {
				add(c.AuthorID)
			}
			for _, a := range is.Attachments {
				add(a.AuthorID)
			}
			for _, ch := range is.History {
				add(ch.AuthorID)
				for _, it := range ch.Items {
					if isUserField(it.Field) {
						add(it.From, it.To)
					}
				}
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	return refs, nil
}

// loadUsers matches Jira accounts to Bureaucat users by email and creates the rest.
// New users have no password: they sign in through SSO with the same email, or an
// admin sets one. Accounts with a hidden email, bots and former staff are created
// deactivated, so their work keeps its author but nobody can sign in as them.
func (l *loader) loadUsers(ctx context.Context, refs map[string]bool, res *LoadResult) error {
	l.users = map[string]uuid.UUID{}
	tx, err := l.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)

	byEmail := map[string]uuid.UUID{}
	takenNames := map[string]bool{}
	rows, err := tx.Query(ctx, `SELECT id, lower(email), lower(username) FROM users`)
	if err != nil {
		return err
	}
	for rows.Next() {
		var id uuid.UUID
		var email, username string
		if err := rows.Scan(&id, &email, &username); err != nil {
			rows.Close()
			return err
		}
		byEmail[email] = id
		takenNames[username] = true
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}

	ids := make([]string, 0, len(refs))
	for id := range refs {
		ids = append(ids, id)
	}
	sort.Strings(ids)

	var newRows [][]any
	for _, accountID := range ids {
		u, ok := l.site.Users[accountID]
		if !ok {
			u = User{AccountID: accountID, DisplayName: "Jira user"}
		}
		email := strings.ToLower(strings.TrimSpace(u.Email))
		hidden := email == ""
		if hidden {
			email = placeholderEmail(accountID)
		}
		if id, ok := byEmail[email]; ok {
			l.users[accountID] = id
			res.UsersMatched++
			continue
		}
		first, last := splitName(u.DisplayName)
		if first == "" {
			first = "Jira"
		}
		var deactivated *time.Time
		if hidden || !u.Active || u.AccountType == "app" {
			deactivated = &l.now
		}
		id := uuid.New()
		username := uniqueName(usernameBase(email, u.DisplayName), takenNames)
		newRows = append(newRows, []any{id, username, email, nil, first, last, "user", deactivated, l.now, l.now})
		byEmail[email] = id
		l.users[accountID] = id
	}
	if err := copyRows(ctx, tx, "users",
		[]string{"id", "username", "email", "password_hash", "first_name", "last_name", "user_type", "deactivated_at", "created_at", "updated_at"},
		newRows); err != nil {
		return err
	}
	res.UsersCreated = len(newRows)
	if err := l.loadPeople(ctx, tx); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// ensureWorkspace returns the target workspace, creating it if needed, with the admin as a workspace admin.
func (l *loader) ensureWorkspace(ctx context.Context) (uuid.UUID, error) {
	var id uuid.UUID
	err := l.pool.QueryRow(ctx,
		`SELECT id FROM workspaces WHERE workspace_key = $1 AND deleted_at IS NULL`, l.opts.WorkspaceKey,
	).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		id = uuid.New()
		_, err = l.pool.Exec(ctx,
			`INSERT INTO workspaces (id, workspace_key, name, description, created_by) VALUES ($1, $2, $3, $4, $5)`,
			id, l.opts.WorkspaceKey, l.opts.WorkspaceName, "Imported from Jira", l.adminID)
	}
	if err != nil {
		return uuid.Nil, err
	}
	_, err = l.pool.Exec(ctx,
		`INSERT INTO workspace_members (workspace_id, user_id, role) VALUES ($1, $2, 'admin')
		 ON CONFLICT (workspace_id, user_id) DO UPDATE SET role = 'admin'`,
		id, l.adminID)
	return id, err
}

// user returns the Bureaucat user for the first known Jira account, or the admin.
func (l *loader) user(accountIDs ...string) uuid.UUID {
	for _, id := range accountIDs {
		if u, ok := l.users[id]; ok {
			return u
		}
	}
	return l.adminID
}

// taskURL is the absolute Bureaucat URL of a task.
func (l *loader) taskURL(key string) string {
	return fmt.Sprintf("%s/projects/%s/tasks/%d", l.opts.AppURL, projectKeyOf(key), issueNumber(key))
}

// jiraURL is the original issue's URL in Jira.
func (l *loader) jiraURL(key string) string {
	return strings.TrimRight(l.site.BaseURL, "/") + "/browse/" + key
}

// savedUpload is an attachment stored in the bucket, remembered so a failed project can remove it again.
type savedUpload struct {
	id         uuid.UUID
	storedName string
	att        *Attachment
	taskNumber int
}

func (l *loader) deleteUploads(saved []savedUpload) {
	if l.opts.Files == nil {
		return
	}
	for _, s := range saved {
		if err := l.opts.Files.DeleteFile(s.storedName); err != nil {
			l.logf("could not remove uploaded file %s: %v", s.storedName, err)
		}
	}
}

// saveAttachments copies the project's downloaded attachments into the bucket.
func (l *loader) saveAttachments(issues []*Issue, pr *ProjectResult) ([]savedUpload, error) {
	var saved []savedUpload
	for _, is := range issues {
		for i := range is.Attachments {
			att := &is.Attachments[i]
			if l.opts.Files == nil || att.File == "" {
				pr.MissingAttachments++
				continue
			}
			s, err := l.saveAttachment(att)
			if err != nil {
				l.logf("%s: attachment %s not imported: %v", is.Key, att.Filename, err)
				pr.MissingAttachments++
				continue
			}
			s.taskNumber = is.Number
			saved = append(saved, s)
		}
	}
	return saved, nil
}

func (l *loader) saveAttachment(att *Attachment) (savedUpload, error) {
	path := filepath.Join(l.opts.SnapshotDir, filepath.Clean(att.File))
	f, err := os.Open(path)
	if err != nil {
		return savedUpload{}, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return savedUpload{}, err
	}
	mime := truncateRunes(att.MimeType, maxMimeLen)
	up, err := l.opts.Files.SaveReader(f, att.Filename, mime, st.Size())
	if err != nil {
		return savedUpload{}, err
	}
	return savedUpload{id: uuid.New(), storedName: up.StoredName, att: att}, nil
}

func copyRows(ctx context.Context, tx pgx.Tx, table string, cols []string, rows [][]any) error {
	if len(rows) == 0 {
		return nil
	}
	if _, err := tx.CopyFrom(ctx, pgx.Identifier{table}, cols, pgx.CopyFromRows(rows)); err != nil {
		return fmt.Errorf("inserting %s: %w", table, err)
	}
	return nil
}
