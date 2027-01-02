package app

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/pya-h/JobMate/internal/ai/provider"
	"github.com/pya-h/JobMate/internal/ai/router"
	"github.com/pya-h/JobMate/internal/browser/cdp"
	"github.com/pya-h/JobMate/internal/config"
	"github.com/pya-h/JobMate/internal/domain"
	"github.com/pya-h/JobMate/internal/kb"
	"github.com/pya-h/JobMate/internal/ports"
	"github.com/pya-h/JobMate/internal/workspace"
)

type WorkspaceSummary struct {
	Slug         string    `json:"slug"`
	Dir          string    `json:"dir"`
	ConfigExists bool      `json:"config_exists"`
	KBExists     bool      `json:"kb_exists"`
	IsDefault    bool      `json:"is_default"`
	UpdatedAt    time.Time `json:"updated_at,omitempty"`
}

// ListWorkspaces returns all valid user workspace directories under workspacesRoot.
func (s *Service) ListWorkspaces() ([]WorkspaceSummary, error) {
	root := s.getWorkspacesRoot()
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return nil, fmt.Errorf("resolve workspaces root: %w", err)
	}
	entries, err := os.ReadDir(absRoot)
	if err != nil {
		if os.IsNotExist(err) {
			return []WorkspaceSummary{}, nil
		}
		return nil, fmt.Errorf("read workspaces root: %w", err)
	}
	out := make([]WorkspaceSummary, 0, len(entries))
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		slug, vErr := workspace.ValidateUserSlug(entry.Name())
		if vErr != nil || slug != entry.Name() {
			continue
		}
		ws, rErr := workspace.Resolve(absRoot, slug)
		if rErr != nil {
			continue
		}
		sum := WorkspaceSummary{
			Slug:      slug,
			Dir:       ws.UserDir,
			IsDefault: slug == workspace.DefaultUserSlug,
		}
		if info, sErr := os.Stat(ws.ConfigFile); sErr == nil {
			sum.ConfigExists = true
			sum.UpdatedAt = info.ModTime().UTC()
		}
		if info, sErr := os.Stat(ws.KBDir); sErr == nil && info.IsDir() {
			sum.KBExists = true
			if info.ModTime().UTC().After(sum.UpdatedAt) {
				sum.UpdatedAt = info.ModTime().UTC()
			}
		}
		if sum.UpdatedAt.IsZero() {
			if info, iErr := entry.Info(); iErr == nil {
				sum.UpdatedAt = info.ModTime().UTC()
			}
		}
		out = append(out, sum)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].IsDefault != out[j].IsDefault {
			return out[i].IsDefault
		}
		return out[i].Slug < out[j].Slug
	})
	return out, nil
}

type DBHealthState string

const (
	DBHealthOK             DBHealthState = "ok"
	DBHealthUnconfigured   DBHealthState = "unconfigured"
	DBHealthUnreachable    DBHealthState = "unreachable"
	DBHealthNeedsMigration DBHealthState = "needs_migration"
)

type InitResult struct {
	UserSlug      string `json:"user_slug"`
	WorkspaceDir  string `json:"workspace_dir"`
	ConfigFile    string `json:"config_file"`
	ConfigCreated bool   `json:"config_created"`
	DBMigrated    bool   `json:"db_migrated"`
	SchemaVersion int    `json:"schema_version"`
	DBState       string `json:"db_state"`
	DBMessage     string `json:"db_message,omitempty"`
}

type StatusResult struct {
	UserSlug              string        `json:"user_slug"`
	WorkspaceDir          string        `json:"workspace_dir"`
	WorkspaceExists       bool          `json:"workspace_exists"`
	ConfigExists          bool          `json:"config_exists"`
	ConfigError           string        `json:"config_error,omitempty"`
	DBState               DBHealthState `json:"db_state"`
	DBError               string        `json:"db_error,omitempty"`
	SchemaVersion         int           `json:"schema_version"`
	UserRegistered        bool          `json:"user_registered"`
	PendingCount          int           `json:"pending_count"`
	AppliedCount          int           `json:"applied_count"`
	DiscoveredJobsCount   int           `json:"discovered_jobs_count"`
	AwaitingApprovalCount int           `json:"awaiting_approval_count"`
	PendingQuestionsCount int           `json:"pending_questions_count"`
	ActiveProvidersCount  int           `json:"active_providers_count"`
	SourcesCount          int           `json:"sources_count"`
	ActiveSourcesCount    int           `json:"active_sources_count"`
	EligibleJobsCount     int           `json:"eligible_jobs_count"`
	NeedsResearchCount    int           `json:"needs_research_count"`
	KBCompiledAt          *time.Time    `json:"kb_compiled_at,omitempty"`
	KBLintScore           int           `json:"kb_lint_score,omitempty"`
	IdentityName          string        `json:"identity_name,omitempty"`
	IdentityEmail         string        `json:"identity_email,omitempty"`
	ChromiumAvailable     bool          `json:"chromium_available"`
	Warnings              []string      `json:"warnings,omitempty"`
}

type cachedAuditEntry struct {
	modTimeNano int64
	audit       AuditResult
}

type ComputeSeams struct {
	HTMLCleaner    ports.HTMLCleaner
	LexiconMatcher ports.LexiconMatcher
	Deduplicator   ports.Deduplicator
	Ranker         ports.Ranker
	KBChunkParser  ports.KBChunkParser
}

type Options struct {
	WorkspacesRoot string
	Store          ports.Store
	StoreFactory   func(ctx context.Context, databaseURL string, maxConns int32) (ports.Store, error)
	Events         EventSink
	Interactor     Interactor
	Getenv         func(string) string
	Seams          ComputeSeams
	Catalog        CommandCatalog
	// DisableAIProviders makes BuildProviders return no providers so AI-backed
	// phases (portfolio analysis, KB finalize) become no-ops. Tests set this to
	// stay hermetic; production leaves it false.
	DisableAIProviders bool
	// DisableWebSearch disables outbound web search and OSINT lookups so tests
	// remain completely hermetic without opening keep-alive connections.
	DisableWebSearch bool
}

type poolKey struct {
	dsn      string
	maxConns int32
}

type cachedPoolEntry struct {
	store      ports.Store
	lastPingAt time.Time
}

type Service struct {
	mu                 sync.RWMutex
	workspacesRoot     string
	store              ports.Store
	storeFactory       func(ctx context.Context, databaseURL string, maxConns int32) (ports.Store, error)
	events             EventSink
	interactor         Interactor
	getenv             func(string) string
	seams              ComputeSeams
	catalog            CommandCatalog
	disableAIProviders bool
	disableWebSearch   bool
	searchCache        *cachedSearchRouter

	poolMu      sync.Mutex
	cachedPools map[poolKey]*cachedPoolEntry

	aiSharedMu   sync.Mutex
	aiShared     map[string]*router.SharedState
	aiAPIClient  *http.Client
	aiStreamHTTP *http.Client

	auditCacheMu sync.Mutex
	auditCache   map[string]cachedAuditEntry
	auditOrder   []string
}

func NewService(opts Options) *Service {
	root := opts.WorkspacesRoot
	if root == "" {
		root = config.DefaultWorkspacesRoot
	}
	events := opts.Events
	if events == nil {
		events = NopEventSink{}
	}
	interactor := opts.Interactor
	if interactor == nil {
		interactor = NonInteractiveInteractor{}
	}
	getenv := opts.Getenv
	if getenv == nil {
		getenv = os.Getenv
	}
	return &Service{
		workspacesRoot:     root,
		store:              opts.Store,
		storeFactory:       opts.StoreFactory,
		events:             events,
		interactor:         interactor,
		getenv:             getenv,
		seams:              opts.Seams,
		catalog:            opts.Catalog,
		disableAIProviders: opts.DisableAIProviders,
		disableWebSearch:   opts.DisableWebSearch,
		aiShared:           make(map[string]*router.SharedState),
		auditCache:         make(map[string]cachedAuditEntry),
		cachedPools:        make(map[poolKey]*cachedPoolEntry),
	}
}

// Close releases the shared PostgreSQL pools and idle HTTP connections cached by the service.
func (s *Service) Close() {
	s.poolMu.Lock()
	pools := s.cachedPools
	s.cachedPools = make(map[poolKey]*cachedPoolEntry)
	s.poolMu.Unlock()
	for _, entry := range pools {
		if entry != nil && entry.store != nil {
			entry.store.Close()
		}
	}
	s.mu.Lock()
	sc := s.searchCache
	s.searchCache = nil
	s.mu.Unlock()
	if sc != nil && sc.router != nil {
		sc.router.Close()
	}
	s.aiSharedMu.Lock()
	apiC := s.aiAPIClient
	streamC := s.aiStreamHTTP
	s.aiAPIClient = nil
	s.aiStreamHTTP = nil
	s.aiSharedMu.Unlock()
	if apiC != nil {
		apiC.CloseIdleConnections()
	}
	if streamC != nil && streamC != apiC {
		streamC.CloseIdleConnections()
	}
}

func (s *Service) sharedAIHTTPClients() (apiClient, streamClient *http.Client) {
	s.aiSharedMu.Lock()
	defer s.aiSharedMu.Unlock()
	if s.aiAPIClient == nil || s.aiStreamHTTP == nil {
		s.aiAPIClient, s.aiStreamHTTP = provider.NewSharedClients()
	}
	return s.aiAPIClient, s.aiStreamHTTP
}

func (s *Service) getAISharedState(userSlug string) *router.SharedState {
	key := strings.TrimSpace(userSlug)
	if key == "" {
		key = "default"
	}
	s.aiSharedMu.Lock()
	defer s.aiSharedMu.Unlock()
	if s.aiShared == nil {
		s.aiShared = make(map[string]*router.SharedState)
	}
	ss, ok := s.aiShared[key]
	if !ok {
		ss = router.NewSharedState(1)
		s.aiShared[key] = ss
	}
	return ss
}

func (s *Service) getCachedAudit(userSlug, slug string, modNano int64) (AuditResult, bool) {
	key := userSlug + "\x00" + slug
	s.auditCacheMu.Lock()
	defer s.auditCacheMu.Unlock()
	entry, ok := s.auditCache[key]
	if !ok || entry.modTimeNano != modNano {
		return AuditResult{}, false
	}
	return entry.audit, true
}

func (s *Service) putCachedAudit(userSlug, slug string, modNano int64, audit AuditResult) {
	key := userSlug + "\x00" + slug
	s.auditCacheMu.Lock()
	defer s.auditCacheMu.Unlock()
	if s.auditCache == nil {
		s.auditCache = make(map[string]cachedAuditEntry)
	}
	if _, exists := s.auditCache[key]; !exists {
		if len(s.auditCache) >= 64 && len(s.auditOrder) > 0 {
			old := s.auditOrder[0]
			s.auditOrder = append([]string(nil), s.auditOrder[1:]...)
			delete(s.auditCache, old)
		}
		s.auditOrder = append(s.auditOrder, key)
	}
	s.auditCache[key] = cachedAuditEntry{modTimeNano: modNano, audit: audit}
}

func (s *Service) invalidateCachedAudit(userSlug, slug string) {
	key := userSlug + "\x00" + slug
	s.auditCacheMu.Lock()
	defer s.auditCacheMu.Unlock()
	delete(s.auditCache, key)
}

func (s *Service) SetWorkspacesRoot(root string) {
	if root != "" {
		s.mu.Lock()
		s.workspacesRoot = root
		s.mu.Unlock()
	}
}

func (s *Service) getWorkspacesRoot() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.workspacesRoot
}

func (s *Service) SetEventSink(sink EventSink) {
	if sink != nil {
		s.mu.Lock()
		s.events = sink
		s.mu.Unlock()
	}
}

func (s *Service) emitEvent(ev Event) {
	s.mu.RLock()
	sink := s.events
	s.mu.RUnlock()
	if sink != nil {
		sink.Emit(ev)
	}
}

func (s *Service) SetInteractor(interactor Interactor) {
	if interactor != nil {
		s.mu.Lock()
		s.interactor = interactor
		s.mu.Unlock()
	}
}

func (s *Service) SetCommandCatalog(catalog CommandCatalog) {
	s.mu.Lock()
	s.catalog = catalog
	s.mu.Unlock()
}

func (s *Service) GetCommandCatalog() CommandCatalog {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.catalog
}

func (s *Service) InitWorkspace(ctx context.Context, userSlug string) (InitResult, error) {
	ws, err := workspace.Resolve(s.getWorkspacesRoot(), userSlug)
	if err != nil {
		return InitResult{}, fmt.Errorf("init resolve workspace: %w", err)
	}
	if err := ws.EnsureDirs(); err != nil {
		return InitResult{}, fmt.Errorf("ensure workspace dirs: %w", err)
	}

	cfgCreated := false
	cfg := config.Default()
	cfg.Workspace.WorkspacesRoot = ws.Root
	cfg.Workspace.DefaultUser = ws.UserSlug

	if _, statErr := os.Stat(ws.ConfigFile); statErr != nil {
		if !os.IsNotExist(statErr) {
			return InitResult{}, fmt.Errorf("stat config file: %w", statErr)
		}
		if err := os.WriteFile(ws.ConfigFile, []byte(cfg.RenderStarterTOML()), 0o600); err != nil {
			return InitResult{}, fmt.Errorf("write starter config: %w", err)
		}
		cfgCreated = true
	} else {
		loaded, err := config.Load(ws.ConfigFile)
		if err != nil {
			return InitResult{}, fmt.Errorf("init load config: %w", err)
		}
		cfg = loaded
	}

	res := InitResult{
		UserSlug:      ws.UserSlug,
		WorkspaceDir:  ws.UserDir,
		ConfigFile:    ws.ConfigFile,
		ConfigCreated: cfgCreated,
		DBState:       string(DBHealthUnconfigured),
	}

	st, owned, dbState, err := s.openStoreIfAvailable(ctx, cfg)
	if err != nil {
		res.DBState = string(dbState)
		res.DBMessage = err.Error()
		return res, err
	}
	if st != nil {
		if owned {
			defer st.Close()
		}
		ver, err := st.Migrate(ctx)
		if err != nil {
			res.DBState = string(DBHealthUnreachable)
			res.DBMessage = err.Error()
			return res, fmt.Errorf("init migrate database: %w", err)
		}
		if _, err := st.EnsureUser(ctx, ws.UserSlug); err != nil {
			res.DBState = string(DBHealthUnreachable)
			res.DBMessage = err.Error()
			return res, fmt.Errorf("init register user: %w", err)
		}
		res.DBMigrated = true
		res.SchemaVersion = ver
		res.DBState = string(DBHealthOK)
	}

	s.emitEvent(Event{
		Kind:      EventProgress,
		Stage:     "init",
		Message:   fmt.Sprintf("workspace ready for user %s", ws.UserSlug),
		UserSlug:  ws.UserSlug,
		Timestamp: time.Now().UTC(),
	})
	return res, nil
}

// GetStatus reports empty/missing workspaces separately from DB connectivity failures.
func (s *Service) GetStatus(ctx context.Context, userSlug string) (StatusResult, error) {
	ws, err := workspace.Resolve(s.getWorkspacesRoot(), userSlug)
	if err != nil {
		return StatusResult{}, fmt.Errorf("status resolve workspace: %w", err)
	}
	exists, err := ws.Exists()
	if err != nil {
		return StatusResult{}, fmt.Errorf("status check workspace: %w", err)
	}
	res := StatusResult{
		UserSlug:        ws.UserSlug,
		WorkspaceDir:    ws.UserDir,
		WorkspaceExists: exists,
		DBState:         DBHealthUnconfigured,
	}

	cfg := config.Default()
	if exists {
		if _, statErr := os.Stat(ws.ConfigFile); statErr == nil {
			res.ConfigExists = true
			loaded, loadErr := config.Load(ws.ConfigFile)
			if loadErr != nil {
				res.ConfigError = loadErr.Error()
				return res, nil
			}
			cfg = loaded
		} else if !os.IsNotExist(statErr) {
			res.ConfigError = statErr.Error()
			return res, nil
		}
		res.PendingCount = countSubdirs(ws.PendingDir)
		res.AppliedCount = countSubdirs(ws.AppliedDir)
		_, res.ChromiumAvailable = cdp.ResolveBrowserBinary(cfg.Browser.ChromiumPath)
		_, provInfos, _ := s.BuildProviders(cfg)
		for _, pi := range provInfos {
			if pi.Active {
				res.ActiveProvidersCount++
			}
		}
		if raw, rErr := os.ReadFile(filepath.Join(ws.StateDir, "compiled_kb.json")); rErr == nil {
			var compiled domain.CompiledKB
			if json.Unmarshal(raw, &compiled) == nil && !compiled.CompiledAt.IsZero() {
				ts := compiled.CompiledAt
				res.KBCompiledAt = &ts
				res.IdentityName = compiled.Identity.FullName
				res.IdentityEmail = compiled.Identity.Email
				res.KBLintScore = kb.Lint(compiled).Score
			}
		}
		if qs, qErr := readPendingQuestionsJSON(ws.StateDir, true); qErr == nil {
			res.PendingQuestionsCount = len(qs)
		} else {
			res.Warnings = append(res.Warnings, fmt.Sprintf("read pending questions: %v", qErr))
		}
		ledger := loadApplicationsLedger(ws.StateDir)
		for _, rec := range ledger {
			if rec.State == domain.StateAwaitingApproval {
				res.AwaitingApprovalCount++
			}
		}
		if srcs, sErr := s.loadSourcesWithStore(ctx, ws, cfg, nil, 0); sErr == nil {
			res.SourcesCount = len(srcs)
			for _, src := range srcs {
				if src.Status == "" || src.Status == "active" || src.Status == "healthy" {
					res.ActiveSourcesCount++
				}
			}
		}
		if jobs, jErr := s.loadStoredJobs(ctx, ws, nil, 0, 2000); jErr == nil {
			res.DiscoveredJobsCount = len(jobs)
		} else {
			res.Warnings = append(res.Warnings, fmt.Sprintf("read stored jobs: %v", jErr))
		}
		if evals, eErr := s.loadStoredEvaluations(ctx, ws, nil, 0, 2000); eErr == nil {
			for _, ev := range evals {
				switch ev.EligibilityStatus {
				case domain.EligibilityEligible:
					res.EligibleJobsCount++
				case domain.EligibilityNeedsDeepResearch:
					res.NeedsResearchCount++
				case domain.EligibilityIneligible:
				}
			}
		}
	}

	st, owned, dbState, dbErr := s.openStoreIfAvailable(ctx, cfg)
	if dbErr != nil {
		res.DBState = dbState
		res.DBError = dbErr.Error()
		return res, nil
	}
	if st == nil {
		res.DBState = DBHealthUnconfigured
		return res, nil
	}
	if owned {
		defer st.Close()
	}

	ver, err := st.SchemaVersion(ctx)
	if err != nil {
		res.DBState = DBHealthUnreachable
		res.DBError = err.Error()
		return res, nil
	}
	res.SchemaVersion = ver
	if ver == 0 {
		res.DBState = DBHealthNeedsMigration
		return res, nil
	}

	user, found, err := st.FindUser(ctx, ws.UserSlug)
	if err != nil {
		res.DBState = DBHealthUnreachable
		res.DBError = err.Error()
		return res, nil
	}
	res.UserRegistered = found
	if found {
		if qs, qErr := st.ListPendingQuestions(ctx, user.ID, true); qErr == nil {
			res.PendingQuestionsCount = len(qs)
		} else {
			res.Warnings = append(res.Warnings, fmt.Sprintf("query pending questions: %v", qErr))
		}
		if apps, ok := st.(ports.JobApplicationStore); ok {
			if recs, aErr := apps.ListApplications(ctx, user.ID, domain.StateAwaitingApproval); aErr == nil {
				res.AwaitingApprovalCount = len(recs)
			} else {
				res.Warnings = append(res.Warnings, fmt.Sprintf("query awaiting applications: %v", aErr))
			}
		}
		if ss, ok := st.(ports.SourceStore); ok {
			if srcs, sErr := ss.ListSources(ctx, user.ID, ""); sErr == nil {
				res.SourcesCount = len(srcs)
				res.ActiveSourcesCount = 0
				for _, src := range srcs {
					if src.Status == "" || src.Status == "active" || src.Status == "healthy" {
						res.ActiveSourcesCount++
					}
				}
			}
			if jc, ok := st.(interface {
				CountJobs(context.Context, int64) (int, error)
			}); ok {
				if cnt, jErr := jc.CountJobs(ctx, user.ID); jErr == nil {
					res.DiscoveredJobsCount = cnt
				} else {
					res.Warnings = append(res.Warnings, fmt.Sprintf("count discovered jobs: %v", jErr))
				}
			} else if jobs, jErr := ss.ListJobs(ctx, user.ID, 10000); jErr == nil {
				res.DiscoveredJobsCount = len(jobs)
			} else {
				res.Warnings = append(res.Warnings, fmt.Sprintf("query discovered jobs: %v", jErr))
			}
		}
		if evals, eErr := s.loadStoredEvaluations(ctx, ws, st, user.ID, 2000); eErr == nil {
			res.EligibleJobsCount = 0
			res.NeedsResearchCount = 0
			for _, ev := range evals {
				switch ev.EligibilityStatus {
				case domain.EligibilityEligible:
					res.EligibleJobsCount++
				case domain.EligibilityNeedsDeepResearch:
					res.NeedsResearchCount++
				case domain.EligibilityIneligible:
				}
			}
		}
	}
	res.DBState = DBHealthOK
	return res, nil
}

func (s *Service) openStoreIfAvailable(ctx context.Context, cfg config.Config) (ports.Store, bool, DBHealthState, error) {
	if s.store != nil {
		if err := s.store.Ping(ctx); err != nil {
			return nil, false, DBHealthUnreachable, fmt.Errorf("ping configured store: %w", err)
		}
		return s.store, false, DBHealthOK, nil
	}
	dsn, ok := cfg.ResolveDatabaseURL(s.getenv)
	if !ok {
		return nil, false, DBHealthUnconfigured, nil
	}
	if s.storeFactory == nil {
		return nil, false, DBHealthUnreachable, domain.NewError(domain.ErrKindNotImplemented, "app.openStore", "no Postgres store factory configured", domain.ErrNotImplemented)
	}

	s.poolMu.Lock()
	defer s.poolMu.Unlock()
	if s.cachedPools == nil {
		s.cachedPools = make(map[poolKey]*cachedPoolEntry)
	}
	key := poolKey{dsn: dsn, maxConns: cfg.Database.MaxConns}
	if entry, ok := s.cachedPools[key]; ok && entry != nil && entry.store != nil {
		if time.Since(entry.lastPingAt) < 30*time.Second {
			return entry.store, false, DBHealthOK, nil
		}
		// Ping with an independent timeout so a single canceled HTTP request
		// never tears down a shared pool used by concurrent background ops.
		pingCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
		err := entry.store.Ping(pingCtx)
		cancel()
		if err == nil {
			entry.lastPingAt = time.Now()
			return entry.store, false, DBHealthOK, nil
		}
		return nil, false, DBHealthUnreachable, fmt.Errorf("ping cached store: %w", err)
	}

	openCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	st, err := s.storeFactory(openCtx, dsn, cfg.Database.MaxConns)
	if err != nil {
		return nil, false, DBHealthUnreachable, err
	}
	s.cachedPools[key] = &cachedPoolEntry{store: st, lastPingAt: time.Now()}
	return st, false, DBHealthOK, nil
}

func countSubdirs(dir string) int {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return 0
	}
	count := 0
	for _, e := range entries {
		if e.IsDir() {
			count++
		}
	}
	return count
}
