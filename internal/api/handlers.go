package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/pya-h/JobMate/internal/app"
	"github.com/pya-h/JobMate/internal/domain"
	"github.com/pya-h/JobMate/internal/workspace"
)

func isMaxBytesErr(err error) bool {
	var maxErr *http.MaxBytesError
	return errors.As(err, &maxErr)
}

func isMultipartForm(r *http.Request) bool {
	ct := r.Header.Get("Content-Type")
	if ct == "" {
		return false
	}
	mediaType, _, err := mime.ParseMediaType(ct)
	if err != nil {
		return false
	}
	return strings.EqualFold(mediaType, "multipart/form-data")
}

func decodeJSONBody[T any](w http.ResponseWriter, r *http.Request) (T, bool) {
	var zero T
	r.Body = http.MaxBytesReader(w, r.Body, maxJSONRequestSize)
	defer func() {
		if err := r.Body.Close(); err != nil {
			return
		}
	}()
	if r.ContentLength == 0 {
		return zero, true
	}
	var v T
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&v); err != nil {
		if errors.Is(err, io.EOF) {
			return zero, true
		}
		if isMaxBytesErr(err) {
			writeError(w, http.StatusRequestEntityTooLarge, "payload_too_large", "request body exceeds maximum allowed size")
			return zero, false
		}
		writeError(w, http.StatusBadRequest, "invalid_json", fmt.Sprintf("invalid JSON body: %v", err))
		return zero, false
	}
	var trailing any
	if err := dec.Decode(&trailing); !errors.Is(err, io.EOF) {
		if isMaxBytesErr(err) {
			writeError(w, http.StatusRequestEntityTooLarge, "payload_too_large", "request body exceeds maximum allowed size")
			return zero, false
		}
		writeError(w, http.StatusBadRequest, "invalid_json", "request body must contain a single JSON value")
		return zero, false
	}
	return v, true
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	if s.cfg.AuthToken != "" && !bearerMatches(r.Header.Get("Authorization"), s.cfg.AuthToken) {
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":            true,
			"auth_required": true,
		})
		return
	}
	user := s.userSlug(r)
	s.runMu.Lock()
	_, activeRun := s.activeRuns[user]
	s.runMu.Unlock()
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":                true,
		"auth_required":     s.cfg.AuthToken != "",
		"default_user":      s.cfg.DefaultUserSlug,
		"allow_full_auto":   s.cfg.AllowFullAuto,
		"is_loopback":       IsLoopbackHost(s.cfg.Host),
		"log_level":         s.svc.LogLevel(),
		"active_run":        activeRun,
		"active_operations": s.listOps(user),
		"time":              time.Now().UTC(),
	})
}

func (s *Server) handleListWorkspaces(w http.ResponseWriter, _ *http.Request) {
	list, err := s.svc.ListWorkspaces()
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"workspaces":   list,
		"default_user": s.cfg.DefaultUserSlug,
	})
}

func (s *Server) handleListOperations(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"operations": s.listOps(s.userSlug(r)),
	})
}

func (s *Server) handleCancelOperation(w http.ResponseWriter, r *http.Request) {
	body, ok := decodeJSONBody[struct {
		OpID      string `json:"op_id"`
		Operation string `json:"operation"`
		All       bool   `json:"all"`
	}](w, r)
	if !ok {
		return
	}
	user := s.userSlug(r)
	cancelled := s.cancelOps(user, strings.TrimSpace(body.OpID), strings.TrimSpace(body.Operation), body.All)
	for _, op := range cancelled {
		// Async operations emit their own terminal cancelled event when their goroutine exits.
		if op.async {
			continue
		}
		s.hub.Emit(app.Event{
			Kind:      app.EventWarning,
			Stage:     op.Stage,
			Message:   fmt.Sprintf("%s cancelled by user", op.Operation),
			UserSlug:  user,
			Timestamp: time.Now().UTC(),
			Data:      map[string]any{"phase": "cancelled", "operation": op.Operation, "op_id": op.ID},
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"cancelled":       len(cancelled) > 0,
		"cancelled_count": len(cancelled),
		"operations":      cancelled,
	})
}

func (s *Server) handleAgentStop(w http.ResponseWriter, r *http.Request) {
	user := s.userSlug(r)
	cancelled := s.cancelOps(user, "", "", true)
	s.runMu.Lock()
	runCancel := s.activeRuns[user]
	s.runMu.Unlock()
	if runCancel != nil {
		runCancel()
	}
	s.hub.Emit(app.Event{
		Kind:      app.EventProgress,
		Stage:     "agent",
		Message:   "Stopped by user",
		UserSlug:  user,
		Timestamp: time.Now().UTC(),
		Data:      map[string]any{"phase": "stopped", "stopped_ops": len(cancelled)},
	})
	writeJSON(w, http.StatusOK, map[string]any{
		"stopped":         true,
		"cancelled_count": len(cancelled),
		"operations":      cancelled,
	})
}

func (s *Server) handleStatus(w http.ResponseWriter, r *http.Request) {
	res, err := s.svc.GetStatus(r.Context(), s.userSlug(r))
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleCatalog(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, s.svc.GetCommandCatalog())
}

func (s *Server) handleListProviders(w http.ResponseWriter, r *http.Request) {
	infos, warnings, err := s.svc.ListProviders(s.userSlug(r))
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"providers": infos,
		"warnings":  warnings,
	})
}

func (s *Server) handleListProviderModels(w http.ResponseWriter, r *http.Request) {
	providerFilter := strings.TrimSpace(r.URL.Query().Get("provider"))
	scope := strings.TrimSpace(r.URL.Query().Get("scope"))
	res, err := s.svc.ListProviderModels(r.Context(), s.userSlug(r), providerFilter, scope)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	effectiveScope := scope
	if effectiveScope == "" {
		if ws, wErr := s.svc.GetWorkspaceSettings(s.userSlug(r)); wErr == nil && ws.ModelScope != "" {
			effectiveScope = ws.ModelScope
		} else {
			effectiveScope = "free"
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"providers":   res,
		"model_scope": effectiveScope,
	})
}

func (s *Server) handleSelectAIModel(w http.ResponseWriter, r *http.Request) {
	body, ok := decodeJSONBody[struct {
		Spec                 string `json:"spec"`
		Mode                 string `json:"mode"`
		PinnedModel          string `json:"pinned_model"`
		ForceCheapForTrivial *bool  `json:"force_cheap_for_trivial"`
		ModelScope           string `json:"model_scope"`
		ExecutionMode        string `json:"execution_mode"`
		BatchSize            *int   `json:"batch_size"`
	}](w, r)
	if !ok {
		return
	}
	mode := strings.TrimSpace(body.Mode)
	pinned := strings.TrimSpace(body.PinnedModel)
	if spec := strings.TrimSpace(body.Spec); spec != "" && mode == "" && pinned == "" {
		switch strings.ToLower(spec) {
		case "auto":
			mode = string(domain.AIModeAuto)
		case "offline", "offline_local_only":
			mode = string(domain.AIModeOfflineLocalOnly)
		default:
			mode = string(domain.AIModePinned)
			pinned = spec
		}
	}
	if mode == "" && pinned != "" {
		mode = string(domain.AIModePinned)
	}
	opts := app.SelectAIOptions{
		ForceCheapForTrivial: body.ForceCheapForTrivial,
		BatchSize:            body.BatchSize,
	}
	if mode != "" {
		opts.Mode = &mode
	}
	if body.PinnedModel != "" || mode == string(domain.AIModeAuto) || mode == string(domain.AIModeOfflineLocalOnly) || body.Spec != "" {
		opts.PinnedModel = &pinned
	}
	if sc := strings.TrimSpace(body.ModelScope); sc != "" {
		opts.ModelScope = &sc
	}
	if ex := strings.TrimSpace(body.ExecutionMode); ex != "" {
		opts.ExecutionMode = &ex
	}
	if opts.Mode == nil && opts.PinnedModel == nil && opts.ForceCheapForTrivial == nil && opts.ModelScope == nil && opts.ExecutionMode == nil && opts.BatchSize == nil {
		writeError(w, http.StatusBadRequest, "missing_spec", "at least one AI selection field is required")
		return
	}
	updated, err := s.svc.SelectAIOptions(r.Context(), s.userSlug(r), opts)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, updated)
}

func (s *Server) handleToggleProvider(w http.ResponseWriter, r *http.Request) {
	body, ok := decodeJSONBody[struct {
		Provider string `json:"provider"`
		Enabled  *bool  `json:"enabled"`
	}](w, r)
	if !ok {
		return
	}
	if strings.TrimSpace(body.Provider) == "" || body.Enabled == nil {
		writeError(w, http.StatusBadRequest, "invalid_request", "provider and enabled are required")
		return
	}
	updated, err := s.svc.SetProviderEnabled(r.Context(), s.userSlug(r), body.Provider, *body.Enabled)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"providers": updated})
}

func (s *Server) handleResetProviderQuota(w http.ResponseWriter, r *http.Request) {
	body, ok := decodeJSONBody[struct {
		Provider string `json:"provider"`
	}](w, r)
	if !ok {
		return
	}
	if err := s.svc.ResetProviderQuota(r.Context(), s.userSlug(r), body.Provider); err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"reset":    true,
		"provider": strings.TrimSpace(body.Provider),
	})
}

func (s *Server) handleCancelRun(w http.ResponseWriter, r *http.Request) {
	user := s.userSlug(r)
	s.runMu.Lock()
	cancel, active := s.activeRuns[user]
	s.runMu.Unlock()
	if !active || cancel == nil {
		writeJSON(w, http.StatusOK, map[string]any{
			"cancelled": false,
			"active":    false,
		})
		return
	}
	cancel()
	s.hub.Emit(app.Event{
		Kind:      app.EventWarning,
		Stage:     "run",
		Message:   "batch run cancelled by user",
		UserSlug:  user,
		Timestamp: time.Now().UTC(),
		Data:      map[string]any{"phase": "cancelled", "operation": "run"},
	})
	writeJSON(w, http.StatusOK, map[string]any{
		"cancelled": true,
		"active":    true,
	})
}

func (s *Server) handleListLogCategories(w http.ResponseWriter, r *http.Request) {
	cats, err := s.svc.ListLogCategories(s.userSlug(r))
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"log_level":  s.svc.LogLevel(),
		"categories": cats,
	})
}

func (s *Server) handleListLogRuns(w http.ResponseWriter, r *http.Request) {
	category := strings.TrimSpace(r.URL.Query().Get("category"))
	status := strings.TrimSpace(r.URL.Query().Get("status"))
	limit := 50
	if lv := strings.TrimSpace(r.URL.Query().Get("limit")); lv != "" {
		n, err := strconv.Atoi(lv)
		if err != nil || n < 0 {
			writeError(w, http.StatusBadRequest, "invalid_limit", "limit must be a non-negative integer")
			return
		}
		limit = n
	}
	runs, err := s.svc.ListLogRuns(s.userSlug(r), category, status, limit)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"runs": runs})
}

func (s *Server) handleGetLogRun(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	limit := 500
	if lv := strings.TrimSpace(q.Get("limit")); lv != "" {
		n, err := strconv.Atoi(lv)
		if err != nil || n < 0 {
			writeError(w, http.StatusBadRequest, "invalid_limit", "limit must be a non-negative integer")
			return
		}
		limit = n
	}
	detail, err := s.svc.GetLogRun(
		s.userSlug(r),
		r.PathValue("run_id"),
		q.Get("level"),
		q.Get("stage"),
		q.Get("q"),
		limit,
	)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, detail)
}

// Background operation budgets. AI-backed steps allow up to a few minutes per
// model attempt, so mining, collection (which may auto-mine), and batch runs
// need far longer than pure HTTP polling. Users can still cancel at any time.
const (
	collectOpTimeout     = 30 * time.Minute
	miningOpTimeout      = 30 * time.Minute
	discoverOpTimeout    = 20 * time.Minute
	discoverWebOpTimeout = 10 * time.Minute
	evaluateOpTimeout    = 20 * time.Minute
	runOpTimeout         = 60 * time.Minute
)

func (s *Server) startAsyncOp(w http.ResponseWriter, r *http.Request, op, stage, user string, timeout time.Duration, fn func(context.Context) error) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), timeout)
	opID, regErr := s.registerOp(op, stage, user, true, cancel)
	if regErr != nil {
		cancel()
		writeError(w, http.StatusConflict, "op_in_progress", regErr.Error())
		return
	}
	s.runWG.Add(1)
	go func() {
		defer s.runWG.Done()
		defer s.unregisterOp(opID)
		defer cancel()
		if err := fn(ctx); err != nil {
			phase := "error"
			msg := fmt.Sprintf("%s failed: %v", op, err)
			if errors.Is(err, context.Canceled) || ctx.Err() == context.Canceled {
				phase = "cancelled"
				msg = fmt.Sprintf("%s cancelled by user", op)
			}
			s.hub.Emit(app.Event{
				Kind:      app.EventWarning,
				Stage:     stage,
				Message:   msg,
				UserSlug:  user,
				Timestamp: time.Now().UTC(),
				Data:      map[string]any{"phase": phase, "operation": op, "op_id": opID, "error": err.Error()},
			})
		}
	}()
	writeJSON(w, http.StatusAccepted, map[string]any{
		"started":   true,
		"op_id":     opID,
		"operation": op,
		"user_slug": user,
	})
}

func (s *Server) withTrackedOp(parent context.Context, op, stage, user string) (context.Context, func()) {
	ctx, cancel := context.WithCancel(parent)
	opID, regErr := s.registerOp(op, stage, user, false, cancel)
	if regErr != nil {
		opID = ""
	}
	return ctx, func() {
		s.unregisterOp(opID)
		cancel()
	}
}

func (s *Server) handleAIStats(w http.ResponseWriter, r *http.Request) {
	stats, err := s.svc.GetAIStats(r.Context(), s.userSlug(r))
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, stats)
}

func (s *Server) handleTestProviders(w http.ResponseWriter, r *http.Request) {
	ctx, done := s.withTrackedOp(r.Context(), "providers_test", "providers", s.userSlug(r))
	defer done()
	res, err := s.svc.TestProviders(ctx, s.userSlug(r))
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"results": res})
}

func (s *Server) handleBenchProviders(w http.ResponseWriter, r *http.Request) {
	ctx, done := s.withTrackedOp(r.Context(), "providers_bench", "providers", s.userSlug(r))
	defer done()
	res, err := s.svc.BenchProviders(ctx, s.userSlug(r))
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"results": res})
}

func (s *Server) handleInit(w http.ResponseWriter, r *http.Request) {
	body, ok := decodeJSONBody[struct {
		Name string `json:"name"`
	}](w, r)
	if !ok {
		return
	}
	target := s.userSlug(r)
	if strings.TrimSpace(body.Name) != "" {
		validated, err := workspace.ValidateUserSlug(body.Name)
		if err != nil {
			writeDomainError(w, err)
			return
		}
		target = validated
	}
	res, err := s.svc.InitWorkspace(r.Context(), target)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleKBInit(w http.ResponseWriter, r *http.Request) {
	files, err := s.svc.InitKB(s.userSlug(r))
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"files": files})
}

func (s *Server) handleKBCollect(w http.ResponseWriter, r *http.Request) {
	body, ok := decodeJSONBody[struct {
		Async bool `json:"async"`
	}](w, r)
	if !ok {
		return
	}
	user := s.userSlug(r)
	if body.Async {
		s.startAsyncOp(w, r, "collect", "collect", user, collectOpTimeout, func(ctx context.Context) error {
			_, err := s.svc.CollectKB(ctx, user)
			if err != nil {
				return fmt.Errorf("collect kb: %w", err)
			}
			return nil
		})
		return
	}
	ctx, done := s.withTrackedOp(r.Context(), "collect", "collect", user)
	defer done()
	sum, err := s.svc.CollectKB(ctx, user)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, sum)
}

func (s *Server) handleKBLint(w http.ResponseWriter, r *http.Request) {
	rep, err := s.svc.LintKB(r.Context(), s.userSlug(r))
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, rep)
}

func (s *Server) handleKBListFiles(w http.ResponseWriter, r *http.Request) {
	files, err := s.svc.ListKBFiles(r.Context(), s.userSlug(r))
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"files": files})
}

func (s *Server) handleKBReadFile(w http.ResponseWriter, r *http.Request) {
	relPath := strings.TrimSpace(r.URL.Query().Get("path"))
	if relPath == "" {
		writeError(w, http.StatusBadRequest, "missing_path", "path query parameter is required")
		return
	}
	file, err := s.svc.ReadKBFile(r.Context(), s.userSlug(r), relPath)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, file)
}

func (s *Server) handleKBIdentitySummary(w http.ResponseWriter, r *http.Request) {
	sum, err := s.svc.GetKBIdentitySummary(r.Context(), s.userSlug(r))
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, sum)
}

func (s *Server) handleWorkspaceSettings(w http.ResponseWriter, r *http.Request) {
	view, err := s.svc.GetWorkspaceSettings(s.userSlug(r))
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"settings": view})
}

func (s *Server) handleUpdateWorkspaceSettings(w http.ResponseWriter, r *http.Request) {
	patch, ok := decodeJSONBody[app.WorkspaceSettingsPatch](w, r)
	if !ok {
		return
	}
	view, err := s.svc.UpdateWorkspaceSettings(r.Context(), s.userSlug(r), patch)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"settings": view})
}

func (s *Server) handleKBImport(w http.ResponseWriter, r *http.Request) {
	res, err := s.svc.ImportKB(s.userSlug(r))
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleKBReset(w http.ResponseWriter, r *http.Request) {
	body, ok := decodeJSONBody[struct {
		WipeKB bool `json:"wipe_kb"`
	}](w, r)
	if !ok {
		return
	}
	if err := s.svc.ResetKB(r.Context(), s.userSlug(r), body.WipeKB); err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"reset": true, "wipe_kb": body.WipeKB})
}

func (s *Server) handleKBListStaged(w http.ResponseWriter, r *http.Request) {
	files, err := s.svc.ListStagedKB(s.userSlug(r))
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"files": files})
}

func (s *Server) handleKBStageFile(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, maxZipUploadBytes)
	var relName string
	var reader io.Reader
	if isMultipartForm(r) {
		if err := r.ParseMultipartForm(8 << 20); err != nil {
			if isMaxBytesErr(err) {
				writeError(w, http.StatusRequestEntityTooLarge, "payload_too_large", "upload exceeds maximum allowed size")
				return
			}
			writeError(w, http.StatusBadRequest, "invalid_multipart", err.Error())
			return
		}
		if r.MultipartForm != nil {
			defer func() {
				if rmErr := r.MultipartForm.RemoveAll(); rmErr != nil {
					return
				}
			}()
		}
		file, hdr, err := r.FormFile("file")
		if err != nil {
			writeError(w, http.StatusBadRequest, "missing_file", "multipart field 'file' required")
			return
		}
		defer func() {
			if cErr := file.Close(); cErr != nil {
				return
			}
		}()
		relName = strings.TrimSpace(r.FormValue("name"))
		if relName == "" {
			relName = hdr.Filename
		}
		reader = file
	} else {
		relName = strings.TrimSpace(r.URL.Query().Get("name"))
		if relName == "" {
			writeError(w, http.StatusBadRequest, "missing_name", "query param 'name' required for raw upload")
			return
		}
		reader = r.Body
	}
	saved, err := s.svc.StageKBFile(r.Context(), s.userSlug(r), relName, reader)
	if err != nil {
		if isMaxBytesErr(err) {
			writeError(w, http.StatusRequestEntityTooLarge, "payload_too_large", "upload exceeds maximum allowed size")
			return
		}
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"staged": saved})
}

func (s *Server) handleKBRemoveStaged(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if err := s.svc.RemoveStagedKBFile(s.userSlug(r), name); err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"removed": name})
}

func (s *Server) handleKBCommitStaged(w http.ResponseWriter, r *http.Request) {
	ctx, done := s.withTrackedOp(r.Context(), "collect", "collect", s.userSlug(r))
	defer done()
	moved, sum, err := s.svc.CommitStagedKB(ctx, s.userSlug(r))
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"files": moved, "summary": sum})
}

func (s *Server) handleKBUploadZip(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, maxZipUploadBytes)
	var src io.Reader = r.Body
	if isMultipartForm(r) {
		if err := r.ParseMultipartForm(8 << 20); err != nil {
			if isMaxBytesErr(err) {
				writeError(w, http.StatusRequestEntityTooLarge, "payload_too_large", "upload exceeds maximum allowed size")
				return
			}
			writeError(w, http.StatusBadRequest, "invalid_multipart", err.Error())
			return
		}
		if r.MultipartForm != nil {
			defer func() {
				if rmErr := r.MultipartForm.RemoveAll(); rmErr != nil {
					return
				}
			}()
		}
		file, _, err := r.FormFile("file")
		if err != nil {
			writeError(w, http.StatusBadRequest, "missing_file", "multipart field 'file' required")
			return
		}
		defer func() {
			if cErr := file.Close(); cErr != nil {
				return
			}
		}()
		src = file
	}

	tmp, err := os.CreateTemp("", "jobmate-kb-upload-*.zip")
	if err != nil {
		writeError(w, http.StatusInternalServerError, "temp_file_failed", err.Error())
		return
	}
	tmpPath := tmp.Name()
	defer func() {
		if rmErr := os.Remove(tmpPath); rmErr != nil {
			return
		}
	}()
	if _, err := io.Copy(tmp, src); err != nil {
		if cErr := tmp.Close(); cErr != nil {
			err = errors.Join(err, cErr)
		}
		if isMaxBytesErr(err) {
			writeError(w, http.StatusRequestEntityTooLarge, "payload_too_large", "upload exceeds maximum allowed size")
			return
		}
		writeError(w, http.StatusBadRequest, "upload_read_failed", err.Error())
		return
	}
	if err := tmp.Close(); err != nil {
		writeError(w, http.StatusInternalServerError, "temp_close_failed", err.Error())
		return
	}

	ctx, done := s.withTrackedOp(r.Context(), "collect", "collect", s.userSlug(r))
	defer done()
	written, sum, err := s.svc.UploadKBZip(ctx, s.userSlug(r), tmpPath)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"files": written, "summary": sum})
}

func (s *Server) handleAddFact(w http.ResponseWriter, r *http.Request) {
	body, ok := decodeJSONBody[struct {
		Text      string `json:"text"`
		Confirmed *bool  `json:"confirmed"`
	}](w, r)
	if !ok {
		return
	}
	if strings.TrimSpace(body.Text) == "" {
		writeError(w, http.StatusBadRequest, "missing_text", "fact text is required")
		return
	}
	confirmed := true
	if body.Confirmed != nil {
		confirmed = *body.Confirmed
	}
	res, err := s.svc.AddFact(r.Context(), s.userSlug(r), body.Text, confirmed)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleListQuestions(w http.ResponseWriter, r *http.Request) {
	onlyOpen := r.URL.Query().Get("all") != "1"
	qs, err := s.svc.ListPendingQuestions(r.Context(), s.userSlug(r), onlyOpen)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"questions": qs})
}

func (s *Server) handleAnswerQuestion(w http.ResponseWriter, r *http.Request) {
	body, ok := decodeJSONBody[struct {
		Answer    string `json:"answer"`
		Confirmed *bool  `json:"confirmed"`
	}](w, r)
	if !ok {
		return
	}
	confirmed := true
	if body.Confirmed != nil {
		confirmed = *body.Confirmed
	}
	q, err := s.svc.AnswerQuestion(r.Context(), s.userSlug(r), r.PathValue("id"), body.Answer, confirmed)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, q)
}

func (s *Server) handleMinePortfolio(w http.ResponseWriter, r *http.Request) {
	body, ok := decodeJSONBody[struct {
		Projects *bool `json:"projects"`
		Problems *bool `json:"problems"`
		Async    bool  `json:"async"`
	}](w, r)
	if !ok {
		return
	}
	mineProj, mineProb := true, true
	if body.Projects != nil {
		mineProj = *body.Projects
	}
	if body.Problems != nil {
		mineProb = *body.Problems
	}
	user := s.userSlug(r)
	if body.Async {
		s.startAsyncOp(w, r, "portfolio_mine", "mining", user, miningOpTimeout, func(ctx context.Context) error {
			sum, err := s.svc.MinePortfolio(ctx, user, mineProj, mineProb)
			if err != nil {
				return fmt.Errorf("mine portfolio: %w", err)
			}
			s.hub.Emit(app.Event{
				Kind:      app.EventProgress,
				Stage:     "mining",
				Message:   mineDoneMessage(sum),
				UserSlug:  user,
				Timestamp: time.Now().UTC(),
				Data: map[string]any{
					"phase":            "done",
					"projects_added":   sum.ProjectsAdded,
					"problems_added":   sum.ProblemsAdded,
					"projects_removed": sum.ProjectsRemoved,
					"warnings":         len(sum.Warnings),
				},
			})
			return nil
		})
		return
	}
	ctx, done := s.withTrackedOp(r.Context(), "portfolio_mine", "mining", user)
	defer done()
	sum, err := s.svc.MinePortfolio(ctx, user, mineProj, mineProb)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, sum)
}

func mineDoneMessage(sum app.MineSummary) string {
	msg := fmt.Sprintf("mining done: %d projects, %d problems added", sum.ProjectsAdded, sum.ProblemsAdded)
	if sum.ProjectsRemoved > 0 {
		msg += fmt.Sprintf(", %d low-value projects removed", sum.ProjectsRemoved)
	}
	if n := len(sum.Warnings); n > 0 {
		msg += fmt.Sprintf(" (%d warnings, see Live Log)", n)
	}
	return msg
}

func (s *Server) handleListProjects(w http.ResponseWriter, r *http.Request) {
	list, err := s.svc.ListProudProjects(r.Context(), s.userSlug(r))
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"projects": list})
}

func (s *Server) handleAddProject(w http.ResponseWriter, r *http.Request) {
	p, ok := decodeJSONBody[domain.ProudProject](w, r)
	if !ok {
		return
	}
	created, err := s.svc.AddProudProject(r.Context(), s.userSlug(r), p)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, created)
}

func (s *Server) handleEditProject(w http.ResponseWriter, r *http.Request) {
	patch, ok := decodeJSONBody[app.ProjectPatch](w, r)
	if !ok {
		return
	}
	updated, err := s.svc.EditProudProject(r.Context(), s.userSlug(r), r.PathValue("id"), patch)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, updated)
}

func (s *Server) handleRemoveProject(w http.ResponseWriter, r *http.Request) {
	removed, err := s.svc.RemoveProudProject(r.Context(), s.userSlug(r), r.PathValue("id"))
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, removed)
}

func (s *Server) handleListProblems(w http.ResponseWriter, r *http.Request) {
	list, err := s.svc.ListSolvedProblems(r.Context(), s.userSlug(r))
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"problems": list})
}

func (s *Server) handleAddProblem(w http.ResponseWriter, r *http.Request) {
	p, ok := decodeJSONBody[domain.SolvedProblem](w, r)
	if !ok {
		return
	}
	created, err := s.svc.AddSolvedProblem(r.Context(), s.userSlug(r), p)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, created)
}

func (s *Server) handleEditProblem(w http.ResponseWriter, r *http.Request) {
	patch, ok := decodeJSONBody[app.ProblemPatch](w, r)
	if !ok {
		return
	}
	updated, err := s.svc.EditSolvedProblem(r.Context(), s.userSlug(r), r.PathValue("id"), patch)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, updated)
}

func (s *Server) handleRemoveProblem(w http.ResponseWriter, r *http.Request) {
	removed, err := s.svc.RemoveSolvedProblem(r.Context(), s.userSlug(r), r.PathValue("id"))
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, removed)
}

type lazyExportWriter struct {
	w       http.ResponseWriter
	ct      string
	disp    string
	started bool
}

func (lw *lazyExportWriter) Write(p []byte) (int, error) {
	if !lw.started {
		lw.w.Header().Set("Content-Type", lw.ct)
		lw.w.Header().Set("Content-Disposition", lw.disp)
		lw.w.Header().Set("Cache-Control", "no-store")
		lw.started = true
	}
	n, err := lw.w.Write(p)
	if err != nil {
		return n, fmt.Errorf("write export stream: %w", err)
	}
	return n, nil
}

func (s *Server) handleDBExport(w http.ResponseWriter, r *http.Request) {
	format := strings.TrimSpace(r.URL.Query().Get("format"))
	if format == "" {
		format = "tar.zst"
	}
	if format != "tar.zst" && format != "json" {
		writeError(w, http.StatusBadRequest, "invalid_format", "format must be tar.zst or json")
		return
	}
	user := s.userSlug(r)
	ext := "tar.zst"
	ct := "application/zstd"
	if format == "json" {
		ext = "json"
		ct = "application/json; charset=utf-8"
	}
	lw := &lazyExportWriter{
		w:    w,
		ct:   ct,
		disp: fmt.Sprintf(`attachment; filename="jobmate-%s.%s"`, user, ext),
	}
	if _, err := s.svc.ExportDB(r.Context(), user, format, lw); err != nil {
		if !lw.started {
			writeDomainError(w, err)
			return
		}
		s.hub.Emit(app.Event{
			Kind:      app.EventWarning,
			Stage:     "db_export",
			Message:   err.Error(),
			UserSlug:  user,
			Timestamp: time.Now().UTC(),
		})
	}
}

func (s *Server) handleDBImport(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, maxDBImportBytes)
	format := strings.TrimSpace(r.URL.Query().Get("format"))
	if format == "" {
		format = "tar.zst"
	}
	mode := strings.TrimSpace(r.URL.Query().Get("mode"))
	if mode == "" {
		mode = "merge"
	}
	var src io.Reader = r.Body
	if isMultipartForm(r) {
		if err := r.ParseMultipartForm(16 << 20); err != nil {
			if isMaxBytesErr(err) {
				writeError(w, http.StatusRequestEntityTooLarge, "payload_too_large", "backup upload exceeds maximum allowed size")
				return
			}
			writeError(w, http.StatusBadRequest, "invalid_multipart", err.Error())
			return
		}
		if r.MultipartForm != nil {
			defer func() {
				if rmErr := r.MultipartForm.RemoveAll(); rmErr != nil {
					return
				}
			}()
		}
		file, _, err := r.FormFile("file")
		if err != nil {
			writeError(w, http.StatusBadRequest, "missing_file", "multipart field 'file' required")
			return
		}
		defer func() {
			if cErr := file.Close(); cErr != nil {
				return
			}
		}()
		src = file
	}
	sum, err := s.svc.ImportDB(r.Context(), s.userSlug(r), format, mode, src)
	if err != nil {
		if isMaxBytesErr(err) {
			writeError(w, http.StatusRequestEntityTooLarge, "payload_too_large", "backup upload exceeds maximum allowed size")
			return
		}
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, sum)
}

func (s *Server) handleListSources(w http.ResponseWriter, r *http.Request) {
	list, err := s.svc.ListSources(r.Context(), s.userSlug(r), r.URL.Query().Get("status"))
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"sources": list})
}

func (s *Server) handleAddSource(w http.ResponseWriter, r *http.Request) {
	body, ok := decodeJSONBody[struct {
		URL     string `json:"url"`
		Name    string `json:"name"`
		Adapter string `json:"adapter"`
		Origin  string `json:"origin"`
	}](w, r)
	if !ok {
		return
	}
	if strings.TrimSpace(body.URL) == "" {
		writeError(w, http.StatusBadRequest, "missing_url", "source url is required")
		return
	}
	src, err := s.svc.AddSource(r.Context(), s.userSlug(r), body.URL, app.SourceAddOptions{
		Name:    body.Name,
		Adapter: body.Adapter,
		Origin:  body.Origin,
	})
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, src)
}

func (s *Server) handleResumeSource(w http.ResponseWriter, r *http.Request) {
	body, ok := decodeJSONBody[struct {
		SourceID string `json:"source_id"`
	}](w, r)
	if !ok {
		return
	}
	if strings.TrimSpace(body.SourceID) == "" {
		writeError(w, http.StatusBadRequest, "missing_source_id", "source_id is required")
		return
	}
	rec, err := s.svc.ResumeSource(r.Context(), s.userSlug(r), body.SourceID)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, rec)
}

func (s *Server) handleTestSource(w http.ResponseWriter, r *http.Request) {
	body, ok := decodeJSONBody[struct {
		IDOrURL string `json:"id_or_url"`
	}](w, r)
	if !ok {
		return
	}
	if strings.TrimSpace(body.IDOrURL) == "" {
		writeError(w, http.StatusBadRequest, "missing_id_or_url", "source id_or_url is required")
		return
	}
	ctx, done := s.withTrackedOp(r.Context(), "source_test", "discover", s.userSlug(r))
	defer done()
	res, err := s.svc.TestSource(ctx, s.userSlug(r), strings.TrimSpace(body.IDOrURL))
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleDiscoverWeb(w http.ResponseWriter, r *http.Request) {
	body, ok := decodeJSONBody[struct {
		Force         bool     `json:"force"`
		PruneOnly     bool     `json:"prune_only"`
		Queries       []string `json:"queries"`
		MaxCandidates int      `json:"max_candidates"`
		Async         bool     `json:"async"`
	}](w, r)
	if !ok {
		return
	}
	user := s.userSlug(r)
	opts := app.DiscoverWebOptions{
		Force:         body.Force,
		PruneOnly:     body.PruneOnly,
		Queries:       body.Queries,
		MaxCandidates: body.MaxCandidates,
	}
	if body.Async {
		s.startAsyncOp(w, r, "discover_web", "discover", user, discoverWebOpTimeout, func(ctx context.Context) error {
			rep, err := s.svc.DiscoverWebSources(ctx, user, opts)
			if err != nil {
				return fmt.Errorf("discover web sources: %w", err)
			}
			s.hub.Emit(app.Event{
				Kind:      app.EventProgress,
				Stage:     "discover",
				Message:   fmt.Sprintf("web discovery done: %d candidates, %d promoted, %d rejected, %d pruned", rep.CandidatesFound, len(rep.Promoted), len(rep.Rejected), len(rep.Pruned)),
				UserSlug:  user,
				Timestamp: time.Now().UTC(),
				Data: map[string]any{
					"phase":            "done",
					"operation":        "discover_web",
					"candidates_found": rep.CandidatesFound,
					"promoted_count":   len(rep.Promoted),
					"rejected_count":   len(rep.Rejected),
					"pruned_count":     len(rep.Pruned),
				},
			})
			return nil
		})
		return
	}
	ctx, done := s.withTrackedOp(r.Context(), "discover_web", "discover", user)
	defer done()
	rep, err := s.svc.DiscoverWebSources(ctx, user, opts)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, rep)
}

func (s *Server) handlePullPacks(w http.ResponseWriter, r *http.Request) {
	body, ok := decodeJSONBody[struct {
		URL      string `json:"url"`
		FilePath string `json:"file_path"`
	}](w, r)
	if !ok {
		return
	}
	res, err := s.svc.PullRegistryPacks(r.Context(), s.userSlug(r), app.PullPacksOptions{
		URL:                     body.URL,
		FilePath:                body.FilePath,
		ConfineFileToStatePacks: true,
	})
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleDiscover(w http.ResponseWriter, r *http.Request) {
	body, ok := decodeJSONBody[struct {
		SourceIDs  []string `json:"source_ids"`
		Limit      int      `json:"limit"`
		MaxSources int      `json:"max_sources"`
		NoSnowball bool     `json:"no_snowball"`
		NoRefresh  bool     `json:"no_refresh"`
		Force      bool     `json:"force"`
		Async      bool     `json:"async"`
	}](w, r)
	if !ok {
		return
	}
	user := s.userSlug(r)
	opts := app.DiscoverOptions{
		SourceIDs:  body.SourceIDs,
		Limit:      body.Limit,
		MaxSources: body.MaxSources,
		NoSnowball: body.NoSnowball,
		NoRefresh:  body.NoRefresh,
		Force:      body.Force,
	}
	if body.Async {
		s.startAsyncOp(w, r, "discover", "discover", user, discoverOpTimeout, func(ctx context.Context) error {
			if _, err := s.svc.DiscoverJobs(ctx, user, opts); err != nil {
				return fmt.Errorf("discover jobs: %w", err)
			}
			return nil
		})
		return
	}
	ctx, done := s.withTrackedOp(r.Context(), "discover", "discover", user)
	defer done()
	res, err := s.svc.DiscoverJobs(ctx, user, opts)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleEvaluate(w http.ResponseWriter, r *http.Request) {
	body, ok := decodeJSONBody[struct {
		Limit int  `json:"limit"`
		Async bool `json:"async"`
	}](w, r)
	if !ok {
		return
	}
	user := s.userSlug(r)
	opts := app.EvaluateOptions{
		Limit: body.Limit,
	}
	if body.Async {
		s.startAsyncOp(w, r, "evaluate", "evaluate", user, evaluateOpTimeout, func(ctx context.Context) error {
			if _, err := s.svc.EvaluateJobs(ctx, user, opts); err != nil {
				return fmt.Errorf("evaluate jobs: %w", err)
			}
			return nil
		})
		return
	}
	ctx, done := s.withTrackedOp(r.Context(), "evaluate", "evaluate", user)
	defer done()
	res, err := s.svc.EvaluateJobs(ctx, user, opts)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleListJobs(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	var minScore float64
	if ms := strings.TrimSpace(q.Get("min_score")); ms != "" {
		v, err := strconv.ParseFloat(ms, 64)
		if err != nil {
			writeError(w, http.StatusBadRequest, "invalid_min_score", "min_score must be numeric")
			return
		}
		minScore = v
	}
	limit := 200
	if lv := strings.TrimSpace(q.Get("limit")); lv != "" {
		v, err := strconv.Atoi(lv)
		if err != nil {
			writeError(w, http.StatusBadRequest, "invalid_limit", "limit must be an integer")
			return
		}
		limit = v
	}
	items, err := s.svc.ListJobs(r.Context(), s.userSlug(r), app.JobListFilter{
		Query:       q.Get("q"),
		Eligibility: q.Get("eligibility"),
		MinScore:    minScore,
		OnlyScam:    q.Get("scam") == "1" || q.Get("scam") == "true",
		OnlyAgency:  q.Get("agency") == "1" || q.Get("agency") == "true",
		Limit:       limit,
	})
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"jobs": items})
}

func (s *Server) handleWhyJob(w http.ResponseWriter, r *http.Request) {
	idOrURL := strings.TrimSpace(r.URL.Query().Get("id"))
	if idOrURL == "" {
		writeError(w, http.StatusBadRequest, "missing_id", "query param 'id' required")
		return
	}
	res, err := s.svc.ExplainJob(r.Context(), s.userSlug(r), idOrURL)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleDigest(w http.ResponseWriter, r *http.Request) {
	topN := 10
	if v := strings.TrimSpace(r.URL.Query().Get("top")); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil {
			writeError(w, http.StatusBadRequest, "invalid_top", "top must be an integer")
			return
		}
		topN = n
	}
	dig, err := s.svc.BuildDigest(r.Context(), s.userSlug(r), topN)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, dig)
}

func (s *Server) handleResearchCompany(w http.ResponseWriter, r *http.Request) {
	body, ok := decodeJSONBody[struct {
		Company       string `json:"company"`
		ForceRefresh  bool   `json:"force_refresh"`
		AmbiguousElig bool   `json:"ambiguous_elig"`
	}](w, r)
	if !ok {
		return
	}
	if strings.TrimSpace(body.Company) == "" {
		writeError(w, http.StatusBadRequest, "missing_company", "company name is required")
		return
	}
	ctx, done := s.withTrackedOp(r.Context(), "research", "research", s.userSlug(r))
	defer done()
	res, err := s.svc.ResearchCompany(ctx, s.userSlug(r), strings.TrimSpace(body.Company), app.ResearchOptions{
		ForceRefresh:  body.ForceRefresh,
		AmbiguousElig: body.AmbiguousElig,
	})
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleInspectForm(w http.ResponseWriter, r *http.Request) {
	body, ok := decodeJSONBody[struct {
		URL          string `json:"url"`
		JobID        string `json:"job_id"`
		ForceRefresh bool   `json:"force_refresh"`
		CanaryOnly   bool   `json:"canary_only"`
		NoBrowser    bool   `json:"no_browser"`
	}](w, r)
	if !ok {
		return
	}
	if strings.TrimSpace(body.URL) == "" {
		writeError(w, http.StatusBadRequest, "missing_url", "form url is required")
		return
	}
	ctx, done := s.withTrackedOp(r.Context(), "form_inspect", "form_inspect", s.userSlug(r))
	defer done()
	res, err := s.svc.InspectForm(ctx, s.userSlug(r), strings.TrimSpace(body.URL), app.FormInspectOptions{
		JobID:        strings.TrimSpace(body.JobID),
		ForceRefresh: body.ForceRefresh,
		CanaryOnly:   body.CanaryOnly,
		NoBrowser:    body.NoBrowser,
	})
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleProcessJob(w http.ResponseWriter, r *http.Request) {
	body, ok := decodeJSONBody[struct {
		URL           string `json:"url"`
		OfflineLinks  bool   `json:"offline_links"`
		Deterministic bool   `json:"deterministic"`
	}](w, r)
	if !ok {
		return
	}
	if strings.TrimSpace(body.URL) == "" {
		writeError(w, http.StatusBadRequest, "missing_url", "job url is required")
		return
	}
	ctx, done := s.withTrackedOp(r.Context(), "job", "job", s.userSlug(r))
	defer done()
	res, err := s.svc.ProcessJobURL(ctx, s.userSlug(r), body.URL, app.JobOptions{
		OfflineLinks:      body.OfflineLinks,
		DeterministicOnly: body.Deterministic,
	})
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleRunBatch(w http.ResponseWriter, r *http.Request) {
	body, ok := decodeJSONBody[struct {
		ApplyMode  string   `json:"apply_mode"`
		URLs       []string `json:"urls"`
		Unattended *bool    `json:"unattended"`
		Async      bool     `json:"async"`
	}](w, r)
	if !ok {
		return
	}
	user := s.userSlug(r)
	wsSettings, wsErr := s.svc.GetWorkspaceSettings(user)
	if wsErr != nil {
		wsSettings = app.WorkspaceSettingsView{}
	}
	mode := domain.ApplyMode(strings.TrimSpace(body.ApplyMode))
	if mode == "" {
		if wsSettings.ApplyMode != "" {
			mode = domain.ApplyMode(wsSettings.ApplyMode)
		} else {
			mode = domain.ApplyModePrepareOnly
		}
	}
	switch mode {
	case domain.ApplyModePrepareOnly, domain.ApplyModeConfirmEach:
	case domain.ApplyModeFullAuto:
		loopbackConfigOptIn := IsLoopbackHost(s.cfg.Host) && wsSettings.ApplyMode == string(domain.ApplyModeFullAuto)
		if !s.cfg.AllowFullAuto && !loopbackConfigOptIn {
			writeError(w, http.StatusForbidden, "full_auto_disabled", "full_auto mode requires explicit server opt-in (--allow-full-auto / JOBMATE_ALLOW_FULL_AUTO=1) or loopback config.toml apply_mode=full_auto")
			return
		}
	default:
		writeError(w, http.StatusBadRequest, "invalid_apply_mode", fmt.Sprintf("unknown apply_mode %q", mode))
		return
	}

	unattended := true
	if body.Unattended != nil {
		unattended = *body.Unattended
	}
	var targets []app.BatchTarget
	for _, rawURL := range body.URLs {
		if u := strings.TrimSpace(rawURL); u != "" {
			targets = append(targets, app.BatchTarget{ApplyURL: u})
		}
	}
	opts := app.RunBatchOptions{
		Targets:    targets,
		Unattended: unattended,
		ApplyMode:  mode,
		Events:     s.hub,
	}

	s.runMu.Lock()
	if _, running := s.activeRuns[user]; running {
		s.runMu.Unlock()
		writeError(w, http.StatusConflict, "run_in_progress", "a batch run is already executing for this workspace")
		return
	}
	baseCtx := r.Context()
	if body.Async {
		baseCtx = context.WithoutCancel(baseCtx)
	}
	ctx, cancel := context.WithTimeout(baseCtx, runOpTimeout)
	opID, regErr := s.registerOp("run", "run", user, body.Async, cancel)
	if regErr != nil {
		s.runMu.Unlock()
		cancel()
		writeError(w, http.StatusConflict, "run_in_progress", regErr.Error())
		return
	}
	if s.activeRuns == nil {
		s.activeRuns = make(map[string]context.CancelFunc)
	}
	s.activeRuns[user] = cancel
	s.runWG.Add(1)
	s.runMu.Unlock()

	releaseRun := func() {
		s.unregisterOp(opID)
		cancel()
		s.runMu.Lock()
		delete(s.activeRuns, user)
		s.runMu.Unlock()
		s.runWG.Done()
	}

	if body.Async {
		go func() {
			defer releaseRun()
			if _, err := s.svc.RunBatch(ctx, user, opts); err != nil {
				phase := "error"
				msg := fmt.Sprintf("batch run failed: %v", err)
				if errors.Is(err, context.Canceled) || ctx.Err() == context.Canceled {
					phase = "cancelled"
					msg = "batch run cancelled by user"
				}
				s.hub.Emit(app.Event{
					Kind:      app.EventWarning,
					Stage:     "run",
					Message:   msg,
					UserSlug:  user,
					Timestamp: time.Now().UTC(),
					Data:      map[string]any{"phase": phase, "operation": "run", "op_id": opID, "error": err.Error()},
				})
			}
		}()
		writeJSON(w, http.StatusAccepted, map[string]any{"started": true, "op_id": opID, "apply_mode": mode, "user_slug": user})
		return
	}

	defer releaseRun()
	rep, err := s.svc.RunBatch(ctx, user, opts)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, rep)
}

func (s *Server) handleListApplications(w http.ResponseWriter, r *http.Request) {
	bucket := r.URL.Query().Get("bucket")
	apps, err := s.svc.ListApplications(r.Context(), s.userSlug(r), bucket)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"applications": apps})
}

func (s *Server) handleGetBundle(w http.ResponseWriter, r *http.Request) {
	details, err := s.svc.GetBundleDetails(r.Context(), s.userSlug(r), r.PathValue("slug"))
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, details)
}

func (s *Server) handleAuditBundle(w http.ResponseWriter, r *http.Request) {
	ctx, done := s.withTrackedOp(r.Context(), "audit", "deliverables", s.userSlug(r))
	defer done()
	offline := r.URL.Query().Get("offline_links") != "0"
	res, err := s.svc.AuditDeliverable(ctx, s.userSlug(r), r.PathValue("slug"), app.AuditOptions{
		OfflineLinks: offline,
	})
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleApproveBundle(w http.ResponseWriter, r *http.Request) {
	body, ok := decodeJSONBody[struct {
		Approve *bool `json:"approve"`
	}](w, r)
	if !ok {
		return
	}
	approve := true
	if body.Approve != nil {
		approve = *body.Approve
	}
	ctx, done := s.withTrackedOp(r.Context(), "approve", "deliverables", s.userSlug(r))
	defer done()
	out, err := s.svc.ApproveApplication(ctx, s.userSlug(r), r.PathValue("slug"), approve, nil)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handleMarkBundle(w http.ResponseWriter, r *http.Request) {
	body, ok := decodeJSONBody[struct {
		State string `json:"state"`
	}](w, r)
	if !ok {
		return
	}
	rec, err := s.svc.MarkApplicationState(r.Context(), s.userSlug(r), r.PathValue("slug"), domain.ApplicationState(strings.ToLower(strings.TrimSpace(body.State))))
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, rec)
}

func (s *Server) handleSaveBundleAnswers(w http.ResponseWriter, r *http.Request) {
	body, ok := decodeJSONBody[struct {
		Text  string `json:"text"`
		Model string `json:"model"`
	}](w, r)
	if !ok {
		return
	}
	cands, err := s.svc.SaveBundleAnswers(r.Context(), s.userSlug(r), r.PathValue("slug"), body.Model, body.Text)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"saved":            true,
		"learned_patterns": cands,
	})
}

func (s *Server) handleGeneratePrep(w http.ResponseWriter, r *http.Request) {
	ctx, done := s.withTrackedOp(r.Context(), "prep", "deliverables", s.userSlug(r))
	defer done()
	res, err := s.svc.GeneratePrep(ctx, s.userSlug(r), r.PathValue("slug"))
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func serveConfinedFile(w http.ResponseWriter, r *http.Request, absPath, ct string) {
	f, err := os.Open(absPath)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	defer func() {
		if cErr := f.Close(); cErr != nil {
			return
		}
	}()
	info, err := f.Stat()
	if err != nil {
		writeDomainError(w, err)
		return
	}
	w.Header().Set("Content-Type", ct)
	// ServeContent avoids http.ServeFile redirecting .../index.html to a directory URL.
	http.ServeContent(w, r, info.Name(), info.ModTime(), f)
}

func (s *Server) handleServeDeliverableFile(w http.ResponseWriter, r *http.Request) {
	relPath := r.PathValue("path")
	absPath, ct, err := s.svc.ResolveDeliverableFile(s.userSlug(r), r.PathValue("slug"), relPath)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	ext := strings.ToLower(filepath.Ext(absPath))
	switch ext {
	case ".html", ".htm", ".js":
		normRel := strings.ToLower(strings.TrimPrefix(strings.ReplaceAll(relPath, "\\", "/"), "/"))
		if normRel == "prep-app/index.html" {
			// Sandbox without allow-same-origin isolates the interactive tutorial to an opaque origin.
			w.Header().Set("Content-Security-Policy", "sandbox allow-scripts; default-src 'none'; script-src 'unsafe-inline'; style-src 'unsafe-inline'; img-src data:")
		} else {
			w.Header().Set("Content-Security-Policy", "sandbox; default-src 'none'; style-src 'unsafe-inline'; img-src data:")
		}
	}
	serveConfinedFile(w, r, absPath, ct)
}

func (s *Server) handleListReports(w http.ResponseWriter, r *http.Request) {
	reps, err := s.svc.ListReports(s.userSlug(r))
	if err != nil {
		if domain.IsKind(err, domain.ErrKindNotFound) {
			writeJSON(w, http.StatusOK, map[string]any{"reports": []app.RunReportPayload{}})
			return
		}
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"reports": reps})
}

func (s *Server) handleLastReport(w http.ResponseWriter, r *http.Request) {
	rep, err := s.svc.GetLastReport(s.userSlug(r))
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, rep)
}

func (s *Server) handleServeReportFile(w http.ResponseWriter, r *http.Request) {
	absPath, ct, err := s.svc.ResolveReportFile(s.userSlug(r), r.PathValue("name"))
	if err != nil {
		writeDomainError(w, err)
		return
	}
	serveConfinedFile(w, r, absPath, ct)
}
