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

	svc := NewService(Options{WorkspacesRoot: root, Getenv: func(string) string { return "" }})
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
}
