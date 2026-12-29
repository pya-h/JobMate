package app

import (
	"context"
	"fmt"
	"os"
	"sync"
	"time"

	"github.com/pya-h/JobMate/internal/config"
	"github.com/pya-h/JobMate/internal/domain"
	"github.com/pya-h/JobMate/internal/ports"
	"github.com/pya-h/JobMate/internal/workspace"
)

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
	Warnings              []string      `json:"warnings,omitempty"`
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
	searchCache        *cachedSearchRouter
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
	}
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
		_, provInfos, _ := s.BuildProviders(cfg)
		for _, pi := range provInfos {
			if pi.Active {
				res.ActiveProvidersCount++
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
		if jobs, jErr := s.loadStoredJobs(ctx, ws, nil, 0, 10000); jErr == nil {
			res.DiscoveredJobsCount = len(jobs)
		} else {
			res.Warnings = append(res.Warnings, fmt.Sprintf("read stored jobs: %v", jErr))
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
			if jobs, jErr := ss.ListJobs(ctx, user.ID, 10000); jErr == nil {
				res.DiscoveredJobsCount = len(jobs)
			} else {
				res.Warnings = append(res.Warnings, fmt.Sprintf("query discovered jobs: %v", jErr))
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
	st, err := s.storeFactory(ctx, dsn, cfg.Database.MaxConns)
	if err != nil {
		return nil, false, DBHealthUnreachable, err
	}
	return st, true, DBHealthOK, nil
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
