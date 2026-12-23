package cli

import (
	"context"
	"fmt"
	"log"
	"os"
	"strings"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/urfave/cli/v3"

	"bureaucat/internal/jiraimport"
	"bureaucat/internal/uploads"
)

// defaultImportMaxFileSize is the largest attachment the import copies (1 GiB).
const defaultImportMaxFileSize = 1 << 30

// JiraCommand groups the Jira Cloud migration commands: fetch a snapshot, review it, import it.
func JiraCommand() *cli.Command {
	return &cli.Command{
		Name:  "jira",
		Usage: "Migrate a Jira Cloud site into Bureaucat (fetch, then plan, then import)",
		Commands: []*cli.Command{
			jiraFetchCommand(),
			jiraPlanCommand(),
			jiraImportCommand(),
		},
	}
}

func projectList(cmd *cli.Command) []string {
	var out []string
	for _, p := range strings.Split(cmd.String("projects"), ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, strings.ToUpper(p))
		}
	}
	return out
}

func stderrLog(format string, args ...any) {
	log.Printf(format, args...)
}

func projectsFlag() cli.Flag {
	return &cli.StringFlag{Name: "projects", Usage: "Comma-separated project keys (default: all)"}
}

func jiraFetchCommand() *cli.Command {
	return &cli.Command{
		Name:  "fetch",
		Usage: "Copy Jira projects, issues, comments and attachments into a local snapshot directory",
		Description: "Reads JIRA_URL, JIRA_EMAIL and JIRA_API_TOKEN. Use an admin account so private projects " +
			"and user emails are visible. Safe to rerun: complete projects and downloaded files are kept. " +
			"The snapshot holds your Jira data; keep it somewhere private.",
		Flags: []cli.Flag{
			&cli.StringFlag{Name: "out", Usage: "Snapshot directory", Required: true},
			&cli.StringFlag{Name: "jira-url", Sources: cli.EnvVars("JIRA_URL"), Usage: "Jira site, e.g. https://example.atlassian.net", Required: true},
			&cli.StringFlag{Name: "jira-email", Sources: cli.EnvVars("JIRA_EMAIL"), Usage: "Jira account email", Required: true},
			&cli.StringFlag{Name: "jira-token", Sources: cli.EnvVars("JIRA_API_TOKEN"), Usage: "Jira API token (prefer the JIRA_API_TOKEN env var)", Required: true},
			projectsFlag(),
			&cli.BoolFlag{Name: "no-attachments", Usage: "Keep attachment metadata only, do not download files"},
			&cli.BoolFlag{Name: "no-history", Usage: "Do not fetch each issue's change history"},
			&cli.BoolFlag{Name: "watchers", Usage: "Fetch watchers (one extra request per issue)"},
			&cli.BoolFlag{Name: "remote-links", Usage: "Fetch web links (one extra request per issue)"},
			&cli.BoolFlag{Name: "refresh", Usage: "Fetch projects again even if the snapshot has them"},
		},
		Action: func(ctx context.Context, cmd *cli.Command) error {
			client, err := jiraimport.NewClient(cmd.String("jira-url"), cmd.String("jira-email"), cmd.String("jira-token"))
			if err != nil {
				return err
			}
			site, err := jiraimport.Fetch(ctx, client, jiraimport.FetchOptions{
				OutDir:      cmd.String("out"),
				Projects:    projectList(cmd),
				Attachments: !cmd.Bool("no-attachments"),
				History:     !cmd.Bool("no-history"),
				Watchers:    cmd.Bool("watchers"),
				RemoteLinks: cmd.Bool("remote-links"),
				Refresh:     cmd.Bool("refresh"),
				Logf:        stderrLog,
			})
			if err != nil {
				return err
			}
			return PrintJSON(map[string]any{"snapshot": cmd.String("out"), "projects": site.Projects, "users": len(site.Users)})
		},
	}
}

func jiraPlanCommand() *cli.Command {
	return &cli.Command{
		Name:  "plan",
		Usage: "Show what an import of a snapshot would create, without changing anything",
		Flags: []cli.Flag{
			&cli.StringFlag{Name: "in", Usage: "Snapshot directory", Required: true},
			projectsFlag(),
		},
		Action: func(ctx context.Context, cmd *cli.Command) error {
			rep, err := jiraimport.Plan(cmd.String("in"), projectList(cmd))
			if err != nil {
				return err
			}
			if !IsHuman(cmd) {
				return PrintJSON(rep)
			}
			printPlan(rep)
			return nil
		},
	}
}

func printPlan(rep *jiraimport.PlanReport) {
	u := rep.Users
	fmt.Printf("Jira site %s, fetched %s\n", rep.Site, rep.Fetched.Format("2006-01-02 15:04"))
	fmt.Printf("Users: %d (%d with email, %d hidden email, %d bots, %d inactive)\n\n", u.Referenced, u.WithEmail, u.HiddenEmail, u.Bots, u.Inactive)
	for _, p := range rep.Projects {
		fmt.Printf("%s  %s\n", p.Key, p.Name)
		fmt.Printf("  %d issues, %d comments, %d attachments (%.1f MB, %d missing)\n",
			p.Issues, p.Comments, p.Attachments, float64(p.AttachmentBytes)/(1<<20), p.MissingAttachments)
		fmt.Printf("  %d cycles, %d modules, %d labels, %d subtasks, %d parents in other projects, %d block links, %d other links\n",
			p.Cycles, p.Modules, p.Labels, p.Subtasks, p.ParentsElsewhere, p.BlockLinks, p.OtherLinks)
		if p.BoardUsed != "" {
			fmt.Printf("  board layout from %q\n", p.BoardUsed)
		}
		if len(p.BoardViews) > 0 {
			fmt.Printf("  boards saved as shared views: %s\n", strings.Join(p.BoardViews, ", "))
		}
		if len(p.BoardsNotKept) > 0 {
			fmt.Printf("  boards not kept: %s\n", strings.Join(p.BoardsNotKept, "; "))
		}
		for _, s := range p.States {
			def := ""
			if s.Default {
				def = " (default)"
			}
			fmt.Printf("    %-32s -> %-32s %-10s %6d issues%s\n", s.JiraStatus, s.State, s.Type, s.Issues, def)
		}
		for _, w := range p.Warnings {
			fmt.Printf("  warning: %s\n", w)
		}
		if len(p.TaskTypes) > 0 {
			fmt.Printf("  task types: %s\n", strings.Join(p.TaskTypes, ", "))
		}
		for _, w := range p.Workflows {
			fmt.Printf("  %s\n", workflowPlanLine(w))
			if len(w.DueDateStates) > 0 {
				fmt.Printf("    due date required to enter: %s\n", strings.Join(w.DueDateStates, ", "))
			}
			if len(w.AssigneeStates) > 0 {
				fmt.Printf("    assignee required to enter: %s\n", strings.Join(w.AssigneeStates, ", "))
			}
			if len(w.EstimateStates) > 0 {
				fmt.Printf("    estimate (story points) required to enter: %s\n", strings.Join(w.EstimateStates, ", "))
			}
			for _, r := range w.RulesNotKept {
				fmt.Printf("    rule not kept: %s\n", r)
			}
		}
		fmt.Println()
	}
}

// workflowPlanLine describes a planned workflow, e.g.
// `workflow "Bugs" (Bug): 3 allowed moves, enforced, default`.
func workflowPlanLine(w jiraimport.WorkflowPlan) string {
	types := ""
	if len(w.IssueTypes) > 0 {
		types = " (" + strings.Join(w.IssueTypes, ", ") + ")"
	}
	on := "enforced"
	if !w.Enforced {
		on = "saved switched off: some of its tasks are in states it does not have"
	}
	def := ""
	if w.Default {
		def = ", default"
	}
	return fmt.Sprintf("workflow %q%s: %d allowed moves, %s%s", w.Name, types, w.Transitions, on, def)
}

func jiraImportCommand() *cli.Command {
	return &cli.Command{
		Name:  "import",
		Usage: "Import a snapshot into the Bureaucat database and file bucket",
		Description: "Uses DATABASE_URL and the S3 settings of the server (S3_ENDPOINT, FILES_BUCKET_NAME, " +
			"FILES_BUCKET_ACCESS_KEY_ID, FILES_BUCKET_SECRET_ACCESS_KEY, S3_REGION). Run migrations first. " +
			"Projects whose key already exists are skipped, so a failed import can be rerun. Requires --yes.",
		Flags: []cli.Flag{
			&cli.StringFlag{Name: "in", Usage: "Snapshot directory", Required: true},
			&cli.StringFlag{Name: "database-url", Sources: cli.EnvVars("DATABASE_URL"), Usage: "PostgreSQL connection URL", Required: true},
			&cli.StringFlag{Name: "admin-email", Usage: "Email of an existing Bureaucat admin; imported projects are created by them", Required: true},
			&cli.StringFlag{Name: "workspace", Usage: "Workspace key to import into (created if missing)", Required: true},
			&cli.StringFlag{Name: "workspace-name", Usage: "Name for a new workspace (default: the key)"},
			&cli.StringFlag{Name: "app-url", Sources: cli.EnvVars("APP_URL"), Usage: "Bureaucat's public URL, for links between tasks", Required: true},
			projectsFlag(),
			&cli.BoolFlag{Name: "private", Usage: "Make projects visible to their members only (default: whole workspace)"},
			&cli.BoolFlag{Name: "no-jira-links", Usage: "Do not link tasks back to their Jira issues"},
			&cli.BoolFlag{Name: "skip-attachments", Usage: "Import without attachments"},
			&cli.IntFlag{Name: "max-file-size", Value: defaultImportMaxFileSize, Usage: "Largest attachment to copy, in bytes"},
		},
		Action: func(ctx context.Context, cmd *cli.Command) error {
			if err := RequireYes(cmd); err != nil {
				return err
			}
			pool, err := pgxpool.New(ctx, cmd.String("database-url"))
			if err != nil {
				return fmt.Errorf("connecting to the database: %w", err)
			}
			defer pool.Close()

			var files jiraimport.FileStore
			if !cmd.Bool("skip-attachments") {
				svc, err := uploads.NewService(uploads.Config{
					S3Endpoint:  os.Getenv("S3_ENDPOINT"),
					BucketName:  os.Getenv("FILES_BUCKET_NAME"),
					AccessKeyID: os.Getenv("FILES_BUCKET_ACCESS_KEY_ID"),
					SecretKey:   os.Getenv("FILES_BUCKET_SECRET_ACCESS_KEY"),
					Region:      os.Getenv("S3_REGION"),
					MaxFileSize: int64(cmd.Int("max-file-size")),
				})
				if err != nil {
					return fmt.Errorf("file bucket: %w", err)
				}
				files = svc
			}

			res, err := jiraimport.Load(ctx, pool, jiraimport.LoadOptions{
				SnapshotDir:   cmd.String("in"),
				AdminEmail:    cmd.String("admin-email"),
				WorkspaceKey:  cmd.String("workspace"),
				WorkspaceName: cmd.String("workspace-name"),
				AppURL:        cmd.String("app-url"),
				Projects:      projectList(cmd),
				Private:       cmd.Bool("private"),
				JiraLinks:     !cmd.Bool("no-jira-links"),
				Files:         files,
				Logf:          stderrLog,
			})
			if res != nil {
				if perr := PrintJSON(res); perr != nil && err == nil {
					err = perr
				}
			}
			return err
		},
	}
}
