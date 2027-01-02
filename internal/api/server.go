package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pya-h/JobMate/internal/app"
	"github.com/pya-h/JobMate/internal/workspace"
)

type activeOperation struct {
	ID        string    `json:"id"`
	Operation string    `json:"operation"`
	Stage     string    `json:"stage"`
	UserSlug  string    `json:"user_slug"`
	StartedAt time.Time `json:"started_at"`
	async     bool
	cancel    context.CancelFunc
}

const maxActiveOps = 32

// Server exposes JobMate's headless app.Service over single-owner HTTP JSON,
// streaming upload/backup routes, SSE telemetry, and an embedded static UI.
type Server struct {
	svc     *app.Service
	cfg     ServerConfig
	hub     *EventHub
	uiFS    fs.FS
	handler http.Handler

	runMu      sync.Mutex
	activeRuns map[string]context.CancelFunc
	runWG      sync.WaitGroup

	opsMu sync.Mutex
	ops   map[string]*activeOperation
	opSeq atomic.Uint64

	uiETagMu sync.RWMutex
	uiETags  map[string]string
}

func NewServer(svc *app.Service, cfg ServerConfig, uiFS fs.FS) (*Server, error) {
	if cfg.Host == "" {
		cfg.Host = DefaultHost
	}
	cfg.AuthToken = strings.TrimSpace(cfg.AuthToken)
	if cfg.Port == 0 && !IsLoopbackHost(cfg.Host) {
		cfg.Port = DefaultPort
	}
	if cfg.DefaultUserSlug == "" {
		cfg.DefaultUserSlug = workspace.DefaultUserSlug
	}
	if err := ValidateServerConfig(cfg); err != nil {
		return nil, err
	}
	hub := NewEventHub()
	if svc != nil {
		svc.SetEventSink(hub)
	}
	s := &Server{
		svc:        svc,
		cfg:        cfg,
		hub:        hub,
		uiFS:       uiFS,
		activeRuns: make(map[string]context.CancelFunc),
		ops:        make(map[string]*activeOperation),
	}
	s.handler = s.buildHandler()
	return s, nil
}

func (s *Server) registerOp(op, stage, user string, async bool, cancel context.CancelFunc) (string, error) {
	s.opsMu.Lock()
	defer s.opsMu.Unlock()
	if s.ops == nil {
		s.ops = make(map[string]*activeOperation)
	}
	if async {
		if len(s.ops) >= maxActiveOps {
			return "", fmt.Errorf("too many concurrent operations (%d active)", len(s.ops))
		}
		for _, cur := range s.ops {
			if cur.UserSlug == user && strings.EqualFold(cur.Operation, op) {
				return "", fmt.Errorf("%s is already running for %s", op, user)
			}
		}
	}
	id := fmt.Sprintf("op-%d", s.opSeq.Add(1))
	s.ops[id] = &activeOperation{
		ID:        id,
		Operation: op,
		Stage:     stage,
		UserSlug:  user,
		StartedAt: time.Now().UTC(),
		async:     async,
		cancel:    cancel,
	}
	return id, nil
}

func (s *Server) unregisterOp(id string) {
	if id == "" {
		return
	}
	s.opsMu.Lock()
	delete(s.ops, id)
	s.opsMu.Unlock()
}

func (s *Server) listOps(user string) []activeOperation {
	s.opsMu.Lock()
	defer s.opsMu.Unlock()
	out := make([]activeOperation, 0, len(s.ops))
	for _, op := range s.ops {
		if user != "" && op.UserSlug != user {
			continue
		}
		out = append(out, activeOperation{
			ID:        op.ID,
			Operation: op.Operation,
			Stage:     op.Stage,
			UserSlug:  op.UserSlug,
			StartedAt: op.StartedAt,
		})
	}
	return out
}

func (s *Server) cancelOps(user, opID, opName string, all bool) []activeOperation {
	s.opsMu.Lock()
	var matched []*activeOperation
	var summary []activeOperation
	for _, op := range s.ops {
		if user != "" && op.UserSlug != user {
			continue
		}
		hit := all ||
			(opID != "" && op.ID == opID) ||
			(opName != "" && (strings.EqualFold(op.Operation, opName) || strings.EqualFold(op.Stage, opName)))
		if hit {
			matched = append(matched, op)
			summary = append(summary, activeOperation{
				ID:        op.ID,
				Operation: op.Operation,
				Stage:     op.Stage,
				UserSlug:  op.UserSlug,
				StartedAt: op.StartedAt,
				async:     op.async,
			})
		}
	}
	s.opsMu.Unlock()
	for _, op := range matched {
		if op.cancel != nil {
			op.cancel()
		}
	}
	return summary
}

func (s *Server) Handler() http.Handler {
	return s.handler
}

func (s *Server) Hub() *EventHub {
	return s.hub
}

// CancelAll cancels every active batch run and tracked operation across all workspaces.
func (s *Server) CancelAll() {
	s.runMu.Lock()
	cancels := make([]context.CancelFunc, 0, len(s.activeRuns))
	for _, fn := range s.activeRuns {
		if fn != nil {
			cancels = append(cancels, fn)
		}
	}
	s.runMu.Unlock()
	for _, fn := range cancels {
		fn()
	}
	s.cancelOps("", "", "", true)
}

func (s *Server) Close() {
	s.CancelAll()
	s.runWG.Wait()
	s.hub.Close()
}

func (s *Server) NewHTTPServer(addr string) *http.Server {
	return &http.Server{
		Addr:              addr,
		Handler:           s.handler,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
	}
}

func (s *Server) buildHandler() http.Handler {
	apiMux := http.NewServeMux()

	// Health, meta, events & providers.
	apiMux.HandleFunc("GET /api/v1/health", s.handleHealth)
	apiMux.HandleFunc("GET /api/v1/status", s.handleStatus)
	apiMux.HandleFunc("GET /api/v1/catalog", s.handleCatalog)
	apiMux.HandleFunc("GET /api/v1/events", s.handleEvents)
	apiMux.HandleFunc("GET /api/v1/providers", s.handleListProviders)
	apiMux.HandleFunc("GET /api/v1/providers/models", s.handleListProviderModels)
	apiMux.HandleFunc("POST /api/v1/providers/select", s.handleSelectAIModel)
	apiMux.HandleFunc("POST /api/v1/providers/toggle", s.handleToggleProvider)
	apiMux.HandleFunc("POST /api/v1/providers/reset-quota", s.handleResetProviderQuota)
	apiMux.HandleFunc("GET /api/v1/ai/stats", s.handleAIStats)
	apiMux.HandleFunc("POST /api/v1/providers/test", s.handleTestProviders)
	apiMux.HandleFunc("POST /api/v1/providers/bench", s.handleBenchProviders)

	// Process logs explorer.
	apiMux.HandleFunc("GET /api/v1/logs/categories", s.handleListLogCategories)
	apiMux.HandleFunc("GET /api/v1/logs/runs", s.handleListLogRuns)
	apiMux.HandleFunc("GET /api/v1/logs/runs/{run_id}", s.handleGetLogRun)

	// Workspace, KB & memory.
	apiMux.HandleFunc("GET /api/v1/workspaces", s.handleListWorkspaces)
	apiMux.HandleFunc("POST /api/v1/init", s.handleInit)
	apiMux.HandleFunc("GET /api/v1/operations", s.handleListOperations)
	apiMux.HandleFunc("POST /api/v1/operations/cancel", s.handleCancelOperation)
	apiMux.HandleFunc("POST /api/v1/agent/stop", s.handleAgentStop)
	apiMux.HandleFunc("POST /api/v1/kb/init", s.handleKBInit)
	apiMux.HandleFunc("POST /api/v1/kb/collect", s.handleKBCollect)
	apiMux.HandleFunc("GET /api/v1/kb/lint", s.handleKBLint)
	apiMux.HandleFunc("GET /api/v1/kb/files", s.handleKBListFiles)
	apiMux.HandleFunc("GET /api/v1/kb/file", s.handleKBReadFile)
	apiMux.HandleFunc("GET /api/v1/kb/identity-summary", s.handleKBIdentitySummary)
	apiMux.HandleFunc("GET /api/v1/workspace/settings", s.handleWorkspaceSettings)
	apiMux.HandleFunc("PUT /api/v1/workspace/settings", s.handleUpdateWorkspaceSettings)
	apiMux.HandleFunc("POST /api/v1/kb/import", s.handleKBImport)
	apiMux.HandleFunc("POST /api/v1/kb/reset", s.handleKBReset)
	apiMux.HandleFunc("GET /api/v1/kb/staged", s.handleKBListStaged)
	apiMux.HandleFunc("POST /api/v1/kb/staged", s.handleKBStageFile)
	apiMux.HandleFunc("DELETE /api/v1/kb/staged/{name...}", s.handleKBRemoveStaged)
	apiMux.HandleFunc("POST /api/v1/kb/staged/commit", s.handleKBCommitStaged)
	apiMux.HandleFunc("POST /api/v1/kb/upload-zip", s.handleKBUploadZip)
	apiMux.HandleFunc("POST /api/v1/facts", s.handleAddFact)
	apiMux.HandleFunc("GET /api/v1/questions", s.handleListQuestions)
	apiMux.HandleFunc("POST /api/v1/questions/{id}/answer", s.handleAnswerQuestion)

	// Projects & complex problems CRUD + mining.
	apiMux.HandleFunc("POST /api/v1/portfolio/mine", s.handleMinePortfolio)
	apiMux.HandleFunc("GET /api/v1/projects", s.handleListProjects)
	apiMux.HandleFunc("POST /api/v1/projects", s.handleAddProject)
	apiMux.HandleFunc("PATCH /api/v1/projects/{id}", s.handleEditProject)
	apiMux.HandleFunc("DELETE /api/v1/projects/{id}", s.handleRemoveProject)
	apiMux.HandleFunc("GET /api/v1/problems", s.handleListProblems)
	apiMux.HandleFunc("POST /api/v1/problems", s.handleAddProblem)
	apiMux.HandleFunc("PATCH /api/v1/problems/{id}", s.handleEditProblem)
	apiMux.HandleFunc("DELETE /api/v1/problems/{id}", s.handleRemoveProblem)

	// Streaming DB export/import.
	apiMux.HandleFunc("GET /api/v1/db/export", s.handleDBExport)
	apiMux.HandleFunc("POST /api/v1/db/import", s.handleDBImport)

	// Discovery, sources, evaluation & single-job pipeline.
	apiMux.HandleFunc("GET /api/v1/sources", s.handleListSources)
	apiMux.HandleFunc("POST /api/v1/sources", s.handleAddSource)
	apiMux.HandleFunc("POST /api/v1/sources/resume", s.handleResumeSource)
	apiMux.HandleFunc("POST /api/v1/sources/test", s.handleTestSource)
	apiMux.HandleFunc("POST /api/v1/sources/discover-web", s.handleDiscoverWeb)
	apiMux.HandleFunc("POST /api/v1/sources/pull-packs", s.handlePullPacks)
	apiMux.HandleFunc("POST /api/v1/discover", s.handleDiscover)
	apiMux.HandleFunc("POST /api/v1/evaluate", s.handleEvaluate)
	apiMux.HandleFunc("GET /api/v1/jobs", s.handleListJobs)
	apiMux.HandleFunc("GET /api/v1/jobs/why", s.handleWhyJob)
	apiMux.HandleFunc("GET /api/v1/digest", s.handleDigest)
	apiMux.HandleFunc("POST /api/v1/research", s.handleResearchCompany)
	apiMux.HandleFunc("POST /api/v1/form/inspect", s.handleInspectForm)
	apiMux.HandleFunc("POST /api/v1/job", s.handleProcessJob)

	// Runs, deliverables, approvals, feedback, prep & reports.
	apiMux.HandleFunc("POST /api/v1/run", s.handleRunBatch)
	apiMux.HandleFunc("POST /api/v1/run/cancel", s.handleCancelRun)
	apiMux.HandleFunc("GET /api/v1/applications", s.handleListApplications)
	apiMux.HandleFunc("GET /api/v1/applications/{slug}", s.handleGetBundle)
	apiMux.HandleFunc("GET /api/v1/applications/{slug}/audit", s.handleAuditBundle)
	apiMux.HandleFunc("POST /api/v1/applications/{slug}/approve", s.handleApproveBundle)
	apiMux.HandleFunc("POST /api/v1/applications/{slug}/mark", s.handleMarkBundle)
	apiMux.HandleFunc("POST /api/v1/applications/{slug}/answers", s.handleSaveBundleAnswers)
	apiMux.HandleFunc("POST /api/v1/applications/{slug}/prep", s.handleGeneratePrep)
	apiMux.HandleFunc("GET /api/v1/applications/{slug}/files/{path...}", s.handleServeDeliverableFile)
	apiMux.HandleFunc("GET /api/v1/reports", s.handleListReports)
	apiMux.HandleFunc("GET /api/v1/reports/last", s.handleLastReport)
	apiMux.HandleFunc("GET /api/v1/reports/files/{name}", s.handleServeReportFile)
	apiMux.HandleFunc("/api/", func(w http.ResponseWriter, r *http.Request) {
		writeError(w, http.StatusNotFound, "not_found", fmt.Sprintf("unknown endpoint %s", r.URL.Path))
	})

	securedAPI := s.requireAuthAndCSRF(apiMux)

	rootMux := http.NewServeMux()
	rootMux.Handle("/api/", securedAPI)
	rootMux.HandleFunc("/", s.handleUI)

	return s.securityHeaders(rootMux)
}

func (s *Server) handleEvents(w http.ResponseWriter, r *http.Request) {
	s.hub.ServeHTTPForUser(w, r, s.userSlug(r))
}

func (s *Server) userSlug(r *http.Request) string {
	if q := strings.TrimSpace(r.URL.Query().Get("user")); q != "" {
		return q
	}
	if h := strings.TrimSpace(r.Header.Get("X-JobMate-User")); h != "" {
		return h
	}
	return s.cfg.DefaultUserSlug
}

func (s *Server) handleUI(w http.ResponseWriter, r *http.Request) {
	if strings.HasPrefix(r.URL.Path, "/api/") {
		writeError(w, http.StatusNotFound, "not_found", fmt.Sprintf("unknown endpoint %s", r.URL.Path))
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		writeError(w, http.StatusMethodNotAllowed, "method_not_allowed", "only GET and HEAD are supported")
		return
	}
	if s.uiFS == nil {
		writeJSON(w, http.StatusOK, map[string]any{
			"name":    "jobmate-api",
			"message": "web UI bundle not embedded",
		})
		return
	}

	reqPath := strings.TrimPrefix(r.URL.Path, "/")
	if reqPath == "" {
		reqPath = "index.html"
	}
	if _, err := fs.Stat(s.uiFS, reqPath); err != nil {
		if !strings.Contains(reqPath, ".") {
			reqPath = "index.html"
		} else {
			writeError(w, http.StatusNotFound, "not_found", "asset not found")
			return
		}
	}
	data, err := fs.ReadFile(s.uiFS, reqPath)
	if err != nil {
		writeError(w, http.StatusNotFound, "not_found", "asset not found")
		return
	}
	w.Header().Set("Content-Type", mimeForUIFile(reqPath))
	etag := s.uiAssetETag(reqPath, data)
	w.Header().Set("ETag", etag)
	w.Header().Set("Cache-Control", "no-cache")
	if match := strings.TrimSpace(r.Header.Get("If-None-Match")); match != "" && (match == etag || match == "*") {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.WriteHeader(http.StatusOK)
	if r.Method == http.MethodHead {
		return
	}
	if _, err := w.Write(data); err != nil {
		return
	}
}

func (s *Server) uiAssetETag(reqPath string, data []byte) string {
	s.uiETagMu.RLock()
	if s.uiETags != nil {
		if tag, ok := s.uiETags[reqPath]; ok {
			s.uiETagMu.RUnlock()
			return tag
		}
	}
	s.uiETagMu.RUnlock()
	sum := sha256.Sum256(data)
	tag := `"` + hex.EncodeToString(sum[:8]) + `"`
	s.uiETagMu.Lock()
	if s.uiETags == nil {
		s.uiETags = make(map[string]string)
	}
	s.uiETags[reqPath] = tag
	s.uiETagMu.Unlock()
	return tag
}

func mimeForUIFile(name string) string {
	switch {
	case strings.HasSuffix(name, ".html"):
		return "text/html; charset=utf-8"
	case strings.HasSuffix(name, ".css"):
		return "text/css; charset=utf-8"
	case strings.HasSuffix(name, ".js"):
		return "application/javascript; charset=utf-8"
	case strings.HasSuffix(name, ".svg"):
		return "image/svg+xml"
	case strings.HasSuffix(name, ".json"):
		return "application/json; charset=utf-8"
	case strings.HasSuffix(name, ".png"):
		return "image/png"
	default:
		return "application/octet-stream"
	}
}
