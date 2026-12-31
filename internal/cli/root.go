package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/pya-h/JobMate/internal/app"
	"github.com/pya-h/JobMate/internal/config"
	"github.com/pya-h/JobMate/internal/domain"
	"github.com/pya-h/JobMate/internal/workspace"
)

const Version = "0.1.0-dev"

type GlobalFlags struct {
	UserSlug       string
	JSON           bool
	WorkspacesRoot string
}

type Runner struct {
	Service *app.Service
	Out     io.Writer
	ErrOut  io.Writer
	Flags   GlobalFlags
}

func NewRootCmd(svc *app.Service, out, errOut io.Writer) *cobra.Command {
	if out == nil {
		out = os.Stdout
	}
	if errOut == nil {
		errOut = os.Stderr
	}
	r := &Runner{
		Service: svc,
		Out:     out,
		ErrOut:  errOut,
		Flags: GlobalFlags{
			UserSlug:       workspace.DefaultUserSlug,
			WorkspacesRoot: config.DefaultWorkspacesRoot,
		},
	}

	root := &cobra.Command{
		Use:           "jobmate",
		Short:         "Local-first, deterministic-first job discovery and application engine",
		SilenceUsage:  true,
		SilenceErrors: true,
		Version:       Version,
		PersistentPreRun: func(_ *cobra.Command, _ []string) {
			if r.Service != nil {
				r.Service.SetWorkspacesRoot(r.Flags.WorkspacesRoot)
				r.Service.SetInteractor(CLIInteractor{JSON: r.Flags.JSON})
			}
		},
	}
	root.SetOut(out)
	root.SetErr(errOut)

	root.PersistentFlags().StringVar(&r.Flags.UserSlug, "user", workspace.DefaultUserSlug, "workspace user slug")
	root.PersistentFlags().BoolVar(&r.Flags.JSON, "json", false, "emit structured JSON output")
	root.PersistentFlags().StringVar(&r.Flags.WorkspacesRoot, "workspaces-root", config.DefaultWorkspacesRoot, "root directory for per-user workspaces")

	root.AddCommand(newInitCmd(r))
	root.AddCommand(newWorkspacesCmd(r))
	root.AddCommand(newStatusCmd(r))
	root.AddCommand(newCollectCmd(r))
	root.AddCommand(newKBCmd(r))
	root.AddCommand(newAnswerCmd(r))
	root.AddCommand(newDBCmd(r))
	root.AddCommand(newProvidersCmd(r))
	root.AddCommand(newAddFactCmd(r))
	root.AddCommand(newProjectsCmd(r))
	root.AddCommand(newProblemsCmd(r))
	root.AddCommand(newJobCmd(r))
	root.AddCommand(newAuditCmd(r))
	root.AddCommand(newSourcesCmd(r))
	root.AddCommand(newDiscoverCmd(r))
	root.AddCommand(newEvaluateCmd(r))
	root.AddCommand(newWhyCmd(r))
	root.AddCommand(newDigestCmd(r))
	root.AddCommand(newResearchCmd(r))
	root.AddCommand(newFormCmd(r))
	root.AddCommand(newRunCmd(r))
	root.AddCommand(newApproveCmd(r))
	root.AddCommand(newMarkCmd(r))
	root.AddCommand(newArchiveCmd(r))
	root.AddCommand(newReportCmd(r))
	root.AddCommand(newPrepCmd(r))
	root.AddCommand(newServeCmd(r))
	root.AddCommand(newUICmd(r))

	if svc != nil {
		svc.SetCommandCatalog(ExportCatalog(root))
	}
	return root
}

func runInitWorkspace(cmd *cobra.Command, r *Runner, targetSlug string) error {
	ctx, cancel := context.WithTimeout(cmd.Context(), 30*time.Second)
	defer cancel()

	slug, err := workspace.ValidateUserSlug(targetSlug)
	if err != nil {
		return fmt.Errorf("init command: %w", err)
	}

	svc := r.serviceForFlags()
	res, err := svc.InitWorkspace(ctx, slug)
	if r.Flags.JSON {
		if encErr := writeJSON(r.Out, res); encErr != nil {
			return encErr
		}
		if err != nil {
			return fmt.Errorf("init command: %w", err)
		}
		return nil
	}
	if err != nil {
		return fmt.Errorf("init command: %w", err)
	}
	if _, err := fmt.Fprintln(r.Out, styleTitle.Render("JobMate Workspace Initialized")); err != nil {
		return fmt.Errorf("write init header: %w", err)
	}
	if err := renderStatusLine(r.Out, "User", res.UserSlug, styleOK); err != nil {
		return err
	}
	if err := renderStatusLine(r.Out, "Workspace", res.WorkspaceDir, styleDim); err != nil {
		return err
	}
	cfgStatus := "existing"
	if res.ConfigCreated {
		cfgStatus = "created starter config.toml"
	}
	if err := renderStatusLine(r.Out, "Config", fmt.Sprintf("%s (%s)", res.ConfigFile, cfgStatus), styleDim); err != nil {
		return err
	}
	switch app.DBHealthState(res.DBState) {
	case app.DBHealthOK:
		if err := renderStatusLine(r.Out, "Database", fmt.Sprintf("migrated (schema v%d)", res.SchemaVersion), styleOK); err != nil {
			return err
		}
	case app.DBHealthUnconfigured:
		if err := renderStatusLine(r.Out, "Database", "unconfigured (set JOBMATE_DATABASE_URL to run migrations)", styleWarn); err != nil {
			return err
		}
	case app.DBHealthUnreachable, app.DBHealthNeedsMigration:
		if err := renderStatusLine(r.Out, "Database", fmt.Sprintf("%s: %s", res.DBState, res.DBMessage), styleErr); err != nil {
			return err
		}
	}
	if res.UserSlug != workspace.DefaultUserSlug {
		if err := renderStatusLine(r.Out, "Tip", fmt.Sprintf("pass --user %s to CLI commands or select %q in the Web UI", res.UserSlug, res.UserSlug), styleDim); err != nil {
			return err
		}
	}
	return nil
}

func newInitCmd(r *Runner) *cobra.Command {
	var nameFlag string
	cmd := &cobra.Command{
		Use:   "init [workspace-name]",
		Short: "Initialize an independent user workspace, starter config.toml, and database migrations",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			target := r.Flags.UserSlug
			if len(args) == 1 && nameFlag != "" && args[0] != nameFlag {
				return fmt.Errorf("init command: positional workspace name %q conflicts with --name %q", args[0], nameFlag)
			}
			if nameFlag != "" {
				target = nameFlag
			} else if len(args) == 1 {
				target = args[0]
			}
			return runInitWorkspace(cmd, r, target)
		},
	}
	cmd.Flags().StringVar(&nameFlag, "name", "", "workspace name/slug to initialize (defaults to --user)")
	return cmd
}

func newWorkspacesCmd(r *Runner) *cobra.Command {
	listRun := func(_ *cobra.Command, _ []string) error {
		items, err := r.serviceForFlags().ListWorkspaces()
		if err != nil {
			return fmt.Errorf("workspaces list: %w", err)
		}
		if r.Flags.JSON {
			return writeJSON(r.Out, map[string]any{"workspaces": items})
		}
		if _, err := fmt.Fprintln(r.Out, styleTitle.Render("JobMate Workspaces")); err != nil {
			return fmt.Errorf("write workspaces header: %w", err)
		}
		if len(items) == 0 {
			return renderStatusLine(r.Out, "Workspaces", "none initialized yet (run: jobmate init <name>)", styleWarn)
		}
		for _, ws := range items {
			details := "config=missing"
			if ws.ConfigExists {
				details = "config=ok"
			}
			if ws.KBExists {
				details += " kb=ok"
			}
			if ws.IsDefault {
				details += " (default)"
			}
			if err := renderStatusLine(r.Out, ws.Slug, fmt.Sprintf("%s [%s]", ws.Dir, details), styleOK); err != nil {
				return err
			}
		}
		return nil
	}

	cmd := &cobra.Command{
		Use:     "workspaces",
		Aliases: []string{"workspace", "ws"},
		Short:   "List and initialize independent user workspaces",
		RunE:    listRun,
	}
	cmd.AddCommand(&cobra.Command{
		Use:   "list",
		Short: "List all initialized workspaces",
		RunE:  listRun,
	})
	cmd.AddCommand(&cobra.Command{
		Use:   "init <name>",
		Short: "Initialize a new named workspace",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return runInitWorkspace(cmd, r, args[0])
		},
	})
	return cmd
}

func newStatusCmd(r *Runner) *cobra.Command {
	return &cobra.Command{
		Use:   "status",
		Short: "Report workspace readiness and database health",
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx, cancel := context.WithTimeout(cmd.Context(), 15*time.Second)
			defer cancel()

			svc := r.serviceForFlags()
			res, err := svc.GetStatus(ctx, r.Flags.UserSlug)
			if err != nil {
				return fmt.Errorf("status command: %w", err)
			}
			if r.Flags.JSON {
				if encErr := writeJSON(r.Out, res); encErr != nil {
					return encErr
				}
				if res.DBState == app.DBHealthUnreachable || res.ConfigError != "" {
					return domain.NewError(domain.ErrKindTransport, "status", "health check reported errors", nil)
				}
				return nil
			}

			if _, err := fmt.Fprintln(r.Out, styleTitle.Render("JobMate Status")); err != nil {
				return fmt.Errorf("write status header: %w", err)
			}
			if err := renderStatusLine(r.Out, "User", res.UserSlug, styleDim); err != nil {
				return err
			}
			if !res.WorkspaceExists {
				if err := renderStatusLine(r.Out, "Workspace", fmt.Sprintf("not initialized (%s)", res.WorkspaceDir), styleWarn); err != nil {
					return err
				}
			} else if err := renderStatusLine(r.Out, "Workspace", res.WorkspaceDir, styleOK); err != nil {
				return err
			}
			switch {
			case res.ConfigError != "":
				if err := renderStatusLine(r.Out, "Config", "invalid: "+res.ConfigError, styleErr); err != nil {
					return err
				}
			case res.ConfigExists:
				if err := renderStatusLine(r.Out, "Config", "ok", styleOK); err != nil {
					return err
				}
			default:
				if err := renderStatusLine(r.Out, "Config", "missing", styleWarn); err != nil {
					return err
				}
			}
			switch res.DBState {
			case app.DBHealthOK:
				reg := "registered"
				if !res.UserRegistered {
					reg = "not registered yet (run jobmate init)"
				}
				if err := renderStatusLine(r.Out, "Database", fmt.Sprintf("ok (schema v%d, user %s)", res.SchemaVersion, reg), styleOK); err != nil {
					return err
				}
			case app.DBHealthUnconfigured:
				if err := renderStatusLine(r.Out, "Database", "unconfigured (JOBMATE_DATABASE_URL not set)", styleWarn); err != nil {
					return err
				}
			case app.DBHealthNeedsMigration:
				if err := renderStatusLine(r.Out, "Database", "connected, migrations required (run jobmate init)", styleWarn); err != nil {
					return err
				}
			case app.DBHealthUnreachable:
				if err := renderStatusLine(r.Out, "Database", "unreachable: "+res.DBError, styleErr); err != nil {
					return err
				}
			}
			if res.WorkspaceExists {
				if err := renderStatusLine(r.Out, "Jobs Discovered", fmt.Sprintf("%d", res.DiscoveredJobsCount), styleDim); err != nil {
					return err
				}
				if err := renderStatusLine(r.Out, "Pending", fmt.Sprintf("%d", res.PendingCount), styleDim); err != nil {
					return err
				}
				if err := renderStatusLine(r.Out, "Applied", fmt.Sprintf("%d", res.AppliedCount), styleDim); err != nil {
					return err
				}
				if err := renderStatusLine(r.Out, "Awaiting Approval", fmt.Sprintf("%d", res.AwaitingApprovalCount), styleDim); err != nil {
					return err
				}
				if err := renderStatusLine(r.Out, "Pending Questions", fmt.Sprintf("%d", res.PendingQuestionsCount), styleDim); err != nil {
					return err
				}
				if err := renderStatusLine(r.Out, "Active Providers", fmt.Sprintf("%d", res.ActiveProvidersCount), styleDim); err != nil {
					return err
				}
			}
			if res.DBState == app.DBHealthUnreachable || res.ConfigError != "" {
				return domain.NewError(domain.ErrKindTransport, "status", "health check reported errors", nil)
			}
			return nil
		},
	}
}

func (r *Runner) serviceForFlags() *app.Service {
	return r.Service
}

// ExportCatalog derives live CLI metadata straight from the cobra tree so
// future Web UI Help screens never drift out of sync with the binary.
func ExportCatalog(root *cobra.Command) app.CommandCatalog {
	var specs []app.CommandSpec
	var globalFlags []app.FlagSpec
	root.PersistentFlags().VisitAll(func(f *pflag.Flag) {
		globalFlags = append(globalFlags, app.FlagSpec{
			Name:        f.Name,
			Shorthand:   f.Shorthand,
			Type:        f.Value.Type(),
			Default:     f.DefValue,
			Description: f.Usage,
		})
	})
	if len(globalFlags) > 0 {
		specs = append(specs, app.CommandSpec{
			Path:      root.CommandPath(),
			Use:       root.Use,
			Short:     "Global flags accepted by every JobMate command",
			Example:   "jobmate --user alice --json status",
			Available: true,
			Flags:     globalFlags,
		})
	}
	var walk func(cmd *cobra.Command)
	walk = func(cmd *cobra.Command) {
		for _, sub := range cmd.Commands() {
			if sub.Hidden {
				continue
			}
			var flags []app.FlagSpec
			sub.NonInheritedFlags().VisitAll(func(f *pflag.Flag) {
				flags = append(flags, app.FlagSpec{
					Name:        f.Name,
					Shorthand:   f.Shorthand,
					Type:        f.Value.Type(),
					Default:     f.DefValue,
					Description: f.Usage,
				})
			})
			specs = append(specs, app.CommandSpec{
				Path:      sub.CommandPath(),
				Use:       sub.Use,
				Aliases:   sub.Aliases,
				Short:     sub.Short,
				Example:   sub.Example,
				Available: true,
				Flags:     flags,
			})
			walk(sub)
		}
	}
	walk(root)
	return app.CommandCatalog{
		Version:  Version,
		Commands: specs,
	}
}

func writeJSON(w io.Writer, v any) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		return fmt.Errorf("encode json output: %w", err)
	}
	return nil
}

type StreamEventSink struct {
	Out    io.Writer
	ErrOut io.Writer
	JSON   bool
}

func (s StreamEventSink) Emit(ev app.Event) {
	if s.Out == nil {
		return
	}
	var err error
	if s.JSON {
		err = json.NewEncoder(s.Out).Encode(ev)
	} else {
		_, err = fmt.Fprintf(s.Out, "%s %s\n", styleDim.Render("["+ev.Stage+"]"), ev.Message)
	}
	if err != nil && s.ErrOut != nil {
		if _, logErr := fmt.Fprintf(s.ErrOut, "event write error: %v\n", err); logErr != nil {
			return
		}
	}
}
