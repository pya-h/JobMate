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

	"github.com/pya-h/JobMate/internal/netguard"
	"github.com/pya-h/JobMate/internal/sources/packs"
	"github.com/pya-h/JobMate/internal/sources/registry"
	"github.com/pya-h/JobMate/internal/workspace"
)

func testHTTPClient() *http.Client {
	return netguard.NewHTTPClient(10*time.Second, netguard.Options{
		AllowLoopback: true,
		AllowPrivate:  true,
	})
}

func testRegistryClient() *registry.Client {
	return registry.NewClient(registry.ClientOptions{
		HTTPClient:  testHTTPClient(),
		MinInterval: 0,
		JitterMax:   0,
	})
}

func TestDiscoverSnowballDedupAndRegistryPacks(t *testing.T) {
	tmp := t.TempDir()
	svc := NewService(Options{WorkspacesRoot: tmp, Getenv: func(string) string { return "" }, DisableAIProviders: true, DisableWebSearch: true})
	defer svc.Close()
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
	httpc := testRegistryClient()
	res1, err := svc.DiscoverJobs(context.Background(), "disc-user", DiscoverOptions{
		SourceIDs:  []string{added.ID},
		NoRefresh:  true,
		HTTPClient: httpc,
		Now:        func() time.Time { return now },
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
		SourceIDs:  []string{added.ID},
		NoRefresh:  true,
		HTTPClient: httpc,
		Now:        func() time.Time { return now.Add(time.Hour) },
	})
	if err != nil {
		t.Fatalf("DiscoverJobs 2: %v", err)
	}
	if res2.NotModifiedCount != 1 || calls != 2 {
		t.Fatalf("expected 304 delta poll, got %#v (calls=%d)", res2, calls)
	}

	// Registry pack accept + corrupt pack reject.
	pr, err := svc.PullRegistryPacks(context.Background(), "disc-user", PullPacksOptions{
		URL:        srv.URL + "/pack.json",
		HTTPClient: testHTTPClient(),
		Now:        func() time.Time { return now },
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
		SourceIDs:  []string{added2.ID},
		NoRefresh:  true,
		HTTPClient: httpc,
		Now:        func() time.Time { return now.Add(2 * time.Hour) },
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

func TestConfigCustomSourcesAndFullPackExtensions(t *testing.T) {
	tmp := t.TempDir()
	svc := NewService(Options{WorkspacesRoot: tmp, Getenv: func(string) string { return "" }, DisableAIProviders: true, DisableWebSearch: true})
	defer svc.Close()
	ws, err := workspace.Resolve(tmp, "cfg-src")
	if err != nil {
		t.Fatalf("workspace.Resolve: %v", err)
	}
	if _, err := svc.InitWorkspace(context.Background(), "cfg-src"); err != nil {
		t.Fatalf("InitWorkspace: %v", err)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/atom.xml":
			_, _ = w.Write([]byte(`<?xml version="1.0" encoding="utf-8"?><feed xmlns="http://www.w3.org/2005/Atom"><entry><id>a1</id><title>CustomCo: Go Dev</title><link href="https://custom.example.test/jobs/1"/><summary>Remote Go API work.</summary></entry></feed>`))
		case "/ext-pack.json":
			payload := []byte(`{"skill_lexicon":["ZigLang"],"staffing_agencies":["FakeStaff"],"eor_providers":["DeelTest"],"disqualifiers":["no remote"],"ai_tell_patterns":["unparalleled"]}`)
			sum, _ := packs.ComputeChecksum("sha256", payload)
			env, _ := json.Marshal(packs.PackEnvelope{
				PackID:    "ext-pack",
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

	cfgTOML := "\n[[sources.custom]]\nname = \"Custom Atom\"\nadapter = \"rss_atom\"\nurl = \"" + srv.URL + "/atom.xml\"\n"
	origCfg, err := os.ReadFile(ws.ConfigFile)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(ws.ConfigFile, append(origCfg, []byte(cfgTOML)...), 0o600); err != nil {
		t.Fatal(err)
	}

	listed, err := svc.ListSources(context.Background(), "cfg-src", "")
	if err != nil {
		t.Fatalf("ListSources: %v", err)
	}
	customID := ""
	for _, sr := range listed {
		if len(sr.ID) > len("config:rss_atom:") && sr.ID[:len("config:rss_atom:")] == "config:rss_atom:" {
			customID = sr.ID
			break
		}
	}
	if customID == "" {
		t.Fatalf("expected config:rss_atom:* source in ListSources, got %+v", listed)
	}

	res, err := svc.DiscoverJobs(context.Background(), "cfg-src", DiscoverOptions{
		SourceIDs:  []string{customID},
		NoRefresh:  true,
		HTTPClient: testRegistryClient(),
	})
	if err != nil {
		t.Fatalf("DiscoverJobs custom rss_atom: %v", err)
	}
	if res.RawJobsFetched != 1 || res.UniqueJobsSaved != 1 {
		t.Fatalf("expected 1 custom rss_atom job discovered, got %+v", res)
	}

	if _, err := svc.PullRegistryPacks(context.Background(), "cfg-src", PullPacksOptions{URL: srv.URL + "/ext-pack.json", HTTPClient: testHTTPClient()}); err != nil {
		t.Fatalf("PullRegistryPacks ext-pack: %v", err)
	}
	ext := loadLocalPackExtensions(ws)
	if len(ext.EORProviders) != 1 || ext.EORProviders[0] != "DeelTest" {
		t.Fatalf("expected EORProviders=[DeelTest], got %+v", ext.EORProviders)
	}
	if len(ext.Disqualifiers) != 1 || ext.Disqualifiers[0] != "no remote" {
		t.Fatalf("expected Disqualifiers=[no remote], got %+v", ext.Disqualifiers)
	}
	if len(ext.AITells) != 1 || ext.AITells[0] != "unparalleled" {
		t.Fatalf("expected AITells=[unparalleled], got %+v", ext.AITells)
	}
}
