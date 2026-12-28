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
	minProjectScore      = 2.0
	maxCommitFilesForAI  = 8
	maxPatchFilesForAI   = 3
	maxPatchRunesForAI   = 900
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
}

type Miner struct {
	opts Options
	now  func() time.Time
}

type MinedProject struct {
	Project    domain.ProudProject
	SourceETag string
	Evidence   string `json:"-"`
}

type Analyzer interface {
	FinalizeProjects(context.Context, []ProjectCandidate) ([]ProjectAnalysis, error)
	FinalizeProblems(context.Context, []ProblemCandidate) ([]ProblemGroup, error)
}

type ProjectCandidate struct {
	Project    domain.ProudProject `json:"project"`
	SourceETag string              `json:"-"`
	Evidence   string              `json:"evidence"`
}

type ProjectAnalysisCacheEntry struct {
	EvidenceHash string          `json:"evidence_hash"`
	Analysis     ProjectAnalysis `json:"analysis"`
}

type ProjectAnalysis struct {
	ProjectID              string   `json:"project_id"`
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
	ProjectRef       string                 `json:"project_ref"`
	Commits          []CommitEvidence       `json:"commits"`
	ExistingProblems []domain.SolvedProblem `json:"existing_problems,omitempty"`
	NewestSHA        string                 `json:"-"`
}

type ProblemGroup struct {
	ProjectRef           string   `json:"project_ref"`
	ExistingProblemID    string   `json:"existing_problem_id,omitempty"`
	CommitSHAs           []string `json:"commit_shas"`
	Title                string   `json:"title"`
	Symptom              string   `json:"symptom"`
	RootCause            string   `json:"root_cause"`
	SolutionAndTradeoffs string   `json:"solution_and_tradeoffs"`
}

type Result struct {
	Projects          []MinedProject         `json:"projects"`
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
	Size        int       `json:"size"`
	Stargazers  int       `json:"stargazers_count"`
	PushedAt    time.Time `json:"pushed_at"`
	Owner       struct {
		Login string `json:"login"`
	} `json:"owner"`
}

type ghCommitSummary struct {
	SHA     string `json:"sha"`
	HTMLURL string `json:"html_url"`
	Commit  struct {
		Message string `json:"message"`
		Author  struct {
			Name string    `json:"name"`
			Date time.Time `json:"date"`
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
	users, explicitRepos := extractGitHubTargets(compiled.Identity.Links)

	var repos []ghRepo
	for _, user := range users {
		listURL := fmt.Sprintf("%s/users/%s/repos?sort=pushed&per_page=%d", m.opts.GitHubAPIBase, url.PathEscape(user), maxReposToInspect)
		etagKey := "gh:list:" + user
		reqETag := ""
		if mineProjects && !mineProblems {
			reqETag = st.RepoETags[etagKey]
		}
		raw, etag, notMod, err := m.getJSON(ctx, listURL, reqETag, m.opts.GitHubToken, "")
		if err != nil {
			res.Warnings = append(res.Warnings, fmt.Sprintf("github list %s: %v", user, err))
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
		if mineProjects && !mineProblems {
			reqETag = st.RepoETags[etagKey]
		}
		raw, etag, notMod, err := m.getJSON(ctx, repoURL, reqETag, m.opts.GitHubToken, "")
		if err != nil {
			res.Warnings = append(res.Warnings, fmt.Sprintf("github repo %s: %v", slug, err))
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
		for _, r := range repos {
			if r.Fork || r.Archived {
				continue
			}
			res.ReposChecked++
			owner, repoName, ok := splitRepoSlug(r.FullName)
			if !ok {
				res.Warnings = append(res.Warnings, fmt.Sprintf("invalid repo full_name %q skipped", r.FullName))
				continue
			}
			readmeURL := fmt.Sprintf("%s/repos/%s/%s/readme", m.opts.GitHubAPIBase, url.PathEscape(owner), url.PathEscape(repoName))
			etagKey := "gh:readme:" + r.FullName
			readme, etag, notMod := m.fetchGitHubReadme(ctx, readmeURL, st.RepoETags[etagKey])
			if notMod {
				res.ReposNotModified++
				var cached bool
				readme, cached = st.ReadmeCache[etagKey]
				if !cached {
					readme, etag, _ = m.fetchGitHubReadme(ctx, readmeURL, "")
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
			score := scoreRepo(r, readme, m.opts.TargetTracks, m.now())
			if score >= minProjectScore {
				candidates = append(candidates, scoredRepo{
					repo:       r,
					score:      score,
					readme:     readme,
					sourceETag: etag,
				})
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
					ID:         kb.ProjectID(kp.Name),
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
		for _, r := range repos {
			if r.Fork {
				continue
			}
			if !mineProjects {
				res.ReposChecked++
			}
			candidate, scanned, skipped, unchanged, warnings, err := m.mineRepoCommits(ctx, r, users, st)
			res.Warnings = append(res.Warnings, warnings...)
			if err != nil {
				res.Warnings = append(res.Warnings, fmt.Sprintf("github commits %s: %v", r.FullName, err))
				continue
			}
			res.CommitsScanned += scanned
			res.CommitsSkipped += skipped
			if unchanged {
				res.CommitsNotChanged++
			}
			if len(candidate.Commits) > 0 {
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
				for _, candidate := range problemCandidates {
					groups, err := m.opts.Analyzer.FinalizeProblems(ctx, []ProblemCandidate{candidate})
					if err != nil {
						res.Warnings = append(res.Warnings, fmt.Sprintf("AI problem finalization failed for %s; deterministic commit summaries were retained: %v", candidate.ProjectRef, err))
						res.Problems = append(res.Problems, fallbackProblems([]ProblemCandidate{candidate})...)
						continue
					}
					problems, err := applyProblemGroups([]ProblemCandidate{candidate}, groups)
					if err != nil {
						res.Warnings = append(res.Warnings, fmt.Sprintf("AI problem finalization returned invalid evidence for %s; deterministic commit summaries were retained: %v", candidate.ProjectRef, err))
						res.Problems = append(res.Problems, fallbackProblems([]ProblemCandidate{candidate})...)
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
				continue
			}
			res.Projects = append(res.Projects, glProjs...)
		}
	}
	if mineProjects && len(res.Projects) > 0 {
		var warnings []string
		res.Projects, warnings = m.finalizeProjects(ctx, res.Projects, st)
		res.Warnings = append(res.Warnings, warnings...)
	}

	st.LinksHash = LinksHash(compiled.Identity.Links)
	return res, nil
}

func (m *Miner) mineRepoCommits(ctx context.Context, repo ghRepo, authors []string, st *State) (candidate ProblemCandidate, scanned, skipped int, unchanged bool, warnings []string, err error) {
	owner, repoName, ok := splitRepoSlug(repo.FullName)
	if !ok {
		return ProblemCandidate{}, 0, 0, false, nil, domain.NewError(domain.ErrKindValidationFailed, "miner.mineRepoCommits", fmt.Sprintf("invalid repo slug %q", repo.FullName), domain.ErrValidationFailed)
	}
	u := fmt.Sprintf("%s/repos/%s/%s/commits?per_page=%d", m.opts.GitHubAPIBase, url.PathEscape(owner), url.PathEscape(repoName), maxCommitsPerRepo)
	authorQuery := ""
	for _, author := range authors {
		if strings.EqualFold(repo.Owner.Login, author) {
			authorQuery = author
			break
		}
	}
	if authorQuery != "" {
		u += "&author=" + url.QueryEscape(authorQuery)
	}
	raw, _, _, err := m.getJSON(ctx, u, "", m.opts.GitHubToken, "")
	if err != nil {
		return ProblemCandidate{}, 0, 0, false, nil, err
	}
	var commits []ghCommitSummary
	if err := json.Unmarshal(raw, &commits); err != nil {
		return ProblemCandidate{}, 0, 0, false, nil, fmt.Errorf("decode commits: %w", err)
	}
	if len(commits) == 0 {
		return ProblemCandidate{}, 0, 0, true, nil, nil
	}

	lastSHA := st.LastCommitSHA[repo.FullName]
	if lastSHA != "" && commits[0].SHA == lastSHA {
		return ProblemCandidate{}, 0, 0, true, nil, nil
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
		if len(authors) > 0 && (c.Author == nil || c.Author.Login == "" || !containsFold(authors, c.Author.Login)) {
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
	return candidate, scanned, skipped, false, warnings, nil
}

func buildCommitEvidence(repo ghRepo, detail ghCommitDetail, tags []string) CommitEvidence {
	fallback := buildSolvedProblem(repo, detail, tags)
	files := make([]ChangedFile, 0, min(len(detail.Files), maxCommitFilesForAI))
	patchFiles := 0
	for _, file := range detail.Files {
		if len(files) >= maxCommitFilesForAI {
			break
		}
		patch := ""
		if strings.TrimSpace(file.Patch) != "" && patchFiles < maxPatchFilesForAI {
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

func (m *Miner) fetchGitHubReadme(ctx context.Context, readmeURL, etag string) (string, string, bool) {
	raw, newETag, notMod, err := m.getJSON(ctx, readmeURL, etag, m.opts.GitHubToken, "")
	if err != nil {
		return "", etag, false
	}
	if notMod {
		return "", etag, true
	}
	var doc struct {
		Content  string `json:"content"`
		Encoding string `json:"encoding"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return "", newETag, false
	}
	if strings.EqualFold(doc.Encoding, "base64") {
		decoded, err := base64.StdEncoding.DecodeString(strings.ReplaceAll(doc.Content, "\n", ""))
		if err == nil {
			return string(decoded), newETag, false
		}
	}
	return doc.Content, newETag, false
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
	}
	if err := json.Unmarshal(raw, &items); err != nil {
		return nil, fmt.Errorf("decode gitlab projects: %w", err)
	}
	if etag != "" {
		st.RepoETags[etagKey] = etag
	}
	out := make([]MinedProject, 0, len(items))
	for _, it := range items {
		if strings.TrimSpace(it.Description) == "" && it.StarCount == 0 {
			continue
		}
		summary := strings.TrimSpace(it.Description)
		if summary == "" {
			summary = fmt.Sprintf("GitLab repository %s", it.PathWithNamespace)
		}
		out = append(out, MinedProject{
			Project: domain.ProudProject{
				ID:         kb.ProjectID(it.Name),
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
	if resp.StatusCode == http.StatusTooManyRequests || (resp.StatusCode == http.StatusForbidden && strings.Contains(strings.ToLower(string(body)), "rate limit")) {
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

	impactRe    = regexp.MustCompile(`(?i)(\b\d+(?:\.\d+)?%\s*(?:faster|less|lower|reduction|decrease|improvement)|\breduced\b[^.\n]{0,60}|\b\d+(?:\.\d+)?x\s+faster|\b\d+ms\s*->\s*\d+ms)`)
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
	return strings.Join([]string{
		"Repository: " + r.FullName,
		"Description: " + r.Description,
		"Primary language: " + r.Language,
		"Topics: " + strings.Join(r.Topics, ", "),
		"README excerpt: " + truncateClean(stripReadmeNoise(readme), 3800),
	}, "\n")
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

// compactPatch retains hunk headers and changed lines (+/-) while dropping
// unchanged context lines to cut commit-mining prompt tokens without losing intent.
func compactPatch(patch string, maxRunes int) string {
	var kept []string
	for _, raw := range strings.Split(patch, "\n") {
		if strings.HasPrefix(raw, "@@") || strings.HasPrefix(raw, "+") || strings.HasPrefix(raw, "-") {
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

func (m *Miner) finalizeProjects(ctx context.Context, projects []MinedProject, st *State) ([]MinedProject, []string) {
	out := append([]MinedProject(nil), projects...)
	var pending []MinedProject
	pendingIndexes := make([]int, 0, len(projects))
	for i, project := range projects {
		hash := projectEvidenceHash(project)
		key := projectAnalysisCacheKey(project.Project.ID, hash)
		if cached, ok := st.ProjectAnalysisCache[key]; ok && cached.EvidenceHash == hash {
			if finalized, err := applyProjectAnalyses([]MinedProject{project}, []ProjectAnalysis{cached.Analysis}); err == nil {
				out[i] = finalized[0]
				continue
			}
		}
		pending = append(pending, project)
		pendingIndexes = append(pendingIndexes, i)
	}
	if len(pending) == 0 {
		return out, nil
	}
	if m.opts.Analyzer == nil {
		return out, []string{"AI project finalization unavailable; deterministic repository summaries were retained"}
	}
	candidates := make([]ProjectCandidate, 0, len(pending))
	for _, project := range pending {
		candidates = append(candidates, ProjectCandidate(project))
	}
	analyses, err := m.opts.Analyzer.FinalizeProjects(ctx, candidates)
	if err != nil {
		return out, []string{fmt.Sprintf("AI project finalization failed; deterministic repository summaries were retained: %v", err)}
	}
	ordered, err := orderProjectAnalyses(candidates, analyses)
	if err != nil {
		return out, []string{fmt.Sprintf("AI project finalization returned invalid evidence; deterministic repository summaries were retained: %v", err)}
	}
	finalized, err := applyProjectAnalyses(pending, ordered)
	if err != nil {
		return out, []string{fmt.Sprintf("AI project finalization failed validation; deterministic repository summaries were retained: %v", err)}
	}
	if len(finalized) != len(pendingIndexes) {
		return out, []string{"AI project finalization returned an inconsistent result count; deterministic repository summaries were retained"}
	}
	for i, project := range finalized {
		out[pendingIndexes[i]] = project
		hash := projectEvidenceHash(pending[i])
		key := projectAnalysisCacheKey(project.Project.ID, hash)
		st.ProjectAnalysisCache[key] = ProjectAnalysisCacheEntry{EvidenceHash: hash, Analysis: ordered[i]}
	}
	return out, nil
}

func projectEvidenceHash(project MinedProject) string {
	payload, err := json.Marshal(struct {
		Project  domain.ProudProject `json:"project"`
		Evidence string              `json:"evidence"`
	}{Project: project.Project, Evidence: project.Evidence})
	if err != nil {
		return ""
	}
	return compute.HashBLAKE3Hex(payload)
}

func projectAnalysisCacheKey(id, evidenceHash string) string {
	return id + ":" + evidenceHash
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
		if highlights := cleanAIList(analysis.ArchitectureHighlights, 6, 240); len(highlights) > 0 {
			project.ArchitectureHighlights = highlights
		}
		if impact := cleanAIList(analysis.ImpactMetrics, 6, 240); len(impact) > 0 {
			project.ImpactMetrics = impact
		}
		out[i] = candidate
		out[i].Project = project
	}
	return out, nil
}

func applyProblemGroups(candidates []ProblemCandidate, groups []ProblemGroup) ([]domain.SolvedProblem, error) {
	byRepo := make(map[string]map[string]CommitEvidence, len(candidates))
	existingByRepo := make(map[string]map[string]domain.SolvedProblem, len(candidates))
	for _, candidate := range candidates {
		commits := make(map[string]CommitEvidence, len(candidate.Commits))
		for _, commit := range candidate.Commits {
			commits[strings.ToLower(commit.SHA)] = commit
		}
		byRepo[candidate.ProjectRef] = commits
		existing := make(map[string]domain.SolvedProblem, len(candidate.ExistingProblems))
		for _, problem := range candidate.ExistingProblems {
			if problem.Status == domain.ItemAutoMined {
				existing[problem.ID] = problem
			}
		}
		existingByRepo[candidate.ProjectRef] = existing
	}
	used := make(map[string]struct{})
	usedExisting := make(map[string]struct{})
	out := make([]domain.SolvedProblem, 0, len(groups))
	for _, group := range groups {
		commits := byRepo[group.ProjectRef]
		if len(commits) == 0 || len(group.CommitSHAs) == 0 {
			return nil, fmt.Errorf("problem group has unknown repository or no commits")
		}
		var existing *domain.SolvedProblem
		if group.ExistingProblemID != "" {
			problem, ok := existingByRepo[group.ProjectRef][group.ExistingProblemID]
			if !ok {
				return nil, fmt.Errorf("problem group references unknown existing item %q", group.ExistingProblemID)
			}
			if _, ok := usedExisting[group.ProjectRef+"\x00"+problem.ID]; ok {
				return nil, fmt.Errorf("existing problem %q appears in multiple groups", problem.ID)
			}
			usedExisting[group.ProjectRef+"\x00"+problem.ID] = struct{}{}
			existing = &problem
		}
		selected := make([]CommitEvidence, 0, len(group.CommitSHAs))
		for _, sha := range group.CommitSHAs {
			cleanSHA := strings.ToLower(strings.TrimSpace(sha))
			key := group.ProjectRef + "\x00" + cleanSHA
			commit, ok := commits[cleanSHA]
			if !ok {
				return nil, fmt.Errorf("problem group references unknown commit %q", sha)
			}
			if _, exists := used[key]; exists {
				return nil, fmt.Errorf("commit %q appears in multiple problem groups", sha)
			}
			used[key] = struct{}{}
			selected = append(selected, commit)
		}
		out = append(out, buildAnalyzedProblem(group, selected, existing))
	}
	return out, nil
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

func extractGitHubTargets(links domain.IdentityLinks) (usernames []string, repos []string) {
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

	seenUsers := make(map[string]bool)
	seenRepos := make(map[string]bool)
	for _, raw := range all {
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
