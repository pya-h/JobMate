package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pya-h/JobMate/internal/ai/provider"
	"github.com/pya-h/JobMate/internal/applog"
	"github.com/pya-h/JobMate/internal/compute"
	"github.com/pya-h/JobMate/internal/config"
	"github.com/pya-h/JobMate/internal/domain"
	"github.com/pya-h/JobMate/internal/ports"
	"github.com/pya-h/JobMate/internal/sources/adapters"
	"github.com/pya-h/JobMate/internal/sources/discoverweb"
	"github.com/pya-h/JobMate/internal/sources/packs"
	"github.com/pya-h/JobMate/internal/sources/registry"
	"github.com/pya-h/JobMate/internal/sources/snowball"
	"github.com/pya-h/JobMate/internal/workspace"
)

// discoverPersistTimeout bounds the save of partial results after a discovery
// run is canceled or times out.
const discoverPersistTimeout = 30 * time.Second

type SourceAddOptions struct {
	Name    string
	Adapter string
	Origin  string
}

type SourceTestResult struct {
	SourceID      string   `json:"source_id"`
	Adapter       string   `json:"adapter"`
	EndpointURL   string   `json:"endpoint_url"`
	StatusCode    int      `json:"status_code"`
	NotModified   bool     `json:"not_modified"`
	JobsFound     int      `json:"jobs_found"`
	SnowballFound int      `json:"snowball_found"`
	DriftDetected bool     `json:"drift_detected"`
	SampleTitles  []string `json:"sample_titles,omitempty"`
	Attribution   string   `json:"attribution,omitempty"`
	RobotsAllowed bool     `json:"robots_allowed"`
}

type PullPacksOptions struct {
	URL                     string
	FilePath                string
	ConfineFileToStatePacks bool
	HTTPClient              *http.Client
	Now                     func() time.Time
}

type PullPacksResult struct {
	PackID        string `json:"pack_id"`
	Version       string `json:"version"`
	Checksum      string `json:"checksum"`
	SourcesAdded  int    `json:"sources_added"`
	AITellsLoaded int    `json:"ai_tells_loaded"`
	LocalFile     string `json:"local_file,omitempty"`
}

type DiscoverWebOptions struct {
	Force         bool
	Queries       []string
	Search        discoverweb.SearchProvider
	HTTPClient    *registry.Client
	Runner        *adapters.Runner
	PruneOnly     bool
	MaxCandidates int
	Now           func() time.Time
}

type DiscoverOptions struct {
	SourceIDs  []string
	Limit      int
	MaxSources int
	NoSnowball bool
	NoRefresh  bool
	Force      bool
	HTTPClient *registry.Client
	Runner     *adapters.Runner
	Now        func() time.Time
}

type DiscoverResult struct {
	UserSlug         string              `json:"user_slug"`
	SourcesPolled    int                 `json:"sources_polled"`
	SourcesSkipped   int                 `json:"sources_skipped"`
	NotModifiedCount int                 `json:"not_modified_count"`
	SourcesPruned    int                 `json:"sources_pruned"`
	SnowballAdded    int                 `json:"snowball_added"`
	RawJobsFetched   int                 `json:"raw_jobs_fetched"`
	UniqueJobsSaved  int                 `json:"unique_jobs_saved"`
	DuplicatesMerged int                 `json:"duplicates_merged"`
	Errors           []string            `json:"errors,omitempty"`
	WebRefresh       *discoverweb.Report `json:"web_refresh,omitempty"`
	SampleJobs       []string            `json:"sample_jobs,omitempty"`
	AICalls          int                 `json:"ai_calls"`
}

// ListSources returns persisted sources, falling back to local state/sources.json
// when Postgres is not configured.
func (s *Service) ListSources(ctx context.Context, userSlug, statusFilter string) ([]ports.SourceRecord, error) {
	ws, cfg, err := s.resolveUserAndConfig(userSlug)
	if err != nil {
		return nil, err
	}
	sources, st, owned, userID, err := s.loadSources(ctx, ws, cfg)
	if err != nil {
		return nil, err
	}
	if owned && st != nil {
		defer st.Close()
	}
	if len(sources) == 0 {
		// Seed defaults on first view so users immediately inspect the catalog.
		seeds := registry.DefaultSeedSources()
		for _, sd := range seeds {
			sources = append(sources, sd.ToRecord())
		}
		if err := s.persistSources(ctx, ws, st, userID, sources); err != nil {
			return nil, err
		}
	}
	out := make([]ports.SourceRecord, 0, len(sources))
	for _, src := range sources {
		if statusFilter != "" && src.Status != statusFilter {
			continue
		}
		out = append(out, src)
	}
	return out, nil
}

// AddSource registers a new user source or upgrades an ATS URL into a Type-A feed.
func (s *Service) AddSource(ctx context.Context, userSlug, rawURL string, opts SourceAddOptions) (ports.SourceRecord, error) {
	ws, cfg, err := s.resolveUserAndConfig(userSlug)
	if err != nil {
		return ports.SourceRecord{}, err
	}
	rawURL = strings.TrimSpace(rawURL)
	if rawURL == "" {
		return ports.SourceRecord{}, domain.NewError(domain.ErrKindValidationFailed, "app.AddSource", "empty source url", nil)
	}
	var src registry.Source
	if sb, ok := snowball.ExtractSource(rawURL, "user"); ok {
		src = sb
		src.Origin = registry.OriginUser
		src.ID = "user:" + sb.Adapter + ":" + strings.TrimPrefix(sb.ID, "snowball:"+sb.Adapter+":")
		if opts.Adapter != "" {
			src.Adapter = strings.ToLower(strings.TrimSpace(opts.Adapter))
		}
		if opts.Name != "" {
			src.Name = opts.Name
		}
	} else {
		ad := strings.ToLower(strings.TrimSpace(opts.Adapter))
		if ad == "" {
			ad = adapters.InferAdapter(rawURL)
		}
		name := strings.TrimSpace(opts.Name)
		if name == "" {
			name = registry.HostOf(rawURL)
		}
		src = registry.Source{
			ID:               "user:" + ad + ":" + slugToken(rawURL),
			Name:             name,
			Origin:           firstNonEmptyStr(opts.Origin, registry.OriginUser),
			DiscoveredVia:    "user",
			Adapter:          ad,
			EndpointURL:      rawURL,
			RefreshIntervalS: registry.DefaultBaseIntervalS,
			HealthScore:      1.0,
			Status:           registry.StatusActive,
		}
	}

	st, owned, userID, err := s.openSourcesStore(ctx, ws, cfg)
	if err != nil {
		return ports.SourceRecord{}, err
	}
	if owned && st != nil {
		defer st.Close()
	}
	rec := src.ToRecord()
	err = s.withWorkspaceLock(ctx, st, userID, ws.UserSlug, func() error {
		sources, lErr := s.loadSourcesWithStore(ctx, ws, cfg, st, userID)
		if lErr != nil {
			return lErr
		}
		found := false
		normEP := strings.TrimRight(strings.ToLower(strings.TrimSpace(rec.EndpointURL)), "/")
		for i := range sources {
			curEP := strings.TrimRight(strings.ToLower(strings.TrimSpace(sources[i].EndpointURL)), "/")
			if sources[i].ID == rec.ID || (normEP != "" && curEP == normEP) {
				rec.ID = sources[i].ID
				sources[i] = rec
				found = true
				break
			}
		}
		if !found {
			sources = append(sources, rec)
		}
		return s.persistSources(ctx, ws, st, userID, sources)
	})
	if err != nil {
		return ports.SourceRecord{}, err
	}
	return rec, nil
}

// ResumeSource reactivates a paused or pruned source, resetting failure_count and
// last_polled_at so the next discovery pass polls it again.
func (s *Service) ResumeSource(ctx context.Context, userSlug, sourceID string) (ports.SourceRecord, error) {
	ws, cfg, err := s.resolveUserAndConfig(userSlug)
	if err != nil {
		return ports.SourceRecord{}, err
	}
	sourceID = strings.TrimSpace(sourceID)
	if sourceID == "" {
		return ports.SourceRecord{}, domain.NewError(domain.ErrKindValidationFailed, "app.ResumeSource", "source_id required", nil)
	}
	st, owned, userID, err := s.openSourcesStore(ctx, ws, cfg)
	if err != nil {
		return ports.SourceRecord{}, err
	}
	if owned && st != nil {
		defer st.Close()
	}
	var updated ports.SourceRecord
	err = s.withWorkspaceLock(ctx, st, userID, ws.UserSlug, func() error {
		sources, lErr := s.loadSourcesWithStore(ctx, ws, cfg, st, userID)
		if lErr != nil {
			return lErr
		}
		found := false
		for i := range sources {
			if sources[i].ID == sourceID {
				sources[i].Status = registry.StatusActive
				sources[i].FailureCount = 0
				sources[i].LastPolledAt = nil
				if sources[i].HealthScore < 0.7 {
					sources[i].HealthScore = 0.85
				}
				updated = sources[i]
				found = true
				break
			}
		}
		if !found {
			return domain.NewError(domain.ErrKindNotFound, "app.ResumeSource", "source not found: "+sourceID, domain.ErrNotFound)
		}
		return s.persistSources(ctx, ws, st, userID, sources)
	})
	if err != nil {
		return ports.SourceRecord{}, err
	}
	return updated, nil
}

// TestSource probes a single source ID or URL live without mutating health history.
func (s *Service) TestSource(ctx context.Context, userSlug, idOrURL string) (SourceTestResult, error) {
	ws, cfg, err := s.resolveUserAndConfig(userSlug)
	if err != nil {
		return SourceTestResult{}, err
	}
	sources, st, owned, _, err := s.loadSources(ctx, ws, cfg)
	if err != nil {
		return SourceTestResult{}, err
	}
	if owned && st != nil {
		defer st.Close()
	}
	var target registry.Source
	matched := false
	for _, rec := range sources {
		if rec.ID == idOrURL || rec.EndpointURL == idOrURL {
			target = registry.FromRecord(rec)
			matched = true
			break
		}
	}
	if !matched {
		if sb, ok := snowball.ExtractSource(idOrURL, "test"); ok {
			target = sb
		} else {
			target = registry.Source{
				ID:          "probe",
				Name:        registry.HostOf(idOrURL),
				Adapter:     adapters.InferAdapter(idOrURL),
				EndpointURL: idOrURL,
				Status:      registry.StatusActive,
			}
		}
	}

	httpc := registry.NewClient(registry.ClientOptions{
		RespectRobots: cfg.Sources.RespectRobots,
		MinInterval:   150 * time.Millisecond,
		JitterMax:     150 * time.Millisecond,
		Timeout:       20 * time.Second,
	})
	runner := adapters.NewRunner(adapters.RunnerOptions{
		LinkedInGuest: cfg.Sources.LinkedInGuest,
		AllowExec:     s.getenv("JOBMATE_ALLOW_EXEC_PLUGINS") == "1",
	})
	robotsOK := httpc.CheckRobots(ctx, target.EndpointURL)
	res, err := runner.Fetch(ctx, target, httpc)
	if err != nil {
		return SourceTestResult{
			SourceID:      target.ID,
			Adapter:       target.Adapter,
			EndpointURL:   target.EndpointURL,
			StatusCode:    res.StatusCode,
			RobotsAllowed: robotsOK,
		}, fmt.Errorf("test source %s: %w", target.ID, err)
	}
	snowballed := snowball.ExtractBatch(res.DiscoveredURLs, target.ID)
	samples := make([]string, 0, min(5, len(res.Jobs)))
	for i := 0; i < len(res.Jobs) && i < 5; i++ {
		samples = append(samples, fmt.Sprintf("%s @ %s", res.Jobs[i].Title, res.Jobs[i].Company))
	}
	return SourceTestResult{
		SourceID:      target.ID,
		Adapter:       target.Adapter,
		EndpointURL:   target.EndpointURL,
		StatusCode:    res.StatusCode,
		NotModified:   res.NotModified,
		JobsFound:     len(res.Jobs),
		SnowballFound: len(snowballed),
		DriftDetected: res.DriftDetected,
		SampleTitles:  samples,
		Attribution:   res.Attribution,
		RobotsAllowed: robotsOK,
	}, nil
}

// PullRegistryPacks fetches or reads a checksum-verified data-only pack,
// saves its payload locally, and registers expanded ATS sources.
func (s *Service) PullRegistryPacks(ctx context.Context, userSlug string, opts PullPacksOptions) (PullPacksResult, error) {
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	ws, cfg, err := s.resolveUserAndConfig(userSlug)
	if err != nil {
		return PullPacksResult{}, err
	}
	if err := ws.EnsureDirs(); err != nil {
		return PullPacksResult{}, fmt.Errorf("ensure workspace dirs: %w", err)
	}

	var loaded packs.LoadedPack
	switch {
	case opts.FilePath != "":
		filePath := opts.FilePath
		if opts.ConfineFileToStatePacks {
			confined, cErr := workspace.Confine(filepath.Join(ws.StateDir, "packs"), filePath)
			if cErr != nil {
				return PullPacksResult{}, domain.NewError(domain.ErrKindValidationFailed, "app.PullRegistryPacks", "pack file_path must stay inside state/packs", cErr)
			}
			filePath = confined
		}
		loaded, err = packs.LoadFromFile(filePath, nowFn())
	case opts.URL != "":
		loaded, err = packs.FetchFromURL(ctx, opts.HTTPClient, opts.URL, nowFn())
	case cfg.Discovery.RegistryPackURL != "":
		loaded, err = packs.FetchFromURL(ctx, opts.HTTPClient, cfg.Discovery.RegistryPackURL, nowFn())
	default:
		return PullPacksResult{}, domain.NewError(domain.ErrKindValidationFailed, "app.PullRegistryPacks", "no pack URL or file configured (pass --url or --file, or set discovery.registry_pack_url)", nil)
	}
	if err != nil {
		return PullPacksResult{}, fmt.Errorf("pull registry pack: %w", err)
	}

	localPath, err := packs.SaveLocalPayload(ws.StateDir, loaded)
	if err != nil {
		return PullPacksResult{}, fmt.Errorf("save registry pack payload: %w", err)
	}

	st, owned, userID, err := s.openSourcesStore(ctx, ws, cfg)
	if err != nil {
		return PullPacksResult{}, err
	}
	if owned && st != nil {
		defer st.Close()
	}

	aiTells := uniqueEvalStrings(loaded.Payload.AITellPatterns)
	added := 0
	err = s.withWorkspaceLock(ctx, st, userID, ws.UserSlug, func() error {
		sources, lErr := s.loadSourcesWithStore(ctx, ws, cfg, st, userID)
		if lErr != nil {
			return lErr
		}
		existing := make(map[string]struct{}, len(sources))
		for _, s := range sources {
			existing[s.ID] = struct{}{}
		}
		for _, src := range loaded.Sources {
			if _, ok := existing[src.ID]; ok {
				continue
			}
			sources = append(sources, src.ToRecord())
			existing[src.ID] = struct{}{}
			added++
		}
		if err := s.persistSources(ctx, ws, st, userID, sources); err != nil {
			return err
		}

		if st != nil {
			if ss, ok := st.(ports.SourceStore); ok {
				if err := ss.UpsertRegistryPack(ctx, userID, loaded.Record); err != nil {
					s.emitWarning("packs", ws.UserSlug, fmt.Sprintf("persist registry pack: %v", err))
				}
			}
			if hs, ok := st.(ports.HumanizerStore); ok {
				for _, tell := range aiTells {
					tell = strings.TrimSpace(tell)
					if tell == "" {
						continue
					}
					if uErr := hs.UpsertLearnedAITell(ctx, userID, ports.LearnedAITell{
						ID:          "pack:" + loaded.Record.PackID + ":" + slugToken(tell),
						Pattern:     tell,
						Kind:        "phrase",
						SourceModel: "registry_pack:" + loaded.Record.PackID,
						HitCount:    1,
						Active:      true,
					}); uErr != nil {
						s.emitWarning("packs", ws.UserSlug, fmt.Sprintf("persist pack AI tell: %v", uErr))
					}
				}
			}
		}
		return nil
	})
	if err != nil {
		return PullPacksResult{}, err
	}

	return PullPacksResult{
		PackID:        loaded.Record.PackID,
		Version:       loaded.Record.Version,
		Checksum:      loaded.Record.Checksum,
		SourcesAdded:  added,
		AITellsLoaded: len(aiTells),
		LocalFile:     localPath,
	}, nil
}

// DiscoverWebSources runs periodic search-driven discovery + dead-source pruning.
func (s *Service) DiscoverWebSources(ctx context.Context, userSlug string, opts DiscoverWebOptions) (discoverweb.Report, error) {
	ctx, logRun := s.startProcessLog(ctx, userSlug, "discover_web", "Web Source Discovery")
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	ws, cfg, err := s.resolveUserAndConfig(userSlug)
	if err != nil {
		logRun.Finish(err, "")
		return discoverweb.Report{}, err
	}
	st, owned, userID, err := s.openSourcesStore(ctx, ws, cfg)
	if err != nil {
		logRun.Finish(err, "")
		return discoverweb.Report{}, err
	}
	if owned && st != nil {
		defer st.Close()
	}

	var report discoverweb.Report
	err = s.withWorkspaceLock(ctx, st, userID, ws.UserSlug, func() error {
		sourcesRecs, lErr := s.loadSourcesWithStore(ctx, ws, cfg, st, userID)
		if lErr != nil {
			return lErr
		}
		logRun.Info("start", fmt.Sprintf("loaded %d existing sources", len(sourcesRecs)), map[string]any{"prune_only": opts.PruneOnly, "force": opts.Force})
		var wErr error
		report, _, wErr = s.discoverWebSourcesUnlocked(ctx, ws, cfg, st, userID, sourcesRecs, opts, nowFn)
		return wErr
	})
	for _, e := range report.Errors {
		logRun.Warn("search", e, nil)
	}
	logRun.Info("summary", fmt.Sprintf("candidates=%d promoted=%d rejected=%d pruned=%d", report.CandidatesFound, len(report.Promoted), len(report.Rejected), len(report.Pruned)), map[string]any{
		"search_provider": report.SearchProvider,
		"promoted":        report.Promoted,
		"pruned":          report.Pruned,
	})
	logRun.Finish(err, fmt.Sprintf("promoted=%d rejected=%d pruned=%d", len(report.Promoted), len(report.Rejected), len(report.Pruned)))
	return report, err
}

func (s *Service) discoverWebSourcesUnlocked(
	ctx context.Context,
	ws workspace.Paths,
	cfg config.Config,
	st ports.Store,
	userID int64,
	sourcesRecs []ports.SourceRecord,
	opts DiscoverWebOptions,
	nowFn func() time.Time,
) (discoverweb.Report, []ports.SourceRecord, error) {
	existing := make([]registry.Source, 0, len(sourcesRecs))
	for _, r := range sourcesRecs {
		existing = append(existing, registry.FromRecord(r))
	}

	searchProv := opts.Search
	if searchProv == nil {
		searchProv = s.resolveSearchProvider(cfg)
	}
	if searchProv == nil && !opts.PruneOnly && cfg.AI.Mode != domain.AIModeOfflineLocalOnly && !s.disableAIProviders && !s.disableWebSearch {
		// Fall back to keyless search backends (Jina Search / HN Algolia) on explicit web-source refresh.
		searchProv = s.buildSearchRouter(cfg)
	}
	httpc := opts.HTTPClient
	if httpc == nil {
		httpc = registry.NewClient(registry.ClientOptions{
			RespectRobots: cfg.Sources.RespectRobots,
			MinInterval:   200 * time.Millisecond,
			JitterMax:     300 * time.Millisecond,
			Timeout:       20 * time.Second,
		})
	}
	runner := opts.Runner
	if runner == nil {
		runner = adapters.NewRunner(adapters.RunnerOptions{
			LinkedInGuest: cfg.Sources.LinkedInGuest,
			AllowExec:     s.getenv("JOBMATE_ALLOW_EXEC_PLUGINS") == "1",
			Now:           nowFn,
		})
	}
	queries := opts.Queries
	if len(queries) == 0 {
		queries = discoverweb.DefaultQueries(cfg.Filters.PrimaryTitles)
	}

	var expandFn func(context.Context, []string) ([]string, error)
	if rt := s.buildRouter(ctx, ws, cfg, st, userID); rt != nil {
		expandFn = func(ectx context.Context, base []string) ([]string, error) {
			resp, gErr := rt.Generate(ectx, provider.GenerateRequest{
				Tier:      domain.TierNano,
				System:    `Suggest 2 extra web search queries for finding public ATS job boards (Greenhouse, Ashby, Lever, Workable, RSS). Return ONLY a JSON array of strings.`,
				Prompt:    strings.Join(base, "\n"),
				MaxTokens: 160,
			})
			if gErr != nil {
				return nil, fmt.Errorf("expand web discovery queries: %w", gErr)
			}
			extra, dErr := provider.DecodeStructuredJSON[[]string](resp.Text)
			if dErr != nil {
				return nil, fmt.Errorf("decode expanded queries: %w", dErr)
			}
			return extra, nil
		}
	}

	logRun := applog.FromContext(ctx)
	s.emitEvent(Event{
		Kind:      EventProgress,
		Stage:     "discover_web",
		Message:   fmt.Sprintf("starting web source discovery (%d queries)", len(queries)),
		UserSlug:  ws.UserSlug,
		Timestamp: time.Now().UTC(),
		Data:      map[string]any{"phase": "start", "operation": "discover_web", "current": 0, "total": len(queries)},
	})
	report, promoted, updated, err := discoverweb.Run(ctx, discoverweb.Options{
		Search:        searchProv,
		HTTPClient:    httpc,
		Runner:        runner,
		Queries:       queries,
		Existing:      existing,
		DeadThreshold: cfg.Discovery.DeadSourceFailureThreshold,
		MaxCandidates: opts.MaxCandidates,
		QueryExpandFn: expandFn,
		OnProgress: func(phase, msg string, current, total int) {
			logRun.Info("discover_web_"+phase, msg, map[string]any{"current": current, "total": total})
			s.emitEvent(Event{
				Kind:      EventProgress,
				Stage:     "discover_web",
				Message:   msg,
				UserSlug:  ws.UserSlug,
				Timestamp: time.Now().UTC(),
				Data: map[string]any{
					"phase":     phase,
					"operation": "discover_web",
					"current":   current,
					"total":     total,
				},
			})
		},
		Now:               nowFn,
		PruneExistingOnly: opts.PruneOnly,
	})
	if err != nil {
		return report, sourcesRecs, fmt.Errorf("discover web sources: %w", err)
	}

	byID := make(map[string]ports.SourceRecord, len(sourcesRecs)+len(promoted))
	for _, r := range sourcesRecs {
		byID[r.ID] = r
	}
	for _, u := range updated {
		byID[u.ID] = u.ToRecord()
	}
	for _, p := range promoted {
		byID[p.ID] = p.ToRecord()
	}
	merged := make([]ports.SourceRecord, 0, len(byID))
	for _, r := range byID {
		merged = append(merged, r)
	}
	if err := s.persistSources(ctx, ws, st, userID, merged); err != nil {
		return report, merged, err
	}
	if mErr := s.saveWebRefreshMarker(ws, nowFn().UTC()); mErr != nil {
		s.emitWarning("discover_web", ws.UserSlug, fmt.Sprintf("save refresh marker: %v", mErr))
	}
	return report, merged, nil
}

// DiscoverJobs polls active due sources (zero LLM tokens unless drift repair runs),
// snowballs Type-B ATS slugs, deduplicates via 64-bit SimHash + 4-band LSH, and
// persists updates.
func (s *Service) DiscoverJobs(ctx context.Context, userSlug string, opts DiscoverOptions) (DiscoverResult, error) {
	ctx, logRun := s.startProcessLog(ctx, userSlug, "discover", "Job Discovery")
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	now := nowFn().UTC()

	ws, cfg, err := s.resolveUserAndConfig(userSlug)
	if err != nil {
		logRun.Finish(err, "")
		return DiscoverResult{}, err
	}
	if err := ws.EnsureDirs(); err != nil {
		logRun.Finish(err, "")
		return DiscoverResult{}, fmt.Errorf("ensure workspace dirs: %w", err)
	}

	res := DiscoverResult{UserSlug: ws.UserSlug}

	st, owned, userID, err := s.openSourcesStore(ctx, ws, cfg)
	if err != nil {
		logRun.Finish(err, "")
		return res, err
	}
	if owned && st != nil {
		defer st.Close()
	}

	var aiCalls atomic.Int64
	run := func() error {
		sourcesRecs, lErr := s.loadSourcesWithStore(ctx, ws, cfg, st, userID)
		if lErr != nil {
			return lErr
		}
		// Optional periodic AI/search web refresh before polling when interval elapsed.
		if !opts.NoRefresh && cfg.Discovery.WebSourceRefreshIntervalHours > 0 && s.resolveSearchProvider(cfg) != nil {
			if s.webRefreshDue(ws, now, time.Duration(cfg.Discovery.WebSourceRefreshIntervalHours)*time.Hour) {
				logRun.Info("web_refresh", "running periodic web source refresh", nil)
				s.emitEvent(Event{
					Kind:      EventProgress,
					Stage:     "discover",
					Message:   "Refreshing job sources from web search before polling...",
					UserSlug:  ws.UserSlug,
					Timestamp: time.Now().UTC(),
					Data:      map[string]any{"phase": "web_refresh"},
				})
				if wr, refreshed, wErr := s.discoverWebSourcesUnlocked(ctx, ws, cfg, st, userID, sourcesRecs, DiscoverWebOptions{Now: nowFn}, nowFn); wErr == nil {
					res.WebRefresh = &wr
					sourcesRecs = refreshed
					logRun.Info("web_refresh", fmt.Sprintf("promoted=%d rejected=%d pruned=%d", len(wr.Promoted), len(wr.Rejected), len(wr.Pruned)), nil)
				} else {
					logRun.Warn("web_refresh", "periodic web source refresh failed", map[string]any{"error": wErr.Error()})
				}
			}
		}

		if len(sourcesRecs) == 0 {
			for _, sd := range registry.DefaultSeedSources() {
				sourcesRecs = append(sourcesRecs, sd.ToRecord())
			}
		}

		httpc := opts.HTTPClient
		if httpc == nil {
			httpc = registry.NewClient(registry.ClientOptions{
				RespectRobots: cfg.Sources.RespectRobots,
				MinInterval:   200 * time.Millisecond,
				JitterMax:     350 * time.Millisecond,
				Timeout:       25 * time.Second,
			})
		}

		var repairFn adapters.SelectorRepairFunc
		if rt := s.buildRouter(ctx, ws, cfg, st, userID); rt != nil {
			repairFn = func(rctx context.Context, src registry.Source, skeleton string) (registry.SelectorCache, bool, error) {
				resp, gErr := rt.Generate(rctx, provider.GenerateRequest{
					Task:      "selector_repair",
					Tier:      domain.TierStandard,
					System:    `Return ONLY compact JSON matching {"card_selector":"...","title_selector":"...","link_selector":"...","company_selector":"...","location_selector":"..."} for the job listing cards in this HTML skeleton.`,
					Prompt:    fmt.Sprintf("URL: %s\n\n%s", src.EndpointURL, skeleton),
					MaxTokens: 220,
				})
				if gErr != nil {
					return registry.SelectorCache{}, false, fmt.Errorf("selector repair generate: %w", gErr)
				}
				aiCalls.Add(1)
				parsed, dErr := provider.DecodeStructuredJSON[registry.SelectorCache](resp.Text)
				if dErr != nil {
					return registry.SelectorCache{}, false, fmt.Errorf("decode selector repair json: %w", dErr)
				}
				if parsed.CardSelector == "" {
					return registry.SelectorCache{}, false, nil
				}
				return parsed, true, nil
			}
		}

		runner := opts.Runner
		if runner == nil {
			runner = adapters.NewRunner(adapters.RunnerOptions{
				LinkedInGuest: cfg.Sources.LinkedInGuest,
				AllowExec:     s.getenv("JOBMATE_ALLOW_EXEC_PLUGINS") == "1",
				RepairFn:      repairFn,
				Now:           nowFn,
			})
		}

		filterSet := make(map[string]struct{}, len(opts.SourceIDs))
		for _, id := range opts.SourceIDs {
			filterSet[strings.TrimSpace(id)] = struct{}{}
		}
		byID := make(map[string]registry.Source, len(sourcesRecs))
		ordered := make([]registry.Source, 0, len(sourcesRecs))
		for _, r := range sourcesRecs {
			src := registry.FromRecord(r)
			byID[src.ID] = src
			ordered = append(ordered, src)
		}

		var fetched []domain.NormalizedJob
		snowballed := make([]registry.Source, 0)
		deadThreshold := cfg.Discovery.DeadSourceFailureThreshold
		if deadThreshold <= 0 {
			deadThreshold = 5
		}

		// Select eligible sources first so bounded parallel polling preserves deterministic ordering.
		dueSources := make([]registry.Source, 0, len(ordered))
		for _, src := range ordered {
			if len(filterSet) > 0 {
				if _, ok := filterSet[src.ID]; !ok {
					continue
				}
			}
			if opts.MaxSources > 0 && len(dueSources) >= opts.MaxSources {
				break
			}
			if len(filterSet) == 0 && !opts.Force && !src.IsDue(now) {
				res.SourcesSkipped++
				continue
			}
			if opts.Force && src.Status != registry.StatusActive {
				res.SourcesSkipped++
				continue
			}
			dueSources = append(dueSources, src)
		}

		logRun.Info("plan", fmt.Sprintf("polling %d due sources (%d skipped, force=%t)", len(dueSources), res.SourcesSkipped, opts.Force), map[string]any{
			"due":     len(dueSources),
			"skipped": res.SourcesSkipped,
			"force":   opts.Force,
		})
		startMsg := fmt.Sprintf("starting discovery across %d sources (%d skipped)", len(dueSources), res.SourcesSkipped)
		if len(dueSources) == 0 {
			startMsg = fmt.Sprintf("0 sources due (%d skipped — enable Force Poll All to re-poll now)", res.SourcesSkipped)
		}
		s.emitEvent(Event{
			Kind:      EventProgress,
			Stage:     "discover",
			Message:   startMsg,
			UserSlug:  ws.UserSlug,
			Timestamp: time.Now().UTC(),
			Data: map[string]any{
				"phase":   "start",
				"current": 0,
				"total":   len(dueSources),
				"skipped": res.SourcesSkipped,
			},
		})

		type pollJobResult struct {
			src registry.Source
			fr  adapters.FetchResult
			err error
		}
		pollResults := make([]pollJobResult, len(dueSources))
		var completed atomic.Int64
		var errCount atomic.Int64
		var fetchedSoFar atomic.Int64
		totalDue := len(dueSources)
		reportPoll := func(sSrc registry.Source, fr adapters.FetchResult, fErr error) {
			done := int(completed.Add(1))
			if fErr != nil {
				errCount.Add(1)
				logRun.Warn("poll", fmt.Sprintf("%s failed: %v", sSrc.ID, fErr), map[string]any{"source_id": sSrc.ID, "adapter": sSrc.Adapter, "current": done, "total": totalDue})
			} else if fr.NotModified {
				logRun.Info("poll", fmt.Sprintf("%s not modified (304)", sSrc.ID), map[string]any{"source_id": sSrc.ID, "current": done, "total": totalDue})
			} else {
				fetchedSoFar.Add(int64(len(fr.Jobs)))
				logRun.Info("poll", fmt.Sprintf("%s fetched %d jobs", sSrc.ID, len(fr.Jobs)), map[string]any{"source_id": sSrc.ID, "adapter": sSrc.Adapter, "jobs": len(fr.Jobs), "current": done, "total": totalDue})
			}
			msg := fmt.Sprintf("[%d/%d] %s: %d jobs", done, totalDue, sSrc.ID, len(fr.Jobs))
			if fErr != nil {
				msg = fmt.Sprintf("[%d/%d] %s: error (%v)", done, totalDue, sSrc.ID, fErr)
			} else if fr.NotModified {
				msg = fmt.Sprintf("[%d/%d] %s: not modified", done, totalDue, sSrc.ID)
			}
			s.emitEvent(Event{
				Kind:      EventProgress,
				Stage:     "discover",
				Message:   msg,
				UserSlug:  ws.UserSlug,
				Timestamp: time.Now().UTC(),
				Data: map[string]any{
					"phase":        "poll",
					"current":      done,
					"total":        totalDue,
					"source_id":    sSrc.ID,
					"jobs_fetched": int(fetchedSoFar.Load()),
					"errors":       int(errCount.Load()),
				},
			})
		}

		const maxConcurrentSourcePolls = 6
		if opts.Limit > 0 || len(dueSources) <= 1 {
			cumFetched := 0
			for i, src := range dueSources {
				if ctx.Err() != nil {
					pollResults = pollResults[:i]
					break
				}
				fr, fErr := runner.Fetch(ctx, src, httpc)
				pollResults[i] = pollJobResult{src: src, fr: fr, err: fErr}
				reportPoll(src, fr, fErr)
				if fErr == nil {
					cumFetched += len(fr.Jobs)
				}
				if opts.Limit > 0 && cumFetched >= opts.Limit {
					pollResults = pollResults[:i+1]
					break
				}
			}
		} else {
			sem := make(chan struct{}, min(maxConcurrentSourcePolls, len(dueSources)))
			var wg sync.WaitGroup
			for i, src := range dueSources {
				if ctx.Err() != nil {
					pollResults[i] = pollJobResult{src: src, err: ctx.Err()}
					continue
				}
				wg.Add(1)
				go func(idx int, sSrc registry.Source) {
					defer wg.Done()
					select {
					case sem <- struct{}{}:
						defer func() { <-sem }()
					case <-ctx.Done():
						pollResults[idx] = pollJobResult{src: sSrc, err: ctx.Err()}
						return
					}
					fr, fErr := runner.Fetch(ctx, sSrc, httpc)
					pollResults[idx] = pollJobResult{src: sSrc, fr: fr, err: fErr}
					if fErr == nil || ctx.Err() == nil {
						reportPoll(sSrc, fr, fErr)
					}
				}(i, src)
			}
			wg.Wait()
		}

		canceled := ctx.Err() != nil
		for _, pr := range pollResults {
			src := pr.src
			fr := pr.fr
			fErr := pr.err
			// Polls cut short by cancel or timeout say nothing about source health,
			// so they leave failure counts, backoff, and last-polled time untouched.
			if fErr != nil && canceled && (errors.Is(fErr, context.Canceled) || errors.Is(fErr, context.DeadlineExceeded)) {
				res.SourcesSkipped++
				continue
			}
			res.SourcesPolled++
			if fr.SelectorCache != nil {
				src.Selectors = *fr.SelectorCache
			}
			if fErr != nil {
				if registry.ApplyPollOutcome(&src, registry.PollOutcome{
					NotModified:  fr.NotModified,
					ETag:         fr.ETag,
					LastModified: fr.LastModified,
					Err:          fErr,
				}, now, deadThreshold) {
					res.SourcesPruned++
				}
				byID[src.ID] = src
				res.Errors = append(res.Errors, fmt.Sprintf("%s: %v", src.ID, fErr))
				continue
			}
			if fr.NotModified {
				registry.ApplyPollOutcome(&src, registry.PollOutcome{
					NotModified:  true,
					ETag:         fr.ETag,
					LastModified: fr.LastModified,
				}, now, deadThreshold)
				byID[src.ID] = src
				res.NotModifiedCount++
				continue
			}

			fetched = append(fetched, fr.Jobs...)
			res.RawJobsFetched += len(fr.Jobs)

			if cfg.Sources.Snowball && !opts.NoSnowball {
				for _, sb := range snowball.ExtractBatch(fr.DiscoveredURLs, src.ID) {
					if _, exists := byID[sb.ID]; !exists {
						byID[sb.ID] = sb
						snowballed = append(snowballed, sb)
					}
				}
			}

			registry.ApplyPollOutcome(&src, registry.PollOutcome{
				NewJobs:      len(fr.Jobs),
				TotalJobs:    len(fr.Jobs),
				ETag:         fr.ETag,
				LastModified: fr.LastModified,
			}, now, deadThreshold)
			byID[src.ID] = src

			if opts.Limit > 0 && len(fetched) >= opts.Limit {
				fetched = fetched[:opts.Limit]
				res.RawJobsFetched = len(fetched)
				break
			}
		}
		res.SnowballAdded = len(snowballed)
		res.AICalls = int(aiCalls.Load())

		// Persist whatever was fetched even after a cancel so finished polls are not lost.
		persistCtx := ctx
		if canceled {
			var cancelPersist context.CancelFunc
			persistCtx, cancelPersist = context.WithTimeout(context.WithoutCancel(ctx), discoverPersistTimeout)
			defer cancelPersist()
		}
		saved, dups, _, samples := s.dedupAndPersistJobs(persistCtx, ws, st, userID, fetched, now)
		res.UniqueJobsSaved = saved
		res.DuplicatesMerged = dups
		res.SampleJobs = samples

		logRun.Info("persist", fmt.Sprintf("saved=%d duplicates=%d snowball=%d pruned=%d", saved, dups, res.SnowballAdded, res.SourcesPruned), map[string]any{
			"fetched":   res.RawJobsFetched,
			"saved":     saved,
			"dups":      dups,
			"snowball":  res.SnowballAdded,
			"pruned":    res.SourcesPruned,
			"ai_calls":  res.AICalls,
			"err_count": len(res.Errors),
		})

		updatedRecs := make([]ports.SourceRecord, 0, len(byID))
		for _, src := range byID {
			updatedRecs = append(updatedRecs, src.ToRecord())
		}
		if err := s.persistSources(persistCtx, ws, st, userID, updatedRecs); err != nil {
			return err
		}
		if canceled {
			return fmt.Errorf("discovery stopped after %d of %d sources (%d jobs saved): %w", res.SourcesPolled, totalDue, saved, ctx.Err())
		}
		return nil
	}

	if err := s.withWorkspaceLock(ctx, st, userID, ws.UserSlug, run); err != nil {
		logRun.Finish(err, "")
		return res, err
	}

	doneMsg := fmt.Sprintf("polled=%d fetched=%d unique=%d dedup=%d snowball=%d pruned=%d", res.SourcesPolled, res.RawJobsFetched, res.UniqueJobsSaved, res.DuplicatesMerged, res.SnowballAdded, res.SourcesPruned)
	if res.SourcesPolled == 0 && res.SourcesSkipped > 0 {
		doneMsg = fmt.Sprintf("0 sources due (%d skipped — enable Force Poll All to re-poll now)", res.SourcesSkipped)
	}
	applog.FromContext(ctx).Info("discover_done", doneMsg, nil)
	s.emitEvent(Event{
		Kind:      EventProgress,
		Stage:     "discover",
		Message:   doneMsg,
		UserSlug:  ws.UserSlug,
		Timestamp: now,
		Data: map[string]any{
			"phase":             "done",
			"operation":         "discover",
			"current":           res.SourcesPolled,
			"total":             res.SourcesPolled,
			"sources_polled":    res.SourcesPolled,
			"sources_skipped":   res.SourcesSkipped,
			"not_modified":      res.NotModifiedCount,
			"jobs_fetched":      res.RawJobsFetched,
			"unique_saved":      res.UniqueJobsSaved,
			"duplicates_merged": res.DuplicatesMerged,
			"snowball_added":    res.SnowballAdded,
			"sources_pruned":    res.SourcesPruned,
			"errors_count":      len(res.Errors),
			"sample_jobs":       res.SampleJobs,
		},
	})
	logRun.Finish(nil, fmt.Sprintf("polled=%d fetched=%d saved=%d dups=%d errors=%d", res.SourcesPolled, res.RawJobsFetched, res.UniqueJobsSaved, res.DuplicatesMerged, len(res.Errors)))
	return res, nil
}

func (s *Service) dedupAndPersistJobs(ctx context.Context, ws workspace.Paths, st ports.Store, userID int64, fetched []domain.NormalizedJob, now time.Time) (saved, dups, netNew int, samples []string) {
	var (
		srcStore ports.SourceStore
		jobStore ports.JobApplicationStore
	)
	if st != nil {
		if ss, ok := st.(ports.SourceStore); ok {
			srcStore = ss
		}
		if js, ok := st.(ports.JobApplicationStore); ok {
			jobStore = js
		}
	}

	canonical := make([]domain.NormalizedJob, 0, len(fetched))
	var localBandIndex [4]map[uint16][]int
	for i := 0; i < 4; i++ {
		localBandIndex[i] = make(map[uint16][]int)
	}
	byID := make(map[string]int, len(fetched))

	// In offline mode (no Postgres), seed the in-memory index from existing
	// jobs.json so repeated `discover` runs merge incrementally instead of
	// overwriting earlier harvests.
	if jobStore == nil {
		if raw, err := os.ReadFile(filepath.Join(ws.StateDir, "jobs.json")); err == nil {
			var existing []domain.NormalizedJob
			if json.Unmarshal(raw, &existing) == nil {
				for _, ej := range existing {
					if ej.SimHash64 == 0 && ej.RawDescription != "" {
						ej.SimHash64 = compute.SimHash64(ej.RawDescription)
					}
					idx := len(canonical)
					canonical = append(canonical, ej)
					byID[ej.CanonicalID] = idx
					if ej.SimHash64 != 0 {
						eb := compute.SimHashBands(ej.SimHash64)
						for b := 0; b < 4; b++ {
							localBandIndex[b][eb[b]] = append(localBandIndex[b][eb[b]], idx)
						}
					}
				}
			}
		}
	}

	for _, job := range fetched {
		if job.SimHash64 == 0 && job.RawDescription != "" {
			job.SimHash64 = compute.SimHash64(job.RawDescription)
		}
		bands := compute.SimHashBands(job.SimHash64)
		merged := false

		// 1. Check in-batch exact canonical ID.
		if idx, ok := byID[job.CanonicalID]; ok {
			canonical[idx] = compute.MergeJobs(canonical[idx], job, now)
			dups++
			merged = true
		}

		// 2. Check in-batch SimHash LSH bands.
		if !merged && job.SimHash64 != 0 {
			seen := make(map[int]struct{})
			for b := 0; b < 4 && !merged; b++ {
				for _, idx := range localBandIndex[b][bands[b]] {
					if _, ok := seen[idx]; ok {
						continue
					}
					seen[idx] = struct{}{}
					if compute.IsNearDuplicate(canonical[idx], job, compute.DefaultSimHashThreshold) {
						canonical[idx] = compute.MergeJobs(canonical[idx], job, now)
						dups++
						merged = true
						break
					}
				}
			}
		}

		// 3. Check persisted Postgres exact CanonicalID first (covers SimHash64 == 0).
		dbMerged := false
		if !merged && jobStore != nil && job.CanonicalID != "" {
			if existing, found, gErr := jobStore.GetJob(ctx, userID, job.CanonicalID); gErr == nil && found {
				job = compute.MergeJobs(existing, job, now)
				dups++
				dbMerged = true
			}
		}

		// 4. Check persisted Postgres LSH bands when available.
		if !merged && !dbMerged && srcStore != nil && job.SimHash64 != 0 {
			if cands, err := srcStore.ListJobsBySimHashBands(ctx, userID, bands, compute.NormalizeCompanySlug(job.CompanySlug)); err == nil {
				for _, existing := range cands {
					if compute.IsNearDuplicate(existing, job, compute.DefaultSimHashThreshold) {
						job = compute.MergeJobs(existing, job, now)
						dups++
						dbMerged = true
						break
					}
				}
			}
		}

		if !merged {
			if !dbMerged {
				netNew++
			}
			idx := len(canonical)
			canonical = append(canonical, job)
			byID[job.CanonicalID] = idx
			if job.SimHash64 != 0 {
				// Recompute bands after MergeJobs because DB merge may have
				// preserved an existing SimHash64 value.
				finalBands := compute.SimHashBands(job.SimHash64)
				for b := 0; b < 4; b++ {
					localBandIndex[b][finalBands[b]] = append(localBandIndex[b][finalBands[b]], idx)
				}
			}
		}
	}

	if jobStore != nil {
		for _, job := range canonical {
			if err := jobStore.UpsertJob(ctx, userID, job); err != nil {
				s.emitWarning("discover", ws.UserSlug, fmt.Sprintf("upsert job %s: %v", job.CanonicalID, err))
				continue
			}
			saved++
		}
	} else {
		// Persist snapshot atomically locally when Postgres is unconfigured.
		path := filepath.Join(ws.StateDir, "jobs.json")
		if err := os.MkdirAll(ws.StateDir, 0o700); err != nil {
			s.emitWarning("discover", ws.UserSlug, fmt.Sprintf("mkdir state dir: %v", err))
		} else if b, err := json.MarshalIndent(canonical, "", "  "); err != nil {
			s.emitWarning("discover", ws.UserSlug, fmt.Sprintf("marshal jobs.json: %v", err))
		} else if wErr := atomicWriteFile(path, b, 0o600); wErr != nil {
			s.emitWarning("discover", ws.UserSlug, fmt.Sprintf("write jobs.json: %v", wErr))
		} else {
			saved = netNew
		}
	}

	for i := 0; i < len(canonical) && i < 5; i++ {
		samples = append(samples, fmt.Sprintf("%s @ %s", canonical[i].Title, canonical[i].Company))
	}
	return saved, dups, netNew, samples
}

func (s *Service) mergeDiscoveredSources(ctx context.Context, ws workspace.Paths, cfg config.Config, st ports.Store, userID int64, discovered []registry.Source) int {
	if len(discovered) == 0 {
		return 0
	}
	var recs []ports.SourceRecord
	if st != nil && userID > 0 {
		if ss, ok := st.(ports.SourceStore); ok {
			if loaded, err := ss.ListSources(ctx, userID, ""); err == nil {
				recs = loaded
			}
		}
	}
	if len(recs) == 0 {
		if raw, err := os.ReadFile(filepath.Join(ws.StateDir, "sources.json")); err == nil {
			if err := json.Unmarshal(raw, &recs); err != nil {
				s.emitWarning("snowball", ws.UserSlug, fmt.Sprintf("decode sources.json: %v", err))
			}
		}
	}
	recs = mergeConfigCustomSources(recs, cfg)
	existing := make(map[string]struct{}, len(recs))
	for _, r := range recs {
		existing[r.ID] = struct{}{}
	}
	added := 0
	for _, d := range discovered {
		if _, ok := existing[d.ID]; ok {
			continue
		}
		existing[d.ID] = struct{}{}
		recs = append(recs, d.ToRecord())
		added++
	}
	if added == 0 {
		return 0
	}
	if err := s.persistSources(ctx, ws, st, userID, recs); err != nil {
		s.emitWarning("snowball", ws.UserSlug, fmt.Sprintf("persist snowballed sources: %v", err))
		return 0
	}
	return added
}

func mergeConfigCustomSources(recs []ports.SourceRecord, cfg config.Config) []ports.SourceRecord {
	desired := make(map[string]ports.SourceRecord, len(cfg.Sources.Custom))
	orderedIDs := make([]string, 0, len(cfg.Sources.Custom))
	for _, c := range cfg.Sources.Custom {
		rawURL := strings.TrimSpace(c.URL)
		if rawURL == "" {
			continue
		}
		ad := strings.ToLower(strings.TrimSpace(c.Adapter))
		endpoint := rawURL
		if sb, ok := snowball.ExtractSource(rawURL, "config"); ok {
			endpoint = sb.EndpointURL
			if ad == "" {
				ad = sb.Adapter
			}
		}
		if ad == "" {
			ad = adapters.InferAdapter(endpoint)
		}
		id := "config:" + ad + ":" + slugToken(endpoint)
		name := strings.TrimSpace(c.Name)
		if name == "" {
			name = registry.HostOf(endpoint)
		}
		rec := registry.Source{
			ID:               id,
			Name:             name,
			Origin:           registry.OriginUser,
			DiscoveredVia:    "config",
			Adapter:          ad,
			EndpointURL:      endpoint,
			RefreshIntervalS: registry.DefaultBaseIntervalS,
			HealthScore:      1.0,
			Status:           registry.StatusActive,
		}.ToRecord()
		if _, dup := desired[id]; !dup {
			orderedIDs = append(orderedIDs, id)
		}
		desired[id] = rec
	}

	out := make([]ports.SourceRecord, 0, len(recs)+len(desired))
	seen := make(map[string]struct{}, len(recs)+len(desired))
	for _, r := range recs {
		if r.DiscoveredVia == "config" {
			if updated, ok := desired[r.ID]; ok {
				r.Name = updated.Name
				r.Adapter = updated.Adapter
				r.EndpointURL = updated.EndpointURL
				out = append(out, r)
				seen[r.ID] = struct{}{}
			}
			// Drop stale config-origin sources removed from config.toml.
			continue
		}
		out = append(out, r)
		seen[r.ID] = struct{}{}
	}
	for _, id := range orderedIDs {
		if _, ok := seen[id]; !ok {
			out = append(out, desired[id])
		}
	}
	return out
}

func (s *Service) openSourcesStore(ctx context.Context, ws workspace.Paths, cfg config.Config) (ports.Store, bool, int64, error) {
	st, owned, _, dbErr := s.openStoreIfAvailable(ctx, cfg)
	if dbErr != nil {
		s.emitWarning("sources", ws.UserSlug, fmt.Sprintf("postgres unavailable, using local sources.json: %v", dbErr))
		return nil, false, 0, nil
	}
	if st == nil {
		return nil, false, 0, nil
	}
	user, uErr := st.EnsureUser(ctx, ws.UserSlug)
	if uErr != nil {
		if owned {
			st.Close()
		}
		return nil, false, 0, fmt.Errorf("ensure user for sources: %w", uErr)
	}
	return st, owned, user.ID, nil
}

func (s *Service) loadSources(ctx context.Context, ws workspace.Paths, cfg config.Config) ([]ports.SourceRecord, ports.Store, bool, int64, error) {
	st, owned, userID, err := s.openSourcesStore(ctx, ws, cfg)
	if err != nil {
		return nil, nil, false, 0, err
	}
	recs, err := s.loadSourcesWithStore(ctx, ws, cfg, st, userID)
	if err != nil {
		if owned && st != nil {
			st.Close()
		}
		return nil, nil, false, 0, err
	}
	return recs, st, owned, userID, nil
}

func (s *Service) loadSourcesWithStore(ctx context.Context, ws workspace.Paths, cfg config.Config, st ports.Store, userID int64) ([]ports.SourceRecord, error) {
	if st != nil {
		if ss, ok := st.(ports.SourceStore); ok {
			recs, lErr := ss.ListSources(ctx, userID, "")
			if lErr != nil {
				return nil, fmt.Errorf("list sources from store: %w", lErr)
			}
			return mergeConfigCustomSources(recs, cfg), nil
		}
	}
	// Offline / no-Postgres fallback file.
	path := filepath.Join(ws.StateDir, "sources.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return mergeConfigCustomSources(nil, cfg), nil
		}
		return nil, fmt.Errorf("read sources.json: %w", err)
	}
	var recs []ports.SourceRecord
	if err := json.Unmarshal(raw, &recs); err != nil {
		return nil, fmt.Errorf("decode sources.json: %w", err)
	}
	return mergeConfigCustomSources(recs, cfg), nil
}

func (s *Service) persistSources(ctx context.Context, ws workspace.Paths, st ports.Store, userID int64, recs []ports.SourceRecord) error {
	sorted := append([]ports.SourceRecord(nil), recs...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].ID < sorted[j].ID })
	if st != nil {
		if ss, ok := st.(ports.SourceStore); ok {
			for _, rec := range sorted {
				if err := ss.UpsertSource(ctx, userID, rec); err != nil {
					return fmt.Errorf("upsert source %s: %w", rec.ID, err)
				}
			}
			return nil
		}
	}
	if err := os.MkdirAll(ws.StateDir, 0o700); err != nil {
		return fmt.Errorf("create state dir: %w", err)
	}
	data, err := json.MarshalIndent(sorted, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal sources.json: %w", err)
	}
	if err := atomicWriteFile(filepath.Join(ws.StateDir, "sources.json"), data, 0o600); err != nil {
		return fmt.Errorf("write sources.json: %w", err)
	}
	return nil
}

func (s *Service) resolveSearchProvider(cfg config.Config) discoverweb.SearchProvider {
	if s.disableWebSearch {
		return nil
	}
	if cfg.AI.Mode == domain.AIModeOfflineLocalOnly && strings.TrimSpace(cfg.Search.SearXNGURL) == "" {
		return nil
	}
	return s.buildSearchRouter(cfg)
}

func (s *Service) webRefreshDue(ws workspace.Paths, now time.Time, interval time.Duration) bool {
	raw, err := os.ReadFile(filepath.Join(ws.StateDir, "last_web_refresh.txt"))
	if err != nil {
		return true
	}
	ts, err := time.Parse(time.RFC3339, strings.TrimSpace(string(raw)))
	if err != nil {
		return true
	}
	return !now.Before(ts.Add(interval))
}

func (s *Service) saveWebRefreshMarker(ws workspace.Paths, now time.Time) error {
	if err := os.MkdirAll(ws.StateDir, 0o700); err != nil {
		return fmt.Errorf("create state dir: %w", err)
	}
	if err := atomicWriteFile(filepath.Join(ws.StateDir, "last_web_refresh.txt"), []byte(now.UTC().Format(time.RFC3339)), 0o600); err != nil {
		return fmt.Errorf("write refresh marker: %w", err)
	}
	return nil
}

func slugToken(raw string) string {
	trimmed := strings.ToLower(strings.TrimSpace(raw))
	var b strings.Builder
	for _, r := range trimmed {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		} else if b.Len() > 0 && b.String()[b.Len()-1] != '-' {
			b.WriteByte('-')
		}
	}
	out := strings.Trim(b.String(), "-")
	if len(out) > 40 {
		out = strings.TrimRight(out[:33], "-") + "-" + compute.HashBLAKE3Hex([]byte(trimmed))[:6]
	}
	if out == "" {
		return "item"
	}
	return out
}

func firstNonEmptyStr(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}
