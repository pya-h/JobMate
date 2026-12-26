package backup_test

import (
	"bytes"
	"context"
	"os"
	"testing"
	"time"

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
		TokensIn:   12,
		TokensOut:  6,
		LatencyMs:  40,
		Outcome:    "ok",
	}); err != nil {
		t.Fatalf("RecordAICall: %v", err)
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

	for _, format := range []string{backup.FormatTarZst, backup.FormatJSON} {
		var buf bytes.Buffer
		if _, err := backup.Export(ctx, st.Pool(), user.ID, user.Slug, format, ver, &buf); err != nil {
			t.Fatalf("Export(%s): %v", format, err)
		}

		for _, tbl := range []string{"memory_entries", "pending_questions", "proud_projects", "solved_problems", "ai_calls", "quota_ledger"} {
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
}
