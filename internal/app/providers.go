package app

import (
	"context"
	"fmt"
	"net"
	"net/url"
	"sort"
	"strings"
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
	Name             string `json:"name"`
	Local            bool   `json:"local"`
	CostTier         string `json:"cost_tier"`
	TrainsOnFreeTier bool   `json:"trains_on_free_tier"`
	SkippedReason    string `json:"skipped_reason,omitempty"`
	Active           bool   `json:"active"`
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

	for _, name := range names {
		pc := cfg.AI.Providers[name]
		local := name == "strata" || name == "ollama" || ((name == "lmstudio" || name == "vllm" || name == "llama_cpp" || name == "llamacpp" || name == "llama-server") && isLoopbackURL(pc.BaseURL))
		if pc.BaseURL != "" {
			endpoints[name] = pc.BaseURL
		}

		apiKey := ""
		if pc.APIKeyEnv != "" {
			apiKey, _ = config.ResolveSecret(pc.APIKeyEnv, s.getenv)
		}
		accountID := ""
		if pc.AccountIDEnv != "" {
			accountID, _ = config.ResolveSecret(pc.AccountIDEnv, s.getenv)
		}

		enabled := pc.Enabled || apiKey != ""
		if name == "opencode" && pc.Mode == "serve" && pc.Enabled {
			enabled = true
		}

		costTier := pc.CostTier
		if name == "openai" && costTier == "" {
			costTier = "paid"
		}
		pi := ProviderInfo{
			Name:             name,
			Local:            local,
			CostTier:         costTier,
			TrainsOnFreeTier: pc.TrainsOnFreeTier,
		}
		if !enabled {
			pi.SkippedReason = "disabled or API key env unset"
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

		if name == "opencode" && pc.Mode != "zen_http" {
			mode := cli_agent.ModeOpenCodeServe
			if pc.Mode == "run_cli" {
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
			Name:    c.Name,
			BaseURL: c.BaseURL,
			APIKey:  apiKey,
			Local:   local,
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
	if len(provs) == 0 {
		provs, _, _ = s.BuildProviders(cfg)
	}
	if len(provs) == 0 {
		return nil
	}
	rOpts := router.Options{
		Mode:                   mode,
		PinnedModel:            pinnedModel,
		ForceCheapForTrivial:   cfg.AI.ForceCheapForTrivial,
		AutoDiscoverFreeModels: cfg.AI.AutoDiscoverFreeModels,
		AllowTrainingProviders: cfg.Privacy.AllowTrainingProviders,
		RedactPIIForCloud:      cfg.Privacy.RedactPIIForCloud,
		MaxRequestsPerRun:      cfg.Limits.MaxAIRequestsPerRun,
		DailyCloudTokenBudget:  cfg.Limits.DailyCloudTokenBudget,
		Redactor:               redact.New(identity),
		OnStoreError: func(err error) {
			s.emitWarning("ai", userSlug, fmt.Sprintf("ai store error: %v", err))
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
	mode := domain.AIModeAuto
	if cfg.AI.Mode == domain.AIModeOfflineLocalOnly {
		mode = domain.AIModeOfflineLocalOnly
	}
	r := s.newAIRouterWithMode(userSlug, cfg, mode, "", identity, st, userID, runID, p)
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
	_, info, warnings := s.BuildProviders(cfg)
	return info, warnings, nil
}

func (s *Service) TestProviders(ctx context.Context, userSlug string) ([]provider.HealthStatus, error) {
	_, cfg, err := s.resolveUserAndConfig(userSlug)
	if err != nil {
		return nil, err
	}
	provs, _, _ := s.BuildProviders(cfg)
	out := make([]provider.HealthStatus, 0, len(provs))
	for _, p := range provs {
		out = append(out, p.HealthCheck(ctx))
	}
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

// AIStatsSummary aggregates provider readiness, today's token ledger, and humanizer learning counts.
type AIStatsSummary struct {
	UserSlug         string `json:"user_slug"`
	AIMode           string `json:"ai_mode"`
	PinnedModel      string `json:"pinned_model,omitempty"`
	CouncilEnabled   bool   `json:"council_enabled"`
	CouncilTrigger   string `json:"council_trigger"`
	ActiveProviders  int    `json:"active_providers"`
	TotalProviders   int    `json:"total_providers"`
	CallsToday       int    `json:"calls_today"`
	CloudTokensToday int64  `json:"cloud_tokens_today"`
	LocalTokensToday int64  `json:"local_tokens_today"`
	LearnedTells     int    `json:"learned_tells"`
	DBConnected      bool   `json:"db_connected"`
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
	out := AIStatsSummary{
		UserSlug:        ws.UserSlug,
		AIMode:          string(cfg.AI.Mode),
		PinnedModel:     cfg.AI.PinnedModel,
		CouncilEnabled:  cfg.AI.Council.Enabled,
		CouncilTrigger:  string(cfg.AI.Council.Trigger),
		ActiveProviders: activeCnt,
		TotalProviders:  len(infos),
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
	if ais, ok := st.(ports.AIStore); ok {
		if sum, sErr := ais.SummarizeAICallsSince(ctx, user.ID, dayStart); sErr == nil {
			out.CallsToday = sum.Calls
			out.CloudTokensToday = sum.CloudTokens
			out.LocalTokensToday = sum.LocalTokens
		}
	}
	if hs, ok := st.(ports.HumanizerStore); ok {
		if tells, tErr := hs.ListActiveLearnedAITells(ctx, user.ID); tErr == nil {
			out.LearnedTells = len(tells)
		}
	}
	return out, nil
}
