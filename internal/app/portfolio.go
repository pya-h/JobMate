package app

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/pya-h/JobMate/internal/ai/router"
	"github.com/pya-h/JobMate/internal/compute"
	"github.com/pya-h/JobMate/internal/config"
	"github.com/pya-h/JobMate/internal/domain"
	"github.com/pya-h/JobMate/internal/kb"
	"github.com/pya-h/JobMate/internal/kb/addfact"
	"github.com/pya-h/JobMate/internal/kb/miner"
	"github.com/pya-h/JobMate/internal/ports"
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
	ReposChecked     int      `json:"repos_checked"`
	ReposNotModified int      `json:"repos_not_modified"`
	CommitsScanned   int      `json:"commits_scanned"`
	CommitsSkipped   int      `json:"commits_skipped"`
	CommitsUnchanged int      `json:"commits_unchanged_repos"`
	Warnings         []string `json:"warnings,omitempty"`
}

type ProjectPatch struct {
	Title        *string
	RepoURL      *string
	LiveURL      *string
	Summary      *string
	Stack        []string
	Architecture []string
	Impact       []string
	Status       *domain.ItemStatus
}

type ProblemPatch struct {
	Title                *string
	ProjectRef           *string
	CommitSHA            *string
	CommitURL            *string
	Symptom              *string
	RootCause            *string
	SolutionAndTradeoffs *string
	Impact               *string
	Tags                 []string
	Status               *domain.ItemStatus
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

	var fallback addfact.FallbackClassifier
	if provs, _, _ := s.BuildProviders(cfg); len(provs) > 0 {
		fallback = router.New(router.Options{
			Mode:                   domain.AIMode(cfg.AI.Mode),
			ForceCheapForTrivial:   cfg.AI.ForceCheapForTrivial,
			AllowTrainingProviders: cfg.Privacy.AllowTrainingProviders,
			RedactPIIForCloud:      cfg.Privacy.RedactPIIForCloud,
		}, provs...)
	}

	res, err := addfact.Apply(ctx, ws.KBDir, text, confirmed, time.Now().UTC(), fallback)
	if err != nil {
		return AddFactSummary{}, fmt.Errorf("apply add-fact: %w", err)
	}

	sum := AddFactSummary{
		UserSlug: ws.UserSlug,
		Result:   res,
	}

	st, owned, _, dbErr := s.openStoreIfAvailable(ctx, cfg)
	if dbErr != nil {
		s.emitWarning("add-fact", ws.UserSlug, fmt.Sprintf("skipping postgres projection: %v", dbErr))
	} else if st != nil {
		if owned {
			defer st.Close()
		}
		user, uErr := st.EnsureUser(ctx, ws.UserSlug)
		if uErr != nil {
			return sum, fmt.Errorf("ensure user for add-fact: %w", uErr)
		}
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
			if err := st.UpsertMemoryEntry(ctx, user.ID, entry); err != nil {
				return sum, fmt.Errorf("persist preference memory: %w", err)
			}
			sum.DBSynced = true
		case addfact.CategoryProudProject:
			if ps, ok := st.(ports.PortfolioStore); ok && res.ProudProject != nil {
				if err := ps.UpsertProudProject(ctx, user.ID, *res.ProudProject, ""); err != nil {
					return sum, fmt.Errorf("persist proud project: %w", err)
				}
				sum.DBSynced = true
			}
		case addfact.CategoryComplexProblem:
			if ps, ok := st.(ports.PortfolioStore); ok && res.SolvedProblem != nil {
				if err := ps.UpsertSolvedProblem(ctx, user.ID, *res.SolvedProblem); err != nil {
					return sum, fmt.Errorf("persist solved problem: %w", err)
				}
				sum.DBSynced = true
			}
		case addfact.CategoryLearnedFact, addfact.CategoryAnswerBank:
			// answer_bank syncs during CollectKB below.
		}
	}

	if _, err := s.collectKBInternal(ctx, userSlug, false); err != nil {
		return sum, err
	}
	sum.KBSynced = true
	sum.DurationMs = time.Since(start).Milliseconds()
	return sum, nil
}

// MinePortfolio runs Stage 1.5 miners for proud projects and/or commit-history
// solved problems, persisting grounded [AUTO-MINED — REVIEW] entries to both
// Markdown and Postgres incrementally.
func (s *Service) MinePortfolio(ctx context.Context, userSlug string, mineProjects, mineProblems bool) (MineSummary, error) {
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

	m := miner.New(miner.Options{
		GitHubAPIBase: ghBase,
		GitLabAPIBase: glBase,
		GitHubToken:   ghToken,
		GitLabToken:   glToken,
		TargetTracks:  cfg.Filters.PrimaryTitles,
	})

	mRes, err := m.Mine(ctx, compiledRes.Compiled, &mst, mineProjects, mineProblems)
	if err != nil {
		return MineSummary{}, fmt.Errorf("mine portfolio: %w", err)
	}
	if err := miner.SaveState(ws.StateDir, mst); err != nil {
		return MineSummary{}, fmt.Errorf("save miner state: %w", err)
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

	etags := make(map[string]string, len(mRes.Projects))
	for _, mp := range mRes.Projects {
		saved, err := kb.UpsertProudProjectFile(ws.KBDir, mp.Project)
		if err != nil {
			return sum, fmt.Errorf("save mined project %s: %w", mp.Project.Title, err)
		}
		etags[saved.ID] = mp.SourceETag
		sum.ProjectsAdded++
	}
	for _, prob := range mRes.Problems {
		if _, err := kb.UpsertSolvedProblemFile(ws.KBDir, prob); err != nil {
			return sum, fmt.Errorf("save mined problem %s: %w", prob.Title, err)
		}
		sum.ProblemsAdded++
	}

	if sum.ProjectsAdded > 0 || sum.ProblemsAdded > 0 {
		// Recompile without re-triggering Stage 1.5 recursion.
		if _, err := s.collectKBInternal(ctx, ws.UserSlug, false); err != nil {
			return sum, err
		}
	}

	st, owned, _, dbErr := s.openStoreIfAvailable(ctx, cfg)
	if dbErr != nil {
		sum.Warnings = append(sum.Warnings, fmt.Sprintf("postgres sync skipped: %v", dbErr))
	} else if st != nil {
		if owned {
			defer st.Close()
		}
		if ps, ok := st.(ports.PortfolioStore); ok {
			user, uErr := st.EnsureUser(ctx, ws.UserSlug)
			if uErr != nil {
				return sum, fmt.Errorf("ensure user for mining sync: %w", uErr)
			}
			for _, mp := range mRes.Projects {
				if err := ps.UpsertProudProject(ctx, user.ID, mp.Project, etags[mp.Project.ID]); err != nil {
					return sum, fmt.Errorf("upsert mined project: %w", err)
				}
			}
			for _, prob := range mRes.Problems {
				if err := ps.UpsertSolvedProblem(ctx, user.ID, prob); err != nil {
					return sum, fmt.Errorf("upsert mined problem: %w", err)
				}
			}
		}
	}

	for _, w := range sum.Warnings {
		s.emitWarning("miner", ws.UserSlug, w)
	}
	return sum, nil
}

func (s *Service) ListProudProjects(ctx context.Context, userSlug string) ([]domain.ProudProject, error) {
	ws, cfg, err := s.resolveUserAndConfig(userSlug)
	if err != nil {
		return nil, err
	}
	st, owned, _, dbErr := s.openStoreIfAvailable(ctx, cfg)
	if dbErr == nil && st != nil {
		if owned {
			defer st.Close()
		}
		if ps, ok := st.(ports.PortfolioStore); ok {
			if user, found, fErr := st.FindUser(ctx, ws.UserSlug); fErr == nil && found {
				if items, lErr := ps.ListProudProjects(ctx, user.ID); lErr == nil && len(items) > 0 {
					return items, nil
				}
			}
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
	if strings.TrimSpace(p.Title) == "" {
		return domain.ProudProject{}, domain.NewError(domain.ErrKindValidationFailed, "app.AddProudProject", "title required", domain.ErrValidationFailed)
	}
	if p.Status == "" {
		p.Status = domain.ItemConfirmed
	}
	saved, err := kb.UpsertProudProjectFile(ws.KBDir, p)
	if err != nil {
		return domain.ProudProject{}, fmt.Errorf("upsert proud project file: %w", err)
	}
	if err := s.syncPortfolioItemDB(ctx, cfg, ws.UserSlug, &saved, nil); err != nil {
		return saved, err
	}
	if _, err := s.collectKBInternal(ctx, ws.UserSlug, false); err != nil {
		return saved, err
	}
	return saved, nil
}

func (s *Service) EditProudProject(ctx context.Context, userSlug, idOrTitle string, patch ProjectPatch) (domain.ProudProject, error) {
	ws, cfg, err := s.resolveUserAndConfig(userSlug)
	if err != nil {
		return domain.ProudProject{}, err
	}
	items, err := kb.ReadProudProjectsFile(ws.KBDir)
	if err != nil {
		return domain.ProudProject{}, fmt.Errorf("read proud projects: %w", err)
	}
	idx := -1
	for i := range items {
		if items[i].ID == idOrTitle || strings.EqualFold(items[i].Title, idOrTitle) {
			idx = i
			break
		}
	}
	if idx < 0 {
		return domain.ProudProject{}, domain.NewError(domain.ErrKindNotFound, "app.EditProudProject", idOrTitle, domain.ErrNotFound)
	}
	p := items[idx]
	if patch.Title != nil {
		p.Title = *patch.Title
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
	if err := kb.WriteProudProjectsFile(ws.KBDir, items); err != nil {
		return domain.ProudProject{}, fmt.Errorf("write proud projects: %w", err)
	}
	if err := s.syncPortfolioItemDB(ctx, cfg, ws.UserSlug, &p, nil); err != nil {
		return p, err
	}
	if _, err := s.collectKBInternal(ctx, ws.UserSlug, false); err != nil {
		return p, err
	}
	return p, nil
}

func (s *Service) RemoveProudProject(ctx context.Context, userSlug, idOrTitle string) (domain.ProudProject, error) {
	ws, cfg, err := s.resolveUserAndConfig(userSlug)
	if err != nil {
		return domain.ProudProject{}, err
	}
	removed, found, err := kb.RemoveProudProjectFile(ws.KBDir, idOrTitle)
	if err != nil {
		return domain.ProudProject{}, fmt.Errorf("remove proud project file: %w", err)
	}
	if !found {
		return domain.ProudProject{}, domain.NewError(domain.ErrKindNotFound, "app.RemoveProudProject", idOrTitle, domain.ErrNotFound)
	}
	st, owned, _, dbErr := s.openStoreIfAvailable(ctx, cfg)
	if dbErr == nil && st != nil {
		if owned {
			defer st.Close()
		}
		if ps, ok := st.(ports.PortfolioStore); ok {
			if user, uFound, fErr := st.FindUser(ctx, ws.UserSlug); fErr == nil && uFound {
				if _, err := ps.DeleteProudProject(ctx, user.ID, removed.ID); err != nil {
					return removed, fmt.Errorf("delete proud project db: %w", err)
				}
			}
		}
	}
	if _, err := s.collectKBInternal(ctx, ws.UserSlug, false); err != nil {
		return removed, err
	}
	return removed, nil
}

func (s *Service) ListSolvedProblems(ctx context.Context, userSlug string) ([]domain.SolvedProblem, error) {
	ws, cfg, err := s.resolveUserAndConfig(userSlug)
	if err != nil {
		return nil, err
	}
	st, owned, _, dbErr := s.openStoreIfAvailable(ctx, cfg)
	if dbErr == nil && st != nil {
		if owned {
			defer st.Close()
		}
		if ps, ok := st.(ports.PortfolioStore); ok {
			if user, found, fErr := st.FindUser(ctx, ws.UserSlug); fErr == nil && found {
				if items, lErr := ps.ListSolvedProblems(ctx, user.ID); lErr == nil && len(items) > 0 {
					return items, nil
				}
			}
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
	if strings.TrimSpace(p.Title) == "" {
		return domain.SolvedProblem{}, domain.NewError(domain.ErrKindValidationFailed, "app.AddSolvedProblem", "title required", domain.ErrValidationFailed)
	}
	if p.Status == "" {
		p.Status = domain.ItemConfirmed
	}
	saved, err := kb.UpsertSolvedProblemFile(ws.KBDir, p)
	if err != nil {
		return domain.SolvedProblem{}, fmt.Errorf("upsert solved problem file: %w", err)
	}
	if err := s.syncPortfolioItemDB(ctx, cfg, ws.UserSlug, nil, &saved); err != nil {
		return saved, err
	}
	if _, err := s.collectKBInternal(ctx, ws.UserSlug, false); err != nil {
		return saved, err
	}
	return saved, nil
}

func (s *Service) EditSolvedProblem(ctx context.Context, userSlug, idOrTitle string, patch ProblemPatch) (domain.SolvedProblem, error) {
	ws, cfg, err := s.resolveUserAndConfig(userSlug)
	if err != nil {
		return domain.SolvedProblem{}, err
	}
	items, err := kb.ReadSolvedProblemsFile(ws.KBDir)
	if err != nil {
		return domain.SolvedProblem{}, fmt.Errorf("read solved problems: %w", err)
	}
	idx := -1
	for i := range items {
		if items[i].ID == idOrTitle || strings.EqualFold(items[i].Title, idOrTitle) {
			idx = i
			break
		}
	}
	if idx < 0 {
		return domain.SolvedProblem{}, domain.NewError(domain.ErrKindNotFound, "app.EditSolvedProblem", idOrTitle, domain.ErrNotFound)
	}
	p := items[idx]
	if patch.Title != nil {
		p.Title = *patch.Title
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
	if err := kb.WriteSolvedProblemsFile(ws.KBDir, items); err != nil {
		return domain.SolvedProblem{}, fmt.Errorf("write solved problems: %w", err)
	}
	if err := s.syncPortfolioItemDB(ctx, cfg, ws.UserSlug, nil, &p); err != nil {
		return p, err
	}
	if _, err := s.collectKBInternal(ctx, ws.UserSlug, false); err != nil {
		return p, err
	}
	return p, nil
}

func (s *Service) RemoveSolvedProblem(ctx context.Context, userSlug, idOrTitle string) (domain.SolvedProblem, error) {
	ws, cfg, err := s.resolveUserAndConfig(userSlug)
	if err != nil {
		return domain.SolvedProblem{}, err
	}
	removed, found, err := kb.RemoveSolvedProblemFile(ws.KBDir, idOrTitle)
	if err != nil {
		return domain.SolvedProblem{}, fmt.Errorf("remove solved problem file: %w", err)
	}
	if !found {
		return domain.SolvedProblem{}, domain.NewError(domain.ErrKindNotFound, "app.RemoveSolvedProblem", idOrTitle, domain.ErrNotFound)
	}
	st, owned, _, dbErr := s.openStoreIfAvailable(ctx, cfg)
	if dbErr == nil && st != nil {
		if owned {
			defer st.Close()
		}
		if ps, ok := st.(ports.PortfolioStore); ok {
			if user, uFound, fErr := st.FindUser(ctx, ws.UserSlug); fErr == nil && uFound {
				if _, err := ps.DeleteSolvedProblem(ctx, user.ID, removed.ID); err != nil {
					return removed, fmt.Errorf("delete solved problem db: %w", err)
				}
			}
		}
	}
	if _, err := s.collectKBInternal(ctx, ws.UserSlug, false); err != nil {
		return removed, err
	}
	return removed, nil
}

func (s *Service) syncPortfolioItemDB(ctx context.Context, cfg config.Config, userSlug string, proj *domain.ProudProject, prob *domain.SolvedProblem) error {
	st, owned, _, dbErr := s.openStoreIfAvailable(ctx, cfg)
	if dbErr != nil {
		s.emitWarning("portfolio", userSlug, fmt.Sprintf("skipping postgres sync: %v", dbErr))
		return nil
	}
	if st == nil {
		return nil
	}
	if owned {
		defer st.Close()
	}
	ps, ok := st.(ports.PortfolioStore)
	if !ok {
		return nil
	}
	user, err := st.EnsureUser(ctx, userSlug)
	if err != nil {
		return fmt.Errorf("ensure user for portfolio sync: %w", err)
	}
	if proj != nil {
		if err := ps.UpsertProudProject(ctx, user.ID, *proj, ""); err != nil {
			return fmt.Errorf("upsert proud project db: %w", err)
		}
	}
	if prob != nil {
		if err := ps.UpsertSolvedProblem(ctx, user.ID, *prob); err != nil {
			return fmt.Errorf("upsert solved problem db: %w", err)
		}
	}
	return nil
}

func (s *Service) getenvNonEmpty(key string) (string, bool) {
	if s.getenv == nil {
		return "", false
	}
	v := strings.TrimSpace(s.getenv(key))
	return v, v != ""
}

func (s *Service) emitWarning(stage, userSlug, msg string) {
	s.events.Emit(Event{
		Kind:      EventWarning,
		Stage:     stage,
		Message:   msg,
		UserSlug:  userSlug,
		Timestamp: time.Now().UTC(),
	})
}
