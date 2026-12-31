package app

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/pya-h/JobMate/internal/ai/provider"
	"github.com/pya-h/JobMate/internal/ai/router"
	"github.com/pya-h/JobMate/internal/browser/cdp"
	"github.com/pya-h/JobMate/internal/compute"
	"github.com/pya-h/JobMate/internal/config"
	"github.com/pya-h/JobMate/internal/deliver/plan"
	"github.com/pya-h/JobMate/internal/domain"
	"github.com/pya-h/JobMate/internal/form"
	"github.com/pya-h/JobMate/internal/osint"
	"github.com/pya-h/JobMate/internal/ports"
	"github.com/pya-h/JobMate/internal/search"
	"github.com/pya-h/JobMate/internal/sources/discoverweb"
)

// ResearchOptions controls OSINT company research.
type ResearchOptions struct {
	CompanySlug   string
	AmbiguousElig bool
	ForceRefresh  bool
	DisableAI     bool
	Router        *search.Router
	Now           func() time.Time
}

// FormInspectOptions controls layered form capture, canary check, and answer matching.
type FormInspectOptions struct {
	JobID        string
	ForceRefresh bool
	CanaryOnly   bool
	NoBrowser    bool
	HTTPClient   *http.Client
	Browser      form.BrowserCapturer
	Now          func() time.Time
}

// FormInspectResult wraps captured schema, blocker metadata, smart matches, and cache flag.
type FormInspectResult struct {
	UserSlug       string             `json:"user_slug"`
	CacheHit       bool               `json:"cache_hit"`
	Capture        form.CaptureResult `json:"capture"`
	SmartMatches   []form.AnswerMatch `json:"smart_matches,omitempty"`
	CanaryPassed   *bool              `json:"canary_passed,omitempty"`
	FormSchemaHash string             `json:"form_schema_hash,omitempty"`
}

// cachedSearchRouter persists the active search.Router across requests with
// matching config so daily quotas, cooldowns, and disabled flags stick.
type cachedSearchRouter struct {
	key    string
	router *search.Router
}

// ResearchCompany builds and caches a per-fact-TTL CompanyIntelBrief via the
// local-first Search Router, go-trafilatura extraction, and BM25 pre-selection.
func (s *Service) ResearchCompany(ctx context.Context, userSlug, company string, opts ResearchOptions) (osint.ResearchResult, error) {
	ctx, logRun := s.startProcessLog(ctx, userSlug, "research", "Company OSINT: "+company)
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	now := nowFn().UTC()

	ws, cfg, err := s.resolveUserAndConfig(userSlug)
	if err != nil {
		logRun.Finish(err, "")
		return osint.ResearchResult{}, err
	}
	if err := ws.EnsureDirs(); err != nil {
		logRun.Finish(err, "")
		return osint.ResearchResult{}, fmt.Errorf("ensure workspace dirs: %w", err)
	}
	slug := strings.TrimSpace(opts.CompanySlug)
	if slug == "" {
		slug = slugifyCompany(company)
	}

	st, owned, _, dbErr := s.openStoreIfAvailable(ctx, cfg)
	if dbErr != nil {
		logRun.Warn("store", fmt.Sprintf("postgres unavailable: %v", dbErr), nil)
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
		}
	}

	if !opts.ForceRefresh {
		if cached, ok := s.loadCachedBrief(ctx, st, userID, ws.StateDir, slug); ok && osint.IsBriefFresh(cached, now) {
			logRun.Info("cache", "using fresh cached company brief", map[string]any{"slug": slug})
			logRun.Finish(nil, "cache hit")
			return osint.ResearchResult{
				Brief:    cached,
				FactTTLs: osint.ComputeFactTTLs(cached.ResearchedAt),
			}, nil
		}
	}

	compiled, kbErr := s.loadOrCompileKB(ctx, ws)
	if kbErr != nil && !opts.DisableAI {
		s.emitWarning("research", ws.UserSlug, fmt.Sprintf("continuing without compiled kb for redaction: %v", kbErr))
	}

	sr := opts.Router
	if sr == nil {
		sr = s.buildSearchRouter(cfg)
	}
	req := osint.ResearchRequest{
		CompanyName:   company,
		CompanySlug:   slug,
		ResidenceHint: firstNonEmptyStr(cfg.Filters.Location.ResidenceCountry, compiled.Identity.ResidenceCountry),
		AmbiguousElig: opts.AmbiguousElig,
		Now:           nowFn,
	}
	if !opts.DisableAI {
		provs, _, _ := s.BuildProviders(cfg)
		if len(provs) > 0 {
			aiRouter := s.newAIRouter(ws.UserSlug, cfg, compiled.Identity, st, userID, "research:"+slug, provs...)
			rp := routerProvider{r: aiRouter, name: "router", costTier: "routed"}
			req.Synthesizer = rp

			useCouncil := opts.AmbiguousElig || (cfg.AI.Council.Enabled && cfg.AI.Council.Trigger == domain.CouncilAlways)
			if useCouncil && len(provs) >= 2 {
				rawProposers := selectCouncilProposers(provs, cfg.AI.Council.Proposers)
				wrappedProposers := make([]provider.Provider, 0, len(rawProposers))
				for _, wp := range rawProposers {
					wrappedProposers = append(wrappedProposers, s.wrapProviderWithRouter(ws.UserSlug, cfg, compiled.Identity, st, userID, "council:"+slug, wp))
				}
				rawJudge := selectCouncilJudge(provs, cfg.AI.Council.Judge, rp)
				if _, isRP := rawJudge.(routerProvider); !isRP {
					rawJudge = s.wrapProviderWithRouter(ws.UserSlug, cfg, compiled.Identity, st, userID, "council:"+slug, rawJudge)
				}
				req.CouncilProposer = wrappedProposers
				req.CouncilJudge = rawJudge
				if len(req.CouncilProposer) >= 2 {
					req.AmbiguousElig = true
				}
			}
		}
	}
	res, err := osint.Research(ctx, sr, req)
	if err != nil {
		logRun.Finish(err, "")
		return osint.ResearchResult{}, fmt.Errorf("research company: %w", err)
	}

	if err := s.saveCachedBrief(ctx, st, userID, ws.StateDir, res.Brief); err != nil {
		logRun.Warn("persist", fmt.Sprintf("persist company brief failed: %v", err), nil)
		s.emitWarning("research", ws.UserSlug, fmt.Sprintf("persist company brief failed: %v", err))
	}
	logRun.Finish(nil, fmt.Sprintf("backend=%s passages=%d ai_calls=%d council=%t", res.SearchBackend, len(res.Passages), res.AICalls, res.UsedCouncil))
	return res, nil
}

// InspectForm executes progressive form capture, gate detection, pre-apply
// country dropdown canary, and smart-answer matching with persistent caching.
func (s *Service) InspectForm(ctx context.Context, userSlug, applyURL string, opts FormInspectOptions) (FormInspectResult, error) {
	ctx, logRun := s.startProcessLog(ctx, userSlug, "form_inspect", "Form Inspect")
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}

	ws, cfg, err := s.resolveUserAndConfig(userSlug)
	if err != nil {
		logRun.Finish(err, "")
		return FormInspectResult{}, err
	}
	if err := ws.EnsureDirs(); err != nil {
		logRun.Finish(err, "")
		return FormInspectResult{}, fmt.Errorf("ensure workspace dirs: %w", err)
	}
	compiled, kbErr := s.loadOrCompileKB(ctx, ws)
	if kbErr != nil {
		s.emitWarning("form", ws.UserSlug, fmt.Sprintf("continuing without compiled kb: %v", kbErr))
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
		}
	}

	now := nowFn().UTC()
	cacheKey := formCacheKey(opts.JobID, applyURL)
	cachePath := filepath.Join(ws.StateDir, "forms", cacheKey+".json")

	if !opts.ForceRefresh {
		if raw, rErr := os.ReadFile(cachePath); rErr == nil {
			var cached form.CaptureResult
			if uErr := json.Unmarshal(raw, &cached); uErr == nil && len(cached.Schema.Fields) > 0 {
				fresh := cached.Schema.CapturedAt.IsZero() || now.Sub(cached.Schema.CapturedAt) < osint.TTLCanaryDefault
				if fresh {
					matches := s.classifyCapturedForm(ctx, st, userID, compiled, cfg, &cached, opts.CanaryOnly, "", "", nil)
					logRun.Finish(nil, fmt.Sprintf("cache hit fields=%d", len(cached.Schema.Fields)))
					return FormInspectResult{
						UserSlug:       ws.UserSlug,
						CacheHit:       true,
						Capture:        cached,
						SmartMatches:   matches,
						CanaryPassed:   cached.Schema.CountryDropdownHasUsr,
						FormSchemaHash: cached.FormSchemaHash,
					}, nil
				}
			}
		}
	}

	capRes, err := form.CaptureForm(ctx, applyURL, form.CaptureOptions{
		JobID:      opts.JobID,
		HTTPClient: opts.HTTPClient,
		Browser:    opts.Browser,
		Now:        nowFn,
	})
	if err != nil {
		logRun.Finish(err, "")
		return FormInspectResult{}, fmt.Errorf("inspect form: %w", err)
	}

	// Lazily open plain-CDP browser when Layer-1 returned no fields and no gate blocked capture.
	if opts.Browser == nil && !opts.NoBrowser && len(capRes.Schema.Fields) == 0 &&
		capRes.Schema.Capturability == domain.CapturabilityBlockedSPA &&
		!capRes.HasAntiBotGate && !capRes.HasAuthGate && !capRes.HasEmailCodeGate {
		if eng, cErr := cdp.Open(ctx, cdp.Options{
			ChromiumPath: cfg.Browser.ChromiumPath,
			Headless:     cfg.Browser.Headless,
			MaxTabs:      cfg.Browser.MaxTabs,
		}); cErr == nil {
			defer func() {
				if closeErr := eng.Close(); closeErr != nil {
					s.emitWarning("form", ws.UserSlug, fmt.Sprintf("close browser: %v", closeErr))
				}
			}()
			if retryRes, rErr := form.CaptureForm(ctx, applyURL, form.CaptureOptions{
				JobID:      opts.JobID,
				HTTPClient: opts.HTTPClient,
				Browser:    eng,
				Now:        nowFn,
			}); rErr == nil {
				capRes = retryRes
			}
		}
	}

	matches := s.classifyCapturedForm(ctx, st, userID, compiled, cfg, &capRes, opts.CanaryOnly, "", "", nil)

	// Persist capture cache for reuse across apply and triage.
	if err := os.MkdirAll(filepath.Dir(cachePath), 0o700); err == nil {
		if raw, mErr := json.MarshalIndent(capRes, "", "  "); mErr == nil {
			if wErr := atomicWriteFile(cachePath, raw, 0o600); wErr != nil {
				s.emitWarning("form", ws.UserSlug, fmt.Sprintf("persist form cache failed: %v", wErr))
			}
		}
	}

	// Cache vendor template in Postgres when available.
	if fs, ok := st.(ports.FormStore); ok && userID > 0 && capRes.ATSVendor != "" && len(capRes.Schema.Fields) > 0 {
		tpl := ports.FormTemplate{
			VendorKey: "vendor:" + capRes.ATSVendor,
			TemplateJSON: map[string]any{
				"schema_hash":   capRes.FormSchemaHash,
				"field_count":   len(capRes.Schema.Fields),
				"capture_layer": string(capRes.Schema.CaptureLayer),
			},
			UpdatedAt: nowFn().UTC(),
		}
		if uErr := fs.UpsertFormTemplate(ctx, userID, tpl); uErr != nil {
			s.emitWarning("form", ws.UserSlug, fmt.Sprintf("persist form template failed: %v", uErr))
		}
	}

	logRun.Finish(nil, fmt.Sprintf("layer=%s fields=%d capturability=%s", capRes.Schema.CaptureLayer, len(capRes.Schema.Fields), capRes.Schema.Capturability))
	return FormInspectResult{
		UserSlug:       ws.UserSlug,
		CacheHit:       false,
		Capture:        capRes,
		SmartMatches:   matches,
		CanaryPassed:   capRes.Schema.CountryDropdownHasUsr,
		FormSchemaHash: capRes.FormSchemaHash,
	}, nil
}

func (s *Service) resetSearchRouterDisabled() {
	s.mu.Lock()
	cache := s.searchCache
	s.mu.Unlock()
	if cache != nil && cache.router != nil {
		cache.router.ResetDisabled()
	}
}

func (s *Service) buildSearchRouter(cfg config.Config) *search.Router {
	if s.disableWebSearch {
		return search.NewRouter(search.Options{})
	}
	offlineLocal := cfg.AI.Mode == domain.AIModeOfflineLocalOnly
	searx := strings.TrimSpace(cfg.Search.SearXNGURL)
	serper := strings.TrimSpace(s.getenv(cfg.Search.SerperAPIKeyEnv))
	tavily := strings.TrimSpace(s.getenv(cfg.Search.TavilyAPIKeyEnv))
	brave := strings.TrimSpace(s.getenv(cfg.Search.BraveAPIKeyEnv))
	cacheKey := fmt.Sprintf("off=%t|sx=%s|sp=%t|tv=%t|br=%t", offlineLocal, searx, serper != "", tavily != "", brave != "")

	s.mu.RLock()
	if s.searchCache != nil && s.searchCache.key == cacheKey && s.searchCache.router != nil {
		rt := s.searchCache.router
		s.mu.RUnlock()
		return rt
	}
	s.mu.RUnlock()

	var entries []search.ProviderEntry
	if searx != "" && (!offlineLocal || isLoopbackURL(searx)) {
		entries = append(entries, search.ProviderEntry{
			Provider: discoverweb.SearXNGClient{BaseURL: searx},
		})
	}
	if !offlineLocal {
		if serper != "" {
			entries = append(entries, search.ProviderEntry{
				Provider:   discoverweb.SerperClient{APIKey: serper},
				DailyLimit: 80,
			})
		}
		if tavily != "" {
			entries = append(entries, search.ProviderEntry{
				Provider:   discoverweb.TavilyClient{APIKey: tavily},
				DailyLimit: 30,
			})
		}
		if brave != "" {
			entries = append(entries, search.ProviderEntry{
				Provider:   discoverweb.BraveClient{APIKey: brave},
				DailyLimit: 60,
			})
		}
		entries = append(entries,
			search.ProviderEntry{Provider: search.JinaSearchClient{}, DailyLimit: 20},
			search.ProviderEntry{Provider: search.HNAlgoliaClient{}, DailyLimit: 100},
		)
	}
	rt := search.NewRouter(search.Options{AllowJinaReader: !offlineLocal}, entries...)
	s.mu.Lock()
	s.searchCache = &cachedSearchRouter{key: cacheKey, router: rt}
	s.mu.Unlock()
	return rt
}

func (s *Service) loadCachedBrief(ctx context.Context, st ports.Store, userID int64, stateDir, slug string) (domain.CompanyIntelBrief, bool) {
	if es, ok := st.(ports.EvaluationStore); ok && userID > 0 {
		if brief, found, err := es.GetCompanyBrief(ctx, userID, slug); err == nil && found {
			return brief, true
		}
	}
	p := filepath.Join(stateDir, "companies", slug+".json")
	raw, err := os.ReadFile(p)
	if err != nil {
		return domain.CompanyIntelBrief{}, false
	}
	var brief domain.CompanyIntelBrief
	if err := json.Unmarshal(raw, &brief); err != nil {
		return domain.CompanyIntelBrief{}, false
	}
	return brief, true
}

func (s *Service) saveCachedBrief(ctx context.Context, st ports.Store, userID int64, stateDir string, brief domain.CompanyIntelBrief) error {
	if es, ok := st.(ports.EvaluationStore); ok && userID > 0 {
		if err := es.UpsertCompanyBrief(ctx, userID, brief); err != nil {
			return fmt.Errorf("upsert company brief: %w", err)
		}
	}
	dir := filepath.Join(stateDir, "companies")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("mkdir companies state: %w", err)
	}
	raw, err := json.MarshalIndent(brief, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal company brief: %w", err)
	}
	return atomicWriteFile(filepath.Join(dir, brief.CompanySlug+".json"), raw, 0o600)
}

func atomicWriteFile(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return fmt.Errorf("create temp file: %w", err)
	}
	tmpName := tmp.Name()
	cleanup := func() {
		if rErr := os.Remove(tmpName); rErr != nil && !os.IsNotExist(rErr) {
			return
		}
	}
	if _, err := tmp.Write(data); err != nil {
		if cErr := tmp.Close(); cErr != nil {
			cleanup()
			return fmt.Errorf("write temp file: %w", err)
		}
		cleanup()
		return fmt.Errorf("write temp file: %w", err)
	}
	if err := tmp.Chmod(perm); err != nil {
		if cErr := tmp.Close(); cErr != nil {
			cleanup()
			return fmt.Errorf("chmod temp file: %w", err)
		}
		cleanup()
		return fmt.Errorf("chmod temp file: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		if cErr := tmp.Close(); cErr != nil {
			cleanup()
			return fmt.Errorf("sync temp file: %w", err)
		}
		cleanup()
		return fmt.Errorf("sync temp file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		cleanup()
		return fmt.Errorf("close temp file: %w", err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		cleanup()
		return fmt.Errorf("rename temp file: %w", err)
	}
	return nil
}

func (s *Service) classifyCapturedForm(
	ctx context.Context,
	st ports.Store,
	userID int64,
	compiled domain.CompiledKB,
	cfg config.Config,
	capRes *form.CaptureResult,
	canaryOnly bool,
	resumePDF string,
	coverPDF string,
	jobComp *domain.CompensationRange,
) []form.AnswerMatch {
	if canaryOnly {
		form.ClassifyAndSuggest(ctx, capRes, form.ClassifyOptions{
			KB:                domain.CompiledKB{Identity: compiled.Identity},
			ResidenceOverride: cfg.Filters.Location.ResidenceCountry,
		})
		return nil
	}
	var proud []domain.ProudProject
	var solved []domain.SolvedProblem
	if ps, ok := st.(ports.PortfolioStore); ok && userID > 0 {
		if list, lErr := ps.ListProudProjects(ctx, userID); lErr == nil && len(list) > 0 {
			proud = list
		}
		if list, lErr := ps.ListSolvedProblems(ctx, userID); lErr == nil && len(list) > 0 {
			solved = list
		}
	}
	return form.ClassifyAndSuggest(ctx, capRes, form.ClassifyOptions{
		KB:                compiled,
		ProudProjects:     proud,
		SolvedProblems:    solved,
		MemoryStore:       st,
		UserID:            userID,
		SalarySuggestion:  plan.RecommendCompensation(cfg.Compensation, cfg.Answers, jobComp, ""),
		HowDidYouHear:     plan.FormatHowDidYouHear(cfg.Answers.HowDidYouHear),
		EEOPolicy:         cfg.Answers.EEOPolicy,
		ResumePDFPath:     resumePDF,
		CoverLetterPath:   coverPDF,
		ResidenceOverride: firstNonEmptyStr(cfg.Filters.Location.ResidenceCountry, compiled.Identity.ResidenceCountry),
	})
}

func formCacheKey(jobID, applyURL string) string {
	if strings.TrimSpace(jobID) != "" {
		return slugifyCompany(jobID)
	}
	slug := slugifyCompany(applyURL)
	if len(slug) > 40 {
		slug = slug[:40]
	}
	sum := compute.HashBLAKE3Hex([]byte(strings.TrimSpace(applyURL)))
	return slug + "-" + sum[:12]
}

type routerProvider struct {
	r        *router.Router
	name     string
	local    bool
	trains   bool
	costTier string
}

func (p routerProvider) Name() string           { return p.name }
func (p routerProvider) IsLocal() bool          { return p.local }
func (p routerProvider) TrainsOnFreeTier() bool { return p.trains }
func (p routerProvider) CostTier() string {
	if p.costTier != "" {
		return p.costTier
	}
	return "routed"
}
func (p routerProvider) ListModels(_ context.Context) ([]provider.ModelInfo, error) {
	return nil, nil
}
func (p routerProvider) HealthCheck(_ context.Context) provider.HealthStatus {
	return provider.HealthStatus{Provider: p.name, OK: p.r != nil}
}
func (p routerProvider) Generate(ctx context.Context, req provider.GenerateRequest) (provider.GenerateResponse, error) {
	resp, err := p.r.Generate(ctx, req)
	if err != nil {
		return provider.GenerateResponse{}, fmt.Errorf("routed generate: %w", err)
	}
	return resp, nil
}

func selectCouncilProposers(provs []provider.Provider, specs []string) []provider.Provider {
	isReachable := func(p provider.Provider) bool {
		if !p.IsLocal() {
			return true
		}
		if ep, hasEP := p.(provider.EndpointProvider); hasEP && strings.TrimSpace(ep.BaseURL()) != "" {
			return router.CheckEndpointReachable(ep.BaseURL())
		}
		return true
	}
	var picked []provider.Provider
	seen := make(map[string]struct{})
	for _, spec := range specs {
		pname := strings.TrimSpace(spec)
		if left, right, ok := strings.Cut(pname, ":"); ok && left != "" && right != "" && !strings.Contains(left, "/") {
			pname = left
		}
		for _, p := range provs {
			if strings.EqualFold(p.Name(), pname) && isReachable(p) {
				if _, dup := seen[p.Name()]; !dup {
					seen[p.Name()] = struct{}{}
					picked = append(picked, p)
				}
			}
		}
	}
	if len(picked) >= 2 {
		return picked
	}
	for _, p := range provs {
		if _, dup := seen[p.Name()]; dup || !isReachable(p) {
			continue
		}
		seen[p.Name()] = struct{}{}
		picked = append(picked, p)
		if len(picked) >= 2 {
			break
		}
	}
	return picked
}

func selectCouncilJudge(provs []provider.Provider, spec string, fallback provider.Provider) provider.Provider {
	pname := ""
	if left, right, ok := strings.Cut(strings.TrimSpace(spec), ":"); ok && left != "" && right != "" && !strings.Contains(left, "/") {
		pname = left
	}
	if pname != "" {
		for _, p := range provs {
			if strings.EqualFold(p.Name(), pname) {
				return p
			}
		}
	}
	return fallback
}

func slugifyCompany(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(strings.TrimSpace(s)) {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9'):
			b.WriteRune(r)
		default:
			if b.Len() > 0 && b.String()[b.Len()-1] != '-' {
				b.WriteByte('-')
			}
		}
	}
	out := strings.Trim(b.String(), "-")
	if len(out) > 64 {
		out = out[:64]
	}
	if out == "" {
		return "unknown"
	}
	return out
}
