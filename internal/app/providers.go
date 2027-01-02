package app

import (
	"context"
	"fmt"
	"net"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/pya-h/JobMate/internal/ai/bench"
	"github.com/pya-h/JobMate/internal/ai/cli_agent"
	"github.com/pya-h/JobMate/internal/ai/provider"
	"github.com/pya-h/JobMate/internal/ai/redact"
	"github.com/pya-h/JobMate/internal/ai/router"
	"github.com/pya-h/JobMate/internal/config"
	"github.com/pya-h/JobMate/internal/domain"
	"github.com/pya-h/JobMate/internal/ports"
)

type ProviderInfo struct {
	Name             string   `json:"name"`
	Local            bool     `json:"local"`
	Reachable        *bool    `json:"reachable,omitempty"`
	CostTier         string   `json:"cost_tier"`
	TrainsOnFreeTier bool     `json:"trains_on_free_tier"`
	SkippedReason    string   `json:"skipped_reason,omitempty"`
	Active           bool     `json:"active"`
	ConfiguredModels []string `json:"configured_models,omitempty"`
}

// ProviderModelsView holds discovered and configured models for a single provider.
type ProviderModelsView struct {
	Provider  string               `json:"provider"`
	Local     bool                 `json:"local"`
	Reachable *bool                `json:"reachable,omitempty"`
	CostTier  string               `json:"cost_tier"`
	Active    bool                 `json:"active"`
	Models    []provider.ModelInfo `json:"models"`
	Error     string               `json:"error,omitempty"`
}

func (s *Service) BuildProviders(cfg config.Config) ([]provider.Provider, []ProviderInfo, []string) {
	if s.disableAIProviders {
		return nil, nil, []string{"ai providers disabled for this process"}
	}
	var active []provider.Provider
	var info []ProviderInfo
	endpoints := make(map[string]string)

	names := make([]string, 0, len(cfg.AI.Providers))
	for name := range cfg.AI.Providers {
		names = append(names, name)
	}
	sort.Strings(names)

	apiClient, streamClient := s.sharedAIHTTPClients()
	for _, name := range names {
		pc := cfg.AI.Providers[name]
		local := name == "strata" || name == "ollama" || ((name == "lmstudio" || name == "vllm" || name == "llama_cpp" || name == "llamacpp" || name == "llama-server") && isLoopbackURL(pc.BaseURL))
		if pc.BaseURL != "" {
			endpoints[name] = pc.BaseURL
		} else if name == "opencode" && pc.ServeURL != "" {
			endpoints[name] = pc.ServeURL
		}

		apiKey := ""
		if pc.APIKeyEnv != "" {
			apiKey, _ = config.ResolveSecret(pc.APIKeyEnv, s.getenv)
		}
		accountID := ""
		if pc.AccountIDEnv != "" {
			accountID, _ = config.ResolveSecret(pc.AccountIDEnv, s.getenv)
		}

		enabled := !pc.Disabled && (pc.Enabled || apiKey != "")
		envOpenCodeMode := ""
		pcMode := strings.ToLower(strings.TrimSpace(pc.Mode))
		if name == "opencode" {
			envOpenCodeMode = strings.ToLower(strings.TrimSpace(s.getenv("OPENCODE_MODE")))
			if envOpenCodeMode != "" {
				switch envOpenCodeMode {
				case "zen_http", "serve", "run_cli":
					pcMode = envOpenCodeMode
					if !pc.Disabled && (envOpenCodeMode == "serve" || envOpenCodeMode == "run_cli") {
						enabled = true
					}
				default:
					pi := ProviderInfo{
						Name:             name,
						Local:            local,
						CostTier:         pc.CostTier,
						TrainsOnFreeTier: pc.TrainsOnFreeTier,
						SkippedReason:    fmt.Sprintf("invalid OPENCODE_MODE %q (expected zen_http, serve, or run_cli)", envOpenCodeMode),
					}
					info = append(info, pi)
					continue
				}
			}
			if !pc.Disabled && pcMode == "serve" && pc.Enabled {
				enabled = true
			}
		}

		costTier := pc.CostTier
		if name == "openai" && costTier == "" {
			costTier = "paid"
		}
		configuredModels := make([]string, 0, len(pc.Models)+len(pc.ExtraModels))
		configuredModels = append(configuredModels, pc.Models...)
		configuredModels = append(configuredModels, pc.ExtraModels...)
		pi := ProviderInfo{
			Name:             name,
			Local:            local,
			CostTier:         costTier,
			TrainsOnFreeTier: pc.TrainsOnFreeTier,
			ConfiguredModels: configuredModels,
		}
		if !enabled {
			if pc.Disabled {
				pi.SkippedReason = "disabled in config"
			} else {
				pi.SkippedReason = "disabled or API key env unset"
			}
			info = append(info, pi)
			continue
		}
		if cfg.AI.Mode == "offline_local_only" && !local {
			pi.SkippedReason = "blocked by offline_local_only"
			info = append(info, pi)
			continue
		}
		if !cfg.Privacy.AllowTrainingProviders && pc.TrainsOnFreeTier {
			pi.SkippedReason = "blocked by privacy.allow_training_providers=false"
			info = append(info, pi)
			continue
		}

		useOpenCodeCLI := name == "opencode" && pcMode != "zen_http" && (pc.Enabled || apiKey == "" || envOpenCodeMode == "serve" || envOpenCodeMode == "run_cli")
		if useOpenCodeCLI {
			mode := cli_agent.ModeOpenCodeServe
			if pcMode == "run_cli" {
				mode = cli_agent.ModeOpenCodeRunCLI
			}
			active = append(active, cli_agent.NewAdapter(cli_agent.Config{
				Name:             name,
				Mode:             mode,
				ServeURL:         pc.ServeURL,
				TrainsOnFreeTier: pc.TrainsOnFreeTier,
			}))
			pi.Active = true
			info = append(info, pi)
			continue
		}

		baseURL := strings.TrimSpace(pc.BaseURL)
		dialect := provider.DialectOpenAICompat
		switch name {
		case "openrouter":
			if baseURL == "" {
				baseURL = "https://openrouter.ai/api/v1"
			}
			dialect = provider.DialectOpenRouter
		case "groq":
			if baseURL == "" {
				baseURL = "https://api.groq.com/openai/v1"
			}
		case "cloudflare":
			dialect = provider.DialectCloudflare
			if baseURL == "" && accountID != "" {
				baseURL = fmt.Sprintf("https://api.cloudflare.com/client/v4/accounts/%s/ai/v1", accountID)
			}
		case "gemini":
			if baseURL == "" {
				baseURL = "https://generativelanguage.googleapis.com/v1beta/openai"
			}
		case "github_models":
			if baseURL == "" {
				baseURL = "https://models.github.ai/inference"
			}
			dialect = provider.DialectGitHubModels
		case "nvidia":
			if baseURL == "" {
				baseURL = "https://integrate.api.nvidia.com/v1"
			}
		case "openai":
			if baseURL == "" {
				baseURL = "https://api.openai.com/v1"
			}
		case "ollama":
			dialect = provider.DialectOllama
		case "opencode":
			dialect = provider.DialectOpenCode
			if baseURL == "" {
				baseURL = "https://opencode.ai/zen/v1"
			}
		}
		if baseURL == "" {
			pi.SkippedReason = "missing base_url or account_id"
			info = append(info, pi)
			continue
		}
		extraModels := make([]string, 0, len(pc.Models)+len(pc.ExtraModels))
		extraModels = append(extraModels, pc.Models...)
		extraModels = append(extraModels, pc.ExtraModels...)
		active = append(active, provider.NewOpenAICompat(provider.OpenAICompatConfig{
			Name:             name,
			BaseURL:          baseURL,
			APIKey:           apiKey,
			AccountID:        accountID,
			Local:            local,
			AutoFree:         pc.AutoFree,
			TrainsOnFreeTier: pc.TrainsOnFreeTier,
			CostTier:         costTier,
			Dialect:          dialect,
			ExtraModels:      extraModels,
			MaxInFlight:      pc.MaxInFlight,
			HTTPClient:       apiClient,
			StreamClient:     streamClient,
		}))
		pi.Active = true
		info = append(info, pi)
	}

	for _, c := range cfg.AI.Custom {
		if c.BaseURL != "" {
			endpoints[c.Name] = c.BaseURL
		}
		if !c.Enabled {
			continue
		}
		local := isLoopbackURL(c.BaseURL)
		if cfg.AI.Mode == "offline_local_only" && !local {
			info = append(info, ProviderInfo{
				Name:          c.Name,
				Local:         false,
				CostTier:      "custom",
				SkippedReason: "blocked by offline_local_only",
			})
			continue
		}
		apiKey, _ := config.ResolveSecret(c.APIKeyEnv, s.getenv)
		active = append(active, provider.NewOpenAICompat(provider.OpenAICompatConfig{
			Name:         c.Name,
			BaseURL:      c.BaseURL,
			APIKey:       apiKey,
			Local:        local,
			HTTPClient:   apiClient,
			StreamClient: streamClient,
		}))
		info = append(info, ProviderInfo{Name: c.Name, Local: local, Active: true, CostTier: "custom"})
	}

	for _, ag := range cfg.AI.CLIAgents {
		pi := ProviderInfo{
			Name:             ag.Name,
			Local:            false,
			CostTier:         "cli_agent_free",
			TrainsOnFreeTier: ag.TrainsOnFreeTier,
		}
		if !ag.Enabled {
			pi.SkippedReason = "disabled"
			info = append(info, pi)
			continue
		}
		if cfg.AI.Mode == "offline_local_only" {
			pi.SkippedReason = "blocked by offline_local_only"
			info = append(info, pi)
			continue
		}
		if !cfg.Privacy.AllowTrainingProviders && ag.TrainsOnFreeTier {
			pi.SkippedReason = "blocked by privacy.allow_training_providers=false"
			info = append(info, pi)
			continue
		}
		active = append(active, cli_agent.NewAdapter(cli_agent.Config{
			Name:             ag.Name,
			Command:          append([]string(nil), ag.Command...),
			TrainsOnFreeTier: ag.TrainsOnFreeTier,
		}))
		pi.Active = true
		info = append(info, pi)
	}

	warnings := provider.DetectPortCollisions(endpoints)
	return active, info, warnings
}

func isLoopbackURL(raw string) bool {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return false
	}
	host := u.Hostname()
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func (s *Service) newAIRouterWithMode(userSlug string, cfg config.Config, mode domain.AIMode, pinnedModel string, identity domain.Identity, st ports.Store, userID int64, runID string, provs ...provider.Provider) *router.Router {
	return s.newAIRouterFull(userSlug, cfg, mode, cfg.AI.ExecutionMode, "", pinnedModel, identity, st, userID, runID, provs...)
}

func (s *Service) newAIRouterFull(userSlug string, cfg config.Config, mode domain.AIMode, execMode domain.AIExecutionMode, cacheNS, pinnedModel string, identity domain.Identity, st ports.Store, userID int64, runID string, provs ...provider.Provider) *router.Router {
	if len(provs) == 0 {
		provs, _, _ = s.BuildProviders(cfg)
	}
	if len(provs) == 0 {
		return nil
	}
	scope := cfg.AI.ModelScope
	if scope == "" {
		scope = domain.AIModelScopeFree
	}
	if execMode == "" {
		execMode = domain.AIExecutionSingle
	}
	rOpts := router.Options{
		Mode:                   mode,
		ModelScope:             scope,
		ExecutionMode:          execMode,
		BatchSize:              cfg.AI.BatchSize,
		CacheNamespace:         cacheNS,
		PinnedModel:            pinnedModel,
		ForceCheapForTrivial:   cfg.AI.ForceCheapForTrivial,
		AutoDiscoverFreeModels: cfg.AI.AutoDiscoverFreeModels,
		AllowTrainingProviders: cfg.Privacy.AllowTrainingProviders,
		RedactPIIForCloud:      cfg.Privacy.RedactPIIForCloud,
		MaxRequestsPerRun:      cfg.Limits.MaxAIRequestsPerRun,
		DailyCloudTokenBudget:  cfg.Limits.DailyCloudTokenBudget,
		Redactor:               redact.New(identity),
		Shared:                 s.getAISharedState(userSlug),
		OnStoreError: func(err error) {
			s.emitWarning("ai", userSlug, fmt.Sprintf("ai store error: %v", err))
		},
		OnAgentEvent: func(ae router.AgentEvent) {
			kind := EventAgentDelta
			msg := ""
			switch ae.Kind {
			case "start":
				kind = EventAgentStart
				msg = fmt.Sprintf("%s:%s (%s)", ae.Provider, ae.Model, ae.Task)
			case "thinking":
				kind = EventAgentThinking
				msg = ae.Text
			case "delta":
				kind = EventAgentDelta
				msg = ae.Text
			case "done":
				kind = EventAgentDone
				msg = fmt.Sprintf("%s:%s done (%dms, %d/%d tok)", ae.Provider, ae.Model, ae.LatencyMs, ae.TokensIn, ae.TokensOut)
			case "error":
				kind = EventAgentError
				msg = ae.Error
			}
			s.emitEvent(Event{
				Kind:      kind,
				Stage:     ae.Task,
				Message:   msg,
				UserSlug:  userSlug,
				Timestamp: time.Now().UTC(),
				Data: map[string]any{
					"call_id":       ae.CallID,
					"kind":          ae.Kind,
					"task":          ae.Task,
					"tier":          ae.Tier,
					"mode":          ae.Mode,
					"provider":      ae.Provider,
					"model":         ae.Model,
					"text":          ae.Text,
					"tokens_in":     ae.TokensIn,
					"tokens_out":    ae.TokensOut,
					"latency_ms":    ae.LatencyMs,
					"cached":        ae.Cached,
					"error_kind":    ae.ErrorKind,
					"error":         ae.Error,
					"will_fallback": ae.WillFallback,
				},
			})
		},
		UserID: userID,
		RunID:  runID,
	}
	if ais, ok := st.(ports.AIStore); ok && st != nil {
		rOpts.AIStore = ais
	}
	return router.New(rOpts, provs...)
}

func (s *Service) newAIRouter(userSlug string, cfg config.Config, identity domain.Identity, st ports.Store, userID int64, runID string, provs ...provider.Provider) *router.Router {
	return s.newAIRouterWithMode(userSlug, cfg, cfg.AI.Mode, cfg.AI.PinnedModel, identity, st, userID, runID, provs...)
}

func (s *Service) wrapProviderWithRouter(userSlug string, cfg config.Config, identity domain.Identity, st ports.Store, userID int64, runID string, p provider.Provider) provider.Provider {
	if p == nil {
		return nil
	}
	// Avoid letting a global pinned model override explicitly selected council proposers/judges.
	// Force single execution and per-provider cache namespace so proposers never collide or recurse.
	mode := domain.AIModeAuto
	if cfg.AI.Mode == domain.AIModeOfflineLocalOnly {
		mode = domain.AIModeOfflineLocalOnly
	}
	r := s.newAIRouterFull(userSlug, cfg, mode, domain.AIExecutionSingle, "wrap:"+p.Name(), "", identity, st, userID, runID, p)
	if r == nil {
		return p
	}
	return routerProvider{r: r, name: p.Name(), local: p.IsLocal(), trains: p.TrainsOnFreeTier(), costTier: p.CostTier()}
}

func (s *Service) ListProviders(userSlug string) ([]ProviderInfo, []string, error) {
	_, cfg, err := s.resolveUserAndConfig(userSlug)
	if err != nil {
		return nil, nil, err
	}
	provs, info, warnings := s.BuildProviders(cfg)
	byName := make(map[string]provider.Provider, len(provs))
	for _, p := range provs {
		byName[p.Name()] = p
	}
	for i := range info {
		if !info[i].Active || !info[i].Local {
			continue
		}
		if p, ok := byName[info[i].Name]; ok {
			if ep, hasEP := p.(provider.EndpointProvider); hasEP && strings.TrimSpace(ep.BaseURL()) != "" {
				reach := router.CheckEndpointReachable(ep.BaseURL())
				info[i].Reachable = &reach
				if !reach {
					info[i].SkippedReason = "local server not running"
				}
			}
		}
	}
	return info, warnings, nil
}

func (s *Service) TestProviders(ctx context.Context, userSlug string) ([]provider.HealthStatus, error) {
	_, cfg, err := s.resolveUserAndConfig(userSlug)
	if err != nil {
		return nil, err
	}
	provs, _, _ := s.BuildProviders(cfg)
	out := make([]provider.HealthStatus, len(provs))
	var wg sync.WaitGroup
	for i, p := range provs {
		wg.Add(1)
		go func(idx int, prov provider.Provider) {
			defer wg.Done()
			pCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
			defer cancel()
			out[idx] = prov.HealthCheck(pCtx)
		}(i, p)
	}
	wg.Wait()
	return out, nil
}

func (s *Service) BenchProviders(ctx context.Context, userSlug string) ([]bench.ProviderBenchResult, error) {
	_, cfg, err := s.resolveUserAndConfig(userSlug)
	if err != nil {
		return nil, err
	}
	provs, _, _ := s.BuildProviders(cfg)
	out := make([]bench.ProviderBenchResult, 0, len(provs))
	for _, p := range provs {
		out = append(out, bench.RunSuite(ctx, p))
	}
	return out, nil
}

// QuotaStatusView surfaces persisted cooldown/disable state for the UI.
type QuotaStatusView struct {
	Provider       string     `json:"provider"`
	Model          string     `json:"model"`
	RPDUsedToday   int        `json:"rpd_used_today"`
	RPDLimit       int        `json:"rpd_limit,omitempty"`
	TokensUsedDay  int64      `json:"tokens_used_day"`
	CooldownUntil  *time.Time `json:"cooldown_until,omitempty"`
	DisabledReason string     `json:"disabled_reason,omitempty"`
}

// AIStatsSummary aggregates provider readiness, today's token ledger, and humanizer learning counts.
type AIStatsSummary struct {
	UserSlug              string            `json:"user_slug"`
	AIMode                string            `json:"ai_mode"`
	ModelScope            string            `json:"model_scope"`
	ExecutionMode         string            `json:"execution_mode"`
	BatchSize             int               `json:"batch_size"`
	PinnedModel           string            `json:"pinned_model,omitempty"`
	ForceCheapForTrivial  bool              `json:"force_cheap_for_trivial"`
	CouncilEnabled        bool              `json:"council_enabled"`
	CouncilTrigger        string            `json:"council_trigger"`
	ActiveProviders       int               `json:"active_providers"`
	TotalProviders        int               `json:"total_providers"`
	CallsToday            int               `json:"calls_today"`
	CloudTokensToday      int64             `json:"cloud_tokens_today"`
	LocalTokensToday      int64             `json:"local_tokens_today"`
	DailyCloudTokenBudget int64             `json:"daily_cloud_token_budget"`
	MaxAIRequestsPerRun   int               `json:"max_ai_requests_per_run"`
	CacheHits             int64             `json:"cache_hits"`
	QuotaEntries          []QuotaStatusView `json:"quota_entries,omitempty"`
	LearnedTells          int               `json:"learned_tells"`
	DBConnected           bool              `json:"db_connected"`
}

func (s *Service) GetAIStats(ctx context.Context, userSlug string) (AIStatsSummary, error) {
	ws, cfg, err := s.resolveUserAndConfig(userSlug)
	if err != nil {
		return AIStatsSummary{}, err
	}
	_, infos, _ := s.BuildProviders(cfg)
	activeCnt := 0
	for _, info := range infos {
		if info.Active {
			activeCnt++
		}
	}
	scope := cfg.AI.ModelScope
	if scope == "" {
		scope = domain.AIModelScopeFree
	}
	execMode := cfg.AI.ExecutionMode
	if execMode == "" {
		execMode = domain.AIExecutionSingle
	}
	batchSize := cfg.AI.BatchSize
	if batchSize == 0 {
		batchSize = 3
	}
	out := AIStatsSummary{
		UserSlug:              ws.UserSlug,
		AIMode:                string(cfg.AI.Mode),
		ModelScope:            string(scope),
		ExecutionMode:         string(execMode),
		BatchSize:             batchSize,
		PinnedModel:           cfg.AI.PinnedModel,
		ForceCheapForTrivial:  cfg.AI.ForceCheapForTrivial,
		CouncilEnabled:        cfg.AI.Council.Enabled,
		CouncilTrigger:        string(cfg.AI.Council.Trigger),
		ActiveProviders:       activeCnt,
		TotalProviders:        len(infos),
		DailyCloudTokenBudget: cfg.Limits.DailyCloudTokenBudget,
		MaxAIRequestsPerRun:   cfg.Limits.MaxAIRequestsPerRun,
		CacheHits:             s.getAISharedState(ws.UserSlug).CacheHits(),
	}
	st, owned, _, dbErr := s.openStoreIfAvailable(ctx, cfg)
	if dbErr != nil || st == nil {
		return out, nil
	}
	if owned {
		defer st.Close()
	}
	user, found, fErr := st.FindUser(ctx, ws.UserSlug)
	if fErr != nil || !found {
		return out, nil
	}
	out.DBConnected = true
	dayStart := time.Now().UTC().Truncate(24 * time.Hour)
	now := time.Now().UTC()
	if ais, ok := st.(ports.AIStore); ok {
		if sum, sErr := ais.SummarizeAICallsSince(ctx, user.ID, dayStart); sErr == nil {
			out.CallsToday = sum.Calls
			out.CloudTokensToday = sum.CloudTokens
			out.LocalTokensToday = sum.LocalTokens
		}
		if entries, qErr := ais.ListQuotaLedger(ctx, user.ID); qErr == nil {
			for _, e := range entries {
				if e.DisabledReason == "" && (e.CooldownUntil == nil || !now.Before(*e.CooldownUntil)) && e.RPDUsedToday == 0 {
					continue
				}
				out.QuotaEntries = append(out.QuotaEntries, QuotaStatusView{
					Provider:       e.Provider,
					Model:          e.Model,
					RPDUsedToday:   e.RPDUsedToday,
					RPDLimit:       e.RPDLimit,
					TokensUsedDay:  e.TokensUsedDay,
					CooldownUntil:  e.CooldownUntil,
					DisabledReason: e.DisabledReason,
				})
			}
		}
	}
	if hs, ok := st.(ports.HumanizerStore); ok {
		if tells, tErr := hs.ListActiveLearnedAITells(ctx, user.ID); tErr == nil {
			out.LearnedTells = len(tells)
		}
	}
	return out, nil
}

// ResetProviderQuota clears in-memory and persisted quota disables/cooldowns
// for one provider (or all providers when providerName is empty).
func (s *Service) ResetProviderQuota(ctx context.Context, userSlug, providerName string) error {
	ws, cfg, err := s.resolveUserAndConfig(userSlug)
	if err != nil {
		return err
	}
	target := strings.ToLower(strings.TrimSpace(providerName))
	s.getAISharedState(ws.UserSlug).ResetProvider(target)
	s.resetSearchRouterDisabled()

	st, owned, _, dbErr := s.openStoreIfAvailable(ctx, cfg)
	if dbErr != nil || st == nil {
		return nil
	}
	if owned {
		defer st.Close()
	}
	user, found, fErr := st.FindUser(ctx, ws.UserSlug)
	if fErr != nil || !found {
		return nil
	}
	if cleaner, ok := st.(interface {
		ClearQuotaLedger(context.Context, int64, string) error
	}); ok {
		if err := cleaner.ClearQuotaLedger(ctx, user.ID, target); err != nil {
			return fmt.Errorf("clear quota ledger: %w", err)
		}
	}
	return nil
}

// ListProviderModels queries active providers concurrently for live chat models,
// skipping unreachable local servers immediately and filtering by scope ("free" or "all").
func (s *Service) ListProviderModels(ctx context.Context, userSlug, providerFilter string, scopeOpt ...string) ([]ProviderModelsView, error) {
	_, cfg, err := s.resolveUserAndConfig(userSlug)
	if err != nil {
		return nil, err
	}
	effectiveScope := strings.ToLower(strings.TrimSpace(string(cfg.AI.ModelScope)))
	if len(scopeOpt) > 0 && strings.TrimSpace(scopeOpt[0]) != "" {
		effectiveScope = strings.ToLower(strings.TrimSpace(scopeOpt[0]))
	}
	if effectiveScope == "" {
		effectiveScope = string(domain.AIModelScopeFree)
	}
	freeOnly := effectiveScope == string(domain.AIModelScopeFree)

	provs, infos, _ := s.BuildProviders(cfg)
	filter := strings.ToLower(strings.TrimSpace(providerFilter))

	infoByName := make(map[string]ProviderInfo, len(infos))
	for _, info := range infos {
		infoByName[info.Name] = info
	}

	selected := make([]provider.Provider, 0, len(provs))
	for _, p := range provs {
		if filter != "" && !strings.EqualFold(p.Name(), filter) {
			continue
		}
		if filter == "" && freeOnly && p.CostTier() == "paid" {
			continue
		}
		selected = append(selected, p)
	}

	results := make([]ProviderModelsView, len(selected))
	var wg sync.WaitGroup
	for i, p := range selected {
		wg.Add(1)
		go func(idx int, prov provider.Provider) {
			defer wg.Done()
			view := ProviderModelsView{
				Provider: prov.Name(),
				Local:    prov.IsLocal(),
				CostTier: prov.CostTier(),
				Active:   true,
				Models:   []provider.ModelInfo{},
			}
			if prov.IsLocal() {
				if ep, hasEP := prov.(provider.EndpointProvider); hasEP && strings.TrimSpace(ep.BaseURL()) != "" {
					reach := router.CheckEndpointReachable(ep.BaseURL())
					view.Reachable = &reach
					if !reach {
						view.Error = "local server not running"
						results[idx] = view
						return
					}
				}
			}
			pCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
			defer cancel()
			models, lErr := prov.ListModels(pCtx)
			if lErr != nil {
				view.Error = lErr.Error()
				if info, ok := infoByName[prov.Name()]; ok {
					for _, cm := range info.ConfiguredModels {
						if !provider.IsChatModel(cm) {
							continue
						}
						isFree := prov.IsLocal() || prov.CostTier() != "paid"
						if freeOnly && !isFree {
							continue
						}
						view.Models = append(view.Models, provider.ModelInfo{ID: cm, Provider: prov.Name(), IsFree: isFree})
					}
				}
				results[idx] = view
				return
			}
			filtered := make([]provider.ModelInfo, 0, len(models))
			for _, m := range models {
				if !provider.IsChatModel(m.ID) {
					continue
				}
				if freeOnly && !m.IsFree {
					continue
				}
				filtered = append(filtered, m)
			}
			view.Models = filtered
			results[idx] = view
		}(i, p)
	}
	wg.Wait()
	return results, nil
}

// SelectAIOptions holds optional AI routing preference overrides.
type SelectAIOptions struct {
	Mode                 *string
	PinnedModel          *string
	ForceCheapForTrivial *bool
	ModelScope           *string
	ExecutionMode        *string
	BatchSize            *int
}

// SelectAIModel persists AI routing mode, pinned model, and force_cheap_for_trivial
// and broadcasts an EventAgentConfig update to connected UI clients.
func (s *Service) SelectAIModel(ctx context.Context, userSlug, mode, pinnedModel string, forceCheap *bool) (WorkspaceSettingsView, error) {
	var modePtr, pinnedPtr *string
	m := strings.ToLower(strings.TrimSpace(mode))
	switch m {
	case "offline":
		m = string(domain.AIModeOfflineLocalOnly)
	case "":
		if strings.TrimSpace(pinnedModel) != "" {
			m = string(domain.AIModePinned)
		} else {
			m = string(domain.AIModeAuto)
		}
	}
	pm := strings.TrimSpace(pinnedModel)
	modePtr = &m
	pinnedPtr = &pm
	return s.SelectAIOptions(ctx, userSlug, SelectAIOptions{
		Mode:                 modePtr,
		PinnedModel:          pinnedPtr,
		ForceCheapForTrivial: forceCheap,
	})
}

// SelectAIOptions persists any subset of AI routing settings and broadcasts EventAgentConfig.
func (s *Service) SelectAIOptions(ctx context.Context, userSlug string, opts SelectAIOptions) (WorkspaceSettingsView, error) {
	patch := WorkspaceSettingsPatch{
		ForceCheapForTrivial: opts.ForceCheapForTrivial,
		BatchSize:            opts.BatchSize,
	}
	if opts.Mode != nil {
		m := strings.ToLower(strings.TrimSpace(*opts.Mode))
		if m == "offline" {
			m = string(domain.AIModeOfflineLocalOnly)
		}
		if m != "" {
			patch.AIMode = &m
		}
	}
	if opts.PinnedModel != nil {
		pm := strings.TrimSpace(*opts.PinnedModel)
		patch.PinnedModel = &pm
	}
	if opts.ModelScope != nil {
		sc := strings.ToLower(strings.TrimSpace(*opts.ModelScope))
		if sc != "" {
			patch.ModelScope = &sc
		}
	}
	if opts.ExecutionMode != nil {
		ex := strings.ToLower(strings.TrimSpace(*opts.ExecutionMode))
		if ex != "" {
			patch.ExecutionMode = &ex
		}
	}
	view, err := s.UpdateWorkspaceSettings(ctx, userSlug, patch)
	if err != nil {
		return WorkspaceSettingsView{}, err
	}
	s.emitEvent(Event{
		Kind:      EventAgentConfig,
		Stage:     "ai",
		Message:   fmt.Sprintf("AI mode=%s scope=%s exec=%s model=%s", view.AIMode, view.ModelScope, view.ExecutionMode, view.PinnedModel),
		UserSlug:  userSlug,
		Timestamp: time.Now().UTC(),
		Data: map[string]any{
			"ai_mode":                 view.AIMode,
			"model_scope":             view.ModelScope,
			"execution_mode":          view.ExecutionMode,
			"batch_size":              view.BatchSize,
			"pinned_model":            view.PinnedModel,
			"force_cheap_for_trivial": view.ForceCheapForTrivial,
		},
	})
	return view, nil
}

// SetProviderEnabled toggles a built-in provider's enabled flag in config.toml.
func (s *Service) SetProviderEnabled(ctx context.Context, userSlug, providerName string, enabled bool) ([]ProviderInfo, error) {
	name := strings.ToLower(strings.TrimSpace(providerName))
	if name == "" {
		return nil, domain.NewError(domain.ErrKindValidationFailed, "app.SetProviderEnabled", "provider name required", domain.ErrValidationFailed)
	}
	ws, cfg, err := s.resolveUserAndConfig(userSlug)
	if err != nil {
		return nil, err
	}
	st, owned, _, dbErr := s.openStoreIfAvailable(ctx, cfg)
	if dbErr != nil {
		st = nil
		owned = false
	}
	if owned && st != nil {
		defer st.Close()
	}
	var userID int64
	if st != nil {
		if u, uErr := st.EnsureUser(ctx, ws.UserSlug); uErr == nil {
			userID = u.ID
		} else {
			st = nil
		}
	}
	var infos []ProviderInfo
	err = s.withWorkspaceLock(ctx, st, userID, ws.UserSlug, func() error {
		wsL, cfgL, rErr := s.resolveUserAndConfig(userSlug)
		if rErr != nil {
			return rErr
		}
		pc, exists := cfgL.AI.Providers[name]
		if !exists {
			return domain.NewError(domain.ErrKindNotFound, "app.SetProviderEnabled", fmt.Sprintf("unknown provider %q", name), domain.ErrNotFound)
		}
		pc.Enabled = enabled
		pc.Disabled = !enabled
		cfgL.AI.Providers[name] = pc
		if err := cfgL.Validate(); err != nil {
			return fmt.Errorf("invalid config after toggling provider: %w", err)
		}
		if err := wsL.EnsureDirs(); err != nil {
			return fmt.Errorf("ensure workspace dirs: %w", err)
		}
		if err := atomicWriteFile(wsL.ConfigFile, []byte(cfgL.RenderStarterTOML()), 0o600); err != nil {
			return fmt.Errorf("write config: %w", err)
		}
		_, infos, _ = s.BuildProviders(cfgL)
		return nil
	})
	if err != nil {
		return nil, err
	}
	s.emitEvent(Event{
		Kind:      EventAgentConfig,
		Stage:     "ai",
		Message:   fmt.Sprintf("provider %s enabled=%t", name, enabled),
		UserSlug:  ws.UserSlug,
		Timestamp: time.Now().UTC(),
		Data:      map[string]any{"provider": name, "enabled": enabled},
	})
	return infos, nil
}
