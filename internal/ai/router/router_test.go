package router_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/pya-h/JobMate/internal/ai/provider"
	"github.com/pya-h/JobMate/internal/ai/redact"
	"github.com/pya-h/JobMate/internal/ai/router"
	"github.com/pya-h/JobMate/internal/domain"
	"github.com/pya-h/JobMate/internal/ports"
	"github.com/pya-h/JobMate/internal/testkit"
)

func TestMain(m *testing.M) {
	testkit.VerifyNoLeaks(m)
}

type mockProv struct {
	name     string
	local    bool
	trains   bool
	costTier string
	calls    int
	lastReq  provider.GenerateRequest
	fn       func(req provider.GenerateRequest) (provider.GenerateResponse, error)
}

func (m *mockProv) Name() string           { return m.name }
func (m *mockProv) IsLocal() bool          { return m.local }
func (m *mockProv) TrainsOnFreeTier() bool { return m.trains }
func (m *mockProv) CostTier() string       { return m.costTier }
func (m *mockProv) ListModels(context.Context) ([]provider.ModelInfo, error) {
	return []provider.ModelInfo{{ID: m.name + "-free", Provider: m.name, IsFree: true}}, nil
}
func (m *mockProv) Generate(_ context.Context, req provider.GenerateRequest) (provider.GenerateResponse, error) {
	m.calls++
	m.lastReq = req
	return m.fn(req)
}
func (m *mockProv) HealthCheck(context.Context) provider.HealthStatus {
	return provider.HealthStatus{Provider: m.name, OK: true, Local: m.local}
}

type memAIStore struct {
	calls []ports.AICallRecord
}

func (s *memAIStore) PromptCacheGet(context.Context, int64, string) (ports.PromptCacheEntry, bool, error) {
	return ports.PromptCacheEntry{}, false, nil
}
func (s *memAIStore) PromptCachePut(context.Context, int64, ports.PromptCacheEntry) error { return nil }
func (s *memAIStore) RecordAICall(_ context.Context, _ int64, rec ports.AICallRecord) error {
	s.calls = append(s.calls, rec)
	return nil
}
func (s *memAIStore) UpsertQuotaLedger(context.Context, int64, ports.QuotaLedgerEntry) error {
	return nil
}
func (s *memAIStore) ListQuotaLedger(context.Context, int64) ([]ports.QuotaLedgerEntry, error) {
	return nil, nil
}

func TestFailover429Permanent403PrivacyAndBatching(t *testing.T) {
	ctx := context.Background()
	p403 := &mockProv{
		name: "blocked-cloud", costTier: "cloud_free",
		fn: func(provider.GenerateRequest) (provider.GenerateResponse, error) {
			return provider.GenerateResponse{}, domain.NewError(domain.ErrKindRegionRefused, "mock", "region blocked", domain.ErrRegionRefused)
		},
	}
	p429 := &mockProv{
		name: "limited-cloud", costTier: "cloud_free",
		fn: func(provider.GenerateRequest) (provider.GenerateResponse, error) {
			return provider.GenerateResponse{}, domain.NewError(domain.ErrKindRateLimited, "mock", "429", domain.ErrRateLimited)
		},
	}
	pTrain := &mockProv{
		name: "gemini-free", costTier: "cloud_free", trains: true,
		fn: func(provider.GenerateRequest) (provider.GenerateResponse, error) {
			return provider.GenerateResponse{Text: "should-not-run"}, nil
		},
	}
	pGood := &mockProv{
		name: "openrouter", costTier: "cloud_free",
		fn: func(req provider.GenerateRequest) (provider.GenerateResponse, error) {
			if strings.Contains(req.Prompt, "alex@example.test") {
				t.Fatalf("PII leaked to cloud provider: %q", req.Prompt)
			}
			return provider.GenerateResponse{
				Text:      "Reply for " + req.Prompt,
				Provider:  "openrouter",
				Model:     "or-free",
				TokensIn:  10,
				TokensOut: 5,
			}, nil
		},
	}

	store := &memAIStore{}
	rt := router.New(router.Options{
		Mode:                   domain.AIModeAuto,
		ForceCheapForTrivial:   true,
		AllowTrainingProviders: false,
		RedactPIIForCloud:      true,
		Redactor:               redact.New(domain.Identity{FullName: "Alex Example", Email: "alex@example.test"}),
		AIStore:                store,
		UserID:                 1,
		Now:                    func() time.Time { return testkit.FixedUTC },
	}, p403, p429, pTrain, pGood)

	resp, err := rt.Generate(ctx, provider.GenerateRequest{
		Tier:   domain.TierStandard,
		Prompt: "Hello Alex Example (alex@example.test)",
	})
	if err != nil {
		t.Fatalf("Generate: %v", err)
	}
	if !strings.Contains(resp.Text, "alex@example.test") {
		t.Fatalf("expected restored PII in returned text, got %q", resp.Text)
	}
	if pTrain.calls != 0 {
		t.Fatalf("training provider must be skipped when AllowTrainingProviders=false")
	}
	if _, disabled := rt.IsDisabled("blocked-cloud"); !disabled {
		t.Fatalf("expected 403 provider to be permanently disabled for session")
	}

	// Second call with identical prompt must hit prompt cache (0 extra provider calls).
	prevCalls := pGood.calls
	if _, err := rt.Generate(ctx, provider.GenerateRequest{
		Tier:   domain.TierStandard,
		Prompt: "Hello Alex Example (alex@example.test)",
	}); err != nil {
		t.Fatalf("cached Generate: %v", err)
	}
	if pGood.calls != prevCalls {
		t.Fatalf("expected prompt cache hit with 0 extra provider calls")
	}
	if p403.calls != 1 {
		t.Fatalf("disabled 403 provider must not be retried")
	}
	if len(store.calls) < 3 {
		t.Fatalf("expected audit records for failures + success, got %d", len(store.calls))
	}

	// T1_NANO batching of 25 items into 1 request + forced downshift over paid pinned provider.
	pPaid := &mockProv{
		name: "openai", costTier: "paid",
		fn: func(provider.GenerateRequest) (provider.GenerateResponse, error) {
			return provider.GenerateResponse{Text: `["paid"]`}, nil
		},
	}
	pLocal := &mockProv{
		name: "strata", local: true, costTier: "local_free",
		fn: func(provider.GenerateRequest) (provider.GenerateResponse, error) {
			out := make([]string, 25)
			for i := range out {
				out[i] = "keep"
			}
			b, _ := json.Marshal(out)
			return provider.GenerateResponse{Text: string(b), Provider: "strata", Model: "qwen"}, nil
		},
	}
	batchRt := router.New(router.Options{
		Mode:                 domain.AIModePinned,
		PinnedProvider:       "openai",
		ForceCheapForTrivial: true,
	}, pPaid, pLocal)
	items := make([]string, 25)
	for i := range items {
		items[i] = "role"
	}
	got, err := batchRt.GenerateBatchNano(ctx, "classify", items, 25)
	if err != nil {
		t.Fatalf("GenerateBatchNano: %v", err)
	}
	if len(got) != 25 || pLocal.calls != 1 || pPaid.calls != 0 {
		t.Fatalf("expected 1 batched local call and 0 paid calls, got len=%d local=%d paid=%d", len(got), pLocal.calls, pPaid.calls)
	}

	// Reset clocks sanity check.
	gReset := router.NextResetClock("gemini", testkit.FixedUTC)
	cReset := router.NextResetClock("cloudflare", testkit.FixedUTC)
	if gReset.Equal(*cReset) {
		t.Fatalf("expected Gemini (Pacific) and Cloudflare (UTC) reset clocks to differ")
	}
}
