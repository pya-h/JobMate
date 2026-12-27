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

	return cmd
}
