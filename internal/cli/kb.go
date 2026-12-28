package cli

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/charmbracelet/huh"
	"github.com/spf13/cobra"

	"github.com/pya-h/JobMate/internal/domain"
)

func newCollectCmd(r *Runner) *cobra.Command {
	return &cobra.Command{
		Use:   "collect",
		Short: "Incrementally compile knowledge base documents into compiled_kb.json",
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runCollect(cmd.Context(), r)
		},
	}
}

func runCollect(ctx context.Context, r *Runner) error {
	cctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()

	sum, err := r.serviceForFlags().CollectKB(cctx, r.Flags.UserSlug)
	if err != nil {
		return fmt.Errorf("collect command: %w", err)
	}
	if r.Flags.JSON {
		return writeJSON(r.Out, sum)
	}
	if _, err := fmt.Fprintln(r.Out, styleTitle.Render("Knowledge Base Synced")); err != nil {
		return fmt.Errorf("write collect header: %w", err)
	}
	mode := "incremental"
	if sum.WarmLoad {
		mode = "warm-cache hit"
	}
	if err := renderStatusLine(r.Out, "Mode", mode, styleOK); err != nil {
		return err
	}
	if err := renderStatusLine(r.Out, "Files", fmt.Sprintf("%d scanned (%d changed)", sum.FilesScanned, sum.FilesRehashed), styleDim); err != nil {
		return err
	}
	if err := renderStatusLine(r.Out, "Chunks", fmt.Sprintf("%d total (%d reused, %d reparsed)", sum.ChunksTotal, sum.ChunksReused, sum.ChunksReparsed), styleDim); err != nil {
		return err
	}
	return renderStatusLine(r.Out, "Elapsed", fmt.Sprintf("%d ms", sum.DurationMs), styleDim)
}

func newKBCmd(r *Runner) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "kb",
		Short: "Manage knowledge base templates, imports, uploads, lint, and sync",
	}

	cmd.AddCommand(&cobra.Command{
		Use:   "init",
		Short: "Scaffold starter Markdown templates in kb/",
		RunE: func(_ *cobra.Command, _ []string) error {
			created, err := r.serviceForFlags().InitKB(r.Flags.UserSlug)
			if err != nil {
				return fmt.Errorf("kb init: %w", err)
			}
			if r.Flags.JSON {
				return writeJSON(r.Out, map[string]any{"created": created})
			}
			if _, err := fmt.Fprintf(r.Out, "Created %d template(s)\n", len(created)); err != nil {
				return fmt.Errorf("write kb init output: %w", err)
			}
			return nil
		},
	})

	cmd.AddCommand(&cobra.Command{
		Use:   "sync",
		Short: "Alias for jobmate collect",
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runCollect(cmd.Context(), r)
		},
	})

	cmd.AddCommand(&cobra.Command{
		Use:   "lint",
		Short: "Check knowledge base completeness",
		RunE: func(cmd *cobra.Command, _ []string) error {
			cctx, cancel := context.WithTimeout(cmd.Context(), 30*time.Second)
			defer cancel()

			report, err := r.serviceForFlags().LintKB(cctx, r.Flags.UserSlug)
			if err != nil {
				return fmt.Errorf("kb lint: %w", err)
			}
			if r.Flags.JSON {
				return writeJSON(r.Out, report)
			}
			if _, err := fmt.Fprintln(r.Out, styleTitle.Render("KB Lint Report")); err != nil {
				return fmt.Errorf("write lint header: %w", err)
			}
			if err := renderStatusLine(r.Out, "Score", fmt.Sprintf("%d/100", report.Score), styleOK); err != nil {
				return err
			}
			for _, e := range report.Errors {
				if err := renderStatusLine(r.Out, "Error", e, styleErr); err != nil {
					return err
				}
			}
			for _, w := range report.Warnings {
				if err := renderStatusLine(r.Out, "Warning", w, styleWarn); err != nil {
					return err
				}
			}
			return nil
		},
	})

	cmd.AddCommand(&cobra.Command{
		Use:   "import",
		Short: "Convert LinkedIn CSV exports and JSON Resume from kb/imports/ into Markdown",
		RunE: func(_ *cobra.Command, _ []string) error {
			res, err := r.serviceForFlags().ImportKB(r.Flags.UserSlug)
			if err != nil {
				return fmt.Errorf("kb import: %w", err)
			}
			if r.Flags.JSON {
				return writeJSON(r.Out, res)
			}
			if _, err := fmt.Fprintf(r.Out, "Converted %d file(s), skipped %d\n", len(res.Converted), len(res.Skipped)); err != nil {
				return fmt.Errorf("write kb import output: %w", err)
			}
			return nil
		},
	})

	cmd.AddCommand(&cobra.Command{
		Use:   "upload <archive.zip>",
		Short: "Safely unpack a .zip archive into kb/ and re-compile",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			cctx, cancel := context.WithTimeout(cmd.Context(), 60*time.Second)
			defer cancel()

			written, sum, err := r.serviceForFlags().UploadKBZip(cctx, r.Flags.UserSlug, args[0])
			if err != nil {
				return fmt.Errorf("kb upload: %w", err)
			}
			if r.Flags.JSON {
				return writeJSON(r.Out, map[string]any{"files": written, "collect": sum})
			}
			if _, err := fmt.Fprintf(r.Out, "Uploaded %d file(s) and synced KB (%d ms)\n", len(written), sum.DurationMs); err != nil {
				return fmt.Errorf("write kb upload output: %w", err)
			}
			return nil
		},
	})

	var stageName string
	stageCmd := &cobra.Command{
		Use:   "stage <file>",
		Short: "Stage a single KB file into state/staging/",
		Args:  cobra.ExactArgs(1),
		RunE: func(_ *cobra.Command, args []string) (retErr error) {
			f, err := os.Open(args[0])
			if err != nil {
				return fmt.Errorf("open stage file: %w", err)
			}
			defer func() {
				if cErr := f.Close(); cErr != nil && retErr == nil {
					retErr = fmt.Errorf("close stage file: %w", cErr)
				}
			}()
			name := stageName
			if name == "" {
				name = filepath.Base(args[0])
			}
			rel, err := r.serviceForFlags().StageKBFile(cmd.Context(), r.Flags.UserSlug, name, f)
			if err != nil {
				return fmt.Errorf("kb stage: %w", err)
			}
			if r.Flags.JSON {
				return writeJSON(r.Out, map[string]string{"staged": rel})
			}
			if _, err := fmt.Fprintf(r.Out, "Staged %s\n", rel); err != nil {
				return fmt.Errorf("write stage output: %w", err)
			}
			return nil
		},
	}
	stageCmd.Flags().StringVar(&stageName, "name", "", "relative filename inside staging")
	cmd.AddCommand(stageCmd)

	cmd.AddCommand(&cobra.Command{
		Use:   "staged",
		Short: "List files currently waiting in state/staging/",
		RunE: func(_ *cobra.Command, _ []string) error {
			files, err := r.serviceForFlags().ListStagedKB(r.Flags.UserSlug)
			if err != nil {
				return fmt.Errorf("kb staged: %w", err)
			}
			if r.Flags.JSON {
				return writeJSON(r.Out, map[string][]string{"files": files})
			}
			for _, f := range files {
				if _, err := fmt.Fprintln(r.Out, f); err != nil {
					return fmt.Errorf("write staged list: %w", err)
				}
			}
			return nil
		},
	})

	cmd.AddCommand(&cobra.Command{
		Use:   "unstage <name>",
		Short: "Remove a file from state/staging/ before committing",
		Args:  cobra.ExactArgs(1),
		RunE: func(_ *cobra.Command, args []string) error {
			if err := r.serviceForFlags().RemoveStagedKBFile(r.Flags.UserSlug, args[0]); err != nil {
				return fmt.Errorf("kb unstage: %w", err)
			}
			if r.Flags.JSON {
				return writeJSON(r.Out, map[string]any{"removed": args[0]})
			}
			if _, err := fmt.Fprintf(r.Out, "Unstaged %s\n", args[0]); err != nil {
				return fmt.Errorf("write unstage output: %w", err)
			}
			return nil
		},
	})

	cmd.AddCommand(&cobra.Command{
		Use:   "commit",
		Short: "Move staged files into kb/ and run collect",
		RunE: func(cmd *cobra.Command, _ []string) error {
			cctx, cancel := context.WithTimeout(cmd.Context(), 60*time.Second)
			defer cancel()

			moved, sum, err := r.serviceForFlags().CommitStagedKB(cctx, r.Flags.UserSlug)
			if err != nil {
				return fmt.Errorf("kb commit: %w", err)
			}
			if r.Flags.JSON {
				return writeJSON(r.Out, map[string]any{"moved": moved, "collect": sum})
			}
			if _, err := fmt.Fprintf(r.Out, "Committed %d file(s) and synced KB (%d ms)\n", len(moved), sum.DurationMs); err != nil {
				return fmt.Errorf("write kb commit output: %w", err)
			}
			return nil
		},
	})

	var wipeKB, yes bool
	resetCmd := &cobra.Command{
		Use:   "reset",
		Short: "Reset compiled KB cache and staging (pass --wipe-kb --yes to also clear kb/)",
		RunE: func(cmd *cobra.Command, _ []string) error {
			if wipeKB && !yes {
				if !isStdinTTY() {
					return domain.NewError(domain.ErrKindValidationFailed, "cli.kb.reset", "refusing to wipe kb/ without --yes in non-interactive mode", domain.ErrValidationFailed)
				}
				var confirmed bool
				form := huh.NewForm(huh.NewGroup(
					huh.NewConfirm().
						Title("Wipe all documents in kb/ and synced KB database projections?").
						Value(&confirmed),
				))
				if err := form.Run(); err != nil {
					return fmt.Errorf("confirm kb wipe: %w", err)
				}
				if !confirmed {
					return domain.NewError(domain.ErrKindValidationFailed, "cli.kb.reset", "aborted by user", domain.ErrValidationFailed)
				}
			}
			cctx, cancel := context.WithTimeout(cmd.Context(), 30*time.Second)
			defer cancel()
			if err := r.serviceForFlags().ResetKB(cctx, r.Flags.UserSlug, wipeKB); err != nil {
				return fmt.Errorf("kb reset: %w", err)
			}
			if r.Flags.JSON {
				return writeJSON(r.Out, map[string]any{"reset": true, "wiped_kb": wipeKB})
			}
			if _, err := fmt.Fprintln(r.Out, "KB cache reset."); err != nil {
				return fmt.Errorf("write kb reset output: %w", err)
			}
			return nil
		},
	}
	resetCmd.Flags().BoolVar(&wipeKB, "wipe-kb", false, "also wipe kb/ documents")
	resetCmd.Flags().BoolVar(&yes, "yes", false, "skip confirmation prompt when used with --wipe-kb")
	cmd.AddCommand(resetCmd)

	return cmd
}

func isStdinTTY() bool {
	info, err := os.Stdin.Stat()
	if err != nil {
		return false
	}
	return info.Mode()&os.ModeCharDevice != 0
}

func newAnswerCmd(r *Runner) *cobra.Command {
	var id, text string
	var confirm bool

	cmd := &cobra.Command{
		Use:   "answer",
		Short: "List or answer pending questions queued during pipeline runs",
		RunE: func(cmd *cobra.Command, _ []string) error {
			cctx, cancel := context.WithTimeout(cmd.Context(), 60*time.Second)
			defer cancel()

			svc := r.serviceForFlags()
			if (id != "") != (text != "") {
				return domain.NewError(domain.ErrKindValidationFailed, "cli.answer", "both --id and --text must be provided together", domain.ErrValidationFailed)
			}
			if id != "" && text != "" {
				q, err := svc.AnswerQuestion(cctx, r.Flags.UserSlug, id, text, confirm)
				if err != nil {
					return fmt.Errorf("answer question: %w", err)
				}
				if r.Flags.JSON {
					return writeJSON(r.Out, q)
				}
				if _, err := fmt.Fprintf(r.Out, "Answered %s\n", q.ID); err != nil {
					return fmt.Errorf("write answer output: %w", err)
				}
				return nil
			}

			open, err := svc.ListPendingQuestions(cctx, r.Flags.UserSlug, true)
			if err != nil {
				return fmt.Errorf("list pending questions: %w", err)
			}
			if r.Flags.JSON {
				return writeJSON(r.Out, open)
			}
			if len(open) == 0 {
				if _, err := fmt.Fprintln(r.Out, "No pending questions."); err != nil {
					return fmt.Errorf("write answer output: %w", err)
				}
				return nil
			}
			if !isStdinTTY() {
				return domain.NewError(domain.ErrKindValidationFailed, "cli.answer", "interactive stdin unavailable; pass --id and --text (or --json to list)", domain.ErrValidationFailed)
			}
			for _, q := range open {
				var val string
				form := huh.NewForm(huh.NewGroup(
					huh.NewInput().
						Title(q.Question).
						Description(q.Context).
						Value(&val),
				))
				if err := form.Run(); err != nil {
					return fmt.Errorf("prompt answer for %s: %w", q.ID, err)
				}
				if val == "" {
					continue
				}
				if _, err := svc.AnswerQuestion(cctx, r.Flags.UserSlug, q.ID, val, true); err != nil {
					return fmt.Errorf("save answer for %s: %w", q.ID, err)
				}
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&id, "id", "", "question ID to answer non-interactively")
	cmd.Flags().StringVar(&text, "text", "", "answer text for non-interactive mode")
	cmd.Flags().BoolVar(&confirm, "confirm", true, "mark answer confirmed when appending to kb/learned-facts.md")
	return cmd
}
