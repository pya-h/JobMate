package humanize_test

import (
	"context"
	"strings"
	"testing"

	"github.com/pya-h/JobMate/internal/ai/provider"
	"github.com/pya-h/JobMate/internal/ai/router"
	"github.com/pya-h/JobMate/internal/deliver/humanize"
	"github.com/pya-h/JobMate/internal/domain"
	"github.com/pya-h/JobMate/internal/ports"
	"github.com/pya-h/JobMate/internal/testkit"
)

func TestMain(m *testing.M) {
	testkit.VerifyNoLeaks(m)
}

type fakeHumanizerStore struct {
	tells  map[string]ports.LearnedAITell
	events []ports.HumanizerEvent
}

func (f *fakeHumanizerStore) UpsertLearnedAITell(_ context.Context, _ int64, tell ports.LearnedAITell) error {
	if f.tells == nil {
		f.tells = make(map[string]ports.LearnedAITell)
	}
	if prev, ok := f.tells[tell.ID]; ok {
		prev.HitCount += tell.HitCount
		prev.Active = prev.Active || tell.Active || prev.HitCount >= 2
		f.tells[tell.ID] = prev
		return nil
	}
	f.tells[tell.ID] = tell
	return nil
}

func (f *fakeHumanizerStore) ListActiveLearnedAITells(_ context.Context, _ int64) ([]ports.LearnedAITell, error) {
	out := make([]ports.LearnedAITell, 0, len(f.tells))
	for _, t := range f.tells {
		if t.Active {
			out = append(out, t)
		}
	}
	return out, nil
}

func (f *fakeHumanizerStore) InsertHumanizerEvent(_ context.Context, _ int64, ev ports.HumanizerEvent) error {
	f.events = append(f.events, ev)
	return nil
}

func (f *fakeHumanizerStore) TopRulesByModel(_ context.Context, _ int64, _ string, limit int) ([]ports.RuleCount, error) {
	counts := make(map[string]int)
	for _, ev := range f.events {
		for _, r := range ev.RulesHit {
			counts[r]++
		}
	}
	out := make([]ports.RuleCount, 0, len(counts))
	for r, c := range counts {
		out = append(out, ports.RuleCount{Rule: r, Count: c})
		if len(out) >= limit {
			break
		}
	}
	return out, nil
}

func TestLayer1SanitizesInvisibleUnicodeAndDashes(t *testing.T) {
	raw := "Built\u200B API\uFEFF service — fast -- reliable… “clean” ‘code’\u00A0Jan 2024 – Dec 2026 `cmd --flag` https://example.test/a--b"
	cleaned, findings := humanize.SanitizeLayer1(raw)
	if len(findings) == 0 {
		t.Fatal("expected layer 1 findings")
	}
	for _, bad := range []string{"\u200B", "\uFEFF", "—", "…", "“", "”", "‘", "’", "\u00A0"} {
		if strings.Contains(cleaned, bad) {
			t.Fatalf("cleaned text still contains %q: %q", bad, cleaned)
		}
	}
	if !strings.Contains(cleaned, "Jan 2024 – Dec 2026") {
		t.Fatalf("bounded en-dash date range should be preserved: %q", cleaned)
	}
	if !strings.Contains(cleaned, "`cmd --flag`") || !strings.Contains(cleaned, "https://example.test/a--b") {
		t.Fatalf("code span and URL should be preserved: %q", cleaned)
	}
}

func TestLayer2And3CatchAndFixClichesFramesAndMonotony(t *testing.T) {
	raw := "I am excited to leverage robust PostgreSQL pooling.\nIt's not just code, it's reliability.\nRunning workers daily.\nBuilding caches fast.\nScaling queues safely."
	rep := humanize.Run(context.Background(), raw, humanize.Options{
		SanitizeUnicode:   true,
		EnforceBurstiness: true,
	})
	if rep.Fixes == 0 {
		t.Fatal("expected surgical layer 3 fixes")
	}
	lower := strings.ToLower(rep.CleanedText)
	for _, bad := range []string{"leverage", "robust", "i am excited to"} {
		if strings.Contains(lower, bad) {
			t.Fatalf("expected cliché %q to be rewritten, got %q", bad, rep.CleanedText)
		}
	}
	insp := humanize.Inspect(raw, humanize.Options{EnforceBurstiness: true})
	foundFrame := false
	foundGerund := false
	for _, f := range insp.Findings {
		if f.RuleID == "frame_not_x_but_y" {
			foundFrame = true
		}
		if f.RuleID == "parallel_gerund_monotony" {
			foundGerund = true
		}
	}
	if !foundFrame || !foundGerund {
		t.Fatalf("expected frame and gerund findings, got %+v", insp.Findings)
	}
}

func TestLayer4EditDiffLearnerAndNegativeRules(t *testing.T) {
	st := &fakeHumanizerStore{}
	cands, err := humanize.RecordEdit(
		context.Background(),
		st,
		1,
		"cover_letter",
		"openrouter:demo",
		"I orchestrate synergistic cloud ecosystems for reliable APIs.",
		"I run reliable Go APIs.",
	)
	if err != nil {
		t.Fatalf("RecordEdit: %v", err)
	}
	if len(cands) == 0 {
		t.Fatal("expected learned tell candidates")
	}
	rules, err := humanize.BuildNegativePromptRules(context.Background(), st, 1, "openrouter:demo", 8)
	if err != nil {
		t.Fatalf("BuildNegativePromptRules: %v", err)
	}
	if len(rules) == 0 {
		t.Fatal("expected dynamic negative prompt rules")
	}
	tells, _ := st.ListActiveLearnedAITells(context.Background(), 1)
	if len(tells) != 0 {
		t.Fatalf("non-immediate tell should require repeated edits before activation, got %+v", tells)
	}
	if _, err := humanize.RecordEdit(
		context.Background(),
		st,
		1,
		"cover_letter",
		"openrouter:demo",
		"I orchestrate synergistic cloud ecosystems for reliable APIs.",
		"I run reliable Go APIs.",
	); err != nil {
		t.Fatalf("RecordEdit 2: %v", err)
	}
	tells, _ = st.ListActiveLearnedAITells(context.Background(), 1)
	if len(tells) == 0 {
		t.Fatal("expected repeated edit to activate learned tell")
	}
	insp := humanize.Inspect("I orchestrate APIs.", humanize.Options{LearnedTells: tells})
	if len(insp.Findings) == 0 {
		t.Fatalf("expected learned tell to trigger inspection finding")
	}
}

func FuzzHumanizeLayer1And2(f *testing.F) {
	f.Add("Built\u200B a robust API — seamlessly.")
	f.Add("`--flag` https://example.test/x—y")
	f.Add("")
	f.Fuzz(func(t *testing.T, s string) {
		if len(s) > 16*1024 {
			t.Skip()
		}
		cleaned, _ := humanize.SanitizeLayer1(s)
		_, _ = humanize.AnalyzeLayer2(cleaned, humanize.Options{EnforceBurstiness: true})
	})
}

type staticRewriteProvider struct {
	text string
}

func (s staticRewriteProvider) Name() string           { return "static-rw" }
func (s staticRewriteProvider) IsLocal() bool          { return true }
func (s staticRewriteProvider) TrainsOnFreeTier() bool { return false }
func (s staticRewriteProvider) CostTier() string       { return "local_free" }
func (s staticRewriteProvider) ListModels(context.Context) ([]provider.ModelInfo, error) {
	return []provider.ModelInfo{{ID: "rw-1", Provider: "static-rw", IsFree: true}}, nil
}
func (s staticRewriteProvider) Generate(context.Context, provider.GenerateRequest) (provider.GenerateResponse, error) {
	return provider.GenerateResponse{Text: s.text, Provider: "static-rw", Model: "rw-1"}, nil
}
func (s staticRewriteProvider) HealthCheck(context.Context) provider.HealthStatus {
	return provider.HealthStatus{Provider: "static-rw", OK: true, Local: true}
}

func TestPlane14DisabledBypassAndLayer3Guardrails(t *testing.T) {
	// Plane-14 tag character removal and U+E0020 label.
	raw := "Hello\U000E0020world"
	cleaned, findings := humanize.SanitizeLayer1(raw)
	if strings.ContainsRune(cleaned, '\U000E0020') {
		t.Fatalf("expected Plane-14 tag removed, got %q", cleaned)
	}
	foundLabel := false
	for _, f := range findings {
		if strings.Contains(f.Snippet, "U+E0020") || strings.Contains(f.Message, "U+E0020") {
			foundLabel = true
		}
	}
	if !foundLabel {
		t.Fatalf("expected U+E0020 label in findings, got %+v", findings)
	}

	// Disabled bypass leaves text untouched.
	bypassInput := "I am excited to leverage\u200B robust APIs — fast."
	rep := humanize.Run(context.Background(), bypassInput, humanize.Options{Disabled: true, SanitizeUnicode: true})
	if rep.CleanedText != bypassInput || rep.Fixes != 0 || len(rep.Findings) != 0 {
		t.Fatalf("expected Disabled=true no-op, got %+v", rep)
	}

	// Layer-3 rejects AI rewrite that alters metrics (42% -> 90%).
	line := "I used leverage to cut p99 latency by 42%."
	badMetricRt := router.New(router.Options{Mode: domain.AIModeAuto}, staticRewriteProvider{text: "I cut p99 latency by 90%."})
	resMetric := humanize.Run(context.Background(), line, humanize.Options{Router: badMetricRt})
	if !strings.Contains(resMetric.CleanedText, "42%") || strings.Contains(resMetric.CleanedText, "90%") {
		t.Fatalf("Layer-3 must reject altered metrics, got %q", resMetric.CleanedText)
	}

	// Layer-3 rejects AI rewrite that introduces a hard never_claim.
	badClaimRt := router.New(router.Options{Mode: domain.AIModeAuto}, staticRewriteProvider{text: "I cut p99 latency by 42% on Kubernetes."})
	resClaim := humanize.Run(context.Background(), line, humanize.Options{
		Router:      badClaimRt,
		NeverClaims: []domain.NeverClaim{{PatternOrConcept: "Kubernetes", Severity: "hard"}},
	})
	if strings.Contains(resClaim.CleanedText, "Kubernetes") {
		t.Fatalf("Layer-3 must reject hard never_claim, got %q", resClaim.CleanedText)
	}
}

func TestLayer4ProtectsTechnicalSkillsAndPromotesRepeatedTells(t *testing.T) {
	ctx := context.Background()
	st := &fakeHumanizerStore{}

	cands1, err := humanize.RecordEdit(ctx, st, 1, "cover_letter", "demo", "I tuned postgresql databases thoughtfully.", "I tuned databases.")
	if err != nil {
		t.Fatalf("RecordEdit 1: %v", err)
	}
	for _, c := range cands1 {
		if strings.EqualFold(c.Pattern, "postgresql") {
			t.Fatalf("technical skill postgresql must be ignored, got %+v", cands1)
		}
	}
	active1, _ := st.ListActiveLearnedAITells(ctx, 1)
	for _, a := range active1 {
		if strings.EqualFold(a.Pattern, "thoughtfully") {
			t.Fatalf("non-immediate word thoughtfully should not activate on first edit, got %+v", active1)
		}
	}

	// Second edit removes the same non-immediate phrase -> fake store simulates SQL hit_count >= 2 promotion if we check hit count.
	if _, err := humanize.RecordEdit(ctx, st, 1, "cover_letter", "demo", "He worked thoughtfully on APIs.", "He worked on APIs."); err != nil {
		t.Fatalf("RecordEdit 2: %v", err)
	}
	var seenThoughtfully int
	for _, tell := range st.tells {
		if tell.Pattern == "thoughtfully" {
			seenThoughtfully = tell.HitCount
		}
	}
	if seenThoughtfully != 2 {
		t.Fatalf("expected thoughtfully hit_count=2 after two edits, got %d", seenThoughtfully)
	}
}

type countingRewriteProvider struct {
	calls int
	text  string
}

func (p *countingRewriteProvider) Name() string           { return "count" }
func (p *countingRewriteProvider) IsLocal() bool          { return true }
func (p *countingRewriteProvider) TrainsOnFreeTier() bool { return false }
func (p *countingRewriteProvider) CostTier() string       { return "local_free" }
func (p *countingRewriteProvider) ListModels(_ context.Context) ([]provider.ModelInfo, error) {
	return nil, nil
}
func (p *countingRewriteProvider) HealthCheck(_ context.Context) provider.HealthStatus {
	return provider.HealthStatus{Provider: "count", OK: true}
}
func (p *countingRewriteProvider) Generate(_ context.Context, _ provider.GenerateRequest) (provider.GenerateResponse, error) {
	p.calls++
	return provider.GenerateResponse{Text: p.text, Provider: "count", Model: "m1"}, nil
}

func TestLayer3PrefersDeterministicFixBeforeAIRouter(t *testing.T) {
	cp := &countingRewriteProvider{text: "Built reliable Go services."}
	rt := router.New(router.Options{Mode: domain.AIModeAuto}, cp)

	// Known banned words resolved deterministically must burn 0 LLM calls.
	rep := humanize.Run(context.Background(), "Leveraged robust Go services.", humanize.Options{Router: rt})
	if cp.calls != 0 {
		t.Fatalf("expected 0 AI calls for deterministic-fixable line, got %d", cp.calls)
	}
	if strings.Contains(strings.ToLower(rep.CleanedText), "leverag") || strings.Contains(strings.ToLower(rep.CleanedText), "robust") {
		t.Fatalf("expected deterministic cleanup, got %q", rep.CleanedText)
	}

	// Custom unmatched banned phrase must still escalate to the AI router.
	cp2 := &countingRewriteProvider{text: "Built fast Go services."}
	rt2 := router.New(router.Options{Mode: domain.AIModeAuto}, cp2)
	rep2 := humanize.Run(context.Background(), "Built bespoke quantum synergy services.", humanize.Options{
		Router:        rt2,
		BannedPhrases: []string{"bespoke quantum"},
	})
	if cp2.calls == 0 {
		t.Fatal("expected AI router call for unmatched custom banned phrase")
	}
	if strings.Contains(strings.ToLower(rep2.CleanedText), "bespoke quantum") {
		t.Fatalf("expected AI rewrite to remove custom banned phrase, got %q", rep2.CleanedText)
	}
}
