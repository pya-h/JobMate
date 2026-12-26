package store

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/pya-h/JobMate/internal/domain"
	"github.com/pya-h/JobMate/internal/ports"
	"github.com/pya-h/JobMate/internal/testkit"
)

func TestMain(m *testing.M) {
	testkit.VerifyNoLeaks(m)
}

func TestLoadMigrationsParsesAndOrders(t *testing.T) {
	migs, err := loadMigrations()
	if err != nil {
		t.Fatalf("loadMigrations: %v", err)
	}
	if len(migs) == 0 {
		t.Fatalf("expected at least one embedded migration")
	}
	if migs[0].version != 1 {
		t.Fatalf("first migration version = %d, want 1", migs[0].version)
	}
}

func TestPostgresLifecycleAndLocks(t *testing.T) {
	dsn := os.Getenv("JOBMATE_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("JOBMATE_TEST_DATABASE_URL not set; skipping live Postgres integration test")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	st, err := OpenPostgres(ctx, dsn, 4)
	if err != nil {
		t.Fatalf("OpenPostgres: %v", err)
	}
	defer st.Close()

	ver, err := st.Migrate(ctx)
	if err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	if ver < 1 {
		t.Fatalf("got schema version %d, want >= 1", ver)
	}

	// Idempotent second run.
	ver2, err := st.Migrate(ctx)
	if err != nil {
		t.Fatalf("Migrate idempotent: %v", err)
	}
	if ver2 != ver {
		t.Fatalf("idempotent version = %d, want %d", ver2, ver)
	}

	_, found, err := st.FindUser(ctx, "nonexistent-user-xyz")
	if err != nil {
		t.Fatalf("FindUser missing err: %v", err)
	}
	if found {
		t.Fatalf("expected nonexistent user not to be found")
	}

	user, err := st.EnsureUser(ctx, "smoke-test-user")
	if err != nil {
		t.Fatalf("EnsureUser: %v", err)
	}

	_, ok, err := st.AcquireLock(ctx, user.ID, "pipeline", "holder-a", 30*time.Second)
	if err != nil || !ok {
		t.Fatalf("AcquireLock holder-a: ok=%v err=%v", ok, err)
	}
	_, ok, err = st.AcquireLock(ctx, user.ID, "pipeline", "holder-b", 30*time.Second)
	if err != nil || ok {
		t.Fatalf("AcquireLock holder-b should be blocked: ok=%v err=%v", ok, err)
	}
	if err := st.ReleaseLock(ctx, user.ID, "pipeline", "holder-b"); err != nil {
		t.Fatalf("ReleaseLock holder-b: %v", err)
	}
	_, ok, err = st.AcquireLock(ctx, user.ID, "pipeline", "holder-b", 30*time.Second)
	if err != nil || ok {
		t.Fatalf("holder-b must not steal holder-a lock: ok=%v err=%v", ok, err)
	}
	if err := st.ReleaseLock(ctx, user.ID, "pipeline", "holder-a"); err != nil {
		t.Fatalf("ReleaseLock holder-a: %v", err)
	}
	_, ok, err = st.AcquireLock(ctx, user.ID, "pipeline", "holder-b", 30*time.Second)
	if err != nil || !ok {
		t.Fatalf("AcquireLock holder-b after release: ok=%v err=%v", ok, err)
	}
	if err := st.ReleaseLock(ctx, user.ID, "pipeline", "holder-b"); err != nil {
		t.Fatalf("ReleaseLock cleanup: %v", err)
	}
}

func TestPostgresJobsApplicationsAndHumanizer(t *testing.T) {
	dsn := os.Getenv("JOBMATE_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("JOBMATE_TEST_DATABASE_URL not set; skipping live Postgres integration test")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	st, err := OpenPostgres(ctx, dsn, 4)
	if err != nil {
		t.Fatalf("OpenPostgres: %v", err)
	}
	defer st.Close()

	if _, err := st.Migrate(ctx); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	user, err := st.EnsureUser(ctx, "repo-smoke-user")
	if err != nil {
		t.Fatalf("EnsureUser: %v", err)
	}

	now := time.Date(2026, 12, 27, 0, 0, 0, 0, time.UTC)
	// High bit set verifies signed BIGINT conversion preserves unsigned 64-bit SimHash and 0..65535 LSH bands.
	job := domain.NormalizedJob{
		CanonicalID:     "job-smoke-1",
		SimHash64:       0xFEDCBA9876543210,
		Title:           "Senior Go Engineer",
		NormalizedTitle: "senior go engineer",
		Company:         "Acme Test",
		CompanySlug:     "acme-test",
		ApplyURL:        "https://acme.example.test/jobs/1",
		ATSType:         "greenhouse",
		LocationRaw:     "Remote",
		WorkMode:        "remote",
		RequiredSkills:  []string{"Go", "PostgreSQL"},
		FirstSeenAt:     now,
		LastSeenAt:      now,
	}
	if err := st.UpsertJob(ctx, user.ID, job); err != nil {
		t.Fatalf("UpsertJob: %v", err)
	}
	gotJob, found, err := st.GetJob(ctx, user.ID, job.CanonicalID)
	if err != nil || !found {
		t.Fatalf("GetJob: found=%v err=%v", found, err)
	}
	if gotJob.SimHash64 != job.SimHash64 || gotJob.Title != job.Title {
		t.Fatalf("GetJob mismatch: got=%+v want=%+v", gotJob, job)
	}

	appRec := domain.ApplicationRecord{
		JobID:        job.CanonicalID,
		Slug:         "acme-test-senior-go-engineer-smoke",
		State:        domain.StateReadyPending,
		Channel:      domain.ChannelManual,
		BulletIDs:    []string{"exp-1:b1"},
		DiscoveredAt: now,
		ReadyAt:      &now,
		Blocker:      domain.BlockerPrepareOnly,
		Outcome:      domain.OutcomePending,
	}
	if err := st.UpsertApplication(ctx, user.ID, appRec); err != nil {
		t.Fatalf("UpsertApplication: %v", err)
	}
	gotApp, found, err := st.GetApplicationBySlug(ctx, user.ID, appRec.Slug)
	if err != nil || !found || gotApp.State != domain.StateReadyPending {
		t.Fatalf("GetApplicationBySlug: found=%v err=%v rec=%+v", found, err, gotApp)
	}
	apps, err := st.ListApplications(ctx, user.ID, domain.StateReadyPending)
	if err != nil || len(apps) == 0 {
		t.Fatalf("ListApplications: len=%d err=%v", len(apps), err)
	}

	tell := ports.LearnedAITell{
		ID:          "tell-smoke-1",
		Pattern:     "orchestrate",
		Kind:        "word",
		SourceModel: "test:model",
		HitCount:    1,
		Active:      true,
	}
	if err := st.UpsertLearnedAITell(ctx, user.ID, tell); err != nil {
		t.Fatalf("UpsertLearnedAITell 1: %v", err)
	}
	if err := st.UpsertLearnedAITell(ctx, user.ID, tell); err != nil {
		t.Fatalf("UpsertLearnedAITell 2: %v", err)
	}
	tells, err := st.ListActiveLearnedAITells(ctx, user.ID)
	if err != nil || len(tells) == 0 {
		t.Fatalf("ListActiveLearnedAITells: len=%d err=%v", len(tells), err)
	}
	if tells[0].HitCount != 2 {
		t.Fatalf("expected hit_count=2, got %d", tells[0].HitCount)
	}

	if err := st.InsertHumanizerEvent(ctx, user.ID, ports.HumanizerEvent{
		ID:         "hev-smoke-1",
		DocKind:    "cover_letter",
		Model:      "test:model",
		BeforeText: "I orchestrate APIs.",
		AfterText:  "I build APIs.",
		RulesHit:   []string{"word:orchestrate"},
	}); err != nil {
		t.Fatalf("InsertHumanizerEvent: %v", err)
	}
	topRules, err := st.TopRulesByModel(ctx, user.ID, "test:model", 5)
	if err != nil || len(topRules) == 0 || topRules[0].Rule != "word:orchestrate" {
		t.Fatalf("TopRulesByModel: rules=%+v err=%v", topRules, err)
	}
}
