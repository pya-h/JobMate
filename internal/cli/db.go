package cli

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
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
			dir := filepath.Dir(exportOut)
			if err := os.MkdirAll(dir, 0o700); err != nil {
				return fmt.Errorf("create export directory: %w", err)
			}
			tmp, err := os.CreateTemp(dir, ".jobmate-export-*")
			if err != nil {
				return fmt.Errorf("create temp export file: %w", err)
			}
			tmpPath := tmp.Name()
			committed := false
			defer func() {
				if !committed {
					if rmErr := os.Remove(tmpPath); rmErr != nil && !os.IsNotExist(rmErr) && retErr == nil {
						retErr = fmt.Errorf("cleanup temp export file: %w", rmErr)
					}
				}
			}()

			manifest, err := r.serviceForFlags().ExportDB(cctx, r.Flags.UserSlug, exportFmt, tmp)
			if err != nil {
				if cErr := tmp.Close(); cErr != nil {
					return fmt.Errorf("db export: %w (close temp: %v)", err, cErr)
				}
				return fmt.Errorf("db export: %w", err)
			}
			if err := tmp.Chmod(0o600); err != nil {
				if cErr := tmp.Close(); cErr != nil {
					return fmt.Errorf("chmod export file: %w (close temp: %v)", err, cErr)
				}
				return fmt.Errorf("chmod export file: %w", err)
			}
			if err := tmp.Sync(); err != nil {
				if cErr := tmp.Close(); cErr != nil {
					return fmt.Errorf("sync export file: %w (close temp: %v)", err, cErr)
				}
				return fmt.Errorf("sync export file: %w", err)
			}
			if err := tmp.Close(); err != nil {
				return fmt.Errorf("close export file: %w", err)
			}
			if err := os.Rename(tmpPath, exportOut); err != nil {
				return fmt.Errorf("move export file into place: %w", err)
			}
			committed = true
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
