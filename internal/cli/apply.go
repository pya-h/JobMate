package cli

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/pya-h/JobMate/internal/app"
	"github.com/pya-h/JobMate/internal/domain"
)

func newRunCmd(r *Runner) *cobra.Command {
	var unattended bool
	var applyMode string
	var urls []string
	cmd := &cobra.Command{
		Use:   "run",
		Short: "Run non-blocking application batch over provided URLs or pending targets",
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx, cancel := context.WithTimeout(cmd.Context(), 3*time.Minute)
			defer cancel()

			targets := make([]app.BatchTarget, 0, len(urls))
			for _, u := range urls {
				u = strings.TrimSpace(u)
				if u == "" {
					continue
				}
				// Leave Slug and JobID empty so RunBatch adopts fetched.CanonicalID and company/title slug.
				targets = append(targets, app.BatchTarget{
					ApplyURL: u,
					QAClean:  false,
				})
			}
			var events app.EventSink
			if !r.Flags.JSON {
				events = StreamEventSink{Out: r.ErrOut, ErrOut: r.ErrOut, JSON: false}
			}
			rep, err := r.serviceForFlags().RunBatch(ctx, r.Flags.UserSlug, app.RunBatchOptions{
				Targets:    targets,
				Unattended: unattended,
				ApplyMode:  domain.ApplyMode(applyMode),
				Events:     events,
			})
			if err != nil {
				return fmt.Errorf("run command: %w", err)
			}
			if r.Flags.JSON {
				return writeJSON(r.Out, rep)
			}
			if _, err := fmt.Fprintln(r.Out, styleTitle.Render("Run Complete: "+rep.RunID)); err != nil {
				return fmt.Errorf("write run header: %w", err)
			}
			if err := renderStatusLine(r.Out, "Applied", fmt.Sprintf("%d", len(rep.AppliedSlugs)), styleOK); err != nil {
				return err
			}
			if err := renderStatusLine(r.Out, "Pending", fmt.Sprintf("%d", len(rep.PendingSlugs)), styleWarn); err != nil {
				return err
			}
			return renderStatusLine(r.Out, "Report", rep.ReportPath, styleDim)
		},
	}
	cmd.Flags().BoolVar(&unattended, "unattended", false, "skip interactive prompts and queue blockers")
	cmd.Flags().StringVar(&applyMode, "apply-mode", "", "override apply mode (prepare_only|confirm_each|full_auto)")
	cmd.Flags().StringSliceVar(&urls, "urls", nil, "comma-separated apply URLs to process")
	return cmd
}

func newApproveCmd(r *Runner) *cobra.Command {
	var decline bool
	cmd := &cobra.Command{
		Use:   "approve [slug]",
		Short: "Approve (and submit) or decline an awaiting_approval application",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, cancel := context.WithTimeout(cmd.Context(), 60*time.Second)
			defer cancel()

			slug := ""
			if len(args) == 1 {
				slug = args[0]
			}
			out, err := r.serviceForFlags().ApproveApplication(ctx, r.Flags.UserSlug, slug, !decline, nil)
			if err != nil {
				return fmt.Errorf("approve command: %w", err)
			}
			if r.Flags.JSON {
				return writeJSON(r.Out, out)
			}
			return renderStatusLine(r.Out, out.Slug, string(out.State), styleOK)
		},
	}
	cmd.Flags().BoolVar(&decline, "decline", false, "decline submission and leave in manual handoff")
	return cmd
}

func newMarkCmd(r *Runner) *cobra.Command {
	return &cobra.Command{
		Use:   "mark <slug> <state>",
		Short: "Manually transition an application state and folder",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, cancel := context.WithTimeout(cmd.Context(), 30*time.Second)
			defer cancel()

			rec, err := r.serviceForFlags().MarkApplicationState(ctx, r.Flags.UserSlug, args[0], domain.ApplicationState(args[1]))
			if err != nil {
				return fmt.Errorf("mark command: %w", err)
			}
			if r.Flags.JSON {
				return writeJSON(r.Out, rec)
			}
			return renderStatusLine(r.Out, rec.Slug, string(rec.State), styleOK)
		},
	}
}

func newArchiveCmd(r *Runner) *cobra.Command {
	return &cobra.Command{
		Use:   "archive <slug>",
		Short: "Move an application bundle atomically to output/archive/<slug>/",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, cancel := context.WithTimeout(cmd.Context(), 30*time.Second)
			defer cancel()

			rec, err := r.serviceForFlags().MarkApplicationState(ctx, r.Flags.UserSlug, args[0], domain.StateArchived)
			if err != nil {
				return fmt.Errorf("archive command: %w", err)
			}
			if r.Flags.JSON {
				return writeJSON(r.Out, rec)
			}
			return renderStatusLine(r.Out, rec.Slug, string(rec.State), styleDim)
		},
	}
}

func newReportCmd(r *Runner) *cobra.Command {
	var last bool
	cmd := &cobra.Command{
		Use:   "report",
		Short: "Display the latest run report summary (or all reports with --last=false)",
		RunE: func(_ *cobra.Command, _ []string) error {
			if !last {
				reps, err := r.serviceForFlags().ListReports(r.Flags.UserSlug)
				if err != nil {
					return fmt.Errorf("report command: %w", err)
				}
				if r.Flags.JSON {
					return writeJSON(r.Out, reps)
				}
				if _, err := fmt.Fprintln(r.Out, styleTitle.Render(fmt.Sprintf("Run Reports (%d)", len(reps)))); err != nil {
					return fmt.Errorf("write reports header: %w", err)
				}
				for _, rep := range reps {
					if err := renderStatusLine(r.Out, rep.RunID, fmt.Sprintf("applied=%d pending=%d rejected=%d", len(rep.AppliedSlugs), len(rep.PendingSlugs), rep.RejectedCount), styleDim); err != nil {
						return err
					}
				}
				return nil
			}
			rep, err := r.serviceForFlags().GetLastReport(r.Flags.UserSlug)
			if err != nil {
				return fmt.Errorf("report command: %w", err)
			}
			if r.Flags.JSON {
				return writeJSON(r.Out, rep)
			}
			if _, err := fmt.Fprintln(r.Out, styleTitle.Render("Run Report: "+rep.RunID)); err != nil {
				return fmt.Errorf("write report header: %w", err)
			}
			if err := renderStatusLine(r.Out, "Applied", fmt.Sprintf("%d", len(rep.AppliedSlugs)), styleOK); err != nil {
				return err
			}
			if err := renderStatusLine(r.Out, "Pending", fmt.Sprintf("%d", len(rep.PendingSlugs)), styleWarn); err != nil {
				return err
			}
			if err := renderStatusLine(r.Out, "Rejected", fmt.Sprintf("%d", rep.RejectedCount), styleDim); err != nil {
				return err
			}
			if err := renderStatusLine(r.Out, "AI Calls", fmt.Sprintf("%d (cloud=%d local=%d)", rep.AICallsCount, rep.CloudTokensUsed, rep.LocalTokensUsed), styleDim); err != nil {
				return err
			}
			return renderStatusLine(r.Out, "File", rep.ReportPath, styleDim)
		},
	}
	cmd.Flags().BoolVar(&last, "last", true, "show the most recent run report")
	return cmd
}

func newPrepCmd(r *Runner) *cobra.Command {
	return &cobra.Command{
		Use:   "prep <slug>",
		Short: "Generate a self-contained offline practice tutorial and study guide",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, cancel := context.WithTimeout(cmd.Context(), 30*time.Second)
			defer cancel()

			res, err := r.serviceForFlags().GeneratePrep(ctx, r.Flags.UserSlug, args[0])
			if err != nil {
				return fmt.Errorf("prep command: %w", err)
			}
			if r.Flags.JSON {
				return writeJSON(r.Out, res)
			}
			if err := renderStatusLine(r.Out, "Prep App", res.AppHTML, styleOK); err != nil {
				return err
			}
			if err := renderStatusLine(r.Out, "Study Guide", res.StudyGuide, styleDim); err != nil {
				return err
			}
			return renderStatusLine(r.Out, "Questions", fmt.Sprintf("%d", res.Questions), styleDim)
		},
	}
}
