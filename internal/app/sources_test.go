package app

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/pya-h/JobMate/internal/sources/packs"
	"github.com/pya-h/JobMate/internal/sources/registry"
)

func TestDiscoverSnowballDedupAndRegistryPacks(t *testing.T) {
	tmp := t.TempDir()
	svc := NewService(Options{WorkspacesRoot: tmp, Getenv: func(string) string { return "" }})
	if _, err := svc.InitWorkspace(context.Background(), "disc-user"); err != nil {
		t.Fatalf("InitWorkspace: %v", err)
	}

	var calls int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/feed1":
			calls++
			if r.Header.Get("If-None-Match") == `"etag1"` {
				w.WriteHeader(http.StatusNotModified)
				return
			}
			w.Header().Set("ETag", `"etag1"`)
			_, _ = w.Write([]byte(`{"jobs":[
				{"id":1,"title":"Senior Go Engineer","company_name":"Acme","url":"https://boards.greenhouse.io/acme/jobs/1","description":"Build distributed Go services with PostgreSQL and gRPC for global remote engineering teams."},
				{"id":2,"title":"Senior Go Engineer (Remote)","company_name":"Acme Inc.","url":"https://remotive.com/job/2","description":"Build distributed Go services with PostgreSQL and gRPC for global remote engineering teams."}
			]}`))
		case "/pack.json":
			payload := []byte(`{"ats_slugs":{"greenhouse":["acme-pack"]},"ai_tell_patterns":["synergy"]}`)
			sum, _ := packs.ComputeChecksum("sha256", payload)
			env, _ := json.Marshal(packs.PackEnvelope{
				PackID:    "test-pack",
				Version:   "1.0.0",
				Kind:      "catalog",
				Algorithm: "sha256",
				Checksum:  sum,
				Payload:   payload,
			})
			_, _ = w.Write(env)
		}
	}))
	defer srv.Close()

	added, err := svc.AddSource(context.Background(), "disc-user", srv.URL+"/feed1", SourceAddOptions{
		Name:    "Mock Remotive",
		Adapter: "remotive",
	})
	if err != nil {
		t.Fatalf("AddSource: %v", err)
	}

	now := time.Date(2026, 5, 1, 10, 0, 0, 0, time.UTC)
	res1, err := svc.DiscoverJobs(context.Background(), "disc-user", DiscoverOptions{
		SourceIDs: []string{added.ID},
		NoRefresh: true,
		Now:       func() time.Time { return now },
	})
	if err != nil {
		t.Fatalf("DiscoverJobs 1: %v", err)
	}
	if res1.RawJobsFetched != 2 || res1.UniqueJobsSaved != 1 || res1.DuplicatesMerged != 1 {
		t.Fatalf("expected 2 fetched -> 1 unique + 1 dup, got %#v", res1)
	}
	if res1.SnowballAdded != 1 {
		t.Fatalf("expected 1 snowball ATS board discovered, got %d", res1.SnowballAdded)
	}
	if res1.AICalls != 0 {
		t.Fatalf("expected 0 AI calls, got %d", res1.AICalls)
	}

	// Second run with same source ID sends ETag and receives 304 Not Modified.
	res2, err := svc.DiscoverJobs(context.Background(), "disc-user", DiscoverOptions{
		SourceIDs: []string{added.ID},
		NoRefresh: true,
		Now:       func() time.Time { return now.Add(time.Hour) },
	})
	if err != nil {
		t.Fatalf("DiscoverJobs 2: %v", err)
	}
	if res2.NotModifiedCount != 1 || calls != 2 {
		t.Fatalf("expected 304 delta poll, got %#v (calls=%d)", res2, calls)
	}

	// Registry pack accept + corrupt pack reject.
	pr, err := svc.PullRegistryPacks(context.Background(), "disc-user", PullPacksOptions{
		URL: srv.URL + "/pack.json",
		Now: func() time.Time { return now },
	})
	if err != nil {
		t.Fatalf("PullRegistryPacks: %v", err)
	}
	if pr.SourcesAdded != 1 || pr.AITellsLoaded != 1 {
		t.Fatalf("unexpected pack result: %#v", pr)
	}
	badFile := filepath.Join(tmp, "bad-pack.json")
	_ = os.WriteFile(badFile, []byte(`{"pack_id":"bad","version":"1","algorithm":"sha256","checksum":"00","payload":{}}`), 0o600)
	if _, err := svc.PullRegistryPacks(context.Background(), "disc-user", PullPacksOptions{FilePath: badFile}); err == nil {
		t.Fatal("expected tampered pack to be rejected")
	}

	// Ensure seed sources have expected origin constant.
	if registry.DefaultSeedSources()[0].Origin != registry.OriginSeed {
		t.Fatal("unexpected seed origin")
	}

	// Offline jobs.json merges incrementally across separate discover runs.
	srv2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"jobs":[{"id":99,"title":"Rust Systems Engineer","company_name":"Gamma","url":"https://jobs.lever.co/gamma/99","description":"Build low-latency Rust networking infrastructure remotely."}]}`))
	}))
	defer srv2.Close()
	added2, err := svc.AddSource(context.Background(), "disc-user", srv2.URL+"/feed2", SourceAddOptions{
		Name:    "Mock Feed 2",
		Adapter: "remotive",
	})
	if err != nil {
		t.Fatalf("AddSource 2: %v", err)
	}
	if _, err := svc.DiscoverJobs(context.Background(), "disc-user", DiscoverOptions{
		SourceIDs: []string{added2.ID},
		NoRefresh: true,
		Now:       func() time.Time { return now.Add(2 * time.Hour) },
	}); err != nil {
		t.Fatalf("DiscoverJobs 3: %v", err)
	}
	rawJobs, err := os.ReadFile(filepath.Join(tmp, "disc-user", "state", "jobs.json"))
	if err != nil {
		t.Fatalf("read merged jobs.json: %v", err)
	}
	var merged []map[string]any
	if err := json.Unmarshal(rawJobs, &merged); err != nil {
		t.Fatalf("decode merged jobs.json: %v", err)
	}
	if len(merged) != 2 {
		t.Fatalf("expected incremental offline merge to retain 2 jobs, got %d", len(merged))
	}
}
