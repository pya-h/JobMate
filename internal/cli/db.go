package cli

import (
	"context"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/pya-h/JobMate/internal/store/backup"
)

func newDBCmd(r *Runner) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "db",
		Short: "Export and import PostgreSQL workspace data",
	}

	var exportFmt, exportOut string
	exportCmd := &cobra.Command{
		Use:   "export",
		Short: "Export user database tables as streaming .tar.zst (default) or .json",
		RunE: func(cmd *cobra.Command, _ []string) (retErr error) {
			cctx, cancel := context.WithTimeout(cmd.Context(), 5*time.Minute)
			defer cancel()

			if !cmd.Flags().Changed("format") && strings.HasSuffix(strings.ToLower(exportOut), ".json") {
				exportFmt = backup.FormatJSON
			}
			if exportOut == "" {
				exportOut = fmt.Sprintf("jobmate-%s.%s", r.Flags.UserSlug, exportFmt)
			}
			f, err := os.OpenFile(exportOut, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
			if err != nil {
				return fmt.Errorf("create export file: %w", err)
			}
			defer func() {
				if cErr := f.Close(); cErr != nil && retErr == nil {
					retErr = fmt.Errorf("close export file: %w", cErr)
				}
			}()

			manifest, err := r.serviceForFlags().ExportDB(cctx, r.Flags.UserSlug, exportFmt, f)
			if err != nil {
				return fmt.Errorf("db export: %w", err)
			}
			if r.Flags.JSON {
				return writeJSON(r.Out, manifest)
			}
			var total int64
			for _, n := range manifest.Tables {
				total += n
			}
			if _, err := fmt.Fprintf(r.Out, "Exported %d row(s) to %s (%s)\n", total, exportOut, exportFmt); err != nil {
				return fmt.Errorf("write export summary: %w", err)
			}
			return nil
		},
	}
	exportCmd.Flags().StringVar(&exportFmt, "format", backup.FormatTarZst, "export format: tar.zst or json")
	exportCmd.Flags().StringVar(&exportOut, "out", "", "output archive path")
	cmd.AddCommand(exportCmd)

	var importFmt, importMode, importIn string
	importCmd := &cobra.Command{
		Use:   "import",
		Short: "Import user database tables from .tar.zst or .json",
		RunE: func(cmd *cobra.Command, _ []string) (retErr error) {
			cctx, cancel := context.WithTimeout(cmd.Context(), 5*time.Minute)
			defer cancel()

			if importIn == "" {
				return fmt.Errorf("db import: --in is required")
			}
			if !cmd.Flags().Changed("format") && strings.HasSuffix(strings.ToLower(importIn), ".json") {
				importFmt = backup.FormatJSON
			}
			f, err := os.Open(importIn)
			if err != nil {
				return fmt.Errorf("open import file: %w", err)
			}
			defer func() {
				if cErr := f.Close(); cErr != nil && retErr == nil {
					retErr = fmt.Errorf("close import file: %w", cErr)
				}
			}()

			sum, err := r.serviceForFlags().ImportDB(cctx, r.Flags.UserSlug, importFmt, importMode, f)
			if err != nil {
				return fmt.Errorf("db import: %w", err)
			}
			if r.Flags.JSON {
				return writeJSON(r.Out, sum)
			}
			var total int64
			for _, n := range sum.RowsLoaded {
				total += n
			}
			if _, err := fmt.Fprintf(r.Out, "Imported %d row(s) from %s (%s, %s)\n", total, importIn, importFmt, importMode); err != nil {
				return fmt.Errorf("write import summary: %w", err)
			}
			return nil
		},
	}
	importCmd.Flags().StringVar(&importFmt, "format", backup.FormatTarZst, "import format: tar.zst or json")
	importCmd.Flags().StringVar(&importMode, "mode", backup.ModeMerge, "import mode: merge or replace")
	importCmd.Flags().StringVar(&importIn, "in", "", "input archive path")
	cmd.AddCommand(importCmd)

	return cmd
}
