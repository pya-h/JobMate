package backup_test

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"os"
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"

	"github.com/pya-h/JobMate/internal/domain"
	"github.com/pya-h/JobMate/internal/ports"
	"github.com/pya-h/JobMate/internal/store"
	"github.com/pya-h/JobMate/internal/store/backup"
	"github.com/pya-h/JobMate/internal/testkit"
)

func TestMain(m *testing.M) {
	testkit.VerifyNoLeaks(m)
}

func TestBackupRoundTripTarZstAndJSON(t *testing.T) {
	dsn := os.Getenv("JOBMATE_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("JOBMATE_TEST_DATABASE_URL not set; skipping live Postgres backup test")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	st, err := store.OpenPostgres(ctx, dsn, 4)
	if err != nil {
		t.Fatalf("OpenPostgres: %v", err)
	}
	defer st.Close()

	ver, err := st.Migrate(ctx)
	if err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	user, err := st.EnsureUser(ctx, "backup-smoke")
	if err != nil {
		t.Fatalf("EnsureUser: %v", err)
	}

	if err := st.UpsertMemoryEntry(ctx, user.ID, ports.MemoryEntry{
		ID:         "mem-1",
		Kind:       "answer_bank",
		Title:      "Why distributed systems?",
		Body:       "I enjoy designing resilient PostgreSQL and Go pipelines.",
		Tags:       []string{"go", "postgres"},
		SourceRef:  "kb:answer-bank.md",
		Confidence: 1.0,
	}); err != nil {
		t.Fatalf("UpsertMemoryEntry: %v", err)
	}
	if err := st.UpsertPendingQuestion(ctx, user.ID, ports.PendingQuestion{
		ID:          "q-1",
		Question:    "Preferred timezone overlap?",
		Status:      "pending",
		PersistToKB: true,
	}); err != nil {
		t.Fatalf("UpsertPendingQuestion: %v", err)
	}
	if err := st.UpsertProudProject(ctx, user.ID, domain.ProudProject{
		ID:      "pp-1",
		Title:   "StreamQueue",
		RepoURL: "https://github.com/example/streamqueue",
		Summary: "Bounded Go queue",
		Stack:   []string{"Go", "PostgreSQL"},
		Status:  domain.ItemConfirmed,
	}, `"etag-1"`); err != nil {
		t.Fatalf("UpsertProudProject: %v", err)
	}
	if err := st.UpsertSolvedProblem(ctx, user.ID, domain.SolvedProblem{
		ID:                   "sp-1",
		Title:                "Deadlock fix",
		ProjectRef:           "example/streamqueue",
		CommitSHA:            "abc1234",
		Symptom:              "Hung shutdown",
		RootCause:            "Nested mutex",
		SolutionAndTradeoffs: "Ordered lock acquisition",
		Tags:                 []string{"deadlock"},
		Status:               domain.ItemConfirmed,
	}); err != nil {
		t.Fatalf("UpsertSolvedProblem: %v", err)
	}
	if err := st.RecordAICall(ctx, user.ID, ports.AICallRecord{
		ID:         "call-1",
		RunID:      "run-1",
		PromptHash: "hash-1",
		Tier:       "T1_NANO",
		Provider:   "strata",
		Model:      "qwen",
		IsLocal:    true,
		TokensIn:   12,
		TokensOut:  6,
		LatencyMs:  40,
		Outcome:    "ok",
	}); err != nil {
		t.Fatalf("RecordAICall: %v", err)
	}
	if err := st.UpsertSource(ctx, user.ID, ports.SourceRecord{
		ID:               "src-1",
		Name:             "Demo Board",
		Origin:           "user",
		Adapter:          "rss_atom",
		EndpointURL:      "https://example.test/jobs.xml",
		RefreshIntervalS: 3600,
		HealthScore:      1.0,
		Status:           "active",
	}); err != nil {
		t.Fatalf("UpsertSource: %v", err)
	}
	if err := st.UpsertJob(ctx, user.ID, domain.NormalizedJob{
		CanonicalID:     "job-1",
		Title:           "Go Engineer",
		NormalizedTitle: "go engineer",
		Company:         "Acme",
		CompanySlug:     "acme",
		ApplyURL:        "https://example.test/jobs/1",
		FirstSeenAt:     time.Now().UTC(),
		LastSeenAt:      time.Now().UTC(),
	}); err != nil {
		t.Fatalf("UpsertJob: %v", err)
	}
	if err := st.UpsertEvaluation(ctx, user.ID, domain.EvaluationResult{
		JobID:             "job-1",
		Track:             domain.TrackPrimary,
		HardFilterPassed:  true,
		EligibilityStatus: domain.EligibilityEligible,
		ScoreTotal:        88.5,
		EvaluatedAt:       time.Now().UTC(),
	}); err != nil {
		t.Fatalf("UpsertEvaluation: %v", err)
	}
	if err := st.UpsertCompanyBrief(ctx, user.ID, domain.CompanyIntelBrief{
		CompanySlug:  "acme",
		ResearchedAt: time.Now().UTC(),
		TTLExpiresAt: time.Now().UTC().Add(24 * time.Hour),
	}); err != nil {
		t.Fatalf("UpsertCompanyBrief: %v", err)
	}
	if err := st.UpsertApplication(ctx, user.ID, domain.ApplicationRecord{
		JobID:        "job-1",
		Slug:         "acme-go-1",
		State:        domain.StateReadyPending,
		Channel:      domain.ChannelManual,
		DiscoveredAt: time.Now().UTC(),
		UpdatedAt:    time.Now().UTC(),
		Outcome:      domain.OutcomePending,
	}); err != nil {
		t.Fatalf("UpsertApplication: %v", err)
	}
	if err := st.UpsertLearnedAITell(ctx, user.ID, ports.LearnedAITell{
		ID:          "tell-1",
		Pattern:     "synergistic",
		Kind:        "word",
		SourceModel: "test",
		HitCount:    2,
		Active:      true,
	}); err != nil {
		t.Fatalf("UpsertLearnedAITell: %v", err)
	}
	if err := st.InsertHumanizerEvent(ctx, user.ID, ports.HumanizerEvent{
		ID:         "hev-1",
		DocKind:    "resume",
		Model:      "test",
		BeforeText: "before",
		AfterText:  "after",
		RulesHit:   []string{"em_dash"},
	}); err != nil {
		t.Fatalf("InsertHumanizerEvent: %v", err)
	}
	pcExp := time.Now().UTC().Add(time.Hour)
	if err := st.PromptCachePut(ctx, user.ID, ports.PromptCacheEntry{
		PromptHash: "pc-1",
		Provider:   "strata",
		Model:      "qwen",
		Response:   "cached",
		TokensIn:   4,
		TokensOut:  2,
		ExpiresAt:  &pcExp,
	}); err != nil {
		t.Fatalf("PromptCachePut: %v", err)
	}
	if err := st.UpsertFormTemplate(ctx, user.ID, ports.FormTemplate{
		VendorKey:    "vendor:greenhouse",
		TemplateJSON: map[string]any{"fields": 3},
		UpdatedAt:    time.Now().UTC(),
	}); err != nil {
		t.Fatalf("UpsertFormTemplate: %v", err)
	}
	if err := st.UpsertRegistryPack(ctx, user.ID, ports.RegistryPackRecord{
		PackID:    "pack-1",
		Version:   "1.0.0",
		Checksum:  "abc123",
		SourceURL: "https://example.test/pack.json",
		AppliedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatalf("UpsertRegistryPack: %v", err)
	}
	cd := time.Now().UTC().Add(5 * time.Minute)
	rs := time.Now().UTC().Add(6 * time.Hour)
	if err := st.UpsertQuotaLedger(ctx, user.ID, ports.QuotaLedgerEntry{
		Provider:      "groq",
		Model:         "free-m",
		RPDUsedToday:  3,
		TokensUsedDay: 120,
		CooldownUntil: &cd,
		ResetAt:       &rs,
	}); err != nil {
		t.Fatalf("UpsertQuotaLedger: %v", err)
	}

	beforeCounts, err := backup.RowCounts(ctx, st.Pool(), user.ID)
	if err != nil {
		t.Fatalf("RowCounts before: %v", err)
	}

	// Confirm every single user table has data before export.
	if len(beforeCounts) != 16 {
		t.Fatalf("expected 16 backup tables, got %d", len(beforeCounts))
	}
	for tbl, cnt := range beforeCounts {
		if cnt < 1 {
			t.Fatalf("table %s expected >= 1 seeded row, got %d", tbl, cnt)
		}
	}

	// Ensure a second user stays completely isolated on replace import.
	otherUser, err := st.EnsureUser(ctx, "backup-other")
	if err != nil {
		t.Fatalf("EnsureUser other: %v", err)
	}
	if err := st.UpsertMemoryEntry(ctx, otherUser.ID, ports.MemoryEntry{
		ID:         "other-mem",
		Kind:       "answer_bank",
		Title:      "Other",
		Body:       "Other user secret",
		Confidence: 1.0,
	}); err != nil {
		t.Fatal(err)
	}

	for _, format := range []string{backup.FormatTarZst, backup.FormatJSON} {
		var buf bytes.Buffer
		if _, err := backup.Export(ctx, st.Pool(), user.ID, user.Slug, format, ver, &buf); err != nil {
			t.Fatalf("Export(%s): %v", format, err)
		}

		for tbl := range beforeCounts {
			if _, err := st.Pool().Exec(ctx, "DELETE FROM "+tbl+" WHERE user_id = $1", user.ID); err != nil {
				t.Fatal(err)
			}
		}

		if _, err := backup.Import(ctx, st.Pool(), user.ID, user.Slug, format, backup.ModeReplace, bytes.NewReader(buf.Bytes())); err != nil {
			t.Fatalf("Import(%s replace): %v", format, err)
		}
		afterCounts, err := backup.RowCounts(ctx, st.Pool(), user.ID)
		if err != nil {
			t.Fatalf("RowCounts after(%s): %v", format, err)
		}
		for table, want := range beforeCounts {
			if got := afterCounts[table]; got != want {
				t.Errorf("format=%s table=%s rows=%d want=%d", format, table, got, want)
			}
		}
		// Verify ai_calls.is_local survived round-trip.
		var isLocal bool
		if err := st.Pool().QueryRow(ctx, "SELECT is_local FROM ai_calls WHERE user_id = $1 AND id = 'call-1'", user.ID).Scan(&isLocal); err != nil || !isLocal {
			t.Fatalf("format=%s expected ai_calls.is_local=true, got %v err=%v", format, isLocal, err)
		}
		// Verify other user's row was untouched.
		var otherCnt int
		if err := st.Pool().QueryRow(ctx, "SELECT count(*) FROM memory_entries WHERE user_id = $1", otherUser.ID).Scan(&otherCnt); err != nil || otherCnt != 1 {
			t.Fatalf("format=%s cross-user isolation broken: count=%d err=%v", format, otherCnt, err)
		}

		// Confirm tsvector generated column rebuilt and full-text search works.
		hits, err := st.SearchMemory(ctx, user.ID, "answer_bank", "PostgreSQL", 5)
		if err != nil || len(hits) != 1 {
			t.Fatalf("SearchMemory after restore(%s): hits=%v err=%v", format, hits, err)
		}

		// Merge mode must stay idempotent.
		if _, err := backup.Import(ctx, st.Pool(), user.ID, user.Slug, format, backup.ModeMerge, bytes.NewReader(buf.Bytes())); err != nil {
			t.Fatalf("Import(%s merge): %v", format, err)
		}
	}

	// Verify v2 JSON backup without ai_calls.is_local backfills to false cleanly.
	v2JSON := `{"manifest":{"schema_version":2,"user_slug":"backup-smoke","format":"json","exported_at":"2026-01-01T00:00:00Z","tables":{"ai_calls":1}},"tables":{"ai_calls":[{"id":"call-v2","user_id":999,"run_id":"r","prompt_hash":"h","tier":"T1_NANO","provider":"openrouter","model":"free","tokens_in":5,"tokens_out":2,"latency_ms":10,"outcome":"ok","error_kind":"","created_at":"2026-01-01T00:00:00Z"}]}}`
	if _, err := backup.Import(ctx, st.Pool(), user.ID, user.Slug, backup.FormatJSON, backup.ModeMerge, bytes.NewBufferString(v2JSON)); err != nil {
		t.Fatalf("Import v2 backfill JSON: %v", err)
	}
	var v2Local bool
	if err := st.Pool().QueryRow(ctx, "SELECT is_local FROM ai_calls WHERE user_id = $1 AND id = 'call-v2'", user.ID).Scan(&v2Local); err != nil || v2Local {
		t.Fatalf("expected v2 backfill is_local=false, got %v err=%v", v2Local, err)
	}

	// Negative tar.zst checks: traversal entry, duplicate entry, missing manifest, bad manifest count.
	makeTarZst := func(entries []struct{ name, body string }) []byte {
		var raw bytes.Buffer
		zw, err := zstd.NewWriter(&raw)
		if err != nil {
			t.Fatal(err)
		}
		tw := tar.NewWriter(zw)
		for _, e := range entries {
			if err := tw.WriteHeader(&tar.Header{Name: e.name, Mode: 0o600, Size: int64(len(e.body)), Typeflag: tar.TypeReg}); err != nil {
				t.Fatal(err)
			}
			if _, err := tw.Write([]byte(e.body)); err != nil {
				t.Fatal(err)
			}
		}
		if err := tw.Close(); err != nil {
			t.Fatal(err)
		}
		if err := zw.Close(); err != nil {
			t.Fatal(err)
		}
		return raw.Bytes()
	}
	manifestBytes, _ := json.Marshal(backup.Manifest{
		SchemaVersion: ver,
		UserSlug:      user.Slug,
		Format:        backup.FormatTarZst,
		ExportedAt:    time.Now().UTC(),
		Tables:        map[string]int64{"sources": 0},
	})
	badCases := []struct {
		name string
		data []byte
	}{
		{"traversal", makeTarZst([]struct{ name, body string }{{"../evil.jsonl", ""}, {"manifest.json", string(manifestBytes)}})},
		{"duplicate table", makeTarZst([]struct{ name, body string }{{"manifest.json", string(manifestBytes)}, {"tables/sources.jsonl", ""}, {"tables/sources.jsonl", ""}})},
		{"missing manifest", makeTarZst([]struct{ name, body string }{{"tables/sources.jsonl", ""}})},
		{"bad manifest count", makeTarZst([]struct{ name, body string }{{"manifest.json", `{"schema_version":3,"user_slug":"x","format":"tar.zst","tables":{"sources":5}}`}, {"tables/sources.jsonl", ""}})},
	}
	for _, tc := range badCases {
		if _, err := backup.Import(ctx, st.Pool(), user.ID, user.Slug, backup.FormatTarZst, backup.ModeMerge, bytes.NewReader(tc.data)); !domain.IsKind(err, domain.ErrKindValidationFailed) {
			t.Fatalf("%s: expected ValidationFailed, got %v", tc.name, err)
		}
	}

	// Empty JSON replace must be rejected rather than wiping existing rows.
	if _, err := backup.Import(ctx, st.Pool(), user.ID, user.Slug, backup.FormatJSON, backup.ModeReplace, bytes.NewBufferString(`{"manifest":{"schema_version":3,"user_slug":"backup-smoke","format":"json","tables":{}},"tables":{}}`)); !domain.IsKind(err, domain.ErrKindValidationFailed) {
		t.Fatalf("empty replace: expected ValidationFailed, got %v", err)
	}
}
