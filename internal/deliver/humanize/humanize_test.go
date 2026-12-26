package humanize_test

import (
	"context"
	"strings"
	"testing"

	"github.com/pya-h/JobMate/internal/deliver/humanize"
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
		prev.Active = prev.Active || tell.Active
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
