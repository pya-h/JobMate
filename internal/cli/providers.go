package cli

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/pya-h/JobMate/internal/app"
)

func newProvidersCmd(r *Runner) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "providers",
		Short: "List, health-check, and benchmark configured AI providers",
	}

	cmd.AddCommand(&cobra.Command{
		Use:   "list",
		Short: "List active and disabled AI providers with privacy/key reasons",
		RunE: func(_ *cobra.Command, _ []string) error {
			info, warnings, err := r.serviceForFlags().ListProviders(r.Flags.UserSlug)
			if err != nil {
				return fmt.Errorf("providers list: %w", err)
			}
			if r.Flags.JSON {
				return writeJSON(r.Out, map[string]any{"providers": info, "warnings": warnings})
			}
			if _, err := fmt.Fprintln(r.Out, styleTitle.Render("AI Providers")); err != nil {
				return fmt.Errorf("write providers header: %w", err)
			}
			for _, p := range info {
				state := "active"
				style := styleOK
				if !p.Active {
					state = "inactive (" + p.SkippedReason + ")"
					style = styleDim
				} else if p.Local && p.Reachable != nil && !*p.Reachable {
					state = "offline (local server not running)"
					style = styleWarn
				}
				if err := renderStatusLine(r.Out, p.Name, state, style); err != nil {
					return err
				}
			}
			for _, w := range warnings {
				if err := renderStatusLine(r.Out, "Warning", w, styleWarn); err != nil {
					return err
				}
			}
			return nil
		},
	})

	cmd.AddCommand(&cobra.Command{
		Use:   "test",
		Short: "Run health checks against active AI providers",
		RunE: func(cmd *cobra.Command, _ []string) error {
			cctx, cancel := context.WithTimeout(cmd.Context(), 30*time.Second)
			defer cancel()

			statuses, err := r.serviceForFlags().TestProviders(cctx, r.Flags.UserSlug)
			if err != nil {
				return fmt.Errorf("providers test: %w", err)
			}
			failed := 0
			if r.Flags.JSON {
				if err := writeJSON(r.Out, statuses); err != nil {
					return err
				}
				for _, st := range statuses {
					if !st.OK {
						failed++
					}
				}
			} else {
				for _, st := range statuses {
					if st.OK {
						if err := renderStatusLine(r.Out, st.Provider, fmt.Sprintf("ok (%d models, %d ms)", st.ModelCount, st.LatencyMs), styleOK); err != nil {
							return err
						}
					} else {
						failed++
						if err := renderStatusLine(r.Out, st.Provider, fmt.Sprintf("fail (%s: %s)", st.ErrorKind, st.ErrorDetail), styleErr); err != nil {
							return err
						}
					}
				}
			}
			if failed > 0 {
				return fmt.Errorf("providers test: %d provider(s) failed health check", failed)
			}
			return nil
		},
	})

	cmd.AddCommand(&cobra.Command{
		Use:   "bench",
		Short: "Run the synthetic golden micro-suite against active AI providers",
		RunE: func(cmd *cobra.Command, _ []string) error {
			cctx, cancel := context.WithTimeout(cmd.Context(), 2*time.Minute)
			defer cancel()

			results, err := r.serviceForFlags().BenchProviders(cctx, r.Flags.UserSlug)
			if err != nil {
				return fmt.Errorf("providers bench: %w", err)
			}
			failed := 0
			if r.Flags.JSON {
				if err := writeJSON(r.Out, results); err != nil {
					return err
				}
				for _, res := range results {
					if res.Error != "" || res.Passed < res.Total {
						failed++
					}
				}
			} else {
				for _, res := range results {
					val := fmt.Sprintf("%d/%d (%.0f%%, %d ms)", res.Passed, res.Total, res.Score*100, res.LatencyMs)
					style := styleOK
					if res.Error != "" || res.Passed < res.Total {
						style = styleWarn
						failed++
					}
					if err := renderStatusLine(r.Out, res.Provider, val, style); err != nil {
						return err
					}
				}
			}
			if failed > 0 {
				return fmt.Errorf("providers bench: %d provider(s) failed or scored below 100%%", failed)
			}
			return nil
		},
	})

	var modelProvider string
	var modelScope string
	modelsCmd := &cobra.Command{
		Use:   "models [provider]",
		Short: "List live and configured chat models for active AI providers",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			filter := modelProvider
			if len(args) == 1 {
				filter = args[0]
			}
			cctx, cancel := context.WithTimeout(cmd.Context(), 30*time.Second)
			defer cancel()

			views, err := r.serviceForFlags().ListProviderModels(cctx, r.Flags.UserSlug, filter, modelScope)
			if err != nil {
				return fmt.Errorf("providers models: %w", err)
			}
			if r.Flags.JSON {
				return writeJSON(r.Out, map[string]any{"providers": views, "model_scope": modelScope})
			}
			for _, v := range views {
				header := fmt.Sprintf("%s (%d models)", v.Provider, len(v.Models))
				if v.Error != "" {
					header += " — error: " + v.Error
				}
				if _, err := fmt.Fprintln(r.Out, styleTitle.Render(header)); err != nil {
					return fmt.Errorf("write provider header: %w", err)
				}
				for _, m := range v.Models {
					tag := "paid"
					if m.IsFree {
						tag = "free"
					}
					if _, err := fmt.Fprintf(r.Out, "  %s:%s [%s]\n", v.Provider, m.ID, tag); err != nil {
						return fmt.Errorf("write model row: %w", err)
					}
				}
			}
			return nil
		},
	}
	modelsCmd.Flags().StringVar(&modelProvider, "provider", "", "filter to a single provider name")
	modelsCmd.Flags().StringVar(&modelScope, "scope", "", "filter models by scope (free|all; defaults to workspace setting)")
	cmd.AddCommand(modelsCmd)

	var keepCheapTrivial bool
	var selectScope string
	var selectExec string
	var selectBatchSize int
	selectCmd := &cobra.Command{
		Use:     "select [auto|offline|provider:model|model]",
		Aliases: []string{"use"},
		Short:   "Select AI routing mode, free/all scope, single/batch execution, or pin a model",
		Args:    cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			opts := app.SelectAIOptions{}
			if len(args) == 1 {
				spec := strings.TrimSpace(args[0])
				var mode, pinned string
				switch strings.ToLower(spec) {
				case "auto":
					mode = "auto"
					opts.Mode = &mode
					opts.PinnedModel = &pinned
				case "offline", "offline_local_only", "local":
					mode = "offline_local_only"
					opts.Mode = &mode
					opts.PinnedModel = &pinned
				default:
					mode = "pinned"
					pinned = spec
					opts.Mode = &mode
					opts.PinnedModel = &pinned
					if !cmd.Flags().Changed("keep-cheap-trivial") {
						fc := keepCheapTrivial
						opts.ForceCheapForTrivial = &fc
					}
				}
			}
			if cmd.Flags().Changed("keep-cheap-trivial") {
				fc := keepCheapTrivial
				opts.ForceCheapForTrivial = &fc
			}
			if cmd.Flags().Changed("scope") {
				sc := selectScope
				opts.ModelScope = &sc
			}
			if cmd.Flags().Changed("exec") {
				ex := selectExec
				opts.ExecutionMode = &ex
			}
			if cmd.Flags().Changed("batch-size") {
				bs := selectBatchSize
				opts.BatchSize = &bs
			}
			if opts.Mode == nil && opts.PinnedModel == nil && opts.ForceCheapForTrivial == nil && opts.ModelScope == nil && opts.ExecutionMode == nil && opts.BatchSize == nil {
				return fmt.Errorf("providers select: provide a mode/model argument or at least one flag (--scope, --exec, --batch-size, --keep-cheap-trivial)")
			}
			cctx, cancel := context.WithTimeout(cmd.Context(), 15*time.Second)
			defer cancel()
			view, err := r.serviceForFlags().SelectAIOptions(cctx, r.Flags.UserSlug, opts)
			if err != nil {
				return fmt.Errorf("providers select: %w", err)
			}
			if r.Flags.JSON {
				return writeJSON(r.Out, view)
			}
			label := fmt.Sprintf("%s (scope=%s, exec=%s, batch=%d)", view.AIMode, view.ModelScope, view.ExecutionMode, view.BatchSize)
			if view.PinnedModel != "" {
				label += " -> " + view.PinnedModel
			}
			return renderStatusLine(r.Out, "AI Selection", label, styleOK)
		},
	}
	selectCmd.Flags().BoolVar(&keepCheapTrivial, "keep-cheap-trivial", false, "keep routing trivial nano tasks to cheap free models when pinned")
	selectCmd.Flags().StringVar(&selectScope, "scope", "", "model scope: free or all")
	selectCmd.Flags().StringVar(&selectExec, "exec", "", "execution mode: single or batch")
	selectCmd.Flags().IntVar(&selectBatchSize, "batch-size", 0, "number of models to query in batch mode (2-5)")
	cmd.AddCommand(selectCmd)

	cmd.AddCommand(&cobra.Command{
		Use:   "enable <provider>",
		Short: "Enable a built-in AI provider in workspace config.toml",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			cctx, cancel := context.WithTimeout(cmd.Context(), 15*time.Second)
			defer cancel()
			infos, err := r.serviceForFlags().SetProviderEnabled(cctx, r.Flags.UserSlug, args[0], true)
			if err != nil {
				return fmt.Errorf("providers enable: %w", err)
			}
			if r.Flags.JSON {
				return writeJSON(r.Out, map[string]any{"providers": infos})
			}
			return renderStatusLine(r.Out, args[0], "enabled", styleOK)
		},
	})

	cmd.AddCommand(&cobra.Command{
		Use:   "disable <provider>",
		Short: "Disable a built-in AI provider in workspace config.toml",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			cctx, cancel := context.WithTimeout(cmd.Context(), 15*time.Second)
			defer cancel()
			infos, err := r.serviceForFlags().SetProviderEnabled(cctx, r.Flags.UserSlug, args[0], false)
			if err != nil {
				return fmt.Errorf("providers disable: %w", err)
			}
			if r.Flags.JSON {
				return writeJSON(r.Out, map[string]any{"providers": infos})
			}
			return renderStatusLine(r.Out, args[0], "disabled", styleDim)
		},
	})

	cmd.AddCommand(&cobra.Command{
		Use:   "reset-quota [provider]",
		Short: "Clear persisted AI provider cooldowns and disable flags (all if omitted)",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			cctx, cancel := context.WithTimeout(cmd.Context(), 15*time.Second)
			defer cancel()
			prov := ""
			if len(args) == 1 {
				prov = args[0]
			}
			if err := r.serviceForFlags().ResetProviderQuota(cctx, r.Flags.UserSlug, prov); err != nil {
				return fmt.Errorf("providers reset-quota: %w", err)
			}
			label := prov
			if label == "" {
				label = "all providers"
			}
			if r.Flags.JSON {
				return writeJSON(r.Out, map[string]any{"reset": true, "provider": prov})
			}
			return renderStatusLine(r.Out, label, "quotas reset", styleOK)
		},
	})

	return cmd
}
