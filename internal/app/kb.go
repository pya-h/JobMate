package app

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/pya-h/JobMate/internal/applog"
	"github.com/pya-h/JobMate/internal/compute"
	"github.com/pya-h/JobMate/internal/config"
	"github.com/pya-h/JobMate/internal/domain"
	"github.com/pya-h/JobMate/internal/kb"
	"github.com/pya-h/JobMate/internal/kb/miner"
	"github.com/pya-h/JobMate/internal/ports"
	"github.com/pya-h/JobMate/internal/store"
	"github.com/pya-h/JobMate/internal/store/backup"
	"github.com/pya-h/JobMate/internal/workspace"
)

const (
	dbSyncMarkerFile  = "db_synced.hash"
	workspaceLockName = "workspace"
	workspaceLockTTL  = 5 * time.Minute
)

type CollectSummary struct {
	UserSlug       string `json:"user_slug"`
	WarmLoad       bool   `json:"warm_load"`
	FilesScanned   int    `json:"files_scanned"`
	FilesRehashed  int    `json:"files_rehashed"`
	ChunksTotal    int    `json:"chunks_total"`
	ChunksReused   int    `json:"chunks_reused"`
	ChunksReparsed int    `json:"chunks_reparsed"`
	AnswerBankSync int    `json:"answer_bank_synced"`
	DurationMs     int64  `json:"duration_ms"`
	CompiledKBPath string `json:"compiled_kb_path"`
}

func (s *Service) resolveUserAndConfig(userSlug string) (workspace.Paths, config.Config, error) {
	ws, err := workspace.Resolve(s.getWorkspacesRoot(), userSlug)
	if err != nil {
		return workspace.Paths{}, config.Config{}, fmt.Errorf("resolve workspace: %w", err)
	}
	cfg := config.Default()
	_, statErr := os.Stat(ws.ConfigFile)
	if statErr == nil {
		loaded, err := config.Load(ws.ConfigFile)
		if err != nil {
			return workspace.Paths{}, config.Config{}, fmt.Errorf("load config: %w", err)
		}
		cfg = loaded
	} else if !os.IsNotExist(statErr) {
		return workspace.Paths{}, config.Config{}, fmt.Errorf("stat config: %w", statErr)
	}
	return ws, cfg, nil
}

func (s *Service) InitKB(userSlug string) ([]string, error) {
	ws, _, err := s.resolveUserAndConfig(userSlug)
	if err != nil {
		return nil, err
	}
	if err := ws.EnsureDirs(); err != nil {
		return nil, fmt.Errorf("ensure dirs: %w", err)
	}
	created, err := kb.InitTemplates(ws.KBDir)
	if err != nil {
		return nil, fmt.Errorf("init kb templates: %w", err)
	}
	return created, nil
}

func (s *Service) withWorkspaceLock(ctx context.Context, st ports.Store, userID int64, userSlug string, fn func() error) error {
	if st == nil {
		return fn()
	}
	holder := fmt.Sprintf("pid-%d-%d", os.Getpid(), time.Now().UnixNano())
	_, acquired, err := st.AcquireLock(ctx, userID, workspaceLockName, holder, workspaceLockTTL)
	if err != nil {
		return fmt.Errorf("acquire workspace lock: %w", err)
	}
	if !acquired {
		return domain.NewError(domain.ErrKindConflict, "app.Lock", "workspace is locked by another running operation", domain.ErrConflict)
	}

	stopRenew := make(chan struct{})
	var renewWG sync.WaitGroup
	renewWG.Add(1)
	go func() {
		defer renewWG.Done()
		ticker := time.NewTicker(workspaceLockTTL / 3)
		defer ticker.Stop()
		for {
			select {
			case <-stopRenew:
				return
			case <-ctx.Done():
				return
			case <-ticker.C:
				renewCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
				_, renewed, rErr := st.AcquireLock(renewCtx, userID, workspaceLockName, holder, workspaceLockTTL)
				cancel()
				if rErr != nil || !renewed {
					s.emitWarning("lock", userSlug, fmt.Sprintf("renew workspace lock failed (renewed=%t): %v", renewed, rErr))
					return
				}
			}
		}
	}()

	defer func() {
		close(stopRenew)
		renewWG.Wait()
		relCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if relErr := st.ReleaseLock(relCtx, userID, workspaceLockName, holder); relErr != nil {
			s.emitWarning("lock", userSlug, fmt.Sprintf("release workspace lock: %v", relErr))
		}
	}()
	return fn()
}

func (s *Service) CollectKB(ctx context.Context, userSlug string) (CollectSummary, error) {
	ctx, logRun := s.startProcessLog(ctx, userSlug, "collect", "Knowledge Base Collection")
	ws, cfg, err := s.resolveUserAndConfig(userSlug)
	if err != nil {
		logRun.Finish(err, "")
		return CollectSummary{}, err
	}
	st, owned, _, dbErr := s.openStoreIfAvailable(ctx, cfg)
	if dbErr != nil {
		logRun.Warn("collect", "postgres unavailable, skipping DB sync", map[string]any{"error": dbErr.Error()})
		s.emitWarning("collect", ws.UserSlug, fmt.Sprintf("skipping postgres KB sync: %v", dbErr))
		out, cErr := s.collectKBWithStore(ctx, userSlug, true, true, nil, 0, true)
		logRun.Finish(cErr, fmt.Sprintf("%d files, %dms", out.FilesScanned, out.DurationMs))
		return out, cErr
	}
	if st == nil {
		out, cErr := s.collectKBWithStore(ctx, userSlug, true, true, nil, 0, true)
		logRun.Finish(cErr, fmt.Sprintf("%d files, %dms", out.FilesScanned, out.DurationMs))
		return out, cErr
	}
	if owned {
		defer st.Close()
	}
	user, err := st.EnsureUser(ctx, ws.UserSlug)
	if err != nil {
		logRun.Finish(err, "")
		return CollectSummary{}, fmt.Errorf("ensure user for collect: %w", err)
	}
	var out CollectSummary
	err = s.withWorkspaceLock(ctx, st, user.ID, ws.UserSlug, func() error {
		var cErr error
		out, cErr = s.collectKBWithStore(ctx, userSlug, true, true, st, user.ID, true)
		return cErr
	})
	logRun.Finish(err, fmt.Sprintf("%d files (%d changed), %dms", out.FilesScanned, out.FilesRehashed, out.DurationMs))
	return out, err
}

func (s *Service) collectKBInternal(ctx context.Context, userSlug string, allowAutoMine bool, st ports.Store, userID int64) (CollectSummary, error) {
	return s.collectKBWithStore(ctx, userSlug, allowAutoMine, false, st, userID, false)
}

func (s *Service) collectKBWithStore(ctx context.Context, userSlug string, allowAutoMine, runAIFinalize bool, st ports.Store, userID int64, dbChecked bool) (CollectSummary, error) {
	totalStart := time.Now()
	logRun := applog.FromContext(ctx)
	ws, cfg, err := s.resolveUserAndConfig(userSlug)
	if err != nil {
		return CollectSummary{}, err
	}
	if err := ws.EnsureDirs(); err != nil {
		return CollectSummary{}, fmt.Errorf("ensure dirs: %w", err)
	}

	logRun.Info("compile", "compiling knowledge base documents", map[string]any{"kb_dir": ws.KBDir})
	s.emitEvent(Event{
		Kind:      EventProgress,
		Stage:     "collect",
		Message:   "Scanning and compiling KB documents...",
		UserSlug:  ws.UserSlug,
		Timestamp: time.Now().UTC(),
		Data:      map[string]any{"phase": "start", "current": 0, "total": 5},
	})
	res, err := kb.Compile(ctx, ws.KBDir, ws.StateDir, s.seams.KBChunkParser)
	if err != nil {
		logRun.Error("compile", "kb compile failed", err, nil)
		return CollectSummary{}, fmt.Errorf("compile kb: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return CollectSummary{}, fmt.Errorf("collect canceled: %w", err)
	}
	s.emitEvent(Event{
		Kind:      EventProgress,
		Stage:     "collect",
		Message:   fmt.Sprintf("Compiled %d file(s) (%d chunks, %d reparsed)", res.FilesScanned, res.ChunksTotal, res.ChunksReparsed),
		UserSlug:  ws.UserSlug,
		Timestamp: time.Now().UTC(),
		Data: map[string]any{
			"phase":           "compile",
			"current":         1,
			"total":           5,
			"files_scanned":   res.FilesScanned,
			"chunks_total":    res.ChunksTotal,
			"chunks_reparsed": res.ChunksReparsed,
		},
	})
	logRun.Info("compile", "compiled KB", map[string]any{
		"files_scanned":   res.FilesScanned,
		"files_rehashed":  res.FilesRehashed,
		"chunks_total":    res.ChunksTotal,
		"chunks_reparsed": res.ChunksReparsed,
		"warm_load":       res.WarmLoad,
		"full_name":       res.Compiled.Identity.FullName,
		"email_present":   res.Compiled.Identity.Email != "",
		"github_count":    len(res.Compiled.Identity.Links.GitHubs),
	})

	// AI final-analysis phase runs only on explicit collection/upload passes,
	// never during incremental post-mutation syncs like add-fact or project edits.
	if runAIFinalize {
		if err := ctx.Err(); err != nil {
			return CollectSummary{}, fmt.Errorf("collect canceled: %w", err)
		}
		applied, aErr := s.finalizeKBWithAI(ctx, ws, cfg, st, userID, res)
		if ctx.Err() != nil {
			return CollectSummary{}, fmt.Errorf("collect canceled: %w", ctx.Err())
		}
		if aErr != nil {
			logRun.Warn("ai_finalize", "ai kb finalize incomplete", map[string]any{"error": aErr.Error()})
			s.emitWarning("collect", ws.UserSlug, fmt.Sprintf("ai kb finalize incomplete: %v", aErr))
		}
		if applied {
			if res2, cErr := kb.Compile(ctx, ws.KBDir, ws.StateDir, s.seams.KBChunkParser); cErr != nil {
				logRun.Warn("compile", "recompile after ai finalize failed", map[string]any{"error": cErr.Error()})
				s.emitWarning("collect", ws.UserSlug, fmt.Sprintf("recompile after ai kb finalize: %v", cErr))
			} else {
				res = res2
			}
		}
	}

	// Keep profile.md in sync with the compiled identity so collected identity
	// information (name, email, links, ...) is reflected in the KB file itself.
	// A write triggers one more compile so downstream steps see the final state.
	if changed, pErr := kb.SyncProfileIdentity(ws.KBDir, res.Compiled.Identity); pErr != nil {
		logRun.Warn("profile_sync", "profile identity sync failed", map[string]any{"error": pErr.Error()})
		s.emitWarning("collect", ws.UserSlug, fmt.Sprintf("profile identity sync: %v", pErr))
	} else if changed {
		logRun.Info("profile_sync", "updated profile.md with collected identity fields", nil)
		if res2, cErr := kb.Compile(ctx, ws.KBDir, ws.StateDir, s.seams.KBChunkParser); cErr != nil {
			s.emitWarning("collect", ws.UserSlug, fmt.Sprintf("recompile after profile sync: %v", cErr))
		} else {
			res = res2
			syncKBFinalizeStateAfterProfileSync(ws.StateDir, res.Compiled)
		}
	}

	summary := CollectSummary{
		UserSlug:       ws.UserSlug,
		WarmLoad:       res.WarmLoad,
		FilesScanned:   res.FilesScanned,
		FilesRehashed:  res.FilesRehashed,
		ChunksTotal:    res.ChunksTotal,
		ChunksReused:   res.ChunksReused,
		ChunksReparsed: res.ChunksReparsed,
		DurationMs:     time.Since(totalStart).Milliseconds(),
		CompiledKBPath: res.CompiledKBPath,
	}

	compiledHash := fileBLAKE3Hex(res.CompiledKBPath)
	markerPath := filepath.Join(ws.StateDir, dbSyncMarkerFile)
	needsDBSync := !res.WarmLoad || readTrimmedFile(markerPath) != compiledHash

	if needsDBSync {
		if err := ctx.Err(); err != nil {
			return summary, fmt.Errorf("collect canceled: %w", err)
		}
		s.emitEvent(Event{
			Kind:      EventProgress,
			Stage:     "collect",
			Message:   "Syncing profile, answer bank, and portfolio...",
			UserSlug:  ws.UserSlug,
			Timestamp: time.Now().UTC(),
			Data:      map[string]any{"phase": "sync", "current": 4, "total": 5},
		})
		owned := false
		if st == nil && !dbChecked {
			var dbErr error
			st, owned, _, dbErr = s.openStoreIfAvailable(ctx, cfg)
			if dbErr != nil {
				s.emitWarning("collect", ws.UserSlug, fmt.Sprintf("skipping postgres KB sync: %v", dbErr))
				st = nil
			}
		}
		if st != nil {
			if owned {
				defer st.Close()
			}
			if userID == 0 {
				user, uErr := st.EnsureUser(ctx, ws.UserSlug)
				if uErr != nil {
					return summary, fmt.Errorf("ensure user for kb sync: %w", uErr)
				}
				userID = user.ID
			}
			if err := st.DeleteMemoryBySourcePrefix(ctx, userID, "answer_bank", "kb:"); err != nil {
				return summary, fmt.Errorf("clear stale answer bank: %w", err)
			}
			for _, ab := range res.AnswerBank {
				entry := ports.MemoryEntry{
					ID:         ab.ID,
					Kind:       "answer_bank",
					Title:      ab.Question,
					Body:       ab.Answer,
					SourceRef:  "kb:" + ab.Provenance.File,
					Confidence: 1.0,
				}
				if err := st.UpsertMemoryEntry(ctx, userID, entry); err != nil {
					return summary, fmt.Errorf("sync answer bank item: %w", err)
				}
				summary.AnswerBankSync++
			}
			if err := st.DeleteMemoryBySourcePrefix(ctx, userID, "preference", "kb:"); err != nil {
				return summary, fmt.Errorf("clear stale preferences: %w", err)
			}
			for _, pref := range res.Preferences {
				entry := ports.MemoryEntry{
					ID:         "pref-" + compute.HashBLAKE3Hex([]byte(pref))[:10],
					Kind:       "preference",
					Title:      pref,
					Body:       pref,
					SourceRef:  "kb:" + kb.PreferencesFile,
					Confidence: 1.0,
				}
				if err := st.UpsertMemoryEntry(ctx, userID, entry); err != nil {
					return summary, fmt.Errorf("sync preference item: %w", err)
				}
			}
			if ps, ok := st.(ports.PortfolioStore); ok {
				keepProj := make([]string, 0, len(res.Compiled.ProudProjects))
				for _, pp := range res.Compiled.ProudProjects {
					if err := ps.UpsertProudProject(ctx, userID, pp, ""); err != nil {
						return summary, fmt.Errorf("sync proud project: %w", err)
					}
					keepProj = append(keepProj, pp.ID)
				}
				if err := ps.DeleteProudProjectsNotIn(ctx, userID, keepProj); err != nil {
					return summary, fmt.Errorf("prune proud projects: %w", err)
				}
				keepProb := make([]string, 0, len(res.Compiled.SolvedProblems))
				for _, sp := range res.Compiled.SolvedProblems {
					if err := ps.UpsertSolvedProblem(ctx, userID, sp); err != nil {
						return summary, fmt.Errorf("sync solved problem: %w", err)
					}
					keepProb = append(keepProb, sp.ID)
				}
				if err := ps.DeleteSolvedProblemsNotIn(ctx, userID, keepProb); err != nil {
					return summary, fmt.Errorf("prune solved problems: %w", err)
				}
			}
			if compiledHash != "" {
				if err := atomicWriteFile(markerPath, []byte(compiledHash+"\n"), 0o600); err != nil {
					s.emitWarning("collect", ws.UserSlug, fmt.Sprintf("write db sync marker: %v", err))
				}
			}
		}
	}

	// The links hash is only saved after a complete mine, so an unchanged KB
	// still retries mining that previously failed on network or AI errors.
	if allowAutoMine && miner.HasLinks(res.Compiled.Identity.Links) {
		if err := ctx.Err(); err != nil {
			return summary, fmt.Errorf("collect canceled: %w", err)
		}
		mst, mErr := miner.LoadState(ws.StateDir)
		if mErr != nil {
			logRun.Warn("auto_mine", "load miner state failed; skipping auto-mine", map[string]any{"error": mErr.Error()})
		} else if mst.LinksHash != miner.LinksHash(res.Compiled.Identity.Links) {
			logRun.Info("auto_mine", "portfolio links not fully mined yet; starting portfolio mining", nil)
			s.emitEvent(Event{
				Kind:      EventProgress,
				Stage:     "collect",
				Message:   "Mining portfolio repositories for your profile links...",
				UserSlug:  ws.UserSlug,
				Timestamp: time.Now().UTC(),
				Data:      map[string]any{"phase": "auto_mine", "current": 4, "total": 5},
			})
			if _, mineErr := s.minePortfolioInternal(ctx, ws.UserSlug, true, true, st, userID); mineErr != nil {
				logRun.Warn("auto_mine", "auto-mine skipped", map[string]any{"error": mineErr.Error()})
				s.emitWarning("collect", ws.UserSlug, fmt.Sprintf("auto-mine skipped: %v", mineErr))
			}
		}
	}

	summary.DurationMs = time.Since(totalStart).Milliseconds()
	s.emitEvent(Event{
		Kind:      EventProgress,
		Stage:     "collect",
		Message:   fmt.Sprintf("compiled %d files (%d reused, %d reparsed, warm=%v) in %dms", summary.FilesScanned, summary.ChunksReused, summary.ChunksReparsed, summary.WarmLoad, summary.DurationMs),
		UserSlug:  ws.UserSlug,
		Timestamp: time.Now().UTC(),
		Data: map[string]any{
			"phase":              "done",
			"operation":          "collect",
			"current":            5,
			"total":              5,
			"files_scanned":      summary.FilesScanned,
			"files_rehashed":     summary.FilesRehashed,
			"chunks_total":       summary.ChunksTotal,
			"chunks_reused":      summary.ChunksReused,
			"chunks_reparsed":    summary.ChunksReparsed,
			"warm_load":          summary.WarmLoad,
			"answer_bank_synced": summary.AnswerBankSync,
			"duration_ms":        summary.DurationMs,
		},
	})
	return summary, nil
}

func fileBLAKE3Hex(path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return compute.HashBLAKE3Hex(data)
}

func readTrimmedFile(path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(data))
}

func hasImportableFile(paths []string) bool {
	for _, p := range paths {
		ext := strings.ToLower(filepath.Ext(p))
		if ext == ".csv" || ext == ".json" {
			return true
		}
	}
	return false
}

// KBFileInfo describes one document in the workspace KB source tree.
type KBFileInfo struct {
	Path      string `json:"path"`
	SizeBytes int    `json:"size_bytes"`
}

func (s *Service) ListKBFiles(ctx context.Context, userSlug string) ([]KBFileInfo, error) {
	ws, _, err := s.resolveUserAndConfig(userSlug)
	if err != nil {
		return nil, err
	}
	rawFiles, _, err := kb.WalkKBFilesContext(ctx, ws.KBDir)
	if err != nil {
		return nil, fmt.Errorf("list kb files: %w", err)
	}
	out := make([]KBFileInfo, 0, len(rawFiles))
	for _, f := range rawFiles {
		out = append(out, KBFileInfo{
			Path:      f.RelPath,
			SizeBytes: len(f.Content),
		})
	}
	return out, nil
}

type KBFileContent struct {
	Path      string `json:"path"`
	SizeBytes int    `json:"size_bytes"`
	Content   string `json:"content"`
	Truncated bool   `json:"truncated,omitempty"`
}

// ReadKBFile reads a single KB source document confined strictly to ws.KBDir.
func (s *Service) ReadKBFile(ctx context.Context, userSlug, relPath string) (KBFileContent, error) {
	ws, _, err := s.resolveUserAndConfig(userSlug)
	if err != nil {
		return KBFileContent{}, err
	}
	clean := strings.TrimSpace(filepath.ToSlash(relPath))
	if clean == "" {
		return KBFileContent{}, domain.NewError(domain.ErrKindValidationFailed, "app.ReadKBFile", "path is required", domain.ErrValidationFailed)
	}
	rawFiles, _, err := kb.WalkKBFilesContext(ctx, ws.KBDir)
	if err != nil {
		return KBFileContent{}, fmt.Errorf("list kb files: %w", err)
	}
	const maxPreviewBytes = 128 * 1024
	for _, f := range rawFiles {
		if f.RelPath == clean {
			text := string(f.Content)
			truncated := false
			if len(text) > maxPreviewBytes {
				text = text[:maxPreviewBytes]
				truncated = true
			}
			return KBFileContent{
				Path:      f.RelPath,
				SizeBytes: len(f.Content),
				Content:   text,
				Truncated: truncated,
			}, nil
		}
	}
	return KBFileContent{}, domain.NewError(domain.ErrKindNotFound, "app.ReadKBFile", fmt.Sprintf("kb file %q not found", clean), domain.ErrNotFound)
}

func (s *Service) LintKB(ctx context.Context, userSlug string) (kb.LintReport, error) {
	ws, _, err := s.resolveUserAndConfig(userSlug)
	if err != nil {
		return kb.LintReport{}, err
	}
	res, err := kb.Compile(ctx, ws.KBDir, ws.StateDir, s.seams.KBChunkParser)
	if err != nil {
		return kb.LintReport{}, fmt.Errorf("compile for lint: %w", err)
	}
	return kb.Lint(res.Compiled), nil
}

// KBIdentitySummary is the read-only "what does the app know about me" view:
// compiled identity, KB coverage counts, and the open questions the app still
// wants answered.
type KBIdentitySummary struct {
	Identity             domain.Identity         `json:"identity"`
	SkillsCount          int                     `json:"skills_count"`
	TopSkills            []string                `json:"top_skills,omitempty"`
	ExperienceCount      int                     `json:"experience_count"`
	EducationCount       int                     `json:"education_count"`
	ProudProjectsCount   int                     `json:"proud_projects_count"`
	SolvedProblemsCount  int                     `json:"solved_problems_count"`
	NeverClaimsCount     int                     `json:"never_claims_count"`
	AnswerBankCount      int                     `json:"answer_bank_count"`
	PreferencesCount     int                     `json:"preferences_count"`
	STARStoriesCount     int                     `json:"star_stories_count"`
	BaseTemplatesCount   int                     `json:"base_templates_count"`
	LintScore            int                     `json:"lint_score"`
	LintWarnings         []string                `json:"lint_warnings,omitempty"`
	OpenQuestions        []ports.PendingQuestion `json:"open_questions,omitempty"`
	CompiledAt           time.Time               `json:"compiled_at,omitempty"`
	VoiceAvgSentenceLen  float64                 `json:"voice_avg_sentence_len,omitempty"`
	VoiceContractionRate float64                 `json:"voice_contraction_rate,omitempty"`
	CommonOpeners        []string                `json:"common_openers,omitempty"`
	AvoidedWords         []string                `json:"avoided_words,omitempty"`
	BannedPhrases        []string                `json:"banned_phrases,omitempty"`
	VoiceNotes           string                  `json:"voice_notes,omitempty"`
}

func (s *Service) GetKBIdentitySummary(ctx context.Context, userSlug string) (KBIdentitySummary, error) {
	ws, _, err := s.resolveUserAndConfig(userSlug)
	if err != nil {
		return KBIdentitySummary{}, err
	}
	compiled := s.loadCompiledKB(ctx, ws)
	lintRep := kb.Lint(compiled)
	out := KBIdentitySummary{
		Identity:             compiled.Identity,
		SkillsCount:          len(compiled.Skills),
		ExperienceCount:      len(compiled.Experiences),
		EducationCount:       len(compiled.Education),
		ProudProjectsCount:   len(compiled.ProudProjects),
		SolvedProblemsCount:  len(compiled.SolvedProblems),
		NeverClaimsCount:     len(compiled.NeverClaims),
		AnswerBankCount:      len(compiled.AnswerBank),
		PreferencesCount:     len(compiled.Preferences),
		STARStoriesCount:     len(compiled.STARStories),
		BaseTemplatesCount:   len(compiled.BaseTemplates),
		LintScore:            lintRep.Score,
		LintWarnings:         append(append([]string(nil), lintRep.Errors...), lintRep.Warnings...),
		CompiledAt:           compiled.CompiledAt,
		VoiceAvgSentenceLen:  compiled.VoiceProfile.AvgSentenceLen,
		VoiceContractionRate: compiled.VoiceProfile.ContractionRate,
		CommonOpeners:        compiled.VoiceProfile.CommonOpeners,
		AvoidedWords:         compiled.VoiceProfile.AvoidedWords,
		BannedPhrases:        compiled.WritingRules.BannedPhrases,
		VoiceNotes:           compiled.WritingRules.VoiceNotes,
	}
	for _, sk := range compiled.Skills {
		if len(out.TopSkills) >= 8 {
			break
		}
		if name := strings.TrimSpace(sk.CanonicalName); name != "" {
			out.TopSkills = append(out.TopSkills, name)
		}
	}
	if qs, qErr := s.ListPendingQuestions(ctx, userSlug, true); qErr == nil {
		out.OpenQuestions = qs
	}
	return out, nil
}

func (s *Service) ImportKB(userSlug string) (kb.ImportResult, error) {
	ws, _, err := s.resolveUserAndConfig(userSlug)
	if err != nil {
		return kb.ImportResult{}, err
	}
	res, err := kb.ImportFromDir(ws.KBImportsDir, ws.KBDir)
	if err != nil {
		return kb.ImportResult{}, fmt.Errorf("import kb: %w", err)
	}
	return res, nil
}

func (s *Service) ResetKB(ctx context.Context, userSlug string, wipeKB bool) error {
	ws, cfg, err := s.resolveUserAndConfig(userSlug)
	if err != nil {
		return err
	}
	st, owned, _, dbErr := s.openStoreIfAvailable(ctx, cfg)
	if dbErr != nil {
		if wipeKB {
			s.emitWarning("reset", ws.UserSlug, fmt.Sprintf("skipping postgres wipe: %v", dbErr))
		}
		st = nil
		owned = false
	}
	if owned && st != nil {
		defer st.Close()
	}
	var userID int64
	var userFound bool
	if st != nil {
		user, found, fErr := st.FindUser(ctx, ws.UserSlug)
		if fErr != nil {
			return fmt.Errorf("find user for reset: %w", fErr)
		}
		userID = user.ID
		userFound = found
	}
	lockStore := st
	if !userFound {
		lockStore = nil
	}
	return s.withWorkspaceLock(ctx, lockStore, userID, ws.UserSlug, func() error {
		if err := kb.Reset(ws, wipeKB); err != nil {
			return fmt.Errorf("reset kb: %w", err)
		}
		for _, marker := range []string{"miner_state.json", dbSyncMarkerFile, kbFinalizeStateFile} {
			if err := os.Remove(filepath.Join(ws.StateDir, marker)); err != nil && !os.IsNotExist(err) {
				return fmt.Errorf("remove %s: %w", marker, err)
			}
		}
		if wipeKB {
			if err := os.Remove(filepath.Join(ws.StateDir, "pending_questions.json")); err != nil && !os.IsNotExist(err) {
				return fmt.Errorf("remove pending_questions.json: %w", err)
			}
			if err := os.RemoveAll(filepath.Join(ws.StateDir, "forms")); err != nil {
				return fmt.Errorf("remove forms cache: %w", err)
			}
		}
		if wipeKB && st != nil && userFound {
			if err := st.DeleteMemoryBySourcePrefix(ctx, userID, "answer_bank", "kb:"); err != nil {
				return fmt.Errorf("clear answer bank: %w", err)
			}
			if err := st.DeleteMemoryBySourcePrefix(ctx, userID, "preference", "kb:"); err != nil {
				return fmt.Errorf("clear preferences: %w", err)
			}
			if ps, ok := st.(ports.PortfolioStore); ok {
				if err := ps.DeleteProudProjectsNotIn(ctx, userID, nil); err != nil {
					return fmt.Errorf("clear proud projects: %w", err)
				}
				if err := ps.DeleteSolvedProblemsNotIn(ctx, userID, nil); err != nil {
					return fmt.Errorf("clear solved problems: %w", err)
				}
			}
		}
		return nil
	})
}

func (s *Service) StageKBFile(ctx context.Context, userSlug, relName string, r io.Reader) (string, error) {
	ws, _, err := s.resolveUserAndConfig(userSlug)
	if err != nil {
		return "", err
	}
	if err := ws.EnsureDirs(); err != nil {
		return "", fmt.Errorf("ensure dirs: %w", err)
	}
	rel, err := kb.StageFileContext(ctx, ws.StagingDir, relName, r, kb.DefaultUploadLimits())
	if err != nil {
		return "", fmt.Errorf("stage kb file: %w", err)
	}
	return rel, nil
}

func (s *Service) ListStagedKB(userSlug string) ([]string, error) {
	ws, _, err := s.resolveUserAndConfig(userSlug)
	if err != nil {
		return nil, err
	}
	list, err := kb.ListStaged(ws.StagingDir)
	if err != nil {
		return nil, fmt.Errorf("list staged kb: %w", err)
	}
	return list, nil
}

func (s *Service) RemoveStagedKBFile(userSlug, relName string) error {
	ws, _, err := s.resolveUserAndConfig(userSlug)
	if err != nil {
		return err
	}
	if err := kb.RemoveStaged(ws.StagingDir, relName); err != nil {
		return fmt.Errorf("remove staged kb: %w", err)
	}
	return nil
}

func (s *Service) CommitStagedKB(ctx context.Context, userSlug string) ([]string, CollectSummary, error) {
	ws, cfg, err := s.resolveUserAndConfig(userSlug)
	if err != nil {
		return nil, CollectSummary{}, err
	}
	st, owned, _, dbErr := s.openStoreIfAvailable(ctx, cfg)
	if dbErr != nil {
		s.emitWarning("collect", ws.UserSlug, fmt.Sprintf("skipping postgres KB sync: %v", dbErr))
		st = nil
		owned = false
	}
	if owned && st != nil {
		defer st.Close()
	}
	var userID int64
	if st != nil {
		user, uErr := st.EnsureUser(ctx, ws.UserSlug)
		if uErr != nil {
			return nil, CollectSummary{}, fmt.Errorf("ensure user for commit: %w", uErr)
		}
		userID = user.ID
	}
	var (
		moved   []string
		summary CollectSummary
	)
	err = s.withWorkspaceLock(ctx, st, userID, ws.UserSlug, func() error {
		var cErr error
		moved, cErr = kb.CommitStaged(ws.StagingDir, ws.KBDir)
		if cErr != nil {
			return fmt.Errorf("commit staged kb: %w", cErr)
		}
		if hasImportableFile(moved) {
			if _, impErr := kb.ImportFromDir(ws.KBImportsDir, ws.KBDir); impErr != nil {
				return fmt.Errorf("auto-import staged files: %w", impErr)
			}
		}
		summary, cErr = s.collectKBWithStore(ctx, userSlug, true, true, st, userID, true)
		return cErr
	})
	return moved, summary, err
}

func (s *Service) UploadKBZip(ctx context.Context, userSlug, zipPath string) ([]string, CollectSummary, error) {
	ws, cfg, err := s.resolveUserAndConfig(userSlug)
	if err != nil {
		return nil, CollectSummary{}, err
	}
	if err := ws.EnsureDirs(); err != nil {
		return nil, CollectSummary{}, fmt.Errorf("ensure dirs: %w", err)
	}
	st, owned, _, dbErr := s.openStoreIfAvailable(ctx, cfg)
	if dbErr != nil {
		s.emitWarning("collect", ws.UserSlug, fmt.Sprintf("skipping postgres KB sync: %v", dbErr))
		st = nil
		owned = false
	}
	if owned && st != nil {
		defer st.Close()
	}
	var userID int64
	if st != nil {
		user, uErr := st.EnsureUser(ctx, ws.UserSlug)
		if uErr != nil {
			return nil, CollectSummary{}, fmt.Errorf("ensure user for upload: %w", uErr)
		}
		userID = user.ID
	}
	var (
		written []string
		summary CollectSummary
	)
	err = s.withWorkspaceLock(ctx, st, userID, ws.UserSlug, func() error {
		var zErr error
		written, zErr = kb.ExtractZipUploadContext(ctx, zipPath, ws.KBDir, kb.DefaultUploadLimits())
		if zErr != nil {
			return fmt.Errorf("extract zip kb: %w", zErr)
		}
		if hasImportableFile(written) {
			if _, impErr := kb.ImportFromDir(ws.KBImportsDir, ws.KBDir); impErr != nil {
				return fmt.Errorf("auto-import uploaded archive files: %w", impErr)
			}
		}
		summary, zErr = s.collectKBWithStore(ctx, userSlug, true, true, st, userID, true)
		return zErr
	})
	return written, summary, err
}

func (s *Service) QueueQuestion(ctx context.Context, userSlug string, q ports.PendingQuestion) error {
	ws, cfg, err := s.resolveUserAndConfig(userSlug)
	if err != nil {
		return err
	}
	if q.Status == "" {
		q.Status = "pending"
	}
	if q.CreatedAt.IsZero() {
		q.CreatedAt = time.Now().UTC()
	}
	st, owned, _, dbErr := s.openStoreIfAvailable(ctx, cfg)
	if dbErr != nil {
		return dbErr
	}
	if st != nil {
		if owned {
			defer st.Close()
		}
		user, err := st.EnsureUser(ctx, ws.UserSlug)
		if err != nil {
			return fmt.Errorf("ensure user for question: %w", err)
		}
		if err := st.UpsertPendingQuestion(ctx, user.ID, q); err != nil {
			return fmt.Errorf("upsert pending question: %w", err)
		}
		return s.mirrorPendingQuestionsJSON(ctx, st, user.ID, ws.StateDir)
	}
	return upsertPendingQuestionJSON(ws.StateDir, q)
}

func (s *Service) ListPendingQuestions(ctx context.Context, userSlug string, onlyOpen bool) ([]ports.PendingQuestion, error) {
	ws, cfg, err := s.resolveUserAndConfig(userSlug)
	if err != nil {
		return nil, err
	}
	st, owned, _, dbErr := s.openStoreIfAvailable(ctx, cfg)
	if dbErr != nil {
		return nil, dbErr
	}
	if st != nil {
		if owned {
			defer st.Close()
		}
		user, err := st.EnsureUser(ctx, ws.UserSlug)
		if err != nil {
			return nil, fmt.Errorf("ensure user: %w", err)
		}
		list, err := st.ListPendingQuestions(ctx, user.ID, onlyOpen)
		if err != nil {
			return nil, fmt.Errorf("list pending questions: %w", err)
		}
		return list, nil
	}
	return readPendingQuestionsJSON(ws.StateDir, onlyOpen)
}

func (s *Service) AnswerQuestion(ctx context.Context, userSlug, id, answer string, confirmed bool) (ports.PendingQuestion, error) {
	ws, cfg, err := s.resolveUserAndConfig(userSlug)
	if err != nil {
		return ports.PendingQuestion{}, err
	}
	st, owned, _, dbErr := s.openStoreIfAvailable(ctx, cfg)
	if dbErr != nil {
		return ports.PendingQuestion{}, dbErr
	}
	var userID int64
	if st != nil {
		if owned {
			defer st.Close()
		}
		user, err := st.EnsureUser(ctx, ws.UserSlug)
		if err != nil {
			return ports.PendingQuestion{}, fmt.Errorf("ensure user: %w", err)
		}
		userID = user.ID
	}
	var answered ports.PendingQuestion
	err = s.withWorkspaceLock(ctx, st, userID, ws.UserSlug, func() error {
		if st != nil {
			q, found, err := st.AnswerPendingQuestion(ctx, userID, id, answer)
			if err != nil {
				return fmt.Errorf("answer question: %w", err)
			}
			if !found {
				return domain.NewError(domain.ErrKindNotFound, "app.AnswerQuestion", id, domain.ErrNotFound)
			}
			answered = q
			if err := s.mirrorPendingQuestionsJSON(ctx, st, userID, ws.StateDir); err != nil {
				return err
			}
		} else {
			q, found, err := answerPendingQuestionJSON(ws.StateDir, id, answer)
			if err != nil {
				return err
			}
			if !found {
				return domain.NewError(domain.ErrKindNotFound, "app.AnswerQuestion", id, domain.ErrNotFound)
			}
			answered = q
		}

		if answered.PersistToKB {
			fact := fmt.Sprintf("%s -> %s", answered.Question, answer)
			if err := kb.AppendLearnedFact(ws.KBDir, fact, confirmed, time.Now().UTC()); err != nil {
				return fmt.Errorf("append learned fact: %w", err)
			}
			if _, err := s.collectKBWithStore(ctx, ws.UserSlug, false, false, st, userID, true); err != nil {
				return fmt.Errorf("sync kb after answer: %w", err)
			}
		}
		return nil
	})
	return answered, err
}

func (s *Service) mirrorPendingQuestionsJSON(ctx context.Context, st ports.Store, userID int64, stateDir string) error {
	all, err := st.ListPendingQuestions(ctx, userID, false)
	if err != nil {
		return fmt.Errorf("read questions for json mirror: %w", err)
	}
	return writePendingQuestionsJSON(stateDir, all)
}

func pendingQuestionsPath(stateDir string) string {
	return filepath.Join(stateDir, "pending_questions.json")
}

func readPendingQuestionsJSON(stateDir string, onlyOpen bool) ([]ports.PendingQuestion, error) {
	data, err := os.ReadFile(pendingQuestionsPath(stateDir))
	if err != nil {
		if os.IsNotExist(err) {
			return []ports.PendingQuestion{}, nil
		}
		return nil, fmt.Errorf("read pending_questions.json: %w", err)
	}
	var all []ports.PendingQuestion
	if err := json.Unmarshal(data, &all); err != nil {
		return nil, fmt.Errorf("decode pending_questions.json: %w", err)
	}
	if !onlyOpen {
		return all, nil
	}
	open := make([]ports.PendingQuestion, 0)
	for _, q := range all {
		if q.Status == "pending" {
			open = append(open, q)
		}
	}
	return open, nil
}

// upsertPendingQuestionJSON stores q in the workspace question file, mirroring
// store.UpsertPendingQuestion: an entry with the same ID is replaced in place,
// keeping its original creation time and any answered state; other entries
// append. Entries without an ID always append because they cannot be matched.
func upsertPendingQuestionJSON(stateDir string, q ports.PendingQuestion) error {
	all, err := readPendingQuestionsJSON(stateDir, false)
	if err != nil {
		return err
	}
	if q.ID != "" {
		for i := range all {
			if all[i].ID != q.ID {
				continue
			}
			if q.CreatedAt.IsZero() {
				q.CreatedAt = all[i].CreatedAt
			}
			if all[i].Status == "answered" {
				q.Status = "answered"
				q.Answer = all[i].Answer
				q.AnsweredAt = all[i].AnsweredAt
			}
			all[i] = q
			return writePendingQuestionsJSON(stateDir, all)
		}
	}
	all = append(all, q)
	return writePendingQuestionsJSON(stateDir, all)
}

func answerPendingQuestionJSON(stateDir, id, answer string) (ports.PendingQuestion, bool, error) {
	all, err := readPendingQuestionsJSON(stateDir, false)
	if err != nil {
		return ports.PendingQuestion{}, false, err
	}
	now := time.Now().UTC()
	for i := range all {
		if all[i].ID == id {
			all[i].Answer = answer
			all[i].Status = "answered"
			all[i].AnsweredAt = &now
			if err := writePendingQuestionsJSON(stateDir, all); err != nil {
				return ports.PendingQuestion{}, false, err
			}
			return all[i], true, nil
		}
	}
	return ports.PendingQuestion{}, false, nil
}

func writePendingQuestionsJSON(stateDir string, list []ports.PendingQuestion) error {
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		return fmt.Errorf("mkdir state dir: %w", err)
	}
	data, err := json.MarshalIndent(list, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal pending questions: %w", err)
	}
	if err := atomicWriteFile(pendingQuestionsPath(stateDir), data, 0o600); err != nil {
		return fmt.Errorf("write pending_questions.json: %w", err)
	}
	return nil
}

func (s *Service) ExportDB(ctx context.Context, userSlug, format string, w io.Writer) (backup.Manifest, error) {
	ws, cfg, err := s.resolveUserAndConfig(userSlug)
	if err != nil {
		return backup.Manifest{}, err
	}
	pg, owned, err := s.openPostgresForBackup(ctx, cfg, "app.ExportDB")
	if err != nil {
		return backup.Manifest{}, err
	}
	if owned {
		defer pg.Close()
	}

	ver, err := pg.SchemaVersion(ctx)
	if err != nil {
		return backup.Manifest{}, fmt.Errorf("read schema version: %w", err)
	}
	if ver <= 0 {
		return backup.Manifest{}, domain.NewError(domain.ErrKindValidationFailed, "app.ExportDB", "database schema not migrated (run jobmate init)", domain.ErrValidationFailed)
	}
	user, found, err := pg.FindUser(ctx, ws.UserSlug)
	if err != nil {
		return backup.Manifest{}, fmt.Errorf("find user: %w", err)
	}
	if !found {
		return backup.Manifest{}, domain.NewError(domain.ErrKindNotFound, "app.ExportDB", fmt.Sprintf("user %q not found in database", ws.UserSlug), domain.ErrNotFound)
	}
	var manifest backup.Manifest
	err = s.withWorkspaceLock(ctx, pg, user.ID, ws.UserSlug, func() error {
		var eErr error
		manifest, eErr = backup.Export(ctx, pg.Pool(), user.ID, ws.UserSlug, format, ver, w)
		if eErr != nil {
			return fmt.Errorf("export db: %w", eErr)
		}
		return nil
	})
	return manifest, err
}

func (s *Service) ImportDB(ctx context.Context, userSlug, format, mode string, r io.Reader) (backup.ImportSummary, error) {
	ws, cfg, err := s.resolveUserAndConfig(userSlug)
	if err != nil {
		return backup.ImportSummary{}, err
	}
	pg, owned, err := s.openPostgresForBackup(ctx, cfg, "app.ImportDB")
	if err != nil {
		return backup.ImportSummary{}, err
	}
	if owned {
		defer pg.Close()
	}

	if _, err := pg.Migrate(ctx); err != nil {
		return backup.ImportSummary{}, fmt.Errorf("migrate before import: %w", err)
	}
	user, err := pg.EnsureUser(ctx, ws.UserSlug)
	if err != nil {
		return backup.ImportSummary{}, fmt.Errorf("ensure user: %w", err)
	}
	var summary backup.ImportSummary
	err = s.withWorkspaceLock(ctx, pg, user.ID, ws.UserSlug, func() error {
		var iErr error
		summary, iErr = backup.Import(ctx, pg.Pool(), user.ID, ws.UserSlug, format, mode, r)
		if iErr != nil {
			return fmt.Errorf("import db: %w", iErr)
		}
		return nil
	})
	return summary, err
}

func (s *Service) openPostgresForBackup(ctx context.Context, cfg config.Config, op string) (*store.PostgresStore, bool, error) {
	if pg, ok := s.store.(*store.PostgresStore); ok && pg != nil {
		return pg, false, nil
	}
	dsn, ok := cfg.ResolveDatabaseURL(s.getenv)
	if !ok {
		return nil, false, domain.NewError(domain.ErrKindValidationFailed, op, "JOBMATE_DATABASE_URL not set", domain.ErrValidationFailed)
	}
	pg, err := store.OpenPostgres(ctx, dsn, cfg.Database.MaxConns)
	if err != nil {
		return nil, false, fmt.Errorf("open postgres: %w", err)
	}
	return pg, true, nil
}
