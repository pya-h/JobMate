package miner_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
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
	res3, err := m.Mine(context.Background(), compiled, st, true, false)
	if err != nil {
		t.Fatalf("third Mine (projects ETag): %v", err)
	}
	if res3.ReposNotModified != 1 || len(res3.Projects) != 0 {
		t.Fatalf("expected 304 skip on unchanged ETag, got %+v", res3)
	}
}
