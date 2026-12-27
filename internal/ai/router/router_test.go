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
	calls  []ports.AICallRecord
	ledger map[string]ports.QuotaLedgerEntry
}

func (s *memAIStore) PromptCacheGet(context.Context, int64, string) (ports.PromptCacheEntry, bool, error) {
	return ports.PromptCacheEntry{}, false, nil
}
func (s *memAIStore) PromptCachePut(context.Context, int64, ports.PromptCacheEntry) error { return nil }
func (s *memAIStore) RecordAICall(_ context.Context, _ int64, rec ports.AICallRecord) error {
	s.calls = append(s.calls, rec)
	return nil
}
func (s *memAIStore) SummarizeAICallsSince(context.Context, int64, time.Time) (ports.AICallSummary, error) {
	return ports.AICallSummary{Calls: len(s.calls)}, nil
}
func (s *memAIStore) UpsertQuotaLedger(_ context.Context, _ int64, entry ports.QuotaLedgerEntry) error {
	if s.ledger == nil {
		s.ledger = make(map[string]ports.QuotaLedgerEntry)
	}
	s.ledger[entry.Provider+":"+entry.Model] = entry
	return nil
}
func (s *memAIStore) ListQuotaLedger(context.Context, int64) ([]ports.QuotaLedgerEntry, error) {
	out := make([]ports.QuotaLedgerEntry, 0, len(s.ledger))
	for _, e := range s.ledger {
		out = append(out, e)
	}
	return out, nil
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

func TestRetryAfterHydrationAndPinnedModelDownshift(t *testing.T) {
	ctx := context.Background()
	now := testkit.FixedUTC
	cdUntil := now.Add(2 * time.Minute)
	expiredReset := now.Add(-1 * time.Hour)
	futureReset := now.Add(6 * time.Hour)

	store := &memAIStore{
		ledger: map[string]ports.QuotaLedgerEntry{
			"openrouter:paid-x": {
				Provider:      "openrouter",
				Model:         "paid-x",
				RPDUsedToday:  4,
				TokensUsedDay: 500,
				ResetAt:       &futureReset,
			},
			"groq:free-m": {
				Provider:      "groq",
				Model:         "free-m",
				RPDUsedToday:  2,
				TokensUsedDay: 100,
				CooldownUntil: &cdUntil,
				ResetAt:       &futureReset,
			},
			"expired:old": {
				Provider:      "expired",
				Model:         "old",
				RPDUsedToday:  99,
				TokensUsedDay: 99999,
				CooldownUntil: &cdUntil,
				ResetAt:       &expiredReset,
			},
		},
	}

	pOR := &mockProv{
		name:     "openrouter",
		costTier: "cloud_free",
		fn: func(req provider.GenerateRequest) (provider.GenerateResponse, error) {
			if req.Model == "trigger-rl" {
				return provider.GenerateResponse{}, domain.NewError(domain.ErrKindRateLimited, "mock", "429", domain.ErrRateLimited).WithRetryAfter(9 * time.Second)
			}
			return provider.GenerateResponse{Text: "ok:" + req.Model, Provider: "openrouter", Model: req.Model, TokensIn: 10, TokensOut: 5}, nil
		},
	}
	pGroq := &mockProv{
		name:     "groq",
		costTier: "cloud_free",
		fn: func(provider.GenerateRequest) (provider.GenerateResponse, error) {
			return provider.GenerateResponse{Text: "groq", Provider: "groq", Model: "free-m"}, nil
		},
	}
	pExp := &mockProv{
		name:     "expired",
		costTier: "cloud_free",
		fn: func(provider.GenerateRequest) (provider.GenerateResponse, error) {
			return provider.GenerateResponse{Text: "exp", Provider: "expired", Model: "old"}, nil
		},
	}

	rt := router.New(router.Options{
		Mode:                  domain.AIModePinned,
		PinnedModel:           "openrouter:paid-x",
		ForceCheapForTrivial:  true,
		DailyCloudTokenBudget: 10000,
		AIStore:               store,
		UserID:                1,
		Now:                   func() time.Time { return now },
	}, pOR, pGroq, pExp)
	rt.RefreshModels(ctx)

	// T2_STANDARD uses parsed PinnedModel ("paid-x") and accumulates on hydrated count (4 -> 5).
	resp, err := rt.Generate(ctx, provider.GenerateRequest{Tier: domain.TierStandard, Prompt: "deep task"})
	if err != nil {
		t.Fatalf("pinned standard Generate: %v", err)
	}
	if resp.Text != "ok:paid-x" {
		t.Fatalf("expected pinned model paid-x, got %q", resp.Text)
	}
	if got := store.ledger["openrouter:paid-x"]; got.RPDUsedToday != 5 || got.TokensUsedDay != 515 {
		t.Fatalf("expected hydrated ledger increment to (5, 515), got %+v", got)
	}

	// T1_NANO downshifts even when candidate is PinnedProvider.
	respNano, err := rt.Generate(ctx, provider.GenerateRequest{Tier: domain.TierNano, Prompt: "tiny task"})
	if err != nil {
		t.Fatalf("nano downshift Generate: %v", err)
	}
	if respNano.Text != "ok:openrouter-free" {
		t.Fatalf("expected free model downshift on pinned provider, got %q", respNano.Text)
	}

	// Retry-After duration propagates into persisted cooldown_until.
	_, _ = rt.Generate(ctx, provider.GenerateRequest{Tier: domain.TierStandard, Model: "trigger-rl", Prompt: "hit 429"})
	rlEntry := store.ledger["openrouter:trigger-rl"]
	if rlEntry.CooldownUntil == nil || !rlEntry.CooldownUntil.Equal(now.Add(9*time.Second)) {
		t.Fatalf("expected Retry-After cooldown %v, got %+v", now.Add(9*time.Second), rlEntry.CooldownUntil)
	}

	// Next T1_NANO request fails over past cooled-down openrouter & groq to expired (reset) provider.
	respFailover, err := rt.Generate(ctx, provider.GenerateRequest{Tier: domain.TierNano, Prompt: "failover nano"})
	if err != nil {
		t.Fatalf("expected failover to expired provider, got %v", err)
	}
	if respFailover.Provider != "expired" {
		t.Fatalf("expected provider expired, got %q", respFailover.Provider)
	}
	if pGroq.calls != 0 {
		t.Fatalf("expected cooled-down hydrated groq provider to be skipped, calls=%d", pGroq.calls)
	}
	if pExp.calls != 1 {
		t.Fatalf("expected expired ledger entry to be ignored and callable, calls=%d", pExp.calls)
	}
}

func TestQuotaHydrationDisabledReasonRPMOrderingAndLazyDiscovery(t *testing.T) {
	ctx := context.Background()
	now := testkit.FixedUTC
	futureReset := now.Add(6 * time.Hour)
	zeroRPM := 0
	tenRPM := 10

	store := &memAIStore{
		ledger: map[string]ports.QuotaLedgerEntry{
			"blocked-hydrated:m": {
				Provider:       "blocked-hydrated",
				Model:          "m",
				DisabledReason: "region refused earlier",
				ResetAt:        &futureReset,
			},
			"rpm-empty:m": {
				Provider:     "rpm-empty",
				Model:        "m",
				RPMRemaining: &zeroRPM,
				ResetAt:      &futureReset,
			},
			"rpm-healthy:m": {
				Provider:     "rpm-healthy",
				Model:        "m",
				RPMRemaining: &tenRPM,
				ResetAt:      &futureReset,
			},
		},
	}

	pBlocked := &mockProv{
		name: "blocked-hydrated", costTier: "cloud_free",
		fn: func(provider.GenerateRequest) (provider.GenerateResponse, error) {
			return provider.GenerateResponse{Text: "bad"}, nil
		},
	}
	pEmpty := &mockProv{
		name: "rpm-empty", costTier: "cloud_free",
		fn: func(provider.GenerateRequest) (provider.GenerateResponse, error) {
			return provider.GenerateResponse{Text: "empty"}, nil
		},
	}
	pHealthy := &mockProv{
		name: "rpm-healthy", costTier: "cloud_free",
		fn: func(req provider.GenerateRequest) (provider.GenerateResponse, error) {
			return provider.GenerateResponse{Text: "healthy:" + req.Model, Provider: "rpm-healthy", Model: req.Model}, nil
		},
	}

	rt := router.New(router.Options{
		Mode:                   domain.AIModeAuto,
		AutoDiscoverFreeModels: true,
		AIStore:                store,
		UserID:                 1,
		Now:                    func() time.Time { return now },
	}, pBlocked, pEmpty, pHealthy)

	resp, err := rt.Generate(ctx, provider.GenerateRequest{
		Tier:   domain.TierStandard,
		Prompt: "pick healthy model",
	})
	if err != nil {
		t.Fatalf("Generate: %v", err)
	}
	if resp.Provider != "rpm-healthy" {
		t.Fatalf("expected rpm-healthy selected before rpm-empty, got %q", resp.Provider)
	}
	if resp.Model != "rpm-healthy-free" {
		t.Fatalf("expected lazily discovered model rpm-healthy-free, got %q", resp.Model)
	}
	if pBlocked.calls != 0 || pEmpty.calls != 0 {
		t.Fatalf("expected blocked=%d empty=%d calls to be 0", pBlocked.calls, pEmpty.calls)
	}
	if reason, dis := rt.IsDisabled("blocked-hydrated"); !dis || reason != "region refused earlier" {
		t.Fatalf("expected hydrated disabledReason, got dis=%v reason=%q", dis, reason)
	}
}
