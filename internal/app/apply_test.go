package app

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/pya-h/JobMate/internal/browser/cdp"
	"github.com/pya-h/JobMate/internal/config"
	"github.com/pya-h/JobMate/internal/domain"
	"github.com/pya-h/JobMate/internal/workspace"
)

type fakeBatchSubmitter struct{}

func (fakeBatchSubmitter) SubmitForm(_ context.Context, _ string, _ []cdp.SubmitField) (cdp.SubmitResult, error) {
	return cdp.SubmitResult{Submitted: true, ReceiptPNG: []byte("fake-png")}, nil
}

func TestRunBatchFourLocalFormsAndApproveAndPrep(t *testing.T) {
	root := t.TempDir()
	ws, err := workspace.Resolve(root, "batcher")
	if err != nil {
		t.Fatal(err)
	}
	if err := ws.EnsureDirs(); err != nil {
		t.Fatal(err)
	}
	cfg := config.Default()
	cfg.Limits.DailyApplyCap = 10
	if err := os.WriteFile(ws.ConfigFile, []byte(cfg.RenderStarterTOML()), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws.KBDir, "profile.md"), []byte("## Identity\n- Full Name: Jordan Batch\n- Email: jordan@example.test\n## Skills\n- Go (production, 5 years)\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/clean", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`<form><label for="e">Email</label><input id="e" name="email" type="email" required><button type="submit">Apply</button></form>`))
	})
	mux.HandleFunc("/ownwords", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`<p>Use only my own words without AI.</p><form><label for="e">Email</label><input id="e" name="email" type="email" required></form>`))
	})
	mux.HandleFunc("/captcha", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`<div class="cf-turnstile"></div><form><label for="e">Email</label><input id="e" name="email" type="email" required></form>`))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	svc := NewService(Options{WorkspacesRoot: root, Getenv: func(string) string { return "" }, DisableAIProviders: true, DisableWebSearch: true})
	defer svc.Close()
	now := time.Date(2026, 12, 27, 14, 0, 0, 0, time.UTC)

	rep, err := svc.RunBatch(context.Background(), "batcher", RunBatchOptions{
		Unattended: true,
		HTTPClient: srv.Client(),
		Submitter:  fakeBatchSubmitter{},
		Now:        func() time.Time { return now },
		Targets: []BatchTarget{
			{Slug: "role-1-auto", JobID: "j1", Company: "Alpha", ApplyURL: srv.URL + "/clean", ApplyMode: domain.ApplyModeFullAuto, QAClean: true, ATSScore: 92},
			{Slug: "role-2-confirm", JobID: "j2", Company: "Beta", ApplyURL: srv.URL + "/clean", ApplyMode: domain.ApplyModeConfirmEach, QAClean: true, ATSScore: 88},
			{Slug: "role-3-ownwords", JobID: "j3", Company: "Gamma", ApplyURL: srv.URL + "/ownwords", ApplyMode: domain.ApplyModeFullAuto, QAClean: true},
			{Slug: "role-4-captcha", JobID: "j4", Company: "Delta", ApplyURL: srv.URL + "/captcha", ApplyMode: domain.ApplyModeFullAuto, QAClean: true},
		},
	})
	if err != nil {
		t.Fatalf("RunBatch failed: %v", err)
	}
	if len(rep.AppliedSlugs) != 1 || rep.AppliedSlugs[0] != "role-1-auto" {
		t.Fatalf("expected 1 applied role-1-auto, got %+v", rep.AppliedSlugs)
	}
	if len(rep.PendingSlugs) != 3 {
		t.Fatalf("expected 3 pending slugs, got %+v", rep.PendingSlugs)
	}
	if rep.BlockerBreakdown["AWAITING_APPROVAL"] != 1 || rep.BlockerBreakdown["OWN_WORDS_REQUIRED"] != 1 || rep.BlockerBreakdown["BLOCKED_ANTIBOT"] != 1 {
		t.Fatalf("unexpected blocker breakdown: %+v", rep.BlockerBreakdown)
	}
	if _, err := os.Stat(rep.ReportPath); err != nil {
		t.Fatalf("expected report markdown at %s: %v", rep.ReportPath, err)
	}

	// Approve role-2-confirm -> transitions atomically to applied/.
	appOut, err := svc.ApproveApplication(context.Background(), "batcher", "role-2-confirm", true, fakeBatchSubmitter{})
	if err != nil || appOut.State != domain.StateApplied {
		t.Fatalf("expected role-2-confirm applied, got %+v err=%v", appOut, err)
	}

	// Generate offline prep tutorial for role-1-auto.
	prepRes, err := svc.GeneratePrep(context.Background(), "batcher", "role-1-auto")
	if err != nil {
		t.Fatalf("GeneratePrep failed: %v", err)
	}
	if _, err := os.Stat(prepRes.AppHTML); err != nil {
		t.Fatalf("expected prep HTML at %s: %v", prepRes.AppHTML, err)
	}
	if _, err := os.Stat(prepRes.StudyGuide); err != nil {
		t.Fatalf("expected study guide at %s: %v", prepRes.StudyGuide, err)
	}

	// ApproveApplication must reject already-applied slug.
	if _, err := svc.ApproveApplication(context.Background(), "batcher", "role-1-auto", true, fakeBatchSubmitter{}); err == nil {
		t.Fatal("expected ApproveApplication on already-applied role to fail")
	}

	// MarkApplicationState must reject invalid state strings.
	if _, err := svc.MarkApplicationState(context.Background(), "batcher", "role-1-auto", domain.ApplicationState("not_a_real_state")); err == nil {
		t.Fatal("expected MarkApplicationState to reject invalid state")
	}

	// RunBatch with empty Targets picks up stored eligible candidates and detects resume.pdf + offline rejections.
	if err := writeJSONFileForTest(filepath.Join(ws.StateDir, "jobs.json"), []domain.NormalizedJob{
		{
			CanonicalID:       "stored-j1",
			Title:             "Senior Python Engineer",
			Company:           "StoredCo",
			CompanySlug:       "storedco",
			ApplyURL:          srv.URL + "/clean",
			RequiredSkills:    []string{"Python", "Kubernetes"},
			AssessmentSignals: []string{"HackerRank"},
		},
	}); err != nil {
		t.Fatal(err)
	}
	if err := writeJSONFileForTest(filepath.Join(ws.StateDir, "evaluations.json"), []domain.EvaluationResult{
		{
			JobID:             "stored-j1",
			HardFilterPassed:  true,
			EligibilityStatus: domain.EligibilityEligible,
			ScoreTotal:        85,
		},
		{
			JobID:             "stored-rej",
			HardFilterPassed:  false,
			EligibilityStatus: domain.EligibilityIneligible,
			Disqualifiers:     []string{"disqualifier:us_citizens_only"},
		},
	}); err != nil {
		t.Fatal(err)
	}
	autoRep, err := svc.RunBatch(context.Background(), "batcher", RunBatchOptions{
		Unattended: true,
		ApplyMode:  domain.ApplyModeFullAuto,
		HTTPClient: srv.Client(),
		Submitter:  fakeBatchSubmitter{},
		Now:        func() time.Time { return now.Add(time.Minute) },
	})
	if err != nil {
		t.Fatalf("RunBatch stored candidates failed: %v", err)
	}
	if autoRep.DiscoveredCount != 1 || len(autoRep.AppliedSlugs) != 1 {
		t.Fatalf("expected 1 stored candidate applied, got %+v", autoRep)
	}
	// RunBatch must tailor full deliverable bundles before submitting stored discovered jobs.
	appliedBundleDir := filepath.Join(ws.OutputDir, "applied", autoRep.AppliedSlugs[0])
	for _, fn := range []string{"resume.html", "application-answers.md", "notes.md"} {
		if _, err := os.Stat(filepath.Join(appliedBundleDir, fn)); err != nil {
			t.Fatalf("expected tailored deliverable %s in %s: %v", fn, appliedBundleDir, err)
		}
	}
	if autoRep.RejectedCount != 1 || autoRep.RejectedByReason["disqualifier:us_citizens_only"] != 1 {
		t.Fatalf("expected offline rejected summary populated, got %+v", autoRep.RejectedByReason)
	}
	if autoRep.DeterministicSaved != 1 {
		t.Fatalf("expected DeterministicSaved=1 for deterministic-prepared bundle, got %d", autoRep.DeterministicSaved)
	}

	// Calibrated GeneratePrep pulls stored role skills and assessment hints.
	calPrep, err := svc.GeneratePrep(context.Background(), "batcher", autoRep.AppliedSlugs[0])
	if err != nil {
		t.Fatalf("calibrated GeneratePrep failed: %v", err)
	}
	prepBytes, err := os.ReadFile(calPrep.AppHTML)
	if err != nil {
		t.Fatal(err)
	}
	prepHTML := string(prepBytes)
	if !containsSubstrTest(prepHTML, "Python Runtime") || !containsSubstrTest(prepHTML, "Containers") || !containsSubstrTest(prepHTML, "Timed Coding Drill") {
		t.Fatalf("expected role-calibrated prep questions, got html missing expected topics")
	}
}

func containsSubstrTest(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}
