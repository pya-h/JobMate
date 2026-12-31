package app

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/pya-h/JobMate/internal/config"
	"github.com/pya-h/JobMate/internal/domain"
	"github.com/pya-h/JobMate/internal/workspace"
)

func TestEvaluateWhyAndDigestOver220Jobs(t *testing.T) {
	tmp := t.TempDir()
	svc := NewService(Options{WorkspacesRoot: tmp, Getenv: func(string) string { return "" }, DisableAIProviders: true, DisableWebSearch: true})
	defer svc.Close()
	if _, err := svc.InitWorkspace(context.Background(), "eval-user"); err != nil {
		t.Fatalf("InitWorkspace: %v", err)
	}

	now := time.Date(2026, 5, 10, 12, 0, 0, 0, time.UTC)
	jobs := make([]domain.NormalizedJob, 220)
	for i := 0; i < 220; i++ {
		title := "Senior Go Backend Engineer"
		desc := "Build Go and PostgreSQL distributed services. Work from anywhere via Deel EOR."
		loc := "Remote"
		switch i {
		case 0:
			desc = "US citizens only. Active secret clearance required for this Go role."
		case 1:
			loc = "Remote (EMEA)"
			desc = "Join our Web3 open-source Go platform team working across Europe."
		case 2:
			desc = "Interview only via Telegram and pay an upfront fee for training."
		case 3:
			desc = "We are hiring on behalf of our client for a senior Go backend role."
		}
		jobs[i] = domain.NormalizedJob{
			CanonicalID:    fmt.Sprintf("job-%03d", i),
			Title:          title,
			Company:        fmt.Sprintf("Company %d", i),
			CompanySlug:    fmt.Sprintf("company-%d", i),
			ApplyURL:       fmt.Sprintf("https://example.com/jobs/%d", i),
			ATSType:        "greenhouse",
			LocationRaw:    loc,
			WorkMode:       "remote",
			RawDescription: desc,
			PostedAt:       &now,
			FirstSeenAt:    now,
			LastSeenAt:     now,
		}
	}

	res, err := svc.EvaluateJobs(context.Background(), "eval-user", EvaluateOptions{
		Jobs: jobs,
		Now:  func() time.Time { return now },
	})
	if err != nil {
		t.Fatalf("EvaluateJobs: %v", err)
	}
	if res.AICalls != 0 {
		t.Fatalf("expected 0 AI calls, got %d", res.AICalls)
	}
	if res.JobsEvaluated != 220 {
		t.Fatalf("expected 220 evaluated, got %d", res.JobsEvaluated)
	}
	if res.IneligibleCount < 1 || res.NeedsResearchCnt < 1 || res.ScamFlaggedCount < 1 || res.AgencyCount < 1 {
		t.Fatalf("expected rejected/ambiguous/scam/agency counts >= 1, got %+v", res)
	}

	// Verify digest reads persisted evaluations.
	dig, err := svc.BuildDigest(context.Background(), "eval-user", 5)
	if err != nil {
		t.Fatalf("BuildDigest: %v", err)
	}
	if len(dig.TopEligible) == 0 || dig.TotalEvaluated != 220 {
		t.Fatalf("unexpected digest: %+v", dig)
	}

	// Verify EvaluateBatch explanations for rejected, ambiguous, scam, and agency cases.
	whyRes, _, err := EvaluateBatch(context.Background(), jobs[:4], domain.CompiledKB{}, config.Default(), EvaluateOptions{}, nil, 0, now)
	if err != nil {
		t.Fatalf("EvaluateBatch: %v", err)
	}
	if whyRes[0].EligibilityStatus != domain.EligibilityIneligible {
		t.Fatalf("expected job-000 INELIGIBLE, got %s", whyRes[0].EligibilityStatus)
	}
	if whyRes[1].EligibilityStatus != domain.EligibilityNeedsDeepResearch {
		t.Fatalf("expected job-001 NEEDS_DEEP_RESEARCH, got %s", whyRes[1].EligibilityStatus)
	}
	if len(whyRes[2].ScamFlags) == 0 {
		t.Fatalf("expected job-002 scam flags")
	}
	if !whyRes[3].AgencyFlag {
		t.Fatalf("expected job-003 agency flag")
	}

	// Scam-flagged job must not appear in TopCandidateIDs.
	for _, cid := range res.TopCandidateIDs {
		if cid == "job-002" {
			t.Fatal("scam-flagged job-002 must not appear in TopCandidateIDs")
		}
	}

	// Timezone string with bare "UTC+" must not panic.
	if got := estimateTimezoneFit(domain.NormalizedJob{TimezoneBounds: "UTC+ (flexible)"}, "UTC+1", 4); got <= 0 {
		t.Fatalf("unexpected timezone fit: %v", got)
	}

	// Verify ExplainJob returns persisted corpus-consistent evaluation score.
	if err := svc.persistEvaluations(context.Background(), mustResolveWS(t, tmp, "eval-user"), nil, 0, []domain.EvaluationResult{
		{
			JobID:             "job-005",
			Track:             domain.TrackPrimary,
			HardFilterPassed:  true,
			EligibilityStatus: domain.EligibilityEligible,
			ScoreTotal:        77.77,
			SelectionRunID:    "run-persisted",
			EvaluatedAt:       now,
		},
	}); err != nil {
		t.Fatalf("persistEvaluations: %v", err)
	}
	if err := writeJSONFileForTest(mustResolveWS(t, tmp, "eval-user").StateDir+"/jobs.json", jobs[:10]); err != nil {
		t.Fatalf("write jobs.json: %v", err)
	}
	why, err := svc.ExplainJob(context.Background(), "eval-user", "job-005")
	if err != nil {
		t.Fatalf("ExplainJob: %v", err)
	}
	if why.Evaluation.ScoreTotal != 77.77 || why.Evaluation.SelectionRunID != "run-persisted" {
		t.Fatalf("expected persisted evaluation preserved, got %+v", why.Evaluation)
	}

	// Verify cached country canary exclusion from state/forms/ short-circuits triage.
	no := false
	ws := mustResolveWS(t, tmp, "eval-user")
	formDir := ws.StateDir + "/forms"
	if err := mkDirWrite(formDir+"/job-009.json", `{"schema":{"country_dropdown_has_user_country":false}}`); err != nil {
		t.Fatalf("write canary cache: %v", err)
	}
	canaryEvals, _, err := EvaluateBatch(context.Background(), []domain.NormalizedJob{jobs[9]}, domain.CompiledKB{}, config.Default(), EvaluateOptions{StateDir: ws.StateDir}, nil, 0, now)
	if err != nil {
		t.Fatalf("EvaluateBatch canary: %v", err)
	}
	_ = no
	if canaryEvals[0].EligibilityStatus != domain.EligibilityIneligible {
		t.Fatalf("expected cached canary to mark job-009 INELIGIBLE, got %+v", canaryEvals[0])
	}
}

func mustResolveWS(t *testing.T, root, user string) workspace.Paths {
	t.Helper()
	ws, err := workspace.Resolve(root, user)
	if err != nil {
		t.Fatal(err)
	}
	return ws
}

func writeJSONFileForTest(path string, v any) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return atomicWriteFile(path, raw, 0o600)
}

func mkDirWrite(path, body string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return atomicWriteFile(path, []byte(body), 0o600)
}

func TestPersistEvaluationsMergesOfflineJSON(t *testing.T) {
	tmp := t.TempDir()
	svc := NewService(Options{WorkspacesRoot: tmp, Getenv: func(string) string { return "" }, DisableAIProviders: true, DisableWebSearch: true})
	defer svc.Close()
	ws := mustResolveWS(t, tmp, "merge-user")
	if err := ws.EnsureDirs(); err != nil {
		t.Fatal(err)
	}
	first := []domain.EvaluationResult{
		{JobID: "j1", ScoreTotal: 80, EligibilityStatus: domain.EligibilityEligible},
		{JobID: "j2", ScoreTotal: 60, EligibilityStatus: domain.EligibilityNeedsDeepResearch},
	}
	if err := svc.persistEvaluations(context.Background(), ws, nil, 0, first); err != nil {
		t.Fatalf("first persistEvaluations: %v", err)
	}
	second := []domain.EvaluationResult{
		{JobID: "j2", ScoreTotal: 90, EligibilityStatus: domain.EligibilityEligible},
		{JobID: "j3", ScoreTotal: 70, EligibilityStatus: domain.EligibilityEligible},
	}
	if err := svc.persistEvaluations(context.Background(), ws, nil, 0, second); err != nil {
		t.Fatalf("second persistEvaluations: %v", err)
	}
	loaded, err := svc.loadStoredEvaluations(context.Background(), ws, nil, 0, 10)
	if err != nil {
		t.Fatalf("loadStoredEvaluations: %v", err)
	}
	if len(loaded) != 3 {
		t.Fatalf("expected 3 merged evaluations (j1 retained, j2 updated, j3 added), got %d: %+v", len(loaded), loaded)
	}
	if loaded[0].JobID != "j2" || loaded[0].ScoreTotal != 90 {
		t.Fatalf("expected updated j2 score=90 ranked first, got %+v", loaded[0])
	}
}
