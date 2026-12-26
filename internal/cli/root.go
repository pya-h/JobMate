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
		PersistentPreRun: func(cmd *cobra.Command, _ []string) {
			if r.Service != nil && cmd.Flags().Changed("workspaces-root") {
				r.Service.SetWorkspacesRoot(r.Flags.WorkspacesRoot)
			}
		},
	}
	root.SetOut(out)
	root.SetErr(errOut)

	root.PersistentFlags().StringVar(&r.Flags.UserSlug, "user", workspace.DefaultUserSlug, "workspace user slug")
	root.PersistentFlags().BoolVar(&r.Flags.JSON, "json", false, "emit structured JSON output")
	root.PersistentFlags().StringVar(&r.Flags.WorkspacesRoot, "workspaces-root", config.DefaultWorkspacesRoot, "root directory for per-user workspaces")

	root.AddCommand(newInitCmd(r))
	root.AddCommand(newStatusCmd(r))

	if svc != nil {
		svc.SetCommandCatalog(ExportCatalog(root))
	}
	return root
}

func newInitCmd(r *Runner) *cobra.Command {
	return &cobra.Command{
		Use:   "init",
		Short: "Initialize a user workspace, starter config.toml, and database migrations",
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx, cancel := context.WithTimeout(cmd.Context(), 30*time.Second)
			defer cancel()

			svc := r.serviceForFlags()
			res, err := svc.InitWorkspace(ctx, r.Flags.UserSlug)
			if r.Flags.JSON {
				if encErr := writeJSON(r.Out, res); encErr != nil {
					return encErr
				}
				return err
			}
			if err != nil {
				return err
			}
			_, _ = fmt.Fprintln(r.Out, styleTitle.Render("JobMate Workspace Initialized"))
			renderStatusLine(r.Out, "User", res.UserSlug, styleOK)
			renderStatusLine(r.Out, "Workspace", res.WorkspaceDir, styleDim)
			cfgStatus := "existing"
			if res.ConfigCreated {
				cfgStatus = "created starter config.toml"
			}
			renderStatusLine(r.Out, "Config", fmt.Sprintf("%s (%s)", res.ConfigFile, cfgStatus), styleDim)
			switch app.DBHealthState(res.DBState) {
			case app.DBHealthOK:
				renderStatusLine(r.Out, "Database", fmt.Sprintf("migrated (schema v%d)", res.SchemaVersion), styleOK)
			case app.DBHealthUnconfigured:
				renderStatusLine(r.Out, "Database", "unconfigured (set JOBMATE_DATABASE_URL to run migrations)", styleWarn)
			case app.DBHealthUnreachable, app.DBHealthNeedsMigration:
				renderStatusLine(r.Out, "Database", fmt.Sprintf("%s: %s", res.DBState, res.DBMessage), styleErr)
			}
			return nil
		},
	}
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
				return err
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

			_, _ = fmt.Fprintln(r.Out, styleTitle.Render("JobMate Status"))
			renderStatusLine(r.Out, "User", res.UserSlug, styleDim)
			if !res.WorkspaceExists {
				renderStatusLine(r.Out, "Workspace", fmt.Sprintf("not initialized (%s)", res.WorkspaceDir), styleWarn)
			} else {
				renderStatusLine(r.Out, "Workspace", res.WorkspaceDir, styleOK)
			}
			switch {
			case res.ConfigError != "":
				renderStatusLine(r.Out, "Config", "invalid: "+res.ConfigError, styleErr)
			case res.ConfigExists:
				renderStatusLine(r.Out, "Config", "ok", styleOK)
			default:
				renderStatusLine(r.Out, "Config", "missing", styleWarn)
			}
			switch res.DBState {
			case app.DBHealthOK:
				reg := "registered"
				if !res.UserRegistered {
					reg = "not registered yet (run jobmate init)"
				}
				renderStatusLine(r.Out, "Database", fmt.Sprintf("ok (schema v%d, user %s)", res.SchemaVersion, reg), styleOK)
			case app.DBHealthUnconfigured:
				renderStatusLine(r.Out, "Database", "unconfigured (JOBMATE_DATABASE_URL not set)", styleWarn)
			case app.DBHealthNeedsMigration:
				renderStatusLine(r.Out, "Database", "connected, migrations required (run jobmate init)", styleWarn)
			case app.DBHealthUnreachable:
				renderStatusLine(r.Out, "Database", "unreachable: "+res.DBError, styleErr)
			}
			if res.WorkspaceExists {
				renderStatusLine(r.Out, "Pending", fmt.Sprintf("%d", res.PendingCount), styleDim)
				renderStatusLine(r.Out, "Applied", fmt.Sprintf("%d", res.AppliedCount), styleDim)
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
	Out  io.Writer
	JSON bool
}

func (s StreamEventSink) Emit(ev app.Event) {
	if s.Out == nil {
		return
	}
	if s.JSON {
		_ = json.NewEncoder(s.Out).Encode(ev)
		return
	}
	_, _ = fmt.Fprintf(s.Out, "%s %s\n", styleDim.Render("["+ev.Stage+"]"), ev.Message)
}
