package cli

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/pya-h/JobMate/internal/app"
)

func newResearchCmd(r *Runner) *cobra.Command {
	var force bool
	var ambiguous bool
	cmd := &cobra.Command{
		Use:   "research <company>",
		Short: "Run Search-Router OSINT and build a per-fact-TTL CompanyIntelBrief",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, cancel := context.WithTimeout(cmd.Context(), 60*time.Second)
			defer cancel()

			res, err := r.serviceForFlags().ResearchCompany(ctx, r.Flags.UserSlug, args[0], app.ResearchOptions{
				ForceRefresh:  force,
				AmbiguousElig: ambiguous,
			})
			if err != nil {
				return fmt.Errorf("research command: %w", err)
			}
			if r.Flags.JSON {
				return writeJSON(r.Out, res)
			}
			if _, err := fmt.Fprintln(r.Out, styleTitle.Render("Company Intelligence Brief: "+args[0])); err != nil {
				return fmt.Errorf("write research header: %w", err)
			}
			if err := renderStatusLine(r.Out, "Slug", res.Brief.CompanySlug, styleDim); err != nil {
				return err
			}
			if err := renderStatusLine(r.Out, "Hiring model", string(res.Brief.HiringModelEvidence), styleOK); err != nil {
				return err
			}
			if res.Brief.LegalJurisdiction != "" {
				if err := renderStatusLine(r.Out, "Jurisdiction", res.Brief.LegalJurisdiction, styleDim); err != nil {
					return err
				}
			}
			if len(res.Brief.EORPartnersSeen) > 0 {
				if err := renderStatusLine(r.Out, "EOR seen", strings.Join(res.Brief.EORPartnersSeen, ", "), styleOK); err != nil {
					return err
				}
			}
			if res.Brief.AssessmentDetected {
				if err := renderStatusLine(r.Out, "Assessments", strings.Join(res.Brief.AssessmentHints, ", "), styleWarn); err != nil {
					return err
				}
			}
			if res.SearchBackend != "" {
				if err := renderStatusLine(r.Out, "Search backend", res.SearchBackend, styleDim); err != nil {
					return err
				}
			}
			return renderStatusLine(r.Out, "AI calls", fmt.Sprintf("%d", res.AICalls), styleDim)
		},
	}
	cmd.Flags().BoolVar(&force, "force", false, "bypass cached brief TTL")
	cmd.Flags().BoolVar(&ambiguous, "ambiguous", false, "enable Council Mode synthesis when configured")
	return cmd
}

func newFormCmd(r *Runner) *cobra.Command {
	var force bool
	var canaryOnly bool
	var jobID string
	cmd := &cobra.Command{
		Use:   "form <apply-url>",
		Short: "Capture an ATS apply form, run country canary, gate checks, and smart answers",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, cancel := context.WithTimeout(cmd.Context(), 45*time.Second)
			defer cancel()

			res, err := r.serviceForFlags().InspectForm(ctx, r.Flags.UserSlug, args[0], app.FormInspectOptions{
				JobID:        jobID,
				ForceRefresh: force,
				CanaryOnly:   canaryOnly,
			})
			if err != nil {
				return fmt.Errorf("form command: %w", err)
			}
			if r.Flags.JSON {
				return writeJSON(r.Out, res)
			}
			if _, err := fmt.Fprintln(r.Out, styleTitle.Render("Form Capture & Pre-Apply Canary")); err != nil {
				return fmt.Errorf("write form header: %w", err)
			}
			if err := renderStatusLine(r.Out, "Layer", string(res.Capture.Schema.CaptureLayer), styleOK); err != nil {
				return err
			}
			if err := renderStatusLine(r.Out, "Capturability", string(res.Capture.Schema.Capturability), styleDim); err != nil {
				return err
			}
			if err := renderStatusLine(r.Out, "Cache hit", fmt.Sprintf("%t", res.CacheHit), styleDim); err != nil {
				return err
			}
			if err := renderStatusLine(r.Out, "Fields", fmt.Sprintf("%d", len(res.Capture.Schema.Fields)), styleDim); err != nil {
				return err
			}
			if res.CanaryPassed != nil {
				st := styleOK
				label := "present"
				if !*res.CanaryPassed {
					st = styleErr
					label = "MISSING (COUNTRY_DROPDOWN_EXCLUDED)"
				}
				if err := renderStatusLine(r.Out, "Country canary", label, st); err != nil {
					return err
				}
			}
			if res.Capture.PrimaryBlocker != "" {
				if err := renderStatusLine(r.Out, "Blocker", fmt.Sprintf("%s (%s)", res.Capture.PrimaryBlocker, res.Capture.PrimaryBlockerNotes), styleWarn); err != nil {
					return err
				}
			}
			if len(res.SmartMatches) > 0 {
				if err := renderStatusLine(r.Out, "Smart matches", fmt.Sprintf("%d", len(res.SmartMatches)), styleOK); err != nil {
					return err
				}
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&force, "force", false, "bypass cached form capture")
	cmd.Flags().BoolVar(&canaryOnly, "canary-only", false, "check country dropdown and gates only")
	cmd.Flags().StringVar(&jobID, "job-id", "", "optional canonical job ID used as cache key")
	return cmd
}
