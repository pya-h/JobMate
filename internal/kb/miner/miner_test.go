package miner_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pya-h/JobMate/internal/domain"
	"github.com/pya-h/JobMate/internal/kb/miner"
	"github.com/pya-h/JobMate/internal/testkit"
)

func TestMain(m *testing.M) {
	testkit.VerifyNoLeaks(m)
}

func TestMineProjectsAndProblemsWithETagAndSHACursor(t *testing.T) {
	var readmeHits atomic.Int32
	var commitDetailHits atomic.Int32

	readme := base64.StdEncoding.EncodeToString([]byte("# JobEngine\n\nHigh-throughput Go job scheduler.\n\n## Architecture\nSharded queues.\n\n## Benchmarks\n50k jobs/sec with tests.\n"))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/users/alice/repos":
			if r.Header.Get("If-None-Match") == `"repos-v1"` {
				w.WriteHeader(http.StatusNotModified)
				return
			}
			w.Header().Set("ETag", `"repos-v1"`)
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{
					"name":             "jobengine",
					"full_name":        "alice/jobengine",
					"html_url":         "https://github.com/alice/jobengine",
					"description":      "Distributed Go scheduler",
					"language":         "Go",
					"topics":           []string{"go", "postgres", "testing"},
					"fork":             false,
					"archived":         false,
					"size":             120,
					"stargazers_count": 12,
					"pushed_at":        testkit.FixedUTC.Add(-24 * time.Hour).Format(time.RFC3339),
					"owner":            map[string]any{"login": "alice"},
				},
				{
					"name":      "forked-repo",
					"full_name": "alice/forked-repo",
					"fork":      true,
					"owner":     map[string]any{"login": "alice"},
				},
			})
		case "/repos/alice/jobengine/readme":
			readmeHits.Add(1)
			if r.Header.Get("If-None-Match") == `"readme-v1"` {
				w.WriteHeader(http.StatusNotModified)
				return
			}
			w.Header().Set("ETag", `"readme-v1"`)
			_ = json.NewEncoder(w).Encode(map[string]any{"encoding": "base64", "content": readme})
		case "/repos/alice/jobengine/commits":
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{
					"sha":      "aaa111122223333",
					"html_url": "https://github.com/alice/jobengine/commit/aaa111122223333",
					"commit": map[string]any{
						"message": "fix: eliminate deadlock in worker pool\n\nRoot cause: nested mutex lock order between dispatcher and queue.\nReduced p99 timeouts by 90%.",
					},
					"author": map[string]any{"login": "alice"},
				},
				{
					"sha":    "bbb444455556666",
					"commit": map[string]any{"message": "fix: typo in README.md"},
					"author": map[string]any{"login": "alice"},
				},
				{
					"sha":    "ccc777788889999",
					"commit": map[string]any{"message": "fix: bump dependencies"},
					"author": map[string]any{"login": "alice"},
				},
				{
					"sha":    "ddd000011112222",
					"commit": map[string]any{"message": "[FIX] update go.sum lockfile"},
					"author": map[string]any{"login": "alice"},
				},
				{
					"sha":    "eee333344445555",
					"commit": map[string]any{"message": "fix: tiny 1-line tweak"},
					"author": map[string]any{"login": "alice"},
				},
			})
		case "/repos/alice/jobengine/commits/aaa111122223333":
			commitDetailHits.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"sha":      "aaa111122223333",
				"html_url": "https://github.com/alice/jobengine/commit/aaa111122223333",
				"commit": map[string]any{
					"message": "fix: eliminate deadlock in worker pool\n\nRoot cause: nested mutex lock order between dispatcher and queue.\nReduced p99 timeouts by 90%.",
				},
				"stats": map[string]any{"additions": 24, "deletions": 18, "total": 42},
				"files": []map[string]any{
					{"filename": "internal/pool/worker.go", "changes": 42},
				},
			})
		case "/repos/alice/jobengine/commits/ddd000011112222":
			commitDetailHits.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"sha":   "ddd000011112222",
				"stats": map[string]any{"additions": 100, "deletions": 20, "total": 120},
				"files": []map[string]any{
					{"filename": "go.sum", "changes": 120},
				},
			})
		case "/repos/alice/jobengine/commits/eee333344445555":
			commitDetailHits.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"sha":   "eee333344445555",
				"stats": map[string]any{"additions": 1, "deletions": 1, "total": 2},
				"files": []map[string]any{
					{"filename": "internal/pool/util.go", "changes": 2},
				},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	compiled := domain.CompiledKB{
		Identity: domain.Identity{
			Links: domain.IdentityLinks{GitHub: "github.com/alice"},
		},
		Projects: []domain.Project{
			{Name: "Example Project", RepoURL: "https://github.com/example/project"},
		},
	}
	st := &miner.State{
		RepoETags:     make(map[string]string),
		LastCommitSHA: make(map[string]string),
	}
	m := miner.New(miner.Options{
		GitHubAPIBase: srv.URL,
		HTTPClient:    srv.Client(),
		TargetTracks:  []string{"Go"},
		Now:           func() time.Time { return testkit.FixedUTC },
	})

	res1, err := m.Mine(context.Background(), compiled, st, true, true)
	if err != nil {
		t.Fatalf("first Mine: %v", err)
	}
	if len(res1.Projects) != 1 || res1.Projects[0].Project.Title != "jobengine" || res1.Projects[0].Project.Status != domain.ItemAutoMined {
		t.Fatalf("unexpected mined projects: %+v", res1.Projects)
	}
	if len(res1.Problems) != 1 {
		t.Fatalf("expected exactly 1 high-signal problem (skipping typo/bump/lockfile/1-line), got %d: %+v", len(res1.Problems), res1.Problems)
	}
	prob := res1.Problems[0]
	if prob.Status != domain.ItemAutoMined || !strings.Contains(prob.RootCause, "nested mutex") || prob.CommitSHA != "aaa111122223333" {
		t.Fatalf("unexpected problem record: %+v", prob)
	}
	if st.LastCommitSHA["alice/jobengine"] != "aaa111122223333" {
		t.Fatalf("expected SHA cursor updated, got %+v", st.LastCommitSHA)
	}

	// Second run with unchanged ETag & SHA must skip commit detail calls.
	prevDetails := commitDetailHits.Load()
	res2, err := m.Mine(context.Background(), compiled, st, false, true)
	if err != nil {
		t.Fatalf("second Mine (problems): %v", err)
	}
	if res2.CommitsNotChanged != 1 || len(res2.Problems) != 0 || commitDetailHits.Load() != prevDetails {
		t.Fatalf("expected unchanged SHA skip, got res=%+v details=%d->%d", res2, prevDetails, commitDetailHits.Load())
	}

	// Projects-only run with unchanged repo list ETag must receive 304 Not Modified.
	delete(st.ReadmeCache, "gh:readme:alice/jobengine")
	res3, err := m.Mine(context.Background(), compiled, st, true, false)
	if err != nil {
		t.Fatalf("third Mine (projects ETag): %v", err)
	}
	if res3.ReposNotModified != 2 || len(res3.Projects) != 1 {
		t.Fatalf("expected repo cache and README refresh to survive 304 responses, got %+v", res3)
	}
	if _, ok := st.ReadmeCache["gh:readme:alice/jobengine"]; !ok {
		t.Fatalf("expected legacy README cache miss to be refetched and cached")
	}
}

func TestMineMultipleGitHubProfilesAndCachedRepoLists(t *testing.T) {
	profiles := map[string]map[string]any{
		"alice": {"name": "alpha", "full_name": "alice/alpha", "html_url": "https://github.com/alice/alpha", "description": "Go queue engine", "language": "Go", "size": 50, "pushed_at": testkit.FixedUTC.Format(time.RFC3339)},
		"bob":   {"name": "beta", "full_name": "bob/beta", "html_url": "https://github.com/bob/beta", "description": "Go worker service", "language": "Go", "size": 50, "pushed_at": testkit.FixedUTC.Format(time.RFC3339)},
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for user, repo := range profiles {
			if r.URL.Path == "/users/"+user+"/repos" {
				etag := `"` + user + `-repos"`
				if r.Header.Get("If-None-Match") == etag {
					w.WriteHeader(http.StatusNotModified)
					return
				}
				w.Header().Set("ETag", etag)
				_ = json.NewEncoder(w).Encode([]map[string]any{repo})
				return
			}
		}
		for _, repo := range profiles {
			fullName := repo["full_name"].(string)
			if r.URL.Path == "/repos/"+fullName+"/readme" {
				etag := `"` + strings.ReplaceAll(fullName, "/", "-") + `-readme"`
				if r.Header.Get("If-None-Match") == etag {
					w.WriteHeader(http.StatusNotModified)
					return
				}
				w.Header().Set("ETag", etag)
				_ = json.NewEncoder(w).Encode(map[string]any{"encoding": "base64", "content": base64.StdEncoding.EncodeToString([]byte("# Project\n\nA reliable Go service with queue architecture and tests."))})
				return
			}
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	compiled := domain.CompiledKB{Identity: domain.Identity{Links: domain.IdentityLinks{
		GitHub: "https://github.com/alice",
		Custom: []string{"https://github.com/bob"},
	}}}
	state := &miner.State{}
	analyzer := &analyzerStub{}
	m := miner.New(miner.Options{GitHubAPIBase: srv.URL, HTTPClient: srv.Client(), Now: func() time.Time { return testkit.FixedUTC }, Analyzer: analyzer})
	first, err := m.Mine(context.Background(), compiled, state, true, false)
	if err != nil {
		t.Fatalf("first Mine: %v", err)
	}
	if len(first.Projects) != 2 {
		t.Fatalf("expected projects from both GitHub profiles, got %+v", first.Projects)
	}
	if analyzer.projectCalls != 1 || len(state.ProjectAnalysisCache) != 2 {
		t.Fatalf("expected one project analysis and two cached results, calls=%d cache=%d", analyzer.projectCalls, len(state.ProjectAnalysisCache))
	}
	second, err := m.Mine(context.Background(), compiled, state, true, false)
	if err != nil {
		t.Fatalf("second Mine: %v", err)
	}
	if len(second.Projects) != 2 || second.ReposNotModified != 4 {
		t.Fatalf("expected cached repositories after both list and README 304s, got %+v", second)
	}
	if analyzer.projectCalls != 1 {
		t.Fatalf("expected unchanged projects to reuse AI analyses, calls=%d", analyzer.projectCalls)
	}
}

func TestMineExplicitGitHubRepoPersistsAcrossNotModifiedResponse(t *testing.T) {
	var repoHits atomic.Int32
	var readmeHits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/alice/solo":
			repoHits.Add(1)
			if r.Header.Get("If-None-Match") == `"solo-v1"` {
				w.WriteHeader(http.StatusNotModified)
				return
			}
			w.Header().Set("ETag", `"solo-v1"`)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"name": "solo", "full_name": "alice/solo", "html_url": "https://github.com/alice/solo",
				"description": "Reliable Go worker scheduler", "language": "Go", "size": 120,
				"pushed_at": testkit.FixedUTC.Format(time.RFC3339), "owner": map[string]any{"login": "alice"},
			})
		case "/repos/alice/solo/readme":
			readmeHits.Add(1)
			if r.Header.Get("If-None-Match") == `"solo-readme-v1"` {
				w.WriteHeader(http.StatusNotModified)
				return
			}
			w.Header().Set("ETag", `"solo-readme-v1"`)
			content := base64.StdEncoding.EncodeToString([]byte("# Solo\n\nA tested Go worker service with reliable queue processing."))
			_ = json.NewEncoder(w).Encode(map[string]any{"encoding": "base64", "content": content})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	compiled := domain.CompiledKB{Identity: domain.Identity{Links: domain.IdentityLinks{GitHub: "https://github.com/alice/solo"}}}
	analyzer := &analyzerStub{}
	m := miner.New(miner.Options{GitHubAPIBase: srv.URL, HTTPClient: srv.Client(), Analyzer: analyzer})
	state := &miner.State{}
	first, err := m.Mine(context.Background(), compiled, state, true, false)
	if err != nil {
		t.Fatalf("first Mine: %v", err)
	}
	if len(first.Projects) != 1 {
		t.Fatalf("expected explicit repository to be mined, got %+v", first.Projects)
	}

	stateDir := t.TempDir()
	if err := miner.SaveState(stateDir, *state); err != nil {
		t.Fatalf("save state: %v", err)
	}
	reloaded, err := miner.LoadState(stateDir)
	if err != nil {
		t.Fatalf("reload state: %v", err)
	}
	second, err := m.Mine(context.Background(), compiled, &reloaded, true, false)
	if err != nil {
		t.Fatalf("second Mine: %v", err)
	}
	if len(second.Projects) != 1 || second.ReposNotModified != 2 {
		t.Fatalf("expected project and README caches after reload and 304s, got %+v", second)
	}
	if repoHits.Load() != 2 || readmeHits.Load() != 2 || analyzer.projectCalls != 1 {
		t.Fatalf("expected cached 304 responses and AI result reuse, repo=%d readme=%d analysis=%d", repoHits.Load(), readmeHits.Load(), analyzer.projectCalls)
	}
}

type analyzerStub struct {
	projectCalls  int
	projects      []miner.ProjectAnalysis
	groups        []miner.ProblemGroup
	problemCalls  int
	problemInputs []miner.ProblemCandidate
}

func (a *analyzerStub) FinalizeProjects(_ context.Context, in []miner.ProjectCandidate) ([]miner.ProjectAnalysis, error) {
	a.projectCalls++
	if a.projects == nil {
		out := make([]miner.ProjectAnalysis, 0, len(in))
		for _, candidate := range in {
			out = append(out, miner.ProjectAnalysis{ProjectID: candidate.Project.ID, Summary: "AI: " + candidate.Project.Summary})
		}
		return out, nil
	}
	return a.projects, nil
}

func (a *analyzerStub) FinalizeProblems(_ context.Context, in []miner.ProblemCandidate) ([]miner.ProblemGroup, error) {
	a.problemCalls++
	a.problemInputs = append(a.problemInputs, in...)
	return a.groups, nil
}

func TestMineProblemAnalysisGroupsRelatedCommits(t *testing.T) {
	const firstSHA = "aaa111122223333"
	const secondSHA = "bbb444455556666"
	commits := []map[string]any{
		{"sha": firstSHA, "html_url": "https://github.com/alice/worker/commit/" + firstSHA, "commit": map[string]any{"message": "fix: prevent worker starvation\n\nReduced median worker wait time."}},
		{"sha": secondSHA, "html_url": "https://github.com/alice/worker/commit/" + secondSHA, "commit": map[string]any{"message": "fix: avoid lost wakeups"}},
	}
	details := map[string]map[string]any{
		firstSHA:  {"sha": firstSHA, "html_url": commits[0]["html_url"], "commit": map[string]any{"message": "fix: prevent worker starvation\n\nReduced median worker wait time."}, "stats": map[string]any{"additions": 8, "deletions": 3, "total": 11}, "files": []map[string]any{{"filename": "internal/worker.go", "status": "modified", "additions": 8, "deletions": 3, "changes": 11, "patch": "@@ -1 +1 @@\n- wait\n+ wake"}}},
		secondSHA: {"sha": secondSHA, "html_url": commits[1]["html_url"], "commit": map[string]any{"message": "fix: avoid lost wakeups"}, "stats": map[string]any{"additions": 6, "deletions": 2, "total": 8}, "files": []map[string]any{{"filename": "internal/worker.go", "status": "modified", "additions": 6, "deletions": 2, "changes": 8, "patch": "@@ -4 +4 @@\n- signal\n+ signal under lock"}}},
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/alice/worker":
			_ = json.NewEncoder(w).Encode(map[string]any{"name": "worker", "full_name": "alice/worker", "html_url": "https://github.com/alice/worker", "owner": map[string]any{"login": "alice"}})
		case "/repos/alice/worker/commits":
			_ = json.NewEncoder(w).Encode(commits)
		default:
			sha := strings.TrimPrefix(r.URL.Path, "/repos/alice/worker/commits/")
			if detail, ok := details[sha]; ok {
				_ = json.NewEncoder(w).Encode(detail)
				return
			}
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	analyzer := &analyzerStub{groups: []miner.ProblemGroup{{
		ProjectRef:           "alice/worker",
		CommitSHAs:           []string{firstSHA, secondSHA},
		Title:                "Resolved worker starvation and missed wakeups",
		Symptom:              "Workers could remain idle while queued work was available.",
		RootCause:            "Wakeup signaling could race with the worker wait transition.",
		SolutionAndTradeoffs: "Moved the signal into the synchronized state transition, reducing the lost-wakeup window.",
	}}}
	m := miner.New(miner.Options{GitHubAPIBase: srv.URL, HTTPClient: srv.Client(), Analyzer: analyzer})
	compiled := domain.CompiledKB{Identity: domain.Identity{Links: domain.IdentityLinks{GitHub: "https://github.com/alice/worker"}}}
	state := &miner.State{}
	result, err := m.Mine(context.Background(), compiled, state, false, true)
	if err != nil {
		t.Fatalf("Mine: %v", err)
	}
	if analyzer.problemCalls != 1 || len(analyzer.problemInputs) != 1 {
		t.Fatalf("expected one AI analysis batch, calls=%d inputs=%d", analyzer.problemCalls, len(analyzer.problemInputs))
	}
	input := analyzer.problemInputs[0]
	if len(input.Commits) != 2 || input.Commits[0].Files[0].Path != "internal/worker.go" || input.Commits[0].Files[0].Patch == "" {
		t.Fatalf("expected AI analysis to receive commit messages, changed paths, and patch excerpts: %+v", input)
	}
	if len(input.Commits[0].SignalTags) == 0 || input.Commits[0].SignalTags[0] != "fix" ||
		!strings.Contains(input.Commits[0].MeasuredImpact, "Reduced median worker wait time") {
		t.Fatalf("expected AI analysis to receive deterministic signal and impact helpers: %+v", input.Commits[0])
	}
	if len(result.Problems) != 1 {
		t.Fatalf("expected related commits to be grouped into one problem, got %+v", result.Problems)
	}
	problem := result.Problems[0]
	if problem.Title != "Resolved worker starvation and missed wakeups" || len(problem.Provenance.SourceRefs) != 2 || problem.CommitSHA != firstSHA {
		t.Fatalf("unexpected grouped problem: %+v", problem)
	}
	if state.LastCommitSHA["alice/worker"] != firstSHA {
		t.Fatalf("expected latest commit cursor to advance, got %+v", state.LastCommitSHA)
	}
	second, err := m.Mine(context.Background(), compiled, state, false, true)
	if err != nil {
		t.Fatalf("second Mine: %v", err)
	}
	if len(second.Problems) != 0 || analyzer.problemCalls != 1 || second.CommitsNotChanged != 1 {
		t.Fatalf("expected unchanged commit page to skip another AI call, result=%+v calls=%d", second, analyzer.problemCalls)
	}
}

func TestCommitFormatsTrivialFiltersAndCleanTruncation(t *testing.T) {
	longBody := strings.Repeat("Reused prepared statements safely across worker loops while preserving transaction isolation ", 5)
	commits := []struct {
		sha  string
		msg  string
		file string
		chg  int
	}{
		{"c010000", "fix(cli): resolve symlinked repository path", "src/Cli/Console.php", 18},
		{"c020000", "fix(src/pkg/db)!: handle connection reset on retry", "src/pkg/db/conn.go", 22},
		{"c030000", "[FIX] auth: reject expired session tokens", "internal/auth/session.go", 16},
		{"c040000", "[FIX][router] prevent duplicate route registration", "internal/router/mux.go", 14},
		{"c050000", "[FIX/queue] drain buffered jobs on shutdown", "internal/queue/worker.go", 20},
		{"c060000", "[HOTFIX] cache: avoid stale key eviction", "internal/cache/lru.go", 12},
		{"c070000", "perf(db): reuse prepared statements per SQL text\n\n" + longBody, "packages/db/PdoDatabase.php", 30},
		{"c080000", "[PERF] pool: batch inserts", "internal/pool/batch.go", 25},
		{"c090000", "security(upload): block zip-slip path traversal", "internal/upload/zip.go", 15},
		{"c100000", "Fix nil pointer crash in worker pool", "internal/pool/worker.go", 10},
		// Trivial / non-problem commits that must be skipped:
		{"c110000", "fix(docs): typo in readme", "internal/doc.go", 10},
		{"c120000", "fix(style): gofmt formatting", "internal/style.go", 10},
		{"c130000", "chore(deps): bump pgx", "go.mod", 10},
		{"c140000", "docs(api): add examples", "internal/api.go", 10},
		{"c150000", "fix: linting warnings", "internal/lint.go", 10},
		{"c160000", "fix(util): tiny 1-line tweak", "internal/util.go", 2},
		{"c170000", "[FIX] refresh lockfile", "go.sum", 120},
	}

	commitList := make([]map[string]any, 0, len(commits))
	details := make(map[string]map[string]any, len(commits))
	for _, c := range commits {
		commitList = append(commitList, map[string]any{
			"sha":      c.sha,
			"html_url": "https://github.com/alice/app/commit/" + c.sha,
			"commit":   map[string]any{"message": c.msg},
			"author":   map[string]any{"login": "alice"},
		})
		add := c.chg
		del := 2
		if c.chg <= 2 {
			del = 0
		}
		details[c.sha] = map[string]any{
			"sha":      c.sha,
			"html_url": "https://github.com/alice/app/commit/" + c.sha,
			"commit":   map[string]any{"message": c.msg},
			"stats":    map[string]any{"additions": add, "deletions": del, "total": add + del},
			"files":    []map[string]any{{"filename": c.file, "changes": add + del}},
		}
	}

	checkBatch := func(t *testing.T, batch []map[string]any) []domain.SolvedProblem {
		t.Helper()
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/repos/alice/app":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"name":      "app",
					"full_name": "alice/app",
					"html_url":  "https://github.com/alice/app",
					"owner":     map[string]any{"login": "alice"},
				})
			case "/repos/alice/app/commits":
				_ = json.NewEncoder(w).Encode(batch)
			default:
				if strings.HasPrefix(r.URL.Path, "/repos/alice/app/commits/") {
					sha := strings.TrimPrefix(r.URL.Path, "/repos/alice/app/commits/")
					if d, ok := details[sha]; ok {
						_ = json.NewEncoder(w).Encode(d)
						return
					}
				}
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer srv.Close()

		compiled := domain.CompiledKB{
			Identity: domain.Identity{
				Links: domain.IdentityLinks{GitHub: "https://github.com/alice/app"},
			},
		}
		m := miner.New(miner.Options{
			GitHubAPIBase: srv.URL,
			HTTPClient:    srv.Client(),
			Now:           func() time.Time { return testkit.FixedUTC },
		})
		st := &miner.State{
			RepoETags:     make(map[string]string),
			LastCommitSHA: make(map[string]string),
		}
		res, err := m.Mine(context.Background(), compiled, st, false, true)
		if err != nil {
			t.Fatalf("Mine: %v", err)
		}
		return res.Problems
	}

	// Run in batches of 5 to stay within maxProblemsPerRepo per repo scan.
	found := make(map[string]domain.SolvedProblem)
	for i := 0; i < len(commitList); i += 5 {
		end := i + 5
		if end > len(commitList) {
			end = len(commitList)
		}
		for _, p := range checkBatch(t, commitList[i:end]) {
			found[p.CommitSHA] = p
		}
	}

	wantTags := map[string][]string{
		"c010000": {"fix"},
		"c020000": {"fix"},
		"c030000": {"fix"},
		"c040000": {"fix"},
		"c050000": {"fix"},
		"c060000": {"fix"},
		"c070000": {"perf"},
		"c080000": {"perf"},
		"c090000": {"security"},
		"c100000": {"fix", "crash"},
	}
	if len(found) != len(wantTags) {
		t.Fatalf("got %d mined problems, want %d: %+v", len(found), len(wantTags), found)
	}
	for sha, required := range wantTags {
		prob, ok := found[sha]
		if !ok {
			t.Fatalf("expected commit %s to be mined", sha)
		}
		for _, tag := range required {
			if !containsTag(prob.Tags, tag) {
				t.Fatalf("commit %s tags = %v, want tag %q", sha, prob.Tags, tag)
			}
		}
	}
	if !strings.Contains(found["c010000"].RootCause, "cli") {
		t.Fatalf("expected scope 'cli' in root cause, got %q", found["c010000"].RootCause)
	}
	sol := found["c070000"].SolutionAndTradeoffs
	bodyPart, _, _ := strings.Cut(sol, " | ")
	if !strings.HasSuffix(bodyPart, "...") || strings.HasSuffix(bodyPart, " ......") {
		t.Fatalf("expected clean word-boundary ellipsis truncation, got %q", bodyPart)
	}
}

func containsTag(tags []string, want string) bool {
	for _, t := range tags {
		if t == want {
			return true
		}
	}
	return false
}

type failingAnalyzer struct {
	projectCalls int
	problemCalls int
}

func (a *failingAnalyzer) FinalizeProjects(context.Context, []miner.ProjectCandidate) ([]miner.ProjectAnalysis, error) {
	a.projectCalls++
	return nil, errors.New("provider rate limited")
}

func (a *failingAnalyzer) FinalizeProblems(context.Context, []miner.ProblemCandidate) ([]miner.ProblemGroup, error) {
	a.problemCalls++
	return nil, errors.New("provider rate limited")
}

func newWorkerRepoServer(t *testing.T) *httptest.Server {
	t.Helper()
	const sha = "aaa111122223333"
	readme := base64.StdEncoding.EncodeToString([]byte("# Worker\n\nA Go worker service with queue architecture, design notes, and tests.\n"))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/users/alice/repos":
			_ = json.NewEncoder(w).Encode([]map[string]any{{
				"name": "worker", "full_name": "alice/worker", "html_url": "https://github.com/alice/worker",
				"description": "Go worker service", "language": "Go", "size": 80, "stargazers_count": 3,
				"pushed_at": testkit.FixedUTC.Format(time.RFC3339), "owner": map[string]any{"login": "alice"},
			}})
		case "/repos/alice/worker/readme":
			_ = json.NewEncoder(w).Encode(map[string]any{"encoding": "base64", "content": readme})
		case "/repos/alice/worker/commits":
			_ = json.NewEncoder(w).Encode([]map[string]any{{
				"sha": sha, "commit": map[string]any{"message": "fix: prevent deadlock in dispatcher"}, "author": map[string]any{"login": "alice"},
			}})
		case "/repos/alice/worker/commits/" + sha:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"sha": sha, "commit": map[string]any{"message": "fix: prevent deadlock in dispatcher"},
				"stats": map[string]any{"additions": 9, "deletions": 4, "total": 13},
				"files": []map[string]any{{"filename": "internal/dispatch.go", "changes": 13, "patch": "@@ -1 +1 @@\n-lock\n+tryLock"}},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestMineDefersUnreviewedItemsWhenAIFails(t *testing.T) {
	srv := newWorkerRepoServer(t)
	analyzer := &failingAnalyzer{}
	m := miner.New(miner.Options{GitHubAPIBase: srv.URL, HTTPClient: srv.Client(), Now: func() time.Time { return testkit.FixedUTC }, Analyzer: analyzer})
	compiled := domain.CompiledKB{Identity: domain.Identity{Links: domain.IdentityLinks{GitHub: "https://github.com/alice"}}}
	state := &miner.State{}

	res, err := m.Mine(context.Background(), compiled, state, true, true)
	if err != nil {
		t.Fatalf("Mine: %v", err)
	}
	if analyzer.projectCalls != 1 || analyzer.problemCalls != 1 {
		t.Fatalf("expected one AI attempt each, projects=%d problems=%d", analyzer.projectCalls, analyzer.problemCalls)
	}
	if len(res.Projects) != 0 || len(res.Problems) != 0 {
		t.Fatalf("expected unreviewed items to be deferred, got projects=%+v problems=%+v", res.Projects, res.Problems)
	}
	if state.LastCommitSHA["alice/worker"] != "" {
		t.Fatalf("expected commit cursor to stay put for retry, got %q", state.LastCommitSHA["alice/worker"])
	}
	if state.LinksHash != "" {
		t.Fatalf("expected links hash to stay unsaved after an incomplete mine")
	}
}

func TestMineReportsAIRejectedProjects(t *testing.T) {
	srv := newWorkerRepoServer(t)
	keep := false
	analyzer := &analyzerStub{}
	m := miner.New(miner.Options{GitHubAPIBase: srv.URL, HTTPClient: srv.Client(), Now: func() time.Time { return testkit.FixedUTC }, Analyzer: analyzer})
	compiled := domain.CompiledKB{Identity: domain.Identity{Links: domain.IdentityLinks{GitHub: "https://github.com/alice"}}}
	state := &miner.State{}

	first, err := m.Mine(context.Background(), compiled, state, true, false)
	if err != nil || len(first.Projects) != 1 {
		t.Fatalf("first Mine: err=%v projects=%+v", err, first.Projects)
	}
	if !first.Projects[0].Analyzed || !strings.HasPrefix(first.Projects[0].Project.Summary, "AI: ") {
		t.Fatalf("expected an AI-reviewed project, got %+v", first.Projects[0])
	}
	if state.ProjectsLinksHash == "" {
		t.Fatalf("expected projects links hash saved after a complete project mine")
	}
	if state.LinksHash != "" {
		t.Fatalf("expected combined links hash to remain unset until both projects and problems are mined, got %q", state.LinksHash)
	}

	analyzer.projects = []miner.ProjectAnalysis{{ProjectID: first.Projects[0].Project.ID, Keep: &keep, RejectReason: "toy demo"}}
	state.ProjectAnalysisCache = map[string]miner.ProjectAnalysisCacheEntry{}
	second, err := m.Mine(context.Background(), compiled, state, true, false)
	if err != nil {
		t.Fatalf("second Mine: %v", err)
	}
	if len(second.Projects) != 0 || len(second.RejectedProjects) != 1 || second.RejectedProjects[0].ID != first.Projects[0].Project.ID {
		t.Fatalf("expected the project to be reported as rejected, got kept=%+v rejected=%+v", second.Projects, second.RejectedProjects)
	}
}
