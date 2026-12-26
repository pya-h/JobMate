package cli

import (
	"context"
	"fmt"
	"time"

	"github.com/spf13/cobra"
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
			if r.Flags.JSON {
				return writeJSON(r.Out, statuses)
			}
			for _, st := range statuses {
				if st.OK {
					if err := renderStatusLine(r.Out, st.Provider, fmt.Sprintf("ok (%d models, %d ms)", st.ModelCount, st.LatencyMs), styleOK); err != nil {
						return err
					}
				} else {
					if err := renderStatusLine(r.Out, st.Provider, fmt.Sprintf("fail (%s: %s)", st.ErrorKind, st.ErrorDetail), styleErr); err != nil {
						return err
					}
				}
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
			if r.Flags.JSON {
				return writeJSON(r.Out, results)
			}
			for _, res := range results {
				val := fmt.Sprintf("%d/%d (%.0f%%, %d ms)", res.Passed, res.Total, res.Score*100, res.LatencyMs)
				style := styleOK
				if res.Error != "" || res.Passed < res.Total {
					style = styleWarn
				}
				if err := renderStatusLine(r.Out, res.Provider, val, style); err != nil {
					return err
				}
			}
			return nil
		},
	})

	return cmd
}
