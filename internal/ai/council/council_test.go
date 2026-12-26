package council_test

import (
	"context"
	"strings"
	"testing"

	"github.com/pya-h/JobMate/internal/ai/council"
	"github.com/pya-h/JobMate/internal/ai/provider"
	"github.com/pya-h/JobMate/internal/testkit"
)

func TestMain(m *testing.M) {
	testkit.VerifyNoLeaks(m)
}

type staticProv struct {
	name   string
	text   string
	called int
}

func (p *staticProv) Name() string           { return p.name }
func (p *staticProv) IsLocal() bool          { return true }
func (p *staticProv) TrainsOnFreeTier() bool { return false }
func (p *staticProv) CostTier() string       { return "local_free" }
func (p *staticProv) ListModels(context.Context) ([]provider.ModelInfo, error) {
	return nil, nil
}
func (p *staticProv) HealthCheck(context.Context) provider.HealthStatus {
	return provider.HealthStatus{Provider: p.name, OK: true}
}
func (p *staticProv) Generate(context.Context, provider.GenerateRequest) (provider.GenerateResponse, error) {
	p.called++
	return provider.GenerateResponse{Text: p.text, Provider: p.name, Model: p.name + "-m"}, nil
}

func parseSimple(raw string) (string, []string) {
	parts := strings.Split(raw, "|")
	verdict := strings.TrimSpace(parts[0])
	var ev []string
	if len(parts) > 1 {
		ev = strings.Split(parts[1], ",")
	}
	return verdict, ev
}

func TestCouncilEarlyExitAndAnonymizedJudge(t *testing.T) {
	ctx := context.Background()

	// Case 1: Agreement with overlapping evidence -> skip judge.
	p1 := &staticProv{name: "strata", text: "ELIGIBLE|deel,contractor"}
	p2 := &staticProv{name: "openrouter", text: "ELIGIBLE|deel,remote"}
	judge := &staticProv{name: "judge", text: "SYNTHESIZED"}
	res, err := council.Run(ctx, council.Spec{
		Proposers: []provider.Provider{p1, p2},
		Judge:     judge,
		Parse:     parseSimple,
		Seed:      7,
	}, provider.GenerateRequest{Prompt: "Check eligibility"})
	if err != nil {
		t.Fatalf("council early-exit: %v", err)
	}
	if !res.JudgeSkipped || judge.called != 0 || res.FinalVerdict != "ELIGIBLE" {
		t.Fatalf("expected judge skipped with ELIGIBLE verdict, got %+v (judge calls=%d)", res, judge.called)
	}

	// Case 2: Disagreement -> anonymized Judge runs.
	d1 := &staticProv{name: "strata", text: "ELIGIBLE|deel"}
	d2 := &staticProv{name: "openrouter", text: "INELIGIBLE|us-only"}
	judge2 := &staticProv{name: "judge", text: "NEEDS_DEEP_RESEARCH|conflicting"}
	res2, err := council.Run(ctx, council.Spec{
		Proposers: []provider.Provider{d1, d2},
		Judge:     judge2,
		Parse:     parseSimple,
		Seed:      9,
	}, provider.GenerateRequest{Prompt: "Check eligibility"})
	if err != nil {
		t.Fatalf("council judge path: %v", err)
	}
	if res2.JudgeSkipped || judge2.called != 1 || res2.FinalVerdict != "NEEDS_DEEP_RESEARCH" {
		t.Fatalf("expected judge call and NEEDS_DEEP_RESEARCH, got %+v", res2)
	}

	// Case 3: Matching verdict where one proposer lacks evidence -> do not skip judge.
	e1 := &staticProv{name: "strata", text: "ELIGIBLE|deel"}
	e2 := &staticProv{name: "openrouter", text: "ELIGIBLE|"}
	judge3 := &staticProv{name: "judge", text: "ELIGIBLE|verified"}
	res3, err := council.Run(ctx, council.Spec{
		Proposers: []provider.Provider{e1, e2},
		Judge:     judge3,
		Parse:     parseSimple,
		Seed:      11,
	}, provider.GenerateRequest{Prompt: "Check eligibility"})
	if err != nil {
		t.Fatalf("council missing-evidence path: %v", err)
	}
	if res3.JudgeSkipped || judge3.called != 1 {
		t.Fatalf("expected judge call when one proposer omits evidence, got %+v", res3)
	}
}
