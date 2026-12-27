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

func TestPostgresSourcesPacksAndLSHBands(t *testing.T) {
	dsn := os.Getenv("JOBMATE_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("JOBMATE_TEST_DATABASE_URL not set")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	st, err := OpenPostgres(ctx, dsn, 4)
	if err != nil {
		t.Fatalf("OpenPostgres: %v", err)
	}
	defer st.Close()
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	user, err := st.EnsureUser(ctx, "pg-source-smoke")
	if err != nil {
		t.Fatalf("EnsureUser: %v", err)
	}

	now := time.Now().UTC().Truncate(time.Second)
	src := ports.SourceRecord{
		ID:               "snowball:greenhouse:acme",
		Name:             "Acme",
		Origin:           "snowball",
		DiscoveredVia:    "remotive",
		Adapter:          "greenhouse",
		EndpointURL:      "https://boards-api.greenhouse.io/v1/boards/acme/jobs?content=true",
		RefreshIntervalS: 43200,
		ETag:             `"e1"`,
		LastPolledAt:     &now,
		HealthScore:      0.95,
		Status:           "active",
	}
	if err := st.UpsertSource(ctx, user.ID, src); err != nil {
		t.Fatalf("UpsertSource: %v", err)
	}
	gotSrc, found, err := st.GetSource(ctx, user.ID, src.ID)
	if err != nil || !found || gotSrc.ETag != `"e1"` {
		t.Fatalf("GetSource: found=%v err=%v src=%+v", found, err, gotSrc)
	}
	list, err := st.ListSources(ctx, user.ID, "active")
	if err != nil || len(list) == 0 {
		t.Fatalf("ListSources: len=%d err=%v", len(list), err)
	}

	const h uint64 = 0xFEDCBA9876543210
	job := domain.NormalizedJob{
		CanonicalID:     "lsh-job-1",
		SimHash64:       h,
		Title:           "Staff Go Engineer",
		NormalizedTitle: "staff go engineer",
		Company:         "Acme",
		CompanySlug:     "acme",
		ApplyURL:        "https://boards.greenhouse.io/acme/jobs/777",
		ATSType:         "greenhouse",
		FirstSeenAt:     now,
		LastSeenAt:      now,
	}
	if err := st.UpsertJob(ctx, user.ID, job); err != nil {
		t.Fatalf("UpsertJob: %v", err)
	}
	// Query with only band3 matching (high bit set) -> must still find the job.
	cands, err := st.ListJobsBySimHashBands(ctx, user.ID, [4]uint16{0, 0, 0, 0xFEDC}, "acme")
	if err != nil || len(cands) == 0 || cands[0].CanonicalID != "lsh-job-1" {
		t.Fatalf("ListJobsBySimHashBands: cands=%+v err=%v", cands, err)
	}

	pack := ports.RegistryPackRecord{
		PackID:    "core-test",
		Version:   "1.0.0",
		Checksum:  "sha256:abcd",
		SourceURL: "https://example.com/pack.json",
	}
	if err := st.UpsertRegistryPack(ctx, user.ID, pack); err != nil {
		t.Fatalf("UpsertRegistryPack: %v", err)
	}
	packsList, err := st.ListRegistryPacks(ctx, user.ID)
	if err != nil || len(packsList) == 0 || packsList[0].PackID != "core-test" {
		t.Fatalf("ListRegistryPacks: packs=%+v err=%v", packsList, err)
	}
	if err := st.DeleteSource(ctx, user.ID, src.ID); err != nil {
		t.Fatalf("DeleteSource: %v", err)
	}
}

func TestPostgresEvaluationsAndCompanyBrief(t *testing.T) {
	dsn := os.Getenv("JOBMATE_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("JOBMATE_TEST_DATABASE_URL not set")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	st, err := OpenPostgres(ctx, dsn, 4)
	if err != nil {
		t.Fatalf("OpenPostgres: %v", err)
	}
	defer st.Close()
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	user, err := st.EnsureUser(ctx, "pg-eval-smoke")
	if err != nil {
		t.Fatalf("EnsureUser: %v", err)
	}

	now := time.Now().UTC().Truncate(time.Second)
	job := domain.NormalizedJob{
		CanonicalID: "eval-job-1",
		Title:       "Go Engineer",
		Company:     "Acme",
		CompanySlug: "acme",
		ApplyURL:    "https://boards.greenhouse.io/acme/jobs/901",
		ATSType:     "greenhouse",
		FirstSeenAt: now,
		LastSeenAt:  now,
	}
	if err := st.UpsertJob(ctx, user.ID, job); err != nil {
		t.Fatalf("UpsertJob: %v", err)
	}
	foundJob, ok, err := st.FindJobByIDOrURL(ctx, user.ID, job.ApplyURL)
	if err != nil || !ok || foundJob.CanonicalID != job.CanonicalID {
		t.Fatalf("FindJobByIDOrURL: ok=%v err=%v", ok, err)
	}

	ev := domain.EvaluationResult{
		JobID:             job.CanonicalID,
		Track:             domain.TrackPrimary,
		HardFilterPassed:  false,
		Disqualifiers:     []string{"disqualifier:us_citizens_only"},
		EligibilityStatus: domain.EligibilityIneligible,
		EligibilityNotes:  []string{"failed deterministic hard filter"},
		ScoreTotal:        42.5,
		AgencyFlag:        true,
		EvaluatedAt:       now,
		SelectionRunID:    "run-1",
	}
	if err := st.UpsertEvaluation(ctx, user.ID, ev); err != nil {
		t.Fatalf("UpsertEvaluation: %v", err)
	}
	gotEv, ok, err := st.GetEvaluation(ctx, user.ID, ev.JobID)
	if err != nil || !ok || gotEv.EligibilityStatus != domain.EligibilityIneligible || len(gotEv.Disqualifiers) != 1 {
		t.Fatalf("GetEvaluation: ok=%v err=%v ev=%+v", ok, err, gotEv)
	}
	list, err := st.ListEvaluations(ctx, user.ID, 10)
	if err != nil || len(list) == 0 {
		t.Fatalf("ListEvaluations: len=%d err=%v", len(list), err)
	}

	brief := domain.CompanyIntelBrief{
		CompanySlug:         "acme",
		ResearchedAt:        now,
		TTLExpiresAt:        now.Add(30 * 24 * time.Hour),
		HiringModelEvidence: domain.HiringModelEOR,
		EORPartnersSeen:     []string{"Deel"},
	}
	if err := st.UpsertCompanyBrief(ctx, user.ID, brief); err != nil {
		t.Fatalf("UpsertCompanyBrief: %v", err)
	}
	gotBrief, ok, err := st.GetCompanyBrief(ctx, user.ID, "acme")
	if err != nil || !ok || gotBrief.HiringModelEvidence != domain.HiringModelEOR {
		t.Fatalf("GetCompanyBrief: ok=%v err=%v brief=%+v", ok, err, gotBrief)
	}
}

func TestPostgresFormTemplates(t *testing.T) {
	dsn := os.Getenv("JOBMATE_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("JOBMATE_TEST_DATABASE_URL not set")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	st, err := OpenPostgres(ctx, dsn, 4)
	if err != nil {
		t.Fatalf("OpenPostgres: %v", err)
	}
	defer st.Close()
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	user, err := st.EnsureUser(ctx, "pg-form-test")
	if err != nil {
		t.Fatalf("EnsureUser: %v", err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	tpl := ports.FormTemplate{
		VendorKey: "vendor:greenhouse",
		TemplateJSON: map[string]any{
			"schema_hash":   "abc123",
			"field_count":   float64(9),
			"capture_layer": "http_html",
		},
		UpdatedAt: now,
	}
	if err := st.UpsertFormTemplate(ctx, user.ID, tpl); err != nil {
		t.Fatalf("UpsertFormTemplate: %v", err)
	}
	got, ok, err := st.GetFormTemplate(ctx, user.ID, "vendor:greenhouse")
	if err != nil || !ok {
		t.Fatalf("GetFormTemplate: ok=%v err=%v", ok, err)
	}
	if got.TemplateJSON["schema_hash"] != "abc123" {
		t.Fatalf("unexpected template_json: %+v", got.TemplateJSON)
	}
	if _, ok, err := st.GetFormTemplate(ctx, user.ID, "vendor:missing"); err != nil || ok {
		t.Fatalf("expected missing template ok=false err=nil, got ok=%v err=%v", ok, err)
	}

	// Verify SummarizeAICallsSince separates local and cloud token totals.
	since := time.Now().UTC().Add(-1 * time.Minute)
	if err := st.RecordAICall(ctx, user.ID, ports.AICallRecord{
		ID: "ai-sum-local", PromptHash: "h1", Tier: "T2_STANDARD",
		Provider: "strata", Model: "qwen", IsLocal: true, TokensIn: 100, TokensOut: 50, Outcome: "ok",
	}); err != nil {
		t.Fatalf("RecordAICall local: %v", err)
	}
	if err := st.RecordAICall(ctx, user.ID, ports.AICallRecord{
		ID: "ai-sum-cloud", PromptHash: "h2", Tier: "T3_DEEP",
		Provider: "openrouter", Model: "free", TokensIn: 200, TokensOut: 100, Outcome: "ok",
	}); err != nil {
		t.Fatalf("RecordAICall cloud: %v", err)
	}
	sum, err := st.SummarizeAICallsSince(ctx, user.ID, since)
	if err != nil {
		t.Fatalf("SummarizeAICallsSince: %v", err)
	}
	if sum.Calls < 2 || sum.LocalTokens < 150 || sum.CloudTokens < 300 {
		t.Fatalf("unexpected AI call summary: %+v", sum)
	}
}
