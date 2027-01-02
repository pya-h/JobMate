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
			"groq:groq-free": {
				Provider:      "groq",
				Model:         "groq-free",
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

type catalogMockProv struct {
	mockProv
	models  []provider.ModelInfo
	baseURL string
}

func (c *catalogMockProv) ListModels(context.Context) ([]provider.ModelInfo, error) {
	return c.models, nil
}

func (c *catalogMockProv) BaseURL() string {
	return c.baseURL
}

func TestFreeVsAllModelScopeAndPerModelCooldown(t *testing.T) {
	ctx := context.Background()
	now := testkit.FixedUTC

	pPaid := &catalogMockProv{
		mockProv: mockProv{
			name: "openai", costTier: "paid",
			fn: func(req provider.GenerateRequest) (provider.GenerateResponse, error) {
				return provider.GenerateResponse{Text: "paid:" + req.Model, Provider: "openai", Model: req.Model}, nil
			},
		},
		models: []provider.ModelInfo{
			{ID: "gpt-4.1-pro", Provider: "openai", IsFree: false, ContextWindow: 128000},
		},
	}
	pMixed := &catalogMockProv{
		mockProv: mockProv{
			name: "openrouter", costTier: "cloud_free",
			fn: func(req provider.GenerateRequest) (provider.GenerateResponse, error) {
				if req.Model == "meta/llama-3.3-70b-instruct:free" {
					return provider.GenerateResponse{}, domain.NewError(domain.ErrKindRateLimited, "mock", "429", domain.ErrRateLimited).WithRetryAfter(30 * time.Second)
				}
				return provider.GenerateResponse{Text: "or:" + req.Model, Provider: "openrouter", Model: req.Model}, nil
			},
		},
		models: []provider.ModelInfo{
			{ID: "anthropic/claude-opus-4", Provider: "openrouter", IsFree: false, ContextWindow: 200000},
			{ID: "meta/llama-3.3-70b-instruct:free", Provider: "openrouter", IsFree: true, ContextWindow: 128000},
			{ID: "qwen/qwen2.5-coder-32b-instruct:free", Provider: "openrouter", IsFree: true, ContextWindow: 32768},
		},
	}

	pBackupFree := &catalogMockProv{
		mockProv: mockProv{
			name: "groq", costTier: "cloud_free",
			fn: func(req provider.GenerateRequest) (provider.GenerateResponse, error) {
				return provider.GenerateResponse{Text: "groq:" + req.Model, Provider: "groq", Model: req.Model}, nil
			},
		},
		models: []provider.ModelInfo{
			{ID: "llama-3.1-8b-instant", Provider: "groq", IsFree: true, ContextWindow: 32768},
		},
	}

	// Free mode must pick at most one model per provider: after OpenRouter hits 429,
	// it must NOT hammer OpenRouter's second free model and must fail over to Groq.
	rtFree := router.New(router.Options{
		Mode:                   domain.AIModeAuto,
		ModelScope:             domain.AIModelScopeFree,
		ExecutionMode:          domain.AIExecutionSingle,
		AutoDiscoverFreeModels: true,
		Now:                    func() time.Time { return now },
	}, pPaid, pMixed, pBackupFree)
	resp, err := rtFree.Generate(ctx, provider.GenerateRequest{Tier: domain.TierDeep, Prompt: "hard task"})
	if err != nil {
		t.Fatalf("free Generate: %v", err)
	}
	if resp.Provider != "groq" || resp.Model != "llama-3.1-8b-instant" {
		t.Fatalf("expected failover to distinct free provider groq, got %s:%s", resp.Provider, resp.Model)
	}
	if pMixed.calls != 1 {
		t.Fatalf("expected at most 1 call to openrouter in free mode, got %d", pMixed.calls)
	}
	if pPaid.calls != 0 {
		t.Fatalf("paid provider must never be called in free mode, calls=%d", pPaid.calls)
	}

	// All mode should pick the strongest model across all providers (paid allowed).
	rtAll := router.New(router.Options{
		Mode:                   domain.AIModeAuto,
		ModelScope:             domain.AIModelScopeAll,
		ExecutionMode:          domain.AIExecutionSingle,
		AutoDiscoverFreeModels: true,
		Now:                    func() time.Time { return now },
	}, pPaid, pMixed)
	respAll, err := rtAll.Generate(ctx, provider.GenerateRequest{Tier: domain.TierDeep, Prompt: "all-mode task"})
	if err != nil {
		t.Fatalf("all Generate: %v", err)
	}
	if respAll.Provider != "openai" || respAll.Model != "gpt-4.1-pro" {
		t.Fatalf("expected best overall model in all mode, got %s:%s", respAll.Provider, respAll.Model)
	}
}

func TestBatchModeSelectsSubsetWithDiversityAndSkipsUnreachableLocal(t *testing.T) {
	ctx := context.Background()
	now := testkit.FixedUTC

	// Unreachable local loopback endpoint must be skipped without calling Generate.
	pOfflineLocal := &catalogMockProv{
		mockProv: mockProv{
			name: "strata", local: true, costTier: "local_free",
			fn: func(req provider.GenerateRequest) (provider.GenerateResponse, error) {
				t.Fatalf("unreachable local provider must not be called")
				return provider.GenerateResponse{}, nil
			},
		},
		baseURL: "http://127.0.0.1:1/v1",
		models:  []provider.ModelInfo{{ID: "qwen-local", Provider: "strata", IsFree: true}},
	}

	makeCloud := func(name string) *catalogMockProv {
		return &catalogMockProv{
			mockProv: mockProv{
				name: name, costTier: "cloud_free",
				fn: func(req provider.GenerateRequest) (provider.GenerateResponse, error) {
					if strings.Contains(req.Prompt, "Candidate A") {
						return provider.GenerateResponse{Text: "SYNTH:" + name, Provider: name, Model: req.Model, TokensIn: 5, TokensOut: 5}, nil
					}
					return provider.GenerateResponse{Text: "draft from " + name, Provider: name, Model: req.Model, TokensIn: 3, TokensOut: 2}, nil
				},
			},
			models: []provider.ModelInfo{
				{ID: name + "-70b-free", Provider: name, IsFree: true, ContextWindow: 128000},
				{ID: name + "-32b-free", Provider: name, IsFree: true, ContextWindow: 64000},
			},
		}
	}

	p1 := makeCloud("p1")
	p2 := makeCloud("p2")
	p3 := makeCloud("p3")
	p4 := makeCloud("p4")
	p5 := makeCloud("p5")

	rt := router.New(router.Options{
		Mode:                   domain.AIModeAuto,
		ModelScope:             domain.AIModelScopeFree,
		ExecutionMode:          domain.AIExecutionBatch,
		BatchSize:              2,
		AutoDiscoverFreeModels: true,
		Now:                    func() time.Time { return now },
	}, pOfflineLocal, p1, p2, p3, p4, p5)

	resp, err := rt.Generate(ctx, provider.GenerateRequest{
		Tier:   domain.TierDeep,
		Prompt: "evaluate this role",
	})
	if err != nil {
		t.Fatalf("batch Generate: %v", err)
	}
	if !strings.HasPrefix(resp.Text, "SYNTH:") {
		t.Fatalf("expected synthesized batch answer, got %q", resp.Text)
	}
	if pOfflineLocal.calls != 0 {
		t.Fatalf("offline local called %d times", pOfflineLocal.calls)
	}
	totalCalls := p1.calls + p2.calls + p3.calls + p4.calls + p5.calls
	if totalCalls != 3 { // 2 batch drafts + 1 synthesis call
		t.Fatalf("expected exactly 3 calls (2 batch + 1 synth), got %d (p1=%d p2=%d p3=%d p4=%d p5=%d)", totalCalls, p1.calls, p2.calls, p3.calls, p4.calls, p5.calls)
	}
	if p1.calls != 2 || p2.calls != 1 || p3.calls != 0 || p4.calls != 0 || p5.calls != 0 {
		t.Fatalf("expected diverse top-2 batch subset (p1 synth+draft, p2 draft), got p1=%d p2=%d p3=%d p4=%d p5=%d", p1.calls, p2.calls, p3.calls, p4.calls, p5.calls)
	}
}

func TestSharedStatePromptCacheDoesNotCollideAcrossSingleProviderRouters(t *testing.T) {
	shared := router.NewSharedState(1)
	pA := &mockProv{
		name: "cloud-a", costTier: "cloud_free",
		fn: func(provider.GenerateRequest) (provider.GenerateResponse, error) {
			return provider.GenerateResponse{Text: "reply-a", Provider: "cloud-a", Model: "a"}, nil
		},
	}
	pB := &mockProv{
		name: "cloud-b", costTier: "cloud_free",
		fn: func(provider.GenerateRequest) (provider.GenerateResponse, error) {
			return provider.GenerateResponse{Text: "reply-b", Provider: "cloud-b", Model: "b"}, nil
		},
	}
	rA := router.New(router.Options{Shared: shared, Mode: domain.AIModeAuto}, pA)
	rB := router.New(router.Options{Shared: shared, Mode: domain.AIModeAuto}, pB)

	req := provider.GenerateRequest{Tier: domain.TierDeep, Prompt: "identical prompt"}
	resA, err := rA.Generate(context.Background(), req)
	if err != nil {
		t.Fatalf("rA.Generate: %v", err)
	}
	resB, err := rB.Generate(context.Background(), req)
	if err != nil {
		t.Fatalf("rB.Generate: %v", err)
	}
	if resA.Text != "reply-a" || resB.Text != "reply-b" {
		t.Fatalf("cache collision across single-provider routers: A=%q B=%q", resA.Text, resB.Text)
	}
}

func TestFreeModeBatchStrictOneModelPerProvider(t *testing.T) {
	ctx := context.Background()
	now := testkit.FixedUTC
	p1 := &catalogMockProv{
		mockProv: mockProv{
			name: "p1", costTier: "cloud_free",
			fn: func(req provider.GenerateRequest) (provider.GenerateResponse, error) {
				return provider.GenerateResponse{Text: "only-p1", Provider: "p1", Model: req.Model}, nil
			},
		},
		models: []provider.ModelInfo{
			{ID: "p1-70b-free", Provider: "p1", IsFree: true, ContextWindow: 128000},
			{ID: "p1-32b-free", Provider: "p1", IsFree: true, ContextWindow: 64000},
			{ID: "p1-8b-free", Provider: "p1", IsFree: true, ContextWindow: 32000},
		},
	}

	rt := router.New(router.Options{
		Mode:                   domain.AIModeAuto,
		ModelScope:             domain.AIModelScopeFree,
		ExecutionMode:          domain.AIExecutionBatch,
		BatchSize:              3,
		AutoDiscoverFreeModels: true,
		Now:                    func() time.Time { return now },
	}, p1)
	resp, err := rt.Generate(ctx, provider.GenerateRequest{Tier: domain.TierDeep, Prompt: "single provider free batch"})
	if err != nil {
		t.Fatalf("Generate: %v", err)
	}
	if resp.Text != "only-p1" || p1.calls != 1 {
		t.Fatalf("expected exactly 1 call to p1 in free mode even with batch=3, got text=%q calls=%d", resp.Text, p1.calls)
	}
}

func TestRateLimitWaitAndRetryAndCancel(t *testing.T) {
	now := testkit.FixedUTC
	attempts := 0
	p := &mockProv{
		name: "groq", costTier: "cloud_free",
		fn: func(req provider.GenerateRequest) (provider.GenerateResponse, error) {
			attempts++
			if attempts == 1 {
				return provider.GenerateResponse{}, domain.NewError(domain.ErrKindRateLimited, "groq", "429", domain.ErrRateLimited).WithRetryAfter(3 * time.Second)
			}
			return provider.GenerateResponse{Text: "recovered", Provider: "groq", Model: req.Model}, nil
		},
	}
	slept := make([]time.Duration, 0, 1)
	rt := router.New(router.Options{
		Mode:             domain.AIModeAuto,
		ModelScope:       domain.AIModelScopeFree,
		MaxRateLimitWait: 10 * time.Second,
		Now:              func() time.Time { return now },
		Sleep: func(_ context.Context, d time.Duration) error {
			slept = append(slept, d)
			now = now.Add(d)
			return nil
		},
	}, p)
	resp, err := rt.Generate(context.Background(), provider.GenerateRequest{Tier: domain.TierStandard, Prompt: "wait test"})
	if err != nil {
		t.Fatalf("expected recovery after rate-limit wait, got %v", err)
	}
	if resp.Text != "recovered" || attempts != 2 || len(slept) != 1 || slept[0] != 3*time.Second {
		t.Fatalf("unexpected recovery state: text=%q attempts=%d slept=%v", resp.Text, attempts, slept)
	}

	// Cancel during wait aborts immediately.
	cctx, cancel := context.WithCancel(context.Background())
	p2 := &mockProv{
		name: "openrouter", costTier: "cloud_free",
		fn: func(provider.GenerateRequest) (provider.GenerateResponse, error) {
			return provider.GenerateResponse{}, domain.NewError(domain.ErrKindRateLimited, "or", "429", domain.ErrRateLimited).WithRetryAfter(5 * time.Second)
		},
	}
	rtCancel := router.New(router.Options{
		Mode:             domain.AIModeAuto,
		ModelScope:       domain.AIModelScopeFree,
		MaxRateLimitWait: 10 * time.Second,
		Now:              func() time.Time { return now },
		Sleep: func(ctx context.Context, _ time.Duration) error {
			cancel()
			return ctx.Err()
		},
	}, p2)
	if _, err := rtCancel.Generate(cctx, provider.GenerateRequest{Tier: domain.TierStandard, Prompt: "cancel test"}); err == nil {
		t.Fatal("expected cancellation error during rate-limit wait")
	}
}

func TestGroqOversizedRequestSkippedProactively(t *testing.T) {
	now := testkit.FixedUTC
	pGroq := &mockProv{
		name: "groq", costTier: "cloud_free",
		fn: func(provider.GenerateRequest) (provider.GenerateResponse, error) {
			t.Fatal("groq must be skipped proactively when estimated tokens exceed 8000 TPM")
			return provider.GenerateResponse{}, nil
		},
	}
	pCF := &mockProv{
		name: "cloudflare", costTier: "cloud_free",
		fn: func(req provider.GenerateRequest) (provider.GenerateResponse, error) {
			return provider.GenerateResponse{Text: "cf-ok", Provider: "cloudflare", Model: req.Model}, nil
		},
	}
	rt := router.New(router.Options{
		Mode:       domain.AIModeAuto,
		ModelScope: domain.AIModelScopeFree,
		Now:        func() time.Time { return now },
	}, pGroq, pCF)
	bigPrompt := strings.Repeat("a", 36000) // ~9000 tokens > Groq 8000 TPM
	resp, err := rt.Generate(context.Background(), provider.GenerateRequest{Tier: domain.TierStandard, Prompt: bigPrompt})
	if err != nil {
		t.Fatalf("expected failover to cloudflare, got %v", err)
	}
	if resp.Provider != "cloudflare" || pGroq.calls != 0 {
		t.Fatalf("unexpected provider=%s groqCalls=%d", resp.Provider, pGroq.calls)
	}
}

func TestTokenBucketMinuteBoundaryDoesNotCorruptNextWindow(t *testing.T) {
	t0 := time.Date(2026, 6, 1, 12, 0, 55, 0, time.UTC)
	t1 := time.Date(2026, 6, 1, 12, 1, 5, 0, time.UTC)
	b := router.NewTokenBucket(router.ProviderLimits{RPM: 2, TPM: 1000, RPD: 10}, t0)

	slot0, _, _, ok := b.TryReserveSlot(t0, 500)
	if !ok {
		t.Fatal("expected first reservation to succeed")
	}
	// Next minute: reserve 1 request (400 tokens), then late refund/actual from t0 must NOT touch t1.
	_, _, _, ok = b.TryReserveSlot(t1, 400)
	if !ok {
		t.Fatal("expected reservation in new minute to succeed")
	}
	b.RefundSlot(t1, slot0, 500, true)
	b.RecordActualSlot(t1, slot0, 900, 500)

	// In t1, 400 tokens and 1 req are still used; reserving 700 tokens (>600 remaining) must reject.
	if wait, _, ok := b.TryReserve(t1, 700); ok || wait <= 0 {
		t.Fatalf("expected t1 TPM window to remain intact (400 used), got ok=%t wait=%v", ok, wait)
	}
}
