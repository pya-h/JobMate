package cli

import (
	"context"
	"fmt"
	"time"

	"github.com/spf13/cobra"

	"github.com/pya-h/JobMate/internal/app"
	"github.com/pya-h/JobMate/internal/domain"
)

func newJobCmd(r *Runner) *cobra.Command {
	var offlineLinks bool
	var deterministicOnly bool
	cmd := &cobra.Command{
		Use:   "job <url>",
		Short: "Fetch a single job URL and prepare an ATS-optimized tailored bundle",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, cancel := context.WithTimeout(cmd.Context(), 2*time.Minute)
			defer cancel()

			res, err := r.serviceForFlags().ProcessJobURL(ctx, r.Flags.UserSlug, args[0], app.JobOptions{
				OfflineLinks:      offlineLinks,
				DeterministicOnly: deterministicOnly,
			})
			if err != nil {
				return fmt.Errorf("job command: %w", err)
			}
			if r.Flags.JSON {
				return writeJSON(r.Out, res)
			}
			if _, err := fmt.Fprintln(r.Out, styleTitle.Render("JobMate Single-Job Bundle Ready")); err != nil {
				return fmt.Errorf("write job header: %w", err)
			}
			if err := renderStatusLine(r.Out, "Slug", res.Slug, styleOK); err != nil {
				return err
			}
			if err := renderStatusLine(r.Out, "Role", fmt.Sprintf("%s @ %s", res.Title, res.Company), styleDim); err != nil {
				return err
			}
			if err := renderStatusLine(r.Out, "Bundle", res.BundleDir, styleDim); err != nil {
				return err
			}
			pdfStatus := "skipped (no Chromium binary)"
			pdfStyle := styleWarn
			if res.PDFRendered {
				pdfStatus = fmt.Sprintf("rendered (%d page(s), reading_order=%t, scale=%.3f)", res.PDFPages, res.PDFReadingOrder, res.ScaleUsed)
				pdfStyle = styleOK
			}
			if err := renderStatusLine(r.Out, "PDF", pdfStatus, pdfStyle); err != nil {
				return err
			}
			if err := renderStatusLine(r.Out, "ATS Score", fmt.Sprintf("%d / 100", res.ATSScore.Total), styleOK); err != nil {
				return err
			}
			qaStyle := styleOK
			if !res.QAPassed {
				qaStyle = styleErr
			}
			if err := renderStatusLine(r.Out, "QA Passed", fmt.Sprintf("%t (%d issue(s), %d humanizer fix(es))", res.QAPassed, len(res.QAIssues), res.HumanizerFixes), qaStyle); err != nil {
				return err
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&offlineLinks, "offline-links", false, "skip outbound HTTP link validation")
	cmd.Flags().BoolVar(&deterministicOnly, "deterministic", false, "disable AI refinement and use pure deterministic selection")
	return cmd
}

func newAuditCmd(r *Runner) *cobra.Command {
	var offlineLinks bool
	cmd := &cobra.Command{
		Use:   "audit <slug>",
		Short: "Audit a generated bundle for honesty, humanizer rules, PDF order, and ATS score",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, cancel := context.WithTimeout(cmd.Context(), 45*time.Second)
			defer cancel()

			res, err := r.serviceForFlags().AuditDeliverable(ctx, r.Flags.UserSlug, args[0], app.AuditOptions{
				OfflineLinks: offlineLinks,
			})
			if err != nil {
				return fmt.Errorf("audit command: %w", err)
			}
			if r.Flags.JSON {
				if encErr := writeJSON(r.Out, res); encErr != nil {
					return encErr
				}
				if !res.Passed {
					return domain.NewError(domain.ErrKindValidationFailed, "audit", "bundle audit failed", domain.ErrValidationFailed)
				}
				return nil
			}
			if _, err := fmt.Fprintln(r.Out, styleTitle.Render("JobMate Bundle Audit")); err != nil {
				return fmt.Errorf("write audit header: %w", err)
			}
			if err := renderStatusLine(r.Out, "Slug", res.Slug, styleDim); err != nil {
				return err
			}
			if err := renderStatusLine(r.Out, "Bundle", res.BundleDir, styleDim); err != nil {
				return err
			}
			if err := renderStatusLine(r.Out, "ATS Score", fmt.Sprintf("%d / 100", res.ATSScore.Total), styleOK); err != nil {
				return err
			}
			if res.PDF.PageCount > 0 {
				if err := renderStatusLine(r.Out, "PDF", fmt.Sprintf("%d page(s), reading_order=%t", res.PDF.PageCount, res.PDF.ReadingOrderOK), styleDim); err != nil {
					return err
				}
			}
			statusStyle := styleOK
			if !res.Passed {
				statusStyle = styleErr
			}
			if err := renderStatusLine(r.Out, "Passed", fmt.Sprintf("%t (%d issue(s))", res.Passed, len(res.Issues)), statusStyle); err != nil {
				return err
			}
			for _, iss := range res.Issues {
				if _, err := fmt.Fprintf(r.Out, "  - [%s] %s (%s): %s\n", iss.Code, iss.Sev, iss.Doc, iss.Message); err != nil {
					return fmt.Errorf("write audit issue: %w", err)
				}
			}
			if len(res.Provenance) > 0 {
				if _, err := fmt.Fprintf(r.Out, "Provenance (%d ref(s)):\n", len(res.Provenance)); err != nil {
					return fmt.Errorf("write provenance header: %w", err)
				}
				for _, p := range res.Provenance {
					status := "ok"
					if !p.Verified {
						status = "unverified"
					}
					loc := p.SourceFile
					if p.LineStart > 0 {
						loc = fmt.Sprintf("%s:%d-%d", p.SourceFile, p.LineStart, p.LineEnd)
					}
					if _, err := fmt.Fprintf(r.Out, "  - [%s] %s (%s): %s\n", status, p.KBRef, loc, p.Preview); err != nil {
						return fmt.Errorf("write provenance entry: %w", err)
					}
				}
			}
			if !res.Passed {
				return domain.NewError(domain.ErrKindValidationFailed, "audit", "bundle audit failed", domain.ErrValidationFailed)
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&offlineLinks, "offline-links", false, "skip outbound HTTP link validation")
	return cmd
}
