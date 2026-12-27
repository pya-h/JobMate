package backup

import (
	"archive/tar"
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/klauspost/compress/zstd"

	"github.com/pya-h/JobMate/internal/domain"
)

const (
	FormatTarZst = "tar.zst"
	FormatJSON   = "json"
	ModeMerge    = "merge"
	ModeReplace  = "replace"

	// Guard against oversized lines, decompression bombs, and runaway archives.
	maxJSONLLineBytes           = 16 * 1024 * 1024
	maxZstdDecoderMemory        = 64 * 1024 * 1024
	maxArchiveUncompressedBytes = 1024 * 1024 * 1024
	maxJSONBackupBytes          = 512 * 1024 * 1024
	maxTarEntries               = 64
	maxManifestBytes            = 1 * 1024 * 1024
	mergeBatchSize              = 500

	// legacyTarTypeReg is the historical zero-byte regular-file tar type.
	legacyTarTypeReg byte = 0
)

type Manifest struct {
	SchemaVersion int              `json:"schema_version"`
	UserSlug      string           `json:"user_slug"`
	Format        string           `json:"format"`
	ExportedAt    time.Time        `json:"exported_at"`
	Tables        map[string]int64 `json:"tables"`
}

type tableDef struct {
	name    string
	pkCols  []string
	columns []string // excludes generated columns such as memory_entries.search_vec
}

// All user-owned tables ordered cleanly for deterministic export/import.
var userTables = []tableDef{
	{
		name:    "sources",
		pkCols:  []string{"user_id", "id"},
		columns: []string{"id", "user_id", "name", "origin", "discovered_via", "adapter", "endpoint_url", "selector_cache", "refresh_interval_s", "etag", "last_modified", "last_polled_at", "health_score", "failure_count", "status", "created_at", "updated_at"},
	},
	{
		name:    "jobs",
		pkCols:  []string{"user_id", "canonical_id"},
		columns: []string{"canonical_id", "user_id", "simhash_64", "band0", "band1", "band2", "band3", "source_refs", "title", "normalized_title", "company", "company_slug", "company_domain", "apply_url", "ats_type", "location_raw", "work_mode", "timezone_bounds", "compensation_parsed", "required_skills", "optional_skills", "raw_description", "description_sections", "posted_at", "first_seen_at", "last_seen_at", "repost_count", "assessment_signals"},
	},
	{
		name:    "evaluations",
		pkCols:  []string{"user_id", "job_id"},
		columns: []string{"job_id", "user_id", "track", "hard_filter_passed", "disqualifiers", "eligibility_status", "eligibility_notes", "score_total", "score_breakdown", "risk_flags", "scam_flags", "agency_flag", "sponsor_registry_hits", "evaluated_at", "selection_run_id"},
	},
	{
		name:    "companies",
		pkCols:  []string{"user_id", "company_slug"},
		columns: []string{"company_slug", "user_id", "brief", "researched_at", "ttl_expires_at"},
	},
	{
		name:    "applications",
		pkCols:  []string{"user_id", "slug"},
		columns: []string{"slug", "user_id", "job_id", "state", "channel", "resume_variant", "bullet_ids", "discovered_at", "ready_at", "submitted_at", "updated_at", "blocker", "outcome", "next_followup_at"},
	},
	{
		name:    "proud_projects",
		pkCols:  []string{"user_id", "id"},
		columns: []string{"id", "user_id", "title", "repo_url", "live_url", "summary", "stack", "architecture_highlights", "impact_metrics", "status", "source_etag", "provenance", "updated_at"},
	},
	{
		name:    "solved_problems",
		pkCols:  []string{"user_id", "id"},
		columns: []string{"id", "user_id", "title", "project_ref", "commit_sha", "commit_url", "symptom", "root_cause", "solution_and_tradeoffs", "impact", "tags", "status", "provenance", "updated_at"},
	},
	{
		name:    "memory_entries",
		pkCols:  []string{"user_id", "id"},
		columns: []string{"id", "user_id", "kind", "title", "body", "tags", "source_ref", "confidence", "created_at", "updated_at"},
	},
	{
		name:    "learned_ai_tells",
		pkCols:  []string{"user_id", "id"},
		columns: []string{"id", "user_id", "pattern", "kind", "source_model", "hit_count", "active", "created_at", "updated_at"},
	},
	{
		name:    "humanizer_events",
		pkCols:  []string{"user_id", "id"},
		columns: []string{"id", "user_id", "doc_kind", "model", "before_text", "after_text", "rules_hit", "created_at"},
	},
	{
		name:    "prompt_cache",
		pkCols:  []string{"user_id", "prompt_hash"},
		columns: []string{"prompt_hash", "user_id", "provider", "model", "response", "tokens_in", "tokens_out", "created_at", "expires_at"},
	},
	{
		name:    "ai_calls",
		pkCols:  []string{"user_id", "id"},
		columns: []string{"id", "user_id", "run_id", "prompt_hash", "tier", "provider", "model", "is_local", "tokens_in", "tokens_out", "latency_ms", "outcome", "error_kind", "created_at"},
	},
	{
		name:    "quota_ledger",
		pkCols:  []string{"user_id", "provider", "model"},
		columns: []string{"provider", "model", "user_id", "rpd_used_today", "rpd_limit", "tokens_used_day", "rpm_remaining", "cooldown_until", "disabled_reason", "reset_at", "updated_at"},
	},
	{
		name:    "pending_questions",
		pkCols:  []string{"user_id", "id"},
		columns: []string{"id", "user_id", "question_key", "question", "context", "job_id", "options", "answer", "status", "persist_to_kb", "created_at", "answered_at"},
	},
	{
		name:    "form_templates",
		pkCols:  []string{"user_id", "vendor_key"},
		columns: []string{"vendor_key", "user_id", "template_json", "updated_at"},
	},
	{
		name:    "registry_packs",
		pkCols:  []string{"user_id", "pack_id"},
		columns: []string{"pack_id", "user_id", "version", "checksum", "source_url", "applied_at"},
	},
}

func tableByName(name string) (tableDef, bool) {
	for _, t := range userTables {
		if t.name == name {
			return t, true
		}
	}
	return tableDef{}, false
}

type rowQuerier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

func RowCounts(ctx context.Context, pool *pgxpool.Pool, userID int64) (map[string]int64, error) {
	return rowCountsTx(ctx, pool, userID)
}

func rowCountsTx(ctx context.Context, q rowQuerier, userID int64) (map[string]int64, error) {
	counts := make(map[string]int64, len(userTables))
	for _, td := range userTables {
		var n int64
		sql := fmt.Sprintf("SELECT count(*) FROM %s WHERE user_id = $1", td.name)
		if err := q.QueryRow(ctx, sql, userID).Scan(&n); err != nil {
			return nil, domain.NewError(domain.ErrKindTransport, "backup.RowCounts", td.name, err)
		}
		counts[td.name] = n
	}
	return counts, nil
}

// Export writes a user's complete PostgreSQL state from a consistent
// REPEATABLE READ snapshot in streaming .tar.zst JSONL (default) or .json format.
func Export(ctx context.Context, pool *pgxpool.Pool, userID int64, userSlug, format string, schemaVersion int, w io.Writer) (res Manifest, retErr error) {
	if format == "" {
		format = FormatTarZst
	}
	if format != FormatTarZst && format != FormatJSON {
		return Manifest{}, domain.NewError(domain.ErrKindValidationFailed, "backup.Export", fmt.Sprintf("unsupported format %q", format), domain.ErrValidationFailed)
	}

	tx, err := pool.BeginTx(ctx, pgx.TxOptions{
		IsoLevel:   pgx.RepeatableRead,
		AccessMode: pgx.ReadOnly,
	})
	if err != nil {
		return Manifest{}, domain.NewError(domain.ErrKindTransport, "backup.Export", "begin snapshot transaction", err)
	}
	defer func() {
		if rbErr := tx.Rollback(ctx); rbErr != nil && !errors.Is(rbErr, pgx.ErrTxClosed) && retErr == nil {
			retErr = domain.NewError(domain.ErrKindTransport, "backup.Export", "rollback snapshot transaction", rbErr)
		}
	}()

	counts, err := rowCountsTx(ctx, tx, userID)
	if err != nil {
		return Manifest{}, err
	}
	manifest := Manifest{
		SchemaVersion: schemaVersion,
		UserSlug:      userSlug,
		Format:        format,
		ExportedAt:    time.Now().UTC(),
		Tables:        counts,
	}

	switch format {
	case FormatTarZst:
		if err := exportTarZst(ctx, tx, userID, manifest, w); err != nil {
			return Manifest{}, err
		}
	case FormatJSON:
		if err := exportJSON(ctx, tx, userID, manifest, w); err != nil {
			return Manifest{}, err
		}
	default:
		return Manifest{}, domain.NewError(domain.ErrKindValidationFailed, "backup.Export", fmt.Sprintf("unsupported format %q", format), domain.ErrValidationFailed)
	}
	if err := tx.Commit(ctx); err != nil {
		return Manifest{}, domain.NewError(domain.ErrKindTransport, "backup.Export", "commit snapshot transaction", err)
	}
	return manifest, nil
}

func exportTarZst(ctx context.Context, q rowQuerier, userID int64, manifest Manifest, w io.Writer) (retErr error) {
	zw, err := zstd.NewWriter(w)
	if err != nil {
		return fmt.Errorf("create zstd writer: %w", err)
	}
	defer func() {
		if cErr := zw.Close(); cErr != nil && retErr == nil {
			retErr = fmt.Errorf("close zstd writer: %w", cErr)
		}
	}()
	tw := tar.NewWriter(zw)
	defer func() {
		if cErr := tw.Close(); cErr != nil && retErr == nil {
			retErr = fmt.Errorf("close tar writer: %w", cErr)
		}
	}()

	manifestBytes, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal manifest: %w", err)
	}
	if err := writeTarBytes(tw, "manifest.json", manifestBytes); err != nil {
		return err
	}

	for _, td := range userTables {
		if err := writeTarStreamedTable(ctx, q, userID, tw, td); err != nil {
			return err
		}
	}
	return nil
}

// writeTarStreamedTable spools one table's JSONL to a private temp file so
// tar.Header.Size is exact without holding large tables in memory.
func writeTarStreamedTable(ctx context.Context, q rowQuerier, userID int64, tw *tar.Writer, td tableDef) (retErr error) {
	tmp, err := os.CreateTemp("", "jobmate-export-*.jsonl")
	if err != nil {
		return fmt.Errorf("create export temp file for %s: %w", td.name, err)
	}
	tmpPath := tmp.Name()
	defer func() {
		if cErr := tmp.Close(); cErr != nil && retErr == nil {
			retErr = fmt.Errorf("close export temp file for %s: %w", td.name, cErr)
		}
		if rmErr := os.Remove(tmpPath); rmErr != nil && !os.IsNotExist(rmErr) && retErr == nil {
			retErr = fmt.Errorf("remove export temp file for %s: %w", td.name, rmErr)
		}
	}()

	if err := streamTableJSONL(ctx, q, userID, td, tmp); err != nil {
		return err
	}
	info, err := tmp.Stat()
	if err != nil {
		return fmt.Errorf("stat export temp file for %s: %w", td.name, err)
	}
	if _, err := tmp.Seek(0, io.SeekStart); err != nil {
		return fmt.Errorf("seek export temp file for %s: %w", td.name, err)
	}
	hdr := &tar.Header{
		Name: path.Join("tables", td.name+".jsonl"),
		Mode: 0o600,
		Size: info.Size(),
	}
	if err := tw.WriteHeader(hdr); err != nil {
		return fmt.Errorf("write tar header %s: %w", td.name, err)
	}
	if _, err := io.Copy(tw, tmp); err != nil {
		return fmt.Errorf("write tar body %s: %w", td.name, err)
	}
	return nil
}

func writeTarBytes(tw *tar.Writer, name string, data []byte) error {
	hdr := &tar.Header{
		Name: name,
		Mode: 0o600,
		Size: int64(len(data)),
	}
	if err := tw.WriteHeader(hdr); err != nil {
		return fmt.Errorf("write tar header %s: %w", name, err)
	}
	if _, err := tw.Write(data); err != nil {
		return fmt.Errorf("write tar body %s: %w", name, err)
	}
	return nil
}

func streamTableJSONL(ctx context.Context, q rowQuerier, userID int64, td tableDef, w io.Writer) error {
	sql := fmt.Sprintf("SELECT row_to_json(t)::text FROM (SELECT %s FROM %s WHERE user_id = $1) t", strings.Join(td.columns, ", "), td.name)
	rows, err := q.Query(ctx, sql, userID)
	if err != nil {
		return domain.NewError(domain.ErrKindTransport, "backup.Export", td.name, err)
	}
	defer rows.Close()

	bw := bufio.NewWriter(w)
	for rows.Next() {
		var line string
		if err := rows.Scan(&line); err != nil {
			return domain.NewError(domain.ErrKindTransport, "backup.Export", fmt.Sprintf("scan %s", td.name), err)
		}
		if _, err := bw.WriteString(line); err != nil {
			return fmt.Errorf("write jsonl %s: %w", td.name, err)
		}
		if err := bw.WriteByte('\n'); err != nil {
			return fmt.Errorf("write jsonl newline %s: %w", td.name, err)
		}
	}
	if err := rows.Err(); err != nil {
		return domain.NewError(domain.ErrKindTransport, "backup.Export", fmt.Sprintf("iterate %s", td.name), err)
	}
	if err := bw.Flush(); err != nil {
		return fmt.Errorf("flush jsonl %s: %w", td.name, err)
	}
	return nil
}

func exportJSON(ctx context.Context, q rowQuerier, userID int64, manifest Manifest, w io.Writer) error {
	bw := bufio.NewWriter(w)
	manifestBytes, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal manifest: %w", err)
	}
	if _, err := fmt.Fprintf(bw, "{\n  \"manifest\": %s,\n  \"tables\": {\n", string(manifestBytes)); err != nil {
		return fmt.Errorf("write json header: %w", err)
	}
	for ti, td := range userTables {
		if ti > 0 {
			if _, err := bw.WriteString(",\n"); err != nil {
				return fmt.Errorf("write json separator: %w", err)
			}
		}
		if _, err := fmt.Fprintf(bw, "    %q: [", td.name); err != nil {
			return fmt.Errorf("write table key %s: %w", td.name, err)
		}
		sql := fmt.Sprintf("SELECT row_to_json(t)::text FROM (SELECT %s FROM %s WHERE user_id = $1) t", strings.Join(td.columns, ", "), td.name)
		rows, err := q.Query(ctx, sql, userID)
		if err != nil {
			return domain.NewError(domain.ErrKindTransport, "backup.Export", td.name, err)
		}
		first := true
		for rows.Next() {
			var line string
			if err := rows.Scan(&line); err != nil {
				rows.Close()
				return domain.NewError(domain.ErrKindTransport, "backup.Export", fmt.Sprintf("scan %s", td.name), err)
			}
			if !first {
				if _, err := bw.WriteString(","); err != nil {
					rows.Close()
					return fmt.Errorf("write comma: %w", err)
				}
			}
			first = false
			if _, err := bw.WriteString(line); err != nil {
				rows.Close()
				return fmt.Errorf("write row %s: %w", td.name, err)
			}
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return domain.NewError(domain.ErrKindTransport, "backup.Export", fmt.Sprintf("iterate %s", td.name), err)
		}
		rows.Close()
		if _, err := bw.WriteString("]"); err != nil {
			return fmt.Errorf("close table array %s: %w", td.name, err)
		}
	}
	if _, err := bw.WriteString("\n  }\n}\n"); err != nil {
		return fmt.Errorf("write json footer: %w", err)
	}
	if err := bw.Flush(); err != nil {
		return fmt.Errorf("flush json output: %w", err)
	}
	return nil
}

type ImportSummary struct {
	UserSlug   string           `json:"user_slug"`
	Format     string           `json:"format"`
	Mode       string           `json:"mode"`
	RowsLoaded map[string]int64 `json:"rows_loaded"`
}

// Import restores a user's tables transactionally from .tar.zst or .json.
// Replace mode clears target user rows and streams via pgx.CopyFromSource.
// Merge mode pipelines batched ON CONFLICT upserts without deleting unrelated rows.
func Import(ctx context.Context, pool *pgxpool.Pool, targetUserID int64, targetUserSlug, format, mode string, r io.Reader) (summary ImportSummary, retErr error) {
	if format == "" {
		format = FormatTarZst
	}
	if mode == "" {
		mode = ModeMerge
	}
	if mode != ModeMerge && mode != ModeReplace {
		return ImportSummary{}, domain.NewError(domain.ErrKindValidationFailed, "backup.Import", fmt.Sprintf("invalid mode %q (want merge or replace)", mode), domain.ErrValidationFailed)
	}
	if format != FormatTarZst && format != FormatJSON {
		return ImportSummary{}, domain.NewError(domain.ErrKindValidationFailed, "backup.Import", fmt.Sprintf("unsupported format %q", format), domain.ErrValidationFailed)
	}

	tx, err := pool.Begin(ctx)
	if err != nil {
		return ImportSummary{}, domain.NewError(domain.ErrKindTransport, "backup.Import", "begin transaction", err)
	}
	defer func() {
		if rbErr := tx.Rollback(ctx); rbErr != nil && !errors.Is(rbErr, pgx.ErrTxClosed) && retErr == nil {
			retErr = domain.NewError(domain.ErrKindTransport, "backup.Import", "rollback transaction", rbErr)
		}
	}()

	currentSchema, err := currentSchemaVersionTx(ctx, tx)
	if err != nil {
		return ImportSummary{}, err
	}

	if mode == ModeReplace {
		for i := len(userTables) - 1; i >= 0; i-- {
			q := fmt.Sprintf("DELETE FROM %s WHERE user_id = $1", userTables[i].name)
			if _, err := tx.Exec(ctx, q, targetUserID); err != nil {
				return ImportSummary{}, domain.NewError(domain.ErrKindTransport, "backup.Import", fmt.Sprintf("clear %s", userTables[i].name), err)
			}
		}
	}

	loaded := make(map[string]int64, len(userTables))
	var manifest *Manifest
	switch format {
	case FormatTarZst:
		manifest, err = importTarZst(ctx, tx, targetUserID, mode, r, loaded)
	case FormatJSON:
		manifest, err = importJSON(ctx, tx, targetUserID, mode, r, loaded)
	}
	if err != nil {
		return ImportSummary{}, err
	}
	if err := validateManifest(manifest, format, currentSchema, loaded); err != nil {
		return ImportSummary{}, err
	}
	if mode == ModeReplace && len(loaded) == 0 {
		return ImportSummary{}, domain.NewError(domain.ErrKindValidationFailed, "backup.Import", "refusing replace import with zero table entries", domain.ErrValidationFailed)
	}

	if err := tx.Commit(ctx); err != nil {
		return ImportSummary{}, domain.NewError(domain.ErrKindTransport, "backup.Import", "commit import", err)
	}
	return ImportSummary{
		UserSlug:   targetUserSlug,
		Format:     format,
		Mode:       mode,
		RowsLoaded: loaded,
	}, nil
}

func currentSchemaVersionTx(ctx context.Context, tx pgx.Tx) (int, error) {
	var exists bool
	if err := tx.QueryRow(ctx, "SELECT to_regclass('public.schema_migrations') IS NOT NULL").Scan(&exists); err != nil {
		return 0, domain.NewError(domain.ErrKindTransport, "backup.Import", "check schema_migrations", err)
	}
	if !exists {
		return 0, nil
	}
	var current int
	if err := tx.QueryRow(ctx, "SELECT COALESCE(MAX(version), 0) FROM schema_migrations").Scan(&current); err != nil {
		return 0, domain.NewError(domain.ErrKindTransport, "backup.Import", "read schema version", err)
	}
	return current, nil
}

func validateManifest(m *Manifest, expectedFormat string, currentSchema int, loaded map[string]int64) error {
	if m == nil {
		return domain.NewError(domain.ErrKindValidationFailed, "backup.Import", "backup archive missing manifest.json", domain.ErrValidationFailed)
	}
	if m.Format != "" && m.Format != expectedFormat {
		return domain.NewError(domain.ErrKindValidationFailed, "backup.Import", fmt.Sprintf("manifest format %q does not match requested %q", m.Format, expectedFormat), domain.ErrValidationFailed)
	}
	if m.SchemaVersion <= 0 {
		return domain.NewError(domain.ErrKindValidationFailed, "backup.Import", fmt.Sprintf("invalid manifest schema_version %d", m.SchemaVersion), domain.ErrValidationFailed)
	}
	if currentSchema > 0 && m.SchemaVersion > currentSchema {
		return domain.NewError(domain.ErrKindValidationFailed, "backup.Import", fmt.Sprintf("backup schema_version %d is newer than database %d", m.SchemaVersion, currentSchema), domain.ErrValidationFailed)
	}
	for table, expected := range m.Tables {
		if _, ok := tableByName(table); !ok {
			return domain.NewError(domain.ErrKindValidationFailed, "backup.Import", fmt.Sprintf("manifest references unknown table %q", table), domain.ErrValidationFailed)
		}
		got := loaded[table]
		if got != expected {
			return domain.NewError(domain.ErrKindValidationFailed, "backup.Import", fmt.Sprintf("table %q row count mismatch: manifest=%d loaded=%d", table, expected, got), domain.ErrValidationFailed)
		}
	}
	for table, got := range loaded {
		if m.Tables != nil {
			if expected, ok := m.Tables[table]; ok && expected != got {
				return domain.NewError(domain.ErrKindValidationFailed, "backup.Import", fmt.Sprintf("table %q row count mismatch: manifest=%d loaded=%d", table, expected, got), domain.ErrValidationFailed)
			}
		}
	}
	return nil
}

type byteCapReader struct {
	r   io.Reader
	max int64
	n   int64
}

func (b *byteCapReader) Read(p []byte) (int, error) {
	if b.n >= b.max {
		var probe [1]byte
		nr, err := b.r.Read(probe[:])
		if nr > 0 {
			return 0, domain.NewError(domain.ErrKindValidationFailed, "backup.Import", "backup payload exceeds maximum allowed uncompressed size", domain.ErrValidationFailed)
		}
		if err != nil {
			return 0, fmt.Errorf("read backup stream: %w", err)
		}
		return 0, io.EOF
	}
	rem := b.max - b.n
	if int64(len(p)) > rem {
		p = p[:rem]
	}
	nr, err := b.r.Read(p)
	b.n += int64(nr)
	if err != nil {
		if errors.Is(err, io.EOF) {
			return nr, io.EOF
		}
		return nr, fmt.Errorf("read backup stream: %w", err)
	}
	return nr, nil
}

func importTarZst(ctx context.Context, tx pgx.Tx, targetUserID int64, mode string, r io.Reader, loaded map[string]int64) (*Manifest, error) {
	zr, err := zstd.NewReader(r, zstd.WithDecoderMaxMemory(maxZstdDecoderMemory))
	if err != nil {
		return nil, domain.NewError(domain.ErrKindValidationFailed, "backup.Import", "invalid zstd stream", err)
	}
	defer zr.Close()

	capped := &byteCapReader{r: zr, max: maxArchiveUncompressedBytes}
	tr := tar.NewReader(capped)
	seen := make(map[string]bool, len(userTables)+1)
	var manifest *Manifest
	entries := 0

	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			var de *domain.Error
			if errors.As(err, &de) {
				return nil, de
			}
			return nil, domain.NewError(domain.ErrKindValidationFailed, "backup.Import", "corrupt tar stream", err)
		}
		entries++
		if entries > maxTarEntries {
			return nil, domain.NewError(domain.ErrKindValidationFailed, "backup.Import", "tar archive exceeds maximum entry count", domain.ErrValidationFailed)
		}
		if hdr.Typeflag != tar.TypeReg && hdr.Typeflag != legacyTarTypeReg {
			return nil, domain.NewError(domain.ErrKindValidationFailed, "backup.Import", fmt.Sprintf("disallowed tar entry type %d for %q", hdr.Typeflag, hdr.Name), domain.ErrValidationFailed)
		}
		if err := validateRawTarName(hdr.Name); err != nil {
			return nil, err
		}
		clean := path.Clean(hdr.Name)
		if clean == "manifest.json" {
			if seen["manifest.json"] {
				return nil, domain.NewError(domain.ErrKindValidationFailed, "backup.Import", "duplicate manifest.json entry", domain.ErrValidationFailed)
			}
			seen["manifest.json"] = true
			if hdr.Size > maxManifestBytes {
				return nil, domain.NewError(domain.ErrKindValidationFailed, "backup.Import", "manifest.json exceeds size limit", domain.ErrValidationFailed)
			}
			data, err := io.ReadAll(io.LimitReader(tr, maxManifestBytes+1))
			if err != nil {
				return nil, domain.NewError(domain.ErrKindValidationFailed, "backup.Import", "read manifest.json", err)
			}
			if int64(len(data)) > maxManifestBytes {
				return nil, domain.NewError(domain.ErrKindValidationFailed, "backup.Import", "manifest.json exceeds size limit", domain.ErrValidationFailed)
			}
			var m Manifest
			if err := json.Unmarshal(data, &m); err != nil {
				return nil, domain.NewError(domain.ErrKindValidationFailed, "backup.Import", "invalid manifest.json", err)
			}
			manifest = &m
			continue
		}
		if !strings.HasPrefix(clean, "tables/") || !strings.HasSuffix(clean, ".jsonl") {
			continue
		}
		name := strings.TrimSuffix(strings.TrimPrefix(clean, "tables/"), ".jsonl")
		td, ok := tableByName(name)
		if !ok {
			return nil, domain.NewError(domain.ErrKindValidationFailed, "backup.Import", fmt.Sprintf("unknown table %q", name), domain.ErrValidationFailed)
		}
		if seen[td.name] {
			return nil, domain.NewError(domain.ErrKindValidationFailed, "backup.Import", fmt.Sprintf("duplicate table entry %q", td.name), domain.ErrValidationFailed)
		}
		seen[td.name] = true
		n, err := loadTableJSONL(ctx, tx, targetUserID, mode, td, tr)
		if err != nil {
			return nil, err
		}
		loaded[td.name] = n
	}
	return manifest, nil
}

func validateRawTarName(name string) error {
	if name == "" || strings.ContainsRune(name, '\x00') || strings.Contains(name, "\\") || strings.HasPrefix(name, "/") {
		return domain.NewError(domain.ErrKindValidationFailed, "backup.Import", fmt.Sprintf("unsafe tar entry %q", name), domain.ErrValidationFailed)
	}
	if hasParentSegment(name) {
		return domain.NewError(domain.ErrKindValidationFailed, "backup.Import", fmt.Sprintf("unsafe tar entry %q", name), domain.ErrValidationFailed)
	}
	return nil
}

type jsonlCopySource struct {
	scanner      *bufio.Scanner
	td           tableDef
	targetUserID int64
	vals         []any
	count        int64
	err          error
}

func (s *jsonlCopySource) Next() bool {
	for s.scanner.Scan() {
		line := bytes.TrimSpace(s.scanner.Bytes())
		if len(line) == 0 {
			continue
		}
		vals, err := decodeRowValues(line, s.td, s.targetUserID)
		if err != nil {
			s.err = err
			return false
		}
		s.vals = vals
		s.count++
		return true
	}
	if err := s.scanner.Err(); err != nil {
		s.err = fmt.Errorf("scan jsonl %s: %w", s.td.name, err)
	}
	return false
}

func (s *jsonlCopySource) Values() ([]any, error) {
	return s.vals, nil
}

func (s *jsonlCopySource) Err() error {
	return s.err
}

func loadTableJSONL(ctx context.Context, tx pgx.Tx, targetUserID int64, mode string, td tableDef, r io.Reader) (int64, error) {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 0, 64*1024), maxJSONLLineBytes)

	if mode == ModeReplace {
		src := &jsonlCopySource{
			scanner:      scanner,
			td:           td,
			targetUserID: targetUserID,
		}
		if _, err := tx.CopyFrom(ctx, pgx.Identifier{td.name}, td.columns, src); err != nil {
			return 0, domain.NewError(domain.ErrKindTransport, "backup.Import", fmt.Sprintf("copy %s", td.name), err)
		}
		if src.err != nil {
			return 0, src.err
		}
		return src.count, nil
	}

	sql := upsertSQL(td)
	batch := &pgx.Batch{}
	var count int64
	flush := func() error {
		if batch.Len() == 0 {
			return nil
		}
		br := tx.SendBatch(ctx, batch)
		for range batch.Len() {
			if _, err := br.Exec(); err != nil {
				if closeErr := br.Close(); closeErr != nil {
					err = errors.Join(err, closeErr)
				}
				return domain.NewError(domain.ErrKindTransport, "backup.Import", fmt.Sprintf("upsert %s", td.name), err)
			}
		}
		if err := br.Close(); err != nil {
			return domain.NewError(domain.ErrKindTransport, "backup.Import", fmt.Sprintf("close batch %s", td.name), err)
		}
		batch = &pgx.Batch{}
		return nil
	}

	for scanner.Scan() {
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 {
			continue
		}
		vals, err := decodeRowValues(line, td, targetUserID)
		if err != nil {
			return 0, err
		}
		batch.Queue(sql, vals...)
		count++
		if batch.Len() >= mergeBatchSize {
			if err := flush(); err != nil {
				return 0, err
			}
		}
	}
	if err := scanner.Err(); err != nil {
		return 0, fmt.Errorf("scan jsonl %s: %w", td.name, err)
	}
	if err := flush(); err != nil {
		return 0, err
	}
	return count, nil
}

type jsonArrayCopySource struct {
	dec          *json.Decoder
	td           tableDef
	targetUserID int64
	vals         []any
	count        int64
	err          error
}

func (s *jsonArrayCopySource) Next() bool {
	if !s.dec.More() {
		return false
	}
	var raw json.RawMessage
	if err := s.dec.Decode(&raw); err != nil {
		s.err = domain.NewError(domain.ErrKindValidationFailed, "backup.Import", fmt.Sprintf("decode %s row", s.td.name), err)
		return false
	}
	vals, err := decodeRowValues(raw, s.td, s.targetUserID)
	if err != nil {
		s.err = err
		return false
	}
	s.vals = vals
	s.count++
	return true
}

func (s *jsonArrayCopySource) Values() ([]any, error) {
	return s.vals, nil
}

func (s *jsonArrayCopySource) Err() error {
	return s.err
}

func importJSON(ctx context.Context, tx pgx.Tx, targetUserID int64, mode string, r io.Reader, loaded map[string]int64) (*Manifest, error) {
	capped := &byteCapReader{r: r, max: maxJSONBackupBytes}
	dec := json.NewDecoder(capped)
	tok, err := dec.Token()
	if err != nil {
		return nil, domain.NewError(domain.ErrKindValidationFailed, "backup.Import", "invalid json backup", err)
	}
	if delim, ok := tok.(json.Delim); !ok || delim != '{' {
		return nil, domain.NewError(domain.ErrKindValidationFailed, "backup.Import", "expected top-level JSON object", domain.ErrValidationFailed)
	}

	var manifest *Manifest
	seenTables := make(map[string]bool, len(userTables))
	for dec.More() {
		keyTok, err := dec.Token()
		if err != nil {
			return nil, domain.NewError(domain.ErrKindValidationFailed, "backup.Import", "read top-level key", err)
		}
		key, ok := keyTok.(string)
		if !ok {
			return nil, domain.NewError(domain.ErrKindValidationFailed, "backup.Import", "expected string key", domain.ErrValidationFailed)
		}
		switch key {
		case "manifest":
			var m Manifest
			if err := dec.Decode(&m); err != nil {
				return nil, domain.NewError(domain.ErrKindValidationFailed, "backup.Import", "invalid json manifest", err)
			}
			manifest = &m
		case "tables":
			if err := streamJSONTables(ctx, dec, tx, targetUserID, mode, seenTables, loaded); err != nil {
				return nil, err
			}
		default:
			var skip json.RawMessage
			if err := dec.Decode(&skip); err != nil {
				return nil, domain.NewError(domain.ErrKindValidationFailed, "backup.Import", fmt.Sprintf("skip unknown field %q", key), err)
			}
		}
	}
	if _, err := dec.Token(); err != nil {
		return nil, domain.NewError(domain.ErrKindValidationFailed, "backup.Import", "unterminated json backup object", err)
	}
	return manifest, nil
}

func streamJSONTables(ctx context.Context, dec *json.Decoder, tx pgx.Tx, targetUserID int64, mode string, seen map[string]bool, loaded map[string]int64) error {
	tok, err := dec.Token()
	if err != nil {
		return domain.NewError(domain.ErrKindValidationFailed, "backup.Import", "read tables object", err)
	}
	if delim, ok := tok.(json.Delim); !ok || delim != '{' {
		return domain.NewError(domain.ErrKindValidationFailed, "backup.Import", "expected tables object", domain.ErrValidationFailed)
	}
	for dec.More() {
		nameTok, err := dec.Token()
		if err != nil {
			return domain.NewError(domain.ErrKindValidationFailed, "backup.Import", "read table key", err)
		}
		name, ok := nameTok.(string)
		if !ok {
			return domain.NewError(domain.ErrKindValidationFailed, "backup.Import", "expected table name string", domain.ErrValidationFailed)
		}
		td, known := tableByName(name)
		if !known {
			return domain.NewError(domain.ErrKindValidationFailed, "backup.Import", fmt.Sprintf("unknown table %q", name), domain.ErrValidationFailed)
		}
		if seen[td.name] {
			return domain.NewError(domain.ErrKindValidationFailed, "backup.Import", fmt.Sprintf("duplicate table %q", td.name), domain.ErrValidationFailed)
		}
		seen[td.name] = true

		arrTok, err := dec.Token()
		if err != nil {
			return domain.NewError(domain.ErrKindValidationFailed, "backup.Import", fmt.Sprintf("read %s array", td.name), err)
		}
		if delim, ok := arrTok.(json.Delim); !ok || delim != '[' {
			return domain.NewError(domain.ErrKindValidationFailed, "backup.Import", fmt.Sprintf("expected array for table %q", td.name), domain.ErrValidationFailed)
		}

		if mode == ModeReplace {
			src := &jsonArrayCopySource{
				dec:          dec,
				td:           td,
				targetUserID: targetUserID,
			}
			if _, err := tx.CopyFrom(ctx, pgx.Identifier{td.name}, td.columns, src); err != nil {
				return domain.NewError(domain.ErrKindTransport, "backup.Import", fmt.Sprintf("copy %s", td.name), err)
			}
			if src.err != nil {
				return src.err
			}
			loaded[td.name] = src.count
		} else {
			sql := upsertSQL(td)
			batch := &pgx.Batch{}
			var count int64
			flush := func() error {
				if batch.Len() == 0 {
					return nil
				}
				br := tx.SendBatch(ctx, batch)
				for range batch.Len() {
					if _, err := br.Exec(); err != nil {
						if closeErr := br.Close(); closeErr != nil {
							err = errors.Join(err, closeErr)
						}
						return domain.NewError(domain.ErrKindTransport, "backup.Import", fmt.Sprintf("upsert %s", td.name), err)
					}
				}
				if err := br.Close(); err != nil {
					return domain.NewError(domain.ErrKindTransport, "backup.Import", fmt.Sprintf("close batch %s", td.name), err)
				}
				batch = &pgx.Batch{}
				return nil
			}
			for dec.More() {
				var raw json.RawMessage
				if err := dec.Decode(&raw); err != nil {
					return domain.NewError(domain.ErrKindValidationFailed, "backup.Import", fmt.Sprintf("decode %s row", td.name), err)
				}
				vals, err := decodeRowValues(raw, td, targetUserID)
				if err != nil {
					return err
				}
				batch.Queue(sql, vals...)
				count++
				if batch.Len() >= mergeBatchSize {
					if err := flush(); err != nil {
						return err
					}
				}
			}
			if err := flush(); err != nil {
				return err
			}
			loaded[td.name] = count
		}
		if _, err := dec.Token(); err != nil {
			return domain.NewError(domain.ErrKindValidationFailed, "backup.Import", fmt.Sprintf("unterminated array for table %q", td.name), err)
		}
	}
	if _, err := dec.Token(); err != nil {
		return domain.NewError(domain.ErrKindValidationFailed, "backup.Import", "unterminated tables object", err)
	}
	return nil
}

func decodeRowValues(raw []byte, td tableDef, targetUserID int64) ([]any, error) {
	var m map[string]any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&m); err != nil {
		return nil, domain.NewError(domain.ErrKindValidationFailed, "backup.Import", fmt.Sprintf("decode %s row", td.name), err)
	}
	vals := make([]any, len(td.columns))
	for i, col := range td.columns {
		if col == "user_id" {
			// Always bind imported rows to the target user slug so cross-user restore is safe.
			vals[i] = targetUserID
			continue
		}
		v, ok := m[col]
		if !ok || v == nil {
			// Backfill added NOT NULL columns when restoring older backup snapshots.
			if td.name == "ai_calls" && col == "is_local" {
				vals[i] = false
				continue
			}
			vals[i] = nil
			continue
		}
		switch typed := v.(type) {
		case json.Number:
			if i64, err := typed.Int64(); err == nil {
				vals[i] = i64
			} else if f64, err := typed.Float64(); err == nil {
				vals[i] = f64
			} else {
				vals[i] = typed.String()
			}
		case string:
			if isTimestampColumn(col) {
				if ts, err := time.Parse(time.RFC3339Nano, typed); err == nil {
					vals[i] = ts
					continue
				}
			}
			vals[i] = typed
		case map[string]any, []any:
			b, err := json.Marshal(typed)
			if err != nil {
				return nil, fmt.Errorf("re-marshal jsonb column %s.%s: %w", td.name, col, err)
			}
			vals[i] = b
		default:
			vals[i] = typed
		}
	}
	return vals, nil
}

// pgx.CopyFrom uses binary wire format, which requires time.Time rather than
// RFC3339 strings for timestamptz columns.
func isTimestampColumn(col string) bool {
	return strings.HasSuffix(col, "_at") || col == "cooldown_until"
}

func upsertSQL(td tableDef) string {
	placeholders := make([]string, len(td.columns))
	updates := make([]string, 0, len(td.columns))
	pkSet := make(map[string]bool, len(td.pkCols))
	for _, pk := range td.pkCols {
		pkSet[pk] = true
	}
	for i, col := range td.columns {
		placeholders[i] = fmt.Sprintf("$%d", i+1)
		if !pkSet[col] {
			updates = append(updates, fmt.Sprintf("%s = EXCLUDED.%s", col, col))
		}
	}
	return fmt.Sprintf(
		"INSERT INTO %s (%s) VALUES (%s) ON CONFLICT (%s) DO UPDATE SET %s",
		td.name,
		strings.Join(td.columns, ", "),
		strings.Join(placeholders, ", "),
		strings.Join(td.pkCols, ", "),
		strings.Join(updates, ", "),
	)
}

func hasParentSegment(p string) bool {
	for _, seg := range strings.Split(p, "/") {
		if seg == ".." {
			return true
		}
	}
	return false
}
