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

	// Guard against oversized JSONL lines during archive import.
	maxJSONLLineBytes = 16 * 1024 * 1024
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
		columns: []string{"id", "user_id", "run_id", "prompt_hash", "tier", "provider", "model", "tokens_in", "tokens_out", "latency_ms", "outcome", "error_kind", "created_at"},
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

func RowCounts(ctx context.Context, pool *pgxpool.Pool, userID int64) (map[string]int64, error) {
	counts := make(map[string]int64, len(userTables))
	for _, td := range userTables {
		var n int64
		q := fmt.Sprintf("SELECT count(*) FROM %s WHERE user_id = $1", td.name)
		if err := pool.QueryRow(ctx, q, userID).Scan(&n); err != nil {
			return nil, domain.NewError(domain.ErrKindTransport, "backup.RowCounts", td.name, err)
		}
		counts[td.name] = n
	}
	return counts, nil
}

// Export writes a user's complete PostgreSQL state in streaming .tar.zst JSONL
// (default) or readable .json format.
func Export(ctx context.Context, pool *pgxpool.Pool, userID int64, userSlug, format string, schemaVersion int, w io.Writer) (Manifest, error) {
	if format == "" {
		format = FormatTarZst
	}
	counts, err := RowCounts(ctx, pool, userID)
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
		if err := exportTarZst(ctx, pool, userID, manifest, w); err != nil {
			return Manifest{}, err
		}
		return manifest, nil
	case FormatJSON:
		if err := exportJSON(ctx, pool, userID, manifest, w); err != nil {
			return Manifest{}, err
		}
		return manifest, nil
	default:
		return Manifest{}, domain.NewError(domain.ErrKindValidationFailed, "backup.Export", fmt.Sprintf("unsupported format %q", format), domain.ErrValidationFailed)
	}
}

func exportTarZst(ctx context.Context, pool *pgxpool.Pool, userID int64, manifest Manifest, w io.Writer) (retErr error) {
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
		if err := writeTarStreamedTable(ctx, pool, userID, tw, td); err != nil {
			return err
		}
	}
	return nil
}

// writeTarStreamedTable spools one table's JSONL to a temp file so tar.Header.Size
// is exact without holding large tables in memory.
func writeTarStreamedTable(ctx context.Context, pool *pgxpool.Pool, userID int64, tw *tar.Writer, td tableDef) (retErr error) {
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

	if err := streamTableJSONL(ctx, pool, userID, td, tmp); err != nil {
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

func streamTableJSONL(ctx context.Context, pool *pgxpool.Pool, userID int64, td tableDef, w io.Writer) error {
	q := fmt.Sprintf("SELECT row_to_json(t)::text FROM (SELECT %s FROM %s WHERE user_id = $1) t", strings.Join(td.columns, ", "), td.name)
	rows, err := pool.Query(ctx, q, userID)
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

func exportJSON(ctx context.Context, pool *pgxpool.Pool, userID int64, manifest Manifest, w io.Writer) error {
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
		q := fmt.Sprintf("SELECT row_to_json(t)::text FROM (SELECT %s FROM %s WHERE user_id = $1) t", strings.Join(td.columns, ", "), td.name)
		rows, err := pool.Query(ctx, q, userID)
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
// Replace mode clears target user rows and bulk-loads via pgx.CopyFrom.
// Merge mode upserts each row via ON CONFLICT without deleting unrelated rows.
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

	tx, err := pool.Begin(ctx)
	if err != nil {
		return ImportSummary{}, domain.NewError(domain.ErrKindTransport, "backup.Import", "begin transaction", err)
	}
	defer func() {
		if rbErr := tx.Rollback(ctx); rbErr != nil && !errors.Is(rbErr, pgx.ErrTxClosed) && retErr == nil {
			retErr = domain.NewError(domain.ErrKindTransport, "backup.Import", "rollback transaction", rbErr)
		}
	}()

	if mode == ModeReplace {
		for i := len(userTables) - 1; i >= 0; i-- {
			q := fmt.Sprintf("DELETE FROM %s WHERE user_id = $1", userTables[i].name)
			if _, err := tx.Exec(ctx, q, targetUserID); err != nil {
				return ImportSummary{}, domain.NewError(domain.ErrKindTransport, "backup.Import", fmt.Sprintf("clear %s", userTables[i].name), err)
			}
		}
	}

	loaded := make(map[string]int64, len(userTables))
	switch format {
	case FormatTarZst:
		if err := importTarZst(ctx, tx, targetUserID, mode, r, loaded); err != nil {
			return ImportSummary{}, err
		}
	case FormatJSON:
		if err := importJSON(ctx, tx, targetUserID, mode, r, loaded); err != nil {
			return ImportSummary{}, err
		}
	default:
		return ImportSummary{}, domain.NewError(domain.ErrKindValidationFailed, "backup.Import", fmt.Sprintf("unsupported format %q", format), domain.ErrValidationFailed)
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

func importTarZst(ctx context.Context, tx pgx.Tx, targetUserID int64, mode string, r io.Reader, loaded map[string]int64) error {
	zr, err := zstd.NewReader(r)
	if err != nil {
		return domain.NewError(domain.ErrKindValidationFailed, "backup.Import", "invalid zstd stream", err)
	}
	defer zr.Close()

	tr := tar.NewReader(zr)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return domain.NewError(domain.ErrKindValidationFailed, "backup.Import", "corrupt tar stream", err)
		}
		clean := path.Clean(hdr.Name)
		if strings.HasPrefix(clean, "/") || hasParentSegment(clean) {
			return domain.NewError(domain.ErrKindValidationFailed, "backup.Import", fmt.Sprintf("unsafe tar entry %q", hdr.Name), domain.ErrValidationFailed)
		}
		if clean == "manifest.json" || !strings.HasPrefix(clean, "tables/") || !strings.HasSuffix(clean, ".jsonl") {
			continue
		}
		name := strings.TrimSuffix(strings.TrimPrefix(clean, "tables/"), ".jsonl")
		td, ok := tableByName(name)
		if !ok {
			return domain.NewError(domain.ErrKindValidationFailed, "backup.Import", fmt.Sprintf("unknown table %q", name), domain.ErrValidationFailed)
		}
		n, err := loadTableJSONL(ctx, tx, targetUserID, mode, td, tr)
		if err != nil {
			return err
		}
		loaded[td.name] = n
	}
	return nil
}

func loadTableJSONL(ctx context.Context, tx pgx.Tx, targetUserID int64, mode string, td tableDef, r io.Reader) (int64, error) {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 0, 64*1024), maxJSONLLineBytes)

	var rowsData [][]any
	var count int64
	for scanner.Scan() {
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 {
			continue
		}
		vals, err := decodeRowValues(line, td, targetUserID)
		if err != nil {
			return 0, err
		}
		if mode == ModeReplace {
			rowsData = append(rowsData, vals)
		} else {
			if err := upsertRow(ctx, tx, td, vals); err != nil {
				return 0, err
			}
		}
		count++
	}
	if err := scanner.Err(); err != nil {
		return 0, fmt.Errorf("scan jsonl %s: %w", td.name, err)
	}
	if mode == ModeReplace && len(rowsData) > 0 {
		if _, err := tx.CopyFrom(ctx, pgx.Identifier{td.name}, td.columns, pgx.CopyFromRows(rowsData)); err != nil {
			return 0, domain.NewError(domain.ErrKindTransport, "backup.Import", fmt.Sprintf("copy %s", td.name), err)
		}
	}
	return count, nil
}

func importJSON(ctx context.Context, tx pgx.Tx, targetUserID int64, mode string, r io.Reader, loaded map[string]int64) error {
	var doc struct {
		Manifest Manifest                     `json:"manifest"`
		Tables   map[string][]json.RawMessage `json:"tables"`
	}
	if err := json.NewDecoder(r).Decode(&doc); err != nil {
		return domain.NewError(domain.ErrKindValidationFailed, "backup.Import", "invalid json backup", err)
	}
	for _, td := range userTables {
		rawRows, ok := doc.Tables[td.name]
		if !ok || len(rawRows) == 0 {
			continue
		}
		var rowsData [][]any
		for _, raw := range rawRows {
			vals, err := decodeRowValues(raw, td, targetUserID)
			if err != nil {
				return err
			}
			if mode == ModeReplace {
				rowsData = append(rowsData, vals)
			} else {
				if err := upsertRow(ctx, tx, td, vals); err != nil {
					return err
				}
			}
		}
		if mode == ModeReplace && len(rowsData) > 0 {
			if _, err := tx.CopyFrom(ctx, pgx.Identifier{td.name}, td.columns, pgx.CopyFromRows(rowsData)); err != nil {
				return domain.NewError(domain.ErrKindTransport, "backup.Import", fmt.Sprintf("copy %s", td.name), err)
			}
		}
		loaded[td.name] = int64(len(rawRows))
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

func upsertRow(ctx context.Context, tx pgx.Tx, td tableDef, vals []any) error {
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
	q := fmt.Sprintf(
		"INSERT INTO %s (%s) VALUES (%s) ON CONFLICT (%s) DO UPDATE SET %s",
		td.name,
		strings.Join(td.columns, ", "),
		strings.Join(placeholders, ", "),
		strings.Join(td.pkCols, ", "),
		strings.Join(updates, ", "),
	)
	if _, err := tx.Exec(ctx, q, vals...); err != nil {
		return domain.NewError(domain.ErrKindTransport, "backup.Import", fmt.Sprintf("upsert %s", td.name), err)
	}
	return nil
}

func hasParentSegment(p string) bool {
	for _, seg := range strings.Split(p, "/") {
		if seg == ".." {
			return true
		}
	}
	return false
}
