package bench_test

import (
	"context"
	"strings"
	"testing"

	"github.com/pya-h/JobMate/internal/ai/bench"
	"github.com/pya-h/JobMate/internal/ai/provider"
	"github.com/pya-h/JobMate/internal/testkit"
)

func TestMain(m *testing.M) {
	testkit.VerifyNoLeaks(m)
}

type benchMock struct{}

func (benchMock) Name() string           { return "mock-strata" }
func (benchMock) IsLocal() bool          { return true }
func (benchMock) TrainsOnFreeTier() bool { return false }
func (benchMock) CostTier() string       { return "local_free" }
func (benchMock) ListModels(context.Context) ([]provider.ModelInfo, error) {
	return nil, nil
}
func (benchMock) HealthCheck(context.Context) provider.HealthStatus {
	return provider.HealthStatus{Provider: "mock-strata", OK: true}
}
func (benchMock) Generate(_ context.Context, req provider.GenerateRequest) (provider.GenerateResponse, error) {
	switch {
	case strings.Contains(req.Prompt, "valid JSON"):
		return provider.GenerateResponse{Text: `{"role":"backend","remote":true}`, LatencyMs: 12}, nil
	case strings.Contains(req.Prompt, "ELIGIBLE or INELIGIBLE"):
		return provider.GenerateResponse{Text: "ELIGIBLE", LatencyMs: 10}, nil
	default:
		return provider.GenerateResponse{Text: "no", LatencyMs: 9}, nil
	}
}

func TestGoldenSuiteAndThompson(t *testing.T) {
	res := bench.RunSuite(context.Background(), benchMock{})
	if res.Passed != res.Total || res.Score != 1.0 {
		t.Fatalf("expected 3/3 pass, got %+v", res)
	}
	tr := bench.NewThompsonTracker(42)
	for i := 0; i < 20; i++ {
		tr.Observe("good", true)
		tr.Observe("bad", false)
	}
	goodScore, ok := tr.Score("good")
	if !ok || goodScore < 0.8 {
		t.Fatalf("expected high posterior for good arm, got %.2f", goodScore)
	}
	if pick := tr.PickBest([]string{"bad", "good"}); pick != "good" {
		t.Fatalf("expected Thompson picker to choose good, got %q", pick)
	}
}
