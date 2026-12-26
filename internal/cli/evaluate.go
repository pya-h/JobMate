package cli

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/pya-h/JobMate/internal/app"
)

func newEvaluateCmd(r *Runner) *cobra.Command {
	var limit int
	cmd := &cobra.Command{
		Use:   "evaluate",
		Short: "Score and triage discovered jobs deterministically with zero LLM tokens",
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx, cancel := context.WithTimeout(cmd.Context(), 60*time.Second)
			defer cancel()

			res, err := r.serviceForFlags().EvaluateJobs(ctx, r.Flags.UserSlug, app.EvaluateOptions{
				Limit: limit,
			})
			if err != nil {
				return fmt.Errorf("evaluate: %w", err)
			}
			if r.Flags.JSON {
				return writeJSON(r.Out, res)
			}
			if _, err := fmt.Fprintln(r.Out, styleTitle.Render("JobMate Deterministic Evaluation")); err != nil {
				return fmt.Errorf("write header: %w", err)
			}
			if err := renderStatusLine(r.Out, "Evaluated", fmt.Sprintf("%d jobs in %d ms (AI calls: %d)", res.JobsEvaluated, res.DurationMs, res.AICalls), styleOK); err != nil {
				return err
			}
			if err := renderStatusLine(r.Out, "Triage", fmt.Sprintf("eligible=%d needs_research=%d ineligible=%d", res.EligibleCount, res.NeedsResearchCnt, res.IneligibleCount), styleDim); err != nil {
				return err
			}
			if err := renderStatusLine(r.Out, "Flags", fmt.Sprintf("scam=%d agency=%d", res.ScamFlaggedCount, res.AgencyCount), styleWarn); err != nil {
				return err
			}
			return nil
		},
	}
	cmd.Flags().IntVar(&limit, "limit", 500, "maximum stored jobs to evaluate")
	return cmd
}

func newWhyCmd(r *Runner) *cobra.Command {
	return &cobra.Command{
		Use:   "why <job-id|url>",
		Short: "Explain exact scoring breakdown, eligibility status, and rejection reasons",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, cancel := context.WithTimeout(cmd.Context(), 30*time.Second)
			defer cancel()

			res, err := r.serviceForFlags().ExplainJob(ctx, r.Flags.UserSlug, args[0])
			if err != nil {
				return fmt.Errorf("why: %w", err)
			}
			if r.Flags.JSON {
				return writeJSON(r.Out, res)
			}
			ev := res.Evaluation
			if _, err := fmt.Fprintln(r.Out, styleTitle.Render(fmt.Sprintf("%s @ %s", res.Job.Title, res.Job.Company))); err != nil {
				return fmt.Errorf("write header: %w", err)
			}
			if err := renderStatusLine(r.Out, "Score", fmt.Sprintf("%.2f/100 (track=%s, lang=%s)", ev.ScoreTotal, ev.Track, res.DetectedLanguage), styleOK); err != nil {
				return err
			}
			if err := renderStatusLine(r.Out, "Eligibility", fmt.Sprintf("%s (hard_filter=%t)", ev.EligibilityStatus, ev.HardFilterPassed), styleDim); err != nil {
				return err
			}
			if len(ev.Disqualifiers) > 0 {
				if err := renderStatusLine(r.Out, "Disqualifiers", strings.Join(ev.Disqualifiers, ", "), styleErr); err != nil {
					return err
				}
			}
			if len(ev.ScamFlags) > 0 {
				if err := renderStatusLine(r.Out, "Scam Flags", strings.Join(ev.ScamFlags, ", "), styleErr); err != nil {
					return err
				}
			}
			if ev.AgencyFlag {
				if err := renderStatusLine(r.Out, "Agency", "likely staffing agency / recruiter", styleWarn); err != nil {
					return err
				}
			}
			if len(res.MatchedSkills) > 0 {
				if err := renderStatusLine(r.Out, "Matched", strings.Join(res.MatchedSkills, ", "), styleOK); err != nil {
					return err
				}
			}
			if len(res.PropagatedSkills) > 0 {
				if err := renderStatusLine(r.Out, "DAG Implied", strings.Join(res.PropagatedSkills, ", "), styleDim); err != nil {
					return err
				}
			}
			if len(res.GapFlags) > 0 {
				if err := renderStatusLine(r.Out, "Gaps", strings.Join(res.GapFlags, ", "), styleWarn); err != nil {
					return err
				}
			}
			if len(ev.EligibilityNotes) > 0 {
				if err := renderStatusLine(r.Out, "Notes", strings.Join(ev.EligibilityNotes, "; "), styleDim); err != nil {
					return err
				}
			}
			bd := ev.ScoreBreakdown
			if err := renderStatusLine(r.Out, "Breakdown", fmt.Sprintf("bm25f=%.3f dag=%.3f tz=%.3f comp=%.3f fresh=%.3f ghost=-%.3f ucb=%.3f",
				bd.BM25FText, bd.SkillDAGCoverage, bd.TimezoneFit, bd.CompensationFit, bd.FreshnessDecay, bd.GhostJobPenalty, bd.UCBExplorationBonus), styleDim); err != nil {
				return err
			}
			return nil
		},
	}
}

func newDigestCmd(r *Runner) *cobra.Command {
	var topN int
	cmd := &cobra.Command{
		Use:   "digest",
		Short: "Print top eligible candidates, deep-research shortlist, and rejection summary",
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx, cancel := context.WithTimeout(cmd.Context(), 30*time.Second)
			defer cancel()

			dig, err := r.serviceForFlags().BuildDigest(ctx, r.Flags.UserSlug, topN)
			if err != nil {
				return fmt.Errorf("digest: %w", err)
			}
			if r.Flags.JSON {
				return writeJSON(r.Out, dig)
			}
			if _, err := fmt.Fprintln(r.Out, styleTitle.Render(fmt.Sprintf("JobMate Digest (%d evaluated)", dig.TotalEvaluated))); err != nil {
				return fmt.Errorf("write header: %w", err)
			}
			if _, err := fmt.Fprintf(r.Out, "Top Eligible (%d):\n", len(dig.TopEligible)); err != nil {
				return fmt.Errorf("write eligible header: %w", err)
			}
			for _, e := range dig.TopEligible {
				var tags []string
				if len(e.ScamFlags) > 0 {
					tags = append(tags, "SCAM")
				}
				if e.Agency {
					tags = append(tags, "AGENCY")
				}
				suffix := ""
				if len(tags) > 0 {
					suffix = " [" + strings.Join(tags, ",") + "]"
				}
				if _, err := fmt.Fprintf(r.Out, "  %5.1f  %s @ %s%s  [%s]\n", e.Score, e.Title, e.Company, suffix, e.ApplyURL); err != nil {
					return fmt.Errorf("write eligible row: %w", err)
				}
			}
			if len(dig.NeedsResearch) > 0 {
				if _, err := fmt.Fprintf(r.Out, "Needs Deep Research (%d):\n", len(dig.NeedsResearch)); err != nil {
					return fmt.Errorf("write research header: %w", err)
				}
				for _, e := range dig.NeedsResearch {
					var tags []string
					if len(e.ScamFlags) > 0 {
						tags = append(tags, "SCAM")
					}
					if e.Agency {
						tags = append(tags, "AGENCY")
					}
					suffix := ""
					if len(tags) > 0 {
						suffix = " [" + strings.Join(tags, ",") + "]"
					}
					if _, err := fmt.Fprintf(r.Out, "  %5.1f  %s @ %s%s  [%s]\n", e.Score, e.Title, e.Company, suffix, e.ApplyURL); err != nil {
						return fmt.Errorf("write research row: %w", err)
					}
				}
			}
			if dig.ScamCount > 0 || dig.AgencyCount > 0 {
				if _, err := fmt.Fprintf(r.Out, "Flags: scam=%d agency=%d\n", dig.ScamCount, dig.AgencyCount); err != nil {
					return fmt.Errorf("write flags summary: %w", err)
				}
			}
			if len(dig.RejectedByReason) > 0 {
				if _, err := fmt.Fprintln(r.Out, "Rejected Summary:"); err != nil {
					return fmt.Errorf("write rejected header: %w", err)
				}
				reasons := make([]string, 0, len(dig.RejectedByReason))
				for k := range dig.RejectedByReason {
					reasons = append(reasons, k)
				}
				sort.Strings(reasons)
				for _, reason := range reasons {
					if _, err := fmt.Fprintf(r.Out, "  %4d  %s\n", dig.RejectedByReason[reason], reason); err != nil {
						return fmt.Errorf("write rejected row: %w", err)
					}
				}
			}
			return nil
		},
	}
	cmd.Flags().IntVar(&topN, "top", 10, "maximum entries per digest section")
	return cmd
}
