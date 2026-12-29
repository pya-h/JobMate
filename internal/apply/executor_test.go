package apply

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"go.uber.org/goleak"

	"github.com/pya-h/JobMate/internal/browser/cdp"
	"github.com/pya-h/JobMate/internal/domain"
	"github.com/pya-h/JobMate/internal/form"
	"github.com/pya-h/JobMate/internal/workspace"
)

type fakeSubmitter struct {
	res cdp.SubmitResult
	err error
}

func (f fakeSubmitter) SubmitForm(_ context.Context, _ string, _ []cdp.SubmitField) (cdp.SubmitResult, error) {
	return f.res, f.err
}

func TestExecuteFourModesAndAtomicTransitions(t *testing.T) {
	defer goleak.VerifyNone(t)

	ws, err := workspace.Resolve(t.TempDir(), "tester")
	if err != nil {
		t.Fatal(err)
	}
	if err := ws.EnsureDirs(); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	cleanCap := form.CaptureResult{
		Schema: domain.CapturedFormSchema{
			Capturability: domain.CapturabilityFull,
			Fields: []domain.FormField{
				{ID: "email", Name: "email", Label: "Email", InputType: "email", Required: true, SuggestedValue: "jordan@example.test"},
			},
		},
	}

	// 1. Clean full_auto moves atomically to applied/ with receipt.
	out1, err := Execute(context.Background(), Request{
		Workspace: ws,
		Slug:      "acme-go-1",
		ApplyURL:  "http://127.0.0.1/form1",
		Capture:   cleanCap,
		Policy:    Policy{ApplyMode: domain.ApplyModeFullAuto, DailyApplyCap: 5},
		QAClean:   true,
		Submitter: fakeSubmitter{res: cdp.SubmitResult{Submitted: true, ReceiptPNG: []byte("png-data")}},
		Now:       func() time.Time { return now },
	})
	if err != nil {
		t.Fatalf("full_auto failed: %v", err)
	}
	if out1.State != domain.StateApplied || !out1.Submitted {
		t.Fatalf("expected APPLIED, got %+v", out1)
	}
	if _, err := os.Stat(filepath.Join(ws.AppliedDir, "acme-go-1", "submission-receipt.png")); err != nil {
		t.Fatalf("expected submission receipt in applied dir: %v", err)
	}

	// 2. confirm_each awaits approval, then completes after approval.
	out2, err := Execute(context.Background(), Request{
		Workspace: ws,
		Slug:      "beta-go-2",
		ApplyURL:  "http://127.0.0.1/form2",
		Capture:   cleanCap,
		Policy:    Policy{ApplyMode: domain.ApplyModeConfirmEach, DailyApplyCap: 5},
		QAClean:   true,
		Submitter: fakeSubmitter{res: cdp.SubmitResult{Submitted: true, ReceiptPNG: []byte("png-2")}},
		Now:       func() time.Time { return now },
	})
	if err != nil || !out2.AwaitApproval || out2.State != domain.StateAwaitingApproval {
		t.Fatalf("expected awaiting approval, got %+v err=%v", out2, err)
	}
	out2Approved, err := Execute(context.Background(), Request{
		Workspace:    ws,
		Slug:         "beta-go-2",
		ApplyURL:     "http://127.0.0.1/form2",
		Capture:      cleanCap,
		Policy:       Policy{ApplyMode: domain.ApplyModeConfirmEach, DailyApplyCap: 5},
		QAClean:      true,
		UserApproved: true,
		Submitter:    fakeSubmitter{res: cdp.SubmitResult{Submitted: true, ReceiptPNG: []byte("png-2")}},
		Now:          func() time.Time { return now },
	})
	if err != nil || out2Approved.State != domain.StateApplied {
		t.Fatalf("expected applied after approval, got %+v err=%v", out2Approved, err)
	}

	// 3. own-words lands in pending/ with handoff.json.
	owCap := cleanCap
	owCap.Schema.HasOwnWordsClause = true
	owCap.Schema.OwnWordsExcerpt = "only my own words"
	out3, err := Execute(context.Background(), Request{
		Workspace: ws,
		Slug:      "gamma-ow-3",
		ApplyURL:  "http://127.0.0.1/form3",
		Capture:   owCap,
		Policy:    Policy{ApplyMode: domain.ApplyModeFullAuto},
		QAClean:   true,
		Now:       func() time.Time { return now },
	})
	if err != nil || out3.Blocker != domain.BlockerOwnWordsRequired || out3.State != domain.StateManualHandoff {
		t.Fatalf("expected OWN_WORDS_REQUIRED handoff, got %+v err=%v", out3, err)
	}
	raw, err := os.ReadFile(out3.HandoffPath)
	if err != nil {
		t.Fatal(err)
	}
	var hp HandoffPayload
	if err := json.Unmarshal(raw, &hp); err != nil || hp.Blocker != domain.BlockerOwnWordsRequired {
		t.Fatalf("unexpected handoff.json: %s err=%v", string(raw), err)
	}

	// AI-directed application text requires human review even in full_auto.
	aiCap := cleanCap
	aiCap.Schema.HasAIDirectedInstruction = true
	outAI, err := Execute(context.Background(), Request{
		Workspace: ws,
		Slug:      "eta-ai-review-7",
		ApplyURL:  "http://127.0.0.1/form-ai-review",
		Capture:   aiCap,
		Policy:    Policy{ApplyMode: domain.ApplyModeFullAuto},
		QAClean:   true,
		Submitter: fakeSubmitter{res: cdp.SubmitResult{Submitted: true}},
		Now:       func() time.Time { return now },
	})
	if err != nil || outAI.Blocker != domain.BlockerAIInstructionReview || outAI.State != domain.StateManualHandoff || outAI.Submitted {
		t.Fatalf("expected AI instruction review handoff without submission, got %+v err=%v", outAI, err)
	}
	aiHandoffRaw, err := os.ReadFile(outAI.HandoffPath)
	if err != nil {
		t.Fatal(err)
	}
	var aiHandoff HandoffPayload
	if err := json.Unmarshal(aiHandoffRaw, &aiHandoff); err != nil || !aiHandoff.HasAIDirectedInstruction {
		t.Fatalf("handoff should preserve the AI instruction review flag: %+v err=%v", aiHandoff, err)
	}

	// 4. CAPTCHA lands in pending/ with BLOCKED_ANTIBOT handoff.json.
	botCap := cleanCap
	botCap.HasAntiBotGate = true
	botCap.AntiBotDetail = "Cloudflare Turnstile detected"
	out4, err := Execute(context.Background(), Request{
		Workspace: ws,
		Slug:      "delta-bot-4",
		ApplyURL:  "http://127.0.0.1/form4",
		Capture:   botCap,
		Policy:    Policy{ApplyMode: domain.ApplyModeFullAuto},
		QAClean:   true,
		Now:       func() time.Time { return now },
	})
	if err != nil || out4.Blocker != domain.BlockerAntiBot {
		t.Fatalf("expected BLOCKED_ANTIBOT handoff, got %+v err=%v", out4, err)
	}

	// 5. Archive transition.
	archDir, err := TransitionFolder(ws, "delta-bot-4", ws.ArchiveDir)
	if err != nil {
		t.Fatalf("archive transition failed: %v", err)
	}
	if _, err := os.Stat(archDir); err != nil {
		t.Fatalf("expected archived dir at %s: %v", archDir, err)
	}
}

func TestCheckPreconditionsCapAndCooldown(t *testing.T) {
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	last := now.Add(-2 * 24 * time.Hour)
	cleanCap := form.CaptureResult{Schema: domain.CapturedFormSchema{Capturability: domain.CapturabilityFull}}

	if bl, _, _ := CheckPreconditions(Request{
		Capture: cleanCap,
		QAClean: true,
		Policy:  Policy{ApplyMode: domain.ApplyModeFullAuto, DailyApplyCap: 3, AppliedToday: 3},
	}, now); bl != domain.BlockerDailyCapReached {
		t.Fatalf("expected daily cap blocker, got %s", bl)
	}
	if bl, _, _ := CheckPreconditions(Request{
		Capture: cleanCap,
		QAClean: true,
		Policy:  Policy{ApplyMode: domain.ApplyModeFullAuto, PerCompanyCooldownDays: 30, CompanyLastAppliedAt: &last},
	}, now); bl != domain.BlockerCompanyCooldown {
		t.Fatalf("expected cooldown blocker, got %s", bl)
	}
	if bl, _, await := CheckPreconditions(Request{
		Capture:      cleanCap,
		QAClean:      true,
		UserDeclined: true,
		Policy:       Policy{ApplyMode: domain.ApplyModeConfirmEach},
	}, now); bl != domain.BlockerUserDeclined || await {
		t.Fatalf("expected USER_DECLINED when confirm_each declined, got bl=%s await=%v", bl, await)
	}
}

func TestHandoffPreservesMetadataAndAwaitingStatus(t *testing.T) {
	ws, err := workspace.Resolve(t.TempDir(), "tester")
	if err != nil {
		t.Fatal(err)
	}
	if err := ws.EnsureDirs(); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(ws.PendingDir, "acme-1")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := WriteHandoff(dir, HandoffPayload{
		Slug:              "acme-1",
		JobID:             "job-meta-1",
		Title:             "Senior Go Engineer",
		Company:           "Acme Corp",
		ATSType:           "greenhouse",
		HasOwnWordsClause: true,
		ATSScore:          91,
		MatchedKeywords:   []string{"Go (Golang)"},
		RequiredSkills:    []string{"Go", "PostgreSQL"},
		Answers:           json.RawMessage(`[{"field_id":"q1","answer":"yes"}]`),
	}); err != nil {
		t.Fatal(err)
	}
	cleanCap := form.CaptureResult{
		Schema: domain.CapturedFormSchema{
			Capturability: domain.CapturabilityFull,
			Fields: []domain.FormField{
				{ID: ":r1:", Name: "email", Label: "Email", InputType: "email", Required: true, SuggestedValue: "a@b.test"},
			},
		},
	}
	out, err := Execute(context.Background(), Request{
		Workspace: ws,
		Slug:      "acme-1",
		ApplyURL:  "http://127.0.0.1/f",
		Capture:   cleanCap,
		Policy:    Policy{ApplyMode: domain.ApplyModeConfirmEach},
		QAClean:   true,
	})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(out.HandoffPath)
	if err != nil {
		t.Fatal(err)
	}
	var hp HandoffPayload
	if err := json.Unmarshal(raw, &hp); err != nil {
		t.Fatal(err)
	}
	if hp.Status != "AWAITING_APPROVAL" {
		t.Fatalf("expected Status=AWAITING_APPROVAL, got %q", hp.Status)
	}
	if hp.JobID != "job-meta-1" || hp.Company != "Acme Corp" || hp.ATSType != "greenhouse" || hp.ATSScore != 91 || len(hp.RequiredSkills) != 2 || len(hp.MatchedKeywords) != 1 || len(hp.Answers) == 0 || len(hp.Fields) == 0 {
		t.Fatalf("expected existing handoff metadata preserved, got %+v", hp)
	}
	if len(hp.PrefillFields) != 1 || hp.PrefillFields[0].Selector != `[id=":r1:"]` {
		t.Fatalf("expected attribute selector for special CSS id, got %+v", hp.PrefillFields)
	}
}

func TestBuildSubmitFieldsOnlyMapsResumeToResumeFile(t *testing.T) {
	fields := []domain.FormField{
		{ID: "cv", Name: "cv", Label: "Resume", InputType: "file", MappedKBKey: "resume_file"},
		{ID: "cl", Name: "cl", Label: "Cover Letter", InputType: "file", MappedKBKey: "cover_letter_file"},
		{ID: "ws", Name: "ws", Label: "Writing Sample", InputType: "file", MappedKBKey: ""},
	}
	out := buildSubmitFields(fields, "/tmp/resume.pdf", "")
	if len(out) != 3 {
		t.Fatalf("expected 3 fields, got %d", len(out))
	}
	if out[0].Value != "/tmp/resume.pdf" {
		t.Fatalf("expected resume.pdf on resume_file, got %q", out[0].Value)
	}
	if out[1].Value != "" {
		t.Fatalf("expected empty cover letter input when coverPath empty, got %q", out[1].Value)
	}
	if out[2].Value != "" {
		t.Fatalf("expected empty unrelated file input, got %q", out[2].Value)
	}
}
