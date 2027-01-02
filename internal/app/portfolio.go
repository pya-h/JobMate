package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/pya-h/JobMate/internal/ai/router"
	"github.com/pya-h/JobMate/internal/applog"
	"github.com/pya-h/JobMate/internal/compute"
	"github.com/pya-h/JobMate/internal/config"
	"github.com/pya-h/JobMate/internal/domain"
	"github.com/pya-h/JobMate/internal/kb"
	"github.com/pya-h/JobMate/internal/kb/addfact"
	"github.com/pya-h/JobMate/internal/kb/miner"
	"github.com/pya-h/JobMate/internal/ports"
	"github.com/pya-h/JobMate/internal/workspace"
)

type AddFactSummary struct {
	UserSlug   string         `json:"user_slug"`
	Result     addfact.Result `json:"result"`
	KBSynced   bool           `json:"kb_synced"`
	DBSynced   bool           `json:"db_synced"`
	DurationMs int64          `json:"duration_ms"`
}

type MineSummary struct {
	UserSlug         string   `json:"user_slug"`
	ProjectsAdded    int      `json:"projects_added"`
	ProblemsAdded    int      `json:"problems_added"`
	ProjectsRemoved  int      `json:"projects_removed,omitempty"`
	ReposChecked     int      `json:"repos_checked"`
	ReposNotModified int      `json:"repos_not_modified"`
	CommitsScanned   int      `json:"commits_scanned"`
	CommitsSkipped   int      `json:"commits_skipped"`
	CommitsUnchanged int      `json:"commits_unchanged_repos"`
	Warnings         []string `json:"warnings,omitempty"`
}

type ProjectPatch struct {
	Title        *string            `json:"title"`
	RepoURL      *string            `json:"repo_url"`
	LiveURL      *string            `json:"live_url"`
	Summary      *string            `json:"summary"`
	Stack        []string           `json:"stack"`
	Architecture []string           `json:"architecture"`
	Impact       []string           `json:"impact"`
	Status       *domain.ItemStatus `json:"status"`
}

type ProblemPatch struct {
	Title                *string            `json:"title"`
	ProjectRef           *string            `json:"project_ref"`
	CommitSHA            *string            `json:"commit_sha"`
	CommitURL            *string            `json:"commit_url"`
	Symptom              *string            `json:"symptom"`
	RootCause            *string            `json:"root_cause"`
	SolutionAndTradeoffs *string            `json:"solution_and_tradeoffs"`
	Impact               *string            `json:"impact"`
	Tags                 []string           `json:"tags"`
	Status               *domain.ItemStatus `json:"status"`
}

func (s *Service) buildRouter(ctx context.Context, ws workspace.Paths, cfg config.Config, st ports.Store, userID int64) *router.Router {
	identity := s.loadCompiledIdentity(ctx, ws)
	return s.newAIRouter(ws.UserSlug, cfg, identity, st, userID, "")
}

func (s *Service) loadCompiledIdentity(ctx context.Context, ws workspace.Paths) domain.Identity {
	return s.loadCompiledKB(ctx, ws).Identity
}

func (s *Service) loadCompiledKB(ctx context.Context, ws workspace.Paths) domain.CompiledKB {
	if res, err := kb.Compile(ctx, ws.KBDir, ws.StateDir, s.seams.KBChunkParser); err == nil {
		return res.Compiled
	}
	// Fall back to the last compiled cache when the KB cannot be recompiled.
	var compiled domain.CompiledKB
	if data, err := os.ReadFile(filepath.Join(ws.StateDir, "compiled_kb.json")); err == nil {
		if json.Unmarshal(data, &compiled) == nil {
			return compiled
		}
	}
	return domain.CompiledKB{}
}

// AddFact classifies free-form text, routes it to the matching KB artifact,
// persists Postgres projections when available, and runs an incremental KB sync.
func (s *Service) AddFact(ctx context.Context, userSlug, text string, confirmed bool) (AddFactSummary, error) {
	start := time.Now()
	ws, cfg, err := s.resolveUserAndConfig(userSlug)
	if err != nil {
		return AddFactSummary{}, err
	}
	if err := ws.EnsureDirs(); err != nil {
		return AddFactSummary{}, fmt.Errorf("ensure dirs: %w", err)
	}

	st, owned, _, dbErr := s.openStoreIfAvailable(ctx, cfg)
	if dbErr != nil {
		s.emitWarning("add-fact", ws.UserSlug, fmt.Sprintf("skipping postgres projection: %v", dbErr))
		st = nil
	}
	var userID int64
	if st != nil {
		if owned {
			defer st.Close()
		}
		user, uErr := st.EnsureUser(ctx, ws.UserSlug)
		if uErr != nil {
			return AddFactSummary{}, fmt.Errorf("ensure user for add-fact: %w", uErr)
		}
		userID = user.ID
	}

	var sum AddFactSummary
	err = s.withWorkspaceLock(ctx, st, userID, ws.UserSlug, func() error {
		var fallback addfact.FallbackClassifier
		if rt := s.buildRouter(ctx, ws, cfg, st, userID); rt != nil {
			fallback = rt
		}
		res, err := addfact.Apply(ctx, ws.KBDir, text, confirmed, time.Now().UTC(), fallback)
		if err != nil {
			return fmt.Errorf("apply add-fact: %w", err)
		}
		sum = AddFactSummary{
			UserSlug: ws.UserSlug,
			Result:   res,
		}
		if st != nil {
			switch res.Category {
			case addfact.CategoryPreference:
				entry := ports.MemoryEntry{
					ID:         "pref-" + compute.HashBLAKE3Hex([]byte(res.Preference))[:10],
					Kind:       "preference",
					Title:      res.Preference,
					Body:       res.Preference,
					SourceRef:  "kb:" + kb.PreferencesFile,
					Confidence: res.Confidence,
				}
				if err := st.UpsertMemoryEntry(ctx, userID, entry); err != nil {
					return fmt.Errorf("persist preference memory: %w", err)
				}
				sum.DBSynced = true
			case addfact.CategoryProudProject:
				if ps, ok := st.(ports.PortfolioStore); ok && res.ProudProject != nil {
					if err := ps.UpsertProudProject(ctx, userID, *res.ProudProject, ""); err != nil {
						return fmt.Errorf("persist proud project: %w", err)
					}
					sum.DBSynced = true
				}
			case addfact.CategoryComplexProblem:
				if ps, ok := st.(ports.PortfolioStore); ok && res.SolvedProblem != nil {
					if err := ps.UpsertSolvedProblem(ctx, userID, *res.SolvedProblem); err != nil {
						return fmt.Errorf("persist solved problem: %w", err)
					}
					sum.DBSynced = true
				}
			case addfact.CategoryLearnedFact, addfact.CategoryAnswerBank:
			}
		}
		colSum, err := s.collectKBInternal(ctx, userSlug, false, st, userID)
		if err != nil {
			return err
		}
		sum.KBSynced = true
		if res.Category == addfact.CategoryAnswerBank && colSum.AnswerBankSync > 0 {
			sum.DBSynced = true
		}
		sum.DurationMs = time.Since(start).Milliseconds()
		return nil
	})
	return sum, err
}

// MinePortfolio runs miners for proud projects and/or commit-history
// solved problems, persisting grounded [AUTO-MINED — REVIEW] entries to both
// Markdown and Postgres incrementally.
func (s *Service) MinePortfolio(ctx context.Context, userSlug string, mineProjects, mineProblems bool) (MineSummary, error) {
	ctx, logRun := s.startProcessLog(ctx, userSlug, "mining", "Portfolio & Problem Mining")
	ws, cfg, err := s.resolveUserAndConfig(userSlug)
	if err != nil {
		logRun.Finish(err, "")
		return MineSummary{}, err
	}
	st, owned, _, dbErr := s.openStoreIfAvailable(ctx, cfg)
	if dbErr != nil {
		logRun.Warn("mining", "postgres sync skipped", map[string]any{"error": dbErr.Error()})
		s.emitWarning("miner", ws.UserSlug, fmt.Sprintf("postgres sync skipped: %v", dbErr))
		var sum MineSummary
		mErr := s.withWorkspaceLock(ctx, nil, 0, ws.UserSlug, func() error {
			var err error
			sum, err = s.minePortfolioInternal(ctx, userSlug, mineProjects, mineProblems, nil, 0)
			return err
		})
		logRun.Finish(mErr, fmt.Sprintf("projects=%d problems=%d warnings=%d", sum.ProjectsAdded, sum.ProblemsAdded, len(sum.Warnings)))
		return sum, mErr
	}
	if st == nil {
		var sum MineSummary
		mErr := s.withWorkspaceLock(ctx, nil, 0, ws.UserSlug, func() error {
			var err error
			sum, err = s.minePortfolioInternal(ctx, userSlug, mineProjects, mineProblems, nil, 0)
			return err
		})
		logRun.Finish(mErr, fmt.Sprintf("projects=%d problems=%d warnings=%d", sum.ProjectsAdded, sum.ProblemsAdded, len(sum.Warnings)))
		return sum, mErr
	}
	if owned {
		defer st.Close()
	}
	user, uErr := st.EnsureUser(ctx, ws.UserSlug)
	if uErr != nil {
		logRun.Finish(uErr, "")
		return MineSummary{}, fmt.Errorf("ensure user for mining: %w", uErr)
	}
	var sum MineSummary
	err = s.withWorkspaceLock(ctx, st, user.ID, ws.UserSlug, func() error {
		var mErr error
		sum, mErr = s.minePortfolioInternal(ctx, userSlug, mineProjects, mineProblems, st, user.ID)
		return mErr
	})
	logRun.Finish(err, fmt.Sprintf("projects=%d problems=%d warnings=%d", sum.ProjectsAdded, sum.ProblemsAdded, len(sum.Warnings)))
	return sum, err
}

func (s *Service) minePortfolioInternal(ctx context.Context, userSlug string, mineProjects, mineProblems bool, st ports.Store, userID int64) (MineSummary, error) {
	ws, cfg, err := s.resolveUserAndConfig(userSlug)
	if err != nil {
		return MineSummary{}, err
	}
	if err := ws.EnsureDirs(); err != nil {
		return MineSummary{}, fmt.Errorf("ensure dirs: %w", err)
	}
	if !mineProjects && !mineProblems {
		mineProjects = true
		mineProblems = true
	}

	compiledRes, err := kb.Compile(ctx, ws.KBDir, ws.StateDir, s.seams.KBChunkParser)
	if err != nil {
		return MineSummary{}, fmt.Errorf("compile kb before mining: %w", err)
	}
	mst, err := miner.LoadState(ws.StateDir)
	if err != nil {
		return MineSummary{}, fmt.Errorf("load miner state: %w", err)
	}

	ghToken, _ := s.getenvNonEmpty("GITHUB_TOKEN")
	glToken, _ := s.getenvNonEmpty("GITLAB_TOKEN")
	ghBase, _ := s.getenvNonEmpty("JOBMATE_GITHUB_API_BASE")
	glBase, _ := s.getenvNonEmpty("JOBMATE_GITLAB_API_BASE")
	aiRouter := s.newAIRouter(ws.UserSlug, cfg, compiledRes.Compiled.Identity, st, userID, "portfolio:"+ws.UserSlug)
	var analyzer miner.Analyzer
	if aiRouter != nil {
		analyzer = portfolioAnalyzer{router: aiRouter}
	}

	m := miner.New(miner.Options{
		GitHubAPIBase: ghBase,
		GitLabAPIBase: glBase,
		GitHubToken:   ghToken,
		GitLabToken:   glToken,
		TargetTracks:  cfg.Filters.PrimaryTitles,
		Analyzer:      analyzer,
		OnProgress: func(stage, msg string, current, total int) {
			applog.FromContext(ctx).Info("mining_"+stage, msg, map[string]any{"current": current, "total": total})
			s.emitEvent(Event{
				Kind:      EventProgress,
				Stage:     "mining",
				Message:   msg,
				UserSlug:  ws.UserSlug,
				Timestamp: time.Now().UTC(),
				Data:      map[string]any{"phase": stage, "current": current, "total": total},
			})
		},
	})

	mRes, mineErr := m.Mine(ctx, compiledRes.Compiled, &mst, mineProjects, mineProblems)
	canceled := mineErr != nil && (errors.Is(mineErr, context.Canceled) || errors.Is(mineErr, context.DeadlineExceeded))
	if mineErr != nil && !canceled {
		return MineSummary{}, fmt.Errorf("mine portfolio: %w", mineErr)
	}
	if canceled && len(mRes.Projects) == 0 && len(mRes.Problems) == 0 && len(mRes.RejectedProjects) == 0 {
		// Still persist any cached repo/AI state accumulated before cancellation.
		if sErr := miner.SaveState(ws.StateDir, mst); sErr != nil {
			applog.FromContext(ctx).Warn("mining", "save partial miner state on cancel failed", map[string]any{"error": sErr.Error()})
		}
		return MineSummary{}, fmt.Errorf("mine portfolio: %w", mineErr)
	}
	persistCtx := ctx
	if canceled {
		var cancelPersist context.CancelFunc
		persistCtx, cancelPersist = context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancelPersist()
	}

	sum := MineSummary{
		UserSlug:         ws.UserSlug,
		ReposChecked:     mRes.ReposChecked,
		ReposNotModified: mRes.ReposNotModified,
		CommitsScanned:   mRes.CommitsScanned,
		CommitsSkipped:   mRes.CommitsSkipped,
		CommitsUnchanged: mRes.CommitsNotChanged,
		Warnings:         mRes.Warnings,
	}

	savedProjects := make([]domain.ProudProject, 0, len(mRes.Projects))
	etags := make(map[string]string, len(mRes.Projects))
	for _, mp := range mRes.Projects {
		upsert := kb.UpsertProudProjectFile
		if mp.Analyzed {
			upsert = kb.UpsertReviewedProudProjectFile
		}
		saved, changed, err := upsert(ws.KBDir, mp.Project)
		if err != nil {
			return sum, fmt.Errorf("save mined project %s: %w", mp.Project.Title, err)
		}
		savedProjects = append(savedProjects, saved)
		etags[saved.ID] = mp.SourceETag
		if changed {
			sum.ProjectsAdded++
		}
	}
	savedProblems := make([]domain.SolvedProblem, 0, len(mRes.Problems))
	for _, prob := range mRes.Problems {
		saved, changed, err := kb.UpsertSolvedProblemFile(ws.KBDir, prob)
		if err != nil {
			return sum, fmt.Errorf("save mined problem %s: %w", prob.Title, err)
		}
		savedProblems = append(savedProblems, saved)
		if changed {
			sum.ProblemsAdded++
		}
	}

	var removedProjectIDs []string
	for _, rp := range mRes.RejectedProjects {
		removedIDs, err := kb.RemoveAutoMinedProjectFile(ws.KBDir, rp)
		if err != nil {
			return sum, fmt.Errorf("drop rejected project %s: %w", rp.Title, err)
		}
		removedProjectIDs = append(removedProjectIDs, removedIDs...)
		sum.ProjectsRemoved += len(removedIDs)
	}

	recompiledWithDB := false
	if sum.ProjectsAdded > 0 || sum.ProblemsAdded > 0 || sum.ProjectsRemoved > 0 {
		// Recompile without re-triggering recursive auto-mining.
		if _, err := s.collectKBWithStore(persistCtx, ws.UserSlug, false, false, st, userID, true); err != nil {
			return sum, err
		}
		recompiledWithDB = st != nil
	}

	owned := false
	if st == nil {
		var dbErr error
		st, owned, _, dbErr = s.openStoreIfAvailable(persistCtx, cfg)
		if dbErr != nil {
			sum.Warnings = append(sum.Warnings, fmt.Sprintf("postgres sync skipped: %v", dbErr))
			st = nil
		}
	}
	if st != nil {
		if owned {
			defer st.Close()
		}
		if ps, ok := st.(ports.PortfolioStore); ok {
			if userID == 0 {
				user, uErr := st.EnsureUser(persistCtx, ws.UserSlug)
				if uErr != nil {
					return sum, fmt.Errorf("ensure user for mining sync: %w", uErr)
				}
				userID = user.ID
			}
			for _, sp := range savedProjects {
				// Avoid redundant DB write after collectKBWithStore unless we have a fresh ETag to persist.
				if recompiledWithDB && etags[sp.ID] == "" {
					continue
				}
				// Persist saved (not raw mp.Project) so user-confirmed edits stay intact.
				if err := ps.UpsertProudProject(persistCtx, userID, sp, etags[sp.ID]); err != nil {
					return sum, fmt.Errorf("upsert mined project: %w", err)
				}
			}
			if !recompiledWithDB {
				for _, sp := range savedProblems {
					if err := ps.UpsertSolvedProblem(persistCtx, userID, sp); err != nil {
						return sum, fmt.Errorf("upsert mined problem: %w", err)
					}
				}
				for _, rid := range removedProjectIDs {
					if _, err := ps.DeleteProudProject(persistCtx, userID, rid); err != nil {
						return sum, fmt.Errorf("delete rejected project %s: %w", rid, err)
					}
				}
			}
		}
	}

	// Persist miner cursor/ETag state only after KB markdown and DB upserts succeed.
	if err := miner.SaveState(ws.StateDir, mst); err != nil {
		return sum, fmt.Errorf("save miner state: %w", err)
	}

	for _, w := range sum.Warnings {
		applog.FromContext(ctx).Warn("mining", w, nil)
		s.emitWarning("miner", ws.UserSlug, w)
	}
	if canceled {
		return sum, fmt.Errorf("mine portfolio: %w", mineErr)
	}
	return sum, nil
}

func isValidItemStatus(st domain.ItemStatus) bool {
	switch st {
	case domain.ItemConfirmed, domain.ItemAutoMined, domain.ItemArchived:
		return true
	default:
		return false
	}
}

func (s *Service) openPortfolioStore(ctx context.Context, cfg config.Config, userSlug string, ensureUser bool) (ports.Store, bool, int64, bool, error) {
	st, owned, _, dbErr := s.openStoreIfAvailable(ctx, cfg)
	if dbErr != nil {
		return nil, false, 0, false, dbErr
	}
	if st == nil {
		return nil, false, 0, false, nil
	}
	if ensureUser {
		user, uErr := st.EnsureUser(ctx, userSlug)
		if uErr != nil {
			if owned {
				st.Close()
			}
			return nil, false, 0, false, fmt.Errorf("ensure user for portfolio: %w", uErr)
		}
		return st, owned, user.ID, true, nil
	}
	user, found, fErr := st.FindUser(ctx, userSlug)
	if fErr != nil {
		if owned {
			st.Close()
		}
		return nil, false, 0, false, fmt.Errorf("find user for portfolio: %w", fErr)
	}
	return st, owned, user.ID, found, nil
}

func (s *Service) ListProudProjects(ctx context.Context, userSlug string) ([]domain.ProudProject, error) {
	ws, cfg, err := s.resolveUserAndConfig(userSlug)
	if err != nil {
		return nil, err
	}
	st, owned, userID, found, dbErr := s.openPortfolioStore(ctx, cfg, ws.UserSlug, false)
	if dbErr != nil {
		return nil, dbErr
	}
	if st != nil {
		if owned {
			defer st.Close()
		}
		if ps, ok := st.(ports.PortfolioStore); ok && found {
			items, lErr := ps.ListProudProjects(ctx, userID)
			if lErr != nil {
				return nil, fmt.Errorf("list proud projects from store: %w", lErr)
			}
			return items, nil
		}
	}
	items, err := kb.ReadProudProjectsFile(ws.KBDir)
	if err != nil {
		return nil, fmt.Errorf("read proud projects: %w", err)
	}
	return items, nil
}

func (s *Service) AddProudProject(ctx context.Context, userSlug string, p domain.ProudProject) (domain.ProudProject, error) {
	ws, cfg, err := s.resolveUserAndConfig(userSlug)
	if err != nil {
		return domain.ProudProject{}, err
	}
	p.Title = strings.TrimSpace(p.Title)
	if p.Title == "" {
		return domain.ProudProject{}, domain.NewError(domain.ErrKindValidationFailed, "app.AddProudProject", "title required", domain.ErrValidationFailed)
	}
	if p.Status == "" {
		p.Status = domain.ItemConfirmed
	} else if !isValidItemStatus(p.Status) {
		return domain.ProudProject{}, domain.NewError(domain.ErrKindValidationFailed, "app.AddProudProject", fmt.Sprintf("invalid status %q", p.Status), domain.ErrValidationFailed)
	}
	st, owned, userID, _, dbErr := s.openPortfolioStore(ctx, cfg, ws.UserSlug, true)
	if dbErr != nil {
		s.emitWarning("portfolio", ws.UserSlug, fmt.Sprintf("skipping postgres sync: %v", dbErr))
		st = nil
		owned = false
	}
	if owned && st != nil {
		defer st.Close()
	}
	var saved domain.ProudProject
	err = s.withWorkspaceLock(ctx, st, userID, ws.UserSlug, func() error {
		var uErr error
		saved, _, uErr = kb.UpsertProudProjectFile(ws.KBDir, p)
		if uErr != nil {
			return fmt.Errorf("upsert proud project file: %w", uErr)
		}
		if ps, ok := st.(ports.PortfolioStore); ok && st != nil {
			if dErr := ps.UpsertProudProject(ctx, userID, saved, ""); dErr != nil {
				return fmt.Errorf("upsert proud project db: %w", dErr)
			}
		}
		if _, cErr := s.collectKBWithStore(ctx, ws.UserSlug, false, false, st, userID, true); cErr != nil {
			return cErr
		}
		return nil
	})
	return saved, err
}

func (s *Service) EditProudProject(ctx context.Context, userSlug, idOrTitle string, patch ProjectPatch) (domain.ProudProject, error) {
	ws, cfg, err := s.resolveUserAndConfig(userSlug)
	if err != nil {
		return domain.ProudProject{}, err
	}
	if patch.Title != nil && strings.TrimSpace(*patch.Title) == "" {
		return domain.ProudProject{}, domain.NewError(domain.ErrKindValidationFailed, "app.EditProudProject", "title cannot be empty", domain.ErrValidationFailed)
	}
	if patch.Status != nil && !isValidItemStatus(*patch.Status) {
		return domain.ProudProject{}, domain.NewError(domain.ErrKindValidationFailed, "app.EditProudProject", fmt.Sprintf("invalid status %q", *patch.Status), domain.ErrValidationFailed)
	}
	st, owned, userID, _, dbErr := s.openPortfolioStore(ctx, cfg, ws.UserSlug, true)
	if dbErr != nil {
		s.emitWarning("portfolio", ws.UserSlug, fmt.Sprintf("skipping postgres sync: %v", dbErr))
		st = nil
		owned = false
	}
	if owned && st != nil {
		defer st.Close()
	}
	var updated domain.ProudProject
	err = s.withWorkspaceLock(ctx, st, userID, ws.UserSlug, func() error {
		items, rErr := kb.ReadProudProjectsFile(ws.KBDir)
		if rErr != nil {
			return fmt.Errorf("read proud projects: %w", rErr)
		}
		idx := -1
		for i := range items {
			if items[i].ID == idOrTitle || strings.EqualFold(items[i].Title, idOrTitle) {
				idx = i
				break
			}
		}
		if idx < 0 {
			return domain.NewError(domain.ErrKindNotFound, "app.EditProudProject", idOrTitle, domain.ErrNotFound)
		}
		p := items[idx]
		if patch.Title != nil {
			p.Title = strings.TrimSpace(*patch.Title)
		}
		if patch.RepoURL != nil {
			p.RepoURL = *patch.RepoURL
		}
		if patch.LiveURL != nil {
			p.LiveURL = *patch.LiveURL
		}
		if patch.Summary != nil {
			p.Summary = *patch.Summary
		}
		if patch.Stack != nil {
			p.Stack = patch.Stack
		}
		if patch.Architecture != nil {
			p.ArchitectureHighlights = patch.Architecture
		}
		if patch.Impact != nil {
			p.ImpactMetrics = patch.Impact
		}
		if patch.Status != nil {
			p.Status = *patch.Status
		}
		items[idx] = p
		updated = p
		if wErr := kb.WriteProudProjectsFile(ws.KBDir, items); wErr != nil {
			return fmt.Errorf("write proud projects: %w", wErr)
		}
		if ps, ok := st.(ports.PortfolioStore); ok && st != nil {
			if dErr := ps.UpsertProudProject(ctx, userID, p, ""); dErr != nil {
				return fmt.Errorf("upsert proud project db: %w", dErr)
			}
		}
		if _, cErr := s.collectKBWithStore(ctx, ws.UserSlug, false, false, st, userID, true); cErr != nil {
			return cErr
		}
		return nil
	})
	return updated, err
}

func (s *Service) RemoveProudProject(ctx context.Context, userSlug, idOrTitle string) (domain.ProudProject, error) {
	ws, cfg, err := s.resolveUserAndConfig(userSlug)
	if err != nil {
		return domain.ProudProject{}, err
	}
	st, owned, userID, foundUser, dbErr := s.openPortfolioStore(ctx, cfg, ws.UserSlug, false)
	if dbErr != nil {
		s.emitWarning("portfolio", ws.UserSlug, fmt.Sprintf("skipping postgres sync: %v", dbErr))
		st = nil
		owned = false
	}
	if owned && st != nil {
		defer st.Close()
	}
	lockStore := st
	if !foundUser {
		lockStore = nil
	}
	var removed domain.ProudProject
	err = s.withWorkspaceLock(ctx, lockStore, userID, ws.UserSlug, func() error {
		var found bool
		var rErr error
		removed, found, rErr = kb.RemoveProudProjectFile(ws.KBDir, idOrTitle)
		if rErr != nil {
			return fmt.Errorf("remove proud project file: %w", rErr)
		}
		if !found {
			return domain.NewError(domain.ErrKindNotFound, "app.RemoveProudProject", idOrTitle, domain.ErrNotFound)
		}
		if ps, ok := st.(ports.PortfolioStore); ok && st != nil && foundUser {
			if _, dErr := ps.DeleteProudProject(ctx, userID, removed.ID); dErr != nil {
				return fmt.Errorf("delete proud project db: %w", dErr)
			}
		}
		if _, cErr := s.collectKBWithStore(ctx, ws.UserSlug, false, false, st, userID, true); cErr != nil {
			return cErr
		}
		return nil
	})
	return removed, err
}

func (s *Service) ListSolvedProblems(ctx context.Context, userSlug string) ([]domain.SolvedProblem, error) {
	ws, cfg, err := s.resolveUserAndConfig(userSlug)
	if err != nil {
		return nil, err
	}
	st, owned, userID, found, dbErr := s.openPortfolioStore(ctx, cfg, ws.UserSlug, false)
	if dbErr != nil {
		return nil, dbErr
	}
	if st != nil {
		if owned {
			defer st.Close()
		}
		if ps, ok := st.(ports.PortfolioStore); ok && found {
			items, lErr := ps.ListSolvedProblems(ctx, userID)
			if lErr != nil {
				return nil, fmt.Errorf("list solved problems from store: %w", lErr)
			}
			return items, nil
		}
	}
	items, err := kb.ReadSolvedProblemsFile(ws.KBDir)
	if err != nil {
		return nil, fmt.Errorf("read solved problems: %w", err)
	}
	return items, nil
}

func (s *Service) AddSolvedProblem(ctx context.Context, userSlug string, p domain.SolvedProblem) (domain.SolvedProblem, error) {
	ws, cfg, err := s.resolveUserAndConfig(userSlug)
	if err != nil {
		return domain.SolvedProblem{}, err
	}
	p.Title = strings.TrimSpace(p.Title)
	if p.Title == "" {
		return domain.SolvedProblem{}, domain.NewError(domain.ErrKindValidationFailed, "app.AddSolvedProblem", "title required", domain.ErrValidationFailed)
	}
	if p.Status == "" {
		p.Status = domain.ItemConfirmed
	} else if !isValidItemStatus(p.Status) {
		return domain.SolvedProblem{}, domain.NewError(domain.ErrKindValidationFailed, "app.AddSolvedProblem", fmt.Sprintf("invalid status %q", p.Status), domain.ErrValidationFailed)
	}
	st, owned, userID, _, dbErr := s.openPortfolioStore(ctx, cfg, ws.UserSlug, true)
	if dbErr != nil {
		s.emitWarning("portfolio", ws.UserSlug, fmt.Sprintf("skipping postgres sync: %v", dbErr))
		st = nil
		owned = false
	}
	if owned && st != nil {
		defer st.Close()
	}
	var saved domain.SolvedProblem
	err = s.withWorkspaceLock(ctx, st, userID, ws.UserSlug, func() error {
		var uErr error
		saved, _, uErr = kb.UpsertSolvedProblemFile(ws.KBDir, p)
		if uErr != nil {
			return fmt.Errorf("upsert solved problem file: %w", uErr)
		}
		if ps, ok := st.(ports.PortfolioStore); ok && st != nil {
			if dErr := ps.UpsertSolvedProblem(ctx, userID, saved); dErr != nil {
				return fmt.Errorf("upsert solved problem db: %w", dErr)
			}
		}
		if _, cErr := s.collectKBWithStore(ctx, ws.UserSlug, false, false, st, userID, true); cErr != nil {
			return cErr
		}
		return nil
	})
	return saved, err
}

func (s *Service) EditSolvedProblem(ctx context.Context, userSlug, idOrTitle string, patch ProblemPatch) (domain.SolvedProblem, error) {
	ws, cfg, err := s.resolveUserAndConfig(userSlug)
	if err != nil {
		return domain.SolvedProblem{}, err
	}
	if patch.Title != nil && strings.TrimSpace(*patch.Title) == "" {
		return domain.SolvedProblem{}, domain.NewError(domain.ErrKindValidationFailed, "app.EditSolvedProblem", "title cannot be empty", domain.ErrValidationFailed)
	}
	if patch.Status != nil && !isValidItemStatus(*patch.Status) {
		return domain.SolvedProblem{}, domain.NewError(domain.ErrKindValidationFailed, "app.EditSolvedProblem", fmt.Sprintf("invalid status %q", *patch.Status), domain.ErrValidationFailed)
	}
	st, owned, userID, _, dbErr := s.openPortfolioStore(ctx, cfg, ws.UserSlug, true)
	if dbErr != nil {
		s.emitWarning("portfolio", ws.UserSlug, fmt.Sprintf("skipping postgres sync: %v", dbErr))
		st = nil
		owned = false
	}
	if owned && st != nil {
		defer st.Close()
	}
	var updated domain.SolvedProblem
	err = s.withWorkspaceLock(ctx, st, userID, ws.UserSlug, func() error {
		items, rErr := kb.ReadSolvedProblemsFile(ws.KBDir)
		if rErr != nil {
			return fmt.Errorf("read solved problems: %w", rErr)
		}
		idx := -1
		for i := range items {
			if items[i].ID == idOrTitle || strings.EqualFold(items[i].Title, idOrTitle) {
				idx = i
				break
			}
		}
		if idx < 0 {
			return domain.NewError(domain.ErrKindNotFound, "app.EditSolvedProblem", idOrTitle, domain.ErrNotFound)
		}
		p := items[idx]
		if patch.Title != nil {
			p.Title = strings.TrimSpace(*patch.Title)
		}
		if patch.ProjectRef != nil {
			p.ProjectRef = *patch.ProjectRef
		}
		if patch.CommitSHA != nil {
			p.CommitSHA = *patch.CommitSHA
		}
		if patch.CommitURL != nil {
			p.CommitURL = *patch.CommitURL
		}
		if patch.Symptom != nil {
			p.Symptom = *patch.Symptom
		}
		if patch.RootCause != nil {
			p.RootCause = *patch.RootCause
		}
		if patch.SolutionAndTradeoffs != nil {
			p.SolutionAndTradeoffs = *patch.SolutionAndTradeoffs
		}
		if patch.Impact != nil {
			p.Impact = *patch.Impact
		}
		if patch.Tags != nil {
			p.Tags = patch.Tags
		}
		if patch.Status != nil {
			p.Status = *patch.Status
		}
		items[idx] = p
		updated = p
		if wErr := kb.WriteSolvedProblemsFile(ws.KBDir, items); wErr != nil {
			return fmt.Errorf("write solved problems: %w", wErr)
		}
		if ps, ok := st.(ports.PortfolioStore); ok && st != nil {
			if dErr := ps.UpsertSolvedProblem(ctx, userID, p); dErr != nil {
				return fmt.Errorf("upsert solved problem db: %w", dErr)
			}
		}
		if _, cErr := s.collectKBWithStore(ctx, ws.UserSlug, false, false, st, userID, true); cErr != nil {
			return cErr
		}
		return nil
	})
	return updated, err
}

func (s *Service) RemoveSolvedProblem(ctx context.Context, userSlug, idOrTitle string) (domain.SolvedProblem, error) {
	ws, cfg, err := s.resolveUserAndConfig(userSlug)
	if err != nil {
		return domain.SolvedProblem{}, err
	}
	st, owned, userID, foundUser, dbErr := s.openPortfolioStore(ctx, cfg, ws.UserSlug, false)
	if dbErr != nil {
		s.emitWarning("portfolio", ws.UserSlug, fmt.Sprintf("skipping postgres sync: %v", dbErr))
		st = nil
		owned = false
	}
	if owned && st != nil {
		defer st.Close()
	}
	lockStore := st
	if !foundUser {
		lockStore = nil
	}
	var removed domain.SolvedProblem
	err = s.withWorkspaceLock(ctx, lockStore, userID, ws.UserSlug, func() error {
		var found bool
		var rErr error
		removed, found, rErr = kb.RemoveSolvedProblemFile(ws.KBDir, idOrTitle)
		if rErr != nil {
			return fmt.Errorf("remove solved problem file: %w", rErr)
		}
		if !found {
			return domain.NewError(domain.ErrKindNotFound, "app.RemoveSolvedProblem", idOrTitle, domain.ErrNotFound)
		}
		if ps, ok := st.(ports.PortfolioStore); ok && st != nil && foundUser {
			if _, dErr := ps.DeleteSolvedProblem(ctx, userID, removed.ID); dErr != nil {
				return fmt.Errorf("delete solved problem db: %w", dErr)
			}
		}
		if _, cErr := s.collectKBWithStore(ctx, ws.UserSlug, false, false, st, userID, true); cErr != nil {
			return cErr
		}
		return nil
	})
	return removed, err
}

func (s *Service) getenvNonEmpty(key string) (string, bool) {
	if s.getenv == nil {
		return "", false
	}
	v := strings.TrimSpace(s.getenv(key))
	return v, v != ""
}

func (s *Service) emitWarning(stage, userSlug, msg string) {
	s.emitEvent(Event{
		Kind:      EventWarning,
		Stage:     stage,
		Message:   msg,
		UserSlug:  userSlug,
		Timestamp: time.Now().UTC(),
	})
}
