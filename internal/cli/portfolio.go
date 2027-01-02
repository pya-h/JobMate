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

func newAddFactCmd(r *Runner) *cobra.Command {
	var unconfirmed bool
	cmd := &cobra.Command{
		Use:   "add-fact <text>",
		Short: "Classify and route a free-form fact, preference, Q&A, project, or problem into your KB",
		Args:  cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, cancel := context.WithTimeout(cmd.Context(), 30*time.Second)
			defer cancel()
			text := strings.Join(args, " ")
			sum, err := r.serviceForFlags().AddFact(ctx, r.Flags.UserSlug, text, !unconfirmed)
			if err != nil {
				return fmt.Errorf("add-fact command: %w", err)
			}
			if r.Flags.JSON {
				return writeJSON(r.Out, sum)
			}
			if err := renderStatusLine(r.Out, "Category", string(sum.Result.Category), styleOK); err != nil {
				return err
			}
			if err := renderStatusLine(r.Out, "Target", "kb/"+sum.Result.TargetFile, styleDim); err != nil {
				return err
			}
			return renderStatusLine(r.Out, "Synced", fmt.Sprintf("kb=%v db=%v (%dms)", sum.KBSynced, sum.DBSynced, sum.DurationMs), styleDim)
		},
	}
	cmd.Flags().BoolVar(&unconfirmed, "unconfirmed", false, "mark entry as unconfirmed / auto-mined")
	return cmd
}

func newProjectsCmd(r *Runner) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "projects",
		Short: "Manage proud projects (auto-mining and CRUD)",
	}
	cmd.AddCommand(newProjectsListCmd(r))
	cmd.AddCommand(newProjectsAddCmd(r))
	cmd.AddCommand(newProjectsMineCmd(r))
	cmd.AddCommand(newProjectsEditCmd(r))
	cmd.AddCommand(newProjectsRemoveCmd(r))
	return cmd
}

func newProjectsListCmd(r *Runner) *cobra.Command {
	return &cobra.Command{
		Use:   "list",
		Short: "List proud projects",
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx, cancel := context.WithTimeout(cmd.Context(), 20*time.Second)
			defer cancel()
			items, err := r.serviceForFlags().ListProudProjects(ctx, r.Flags.UserSlug)
			if err != nil {
				return fmt.Errorf("projects list: %w", err)
			}
			if r.Flags.JSON {
				return writeJSON(r.Out, items)
			}
			if len(items) == 0 {
				return renderStatusLine(r.Out, "Projects", "none yet (use projects add or projects mine)", styleDim)
			}
			for _, p := range items {
				tag := string(p.Status)
				if _, err := fmt.Fprintf(r.Out, "%s  %s [%s]\n", styleOK.Render(p.ID), p.Title, tag); err != nil {
					return fmt.Errorf("write project line: %w", err)
				}
				if p.RepoURL != "" {
					if _, err := fmt.Fprintf(r.Out, "    %s\n", styleDim.Render(p.RepoURL)); err != nil {
						return fmt.Errorf("write project repo: %w", err)
					}
				}
			}
			return nil
		},
	}
}

func newProjectsAddCmd(r *Runner) *cobra.Command {
	var title, repo, live, summary, stack, arch, impact string
	cmd := &cobra.Command{
		Use:   "add",
		Short: "Add a proud project",
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx, cancel := context.WithTimeout(cmd.Context(), 20*time.Second)
			defer cancel()
			saved, err := r.serviceForFlags().AddProudProject(ctx, r.Flags.UserSlug, domain.ProudProject{
				Title:                  title,
				RepoURL:                repo,
				LiveURL:                live,
				Summary:                summary,
				Stack:                  splitTrimCSV(stack),
				ArchitectureHighlights: splitTrimCSV(arch),
				ImpactMetrics:          splitTrimCSV(impact),
				Status:                 domain.ItemConfirmed,
			})
			if err != nil {
				return fmt.Errorf("projects add: %w", err)
			}
			if r.Flags.JSON {
				return writeJSON(r.Out, saved)
			}
			return renderStatusLine(r.Out, "Added", fmt.Sprintf("%s (%s)", saved.Title, saved.ID), styleOK)
		},
	}
	cmd.Flags().StringVar(&title, "title", "", "project title")
	cmd.Flags().StringVar(&repo, "repo", "", "repository URL")
	cmd.Flags().StringVar(&live, "live", "", "live URL")
	cmd.Flags().StringVar(&summary, "summary", "", "project summary")
	cmd.Flags().StringVar(&stack, "stack", "", "comma-separated technologies")
	cmd.Flags().StringVar(&arch, "architecture", "", "comma-separated architecture highlights")
	cmd.Flags().StringVar(&impact, "impact", "", "comma-separated verified metrics")
	return cmd
}

func newProjectsMineCmd(r *Runner) *cobra.Command {
	return &cobra.Command{
		Use:   "mine",
		Short: "Mine proud projects from linked GitHub/GitLab repos and KB projects",
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx, cancel := context.WithTimeout(cmd.Context(), 5*time.Minute)
			defer cancel()
			sum, err := r.serviceForFlags().MinePortfolio(ctx, r.Flags.UserSlug, true, false)
			if err != nil {
				return fmt.Errorf("projects mine: %w", err)
			}
			if r.Flags.JSON {
				return writeJSON(r.Out, sum)
			}
			if err := renderStatusLine(r.Out, "Mined", fmt.Sprintf("%d projects (removed=%d, repos checked=%d, 304=%d, warnings=%d)", sum.ProjectsAdded, sum.ProjectsRemoved, sum.ReposChecked, sum.ReposNotModified, len(sum.Warnings)), styleOK); err != nil {
				return err
			}
			for _, w := range sum.Warnings {
				if err := renderStatusLine(r.Out, "Warning", w, styleWarn); err != nil {
					return err
				}
			}
			return nil
		},
	}
}

func newProjectsEditCmd(r *Runner) *cobra.Command {
	var title, repo, live, summary, stack, arch, impact, status string
	cmd := &cobra.Command{
		Use:   "edit <id|title>",
		Short: "Edit a proud project",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, cancel := context.WithTimeout(cmd.Context(), 20*time.Second)
			defer cancel()
			var patch app.ProjectPatch
			if cmd.Flags().Changed("title") {
				patch.Title = &title
			}
			if cmd.Flags().Changed("repo") {
				patch.RepoURL = &repo
			}
			if cmd.Flags().Changed("live") {
				patch.LiveURL = &live
			}
			if cmd.Flags().Changed("summary") {
				patch.Summary = &summary
			}
			if cmd.Flags().Changed("stack") {
				patch.Stack = splitTrimCSV(stack)
			}
			if cmd.Flags().Changed("architecture") {
				patch.Architecture = splitTrimCSV(arch)
			}
			if cmd.Flags().Changed("impact") {
				patch.Impact = splitTrimCSV(impact)
			}
			if cmd.Flags().Changed("status") {
				st := domain.ItemStatus(strings.ToLower(strings.TrimSpace(status)))
				switch st {
				case domain.ItemConfirmed, domain.ItemAutoMined, domain.ItemArchived:
					patch.Status = &st
				default:
					return domain.NewError(domain.ErrKindValidationFailed, "cli.projects.edit", fmt.Sprintf("invalid status %q (expected confirmed|auto_mined|archived)", status), domain.ErrValidationFailed)
				}
			}
			updated, err := r.serviceForFlags().EditProudProject(ctx, r.Flags.UserSlug, args[0], patch)
			if err != nil {
				return fmt.Errorf("projects edit: %w", err)
			}
			if r.Flags.JSON {
				return writeJSON(r.Out, updated)
			}
			return renderStatusLine(r.Out, "Updated", fmt.Sprintf("%s (%s)", updated.Title, updated.ID), styleOK)
		},
	}
	cmd.Flags().StringVar(&title, "title", "", "new title")
	cmd.Flags().StringVar(&repo, "repo", "", "new repo URL")
	cmd.Flags().StringVar(&live, "live", "", "new live URL")
	cmd.Flags().StringVar(&summary, "summary", "", "new summary")
	cmd.Flags().StringVar(&stack, "stack", "", "comma-separated stack")
	cmd.Flags().StringVar(&arch, "architecture", "", "comma-separated architecture highlights")
	cmd.Flags().StringVar(&impact, "impact", "", "comma-separated impact metrics")
	cmd.Flags().StringVar(&status, "status", "", "status: confirmed, auto_mined, or archived")
	return cmd
}

func newProjectsRemoveCmd(r *Runner) *cobra.Command {
	return &cobra.Command{
		Use:   "remove <id|title>",
		Short: "Remove a proud project",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, cancel := context.WithTimeout(cmd.Context(), 20*time.Second)
			defer cancel()
			removed, err := r.serviceForFlags().RemoveProudProject(ctx, r.Flags.UserSlug, args[0])
			if err != nil {
				return fmt.Errorf("projects remove: %w", err)
			}
			if r.Flags.JSON {
				return writeJSON(r.Out, removed)
			}
			return renderStatusLine(r.Out, "Removed", fmt.Sprintf("%s (%s)", removed.Title, removed.ID), styleOK)
		},
	}
}

func newProblemsCmd(r *Runner) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "problems",
		Short: "Manage complex solved problems (commit mining and CRUD)",
	}
	cmd.AddCommand(newProblemsListCmd(r))
	cmd.AddCommand(newProblemsAddCmd(r))
	cmd.AddCommand(newProblemsMineCmd(r))
	cmd.AddCommand(newProblemsEditCmd(r))
	cmd.AddCommand(newProblemsRemoveCmd(r))
	return cmd
}

func newProblemsListCmd(r *Runner) *cobra.Command {
	return &cobra.Command{
		Use:   "list",
		Short: "List complex solved problems",
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx, cancel := context.WithTimeout(cmd.Context(), 20*time.Second)
			defer cancel()
			items, err := r.serviceForFlags().ListSolvedProblems(ctx, r.Flags.UserSlug)
			if err != nil {
				return fmt.Errorf("problems list: %w", err)
			}
			if r.Flags.JSON {
				return writeJSON(r.Out, items)
			}
			if len(items) == 0 {
				return renderStatusLine(r.Out, "Problems", "none yet (use problems add or problems mine)", styleDim)
			}
			for _, p := range items {
				if _, err := fmt.Fprintf(r.Out, "%s  %s [%s]\n", styleOK.Render(p.ID), p.Title, p.Status); err != nil {
					return fmt.Errorf("write problem line: %w", err)
				}
				seenRefs := make(map[string]struct{}, len(p.Provenance.SourceRefs)+1)
				refs := append([]string(nil), p.Provenance.SourceRefs...)
				if p.CommitURL != "" {
					refs = append([]string{p.CommitURL}, refs...)
				}
				for _, ref := range refs {
					if _, seen := seenRefs[ref]; seen {
						continue
					}
					seenRefs[ref] = struct{}{}
					if _, err := fmt.Fprintf(r.Out, "    %s\n", styleDim.Render(ref)); err != nil {
						return fmt.Errorf("write problem url: %w", err)
					}
				}
			}
			return nil
		},
	}
}

func newProblemsAddCmd(r *Runner) *cobra.Command {
	var title, project, commit, commitURL, symptom, rootCause, solution, impact, tags string
	cmd := &cobra.Command{
		Use:   "add",
		Short: "Add a complex solved problem",
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx, cancel := context.WithTimeout(cmd.Context(), 20*time.Second)
			defer cancel()
			saved, err := r.serviceForFlags().AddSolvedProblem(ctx, r.Flags.UserSlug, domain.SolvedProblem{
				Title:                title,
				ProjectRef:           project,
				CommitSHA:            commit,
				CommitURL:            commitURL,
				Symptom:              symptom,
				RootCause:            rootCause,
				SolutionAndTradeoffs: solution,
				Impact:               impact,
				Tags:                 splitTrimCSV(tags),
				Status:               domain.ItemConfirmed,
			})
			if err != nil {
				return fmt.Errorf("problems add: %w", err)
			}
			if r.Flags.JSON {
				return writeJSON(r.Out, saved)
			}
			return renderStatusLine(r.Out, "Added", fmt.Sprintf("%s (%s)", saved.Title, saved.ID), styleOK)
		},
	}
	cmd.Flags().StringVar(&title, "title", "", "problem title")
	cmd.Flags().StringVar(&project, "project", "", "project reference")
	cmd.Flags().StringVar(&commit, "commit", "", "commit SHA")
	cmd.Flags().StringVar(&commitURL, "commit-url", "", "commit URL")
	cmd.Flags().StringVar(&symptom, "symptom", "", "observed symptom")
	cmd.Flags().StringVar(&rootCause, "root-cause", "", "root cause")
	cmd.Flags().StringVar(&solution, "solution", "", "solution and tradeoffs")
	cmd.Flags().StringVar(&impact, "impact", "", "measured impact")
	cmd.Flags().StringVar(&tags, "tags", "", "comma-separated tags")
	return cmd
}

func newProblemsMineCmd(r *Runner) *cobra.Command {
	return &cobra.Command{
		Use:   "mine",
		Short: "Mine complex solved problems from commit history of linked repos",
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx, cancel := context.WithTimeout(cmd.Context(), 5*time.Minute)
			defer cancel()
			sum, err := r.serviceForFlags().MinePortfolio(ctx, r.Flags.UserSlug, false, true)
			if err != nil {
				return fmt.Errorf("problems mine: %w", err)
			}
			if r.Flags.JSON {
				return writeJSON(r.Out, sum)
			}
			if err := renderStatusLine(r.Out, "Mined", fmt.Sprintf("%d problems (commits scanned=%d, skipped=%d, unchanged repos=%d, warnings=%d)", sum.ProblemsAdded, sum.CommitsScanned, sum.CommitsSkipped, sum.CommitsUnchanged, len(sum.Warnings)), styleOK); err != nil {
				return err
			}
			for _, w := range sum.Warnings {
				if err := renderStatusLine(r.Out, "Warning", w, styleWarn); err != nil {
					return err
				}
			}
			return nil
		},
	}
}

func newProblemsEditCmd(r *Runner) *cobra.Command {
	var title, project, commit, commitURL, symptom, rootCause, solution, impact, tags, status string
	cmd := &cobra.Command{
		Use:   "edit <id|title>",
		Short: "Edit a complex solved problem",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, cancel := context.WithTimeout(cmd.Context(), 20*time.Second)
			defer cancel()
			var patch app.ProblemPatch
			if cmd.Flags().Changed("title") {
				patch.Title = &title
			}
			if cmd.Flags().Changed("project") {
				patch.ProjectRef = &project
			}
			if cmd.Flags().Changed("commit") {
				patch.CommitSHA = &commit
			}
			if cmd.Flags().Changed("commit-url") {
				patch.CommitURL = &commitURL
			}
			if cmd.Flags().Changed("symptom") {
				patch.Symptom = &symptom
			}
			if cmd.Flags().Changed("root-cause") {
				patch.RootCause = &rootCause
			}
			if cmd.Flags().Changed("solution") {
				patch.SolutionAndTradeoffs = &solution
			}
			if cmd.Flags().Changed("impact") {
				patch.Impact = &impact
			}
			if cmd.Flags().Changed("tags") {
				patch.Tags = splitTrimCSV(tags)
			}
			if cmd.Flags().Changed("status") {
				st := domain.ItemStatus(strings.ToLower(strings.TrimSpace(status)))
				switch st {
				case domain.ItemConfirmed, domain.ItemAutoMined, domain.ItemArchived:
					patch.Status = &st
				default:
					return domain.NewError(domain.ErrKindValidationFailed, "cli.problems.edit", fmt.Sprintf("invalid status %q (expected confirmed|auto_mined|archived)", status), domain.ErrValidationFailed)
				}
			}
			updated, err := r.serviceForFlags().EditSolvedProblem(ctx, r.Flags.UserSlug, args[0], patch)
			if err != nil {
				return fmt.Errorf("problems edit: %w", err)
			}
			if r.Flags.JSON {
				return writeJSON(r.Out, updated)
			}
			return renderStatusLine(r.Out, "Updated", fmt.Sprintf("%s (%s)", updated.Title, updated.ID), styleOK)
		},
	}
	cmd.Flags().StringVar(&title, "title", "", "new title")
	cmd.Flags().StringVar(&project, "project", "", "new project reference")
	cmd.Flags().StringVar(&commit, "commit", "", "new commit SHA")
	cmd.Flags().StringVar(&commitURL, "commit-url", "", "new commit URL")
	cmd.Flags().StringVar(&symptom, "symptom", "", "new symptom")
	cmd.Flags().StringVar(&rootCause, "root-cause", "", "new root cause")
	cmd.Flags().StringVar(&solution, "solution", "", "new solution")
	cmd.Flags().StringVar(&impact, "impact", "", "new impact")
	cmd.Flags().StringVar(&tags, "tags", "", "comma-separated tags")
	cmd.Flags().StringVar(&status, "status", "", "status: confirmed, auto_mined, or archived")
	return cmd
}

func newProblemsRemoveCmd(r *Runner) *cobra.Command {
	return &cobra.Command{
		Use:   "remove <id|title>",
		Short: "Remove a complex solved problem",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, cancel := context.WithTimeout(cmd.Context(), 20*time.Second)
			defer cancel()
			removed, err := r.serviceForFlags().RemoveSolvedProblem(ctx, r.Flags.UserSlug, args[0])
			if err != nil {
				return fmt.Errorf("problems remove: %w", err)
			}
			if r.Flags.JSON {
				return writeJSON(r.Out, removed)
			}
			return renderStatusLine(r.Out, "Removed", fmt.Sprintf("%s (%s)", removed.Title, removed.ID), styleOK)
		},
	}
}

func splitTrimCSV(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if t := strings.TrimSpace(p); t != "" {
			out = append(out, t)
		}
	}
	return out
}
