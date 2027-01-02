package miner

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/pya-h/JobMate/internal/applog"
	"github.com/pya-h/JobMate/internal/compute"
	"github.com/pya-h/JobMate/internal/domain"
	"github.com/pya-h/JobMate/internal/kb"
	"github.com/pya-h/JobMate/internal/netguard"
)

const (
	defaultGitHubAPIBase = "https://api.github.com"
	defaultGitLabAPIBase = "https://gitlab.com/api/v4"
	defaultTimeout       = 20 * time.Second
	maxAPIResponseBytes  = 4 * 1024 * 1024
	maxReposToInspect    = 20
	maxProudProjects     = 8
	maxCommitsPerRepo    = 30
	minProjectScore      = 3.0
	maxCommitFilesForAI  = 10
	maxPatchFilesForAI   = 5
	maxPatchRunesForAI   = 1600
)

type Options struct {
	GitHubAPIBase string
	GitLabAPIBase string
	GitHubToken   string
	GitLabToken   string
	HTTPClient    *http.Client
	TargetTracks  []string
	Now           func() time.Time
	Analyzer      Analyzer
	OnProgress    func(stage, msg string, current, total int)
}

type Miner struct {
	opts Options
	now  func() time.Time
}

type MinedProject struct {
	Project    domain.ProudProject
	SourceETag string
	Evidence   string `json:"-"`
	// Analyzed marks text already reviewed by the AI analyzer, so callers
	// replace earlier deterministic summaries instead of merging with them.
	Analyzed bool `json:"-"`
}

type Analyzer interface {
	FinalizeProjects(context.Context, []ProjectCandidate) ([]ProjectAnalysis, error)
	FinalizeProblems(context.Context, []ProblemCandidate) ([]ProblemGroup, error)
}

type ProjectCandidate struct {
	Project    domain.ProudProject `json:"project"`
	SourceETag string              `json:"-"`
	Evidence   string              `json:"evidence"`
	Analyzed   bool                `json:"-"`
}

type ProjectAnalysisCacheEntry struct {
	EvidenceHash string          `json:"evidence_hash"`
	Analysis     ProjectAnalysis `json:"analysis"`
}

type ProjectAnalysis struct {
	ProjectID              string   `json:"project_id"`
	Keep                   *bool    `json:"keep,omitempty"`
	RejectReason           string   `json:"reject_reason,omitempty"`
	Summary                string   `json:"summary"`
	ArchitectureHighlights []string `json:"architecture_highlights"`
	ImpactMetrics          []string `json:"impact_metrics"`
}

type ChangedFile struct {
	Path      string `json:"path"`
	Status    string `json:"status,omitempty"`
	Additions int    `json:"additions,omitempty"`
	Deletions int    `json:"deletions,omitempty"`
	Patch     string `json:"patch,omitempty"`
}

type CommitEvidence struct {
	SHA            string               `json:"sha"`
	URL            string               `json:"url"`
	Message        string               `json:"message"`
	SignalTags     []string             `json:"signal_tags,omitempty"`
	MeasuredImpact string               `json:"measured_impact,omitempty"`
	Files          []ChangedFile        `json:"files"`
	Fallback       domain.SolvedProblem `json:"-"`
}

type ProblemCandidate struct {
	ProjectRef        string                 `json:"project_ref"`
	RepoDescription   string                 `json:"repo_description,omitempty"`
	PrimaryLanguage   string                 `json:"primary_language,omitempty"`
	RepoReadmeExcerpt string                 `json:"repo_readme_excerpt,omitempty"`
	Commits           []CommitEvidence       `json:"commits"`
	ExistingProblems  []domain.SolvedProblem `json:"existing_problems,omitempty"`
	NewestSHA         string                 `json:"-"`
}

type ProblemGroup struct {
	ProjectRef           string   `json:"project_ref"`
	ExistingProblemID    string   `json:"existing_problem_id,omitempty"`
	CommitSHAs           []string `json:"commit_shas"`
	Title                string   `json:"title"`
	Symptom              string   `json:"symptom"`
	RootCause            string   `json:"root_cause"`
	SolutionAndTradeoffs string   `json:"solution_and_tradeoffs"`
	Impact               string   `json:"impact,omitempty"`
}

type Result struct {
	Projects []MinedProject `json:"projects"`
	// RejectedProjects lists candidates the AI analyzer judged low-value so
	// callers can drop earlier auto-mined copies of them.
	RejectedProjects  []domain.ProudProject  `json:"rejected_projects,omitempty"`
	Problems          []domain.SolvedProblem `json:"problems"`
	ReposChecked      int                    `json:"repos_checked"`
	ReposNotModified  int                    `json:"repos_not_modified"`
	CommitsScanned    int                    `json:"commits_scanned"`
	CommitsSkipped    int                    `json:"commits_skipped"`
	CommitsNotChanged int                    `json:"commits_unchanged_repos"`
	Warnings          []string               `json:"warnings,omitempty"`
}

func New(opts Options) *Miner {
	if opts.GitHubAPIBase == "" {
		opts.GitHubAPIBase = defaultGitHubAPIBase
	}
	opts.GitHubAPIBase = strings.TrimRight(opts.GitHubAPIBase, "/")
	if opts.GitLabAPIBase == "" {
		opts.GitLabAPIBase = defaultGitLabAPIBase
	}
	opts.GitLabAPIBase = strings.TrimRight(opts.GitLabAPIBase, "/")
	if opts.HTTPClient == nil {
		opts.HTTPClient = &http.Client{
			Timeout: defaultTimeout,
			CheckRedirect: func(req *http.Request, via []*http.Request) error {
				if len(via) >= netguard.DefaultMaxRedirects {
					return fmt.Errorf("stopped after %d redirects", netguard.DefaultMaxRedirects)
				}
				if len(via) > 0 && !strings.EqualFold(via[len(via)-1].URL.Hostname(), req.URL.Hostname()) {
					req.Header.Del("Authorization")
					req.Header.Del("PRIVATE-TOKEN")
				}
				return nil
			},
		}
	}
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	return &Miner{opts: opts, now: nowFn}
}

type ghRepo struct {
	Name        string    `json:"name"`
	FullName    string    `json:"full_name"`
	HTMLURL     string    `json:"html_url"`
	Homepage    string    `json:"homepage"`
	Description string    `json:"description"`
	Language    string    `json:"language"`
	Topics      []string  `json:"topics"`
	Fork        bool      `json:"fork"`
	Archived    bool      `json:"archived"`
	IsTemplate  bool      `json:"is_template"`
	Size        int       `json:"size"`
	Stargazers  int       `json:"stargazers_count"`
	PushedAt    time.Time `json:"pushed_at"`
	Owner       struct {
		Login string `json:"login"`
		Type  string `json:"type"`
	} `json:"owner"`
}

type ghCommitSummary struct {
	SHA     string `json:"sha"`
	HTMLURL string `json:"html_url"`
	Commit  struct {
		Message string `json:"message"`
		Author  struct {
			Name  string    `json:"name"`
			Email string    `json:"email"`
			Date  time.Time `json:"date"`
		} `json:"author"`
	} `json:"commit"`
	Author *struct {
		Login string `json:"login"`
	} `json:"author"`
}

type ghCommitDetail struct {
	SHA     string `json:"sha"`
	HTMLURL string `json:"html_url"`
	Commit  struct {
		Message string `json:"message"`
	} `json:"commit"`
	Stats struct {
		Additions int `json:"additions"`
		Deletions int `json:"deletions"`
		Total     int `json:"total"`
	} `json:"stats"`
	Files []struct {
		Filename  string `json:"filename"`
		Status    string `json:"status"`
		Additions int    `json:"additions"`
		Deletions int    `json:"deletions"`
		Changes   int    `json:"changes"`
		Patch     string `json:"patch"`
	} `json:"files"`
}

// Mine evaluates linked GitHub/GitLab repositories and KB projects, updating
// state with ETags and last-scanned commit SHAs incrementally.
func (m *Miner) Mine(ctx context.Context, compiled domain.CompiledKB, st *State, mineProjects, mineProblems bool) (Result, error) {
	if st == nil {
		st = &State{
			RepoETags:            make(map[string]string),
			ReadmeCache:          make(map[string]string),
			RepoCache:            make(map[string][]ghRepo),
			ProjectAnalysisCache: make(map[string]ProjectAnalysisCacheEntry),
			LastCommitSHA:        make(map[string]string),
		}
	}
	if st.RepoETags == nil {
		st.RepoETags = make(map[string]string)
	}
	if st.ReadmeCache == nil {
		st.ReadmeCache = make(map[string]string)
	}
	if st.RepoCache == nil {
		st.RepoCache = make(map[string][]ghRepo)
	}
	if st.ProjectAnalysisCache == nil {
		st.ProjectAnalysisCache = make(map[string]ProjectAnalysisCacheEntry)
	}
	if st.LastCommitSHA == nil {
		st.LastCommitSHA = make(map[string]string)
	}

	var res Result
	// incomplete keeps the links hash unsaved so the next KB collection retries
	// mining instead of treating a transient GitHub or AI failure as done.
	incomplete := false
	markFailure := func(err error) {
		if !domain.IsKind(err, domain.ErrKindNotFound) {
			incomplete = true
		}
	}
	logRun := applog.FromContext(ctx)
	emitProg := func(stage, msg string, cur, total int) {
		if m.opts.OnProgress != nil {
			m.opts.OnProgress(stage, msg, cur, total)
		}
	}
	users, explicitRepos := extractGitHubTargets(compiled)
	logRun.Info("mining", "extracted GitHub targets", map[string]any{"accounts": users, "explicit_repos": explicitRepos})

	var repos []ghRepo
	for _, user := range users {
		listURL := fmt.Sprintf("%s/users/%s/repos?sort=pushed&per_page=%d", m.opts.GitHubAPIBase, url.PathEscape(user), maxReposToInspect)
		etagKey := "gh:list:" + user
		reqETag := ""
		if len(st.RepoCache[user]) > 0 {
			reqETag = st.RepoETags[etagKey]
		}
		raw, etag, notMod, err := m.getJSON(ctx, listURL, reqETag, m.opts.GitHubToken, "")
		if err != nil {
			res.Warnings = append(res.Warnings, fmt.Sprintf("github list %s: %v", user, err))
			markFailure(err)
			continue
		}
		var userRepos []ghRepo
		if notMod {
			res.ReposNotModified++
			var cached bool
			userRepos, cached = st.RepoCache[user]
			if !cached {
				// Older state files have ETags but no repository body to reuse.
				raw, etag, notMod, err = m.getJSON(ctx, listURL, "", m.opts.GitHubToken, "")
				if err != nil {
					res.Warnings = append(res.Warnings, fmt.Sprintf("github list refresh %s: %v", user, err))
					markFailure(err)
					continue
				}
			}
		}
		if !notMod {
			if err := json.Unmarshal(raw, &userRepos); err != nil {
				res.Warnings = append(res.Warnings, fmt.Sprintf("decode github repos %s: %v", user, err))
				continue
			}
			if mineProjects {
				st.RepoCache[user] = append([]ghRepo(nil), userRepos...)
				if etag != "" {
					st.RepoETags[etagKey] = etag
				}
			}
		}
		repos = append(repos, userRepos...)
	}

	seenRepos := make(map[string]bool, len(repos))
	dedupedRepos := make([]ghRepo, 0, len(repos))
	for _, r := range repos {
		key := strings.ToLower(r.FullName)
		if key == "" || seenRepos[key] {
			continue
		}
		seenRepos[key] = true
		dedupedRepos = append(dedupedRepos, r)
	}
	repos = dedupedRepos
	for _, slug := range explicitRepos {
		if seenRepos[strings.ToLower(slug)] {
			continue
		}
		owner, repoName, ok := splitRepoSlug(slug)
		if !ok {
			res.Warnings = append(res.Warnings, fmt.Sprintf("invalid github repo slug %q skipped", slug))
			continue
		}
		safeSlug := owner + "/" + repoName
		repoURL := fmt.Sprintf("%s/repos/%s/%s", m.opts.GitHubAPIBase, url.PathEscape(owner), url.PathEscape(repoName))
		etagKey := "gh:repo:" + safeSlug
		cacheKey := "repo:" + safeSlug
		reqETag := ""
		if len(st.RepoCache[cacheKey]) > 0 {
			reqETag = st.RepoETags[etagKey]
		}
		raw, etag, notMod, err := m.getJSON(ctx, repoURL, reqETag, m.opts.GitHubToken, "")
		if err != nil {
			res.Warnings = append(res.Warnings, fmt.Sprintf("github repo %s: %v", slug, err))
			markFailure(err)
			continue
		}
		if notMod {
			res.ReposNotModified++
			cached, ok := st.RepoCache[cacheKey]
			if ok && len(cached) > 0 {
				repos = append(repos, cached[0])
				seenRepos[strings.ToLower(cached[0].FullName)] = true
				continue
			}
			raw, etag, notMod, err = m.getJSON(ctx, repoURL, "", m.opts.GitHubToken, "")
			if err != nil {
				res.Warnings = append(res.Warnings, fmt.Sprintf("github repo refresh %s: %v", slug, err))
				markFailure(err)
				continue
			}
			if notMod {
				res.Warnings = append(res.Warnings, fmt.Sprintf("github repo refresh %s returned not modified without a cached body", slug))
				continue
			}
		}
		var r ghRepo
		if err := json.Unmarshal(raw, &r); err != nil {
			res.Warnings = append(res.Warnings, fmt.Sprintf("decode github repo %s: %v", slug, err))
			continue
		}
		if mineProjects {
			st.RepoCache[cacheKey] = []ghRepo{r}
		}
		if etag != "" {
			st.RepoETags[etagKey] = etag
		}
		repos = append(repos, r)
		seenRepos[strings.ToLower(r.FullName)] = true
	}

	if mineProjects {
		type scoredRepo struct {
			repo       ghRepo
			score      float64
			readme     string
			sourceETag string
		}
		candidates := make([]scoredRepo, 0, len(repos))
		for idx, r := range repos {
			if r.Fork || r.Archived || r.IsTemplate {
				logRun.Debug("project_mine", "skipping fork/archived/template repo", map[string]any{"repo": r.FullName})
				continue
			}
			if strings.EqualFold(r.Name, r.Owner.Login) {
				logRun.Debug("project_mine", "skipping profile README repo", map[string]any{"repo": r.FullName})
				continue
			}
			emitProg("projects", fmt.Sprintf("inspecting repo %d/%d: %s", idx+1, len(repos), r.FullName), idx+1, len(repos))
			res.ReposChecked++
			owner, repoName, ok := splitRepoSlug(r.FullName)
			if !ok {
				res.Warnings = append(res.Warnings, fmt.Sprintf("invalid repo full_name %q skipped", r.FullName))
				continue
			}
			readmeURL := fmt.Sprintf("%s/repos/%s/%s/readme", m.opts.GitHubAPIBase, url.PathEscape(owner), url.PathEscape(repoName))
			etagKey := "gh:readme:" + r.FullName
			readme, etag, notMod, rErr := m.fetchGitHubReadme(ctx, readmeURL, st.RepoETags[etagKey])
			if rErr != nil && !domain.IsKind(rErr, domain.ErrKindNotFound) {
				res.Warnings = append(res.Warnings, fmt.Sprintf("github readme %s: %v", r.FullName, rErr))
				markFailure(rErr)
			}
			if notMod {
				res.ReposNotModified++
				var cached bool
				readme, cached = st.ReadmeCache[etagKey]
				if !cached {
					var fErr error
					readme, etag, _, fErr = m.fetchGitHubReadme(ctx, readmeURL, "")
					if fErr != nil && !domain.IsKind(fErr, domain.ErrKindNotFound) {
						res.Warnings = append(res.Warnings, fmt.Sprintf("github readme %s: %v", r.FullName, fErr))
						markFailure(fErr)
					}
					if readme != "" || etag != "" {
						st.ReadmeCache[etagKey] = truncateClean(readme, 8192)
						if etag == "" {
							delete(st.RepoETags, etagKey)
						} else {
							st.RepoETags[etagKey] = etag
						}
					}
				}
			} else {
				if etag != "" {
					st.RepoETags[etagKey] = etag
				}
				if readme != "" {
					st.ReadmeCache[etagKey] = truncateClean(readme, 8192)
				}
			}
			if low, reason := isLowSignalRepo(r, readme); low {
				logRun.Info("project_mine", "filtered low-signal repo", map[string]any{"repo": r.FullName, "reason": reason})
				continue
			}
			score := scoreRepo(r, readme, m.opts.TargetTracks, m.now())
			if score >= minProjectScore {
				candidates = append(candidates, scoredRepo{
					repo:       r,
					score:      score,
					readme:     readme,
					sourceETag: etag,
				})
			} else {
				logRun.Debug("project_mine", "repo below score threshold", map[string]any{"repo": r.FullName, "score": score, "min": minProjectScore})
			}
		}
		sort.SliceStable(candidates, func(i, j int) bool {
			if candidates[i].score != candidates[j].score {
				return candidates[i].score > candidates[j].score
			}
			return candidates[i].repo.PushedAt.After(candidates[j].repo.PushedAt)
		})
		if len(candidates) > maxProudProjects {
			candidates = candidates[:maxProudProjects]
		}
		for _, c := range candidates {
			res.Projects = append(res.Projects, buildProudProject(c.repo, c.readme, c.sourceETag))
		}

		// Also promote imported/KB projects (e.g. LinkedIn imports) not already represented.
		existingURLs := make(map[string]bool, len(res.Projects))
		for _, p := range res.Projects {
			if p.Project.RepoURL != "" {
				existingURLs[strings.ToLower(p.Project.RepoURL)] = true
			}
		}
		for _, kp := range compiled.Projects {
			if isStarterPlaceholderProject(kp) {
				continue
			}
			if kp.RepoURL != "" && existingURLs[strings.ToLower(kp.RepoURL)] {
				continue
			}
			if len(kp.Bullets) == 0 && kp.RepoURL == "" {
				continue
			}
			summary := kp.Name
			if len(kp.Bullets) > 0 {
				summary = kp.Bullets[0].Text
			}
			res.Projects = append(res.Projects, MinedProject{
				Project: domain.ProudProject{
					ID:         kb.ProjectIDForRepo(kp.RepoURL, kp.Name),
					Title:      kp.Name,
					RepoURL:    kp.RepoURL,
					LiveURL:    kp.LiveURL,
					Summary:    summary,
					Stack:      kp.Stack,
					Status:     domain.ItemAutoMined,
					Provenance: domain.Provenance{File: kb.ProudProjectsFile},
				},
				Evidence: projectKBEvidence(kp),
			})
		}
	}

	if mineProblems {
		var problemCandidates []ProblemCandidate
		for idx, r := range repos {
			if r.Fork || r.Archived || r.IsTemplate {
				logRun.Debug("problem_mine", "skipping fork/archived/template repo", map[string]any{"repo": r.FullName})
				continue
			}
			if strings.EqualFold(r.Name, r.Owner.Login) {
				logRun.Debug("problem_mine", "skipping profile README repo", map[string]any{"repo": r.FullName})
				continue
			}
			if low, reason := isLowSignalRepo(r, st.ReadmeCache["gh:readme:"+r.FullName]); low {
				logRun.Debug("problem_mine", "skipping low-signal repo for commits", map[string]any{"repo": r.FullName, "reason": reason})
				continue
			}
			if !mineProjects {
				res.ReposChecked++
			}
			emitProg("problems", fmt.Sprintf("scanning commits %d/%d: %s", idx+1, len(repos), r.FullName), idx+1, len(repos))
			candidate, scanned, skipped, unchanged, partialFail, warnings, err := m.mineRepoCommits(ctx, r, users, compiled.Identity, st)
			res.Warnings = append(res.Warnings, warnings...)
			if partialFail {
				incomplete = true
			}
			if err != nil {
				logRun.Warn("problem_mine", "repo commit scan failed", map[string]any{"repo": r.FullName, "error": err.Error()})
				res.Warnings = append(res.Warnings, fmt.Sprintf("github commits %s: %v", r.FullName, err))
				markFailure(err)
				if ctx.Err() != nil {
					return res, fmt.Errorf("mine canceled: %w", ctx.Err())
				}
				if domain.IsKind(err, domain.ErrKindRateLimited) {
					logRun.Warn("problem_mine", "stopping commit scan early due to rate limit", map[string]any{"remaining_repos": len(repos) - idx - 1})
					break
				}
				continue
			}
			res.CommitsScanned += scanned
			res.CommitsSkipped += skipped
			if unchanged {
				res.CommitsNotChanged++
			}
			if len(candidate.Commits) > 0 {
				candidate.RepoDescription = strings.TrimSpace(r.Description)
				candidate.PrimaryLanguage = strings.TrimSpace(r.Language)
				if rm := st.ReadmeCache["gh:readme:"+r.FullName]; rm != "" {
					candidate.RepoReadmeExcerpt = truncateClean(stripReadmeNoise(rm), 800)
				}
				candidate.ExistingProblems = existingProblemsForRepo(compiled.SolvedProblems, candidate.ProjectRef)
				problemCandidates = append(problemCandidates, candidate)
			}
		}
		if len(problemCandidates) > 0 {
			if m.opts.Analyzer == nil {
				res.Warnings = append(res.Warnings, "AI problem finalization unavailable; deterministic commit summaries were retained")
				res.Problems = fallbackProblems(problemCandidates)
				for _, candidate := range problemCandidates {
					if candidate.NewestSHA != "" {
						st.LastCommitSHA[candidate.ProjectRef] = candidate.NewestSHA
					}
				}
			} else {
				for idx, candidate := range problemCandidates {
					emitProg("problems", fmt.Sprintf("synthesizing problems %d/%d: %s (%d commits)", idx+1, len(problemCandidates), candidate.ProjectRef, len(candidate.Commits)), idx+1, len(problemCandidates))
					groups, err := m.opts.Analyzer.FinalizeProblems(ctx, []ProblemCandidate{candidate})
					if ctx.Err() != nil {
						return res, fmt.Errorf("mine canceled: %w", ctx.Err())
					}
					// A failed synthesis keeps the commit cursor in place so the next run
					// retries with AI rather than saving raw commit-message summaries.
					if err != nil {
						incomplete = true
						logRun.Warn("problem_mine", "AI problem synthesis failed; will retry on next mine", map[string]any{"repo": candidate.ProjectRef, "error": err.Error()})
						res.Warnings = append(res.Warnings, fmt.Sprintf("AI problem analysis failed for %s; its commits will be retried on the next mine: %v", candidate.ProjectRef, err))
						continue
					}
					problems, groupWarnings, err := applyProblemGroupsResilient([]ProblemCandidate{candidate}, groups)
					res.Warnings = append(res.Warnings, groupWarnings...)
					if err != nil {
						incomplete = true
						logRun.Warn("problem_mine", "AI problem validation failed; will retry on next mine", map[string]any{"repo": candidate.ProjectRef, "error": err.Error()})
						res.Warnings = append(res.Warnings, fmt.Sprintf("AI problem analysis for %s cited unknown commits; its commits will be retried on the next mine: %v", candidate.ProjectRef, err))
						continue
					}
					res.Problems = append(res.Problems, problems...)
					if candidate.NewestSHA != "" {
						st.LastCommitSHA[candidate.ProjectRef] = candidate.NewestSHA
					}
				}
			}
		}
	}

	// Best-effort GitLab user projects when configured in Custom links.
	if mineProjects {
		for _, glUser := range extractGitLabUsers(compiled.Identity.Links) {
			glProjs, err := m.fetchGitLabProjects(ctx, glUser, st)
			if err != nil {
				res.Warnings = append(res.Warnings, fmt.Sprintf("gitlab %s: %v", glUser, err))
				markFailure(err)
				continue
			}
			res.Projects = append(res.Projects, glProjs...)
		}
	}
	if mineProjects && len(res.Projects) > 0 {
		fin := m.finalizeProjects(ctx, res.Projects, st)
		if ctx.Err() != nil {
			res.Projects = fin.kept
			res.RejectedProjects = fin.rejected
			res.Warnings = append(res.Warnings, fin.warnings...)
			return res, fmt.Errorf("mine canceled: %w", ctx.Err())
		}
		res.Projects = fin.kept
		res.RejectedProjects = fin.rejected
		res.Warnings = append(res.Warnings, fin.warnings...)
		if fin.retry {
			incomplete = true
		}
	}

	if !incomplete {
		lh := LinksHash(compiled.Identity.Links)
		if mineProjects {
			st.ProjectsLinksHash = lh
		}
		if mineProblems {
			st.ProblemsLinksHash = lh
		}
		if st.ProjectsLinksHash == lh && st.ProblemsLinksHash == lh {
			st.LinksHash = lh
		}
	}
	return res, nil
}

func (m *Miner) mineRepoCommits(ctx context.Context, repo ghRepo, authors []string, id domain.Identity, st *State) (candidate ProblemCandidate, scanned, skipped int, unchanged, partialFail bool, warnings []string, err error) {
	owner, repoName, ok := splitRepoSlug(repo.FullName)
	if !ok {
		return ProblemCandidate{}, 0, 0, false, false, nil, domain.NewError(domain.ErrKindValidationFailed, "miner.mineRepoCommits", fmt.Sprintf("invalid repo slug %q", repo.FullName), domain.ErrValidationFailed)
	}
	u := fmt.Sprintf("%s/repos/%s/%s/commits?per_page=%d", m.opts.GitHubAPIBase, url.PathEscape(owner), url.PathEscape(repoName), maxCommitsPerRepo)
	// Only push author filtering server-side when exactly one non-org handle matches the owner;
	// multi-account and organization repos are filtered client-side.
	if len(authors) == 1 && !strings.EqualFold(repo.Owner.Type, "Organization") && strings.EqualFold(repo.Owner.Login, authors[0]) {
		u += "&author=" + url.QueryEscape(authors[0])
	}
	raw, _, _, err := m.getJSON(ctx, u, "", m.opts.GitHubToken, "")
	if err != nil {
		return ProblemCandidate{}, 0, 0, false, false, nil, err
	}
	var commits []ghCommitSummary
	if err := json.Unmarshal(raw, &commits); err != nil {
		return ProblemCandidate{}, 0, 0, false, false, nil, fmt.Errorf("decode commits: %w", err)
	}
	if len(commits) == 0 {
		return ProblemCandidate{}, 0, 0, true, false, nil, nil
	}

	lastSHA := st.LastCommitSHA[repo.FullName]
	if lastSHA != "" && commits[0].SHA == lastSHA {
		return ProblemCandidate{}, 0, 0, true, false, nil, nil
	}

	newestSHA := commits[0].SHA
	holdCursor := false
	candidate = ProblemCandidate{ProjectRef: repo.FullName}
	for _, c := range commits {
		if lastSHA != "" && c.SHA == lastSHA {
			break
		}
		if !validSHARe.MatchString(c.SHA) {
			warnings = append(warnings, fmt.Sprintf("skipping invalid commit sha in %s", repo.FullName))
			skipped++
			continue
		}
		scanned++
		if !commitMatchesIdentity(c, authors, id) {
			skipped++
			continue
		}
		tags := matchProblemSignals(c.Commit.Message)
		if len(tags) == 0 || isTrivialCommitMessage(c.Commit.Message, tags) {
			skipped++
			continue
		}

		detailURL := fmt.Sprintf("%s/repos/%s/%s/commits/%s", m.opts.GitHubAPIBase, url.PathEscape(owner), url.PathEscape(repoName), url.PathEscape(c.SHA))
		detailRaw, _, _, dErr := m.getJSON(ctx, detailURL, "", m.opts.GitHubToken, "")
		if dErr != nil {
			warnings = append(warnings, fmt.Sprintf("commit detail %s@%s: %v", repo.FullName, c.SHA[:min(7, len(c.SHA))], dErr))
			holdCursor = true
			skipped++
			continue
		}
		var detail ghCommitDetail
		if err := json.Unmarshal(detailRaw, &detail); err != nil {
			warnings = append(warnings, fmt.Sprintf("decode commit detail %s@%s: %v", repo.FullName, c.SHA[:min(7, len(c.SHA))], err))
			holdCursor = true
			skipped++
			continue
		}
		if isTrivialDiff(detail, tags) {
			skipped++
			continue
		}
		if detail.SHA == "" {
			detail.SHA = c.SHA
		}
		if detail.HTMLURL == "" {
			detail.HTMLURL = c.HTMLURL
		}
		if detail.HTMLURL == "" {
			detail.HTMLURL = fmt.Sprintf("https://github.com/%s/commit/%s", repo.FullName, detail.SHA)
		}
		candidate.Commits = append(candidate.Commits, buildCommitEvidence(repo, detail, tags))
	}

	if !holdCursor && newestSHA != "" {
		if len(candidate.Commits) == 0 {
			st.LastCommitSHA[repo.FullName] = newestSHA
		} else {
			candidate.NewestSHA = newestSHA
		}
	}
	return candidate, scanned, skipped, false, holdCursor, warnings, nil
}

func commitMatchesIdentity(c ghCommitSummary, authors []string, id domain.Identity) bool {
	if len(authors) == 0 {
		return true
	}
	if c.Author != nil && c.Author.Login != "" && containsFold(authors, c.Author.Login) {
		return true
	}
	// Support unlinked git author emails matching the candidate's KB email or full name.
	if c.Author == nil || c.Author.Login == "" {
		if id.Email != "" && strings.EqualFold(strings.TrimSpace(c.Commit.Author.Email), strings.TrimSpace(id.Email)) {
			return true
		}
		if id.FullName != "" && strings.EqualFold(strings.TrimSpace(c.Commit.Author.Name), strings.TrimSpace(id.FullName)) {
			return true
		}
	}
	return false
}

func buildCommitEvidence(repo ghRepo, detail ghCommitDetail, tags []string) CommitEvidence {
	fallback := buildSolvedProblem(repo, detail, tags)
	// Prioritize real source-code files ahead of configs/html/json/i18n.
	ordered := make([]struct {
		Filename  string
		Status    string
		Additions int
		Deletions int
		Changes   int
		Patch     string
	}, 0, len(detail.Files))
	for _, f := range detail.Files {
		ordered = append(ordered, struct {
			Filename  string
			Status    string
			Additions int
			Deletions int
			Changes   int
			Patch     string
		}{f.Filename, f.Status, f.Additions, f.Deletions, f.Changes, f.Patch})
	}
	sort.SliceStable(ordered, func(i, j int) bool {
		return fileEvidenceRank(ordered[i].Filename) < fileEvidenceRank(ordered[j].Filename)
	})

	files := make([]ChangedFile, 0, min(len(ordered), maxCommitFilesForAI))
	patchFiles := 0
	for _, file := range ordered {
		if len(files) >= maxCommitFilesForAI {
			break
		}
		patch := ""
		if strings.TrimSpace(file.Patch) != "" && patchFiles < maxPatchFilesForAI && !isLockfileOrDoc(file.Filename) {
			patch = compactPatch(file.Patch, maxPatchRunesForAI)
			patchFiles++
		}
		files = append(files, ChangedFile{
			Path:      file.Filename,
			Status:    file.Status,
			Additions: file.Additions,
			Deletions: file.Deletions,
			Patch:     patch,
		})
	}
	return CommitEvidence{
		SHA:            detail.SHA,
		URL:            detail.HTMLURL,
		Message:        truncateClean(strings.TrimSpace(detail.Commit.Message), 2000),
		SignalTags:     append([]string(nil), tags...),
		MeasuredImpact: fallback.Impact,
		Files:          files,
		Fallback:       fallback,
	}
}

func fileEvidenceRank(filename string) int {
	if isLockfileOrDoc(filename) {
		return 3
	}
	lower := strings.ToLower(filename)
	if strings.Contains(lower, "/i18n/") || strings.Contains(lower, "/locales/") || strings.Contains(lower, "_test.") || strings.Contains(lower, ".spec.") {
		return 2
	}
	for _, ext := range []string{".go", ".rs", ".py", ".ts", ".tsx", ".js", ".jsx", ".java", ".kt", ".cs", ".cpp", ".c", ".h", ".sql", ".rb", ".php"} {
		if strings.HasSuffix(lower, ext) {
			return 0
		}
	}
	return 1
}

func (m *Miner) fetchGitHubReadme(ctx context.Context, readmeURL, etag string) (string, string, bool, error) {
	raw, newETag, notMod, err := m.getJSON(ctx, readmeURL, etag, m.opts.GitHubToken, "")
	if err != nil {
		return "", etag, false, err
	}
	if notMod {
		return "", etag, true, nil
	}
	var doc struct {
		Content  string `json:"content"`
		Encoding string `json:"encoding"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return "", newETag, false, fmt.Errorf("decode readme: %w", err)
	}
	if strings.EqualFold(doc.Encoding, "base64") {
		decoded, err := base64.StdEncoding.DecodeString(strings.ReplaceAll(doc.Content, "\n", ""))
		if err == nil {
			return string(decoded), newETag, false, nil
		}
	}
	return doc.Content, newETag, false, nil
}

func (m *Miner) fetchGitLabProjects(ctx context.Context, username string, st *State) ([]MinedProject, error) {
	u := fmt.Sprintf("%s/users/%s/projects?per_page=%d&order_by=last_activity_at", m.opts.GitLabAPIBase, url.PathEscape(username), maxReposToInspect)
	etagKey := "gl:list:" + username
	raw, etag, notMod, err := m.getJSON(ctx, u, st.RepoETags[etagKey], "", m.opts.GitLabToken)
	if err != nil || notMod {
		return nil, err
	}
	var items []struct {
		Name              string   `json:"name"`
		PathWithNamespace string   `json:"path_with_namespace"`
		WebURL            string   `json:"web_url"`
		Description       string   `json:"description"`
		Topics            []string `json:"topics"`
		StarCount         int      `json:"star_count"`
		Archived          bool     `json:"archived"`
		ForkedFromProject *struct {
			ID int `json:"id"`
		} `json:"forked_from_project"`
	}
	if err := json.Unmarshal(raw, &items); err != nil {
		return nil, fmt.Errorf("decode gitlab projects: %w", err)
	}
	if etag != "" {
		st.RepoETags[etagKey] = etag
	}
	out := make([]MinedProject, 0, len(items))
	for _, it := range items {
		if it.Archived || it.ForkedFromProject != nil {
			continue
		}
		if strings.TrimSpace(it.Description) == "" && it.StarCount == 0 {
			continue
		}
		summary := strings.TrimSpace(it.Description)
		if summary == "" {
			summary = fmt.Sprintf("GitLab repository %s", it.PathWithNamespace)
		}
		out = append(out, MinedProject{
			Project: domain.ProudProject{
				ID:         kb.ProjectIDForRepo(it.WebURL, it.Name),
				Title:      it.Name,
				RepoURL:    it.WebURL,
				Summary:    summary,
				Stack:      it.Topics,
				Status:     domain.ItemAutoMined,
				Provenance: domain.Provenance{File: kb.ProudProjectsFile},
			},
			SourceETag: etag,
			Evidence: strings.Join([]string{
				"Repository: " + it.PathWithNamespace,
				"Description: " + it.Description,
				"Topics: " + strings.Join(it.Topics, ", "),
			}, "\n"),
		})
	}
	return out, nil
}

func (m *Miner) getJSON(ctx context.Context, rawURL, etag, ghToken, glToken string) ([]byte, string, bool, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, "", false, fmt.Errorf("build request: %w", err)
	}
	if glToken != "" {
		req.Header.Set("Accept", "application/json")
	} else {
		req.Header.Set("Accept", "application/vnd.github+json")
	}
	req.Header.Set("User-Agent", "JobMate/1.0")
	if etag != "" {
		req.Header.Set("If-None-Match", etag)
	}
	if ghToken != "" {
		req.Header.Set("Authorization", "Bearer "+ghToken)
	} else if glToken != "" {
		req.Header.Set("PRIVATE-TOKEN", glToken)
	}

	resp, err := m.opts.HTTPClient.Do(req)
	if err != nil {
		return nil, "", false, domain.NewError(domain.ErrKindTransport, "miner.HTTP", "request failed", err)
	}
	if resp == nil {
		return nil, "", false, domain.NewError(domain.ErrKindTransport, "miner.HTTP", "empty response", domain.ErrTransport)
	}
	body, readErr := io.ReadAll(io.LimitReader(resp.Body, maxAPIResponseBytes))
	closeErr := resp.Body.Close()
	if readErr != nil {
		return nil, "", false, fmt.Errorf("read response: %w", readErr)
	}
	if closeErr != nil {
		return nil, "", false, fmt.Errorf("close response: %w", closeErr)
	}
	if resp.StatusCode == http.StatusNotModified {
		return nil, etag, true, nil
	}
	if resp.StatusCode == http.StatusTooManyRequests || (resp.StatusCode == http.StatusForbidden && (strings.Contains(strings.ToLower(string(body)), "rate limit") || resp.Header.Get("X-RateLimit-Remaining") == "0")) {
		ra := netguard.ParseRetryAfter(resp.Header.Get("Retry-After"), m.now(), netguard.DefaultMaxRetryAfter)
		return nil, "", false, domain.NewError(domain.ErrKindRateLimited, "miner.HTTP", fmt.Sprintf("http %d rate limited", resp.StatusCode), domain.ErrRateLimited).WithRetryAfter(ra)
	}
	if resp.StatusCode == http.StatusNotFound {
		return nil, "", false, domain.NewError(domain.ErrKindNotFound, "miner.HTTP", rawURL, domain.ErrNotFound)
	}
	if resp.StatusCode >= 400 {
		return nil, "", false, domain.NewError(domain.ErrKindTransport, "miner.HTTP", fmt.Sprintf("http %d", resp.StatusCode), domain.ErrTransport)
	}
	return body, resp.Header.Get("ETag"), false, nil
}

var (
	ticketPrefixRe        = regexp.MustCompile(`^(?:\[[A-Za-z][A-Za-z0-9]*-\d+\]|[A-Za-z][A-Za-z0-9]*-\d+:?)\s+`)
	bracketHeaderRe       = regexp.MustCompile(`(?i)^\[([A-Za-z][A-Za-z0-9_-]*)(?:\s*[:/]\s*([^\]]+))?\]\s*(?:\[([^\]]+)\]\s*)?(.*)$`)
	conventionalHeaderRe  = regexp.MustCompile(`(?i)^([a-z][a-z0-9_-]*)(?:\(([^)]+)\)|/([a-z0-9_./-]+))?!?:\s*(.*)$`)
	bracketScopePrefixRe  = regexp.MustCompile(`^([A-Za-z0-9_./-]+):\s+(.*)$`)
	imperativeFixVerbRe   = regexp.MustCompile(`(?i)^(?:\[[^\]]+\]\s*)?(?:fix(?:ed|es)?|bugfix|hotfix|patch(?:ed)?|resolve[ds]?)\s+\S+`)
	alwaysSkipCommitMsgRe = regexp.MustCompile(`(?i)\b(?:merge pull request|merge branch|dependabot|renovate)\b|^revert\s+"`)
	trivialMsgRe          = regexp.MustCompile(`(?i)\b(?:typos?|spelling|whitespace|gofmt|prettier|eslint|clippy|php-cs-fixer|lint fix|fix lint|linting|format code|formatting|indentation|trailing space|unused import|import order|bump |version bump|update readme|changelog|wip)\b`)

	problemSignalPatterns = []struct {
		tag string
		re  *regexp.Regexp
	}{
		{"race", regexp.MustCompile(`(?i)\brace(?:\s+condition)?\b|\bdata\s+race\b`)},
		{"deadlock", regexp.MustCompile(`(?i)\bdeadlock\b|\blivelock\b`)},
		{"leak", regexp.MustCompile(`(?i)\bleak(?:s|ing)?\b`)},
		{"timeout", regexp.MustCompile(`(?i)\btimeout(?:s)?\b|\bstarvation\b`)},
		{"crash", regexp.MustCompile(`(?i)\bcrash(?:es|ing)?\b|\bpanic(?:s|king)?\b|\bsegfault\b|\bnil\s+pointer\b|\bnull\s+pointer\b`)},
		{"regression", regexp.MustCompile(`(?i)\bregression\b`)},
		{"optimize", regexp.MustCompile(`(?i)\boptimi[sz](?:e|ed|ing|ation)\b|\bn\+1\b`)},
		{"oom", regexp.MustCompile(`(?i)\boom\b|out[- ]of[- ]memory`)},
		{"bottleneck", regexp.MustCompile(`(?i)\bbottleneck\b|\bcontention\b|\bbackpressure\b`)},
		{"corruption", regexp.MustCompile(`(?i)\bdata\s+corruption\b|\bcorrupt(?:ed|ion)\b`)},
		{"security", regexp.MustCompile(`(?i)\b(?:xss|csrf|ssrf|sqli|sql\s+injection|path\s+traversal|zip[- ]slip|auth\s+bypass|privilege\s+escalation|cve-\d{4}-\d+)\b`)},
	}

	impactRe    = regexp.MustCompile(`(?i)(\b\d+(?:\.\d+)?%\s*(?:faster|less|lower|reduction|decrease|improvement)|\breduced\b[^.\n]{0,60}|\b\d+(?:\.\d+)?x\s+faster|\b\d+(?:\.\d+)?\s*(?:ms|s|mb|gb|kb)\s*(?:->|→)\s*\d+(?:\.\d+)?\s*(?:ms|s|mb|gb|kb))`)
	rootCauseRe = regexp.MustCompile(`(?im)^(?:root\s+cause|cause|why):\s*(.+)$`)
)

func parseCommitHeader(subject string) (kind, scope, rest string) {
	s := strings.TrimSpace(subject)
	for {
		stripped := ticketPrefixRe.ReplaceAllString(s, "")
		if stripped == s {
			break
		}
		s = strings.TrimSpace(stripped)
	}

	if m := bracketHeaderRe.FindStringSubmatch(s); len(m) == 5 {
		kind = strings.ToLower(strings.TrimSpace(m[1]))
		scope = strings.TrimSpace(m[2])
		secondScope := strings.TrimSpace(m[3])
		rest = strings.TrimSpace(m[4])
		if scope == "" && secondScope != "" {
			scope = secondScope
		}
		if scope == "" {
			if sm := bracketScopePrefixRe.FindStringSubmatch(rest); len(sm) == 3 {
				scope = strings.TrimSpace(sm[1])
				rest = strings.TrimSpace(sm[2])
			}
		}
		return kind, scope, rest
	}

	if m := conventionalHeaderRe.FindStringSubmatch(s); len(m) == 5 {
		kind = strings.ToLower(strings.TrimSpace(m[1]))
		scope = strings.TrimSpace(m[2])
		if scope == "" {
			scope = strings.TrimSpace(m[3])
		}
		rest = strings.TrimSpace(m[4])
		return kind, scope, rest
	}

	return "", "", s
}

func matchProblemSignals(msg string) []string {
	subject, _, _ := strings.Cut(strings.TrimSpace(msg), "\n")
	kind, _, _ := parseCommitHeader(subject)

	seen := make(map[string]bool)
	out := make([]string, 0)
	add := func(tag string) {
		if !seen[tag] {
			seen[tag] = true
			out = append(out, tag)
		}
	}

	switch kind {
	case "fix", "bugfix", "hotfix", "bug":
		add("fix")
	case "perf", "performance":
		add("perf")
	case "sec", "security":
		add("security")
	}
	if imperativeFixVerbRe.MatchString(subject) {
		add("fix")
	}

	for _, p := range problemSignalPatterns {
		if p.re.MatchString(msg) {
			add(p.tag)
		}
	}
	return out
}

func isTrivialCommitMessage(msg string, tags []string) bool {
	firstLine, _, _ := strings.Cut(strings.TrimSpace(msg), "\n")
	if alwaysSkipCommitMsgRe.MatchString(firstLine) {
		return true
	}
	if hasCriticalTag(tags) {
		return false
	}
	kind, scope, _ := parseCommitHeader(firstLine)
	switch kind {
	case "docs", "style", "chore", "build", "ci":
		return true
	}
	switch strings.ToLower(scope) {
	case "docs", "doc", "readme", "style", "fmt", "format", "lint", "deps", "dependencies":
		if trivialMsgRe.MatchString(firstLine) || kind == "fix" || kind == "bugfix" {
			return true
		}
	}
	return trivialMsgRe.MatchString(firstLine)
}

func isLockfileOrDoc(filename string) bool {
	lower := strings.ToLower(filename)
	base := lower
	if idx := strings.LastIndex(lower, "/"); idx >= 0 {
		base = lower[idx+1:]
	}
	switch base {
	case "go.mod", "go.sum", "package-lock.json", "yarn.lock", "pnpm-lock.yaml", "cargo.lock", "poetry.lock", "composer.lock", "gemfile.lock":
		return true
	}
	for _, ext := range []string{".lock", ".md", ".txt", ".rst", ".png", ".jpg", ".jpeg", ".svg", ".gif"} {
		if strings.HasSuffix(lower, ext) {
			return true
		}
	}
	return false
}

func isTrivialDiff(detail ghCommitDetail, tags []string) bool {
	if len(detail.Files) == 0 {
		return true
	}
	hasCodeFile := false
	for _, f := range detail.Files {
		if !isLockfileOrDoc(f.Filename) {
			hasCodeFile = true
			break
		}
	}
	if !hasCodeFile {
		return true
	}
	totalChanges := detail.Stats.Total
	if totalChanges == 0 {
		for _, f := range detail.Files {
			totalChanges += f.Changes
		}
	}
	// Skip 1-2 line cosmetic fixes unless the commit flags a concurrency/memory/crash class issue.
	if totalChanges <= 2 && len(detail.Files) == 1 && !hasCriticalTag(tags) {
		return true
	}
	return false
}

func hasCriticalTag(tags []string) bool {
	for _, t := range tags {
		switch t {
		case "race", "deadlock", "leak", "crash", "oom", "security", "corruption":
			return true
		}
	}
	return false
}

func isLowSignalRepo(r ghRepo, readme string) (bool, string) {
	lowerName := strings.ToLower(strings.TrimSpace(r.Name))
	lowerDesc := strings.ToLower(strings.TrimSpace(r.Description))
	for _, pat := range []string{
		"dotfile", ".dotfiles", ".github", "hello-world", "helloworld", "playground", "sandbox",
		"scratchpad", "cheat-sheet", "cheatsheet", "roadmap", "awesome-", "useful-scripts",
		"study-notes", "my-notes", "notes-", "interview-prep", "leetcode", "advent-of-code",
		"tutorial", "-tuto", "-demo", "demo-", "test-repo", "example-repo", "config-files",
		"nvim-config", "homework", "assignment", "bootcamp", "boilerplate", "starter-", "-starter",
		"learning-", "practice-", "course-", "-course",
	} {
		if strings.Contains(lowerName, pat) {
			return true, "low-signal repo name (" + pat + ")"
		}
	}
	if r.Stargazers == 0 && r.Size > 0 && r.Size < 15 && len(readme) < 400 {
		return true, fmt.Sprintf("tiny repo (%d KB, 0 stars)", r.Size)
	}
	if r.Stargazers == 0 && r.Size > 0 && r.Size < 30 && strings.TrimSpace(r.Description) == "" && len(r.Topics) == 0 && len(strings.TrimSpace(readme)) < 120 {
		return true, fmt.Sprintf("undocumented small repo (%d KB, 0 stars)", r.Size)
	}
	if strings.TrimSpace(r.Language) == "" && len(r.Topics) == 0 && r.Stargazers == 0 && strings.Contains(lowerDesc, "notes") {
		return true, "notes-only repo with no primary language"
	}
	return false, ""
}

func scoreRepo(r ghRepo, readme string, targetTracks []string, now time.Time) float64 {
	score := 0.0
	if r.Description != "" {
		score += 1.0
	}
	if r.Size >= 20 {
		score += 1.0
	}
	if r.Stargazers > 0 {
		score += 1.0
	}
	if !r.PushedAt.IsZero() && now.Sub(r.PushedAt) < 365*2*24*time.Hour {
		score += 1.0
	}
	lowerReadme := strings.ToLower(readme)
	if len(readme) > 200 {
		score += 1.0
	}
	if strings.Contains(lowerReadme, "architecture") || strings.Contains(lowerReadme, "benchmark") || strings.Contains(lowerReadme, "design") {
		score += 1.0
	}
	if strings.Contains(lowerReadme, "test") || containsFold(r.Topics, "testing") || containsFold(r.Topics, "ci") {
		score += 0.5
	}
	for _, track := range targetTracks {
		tl := strings.ToLower(strings.TrimSpace(track))
		if tl == "" {
			continue
		}
		if strings.Contains(strings.ToLower(r.Language), tl) ||
			strings.Contains(strings.ToLower(r.Description), tl) ||
			strings.Contains(lowerReadme, tl) ||
			containsFold(r.Topics, tl) {
			score += 1.0
			break
		}
	}
	return score
}

func buildProudProject(r ghRepo, readme, sourceETag string) MinedProject {
	summary := strings.TrimSpace(r.Description)
	if summary == "" {
		summary = firstReadmeParagraph(readme)
	}
	if summary == "" {
		summary = fmt.Sprintf("Repository %s (%s)", r.FullName, r.Language)
	}
	stack := make([]string, 0, len(r.Topics)+1)
	if r.Language != "" {
		stack = append(stack, r.Language)
	}
	for _, t := range r.Topics {
		if !containsFold(stack, t) {
			stack = append(stack, t)
		}
	}
	arch := extractReadmeHeadings(readme, 4)
	var impact []string
	if r.Stargazers >= 5 {
		impact = append(impact, fmt.Sprintf("%d GitHub stars", r.Stargazers))
	}
	return MinedProject{
		Project: domain.ProudProject{
			ID:                     kb.ProjectIDForRepo(r.HTMLURL, r.Name),
			Title:                  r.Name,
			RepoURL:                r.HTMLURL,
			LiveURL:                r.Homepage,
			Summary:                summary,
			Stack:                  stack,
			ArchitectureHighlights: arch,
			ImpactMetrics:          impact,
			Status:                 domain.ItemAutoMined,
			Provenance:             domain.Provenance{File: kb.ProudProjectsFile},
		},
		SourceETag: sourceETag,
		Evidence:   projectRepoEvidence(r, readme),
	}
}

func projectRepoEvidence(r ghRepo, readme string) string {
	lines := []string{
		"Repository: " + r.FullName,
		"Description: " + r.Description,
		"Primary language: " + r.Language,
		fmt.Sprintf("Stars: %d | SizeKB: %d", r.Stargazers, r.Size),
	}
	if !r.PushedAt.IsZero() {
		lines = append(lines, "Last pushed: "+r.PushedAt.UTC().Format("2006-01-02"))
	}
	if r.Homepage != "" {
		lines = append(lines, "Homepage: "+r.Homepage)
	}
	lines = append(lines,
		"Topics: "+strings.Join(r.Topics, ", "),
		"README excerpt: "+truncateClean(stripReadmeNoise(readme), 3800),
	)
	return strings.Join(lines, "\n")
}

var (
	readmeBadgeLinkRe = regexp.MustCompile(`\[!\[[^\]]*\]\([^)]*\)\]\([^)]*\)`)
	readmeImageRe     = regexp.MustCompile(`!\[[^\]]*\]\([^)]*\)`)
	readmeCommentRe   = regexp.MustCompile(`(?s)<!--.*?-->`)
)

// stripReadmeNoise removes badge images and HTML comments so token budget goes
// strictly to substantive project documentation.
func stripReadmeNoise(readme string) string {
	s := readmeCommentRe.ReplaceAllString(readme, " ")
	s = readmeBadgeLinkRe.ReplaceAllString(s, " ")
	s = readmeImageRe.ReplaceAllString(s, " ")
	return strings.Join(strings.Fields(s), " ")
}

// compactPatch retains hunk headers, changed lines (+/-), and up to 2 lines of
// surrounding context so root-cause analysis keeps local structural meaning.
func compactPatch(patch string, maxRunes int) string {
	lines := strings.Split(patch, "\n")
	keep := make([]bool, len(lines))
	for i, raw := range lines {
		if strings.HasPrefix(raw, "@@") || strings.HasPrefix(raw, "+") || strings.HasPrefix(raw, "-") {
			keep[i] = true
			if strings.HasPrefix(raw, "+") || strings.HasPrefix(raw, "-") {
				for d := 1; d <= 2; d++ {
					if i-d >= 0 {
						keep[i-d] = true
					}
					if i+d < len(lines) {
						keep[i+d] = true
					}
				}
			}
		}
	}
	var kept []string
	for i, raw := range lines {
		if keep[i] {
			kept = append(kept, raw)
		}
	}
	if len(kept) == 0 {
		return truncateClean(strings.Join(strings.Fields(patch), " "), maxRunes)
	}
	return truncateClean(strings.Join(kept, "\n"), maxRunes)
}

func projectKBEvidence(p domain.Project) string {
	lines := []string{"Project: " + p.Name, "Repository: " + p.RepoURL, "Live URL: " + p.LiveURL, "Stack: " + strings.Join(p.Stack, ", ")}
	for _, bullet := range p.Bullets {
		lines = append(lines, "Evidence: "+bullet.Text)
	}
	return truncateClean(strings.Join(lines, "\n"), 6000)
}

func buildSolvedProblem(repo ghRepo, detail ghCommitDetail, tags []string) domain.SolvedProblem {
	subject, body, _ := strings.Cut(strings.TrimSpace(detail.Commit.Message), "\n")
	subject = strings.TrimSpace(subject)
	body = strings.TrimSpace(body)

	shortSHA := detail.SHA
	if len(shortSHA) > 7 {
		shortSHA = shortSHA[:7]
	}
	title := fmt.Sprintf("%s: %s (%s)", repo.Name, subject, shortSHA)

	codeFiles := make([]string, 0, len(detail.Files))
	for _, f := range detail.Files {
		if !isLockfileOrDoc(f.Filename) {
			codeFiles = append(codeFiles, f.Filename)
		}
	}
	fileSummary := strings.Join(codeFiles, ", ")
	if len(codeFiles) > 4 {
		fileSummary = fmt.Sprintf("%s (+%d more)", strings.Join(codeFiles[:4], ", "), len(codeFiles)-4)
	}

	_, scope, _ := parseCommitHeader(subject)
	symptom := subject
	rootCause := fmt.Sprintf("Identified in %s (see commit %s)", fileSummary, shortSHA)
	if scope != "" {
		rootCause = fmt.Sprintf("Identified in %s (%s; see commit %s)", scope, fileSummary, shortSHA)
	}
	if m := rootCauseRe.FindStringSubmatch(body); len(m) == 2 {
		rootCause = strings.TrimSpace(m[1])
	}
	solution := fmt.Sprintf("Changed %d files (+%d/-%d lines): %s", len(codeFiles), detail.Stats.Additions, detail.Stats.Deletions, fileSummary)
	if body != "" {
		firstBody := truncateClean(strings.Join(strings.Fields(body), " "), 220)
		solution = firstBody + " | " + solution
	}
	impact := ""
	if m := impactRe.FindString(detail.Commit.Message); m != "" {
		impact = strings.TrimSpace(m)
	}

	return domain.SolvedProblem{
		ID:                   kb.ProblemID(title),
		Title:                title,
		ProjectRef:           repo.FullName,
		CommitSHA:            detail.SHA,
		CommitURL:            detail.HTMLURL,
		Symptom:              symptom,
		RootCause:            rootCause,
		SolutionAndTradeoffs: solution,
		Impact:               impact,
		Tags:                 tags,
		Status:               domain.ItemAutoMined,
		Provenance:           domain.Provenance{File: kb.ComplexProblemsFile},
	}
}

type projectFinalization struct {
	kept     []MinedProject
	rejected []domain.ProudProject
	warnings []string
	// retry reports that some candidates still need AI review on a later run.
	retry bool
}

func (m *Miner) finalizeProjects(ctx context.Context, projects []MinedProject, st *State) projectFinalization {
	logRun := applog.FromContext(ctx)
	var fin projectFinalization
	out := make([]MinedProject, len(projects))
	copy(out, projects)
	dropped := make([]bool, len(projects))
	reject := func(i int, reason string) {
		dropped[i] = true
		fin.rejected = append(fin.rejected, projects[i].Project)
		logRun.Info("project_mine", "AI rejected low-value project", map[string]any{"project": projects[i].Project.Title, "reason": reason})
	}
	var pending []MinedProject
	pendingIndexes := make([]int, 0, len(projects))
	for i, project := range projects {
		hash := projectEvidenceHash(project)
		key := projectAnalysisCacheKey(project.Project.ID)
		cached, ok := st.ProjectAnalysisCache[key]
		if !ok {
			// Legacy cache compatibility ("id:hash") before switching to per-ID keys.
			if legacy, legacyOK := st.ProjectAnalysisCache[project.Project.ID+":"+hash]; legacyOK {
				cached = legacy
				ok = true
				st.ProjectAnalysisCache[key] = legacy
				delete(st.ProjectAnalysisCache, project.Project.ID+":"+hash)
			}
		}
		if ok && cached.EvidenceHash == hash {
			if cached.Analysis.Keep != nil && !*cached.Analysis.Keep {
				reject(i, cached.Analysis.RejectReason)
				continue
			}
			if finalized, err := applyProjectAnalyses([]MinedProject{project}, []ProjectAnalysis{cached.Analysis}); err == nil {
				out[i] = finalized[0]
				continue
			}
		}
		pending = append(pending, project)
		pendingIndexes = append(pendingIndexes, i)
	}
	compact := func() []MinedProject {
		kept := make([]MinedProject, 0, len(out))
		for i, p := range out {
			if !dropped[i] {
				kept = append(kept, p)
			}
		}
		return kept
	}
	if len(pending) == 0 {
		fin.kept = compact()
		return fin
	}
	if m.opts.Analyzer == nil {
		fin.kept = compact()
		fin.warnings = append(fin.warnings, "AI project finalization unavailable; deterministic repository summaries were retained")
		return fin
	}
	// Review in bounded batches so an AI error on a later batch does not discard
	// earlier batches that already succeeded and can be cached immediately.
	const projectBatchSize = 8
	for start := 0; start < len(pending); start += projectBatchSize {
		if ctx.Err() != nil {
			for _, idx := range pendingIndexes[start:] {
				dropped[idx] = true
			}
			fin.retry = true
			break
		}
		end := min(start+projectBatchSize, len(pending))
		batchPending := pending[start:end]
		batchIndexes := pendingIndexes[start:end]
		deferBatch := func(warning string) {
			for _, idx := range batchIndexes {
				dropped[idx] = true
			}
			fin.retry = true
			fin.warnings = append(fin.warnings, warning)
		}
		candidates := make([]ProjectCandidate, 0, len(batchPending))
		for _, project := range batchPending {
			candidates = append(candidates, ProjectCandidate(project))
		}
		analyses, err := m.opts.Analyzer.FinalizeProjects(ctx, candidates)
		if err != nil {
			logRun.Warn("project_mine", "AI project finalization failed", map[string]any{"error": err.Error()})
			deferBatch(fmt.Sprintf("AI project review failed; %d unreviewed project(s) will be retried on the next mine: %v", len(batchPending), err))
			continue
		}
		ordered, err := orderProjectAnalyses(candidates, analyses)
		if err != nil {
			deferBatch(fmt.Sprintf("AI project review returned mismatched results; %d project(s) will be retried on the next mine: %v", len(batchPending), err))
			continue
		}
		finalized, err := applyProjectAnalyses(batchPending, ordered)
		if err != nil || len(finalized) != len(batchIndexes) {
			if err == nil {
				err = fmt.Errorf("got %d results for %d projects", len(finalized), len(batchIndexes))
			}
			deferBatch(fmt.Sprintf("AI project review failed validation; %d project(s) will be retried on the next mine: %v", len(batchPending), err))
			continue
		}
		for i, project := range finalized {
			origIdx := batchIndexes[i]
			hash := projectEvidenceHash(batchPending[i])
			key := projectAnalysisCacheKey(project.Project.ID)
			st.ProjectAnalysisCache[key] = ProjectAnalysisCacheEntry{EvidenceHash: hash, Analysis: ordered[i]}
			if ordered[i].Keep != nil && !*ordered[i].Keep {
				reject(origIdx, ordered[i].RejectReason)
				continue
			}
			out[origIdx] = project
		}
	}
	fin.kept = compact()
	return fin
}

func projectEvidenceHash(project MinedProject) string {
	// Exclude volatile lines (Last pushed / Stars / SizeKB) so routine pushes or
	// star changes do not thrash the AI project analysis cache.
	stableLines := make([]string, 0, 8)
	for _, line := range strings.Split(project.Evidence, "\n") {
		if strings.HasPrefix(line, "Last pushed:") || strings.HasPrefix(line, "Stars:") {
			continue
		}
		stableLines = append(stableLines, line)
	}
	payload, err := json.Marshal(struct {
		Project  domain.ProudProject `json:"project"`
		Evidence string              `json:"evidence"`
	}{Project: project.Project, Evidence: strings.Join(stableLines, "\n")})
	if err != nil {
		return ""
	}
	return compute.HashBLAKE3Hex(payload)
}

func projectAnalysisCacheKey(id string) string {
	return id
}

func orderProjectAnalyses(candidates []ProjectCandidate, analyses []ProjectAnalysis) ([]ProjectAnalysis, error) {
	if len(analyses) != len(candidates) {
		return nil, fmt.Errorf("got %d project analyses for %d candidates", len(analyses), len(candidates))
	}
	byID := make(map[string][]ProjectAnalysis, len(analyses))
	for _, analysis := range analyses {
		if analysis.ProjectID == "" {
			return nil, fmt.Errorf("project analysis missing project_id")
		}
		byID[analysis.ProjectID] = append(byID[analysis.ProjectID], analysis)
	}
	out := make([]ProjectAnalysis, len(candidates))
	for i, candidate := range candidates {
		matches := byID[candidate.Project.ID]
		if len(matches) == 0 {
			return nil, fmt.Errorf("missing project analysis %q", candidate.Project.ID)
		}
		out[i] = matches[0]
		byID[candidate.Project.ID] = matches[1:]
	}
	for id, matches := range byID {
		if len(matches) > 0 {
			return nil, fmt.Errorf("unexpected extra project analysis %q", id)
		}
	}
	return out, nil
}

func applyProjectAnalyses(candidates []MinedProject, analyses []ProjectAnalysis) ([]MinedProject, error) {
	if len(analyses) != len(candidates) {
		return nil, fmt.Errorf("got %d project analyses for %d candidates", len(analyses), len(candidates))
	}
	out := make([]MinedProject, len(candidates))
	for i, candidate := range candidates {
		analysis := analyses[i]
		if analysis.ProjectID != candidate.Project.ID {
			return nil, fmt.Errorf("analysis project_id %q does not match candidate %q", analysis.ProjectID, candidate.Project.ID)
		}
		project := candidate.Project
		if summary := cleanAIText(analysis.Summary, 600); summary != "" {
			project.Summary = summary
		}
		project.ArchitectureHighlights = cleanAIList(analysis.ArchitectureHighlights, 6, 240)
		project.ImpactMetrics = cleanAIList(analysis.ImpactMetrics, 6, 240)
		out[i] = candidate
		out[i].Project = project
		out[i].Analyzed = true
	}
	return out, nil
}

func applyProblemGroupsResilient(candidates []ProblemCandidate, groups []ProblemGroup) ([]domain.SolvedProblem, []string, error) {
	byRepo := make(map[string]map[string]CommitEvidence, len(candidates))
	existingByRepo := make(map[string]map[string]domain.SolvedProblem, len(candidates))
	for _, candidate := range candidates {
		repoKey := strings.ToLower(strings.TrimSpace(candidate.ProjectRef))
		commits := make(map[string]CommitEvidence, len(candidate.Commits))
		for _, commit := range candidate.Commits {
			commits[strings.ToLower(commit.SHA)] = commit
		}
		byRepo[repoKey] = commits
		existing := make(map[string]domain.SolvedProblem, len(candidate.ExistingProblems))
		for _, problem := range candidate.ExistingProblems {
			if problem.Status == domain.ItemAutoMined {
				existing[problem.ID] = problem
			}
		}
		existingByRepo[repoKey] = existing
	}

	resolveCommit := func(commits map[string]CommitEvidence, sha string) (string, CommitEvidence, bool) {
		clean := strings.ToLower(strings.TrimSpace(sha))
		if c, ok := commits[clean]; ok {
			return clean, c, true
		}
		// Accept unique 7+ char SHA prefixes emitted by LLMs.
		if len(clean) >= 7 {
			matchKey := ""
			var matchVal CommitEvidence
			count := 0
			for k, v := range commits {
				if strings.HasPrefix(k, clean) {
					matchKey = k
					matchVal = v
					count++
				}
			}
			if count == 1 {
				return matchKey, matchVal, true
			}
		}
		return "", CommitEvidence{}, false
	}

	used := make(map[string]struct{})
	usedExisting := make(map[string]struct{})
	out := make([]domain.SolvedProblem, 0, len(groups))
	var warnings []string
	for _, group := range groups {
		repoKey := strings.ToLower(strings.TrimSpace(group.ProjectRef))
		commits := byRepo[repoKey]
		if len(commits) == 0 || len(group.CommitSHAs) == 0 {
			warnings = append(warnings, fmt.Sprintf("skipped AI problem group %q: unknown repository or empty commits", group.Title))
			continue
		}
		var existing *domain.SolvedProblem
		if group.ExistingProblemID != "" {
			problem, ok := existingByRepo[repoKey][group.ExistingProblemID]
			if !ok {
				warnings = append(warnings, fmt.Sprintf("problem group %q ignored unknown existing_problem_id %q", group.Title, group.ExistingProblemID))
			} else if _, dup := usedExisting[repoKey+"\x00"+problem.ID]; dup {
				warnings = append(warnings, fmt.Sprintf("problem group %q ignored duplicate existing_problem_id %q", group.Title, problem.ID))
			} else {
				usedExisting[repoKey+"\x00"+problem.ID] = struct{}{}
				existing = &problem
			}
		}
		selected := make([]CommitEvidence, 0, len(group.CommitSHAs))
		for _, sha := range group.CommitSHAs {
			cleanSHA, commit, ok := resolveCommit(commits, sha)
			if !ok {
				warnings = append(warnings, fmt.Sprintf("problem group %q skipped unknown commit %q", group.Title, sha))
				continue
			}
			key := repoKey + "\x00" + cleanSHA
			if _, exists := used[key]; exists {
				continue
			}
			used[key] = struct{}{}
			selected = append(selected, commit)
		}
		if len(selected) == 0 {
			continue
		}
		out = append(out, buildAnalyzedProblem(group, selected, existing))
	}
	if len(groups) > 0 && len(out) == 0 {
		return nil, warnings, fmt.Errorf("all AI problem groups failed evidence validation")
	}
	return out, warnings, nil
}

func buildAnalyzedProblem(group ProblemGroup, commits []CommitEvidence, existing *domain.SolvedProblem) domain.SolvedProblem {
	primary := commits[0].Fallback
	if existing != nil {
		primary = *existing
	}
	var sourceRefs, tags, impacts []string
	if existing != nil {
		sourceRefs = append(sourceRefs, existing.Provenance.SourceRefs...)
		if existing.CommitURL != "" && !containsFold(sourceRefs, existing.CommitURL) {
			sourceRefs = append(sourceRefs, existing.CommitURL)
		}
		tags = append(tags, existing.Tags...)
		if existing.Impact != "" {
			impacts = append(impacts, existing.Impact)
		}
	}
	for _, commit := range commits {
		if commit.URL != "" && !containsFold(sourceRefs, commit.URL) {
			sourceRefs = append(sourceRefs, commit.URL)
		}
		for _, tag := range commit.Fallback.Tags {
			if !containsFold(tags, tag) {
				tags = append(tags, tag)
			}
		}
		if impact := strings.TrimSpace(commit.Fallback.Impact); impact != "" && !containsFold(impacts, impact) {
			impacts = append(impacts, impact)
		}
	}
	if title := cleanAIText(group.Title, 180); title != "" {
		primary.Title = title
	}
	if symptom := cleanAIText(group.Symptom, 500); symptom != "" {
		primary.Symptom = symptom
	}
	if rootCause := cleanAIText(group.RootCause, 600); rootCause != "" {
		primary.RootCause = rootCause
	}
	if solution := cleanAIText(group.SolutionAndTradeoffs, 900); solution != "" {
		primary.SolutionAndTradeoffs = solution
	}
	if aiImpact := cleanAIText(group.Impact, 400); aiImpact != "" && !containsFold(impacts, aiImpact) {
		impacts = append(impacts, aiImpact)
	}
	primary.ProjectRef = group.ProjectRef
	if existing == nil {
		primary.ID = kb.ProblemID(strings.ToLower(group.ProjectRef) + ":" + strings.ToLower(primary.CommitSHA))
	}
	primary.Tags = tags
	primary.Impact = strings.Join(impacts, "; ")
	primary.Provenance = domain.Provenance{File: kb.ComplexProblemsFile, SourceRefs: sourceRefs}
	return primary
}

func existingProblemsForRepo(problems []domain.SolvedProblem, repo string) []domain.SolvedProblem {
	var out []domain.SolvedProblem
	for _, problem := range problems {
		if problem.Status == domain.ItemAutoMined && strings.EqualFold(strings.TrimSpace(problem.ProjectRef), strings.TrimSpace(repo)) {
			out = append(out, problem)
		}
	}
	return out
}

func fallbackProblems(candidates []ProblemCandidate) []domain.SolvedProblem {
	var out []domain.SolvedProblem
	for _, candidate := range candidates {
		for _, commit := range candidate.Commits {
			out = append(out, commit.Fallback)
		}
	}
	return out
}

func cleanAIText(raw string, maxRunes int) string {
	clean := strings.Join(strings.Fields(strings.TrimSpace(raw)), " ")
	if clean == "" {
		return ""
	}
	return truncateClean(clean, maxRunes)
}

func cleanAIList(items []string, maxItems, maxRunes int) []string {
	out := make([]string, 0, min(len(items), maxItems))
	for _, item := range items {
		clean := cleanAIText(item, maxRunes)
		if clean == "" || containsFold(out, clean) {
			continue
		}
		out = append(out, clean)
		if len(out) == maxItems {
			break
		}
	}
	return out
}

func isStarterPlaceholderProject(kp domain.Project) bool {
	if strings.EqualFold(strings.TrimSpace(kp.Name), "Example Project") {
		return true
	}
	return strings.Contains(strings.ToLower(kp.RepoURL), "github.com/example/")
}

func normalizeProfileURL(raw string) (*url.URL, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return nil, false
	}
	if !strings.Contains(s, "://") {
		lower := strings.ToLower(s)
		if strings.HasPrefix(lower, "github.com/") || strings.HasPrefix(lower, "www.github.com/") ||
			strings.HasPrefix(lower, "gitlab.com/") || strings.HasPrefix(lower, "www.gitlab.com/") {
			s = "https://" + s
		}
	}
	u, err := url.Parse(s)
	if err != nil || u.Host == "" {
		return nil, false
	}
	return u, true
}

var (
	validRepoPartRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,99}$`)
	validSHARe      = regexp.MustCompile(`^[0-9a-fA-F]{7,64}$`)
)

func splitRepoSlug(slug string) (owner, repo string, ok bool) {
	parts := strings.Split(strings.Trim(strings.TrimSpace(slug), "/"), "/")
	if len(parts) != 2 {
		return "", "", false
	}
	if !validRepoPartRe.MatchString(parts[0]) || !validRepoPartRe.MatchString(parts[1]) {
		return "", "", false
	}
	if parts[0] == ".." || parts[1] == ".." {
		return "", "", false
	}
	return parts[0], parts[1], true
}

func isHostExact(host string, allowed ...string) bool {
	h := strings.ToLower(strings.TrimSpace(host))
	for _, a := range allowed {
		if h == a {
			return true
		}
	}
	return false
}

func extractGitHubTargets(compiled domain.CompiledKB) (usernames []string, repos []string) {
	links := compiled.Identity.Links
	all := make([]string, 0, 4+len(links.GitHubs)+len(links.Custom)+len(compiled.Projects)+len(compiled.ProudProjects))
	if links.GitHub != "" {
		all = append(all, links.GitHub)
	}
	all = append(all, links.GitHubs...)
	if links.Portfolio != "" {
		all = append(all, links.Portfolio)
	}
	if links.Website != "" {
		all = append(all, links.Website)
	}
	all = append(all, links.Custom...)
	for _, p := range compiled.Projects {
		if !isStarterPlaceholderProject(p) && p.RepoURL != "" {
			all = append(all, p.RepoURL)
		}
	}
	for _, pp := range compiled.ProudProjects {
		if pp.Status != domain.ItemArchived && pp.RepoURL != "" {
			all = append(all, pp.RepoURL)
		}
	}

	seenUsers := make(map[string]bool)
	seenRepos := make(map[string]bool)
	for _, rawField := range all {
		tokens := strings.FieldsFunc(rawField, func(r rune) bool { return r == ',' || r == ';' || r == ' ' || r == '\t' || r == '\n' })
		for _, raw := range tokens {
			u, ok := normalizeProfileURL(raw)
			if !ok || !isHostExact(u.Hostname(), "github.com", "www.github.com") {
				continue
			}
			parts := strings.Split(strings.Trim(u.Path, "/"), "/")
			if len(parts) == 1 && validRepoPartRe.MatchString(parts[0]) && parts[0] != ".." {
				key := strings.ToLower(parts[0])
				if !seenUsers[key] {
					seenUsers[key] = true
					usernames = append(usernames, parts[0])
				}
			} else if len(parts) >= 2 {
				slug := parts[0] + "/" + strings.TrimSuffix(parts[1], ".git")
				if o, r, valid := splitRepoSlug(slug); valid {
					key := strings.ToLower(o + "/" + r)
					if !seenRepos[key] {
						seenRepos[key] = true
						repos = append(repos, o+"/"+r)
					}
				}
			}
		}
	}
	return usernames, repos
}

func extractGitLabUsers(links domain.IdentityLinks) []string {
	all := make([]string, 0, 3+len(links.Custom))
	if links.GitHub != "" {
		all = append(all, links.GitHub)
	}
	if links.Portfolio != "" {
		all = append(all, links.Portfolio)
	}
	if links.Website != "" {
		all = append(all, links.Website)
	}
	all = append(all, links.Custom...)

	seen := make(map[string]bool)
	var users []string
	for _, raw := range all {
		u, ok := normalizeProfileURL(raw)
		if !ok || !isHostExact(u.Hostname(), "gitlab.com", "www.gitlab.com") {
			continue
		}
		parts := strings.Split(strings.Trim(u.Path, "/"), "/")
		if len(parts) >= 1 && validRepoPartRe.MatchString(parts[0]) && parts[0] != ".." {
			key := strings.ToLower(parts[0])
			if !seen[key] {
				seen[key] = true
				users = append(users, parts[0])
			}
		}
	}
	return users
}

func firstReadmeParagraph(readme string) string {
	var lines []string
	for _, line := range strings.Split(readme, "\n") {
		t := strings.TrimSpace(line)
		if t == "" {
			if len(lines) > 0 {
				break
			}
			continue
		}
		if strings.HasPrefix(t, "#") || strings.HasPrefix(t, "![") || strings.HasPrefix(t, "[![") {
			continue
		}
		lines = append(lines, t)
	}
	return truncateClean(strings.Join(lines, " "), 220)
}

func truncateClean(s string, maxRunes int) string {
	runes := []rune(s)
	if len(runes) <= maxRunes {
		return s
	}
	limit := maxRunes
	if limit > 3 {
		limit -= 3
	}
	cut := limit
	for i := limit; i > 0; i-- {
		if runes[i] == ' ' || runes[i] == '\t' {
			cut = i
			break
		}
	}
	return strings.TrimRight(string(runes[:cut]), " ,;:-") + "..."
}

func extractReadmeHeadings(readme string, limit int) []string {
	var out []string
	for _, line := range strings.Split(readme, "\n") {
		t := strings.TrimSpace(line)
		if strings.HasPrefix(t, "## ") {
			h := strings.TrimSpace(strings.TrimPrefix(t, "## "))
			lh := strings.ToLower(h)
			if lh == "license" || lh == "contributing" || lh == "changelog" {
				continue
			}
			out = append(out, h)
			if len(out) >= limit {
				break
			}
		}
	}
	return out
}

func containsFold(items []string, needle string) bool {
	for _, it := range items {
		if strings.EqualFold(it, needle) {
			return true
		}
	}
	return false
}
