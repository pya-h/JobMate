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

	"github.com/pya-h/JobMate/internal/config"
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
	Router        *search.Router
	Now           func() time.Time
}

// FormInspectOptions controls layered form capture, canary check, and answer matching.
type FormInspectOptions struct {
	JobID        string
	ForceRefresh bool
	CanaryOnly   bool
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

// ResearchCompany builds and caches a per-fact-TTL CompanyIntelBrief via the
// local-first Search Router, go-trafilatura extraction, and BM25 pre-selection.
func (s *Service) ResearchCompany(ctx context.Context, userSlug, company string, opts ResearchOptions) (osint.ResearchResult, error) {
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	now := nowFn().UTC()

	ws, cfg, err := s.resolveUserAndConfig(userSlug)
	if err != nil {
		return osint.ResearchResult{}, err
	}
	if err := ws.EnsureDirs(); err != nil {
		return osint.ResearchResult{}, fmt.Errorf("ensure workspace dirs: %w", err)
	}
	slug := strings.TrimSpace(opts.CompanySlug)
	if slug == "" {
		slug = slugifyCompany(company)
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

	if !opts.ForceRefresh {
		if cached, ok := s.loadCachedBrief(ctx, st, userID, ws.StateDir, slug); ok && osint.IsBriefFresh(cached, now) {
			return osint.ResearchResult{
				Brief:    cached,
				FactTTLs: osint.ComputeFactTTLs(cached.ResearchedAt),
			}, nil
		}
	}

	sr := opts.Router
	if sr == nil {
		sr = s.buildSearchRouter(cfg)
	}
	res, err := osint.Research(ctx, sr, osint.ResearchRequest{
		CompanyName:   company,
		CompanySlug:   slug,
		ResidenceHint: cfg.Filters.Location.ResidenceCountry,
		AmbiguousElig: opts.AmbiguousElig,
		Now:           nowFn,
	})
	if err != nil {
		return osint.ResearchResult{}, fmt.Errorf("research company: %w", err)
	}

	if err := s.saveCachedBrief(ctx, st, userID, ws.StateDir, res.Brief); err != nil {
		s.emitWarning("research", ws.UserSlug, fmt.Sprintf("persist company brief failed: %v", err))
	}
	return res, nil
}

// InspectForm executes progressive form capture, gate detection, pre-apply
// country dropdown canary, and smart-answer matching with persistent caching.
func (s *Service) InspectForm(ctx context.Context, userSlug, applyURL string, opts FormInspectOptions) (FormInspectResult, error) {
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}

	ws, cfg, err := s.resolveUserAndConfig(userSlug)
	if err != nil {
		return FormInspectResult{}, err
	}
	if err := ws.EnsureDirs(); err != nil {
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

	cacheKey := slugifyCompany(applyURL)
	if opts.JobID != "" {
		cacheKey = slugifyCompany(opts.JobID)
	}
	cachePath := filepath.Join(ws.StateDir, "forms", cacheKey+".json")

	if !opts.ForceRefresh {
		if raw, rErr := os.ReadFile(cachePath); rErr == nil {
			var cached form.CaptureResult
			if uErr := json.Unmarshal(raw, &cached); uErr == nil && len(cached.Schema.Fields) > 0 {
				matches := form.ClassifyAndSuggest(ctx, &cached, form.ClassifyOptions{
					KB:                compiled,
					MemoryStore:       st,
					UserID:            userID,
					HowDidYouHear:     cfg.Answers.HowDidYouHear,
					EEOPolicy:         cfg.Answers.EEOPolicy,
					ResidenceOverride: cfg.Filters.Location.ResidenceCountry,
				})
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

	capRes, err := form.CaptureForm(ctx, applyURL, form.CaptureOptions{
		JobID:      opts.JobID,
		HTTPClient: opts.HTTPClient,
		Browser:    opts.Browser,
		Now:        nowFn,
	})
	if err != nil {
		return FormInspectResult{}, fmt.Errorf("inspect form: %w", err)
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

	var matches []form.AnswerMatch
	if !opts.CanaryOnly {
		matches = form.ClassifyAndSuggest(ctx, &capRes, form.ClassifyOptions{
			KB:                compiled,
			ProudProjects:     proud,
			SolvedProblems:    solved,
			MemoryStore:       st,
			UserID:            userID,
			HowDidYouHear:     cfg.Answers.HowDidYouHear,
			EEOPolicy:         cfg.Answers.EEOPolicy,
			ResidenceOverride: cfg.Filters.Location.ResidenceCountry,
		})
	} else {
		// Canary-only still runs ontology/dropdown check without matching free-text answers.
		form.ClassifyAndSuggest(ctx, &capRes, form.ClassifyOptions{
			KB:                domain.CompiledKB{Identity: compiled.Identity},
			ResidenceOverride: cfg.Filters.Location.ResidenceCountry,
		})
	}

	// Persist capture cache for Stage 6 reuse.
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

	return FormInspectResult{
		UserSlug:       ws.UserSlug,
		CacheHit:       false,
		Capture:        capRes,
		SmartMatches:   matches,
		CanaryPassed:   capRes.Schema.CountryDropdownHasUsr,
		FormSchemaHash: capRes.FormSchemaHash,
	}, nil
}

func (s *Service) buildSearchRouter(cfg config.Config) *search.Router {
	var entries []search.ProviderEntry
	if u := strings.TrimSpace(cfg.Search.SearXNGURL); u != "" {
		entries = append(entries, search.ProviderEntry{
			Provider: discoverweb.SearXNGClient{BaseURL: u},
		})
	}
	if key := strings.TrimSpace(s.getenv(cfg.Search.SerperAPIKeyEnv)); key != "" {
		entries = append(entries, search.ProviderEntry{
			Provider:   discoverweb.SerperClient{APIKey: key},
			DailyLimit: 80,
		})
	}
	if key := strings.TrimSpace(s.getenv(cfg.Search.TavilyAPIKeyEnv)); key != "" {
		entries = append(entries, search.ProviderEntry{
			Provider:   discoverweb.TavilyClient{APIKey: key},
			DailyLimit: 30,
		})
	}
	if key := strings.TrimSpace(s.getenv(cfg.Search.BraveAPIKeyEnv)); key != "" {
		entries = append(entries, search.ProviderEntry{
			Provider:   discoverweb.BraveClient{APIKey: key},
			DailyLimit: 60,
		})
	}
	entries = append(entries,
		search.ProviderEntry{Provider: search.JinaSearchClient{}, DailyLimit: 20},
		search.ProviderEntry{Provider: search.HNAlgoliaClient{}, DailyLimit: 100},
	)
	return search.NewRouter(search.Options{AllowJinaReader: true}, entries...)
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
