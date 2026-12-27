package app

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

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
	ws, err := workspace.Resolve(s.workspacesRoot, userSlug)
	if err != nil {
		return workspace.Paths{}, config.Config{}, fmt.Errorf("resolve workspace: %w", err)
	}
	cfg := config.Default()
	if _, statErr := os.Stat(ws.ConfigFile); statErr == nil {
		loaded, err := config.Load(ws.ConfigFile)
		if err != nil {
			return workspace.Paths{}, config.Config{}, fmt.Errorf("load config: %w", err)
		}
		cfg = loaded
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

func (s *Service) withWorkspaceLock(ctx context.Context, st ports.Store, userID int64, fn func() error) error {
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
	defer func() {
		relCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if relErr := st.ReleaseLock(relCtx, userID, workspaceLockName, holder); relErr != nil {
			s.emitWarning("lock", "", fmt.Sprintf("release workspace lock: %v", relErr))
		}
	}()
	return fn()
}

func (s *Service) CollectKB(ctx context.Context, userSlug string) (CollectSummary, error) {
	ws, cfg, err := s.resolveUserAndConfig(userSlug)
	if err != nil {
		return CollectSummary{}, err
	}
	st, owned, _, dbErr := s.openStoreIfAvailable(ctx, cfg)
	if dbErr != nil {
		s.emitWarning("collect", ws.UserSlug, fmt.Sprintf("skipping postgres KB sync: %v", dbErr))
		return s.collectKBInternal(ctx, userSlug, true, nil, 0)
	}
	if st == nil {
		return s.collectKBInternal(ctx, userSlug, true, nil, 0)
	}
	if owned {
		defer st.Close()
	}
	user, err := st.EnsureUser(ctx, ws.UserSlug)
	if err != nil {
		return CollectSummary{}, fmt.Errorf("ensure user for collect: %w", err)
	}
	var out CollectSummary
	err = s.withWorkspaceLock(ctx, st, user.ID, func() error {
		var cErr error
		out, cErr = s.collectKBInternal(ctx, userSlug, true, st, user.ID)
		return cErr
	})
	return out, err
}

func (s *Service) collectKBInternal(ctx context.Context, userSlug string, allowAutoMine bool, st ports.Store, userID int64) (CollectSummary, error) {
	ws, cfg, err := s.resolveUserAndConfig(userSlug)
	if err != nil {
		return CollectSummary{}, err
	}
	if err := ws.EnsureDirs(); err != nil {
		return CollectSummary{}, fmt.Errorf("ensure dirs: %w", err)
	}

	res, err := kb.Compile(ctx, ws.KBDir, ws.StateDir, s.seams.KBChunkParser)
	if err != nil {
		return CollectSummary{}, fmt.Errorf("compile kb: %w", err)
	}

	summary := CollectSummary{
		UserSlug:       ws.UserSlug,
		WarmLoad:       res.WarmLoad,
		FilesScanned:   res.FilesScanned,
		FilesRehashed:  res.FilesRehashed,
		ChunksTotal:    res.ChunksTotal,
		ChunksReused:   res.ChunksReused,
		ChunksReparsed: res.ChunksReparsed,
		DurationMs:     res.DurationMs,
		CompiledKBPath: res.CompiledKBPath,
	}

	compiledHash := fileBLAKE3Hex(res.CompiledKBPath)
	markerPath := filepath.Join(ws.StateDir, dbSyncMarkerFile)
	needsDBSync := !res.WarmLoad || readTrimmedFile(markerPath) != compiledHash

	if needsDBSync {
		owned := false
		if st == nil {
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
				if err := os.WriteFile(markerPath, []byte(compiledHash+"\n"), 0o600); err != nil {
					s.emitWarning("collect", ws.UserSlug, fmt.Sprintf("write db sync marker: %v", err))
				}
			}
		}
	}

	if allowAutoMine && !res.WarmLoad && miner.HasLinks(res.Compiled.Identity.Links) {
		mst, mErr := miner.LoadState(ws.StateDir)
		if mErr == nil && mst.LinksHash != miner.LinksHash(res.Compiled.Identity.Links) {
			if _, mineErr := s.minePortfolioInternal(ctx, ws.UserSlug, true, true, st, userID); mineErr != nil {
				s.emitWarning("collect", ws.UserSlug, fmt.Sprintf("auto-mine skipped: %v", mineErr))
			}
		}
	}

	s.events.Emit(Event{
		Kind:      EventProgress,
		Stage:     "collect",
		Message:   fmt.Sprintf("compiled %d files (%d reused, %d reparsed, warm=%v) in %dms", summary.FilesScanned, summary.ChunksReused, summary.ChunksReparsed, summary.WarmLoad, summary.DurationMs),
		UserSlug:  ws.UserSlug,
		Timestamp: time.Now().UTC(),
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
	if err := kb.Reset(ws, wipeKB); err != nil {
		return fmt.Errorf("reset kb: %w", err)
	}
	for _, marker := range []string{"miner_state.json", dbSyncMarkerFile} {
		if err := os.Remove(filepath.Join(ws.StateDir, marker)); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("remove %s: %w", marker, err)
		}
	}
	if wipeKB {
		st, owned, _, dbErr := s.openStoreIfAvailable(ctx, cfg)
		if dbErr != nil {
			s.emitWarning("reset", ws.UserSlug, fmt.Sprintf("skipping postgres wipe: %v", dbErr))
			return nil
		}
		if st != nil {
			if owned {
				defer st.Close()
			}
			user, found, fErr := st.FindUser(ctx, ws.UserSlug)
			if fErr != nil {
				return fmt.Errorf("find user for reset: %w", fErr)
			}
			if found {
				if err := st.DeleteMemoryBySourcePrefix(ctx, user.ID, "answer_bank", "kb:"); err != nil {
					return fmt.Errorf("clear answer bank: %w", err)
				}
				if err := st.DeleteMemoryBySourcePrefix(ctx, user.ID, "preference", "kb:"); err != nil {
					return fmt.Errorf("clear preferences: %w", err)
				}
				if ps, ok := st.(ports.PortfolioStore); ok {
					if err := ps.DeleteProudProjectsNotIn(ctx, user.ID, nil); err != nil {
						return fmt.Errorf("clear proud projects: %w", err)
					}
					if err := ps.DeleteSolvedProblemsNotIn(ctx, user.ID, nil); err != nil {
						return fmt.Errorf("clear solved problems: %w", err)
					}
				}
			}
		}
	}
	return nil
}

func (s *Service) StageKBFile(userSlug, relName string, r io.Reader) (string, error) {
	ws, _, err := s.resolveUserAndConfig(userSlug)
	if err != nil {
		return "", err
	}
	if err := ws.EnsureDirs(); err != nil {
		return "", fmt.Errorf("ensure dirs: %w", err)
	}
	rel, err := kb.StageFile(ws.StagingDir, relName, r, kb.DefaultUploadLimits())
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
	ws, _, err := s.resolveUserAndConfig(userSlug)
	if err != nil {
		return nil, CollectSummary{}, err
	}
	moved, err := kb.CommitStaged(ws.StagingDir, ws.KBDir)
	if err != nil {
		return moved, CollectSummary{}, fmt.Errorf("commit staged kb: %w", err)
	}
	if hasImportableFile(moved) {
		if _, impErr := kb.ImportFromDir(ws.KBImportsDir, ws.KBDir); impErr != nil {
			return moved, CollectSummary{}, fmt.Errorf("auto-import staged files: %w", impErr)
		}
	}
	summary, err := s.CollectKB(ctx, userSlug)
	if err != nil {
		return moved, summary, err
	}
	return moved, summary, nil
}

func (s *Service) UploadKBZip(ctx context.Context, userSlug, zipPath string) ([]string, CollectSummary, error) {
	ws, _, err := s.resolveUserAndConfig(userSlug)
	if err != nil {
		return nil, CollectSummary{}, err
	}
	if err := ws.EnsureDirs(); err != nil {
		return nil, CollectSummary{}, fmt.Errorf("ensure dirs: %w", err)
	}
	written, err := kb.ExtractZipUpload(zipPath, ws.KBDir, kb.DefaultUploadLimits())
	if err != nil {
		return nil, CollectSummary{}, fmt.Errorf("extract zip kb: %w", err)
	}
	if hasImportableFile(written) {
		if _, impErr := kb.ImportFromDir(ws.KBImportsDir, ws.KBDir); impErr != nil {
			return written, CollectSummary{}, fmt.Errorf("auto-import uploaded archive files: %w", impErr)
		}
	}
	summary, err := s.CollectKB(ctx, userSlug)
	if err != nil {
		return written, summary, err
	}
	return written, summary, nil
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
	return appendPendingQuestionJSON(ws.StateDir, q)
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
	var answered ports.PendingQuestion
	if st != nil {
		if owned {
			defer st.Close()
		}
		user, err := st.EnsureUser(ctx, ws.UserSlug)
		if err != nil {
			return ports.PendingQuestion{}, fmt.Errorf("ensure user: %w", err)
		}
		q, found, err := st.AnswerPendingQuestion(ctx, user.ID, id, answer)
		if err != nil {
			return ports.PendingQuestion{}, fmt.Errorf("answer question: %w", err)
		}
		if !found {
			return ports.PendingQuestion{}, domain.NewError(domain.ErrKindNotFound, "app.AnswerQuestion", id, domain.ErrNotFound)
		}
		answered = q
		if err := s.mirrorPendingQuestionsJSON(ctx, st, user.ID, ws.StateDir); err != nil {
			return answered, err
		}
	} else {
		q, found, err := answerPendingQuestionJSON(ws.StateDir, id, answer)
		if err != nil {
			return ports.PendingQuestion{}, err
		}
		if !found {
			return ports.PendingQuestion{}, domain.NewError(domain.ErrKindNotFound, "app.AnswerQuestion", id, domain.ErrNotFound)
		}
		answered = q
	}

	if answered.PersistToKB {
		fact := fmt.Sprintf("%s -> %s", answered.Question, answer)
		if err := kb.AppendLearnedFact(ws.KBDir, fact, confirmed, time.Now().UTC()); err != nil {
			return answered, fmt.Errorf("append learned fact: %w", err)
		}
		if _, err := s.collectKBInternal(ctx, ws.UserSlug, false, nil, 0); err != nil {
			return answered, fmt.Errorf("sync kb after answer: %w", err)
		}
	}
	return answered, nil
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

func appendPendingQuestionJSON(stateDir string, q ports.PendingQuestion) error {
	all, err := readPendingQuestionsJSON(stateDir, false)
	if err != nil {
		return err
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
	if err := os.WriteFile(pendingQuestionsPath(stateDir), data, 0o600); err != nil {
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
	user, err := pg.EnsureUser(ctx, ws.UserSlug)
	if err != nil {
		return backup.Manifest{}, fmt.Errorf("ensure user: %w", err)
	}
	manifest, err := backup.Export(ctx, pg.Pool(), user.ID, ws.UserSlug, format, ver, w)
	if err != nil {
		return backup.Manifest{}, fmt.Errorf("export db: %w", err)
	}
	return manifest, nil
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
	summary, err := backup.Import(ctx, pg.Pool(), user.ID, ws.UserSlug, format, mode, r)
	if err != nil {
		return backup.ImportSummary{}, fmt.Errorf("import db: %w", err)
	}
	return summary, nil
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
