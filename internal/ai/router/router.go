package router

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	_ "time/tzdata"

	"github.com/pya-h/JobMate/internal/ai/bench"
	"github.com/pya-h/JobMate/internal/ai/provider"
	"github.com/pya-h/JobMate/internal/ai/redact"
	"github.com/pya-h/JobMate/internal/applog"
	"github.com/pya-h/JobMate/internal/compute"
	"github.com/pya-h/JobMate/internal/domain"
	"github.com/pya-h/JobMate/internal/ports"
)

const (
	defaultCooldown          = 60 * time.Second
	modelBadStatusCooldown   = 5 * time.Minute
	modelDiscoveryRetryTTL   = 30 * time.Second
	modelCatalogCacheTTL     = 5 * time.Minute
	promptCacheTTL           = 24 * time.Hour
	localProbeTimeout        = 350 * time.Millisecond
	localReachableTTL        = 30 * time.Second
	localUnreachableTTL      = 15 * time.Second
	maxMemCacheEntries       = 512
	memCacheEvictBatch       = 128
	streamFlushInterval      = 80 * time.Millisecond
	streamFlushBytes         = 64
	maxEventTextPreview      = 1200
	defaultBatchSize         = 3
	minBatchSize             = 2
	maxBatchSize             = 5
	maxSingleAttempts        = 8
	maxModelsPerProvider     = 2
	defaultPerAttemptTimeout = 150 * time.Second
	defaultMaxRateLimitWait  = 25 * time.Second
	maxRateLimitWaitRounds   = 2
	DefaultNanoBatch         = 25
	minNanoBatchItems        = 1
	maxNanoBatchItems        = 30
)

// AgentEvent reports live LLM call lifecycle, thinking chunks, output deltas,
// and errors to UI/SSE listeners without coupling the router to HTTP.
type AgentEvent struct {
	CallID       string `json:"call_id"`
	Kind         string `json:"kind"` // "start", "thinking", "delta", "done", "error"
	Task         string `json:"task,omitempty"`
	Tier         string `json:"tier,omitempty"`
	Mode         string `json:"mode,omitempty"`
	Provider     string `json:"provider,omitempty"`
	Model        string `json:"model,omitempty"`
	Text         string `json:"text,omitempty"`
	TokensIn     int    `json:"tokens_in,omitempty"`
	TokensOut    int    `json:"tokens_out,omitempty"`
	LatencyMs    int64  `json:"latency_ms,omitempty"`
	Cached       bool   `json:"cached,omitempty"`
	ErrorKind    string `json:"error_kind,omitempty"`
	Error        string `json:"error,omitempty"`
	WillFallback bool   `json:"will_fallback,omitempty"`
}

type probeEntry struct {
	reachable bool
	expiresAt time.Time
}

// CheckEndpointReachable performs a fast TCP dial probe against a provider base URL.
func CheckEndpointReachable(rawURL string) bool {
	addr, ok := endpointHostPort(rawURL)
	if !ok {
		return false
	}
	conn, err := net.DialTimeout("tcp", addr, localProbeTimeout)
	if err != nil {
		return false
	}
	if cErr := conn.Close(); cErr != nil {
		return true
	}
	return true
}

func endpointHostPort(rawURL string) (string, bool) {
	trimmed := strings.TrimSpace(rawURL)
	if trimmed == "" {
		return "", false
	}
	u, err := url.Parse(trimmed)
	if err != nil || u.Host == "" {
		return "", false
	}
	host := u.Hostname()
	port := u.Port()
	if port == "" {
		switch strings.ToLower(u.Scheme) {
		case "https":
			port = "443"
		default:
			port = "80"
		}
	}
	return net.JoinHostPort(host, port), true
}

// Process-wide sequence avoids ai_calls primary-key collisions when multiple
// routers (e.g. council proposers and judge) finish within the same nanosecond.
var globalCallSeq atomic.Uint64

type cachedMemResp struct {
	resp      provider.GenerateResponse
	expiresAt time.Time
}

type cachedModelCatalog struct {
	models    []provider.ModelInfo
	expiresAt time.Time
}

// SharedState carries cross-call prompt cache, model catalog cache, cooldowns, disable flags,
// local liveness probes, cache hit counters, and Thompson sampling arms across router instances.
type SharedState struct {
	mu             sync.Mutex
	memCache       map[string]cachedMemResp
	cacheOrder     []string
	modelCatalogs  map[string]cachedModelCatalog
	disabled       map[string]string
	cooldowns      map[string]time.Time
	modelDisabled  map[string]string
	modelCooldowns map[string]time.Time
	probeCache     map[string]probeEntry
	buckets        map[string]*TokenBucket
	cacheHits      atomic.Int64
	Tracker        *bench.ThompsonTracker
}

func NewSharedState(seed uint64) *SharedState {
	return &SharedState{
		memCache:       make(map[string]cachedMemResp),
		modelCatalogs:  make(map[string]cachedModelCatalog),
		disabled:       make(map[string]string),
		cooldowns:      make(map[string]time.Time),
		modelDisabled:  make(map[string]string),
		modelCooldowns: make(map[string]time.Time),
		probeCache:     make(map[string]probeEntry),
		buckets:        make(map[string]*TokenBucket),
		Tracker:        bench.NewThompsonTracker(seed),
	}
}

func (ss *SharedState) bucketFor(p provider.Provider, now time.Time) *TokenBucket {
	name := strings.ToLower(strings.TrimSpace(p.Name()))
	ss.mu.Lock()
	defer ss.mu.Unlock()
	if ss.buckets == nil {
		ss.buckets = make(map[string]*TokenBucket)
	}
	b, ok := ss.buckets[name]
	if !ok {
		b = NewTokenBucket(LimitsForProvider(name, p.IsLocal()), now)
		ss.buckets[name] = b
	}
	return b
}

func (ss *SharedState) CacheHits() int64 {
	if ss == nil {
		return 0
	}
	return ss.cacheHits.Load()
}

func (ss *SharedState) ResetProvider(name string) {
	if ss == nil {
		return
	}
	ss.mu.Lock()
	defer ss.mu.Unlock()
	if name == "" {
		clear(ss.disabled)
		clear(ss.cooldowns)
		clear(ss.modelDisabled)
		clear(ss.modelCooldowns)
		clear(ss.modelCatalogs)
		clear(ss.probeCache)
		clear(ss.buckets)
		return
	}
	lower := strings.ToLower(strings.TrimSpace(name))
	delete(ss.buckets, lower)
	delete(ss.modelCatalogs, lower)
	prefix := lower + ":"
	for k := range ss.disabled {
		if strings.EqualFold(k, lower) {
			delete(ss.disabled, k)
		}
	}
	for k := range ss.cooldowns {
		if strings.EqualFold(k, lower) {
			delete(ss.cooldowns, k)
		}
	}
	for k := range ss.modelDisabled {
		if strings.HasPrefix(strings.ToLower(k), prefix) {
			delete(ss.modelDisabled, k)
		}
	}
	for k := range ss.modelCooldowns {
		if strings.HasPrefix(strings.ToLower(k), prefix) {
			delete(ss.modelCooldowns, k)
		}
	}
	clear(ss.probeCache)
}

func (ss *SharedState) MarkLocalUnreachable(rawURL string, now time.Time) {
	if ss == nil {
		return
	}
	addr, ok := endpointHostPort(rawURL)
	if !ok {
		return
	}
	ss.mu.Lock()
	if ss.probeCache == nil {
		ss.probeCache = make(map[string]probeEntry)
	}
	ss.probeCache[addr] = probeEntry{reachable: false, expiresAt: now.Add(localUnreachableTTL)}
	ss.mu.Unlock()
}

func (ss *SharedState) probeLocal(rawURL string, now time.Time) bool {
	addr, ok := endpointHostPort(rawURL)
	if !ok {
		return true
	}
	ss.mu.Lock()
	if entry, hit := ss.probeCache[addr]; hit && now.Before(entry.expiresAt) {
		ss.mu.Unlock()
		return entry.reachable
	}
	ss.mu.Unlock()

	reachable := CheckEndpointReachable(rawURL)
	ttl := localUnreachableTTL
	if reachable {
		ttl = localReachableTTL
	}
	ss.mu.Lock()
	if ss.probeCache == nil {
		ss.probeCache = make(map[string]probeEntry)
	}
	ss.probeCache[addr] = probeEntry{reachable: reachable, expiresAt: now.Add(ttl)}
	ss.mu.Unlock()
	return reachable
}

func (ss *SharedState) storeMemCache(hash string, resp provider.GenerateResponse, now time.Time) {
	ss.mu.Lock()
	defer ss.mu.Unlock()
	if _, exists := ss.memCache[hash]; !exists {
		if len(ss.memCache) >= maxMemCacheEntries {
			evict := memCacheEvictBatch
			if evict > len(ss.cacheOrder) {
				evict = len(ss.cacheOrder)
			}
			for _, old := range ss.cacheOrder[:evict] {
				delete(ss.memCache, old)
			}
			ss.cacheOrder = append([]string(nil), ss.cacheOrder[evict:]...)
		}
		ss.cacheOrder = append(ss.cacheOrder, hash)
	}
	ss.memCache[hash] = cachedMemResp{resp: resp, expiresAt: now.Add(promptCacheTTL)}
}

func (ss *SharedState) loadMemCache(hash string, now time.Time) (provider.GenerateResponse, bool) {
	ss.mu.Lock()
	defer ss.mu.Unlock()
	entry, ok := ss.memCache[hash]
	if !ok {
		return provider.GenerateResponse{}, false
	}
	if !entry.expiresAt.IsZero() && !now.Before(entry.expiresAt) {
		delete(ss.memCache, hash)
		return provider.GenerateResponse{}, false
	}
	ss.cacheHits.Add(1)
	return entry.resp, true
}

func (ss *SharedState) loadModelCatalog(provName string, now time.Time) ([]provider.ModelInfo, bool) {
	if ss == nil {
		return nil, false
	}
	ss.mu.Lock()
	defer ss.mu.Unlock()
	entry, ok := ss.modelCatalogs[provName]
	if !ok || (!entry.expiresAt.IsZero() && !now.Before(entry.expiresAt)) {
		return nil, false
	}
	return append([]provider.ModelInfo(nil), entry.models...), true
}

func (ss *SharedState) storeModelCatalog(provName string, models []provider.ModelInfo, now time.Time) {
	if ss == nil {
		return
	}
	ss.mu.Lock()
	defer ss.mu.Unlock()
	if ss.modelCatalogs == nil {
		ss.modelCatalogs = make(map[string]cachedModelCatalog)
	}
	ss.modelCatalogs[provName] = cachedModelCatalog{
		models:    append([]provider.ModelInfo(nil), models...),
		expiresAt: now.Add(modelCatalogCacheTTL),
	}
}

type Options struct {
	Mode                   domain.AIMode
	ModelScope             domain.AIModelScope
	ExecutionMode          domain.AIExecutionMode
	BatchSize              int
	CacheNamespace         string
	PinnedProvider         string
	PinnedModel            string
	ForceCheapForTrivial   bool
	AutoDiscoverFreeModels bool
	AllowTrainingProviders bool
	RedactPIIForCloud      bool
	MaxRequestsPerRun      int
	DailyCloudTokenBudget  int64
	PerAttemptTimeout      time.Duration
	MaxRateLimitWait       time.Duration
	Sleep                  func(context.Context, time.Duration) error
	Redactor               *redact.Redactor
	Tracker                *bench.ThompsonTracker
	Shared                 *SharedState
	AIStore                ports.AIStore
	OnStoreError           func(error)
	OnAgentEvent           func(AgentEvent)
	UserID                 int64
	RunID                  string
	Now                    func() time.Time
}

type providerState struct {
	prov               provider.Provider
	disabledReason     string // permanent for session on region/ToS 403 or auth 401
	cooldownUntil      time.Time
	resetAt            time.Time
	rpdUsed            int
	tokensUsed         int64
	modelRPD           map[string]int
	modelRPDLimit      map[string]int
	modelTokens        map[string]int64
	modelCooldowns     map[string]time.Time
	modelDisabled      map[string]string
	rpmRemaining       *int
	models             []provider.ModelInfo
	modelsFetched      bool
	modelsRetryAfterAt time.Time
}

type Router struct {
	opts        Options
	mu          sync.Mutex
	states      map[string]*providerState
	order       []string
	memCache    map[string]provider.GenerateResponse
	cacheOrder  []string
	probeCache  map[string]probeEntry
	buckets     map[string]*TokenBucket
	hydrated    bool
	reqCount    int
	cloudTok    int64
	cloudDayEnd time.Time
	now         func() time.Time
}

type modelCandidate struct {
	prov  provider.Provider
	model string
	score int
	order int
}

// ParseProviderModel splits "provider:model" specs while keeping bare model IDs
// (including vendor/model slugs containing "/") intact.
func ParseProviderModel(spec string) (prov, model string) {
	s := strings.TrimSpace(spec)
	if left, right, ok := strings.Cut(s, ":"); ok && left != "" && right != "" && !strings.Contains(left, "/") {
		if strings.EqualFold(right, "auto") {
			return left, ""
		}
		return left, right
	}
	return "", s
}

func New(opts Options, providers ...provider.Provider) *Router {
	if opts.Mode == "" {
		opts.Mode = domain.AIModeAuto
	}
	if opts.ModelScope == "" {
		opts.ModelScope = domain.AIModelScopeAll
	}
	if opts.ExecutionMode == "" {
		opts.ExecutionMode = domain.AIExecutionSingle
	}
	if opts.BatchSize == 0 {
		opts.BatchSize = defaultBatchSize
	} else if opts.BatchSize < minBatchSize {
		opts.BatchSize = minBatchSize
	} else if opts.BatchSize > maxBatchSize {
		opts.BatchSize = maxBatchSize
	}
	if opts.PinnedModel != "" && opts.PinnedProvider == "" {
		prov, model := ParseProviderModel(opts.PinnedModel)
		opts.PinnedProvider = prov
		opts.PinnedModel = model
	}
	if opts.Tracker == nil && opts.Shared != nil {
		opts.Tracker = opts.Shared.Tracker
	}
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	r := &Router{
		opts:       opts,
		states:     make(map[string]*providerState, len(providers)),
		order:      make([]string, 0, len(providers)),
		memCache:   make(map[string]provider.GenerateResponse),
		probeCache: make(map[string]probeEntry),
		buckets:    make(map[string]*TokenBucket),
		now:        nowFn,
	}
	for _, p := range providers {
		r.Register(p)
	}
	return r
}

func (r *Router) bucketFor(p provider.Provider, now time.Time) *TokenBucket {
	if r.opts.Shared != nil {
		return r.opts.Shared.bucketFor(p, now)
	}
	name := strings.ToLower(strings.TrimSpace(p.Name()))
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.buckets == nil {
		r.buckets = make(map[string]*TokenBucket)
	}
	b, ok := r.buckets[name]
	if !ok {
		b = NewTokenBucket(LimitsForProvider(name, p.IsLocal()), now)
		r.buckets[name] = b
	}
	return b
}

func (r *Router) effectiveAttemptTimeout() time.Duration {
	if r.opts.PerAttemptTimeout > 0 {
		return r.opts.PerAttemptTimeout
	}
	return defaultPerAttemptTimeout
}

func (r *Router) effectiveMaxRateLimitWait() time.Duration {
	if r.opts.MaxRateLimitWait < 0 {
		return 0
	}
	if r.opts.MaxRateLimitWait > 0 {
		return r.opts.MaxRateLimitWait
	}
	return defaultMaxRateLimitWait
}

func (r *Router) canWaitRateLimit() bool {
	if r.effectiveMaxRateLimitWait() <= 0 {
		return false
	}
	// Never sleep wall-clock time under a fake clock unless a Sleep hook was injected.
	if r.opts.Now != nil && r.opts.Sleep == nil {
		return false
	}
	return true
}

func (r *Router) sleep(ctx context.Context, d time.Duration) error {
	if r.opts.Sleep != nil {
		return r.opts.Sleep(ctx, d)
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return fmt.Errorf("rate-limit wait canceled: %w", ctx.Err())
	case <-timer.C:
		return nil
	}
}

func (r *Router) effectiveBatchSize() int {
	if r.opts.BatchSize < minBatchSize {
		return defaultBatchSize
	}
	if r.opts.BatchSize > maxBatchSize {
		return maxBatchSize
	}
	return r.opts.BatchSize
}

func (r *Router) Register(p provider.Provider) {
	r.mu.Lock()
	defer r.mu.Unlock()
	name := p.Name()
	if _, exists := r.states[name]; !exists {
		r.order = append(r.order, name)
	}
	st := &providerState{
		prov:           p,
		modelRPD:       make(map[string]int),
		modelRPDLimit:  make(map[string]int),
		modelTokens:    make(map[string]int64),
		modelCooldowns: make(map[string]time.Time),
		modelDisabled:  make(map[string]string),
	}
	if r.opts.Shared != nil {
		prefix := name + ":"
		r.opts.Shared.mu.Lock()
		if reason := r.opts.Shared.disabled[name]; reason != "" {
			st.disabledReason = reason
		}
		if cd := r.opts.Shared.cooldowns[name]; !cd.IsZero() && r.now().Before(cd) {
			st.cooldownUntil = cd
		}
		for k, reason := range r.opts.Shared.modelDisabled {
			if strings.HasPrefix(k, prefix) && reason != "" {
				st.modelDisabled[strings.TrimPrefix(k, prefix)] = reason
			}
		}
		for k, cd := range r.opts.Shared.modelCooldowns {
			if strings.HasPrefix(k, prefix) && !cd.IsZero() && r.now().Before(cd) {
				st.modelCooldowns[strings.TrimPrefix(k, prefix)] = cd
			}
		}
		r.opts.Shared.mu.Unlock()
	}
	r.states[name] = st
}

func (r *Router) Providers() []provider.Provider {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]provider.Provider, 0, len(r.order))
	for _, name := range r.order {
		st, ok := r.states[name]
		if !ok || st == nil {
			continue
		}
		out = append(out, st.prov)
	}
	return out
}

func (r *Router) IsDisabled(name string) (string, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	st, ok := r.states[name]
	if !ok || st.disabledReason == "" {
		return "", false
	}
	return st.disabledReason, true
}

func (r *Router) RefreshModels(ctx context.Context) map[string][]provider.ModelInfo {
	provs := r.Providers()
	out := make(map[string][]provider.ModelInfo, len(provs))
	for _, p := range provs {
		models, err := p.ListModels(ctx)
		if err != nil {
			continue
		}
		r.mu.Lock()
		if st, ok := r.states[p.Name()]; ok {
			st.models = models
			st.modelsFetched = true
			st.modelsRetryAfterAt = time.Time{}
		}
		r.mu.Unlock()
		if r.opts.Shared != nil && len(models) > 0 {
			r.opts.Shared.storeModelCatalog(p.Name(), models, r.now())
		}
		out[p.Name()] = models
	}
	return out
}

func (r *Router) hydrateIfNeeded(ctx context.Context) {
	r.mu.Lock()
	if r.hydrated || r.opts.AIStore == nil {
		r.mu.Unlock()
		return
	}
	r.mu.Unlock()

	entries, err := r.opts.AIStore.ListQuotaLedger(ctx, r.opts.UserID)
	if err != nil {
		r.reportStoreErr(err)
		return
	}
	now := r.now()

	r.mu.Lock()
	defer r.mu.Unlock()
	if r.hydrated {
		return
	}
	r.hydrated = true
	if r.cloudDayEnd.IsZero() || !now.Before(r.cloudDayEnd) {
		r.cloudDayEnd = *NextResetClock("utc", now)
	}
	for _, e := range entries {
		if e.ResetAt != nil && !now.Before(*e.ResetAt) {
			continue
		}
		st, ok := r.states[e.Provider]
		if !ok || st == nil {
			continue
		}
		if st.modelRPD == nil {
			st.modelRPD = make(map[string]int)
		}
		if st.modelRPDLimit == nil {
			st.modelRPDLimit = make(map[string]int)
		}
		if st.modelTokens == nil {
			st.modelTokens = make(map[string]int64)
		}
		if st.modelCooldowns == nil {
			st.modelCooldowns = make(map[string]time.Time)
		}
		if st.modelDisabled == nil {
			st.modelDisabled = make(map[string]string)
		}
		if e.ResetAt != nil && (st.resetAt.IsZero() || e.ResetAt.After(st.resetAt)) {
			st.resetAt = *e.ResetAt
		}
		st.modelRPD[e.Model] = e.RPDUsedToday
		if e.RPDLimit > 0 {
			st.modelRPDLimit[e.Model] = e.RPDLimit
		}
		st.modelTokens[e.Model] = e.TokensUsedDay
		st.rpdUsed += e.RPDUsedToday
		st.tokensUsed += e.TokensUsedDay
		if !st.prov.IsLocal() {
			r.cloudTok += e.TokensUsedDay
		}
		if e.CooldownUntil != nil && now.Before(*e.CooldownUntil) {
			if e.Model == "" || e.Model == "auto" || HasSharedFreeLimit(e.Provider) {
				if e.CooldownUntil.After(st.cooldownUntil) {
					st.cooldownUntil = *e.CooldownUntil
				}
			} else {
				if cur := st.modelCooldowns[e.Model]; e.CooldownUntil.After(cur) {
					st.modelCooldowns[e.Model] = *e.CooldownUntil
				}
			}
		}
		if e.DisabledReason != "" {
			lowerReason := strings.ToLower(e.DisabledReason)
			isProvWide := e.Model == "" || e.Model == "auto" ||
				strings.Contains(lowerReason, "region") ||
				strings.Contains(lowerReason, "auth") ||
				strings.Contains(lowerReason, "401") ||
				strings.Contains(lowerReason, "403")
			if isProvWide && st.disabledReason == "" {
				st.disabledReason = e.DisabledReason
			} else if !isProvWide {
				st.modelDisabled[e.Model] = e.DisabledReason
			}
		}
		if e.RPMRemaining != nil {
			v := *e.RPMRemaining
			st.rpmRemaining = &v
		}
	}
}

func (r *Router) resetExpiredLocked(now time.Time) {
	if !r.cloudDayEnd.IsZero() && !now.Before(r.cloudDayEnd) {
		r.cloudTok = 0
		r.cloudDayEnd = *NextResetClock("utc", now)
	}
	for name, st := range r.states {
		if st == nil {
			continue
		}
		if !st.cooldownUntil.IsZero() && !now.Before(st.cooldownUntil) {
			st.cooldownUntil = time.Time{}
		}
		for m, cd := range st.modelCooldowns {
			if !cd.IsZero() && !now.Before(cd) {
				delete(st.modelCooldowns, m)
			}
		}
		if !st.resetAt.IsZero() && !now.Before(st.resetAt) {
			st.rpdUsed = 0
			st.tokensUsed = 0
			st.modelRPD = make(map[string]int)
			st.modelTokens = make(map[string]int64)
			st.resetAt = *NextResetClock(name, now)
		}
	}
}

func (r *Router) Generate(ctx context.Context, req provider.GenerateRequest) (provider.GenerateResponse, error) {
	if req.Tier == domain.TierDeterministic {
		return provider.GenerateResponse{}, domain.NewError(domain.ErrKindValidationFailed, "router.Generate", "T0_DETERMINISTIC tasks must not invoke LLMs", domain.ErrValidationFailed)
	}
	r.hydrateIfNeeded(ctx)

	pinKey := ""
	if r.opts.Mode == domain.AIModePinned && (req.Tier != domain.TierNano || !r.opts.ForceCheapForTrivial) {
		pinKey = r.opts.PinnedProvider + ":" + r.opts.PinnedModel
	}
	cacheScope := strings.TrimSpace(r.opts.CacheNamespace)
	if cacheScope == "" && len(r.order) == 1 {
		cacheScope = "prov:" + r.order[0]
	}
	promptHash := compute.HashBLAKE3Hex([]byte(
		cacheScope + "\n" +
			string(r.opts.Mode) + "\n" +
			string(r.opts.ModelScope) + "\n" +
			string(r.opts.ExecutionMode) + "\n" +
			strconv.Itoa(r.effectiveBatchSize()) + "\n" +
			string(req.Tier) + "\n" +
			req.Model + "\n" +
			pinKey + "\n" +
			strconv.Itoa(req.MaxTokens) + "\n" +
			strconv.FormatFloat(req.Temperature, 'g', -1, 64) + "\n" +
			req.System + "\n" +
			req.Prompt + "\n" +
			string(req.JSONSchema),
	))
	callID := fmt.Sprintf("agent-%d", globalCallSeq.Add(1))
	logRun := applog.FromContext(ctx)

	if cached, ok := r.lookupCache(ctx, promptHash); ok {
		logRun.Debug("ai", "prompt cache hit", map[string]any{
			"call_id":  callID,
			"task":     req.Task,
			"tier":     string(req.Tier),
			"provider": cached.Provider,
			"model":    cached.Model,
		})
		r.emitAgentEvent(AgentEvent{
			CallID:   callID,
			Kind:     "start",
			Task:     req.Task,
			Tier:     string(req.Tier),
			Mode:     string(r.opts.Mode),
			Provider: cached.Provider,
			Model:    cached.Model,
			Cached:   true,
		})
		r.emitAgentEvent(AgentEvent{
			CallID:    callID,
			Kind:      "done",
			Task:      req.Task,
			Tier:      string(req.Tier),
			Mode:      string(r.opts.Mode),
			Provider:  cached.Provider,
			Model:     cached.Model,
			Text:      previewText(cached.Text, maxEventTextPreview),
			TokensIn:  cached.TokensIn,
			TokensOut: cached.TokensOut,
			Cached:    true,
		})
		return cached, nil
	}

	if err := ctx.Err(); err != nil {
		return provider.GenerateResponse{}, fmt.Errorf("router canceled: %w", err)
	}
	forceCheap := req.Tier == domain.TierNano && r.opts.ForceCheapForTrivial
	freeOnly := r.opts.ModelScope == domain.AIModelScopeFree || forceCheap
	estTokens := EstimateRequestTokens(req)
	canWait := r.canWaitRateLimit()
	maxWait := r.effectiveMaxRateLimitWait()
	var lastErr error

	for round := 0; round <= maxRateLimitWaitRounds; round++ {
		if err := ctx.Err(); err != nil {
			return provider.GenerateResponse{}, fmt.Errorf("router canceled: %w", err)
		}
		candidates := r.selectRankedCandidates(ctx, req)
		if len(candidates) == 0 {
			if canWait && round < maxRateLimitWaitRounds {
				if wait := r.shortestCooldownWait(r.now(), freeOnly, req.Tier); wait > 0 && wait <= maxWait {
					logRun.Info("ai", fmt.Sprintf("all providers cooling down; waiting %s before retry", wait.Round(time.Second)), map[string]any{"task": req.Task, "round": round + 1})
					r.emitAgentEvent(AgentEvent{
						CallID: callID,
						Kind:   "thinking",
						Task:   req.Task,
						Tier:   string(req.Tier),
						Mode:   string(r.opts.Mode),
						Text:   fmt.Sprintf("All providers temporarily rate-limited; waiting %s before retrying...", wait.Round(time.Second)),
					})
					if sErr := r.sleep(ctx, wait); sErr != nil {
						return provider.GenerateResponse{}, sErr
					}
					continue
				}
			}
			if lastErr != nil {
				return provider.GenerateResponse{}, fmt.Errorf("all AI providers failed: %w", lastErr)
			}
			err := domain.NewError(domain.ErrKindValidationFailed, "router.Generate", "no eligible AI providers available", domain.ErrValidationFailed)
			logRun.Warn("ai", "no eligible AI providers available", map[string]any{
				"task":           req.Task,
				"tier":           string(req.Tier),
				"mode":           string(r.opts.Mode),
				"model_scope":    string(r.opts.ModelScope),
				"execution_mode": string(r.opts.ExecutionMode),
			})
			r.emitAgentEvent(AgentEvent{
				CallID:    callID,
				Kind:      "error",
				Task:      req.Task,
				Tier:      string(req.Tier),
				Mode:      string(r.opts.Mode),
				ErrorKind: string(domain.ErrKindValidationFailed),
				Error:     err.Error(),
			})
			return provider.GenerateResponse{}, err
		}

		useBatch := r.opts.ExecutionMode == domain.AIExecutionBatch &&
			r.opts.Mode != domain.AIModePinned &&
			!forceCheap &&
			req.Model == "" &&
			len(candidates) >= 2
		if useBatch {
			resp, batchFull, batchWait, err := r.generateBatch(ctx, callID, req, candidates, promptHash, freeOnly)
			if err != nil {
				if errors.Is(err, context.Canceled) || ctx.Err() != nil {
					return provider.GenerateResponse{}, err
				}
				lastErr = err
				if canWait && round < maxRateLimitWaitRounds {
					wait := batchWait
					if cdWait := r.shortestCooldownWait(r.now(), freeOnly, req.Tier); cdWait > 0 && (wait == 0 || cdWait < wait) {
						wait = cdWait
					}
					if wait > 0 && wait <= maxWait {
						r.emitAgentEvent(AgentEvent{
							CallID: callID,
							Kind:   "thinking",
							Task:   req.Task,
							Tier:   string(req.Tier),
							Mode:   string(r.opts.Mode),
							Text:   fmt.Sprintf("Batch rate-limited; waiting %s before retrying...", wait.Round(time.Second)),
						})
						if sErr := r.sleep(ctx, wait); sErr != nil {
							return provider.GenerateResponse{}, sErr
						}
						continue
					}
				}
				return provider.GenerateResponse{}, err
			}
			// Only cache full multi-model batch results under the batch cache key.
			if batchFull {
				r.storeCache(ctx, promptHash, resp)
			}
			return resp, nil
		}

		attemptLimit := len(candidates)
		if attemptLimit > maxSingleAttempts {
			attemptLimit = maxSingleAttempts
		}
		var shortestBucketWait time.Duration
		dispatchedAny := false
		for idx := 0; idx < attemptLimit; idx++ {
			if err := ctx.Err(); err != nil {
				return provider.GenerateResponse{}, fmt.Errorf("router canceled: %w", err)
			}
			cand := candidates[idx]
			bucket := r.bucketFor(cand.prov, r.now())
			resSlot, wait, reason, ok := bucket.TryReserveSlot(r.now(), estTokens)
			if !ok {
				if wait > 0 && (shortestBucketWait == 0 || wait < shortestBucketWait) {
					shortestBucketWait = wait
				}
				logRun.Debug("ai", "skipping provider due to proactive rate limit", map[string]any{
					"provider": cand.prov.Name(),
					"reason":   reason,
					"wait_ms":  wait.Milliseconds(),
					"est_tok":  estTokens,
				})
				continue
			}
			dispatchedAny = true
			willFallback := idx < attemptLimit-1
			resp, err := r.dispatchCandidate(ctx, callID, req, cand, promptHash, willFallback, bucket, resSlot, estTokens)
			if err != nil {
				if errors.Is(err, context.Canceled) || ctx.Err() != nil {
					return provider.GenerateResponse{}, fmt.Errorf("router canceled: %w", ctx.Err())
				}
				lastErr = err
				continue
			}
			r.storeCache(ctx, promptHash, resp)
			return resp, nil
		}

		if !canWait || round >= maxRateLimitWaitRounds {
			break
		}
		wait := shortestBucketWait
		if cdWait := r.shortestCooldownWait(r.now(), freeOnly, req.Tier); cdWait > 0 && (wait == 0 || cdWait < wait) {
			wait = cdWait
		}
		if wait <= 0 || wait > maxWait || (!dispatchedAny && wait > maxWait) {
			break
		}
		logRun.Info("ai", fmt.Sprintf("all providers temporarily rate-limited; waiting %s before retry", wait.Round(time.Second)), map[string]any{"task": req.Task, "round": round + 1})
		r.emitAgentEvent(AgentEvent{
			CallID: callID,
			Kind:   "thinking",
			Task:   req.Task,
			Tier:   string(req.Tier),
			Mode:   string(r.opts.Mode),
			Text:   fmt.Sprintf("All providers temporarily rate-limited; waiting %s before retrying...", wait.Round(time.Second)),
		})
		if sErr := r.sleep(ctx, wait); sErr != nil {
			return provider.GenerateResponse{}, sErr
		}
	}

	if lastErr == nil {
		lastErr = domain.ErrTransport
	}
	return provider.GenerateResponse{}, fmt.Errorf("all AI providers failed: %w", lastErr)
}

func (r *Router) shortestCooldownWait(now time.Time, freeOnly bool, tier domain.TaskTier) time.Duration {
	isPinnedExplicit := r.opts.Mode == domain.AIModePinned && (tier != domain.TierNano || !r.opts.ForceCheapForTrivial)
	r.mu.Lock()
	defer r.mu.Unlock()
	var best time.Duration
	for _, name := range r.order {
		st, ok := r.states[name]
		if !ok || st == nil || st.disabledReason != "" {
			continue
		}
		p := st.prov
		if r.opts.Mode == domain.AIModeOfflineLocalOnly && !p.IsLocal() {
			continue
		}
		if !r.opts.AllowTrainingProviders && p.TrainsOnFreeTier() {
			continue
		}
		if isPinnedExplicit && r.opts.PinnedProvider != "" && p.Name() != r.opts.PinnedProvider {
			continue
		}
		if freeOnly && !isPinnedExplicit && p.CostTier() == "paid" {
			continue
		}
		if !st.cooldownUntil.IsZero() && now.Before(st.cooldownUntil) {
			rem := st.cooldownUntil.Sub(now)
			if best == 0 || rem < best {
				best = rem
			}
		}
		for _, cd := range st.modelCooldowns {
			if !cd.IsZero() && now.Before(cd) {
				rem := cd.Sub(now)
				if best == 0 || rem < best {
					best = rem
				}
			}
		}
	}
	return best
}

func (r *Router) dispatchCandidate(ctx context.Context, callID string, req provider.GenerateRequest, cand modelCandidate, promptHash string, willFallback bool, bucket *TokenBucket, resSlot Reservation, estTokens int) (provider.GenerateResponse, error) {
	logRun := applog.FromContext(ctx)
	p := cand.prov

	// Reserve cloud request slot before dispatching to prevent concurrent budget overrun.
	if err := r.reserveBudget(p.IsLocal()); err != nil {
		bucket.RefundSlot(r.now(), resSlot, estTokens, true)
		logRun.Warn("ai", "budget blocked provider candidate", map[string]any{"provider": p.Name(), "error": err.Error()})
		return provider.GenerateResponse{}, err
	}

	dispatchReq := req
	var piiMap map[string]string
	if !p.IsLocal() && r.opts.RedactPIIForCloud && r.opts.Redactor != nil {
		redacted, sharedMap := r.opts.Redactor.RedactMany(req.System, req.Prompt)
		if len(redacted) == 2 {
			dispatchReq.System = redacted[0]
			dispatchReq.Prompt = redacted[1]
		}
		piiMap = sharedMap
	}

	if dispatchReq.Model == "" && cand.model != "" {
		dispatchReq.Model = cand.model
	}

	modelLabel := modelOrDefault(dispatchReq.Model)
	logRun.Info("ai", "dispatching LLM call", map[string]any{
		"call_id":        callID,
		"task":           req.Task,
		"tier":           string(req.Tier),
		"mode":           string(r.opts.Mode),
		"model_scope":    string(r.opts.ModelScope),
		"execution_mode": string(r.opts.ExecutionMode),
		"provider":       p.Name(),
		"model":          modelLabel,
	})
	r.emitAgentEvent(AgentEvent{
		CallID:   callID,
		Kind:     "start",
		Task:     req.Task,
		Tier:     string(req.Tier),
		Mode:     string(r.opts.Mode),
		Provider: p.Name(),
		Model:    modelLabel,
	})

	var flusher *streamCoalescer
	if r.opts.OnAgentEvent != nil {
		flusher = newStreamCoalescer(func(kind, text string) {
			r.emitAgentEvent(AgentEvent{
				CallID:   callID,
				Kind:     kind,
				Task:     req.Task,
				Tier:     string(req.Tier),
				Mode:     string(r.opts.Mode),
				Provider: p.Name(),
				Model:    modelLabel,
				Text:     text,
			})
		})
		userOnStream := req.OnStream
		dispatchReq.OnStream = func(ch provider.StreamChunk) {
			if userOnStream != nil {
				userOnStream(ch)
			}
			flusher.Push(ch.Kind, ch.Text)
		}
	}

	attemptCtx, attemptCancel := context.WithTimeout(ctx, r.effectiveAttemptTimeout())
	defer attemptCancel()
	resp, err := p.Generate(attemptCtx, dispatchReq)
	if flusher != nil {
		flusher.Flush()
	}
	if err != nil {
		r.refundBudget(p.IsLocal())
		if errors.Is(err, context.Canceled) || ctx.Err() != nil {
			bucket.RefundSlot(r.now(), resSlot, estTokens, true)
			r.emitAgentEvent(AgentEvent{
				CallID:    callID,
				Kind:      "error",
				Task:      req.Task,
				Tier:      string(req.Tier),
				Mode:      string(r.opts.Mode),
				Provider:  p.Name(),
				Model:     modelLabel,
				ErrorKind: "cancelled",
				Error:     "Stopped by user",
			})
			return provider.GenerateResponse{}, fmt.Errorf("%s:%s canceled: %w", p.Name(), modelLabel, ctx.Err())
		}
		refundReq := domain.IsKind(err, domain.ErrKindRateLimited) || domain.IsKind(err, domain.ErrKindAuthRequired) || domain.IsKind(err, domain.ErrKindRegionRefused)
		bucket.RefundSlot(r.now(), resSlot, estTokens, refundReq)
		if r.opts.Tracker != nil {
			r.opts.Tracker.Observe(p.Name()+":"+modelLabel, false)
			r.opts.Tracker.Observe(p.Name()+":auto", false)
		}
		errKind := classifyErrorKind(err)
		logRun.Warn("ai", "LLM call failed", map[string]any{
			"call_id":       callID,
			"task":          req.Task,
			"provider":      p.Name(),
			"model":         modelLabel,
			"error_kind":    errKind,
			"error":         err.Error(),
			"will_fallback": willFallback,
		})
		r.emitAgentEvent(AgentEvent{
			CallID:       callID,
			Kind:         "error",
			Task:         req.Task,
			Tier:         string(req.Tier),
			Mode:         string(r.opts.Mode),
			Provider:     p.Name(),
			Model:        modelLabel,
			ErrorKind:    errKind,
			Error:        err.Error(),
			WillFallback: willFallback,
		})
		r.handleFailure(ctx, p, dispatchReq.Model, promptHash, req.Tier, err)
		return provider.GenerateResponse{}, fmt.Errorf("%s:%s generate: %w", p.Name(), modelLabel, err)
	}

	bucket.RecordActualSlot(r.now(), resSlot, resp.TokensIn+resp.TokensOut, estTokens)

	if len(piiMap) > 0 {
		resp.Text = redact.Restore(resp.Text, piiMap)
	}
	if r.opts.Tracker != nil {
		r.opts.Tracker.Observe(p.Name()+":"+modelOrDefault(resp.Model), true)
		r.opts.Tracker.Observe(p.Name()+":auto", true)
	}
	r.recordSuccess(ctx, p, resp, promptHash, req.Tier)
	logRun.Info("ai", "LLM call completed", map[string]any{
		"call_id":    callID,
		"task":       req.Task,
		"provider":   resp.Provider,
		"model":      modelOrDefault(resp.Model),
		"tokens_in":  resp.TokensIn,
		"tokens_out": resp.TokensOut,
		"latency_ms": resp.LatencyMs,
	})
	r.emitAgentEvent(AgentEvent{
		CallID:    callID,
		Kind:      "done",
		Task:      req.Task,
		Tier:      string(req.Tier),
		Mode:      string(r.opts.Mode),
		Provider:  resp.Provider,
		Model:     modelOrDefault(resp.Model),
		Text:      previewText(resp.Text, maxEventTextPreview),
		TokensIn:  resp.TokensIn,
		TokensOut: resp.TokensOut,
		LatencyMs: resp.LatencyMs,
	})
	return resp, nil
}

func selectBatchSlice(candidates []modelCandidate, k int, onePerProvider bool) (batch, backups []modelCandidate) {
	if k <= 0 || k > len(candidates) {
		k = len(candidates)
	}
	picked := make([]bool, len(candidates))
	seenProv := make(map[string]bool, k)
	batch = make([]modelCandidate, 0, k)

	// Pass 1: maximize provider diversity (at most one model per provider).
	for i, c := range candidates {
		if len(batch) >= k {
			break
		}
		if !seenProv[c.prov.Name()] {
			seenProv[c.prov.Name()] = true
			picked[i] = true
			batch = append(batch, c)
		}
	}
	// Pass 2 (All mode only): fill remaining slots with distinct (provider, model) pairs.
	if !onePerProvider {
		for i, c := range candidates {
			if len(batch) >= k {
				break
			}
			if !picked[i] {
				picked[i] = true
				batch = append(batch, c)
			}
		}
	}
	for i, c := range candidates {
		if picked[i] {
			continue
		}
		if onePerProvider && seenProv[c.prov.Name()] {
			continue
		}
		backups = append(backups, c)
	}
	return batch, backups
}

func (r *Router) generateBatch(ctx context.Context, callID string, req provider.GenerateRequest, candidates []modelCandidate, promptHash string, onePerProvider bool) (provider.GenerateResponse, bool, time.Duration, error) {
	k := r.effectiveBatchSize()
	batch, backups := selectBatchSlice(candidates, k, onePerProvider)
	estTokens := EstimateRequestTokens(req)

	type slotResult struct {
		cand modelCandidate
		resp provider.GenerateResponse
		err  error
		wait time.Duration
	}

	var backupMu sync.Mutex
	nextBackup := 0
	popBackup := func() (modelCandidate, bool) {
		backupMu.Lock()
		defer backupMu.Unlock()
		if nextBackup >= len(backups) {
			return modelCandidate{}, false
		}
		c := backups[nextBackup]
		nextBackup++
		return c, true
	}

	results := make([]slotResult, len(batch))
	batchReq := req
	// Strip caller OnStream from parallel proposers to prevent concurrent callback
	// races and interleaved text; router's own OnAgentEvent still streams per callID.
	batchReq.OnStream = nil
	if batchReq.Task != "" {
		batchReq.Task += " [batch]"
	} else {
		batchReq.Task = "batch"
	}

	tryNextBackup := func(idx int) (slotResult, bool) {
		var minWait time.Duration
		for {
			alt, hasAlt := popBackup()
			if !hasAlt {
				return slotResult{wait: minWait}, false
			}
			altBucket := r.bucketFor(alt.prov, r.now())
			resSlot, wait, _, aok := altBucket.TryReserveSlot(r.now(), estTokens)
			if !aok {
				if wait > 0 && (minWait == 0 || wait < minWait) {
					minWait = wait
				}
				continue
			}
			altCallID := fmt.Sprintf("%s-b%d-r", callID, idx+1)
			resp, err := r.dispatchCandidate(ctx, altCallID, batchReq, alt, promptHash, false, altBucket, resSlot, estTokens)
			return slotResult{cand: alt, resp: resp, err: err, wait: minWait}, true
		}
	}

	var wg sync.WaitGroup
	for i, cand := range batch {
		wg.Add(1)
		go func(idx int, initial modelCandidate) {
			defer wg.Done()
			subCallID := fmt.Sprintf("%s-b%d", callID, idx+1)
			bucket := r.bucketFor(initial.prov, r.now())
			resSlot, wait, _, ok := bucket.TryReserveSlot(r.now(), estTokens)
			if !ok {
				if altRes, ran := tryNextBackup(idx); ran {
					results[idx] = altRes
					return
				} else if altRes.wait > 0 && (wait <= 0 || altRes.wait < wait) {
					wait = altRes.wait
				}
				results[idx] = slotResult{cand: initial, wait: wait, err: domain.NewError(domain.ErrKindRateLimited, "router.Batch", "rate limit window full", domain.ErrRateLimited)}
				return
			}
			resp, err := r.dispatchCandidate(ctx, subCallID, batchReq, initial, promptHash, len(backups) > 0, bucket, resSlot, estTokens)
			if err != nil && ctx.Err() == nil {
				if altRes, ran := tryNextBackup(idx); ran {
					results[idx] = altRes
					return
				}
			}
			results[idx] = slotResult{cand: initial, resp: resp, err: err}
		}(i, cand)
	}
	wg.Wait()

	if err := ctx.Err(); err != nil {
		return provider.GenerateResponse{}, false, 0, fmt.Errorf("batch canceled: %w", err)
	}
	valid := make([]slotResult, 0, len(results))
	var lastErr error
	var minWait time.Duration
	for _, sr := range results {
		if sr.wait > 0 && (minWait == 0 || sr.wait < minWait) {
			minWait = sr.wait
		}
		if sr.err == nil && strings.TrimSpace(sr.resp.Text) != "" {
			valid = append(valid, sr)
		} else if sr.err != nil {
			lastErr = sr.err
		}
	}
	if len(valid) == 0 {
		if lastErr == nil {
			lastErr = domain.ErrTransport
		}
		return provider.GenerateResponse{}, false, minWait, fmt.Errorf("all batch AI models failed: %w", lastErr)
	}
	sort.SliceStable(valid, func(i, j int) bool {
		return valid[i].cand.score > valid[j].cand.score
	})
	if len(valid) == 1 {
		return valid[0].resp, false, 0, nil
	}

	// Synthesize anonymized batch drafts using the highest-ranked model whose
	// proactive token bucket fits the combined prompt.
	var sb strings.Builder
	sb.WriteString("Combine the best verified details from these anonymized candidate responses into one single final answer matching all formatting requirements.\n")
	sb.WriteString("Original request:\n")
	sb.WriteString(req.Prompt)
	sb.WriteString("\n\n")
	for i, v := range valid {
		fmt.Fprintf(&sb, "--- Candidate %c ---\n%s\n\n", 'A'+rune(i), v.resp.Text)
	}
	synthReq := req
	synthReq.Prompt = sb.String()
	synthReq.Model = ""
	if req.Task != "" {
		synthReq.Task += " [batch synth]"
	} else {
		synthReq.Task = "batch synth"
	}

	synthCallID := callID + "-synth"
	synthEst := EstimateRequestTokens(synthReq)
	var synthCand modelCandidate
	var synthBucket *TokenBucket
	var synthSlot Reservation
	foundSynth := false
	for _, v := range valid {
		b := r.bucketFor(v.cand.prov, r.now())
		if slot, _, _, ok := b.TryReserveSlot(r.now(), synthEst); ok {
			synthCand = v.cand
			synthBucket = b
			synthSlot = slot
			foundSynth = true
			break
		}
	}
	if !foundSynth {
		return valid[0].resp, false, 0, nil
	}
	synthResp, sErr := r.dispatchCandidate(ctx, synthCallID, synthReq, synthCand, promptHash, true, synthBucket, synthSlot, synthEst)
	if sErr != nil {
		// Fall back gracefully to the highest-ranked valid batch response.
		applog.FromContext(ctx).Warn("ai", "batch synthesis failed, returning highest-ranked draft", map[string]any{
			"call_id":  synthCallID,
			"provider": synthCand.prov.Name(),
			"model":    modelOrDefault(synthCand.model),
			"error":    sErr.Error(),
		})
		return valid[0].resp, false, 0, nil //nolint:nilerr // intentional graceful fallback to best valid draft
	}
	totalIn := synthResp.TokensIn
	totalOut := synthResp.TokensOut
	for _, v := range valid {
		totalIn += v.resp.TokensIn
		totalOut += v.resp.TokensOut
	}
	synthResp.TokensIn = totalIn
	synthResp.TokensOut = totalOut
	return synthResp, true, 0, nil
}

// GenerateBatchNano packs 20-30 trivial T1_NANO items into a single request to
// preserve daily request-limited free-tier quotas.
func (r *Router) GenerateBatchNano(ctx context.Context, system string, items []string, batchSize int) ([]string, error) {
	if len(items) == 0 {
		return []string{}, nil
	}
	if batchSize < minNanoBatchItems {
		batchSize = DefaultNanoBatch
	}
	if batchSize > maxNanoBatchItems {
		batchSize = maxNanoBatchItems
	}

	results := make([]string, 0, len(items))
	for i := 0; i < len(items); i += batchSize {
		end := i + batchSize
		if end > len(items) {
			end = len(items)
		}
		chunk := items[i:end]
		payload, err := json.Marshal(chunk)
		if err != nil {
			return nil, fmt.Errorf("marshal nano batch: %w", err)
		}
		prompt := fmt.Sprintf("Classify each item in this JSON array. Return ONLY a JSON array of %d strings in the exact same order.\n%s", len(chunk), string(payload))
		resp, err := r.Generate(ctx, provider.GenerateRequest{
			Tier:   domain.TierNano,
			System: system,
			Prompt: prompt,
		})
		if err != nil {
			return nil, err
		}
		parsed, err := provider.DecodeStructuredJSON[[]string](resp.Text)
		if err != nil {
			return nil, fmt.Errorf("decode nano batch response: %w", err)
		}
		if len(parsed) != len(chunk) {
			return nil, domain.NewError(domain.ErrKindValidationFailed, "router.GenerateBatchNano", fmt.Sprintf("batch length mismatch: got %d want %d", len(parsed), len(chunk)), domain.ErrValidationFailed)
		}
		results = append(results, parsed...)
	}
	return results, nil
}

func (r *Router) isLocalReachable(p provider.Provider, now time.Time) bool {
	if !p.IsLocal() {
		return true
	}
	ep, ok := p.(provider.EndpointProvider)
	if !ok {
		return true
	}
	rawURL := strings.TrimSpace(ep.BaseURL())
	if rawURL == "" {
		return true
	}
	if r.opts.Shared != nil {
		return r.opts.Shared.probeLocal(rawURL, now)
	}
	addr, ok := endpointHostPort(rawURL)
	if !ok {
		return true
	}
	r.mu.Lock()
	if entry, hit := r.probeCache[addr]; hit && now.Before(entry.expiresAt) {
		r.mu.Unlock()
		return entry.reachable
	}
	r.mu.Unlock()

	reachable := CheckEndpointReachable(rawURL)
	ttl := localUnreachableTTL
	if reachable {
		ttl = localReachableTTL
	}
	r.mu.Lock()
	if r.probeCache == nil {
		r.probeCache = make(map[string]probeEntry)
	}
	r.probeCache[addr] = probeEntry{reachable: reachable, expiresAt: now.Add(ttl)}
	r.mu.Unlock()
	return reachable
}

func (r *Router) ensureModels(ctx context.Context, cand provider.Provider, forceDiscover bool) ([]provider.ModelInfo, bool) {
	now := r.now()
	if r.opts.Shared != nil {
		if cached, hit := r.opts.Shared.loadModelCatalog(cand.Name(), now); hit {
			r.mu.Lock()
			if st, ok := r.states[cand.Name()]; ok && st != nil {
				st.models = cached
				st.modelsFetched = true
			}
			r.mu.Unlock()
			return cached, len(cached) > 0
		}
	}
	r.mu.Lock()
	st, ok := r.states[cand.Name()]
	if !ok || st == nil {
		r.mu.Unlock()
		return nil, false
	}
	needFetch := len(st.models) == 0 && !st.modelsFetched &&
		(st.modelsRetryAfterAt.IsZero() || !now.Before(st.modelsRetryAfterAt)) &&
		(r.opts.AutoDiscoverFreeModels || forceDiscover)
	fetched := st.modelsFetched
	models := append([]provider.ModelInfo(nil), st.models...)
	r.mu.Unlock()

	if needFetch {
		discovered, err := cand.ListModels(ctx)
		r.mu.Lock()
		if cur, exists := r.states[cand.Name()]; exists && cur != nil {
			if err == nil && len(discovered) > 0 {
				cur.modelsFetched = true
				fetched = true
				cur.modelsRetryAfterAt = time.Time{}
				cur.models = append([]provider.ModelInfo(nil), discovered...)
				models = append([]provider.ModelInfo(nil), discovered...)
			} else {
				cur.modelsRetryAfterAt = r.now().Add(modelDiscoveryRetryTTL)
			}
		}
		r.mu.Unlock()
		if err == nil && len(discovered) > 0 && r.opts.Shared != nil {
			r.opts.Shared.storeModelCatalog(cand.Name(), discovered, r.now())
		}
	}
	return models, fetched || len(models) > 0
}

func (r *Router) selectRankedCandidates(ctx context.Context, req provider.GenerateRequest) []modelCandidate {
	now := r.now()
	forceCheap := req.Tier == domain.TierNano && r.opts.ForceCheapForTrivial
	freeOnly := r.opts.ModelScope == domain.AIModelScopeFree || forceCheap
	isPinnedExplicit := r.opts.Mode == domain.AIModePinned && !forceCheap

	type eligibleProv struct {
		prov  provider.Provider
		order int
	}

	r.mu.Lock()
	r.resetExpiredLocked(now)
	eligible := make([]eligibleProv, 0, len(r.order))
	for ord, name := range r.order {
		st, ok := r.states[name]
		if !ok || st == nil {
			continue
		}
		p := st.prov
		if st.disabledReason != "" {
			continue
		}
		if !st.cooldownUntil.IsZero() && now.Before(st.cooldownUntil) {
			continue
		}
		if r.opts.Mode == domain.AIModeOfflineLocalOnly && !p.IsLocal() {
			continue
		}
		if !r.opts.AllowTrainingProviders && p.TrainsOnFreeTier() {
			continue
		}
		if isPinnedExplicit && r.opts.PinnedProvider != "" && p.Name() != r.opts.PinnedProvider {
			continue
		}
		if freeOnly && !isPinnedExplicit && p.CostTier() == "paid" {
			continue
		}
		eligible = append(eligible, eligibleProv{prov: p, order: ord})
	}
	r.mu.Unlock()

	out := make([]modelCandidate, 0, len(eligible)*2)
	for _, ep := range eligible {
		p := ep.prov
		if !r.isLocalReachable(p, now) {
			continue
		}

		// Explicit request model or pinned provider+model bypasses pool ranking.
		if req.Model != "" {
			if r.isModelBlocked(p.Name(), req.Model, now) {
				continue
			}
			out = append(out, modelCandidate{prov: p, model: req.Model, score: 100 - costRank(p, forceCheap), order: ep.order})
			continue
		}
		if isPinnedExplicit && r.opts.PinnedModel != "" && (r.opts.PinnedProvider == "" || p.Name() == r.opts.PinnedProvider) {
			if r.isModelBlocked(p.Name(), r.opts.PinnedModel, now) {
				continue
			}
			out = append(out, modelCandidate{prov: p, model: r.opts.PinnedModel, score: 100, order: ep.order})
			continue
		}

		models, hasCatalog := r.ensureModels(ctx, p, freeOnly)
		if !hasCatalog || len(models) == 0 {
			if freeOnly && p.CostTier() == "paid" {
				continue
			}
			out = append(out, modelCandidate{prov: p, model: "", score: r.compositeScore(p, "", 2, freeOnly), order: ep.order})
			continue
		}

		perProv := make([]modelCandidate, 0, len(models))
		for _, m := range models {
			if m.ID == "" || !provider.IsChatModel(m.ID) {
				continue
			}
			if freeOnly && !m.IsFree {
				continue
			}
			if r.isModelBlocked(p.Name(), m.ID, now) {
				continue
			}
			qScore := modelQualityScore(m, req.Tier)
			if qScore < 0 {
				continue
			}
			perProv = append(perProv, modelCandidate{
				prov:  p,
				model: m.ID,
				score: r.compositeScore(p, m.ID, qScore, freeOnly),
				order: ep.order,
			})
		}
		if len(perProv) == 0 {
			// Skip providers whose catalog contains zero eligible models for the current scope.
			continue
		}
		sort.SliceStable(perProv, func(i, j int) bool {
			return perProv[i].score > perProv[j].score
		})
		limit := maxModelsPerProvider
		if freeOnly {
			// Free mode uses at most one model per provider to protect shared rate/usage limits.
			limit = 1
		}
		if limit > len(perProv) {
			limit = len(perProv)
		}
		out = append(out, perProv[:limit]...)
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	sort.SliceStable(out, func(i, j int) bool {
		iEmpty := r.isRPMExhaustedLocked(out[i].prov.Name())
		jEmpty := r.isRPMExhaustedLocked(out[j].prov.Name())
		if iEmpty != jEmpty {
			return !iEmpty
		}
		if freeOnly {
			ci := costRank(out[i].prov, forceCheap)
			cj := costRank(out[j].prov, forceCheap)
			if ci != cj {
				return ci < cj
			}
		}
		if out[i].score != out[j].score {
			return out[i].score > out[j].score
		}
		return out[i].order < out[j].order
	})
	return out
}

func (r *Router) isModelBlocked(provName, model string, now time.Time) bool {
	if model == "" {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	st, ok := r.states[provName]
	if !ok || st == nil {
		return false
	}
	if st.modelDisabled[model] != "" {
		return true
	}
	if cd := st.modelCooldowns[model]; !cd.IsZero() && now.Before(cd) {
		return true
	}
	if limit := st.modelRPDLimit[model]; limit > 0 && st.modelRPD[model] >= limit {
		return true
	}
	return false
}

func (r *Router) compositeScore(p provider.Provider, modelID string, quality int, freeOnly bool) int {
	score := quality * 10
	if !freeOnly {
		if p.CostTier() == "paid" {
			score += 5
		}
	} else {
		if p.IsLocal() {
			score += 4
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.opts.Tracker != nil {
		key := p.Name() + ":auto"
		if modelID != "" {
			key = p.Name() + ":" + modelID
		}
		if ts, ok := r.opts.Tracker.Score(key); ok {
			score += int(ts * 10)
		} else if tsAuto, okAuto := r.opts.Tracker.Score(p.Name() + ":auto"); okAuto {
			score += int(tsAuto * 8)
		}
	}
	return score
}

func (r *Router) isRPMExhaustedLocked(provName string) bool {
	st, ok := r.states[provName]
	if !ok || st == nil || st.rpmRemaining == nil {
		return false
	}
	return *st.rpmRemaining <= 0
}

func costRank(p provider.Provider, forceCheap bool) int {
	if p.IsLocal() {
		return 0
	}
	switch p.CostTier() {
	case "local_free":
		return 0
	case "cloud_free", "cli_agent_free":
		return 1
	case "paid":
		if forceCheap {
			return 10
		}
		return 2
	default:
		if forceCheap {
			return 5
		}
		return 1
	}
}

func modelQualityScore(m provider.ModelInfo, tier domain.TaskTier) int {
	if !provider.IsChatModel(m.ID) {
		return -1
	}
	low := strings.ToLower(m.ID)
	score := 1
	switch tier {
	case domain.TierDeterministic:
		return 0
	case domain.TierNano:
		for _, kw := range []string{"nano", "mini", "flash", "instant", "lite", "haiku", "8b", "7b", "3b", "small"} {
			if strings.Contains(low, kw) {
				score += 5
				break
			}
		}
	case domain.TierDeep:
		for _, kw := range []string{"r1", "reason", "thinking", "opus", "sonnet", "o3", "o1", "pro", "405b", "235b", "120b", "72b", "70b", "gpt-4.1", "gpt-4o", "gemini-2.5", "qwen3", "deepseek", "llama-3.3"} {
			if strings.Contains(low, kw) {
				score += 5
				break
			}
		}
	case domain.TierStandard:
		for _, kw := range []string{"instruct", "versatile", "chat", "balanced", "plus", "sonnet", "gpt-4o", "llama-3.3", "qwen", "32b", "24b", "14b", "medium"} {
			if strings.Contains(low, kw) {
				score += 4
				break
			}
		}
	}
	if m.ContextWindow >= 100000 {
		score += 2
	} else if m.ContextWindow >= 32000 {
		score += 1
	}
	return score
}

func (r *Router) reserveBudget(isLocal bool) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.resetExpiredLocked(r.now())
	if isLocal {
		return nil
	}
	if r.opts.MaxRequestsPerRun > 0 && r.reqCount >= r.opts.MaxRequestsPerRun {
		return domain.NewError(domain.ErrKindRateLimited, "router.Budget", "max_ai_requests_per_run reached", domain.ErrRateLimited)
	}
	if r.opts.DailyCloudTokenBudget > 0 && r.cloudTok >= r.opts.DailyCloudTokenBudget {
		return domain.NewError(domain.ErrKindRateLimited, "router.Budget", "daily_cloud_token_budget reached", domain.ErrRateLimited)
	}
	r.reqCount++
	return nil
}

func (r *Router) refundBudget(isLocal bool) {
	if isLocal {
		return
	}
	r.mu.Lock()
	if r.reqCount > 0 {
		r.reqCount--
	}
	r.mu.Unlock()
}

func (r *Router) handleFailure(ctx context.Context, p provider.Provider, model, promptHash string, tier domain.TaskTier, err error) {
	now := r.now()
	outcome := "error"
	errKind := string(domain.ErrKindTransport)
	errMsg := strings.ToLower(err.Error())

	r.mu.Lock()
	r.resetExpiredLocked(now)
	st, ok := r.states[p.Name()]
	if !ok || st == nil {
		r.mu.Unlock()
		return
	}
	if st.modelCooldowns == nil {
		st.modelCooldowns = make(map[string]time.Time)
	}
	if st.modelDisabled == nil {
		st.modelDisabled = make(map[string]string)
	}

	var cooldown time.Time
	var disabled string
	modelSpecificDisable := false
	modelSpecificCooldown := false

	switch {
	case domain.IsKind(err, domain.ErrKindRegionRefused):
		// Region/ToS 403 refusals permanently disable this provider for the session.
		st.disabledReason = err.Error()
		disabled = err.Error()
		outcome = "disabled_403"
		errKind = string(domain.ErrKindRegionRefused)
	case domain.IsKind(err, domain.ErrKindAuthRequired):
		st.disabledReason = err.Error()
		disabled = err.Error()
		outcome = "auth_required"
		errKind = string(domain.ErrKindAuthRequired)
	case domain.IsKind(err, domain.ErrKindRateLimited) && strings.Contains(errMsg, "http 402"):
		outcome = "payment_required"
		errKind = string(domain.ErrKindRateLimited)
		disabled = err.Error()
		if model != "" {
			st.modelDisabled[model] = err.Error()
			modelSpecificDisable = true
		}
		if model == "" || p.CostTier() == "paid" {
			st.disabledReason = err.Error()
		}
	case domain.IsKind(err, domain.ErrKindRateLimited):
		cd := domain.RetryAfter(err)
		if cd <= 0 {
			cd = defaultCooldown
		}
		cooldown = now.Add(cd)
		outcome = "rate_limited"
		errKind = string(domain.ErrKindRateLimited)
		if model != "" {
			st.modelCooldowns[model] = cooldown
			modelSpecificCooldown = true
		}
		freeMode := r.opts.ModelScope == domain.AIModelScopeFree || (tier == domain.TierNano && r.opts.ForceCheapForTrivial)
		if model == "" || len(st.models) <= 1 || freeMode || HasSharedFreeLimit(p.Name()) || (st.rpmRemaining != nil && *st.rpmRemaining <= 0) {
			st.cooldownUntil = cooldown
			modelSpecificCooldown = false
		}
	case domain.IsKind(err, domain.ErrKindTransport) && model != "" && (strings.Contains(errMsg, "http 404") || strings.Contains(errMsg, "http 400")):
		cooldown = now.Add(modelBadStatusCooldown)
		st.modelCooldowns[model] = cooldown
		modelSpecificCooldown = true
		outcome = "model_unavailable"
		errKind = string(domain.ErrKindTransport)
	case domain.IsKind(err, domain.ErrKindTransport) && p.IsLocal() && (strings.Contains(errMsg, "connection refused") || strings.Contains(errMsg, "no such host")):
		if ep, hasEP := p.(provider.EndpointProvider); hasEP && r.opts.Shared != nil {
			r.opts.Shared.MarkLocalUnreachable(ep.BaseURL(), now)
		}
	}
	mKey := modelOrDefault(model)
	rpdUsed := st.modelRPD[mKey]
	tokUsed := st.modelTokens[mKey]
	r.mu.Unlock()

	if r.opts.Shared != nil {
		r.opts.Shared.mu.Lock()
		if disabled != "" {
			if modelSpecificDisable {
				r.opts.Shared.modelDisabled[p.Name()+":"+model] = disabled
			} else {
				r.opts.Shared.disabled[p.Name()] = disabled
			}
			if p.CostTier() == "paid" && strings.Contains(errMsg, "http 402") {
				r.opts.Shared.disabled[p.Name()] = disabled
			}
		}
		if !cooldown.IsZero() && now.Before(cooldown) {
			if modelSpecificCooldown {
				r.opts.Shared.modelCooldowns[p.Name()+":"+model] = cooldown
			}
			if !modelSpecificCooldown || model == "" {
				r.opts.Shared.cooldowns[p.Name()] = cooldown
			}
		}
		r.opts.Shared.mu.Unlock()
	}

	if r.opts.AIStore != nil {
		var cdPtr *time.Time
		if !cooldown.IsZero() {
			cd := cooldown
			cdPtr = &cd
		}
		resetAt := NextResetClock(p.Name(), now)
		if err := r.opts.AIStore.UpsertQuotaLedger(ctx, r.opts.UserID, ports.QuotaLedgerEntry{
			Provider:       p.Name(),
			Model:          mKey,
			RPDUsedToday:   rpdUsed,
			TokensUsedDay:  tokUsed,
			CooldownUntil:  cdPtr,
			DisabledReason: disabled,
			ResetAt:        resetAt,
		}); err != nil {
			r.reportStoreErr(err)
		}
		if err := r.opts.AIStore.RecordAICall(ctx, r.opts.UserID, ports.AICallRecord{
			ID:         fmt.Sprintf("call-%d-%d", now.UnixNano(), globalCallSeq.Add(1)),
			RunID:      r.opts.RunID,
			PromptHash: promptHash,
			Tier:       string(tier),
			Provider:   p.Name(),
			Model:      mKey,
			IsLocal:    p.IsLocal(),
			Outcome:    outcome,
			ErrorKind:  errKind,
			CreatedAt:  now,
		}); err != nil {
			r.reportStoreErr(err)
		}
	}
}

func (r *Router) recordSuccess(ctx context.Context, p provider.Provider, resp provider.GenerateResponse, promptHash string, tier domain.TaskTier) {
	now := r.now()
	mKey := modelOrDefault(resp.Model)
	r.mu.Lock()
	r.resetExpiredLocked(now)
	if !p.IsLocal() {
		// Request slot was reserved prior to dispatch; add actual cloud token usage here.
		r.cloudTok += int64(resp.TokensIn + resp.TokensOut)
	}
	st, ok := r.states[p.Name()]
	if !ok || st == nil {
		r.mu.Unlock()
		return
	}
	if st.modelRPD == nil {
		st.modelRPD = make(map[string]int)
	}
	if st.modelTokens == nil {
		st.modelTokens = make(map[string]int64)
	}
	if st.resetAt.IsZero() {
		st.resetAt = *NextResetClock(p.Name(), now)
	}
	tok := int64(resp.TokensIn + resp.TokensOut)
	st.rpdUsed++
	st.tokensUsed += tok
	st.modelRPD[mKey]++
	st.modelTokens[mKey] += tok
	if resp.RateLimits.RemainingRequests != nil {
		v := *resp.RateLimits.RemainingRequests
		st.rpmRemaining = &v
	}
	if resp.RateLimits.RetryAfter > 0 {
		st.cooldownUntil = now.Add(resp.RateLimits.RetryAfter)
	}
	rpdUsed := st.modelRPD[mKey]
	tokUsed := st.modelTokens[mKey]
	var rpmRem *int
	if st.rpmRemaining != nil {
		v := *st.rpmRemaining
		rpmRem = &v
	}
	var cdPtr *time.Time
	if !st.cooldownUntil.IsZero() && now.Before(st.cooldownUntil) {
		cd := st.cooldownUntil
		cdPtr = &cd
	}
	disabled := st.disabledReason
	resetAt := st.resetAt
	r.mu.Unlock()

	if cdPtr != nil && r.opts.Shared != nil {
		r.opts.Shared.mu.Lock()
		if prev := r.opts.Shared.cooldowns[p.Name()]; cdPtr.After(prev) {
			r.opts.Shared.cooldowns[p.Name()] = *cdPtr
		}
		r.opts.Shared.mu.Unlock()
	}

	if r.opts.AIStore != nil {
		if err := r.opts.AIStore.UpsertQuotaLedger(ctx, r.opts.UserID, ports.QuotaLedgerEntry{
			Provider:       p.Name(),
			Model:          mKey,
			RPDUsedToday:   rpdUsed,
			TokensUsedDay:  tokUsed,
			RPMRemaining:   rpmRem,
			CooldownUntil:  cdPtr,
			DisabledReason: disabled,
			ResetAt:        &resetAt,
		}); err != nil {
			r.reportStoreErr(err)
		}
		if err := r.opts.AIStore.RecordAICall(ctx, r.opts.UserID, ports.AICallRecord{
			ID:         fmt.Sprintf("call-%d-%d", now.UnixNano(), globalCallSeq.Add(1)),
			RunID:      r.opts.RunID,
			PromptHash: promptHash,
			Tier:       string(tier),
			Provider:   p.Name(),
			Model:      mKey,
			IsLocal:    p.IsLocal(),
			TokensIn:   resp.TokensIn,
			TokensOut:  resp.TokensOut,
			LatencyMs:  int(resp.LatencyMs),
			Outcome:    "ok",
			CreatedAt:  now,
		}); err != nil {
			r.reportStoreErr(err)
		}
	}
}

func (r *Router) lookupCache(ctx context.Context, hash string) (provider.GenerateResponse, bool) {
	if r.opts.Shared != nil {
		if cached, ok := r.opts.Shared.loadMemCache(hash, r.now()); ok {
			return cached, true
		}
	} else {
		r.mu.Lock()
		cached, ok := r.memCache[hash]
		r.mu.Unlock()
		if ok {
			return cached, true
		}
	}
	if r.opts.AIStore != nil {
		e, found, err := r.opts.AIStore.PromptCacheGet(ctx, r.opts.UserID, hash)
		if err != nil {
			r.reportStoreErr(err)
			return provider.GenerateResponse{}, false
		}
		if found {
			resp := provider.GenerateResponse{
				Text:      e.Response,
				Provider:  e.Provider,
				Model:     e.Model,
				TokensIn:  e.TokensIn,
				TokensOut: e.TokensOut,
			}
			if r.opts.Shared != nil {
				r.opts.Shared.storeMemCache(hash, resp, r.now())
			} else {
				r.mu.Lock()
				r.storeLocalMemCacheLocked(hash, resp)
				r.mu.Unlock()
			}
			return resp, true
		}
	}
	return provider.GenerateResponse{}, false
}

func (r *Router) storeLocalMemCacheLocked(hash string, resp provider.GenerateResponse) {
	if _, exists := r.memCache[hash]; !exists {
		if len(r.memCache) >= maxMemCacheEntries {
			evict := memCacheEvictBatch
			if evict > len(r.cacheOrder) {
				evict = len(r.cacheOrder)
			}
			for _, old := range r.cacheOrder[:evict] {
				delete(r.memCache, old)
			}
			r.cacheOrder = append([]string(nil), r.cacheOrder[evict:]...)
		}
		r.cacheOrder = append(r.cacheOrder, hash)
	}
	r.memCache[hash] = resp
}

func (r *Router) storeCache(ctx context.Context, hash string, resp provider.GenerateResponse) {
	now := r.now()
	exp := now.Add(promptCacheTTL)
	if r.opts.Shared != nil {
		r.opts.Shared.storeMemCache(hash, resp, now)
	} else {
		r.mu.Lock()
		r.storeLocalMemCacheLocked(hash, resp)
		r.mu.Unlock()
	}
	if r.opts.AIStore != nil {
		if err := r.opts.AIStore.PromptCachePut(ctx, r.opts.UserID, ports.PromptCacheEntry{
			PromptHash: hash,
			Provider:   resp.Provider,
			Model:      resp.Model,
			Response:   resp.Text,
			TokensIn:   resp.TokensIn,
			TokensOut:  resp.TokensOut,
			ExpiresAt:  &exp,
		}); err != nil {
			r.reportStoreErr(err)
		}
	}
}

// NextResetClock returns provider-specific daily reset boundaries:
// Gemini resets at 00:00 Pacific; Cloudflare Workers AI resets at 00:00 UTC.
func NextResetClock(provName string, now time.Time) *time.Time {
	lower := strings.ToLower(provName)
	if strings.Contains(lower, "gemini") {
		loc, err := time.LoadLocation("America/Los_Angeles")
		if err != nil {
			loc = time.FixedZone("PST", -8*3600)
		}
		pt := now.In(loc)
		next := time.Date(pt.Year(), pt.Month(), pt.Day()+1, 0, 0, 0, 0, loc).UTC()
		return &next
	}
	utc := now.UTC()
	next := time.Date(utc.Year(), utc.Month(), utc.Day()+1, 0, 0, 0, 0, time.UTC)
	return &next
}

func (r *Router) reportStoreErr(err error) {
	if r.opts.OnStoreError != nil {
		r.opts.OnStoreError(err)
	}
}

func (r *Router) emitAgentEvent(ev AgentEvent) {
	if r.opts.OnAgentEvent != nil {
		r.opts.OnAgentEvent(ev)
	}
}

func classifyErrorKind(err error) string {
	for _, kind := range []domain.ErrorKind{
		domain.ErrKindRateLimited,
		domain.ErrKindRegionRefused,
		domain.ErrKindAuthRequired,
		domain.ErrKindValidationFailed,
		domain.ErrKindTransport,
	} {
		if domain.IsKind(err, kind) {
			return string(kind)
		}
	}
	return "error"
}

func previewText(s string, maxRunes int) string {
	runes := []rune(s)
	if len(runes) <= maxRunes {
		return s
	}
	return string(runes[:maxRunes]) + "..."
}

type streamCoalescer struct {
	mu        sync.Mutex
	emit      func(kind, text string)
	kind      string
	buf       strings.Builder
	lastFlush time.Time
}

func newStreamCoalescer(emit func(kind, text string)) *streamCoalescer {
	return &streamCoalescer{emit: emit, lastFlush: time.Now()}
}

func (c *streamCoalescer) Push(kind, text string) {
	if text == "" {
		return
	}
	c.mu.Lock()
	var flushKind, flushText string
	if c.kind != "" && c.kind != kind && c.buf.Len() > 0 {
		flushKind = c.kind
		flushText = c.buf.String()
		c.buf.Reset()
		c.lastFlush = time.Now()
	}
	c.kind = kind
	c.buf.WriteString(text)
	if flushText == "" && (c.buf.Len() >= streamFlushBytes || time.Since(c.lastFlush) >= streamFlushInterval) {
		flushKind = c.kind
		flushText = c.buf.String()
		c.buf.Reset()
		c.lastFlush = time.Now()
	}
	c.mu.Unlock()
	if flushText != "" && c.emit != nil {
		c.emit(flushKind, flushText)
	}
}

func (c *streamCoalescer) Flush() {
	c.mu.Lock()
	if c.buf.Len() == 0 {
		c.mu.Unlock()
		return
	}
	kind := c.kind
	text := c.buf.String()
	c.buf.Reset()
	c.lastFlush = time.Now()
	c.mu.Unlock()
	if c.emit != nil {
		c.emit(kind, text)
	}
}

func modelOrDefault(m string) string {
	if m == "" {
		return "auto"
	}
	return m
}
