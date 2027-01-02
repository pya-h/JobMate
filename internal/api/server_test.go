package api

import (
	"archive/zip"
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pya-h/JobMate/internal/app"
	"github.com/pya-h/JobMate/internal/compute"
	"github.com/pya-h/JobMate/internal/domain"
	"github.com/pya-h/JobMate/internal/store"
	"github.com/pya-h/JobMate/internal/testkit"
	"github.com/pya-h/JobMate/ui"
)

func TestMain(m *testing.M) {
	testkit.VerifyNoLeaks(m)
}

func loopbackRequest(method, target string, body io.Reader) *http.Request {
	req := httptest.NewRequest(method, target, body)
	req.Host = "127.0.0.1:7420"
	return req
}

func newTestService(t *testing.T, root string) *app.Service {
	t.Helper()
	svc := app.NewService(app.Options{
		WorkspacesRoot: root,
		Getenv: func(k string) string {
			return ""
		},
		// Keep the suite hermetic: never reach out to a real AI provider.
		DisableAIProviders: true,
		Seams: app.ComputeSeams{
			HTMLCleaner:    compute.NewHTMLCleaner(),
			LexiconMatcher: compute.DefaultLexiconBundle(),
			Deduplicator:   compute.NewDeduplicator(),
			Ranker:         compute.NewRanker(compute.NewSkillDAG()),
			KBChunkParser:  compute.NewKBChunkParser(),
		},
	})
	svc.SetCommandCatalog(app.CommandCatalog{
		Version: "test-1.0",
		Commands: []app.CommandSpec{
			{Path: "jobmate status", Use: "status", Short: "Show status", Available: true},
		},
	})
	return svc
}

func doJSONRequest(t *testing.T, srv *Server, method, path string, body any, wantCode int) *httptest.ResponseRecorder {
	t.Helper()
	var r io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("marshal body: %v", err)
		}
		r = bytes.NewReader(b)
	}
	req := loopbackRequest(method, path, r)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != wantCode {
		t.Fatalf("%s %s: got %d want %d: %s", method, path, rec.Code, wantCode, rec.Body.String())
	}
	return rec
}

func TestValidateServerConfigAndAuthCSRF(t *testing.T) {
	for _, host := range []string{"0.0.0.0", "192.168.1.5", "::"} {
		if err := ValidateServerConfig(ServerConfig{Host: host, Port: 7420}); err == nil {
			t.Fatalf("expected error for unauthenticated non-loopback host %s", host)
		}
	}
	for _, host := range []string{"127.0.0.1", "localhost", "::1"} {
		if err := ValidateServerConfig(ServerConfig{Host: host, Port: 7420}); err != nil {
			t.Fatalf("unexpected error for loopback host %s: %v", host, err)
		}
	}

	svc := newTestService(t, t.TempDir())
	srv, err := NewServer(svc, ServerConfig{Host: "0.0.0.0", Port: 7420, AuthToken: "super-secret"}, ui.Assets)
	if err != nil {
		t.Fatalf("NewServer with token failed: %v", err)
	}
	defer srv.Close()

	// Health stays open and reveals auth_required=true without exposing token.
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/health", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"auth_required": true`) {
		t.Fatalf("unexpected health response: %d %s", rec.Code, rec.Body.String())
	}

	// Missing Bearer token -> 401.
	rec = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/status", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d", rec.Code)
	}

	// Wrong Bearer token -> 401.
	req := httptest.NewRequest(http.MethodGet, "/api/v1/status", nil)
	req.Header.Set("Authorization", "Bearer wrong")
	rec = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for wrong token, got %d", rec.Code)
	}

	// Cross-origin mutating request -> 403.
	req = httptest.NewRequest(http.MethodPost, "/api/v1/init", nil)
	req.Host = "127.0.0.1:7420"
	req.Header.Set("Authorization", "Bearer super-secret")
	req.Header.Set("Origin", "https://evil.example")
	rec = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for cross-origin POST, got %d", rec.Code)
	}

	// Sec-Fetch-Site: cross-site -> 403.
	req = httptest.NewRequest(http.MethodPost, "/api/v1/init", nil)
	req.Header.Set("Authorization", "Bearer super-secret")
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	rec = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for cross-site fetch, got %d", rec.Code)
	}

	// Valid Bearer token + same-origin POST -> 200.
	req = httptest.NewRequest(http.MethodPost, "/api/v1/init", nil)
	req.Host = "127.0.0.1:7420"
	req.Header.Set("Authorization", "Bearer super-secret")
	req.Header.Set("Origin", "http://127.0.0.1:7420")
	rec = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 for valid POST, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestEndpointsKBPortfolioJobsAndDeliverables(t *testing.T) {
	root := t.TempDir()
	svc := newTestService(t, root)
	srv, err := NewServer(svc, ServerConfig{Host: DefaultHost, Port: DefaultPort}, ui.Assets)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	defer srv.Close()

	doJSON := func(method, path string, body any, wantCode int) *httptest.ResponseRecorder {
		t.Helper()
		return doJSONRequest(t, srv, method, path, body, wantCode)
	}

	// Embedded UI serves HTML, CSS, JS.
	for _, p := range []string{"/", "/styles.css", "/app.js"} {
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, p, nil))
		if rec.Code != http.StatusOK || rec.Body.Len() == 0 {
			t.Fatalf("GET %s failed: %d", p, rec.Code)
		}
	}

	// Init workspace & KB.
	doJSON(http.MethodPost, "/api/v1/init?user=alice", nil, http.StatusOK)
	doJSON(http.MethodPost, "/api/v1/kb/init?user=alice", nil, http.StatusOK)
	cat := doJSON(http.MethodGet, "/api/v1/catalog", nil, http.StatusOK)
	if !strings.Contains(cat.Body.String(), "jobmate status") {
		t.Fatalf("catalog missing command: %s", cat.Body.String())
	}

	// Stage file via multipart, list, remove, re-stage, commit.
	uploadMultipart := func(endpoint, field, filename string, data []byte, wantCode int) {
		t.Helper()
		var buf bytes.Buffer
		mw := multipart.NewWriter(&buf)
		fw, cErr := mw.CreateFormFile(field, filename)
		if cErr != nil {
			t.Fatalf("create form file: %v", cErr)
		}
		if _, wErr := fw.Write(data); wErr != nil {
			t.Fatalf("write form file: %v", wErr)
		}
		mw.Close()
		req := loopbackRequest(http.MethodPost, endpoint, &buf)
		req.Header.Set("Content-Type", mw.FormDataContentType())
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != wantCode {
			t.Fatalf("multipart %s: got %d want %d: %s", endpoint, rec.Code, wantCode, rec.Body.String())
		}
	}

	uploadMultipart("/api/v1/kb/staged?user=alice", "file", "notes.md", []byte("## Identity\n- Name: Alice\n"), http.StatusCreated)
	staged := doJSON(http.MethodGet, "/api/v1/kb/staged?user=alice", nil, http.StatusOK)
	if !strings.Contains(staged.Body.String(), "notes.md") {
		t.Fatalf("staged list missing notes.md: %s", staged.Body.String())
	}
	doJSON(http.MethodDelete, "/api/v1/kb/staged/notes.md?user=alice", nil, http.StatusOK)
	uploadMultipart("/api/v1/kb/staged?user=alice", "file", "profile.md", []byte("## Identity\n- Name: Alice Doe\n## Skills\n- Go | Languages | production | 5\n"), http.StatusCreated)
	doJSON(http.MethodPost, "/api/v1/kb/staged/commit?user=alice", nil, http.StatusOK)
	doJSON(http.MethodGet, "/api/v1/kb/lint?user=alice", nil, http.StatusOK)

	// Reject malicious zip-slip archive.
	var badZip bytes.Buffer
	zw := zip.NewWriter(&badZip)
	f, _ := zw.Create("../../evil.md")
	f.Write([]byte("pwned"))
	zw.Close()
	uploadMultipart("/api/v1/kb/upload-zip?user=alice", "file", "bad.zip", badZip.Bytes(), http.StatusBadRequest)

	// Accept valid zip archive.
	var goodZip bytes.Buffer
	zw2 := zip.NewWriter(&goodZip)
	f2, _ := zw2.Create("extra.md")
	f2.Write([]byte("## Preferences\n- Work mode: remote\n"))
	zw2.Close()
	uploadMultipart("/api/v1/kb/upload-zip?user=alice", "file", "good.zip", goodZip.Bytes(), http.StatusOK)

	// Add fact & CRUD projects/problems.
	doJSON(http.MethodPost, "/api/v1/facts?user=alice", map[string]any{
		"text":      "I prefer fully remote backend Go roles.",
		"confirmed": true,
	}, http.StatusOK)
	projRec := doJSON(http.MethodPost, "/api/v1/projects?user=alice", map[string]any{
		"title":   "QueueMesh",
		"summary": "Distributed Go queue",
		"stack":   []string{"Go", "PostgreSQL"},
	}, http.StatusCreated)
	var proj domain.ProudProject
	json.Unmarshal(projRec.Body.Bytes(), &proj)
	doJSON(http.MethodGet, "/api/v1/projects?user=alice", nil, http.StatusOK)
	doJSON(http.MethodPatch, "/api/v1/projects/"+proj.ID+"?user=alice", map[string]any{"summary": "Updated summary"}, http.StatusOK)
	doJSON(http.MethodDelete, "/api/v1/projects/"+proj.ID+"?user=alice", nil, http.StatusOK)

	probRec := doJSON(http.MethodPost, "/api/v1/problems?user=alice", map[string]any{
		"title":                  "Deadlock Fix",
		"root_cause":             "Re-entrant mutex lock",
		"solution_and_tradeoffs": "Added locked helper variant",
	}, http.StatusCreated)
	var prob domain.SolvedProblem
	json.Unmarshal(probRec.Body.Bytes(), &prob)
	doJSON(http.MethodGet, "/api/v1/problems?user=alice", nil, http.StatusOK)
	doJSON(http.MethodPatch, "/api/v1/problems/"+prob.ID+"?user=alice", map[string]any{"impact": "Zero hangs"}, http.StatusOK)
	doJSON(http.MethodDelete, "/api/v1/problems/"+prob.ID+"?user=alice", nil, http.StatusOK)

	// Reject full_auto on server by default.
	doJSON(http.MethodPost, "/api/v1/run?user=alice", map[string]any{"apply_mode": "full_auto"}, http.StatusForbidden)

	// DB export without DB configured returns 400 JSON (not silent 200).
	doJSON(http.MethodGet, "/api/v1/db/export?user=alice&format=tar.zst", nil, http.StatusBadRequest)
	doJSON(http.MethodGet, "/api/v1/db/export?user=alice&format=xml", nil, http.StatusBadRequest)

	// Seed a pending bundle to test preview, path traversal rejection, answers edit feedback, prep & lifecycle.
	bundleDir := filepath.Join(root, "alice", "output", "pending", "acme-go")
	os.MkdirAll(bundleDir, 0o700)
	os.WriteFile(filepath.Join(bundleDir, "resume.html"), []byte("<html><body><h1>Alice</h1></body></html>"), 0o600)
	os.WriteFile(filepath.Join(bundleDir, "application-answers.md"), []byte("I spearheaded leveraging synergistic APIs for scale."), 0o600)
	os.WriteFile(filepath.Join(bundleDir, "notes.md"), []byte("# Notes\n"), 0o600)
	os.WriteFile(filepath.Join(bundleDir, "handoff.json"), []byte(`{"job_id":"j1","company":"Acme","title":"Go Engineer","ats_score":91,"qa_passed":true}`), 0o600)

	appsRec := doJSON(http.MethodGet, "/api/v1/applications?user=alice&bucket=pending", nil, http.StatusOK)
	if !strings.Contains(appsRec.Body.String(), "acme-go") || !strings.Contains(appsRec.Body.String(), `"role": "Go Engineer"`) {
		t.Fatalf("missing bundle acme-go or title->role mapping: %s", appsRec.Body.String())
	}
	// Unknown API route returns JSON 404 (not plain text).
	nf := doJSON(http.MethodGet, "/api/v1/does-not-exist", nil, http.StatusNotFound)
	if !strings.Contains(nf.Header().Get("Content-Type"), "application/json") {
		t.Fatalf("expected JSON 404 content type, got %q", nf.Header().Get("Content-Type"))
	}
	doJSON(http.MethodGet, "/api/v1/applications/acme-go?user=alice", nil, http.StatusOK)
	doJSON(http.MethodGet, "/api/v1/applications/acme-go/files/resume.html?user=alice", nil, http.StatusOK)
	doJSON(http.MethodGet, "/api/v1/applications/acme-go/files/../../config/config.toml?user=alice", nil, http.StatusBadRequest)
	doJSON(http.MethodGet, "/api/v1/applications/acme-go/files/%2e%2e/%2e%2e/config/config.toml?user=alice", nil, http.StatusBadRequest)

	ansRec := doJSON(http.MethodPost, "/api/v1/applications/acme-go/answers?user=alice", map[string]any{
		"text": "I built reliable Go APIs that handle high traffic.",
	}, http.StatusOK)
	if !strings.Contains(ansRec.Body.String(), `"saved": true`) {
		t.Fatalf("answers save failed: %s", ansRec.Body.String())
	}

	doJSON(http.MethodPost, "/api/v1/applications/acme-go/prep?user=alice", nil, http.StatusOK)
	doJSON(http.MethodGet, "/api/v1/applications/acme-go/files/prep-app/index.html?user=alice", nil, http.StatusOK)
	doJSON(http.MethodPost, "/api/v1/applications/acme-go/mark?user=alice", map[string]any{"state": "applied"}, http.StatusOK)
	appliedRec := doJSON(http.MethodGet, "/api/v1/applications?user=alice&bucket=applied", nil, http.StatusOK)
	if !strings.Contains(appliedRec.Body.String(), "acme-go") {
		t.Fatalf("expected acme-go moved to applied: %s", appliedRec.Body.String())
	}

	// Seed a discovered job and test list + why + digest.
	stateDir := filepath.Join(root, "alice", "state")
	jobBytes, _ := json.Marshal([]domain.NormalizedJob{{
		CanonicalID:    "j-101",
		Title:          "Senior Go Engineer",
		Company:        "Acme Corp",
		ApplyURL:       "https://example.com/jobs/101",
		RawDescription: "Remote worldwide Go PostgreSQL backend role.",
		FirstSeenAt:    time.Now().UTC(),
		LastSeenAt:     time.Now().UTC(),
	}})
	os.WriteFile(filepath.Join(stateDir, "jobs.json"), jobBytes, 0o600)
	doJSON(http.MethodPost, "/api/v1/evaluate?user=alice", map[string]any{}, http.StatusOK)
	jobsRec := doJSON(http.MethodGet, "/api/v1/jobs?user=alice&q=acme", nil, http.StatusOK)
	if !strings.Contains(jobsRec.Body.String(), "j-101") {
		t.Fatalf("jobs list missing j-101: %s", jobsRec.Body.String())
	}
	doJSON(http.MethodGet, "/api/v1/jobs/why?user=alice&id=j-101", nil, http.StatusOK)
	doJSON(http.MethodGet, "/api/v1/digest?user=alice", nil, http.StatusOK)
	doJSON(http.MethodGet, "/api/v1/status?user=alice", nil, http.StatusOK)
	doJSON(http.MethodGet, "/api/v1/providers?user=alice", nil, http.StatusOK)
}

func TestWorkspaceSettingsAndKBIdentitySummaryEndpoints(t *testing.T) {
	root := t.TempDir()
	svc := newTestService(t, root)
	srv, err := NewServer(svc, ServerConfig{Host: DefaultHost, Port: DefaultPort}, ui.Assets)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	defer srv.Close()

	decodeSettings := func(rec *httptest.ResponseRecorder) app.WorkspaceSettingsView {
		t.Helper()
		var env struct {
			Settings app.WorkspaceSettingsView `json:"settings"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
			t.Fatalf("decode settings response: %v", err)
		}
		return env.Settings
	}

	doJSONRequest(t, srv, http.MethodPost, "/api/v1/init?user=alice", nil, http.StatusOK)
	settings := decodeSettings(doJSONRequest(t, srv, http.MethodGet, "/api/v1/workspace/settings?user=alice", nil, http.StatusOK))
	if settings.ApplyMode != string(domain.ApplyModePrepareOnly) ||
		settings.AIMode != string(domain.AIModeAuto) ||
		settings.MaxCandidatesPerRun != 15 ||
		settings.DailyApplyCap != 10 ||
		settings.MaxAIRequestsPerRun != 100 ||
		settings.ConfigFile == "" {
		t.Fatalf("unexpected default settings: %+v", settings)
	}

	settings = decodeSettings(doJSONRequest(t, srv, http.MethodPut, "/api/v1/workspace/settings?user=alice", map[string]any{
		"apply_mode":             "confirm_each",
		"ai_mode":                "pinned",
		"pinned_model":           "openrouter/model-x",
		"max_candidates_per_run": 5,
		"daily_apply_cap":        0,
		"respect_robots":         false,
	}, http.StatusOK))
	if settings.ApplyMode != string(domain.ApplyModeConfirmEach) ||
		settings.AIMode != string(domain.AIModePinned) ||
		settings.PinnedModel != "openrouter/model-x" ||
		settings.MaxCandidatesPerRun != 5 ||
		settings.DailyApplyCap != 0 ||
		settings.RespectRobots ||
		settings.CoverLetterPolicy != string(domain.CoverLetterWhenAskedOrUnknown) ||
		settings.MaxAIRequestsPerRun != 100 {
		t.Fatalf("unexpected updated settings: %+v", settings)
	}

	for _, body := range []map[string]any{
		{"max_candidates_per_run": 0},
		{"ai_mode": "pinned", "pinned_model": "   "},
	} {
		errRec := doJSONRequest(t, srv, http.MethodPut, "/api/v1/workspace/settings?user=alice", body, http.StatusBadRequest)
		var errBody struct {
			Error string `json:"error"`
			Code  string `json:"code"`
		}
		if err := json.Unmarshal(errRec.Body.Bytes(), &errBody); err != nil {
			t.Fatalf("decode error response: %v", err)
		}
		if errBody.Code != string(domain.ErrKindValidationFailed) || errBody.Error == "" {
			t.Fatalf("unexpected error body: %+v", errBody)
		}
	}

	settings = decodeSettings(doJSONRequest(t, srv, http.MethodGet, "/api/v1/workspace/settings?user=alice", nil, http.StatusOK))
	if settings.MaxCandidatesPerRun != 5 || settings.PinnedModel != "openrouter/model-x" || settings.AIMode != string(domain.AIModePinned) {
		t.Fatalf("failed patches mutated settings: %+v", settings)
	}

	profile := "## Identity\nFull Name: Alice Example\nEmail: alice@example.test\n\n## Skills\n- Go | production | 5 | 2026\n- Rust | project | 2 | 2025\n"
	if err := os.WriteFile(filepath.Join(root, "alice", "kb", "profile.md"), []byte(profile), 0o600); err != nil {
		t.Fatalf("write profile: %v", err)
	}
	summaryRec := doJSONRequest(t, srv, http.MethodGet, "/api/v1/kb/identity-summary?user=alice", nil, http.StatusOK)
	var summary app.KBIdentitySummary
	if err := json.Unmarshal(summaryRec.Body.Bytes(), &summary); err != nil {
		t.Fatalf("decode identity summary: %v", err)
	}
	if summary.Identity.FullName != "Alice Example" || summary.SkillsCount != 2 ||
		len(summary.TopSkills) != 2 || summary.CompiledAt.IsZero() {
		t.Fatalf("unexpected identity summary: %+v", summary)
	}

	// Verify new KB files, AI stats, and validation on research / form-inspect endpoints.
	filesRec := doJSONRequest(t, srv, http.MethodGet, "/api/v1/kb/files?user=alice", nil, http.StatusOK)
	if !strings.Contains(filesRec.Body.String(), "profile.md") {
		t.Fatalf("expected profile.md in /api/v1/kb/files: %s", filesRec.Body.String())
	}
	statsRec := doJSONRequest(t, srv, http.MethodGet, "/api/v1/ai/stats?user=alice", nil, http.StatusOK)
	if !strings.Contains(statsRec.Body.String(), `"ai_mode": "pinned"`) {
		t.Fatalf("expected pinned ai_mode in /api/v1/ai/stats: %s", statsRec.Body.String())
	}
	doJSONRequest(t, srv, http.MethodPost, "/api/v1/research?user=alice", map[string]any{"company": ""}, http.StatusBadRequest)
	doJSONRequest(t, srv, http.MethodPost, "/api/v1/form/inspect?user=alice", map[string]any{"url": ""}, http.StatusBadRequest)
}

func TestSSEEventFanOut(t *testing.T) {
	hub := NewEventHub()
	defer hub.Close()

	hub.Emit(app.Event{
		Kind:     app.EventProgress,
		Stage:    "discover",
		Message:  "replayed event",
		UserSlug: "default",
	})

	ts := httptest.NewServer(hub)
	defer ts.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, ts.URL+"?user=default&replay=1", nil)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET SSE: %v", err)
	}
	defer resp.Body.Close()

	scanner := bufio.NewScanner(resp.Body)
	gotReplay := false
	gotLive := false
	var once sync.Once
	for scanner.Scan() {
		line := scanner.Text()
		if strings.Contains(line, "replayed event") {
			gotReplay = true
			once.Do(func() {
				hub.Emit(app.Event{
					Kind:     app.EventProgress,
					Stage:    "run",
					Message:  "live event",
					UserSlug: "default",
				})
			})
		}
		if strings.Contains(line, "live event") {
			gotLive = true
			break
		}
	}
	if !gotReplay || !gotLive {
		t.Fatalf("SSE fan-out failed: replay=%v live=%v", gotReplay, gotLive)
	}
}

func TestSSEServerUserIsolation(t *testing.T) {
	svc := newTestService(t, t.TempDir())
	srv, err := NewServer(svc, ServerConfig{Host: DefaultHost, Port: DefaultPort, DefaultUserSlug: "alice"}, ui.Assets)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	defer srv.Close()

	srv.Hub().Emit(app.Event{Kind: app.EventProgress, Stage: "s", Message: "bob-secret", UserSlug: "bob"})
	srv.Hub().Emit(app.Event{Kind: app.EventWarning, Stage: "lock", Message: "unscoped-secret", UserSlug: ""})
	srv.Hub().Emit(app.Event{Kind: app.EventProgress, Stage: "s", Message: "alice-visible", UserSlug: "alice"})

	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, ts.URL+"/api/v1/events?replay=1", nil)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	req.Header.Set("X-JobMate-User", "alice")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET SSE: %v", err)
	}
	defer resp.Body.Close()

	scanner := bufio.NewScanner(resp.Body)
	for scanner.Scan() {
		line := scanner.Text()
		if strings.Contains(line, "bob-secret") || strings.Contains(line, "unscoped-secret") {
			t.Fatalf("cross-user SSE leak: received disallowed event for alice: %q", line)
		}
		if strings.Contains(line, "alice-visible") {
			return
		}
	}
	t.Fatal("did not receive alice-visible event")
}

func TestPostgresDBExportImportStreamingAndLockSafety(t *testing.T) {
	dsn := os.Getenv("JOBMATE_TEST_PG_URL")
	if dsn == "" {
		t.Skip("JOBMATE_TEST_PG_URL not set")
	}
	ctx := context.Background()
	pg, err := store.OpenPostgres(ctx, dsn, 4)
	if err != nil {
		t.Fatalf("open postgres: %v", err)
	}
	defer pg.Close()
	if _, err := pg.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}

	root := t.TempDir()
	svc := app.NewService(app.Options{
		WorkspacesRoot: root,
		Store:          pg,
		Getenv:         func(string) string { return "" },
		Seams: app.ComputeSeams{
			HTMLCleaner:    compute.NewHTMLCleaner(),
			LexiconMatcher: compute.DefaultLexiconBundle(),
			Deduplicator:   compute.NewDeduplicator(),
			Ranker:         compute.NewRanker(compute.NewSkillDAG()),
			KBChunkParser:  compute.NewKBChunkParser(),
		},
	})
	srv, err := NewServer(svc, ServerConfig{Host: DefaultHost, Port: DefaultPort}, ui.Assets)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	defer srv.Close()

	// Seed user + project.
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, loopbackRequest(http.MethodPost, "/api/v1/init?user=pg-api-test", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("init failed: %d %s", rec.Code, rec.Body.String())
	}
	addReq := loopbackRequest(http.MethodPost, "/api/v1/projects?user=pg-api-test", bytes.NewBufferString(`{"title":"BackupProj","summary":"Stream roundtrip"}`))
	addReq.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, addReq)
	if rec.Code != http.StatusCreated {
		t.Fatalf("add project failed: %d %s", rec.Code, rec.Body.String())
	}

	// Verify tar.zst export -> import streaming round-trip.
	expRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(expRec, loopbackRequest(http.MethodGet, "/api/v1/db/export?user=pg-api-test&format=tar.zst", nil))
	if expRec.Code != http.StatusOK || expRec.Body.Len() == 0 {
		t.Fatalf("export tar.zst failed: %d %s", expRec.Code, expRec.Body.String())
	}
	impReq := loopbackRequest(http.MethodPost, "/api/v1/db/import?user=pg-api-test&format=tar.zst&mode=merge", bytes.NewReader(expRec.Body.Bytes()))
	impRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(impRec, impReq)
	if impRec.Code != http.StatusOK {
		t.Fatalf("import tar.zst failed: %d %s", impRec.Code, impRec.Body.String())
	}

	// Verify workspace_locks excludes overlapping holder while server & CLI coexist.
	user, err := pg.EnsureUser(ctx, "pg-api-test")
	if err != nil {
		t.Fatalf("ensure user: %v", err)
	}
	_, acquired1, err := pg.AcquireLock(ctx, user.ID, "pipeline", "server-1", 10*time.Second)
	if err != nil || !acquired1 {
		t.Fatalf("expected server lock acquired: %v %v", acquired1, err)
	}
	_, acquired2, err := pg.AcquireLock(ctx, user.ID, "pipeline", "cli-2", 10*time.Second)
	if err != nil || acquired2 {
		t.Fatalf("expected concurrent CLI lock rejected while server holds it: %v %v", acquired2, err)
	}
	if err := pg.ReleaseLock(ctx, user.ID, "pipeline", "server-1"); err != nil {
		t.Fatalf("release server lock: %v", err)
	}
	_, acquired3, err := pg.AcquireLock(ctx, user.ID, "pipeline", "cli-2", 10*time.Second)
	if err != nil || !acquired3 {
		t.Fatalf("expected CLI lock acquired after release: %v %v", acquired3, err)
	}
	_ = pg.ReleaseLock(ctx, user.ID, "pipeline", "cli-2")
}

func TestSecurityHostCSPPayloadAndUnknownFields(t *testing.T) {
	root := t.TempDir()
	svc := newTestService(t, root)
	srv, err := NewServer(svc, ServerConfig{Host: DefaultHost, Port: DefaultPort, DefaultUserSlug: "sec"}, ui.Assets)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	defer srv.Close()

	// DNS-rebinding Host header must be rejected on unauthenticated loopback binds.
	rebindReq := httptest.NewRequest(http.MethodGet, "/api/v1/status", nil)
	rebindReq.Host = "attacker.example:7420"
	rebindRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rebindRec, rebindReq)
	if rebindRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for non-loopback Host header, got %d %s", rebindRec.Code, rebindRec.Body.String())
	}

	// Unknown JSON fields and oversized JSON payloads must be rejected strictly.
	unknownReq := loopbackRequest(http.MethodPost, "/api/v1/facts?user=sec", bytes.NewBufferString(`{"text":"hi","bogus":1}`))
	unknownReq.Header.Set("Content-Type", "application/json")
	unknownRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(unknownRec, unknownReq)
	if unknownRec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for unknown JSON field, got %d %s", unknownRec.Code, unknownRec.Body.String())
	}

	huge := `{"text":"` + strings.Repeat("a", maxJSONRequestSize+1024) + `"}`
	hugeReq := loopbackRequest(http.MethodPost, "/api/v1/facts?user=sec", strings.NewReader(huge))
	hugeReq.Header.Set("Content-Type", "application/json")
	hugeRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(hugeRec, hugeReq)
	if hugeRec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("expected 413 for oversized JSON body, got %d %s", hugeRec.Code, hugeRec.Body.String())
	}

	// Deliverable HTML previews must carry strict sandbox CSP; prep-app allows scripts without allow-same-origin.
	bundleDir := filepath.Join(root, "sec", "output", "pending", "demo-bundle")
	if err := os.MkdirAll(filepath.Join(bundleDir, "prep-app"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bundleDir, "resume.html"), []byte("<html><body>Resume</body></html>"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bundleDir, "prep-app", "index.html"), []byte("<html><body>Prep</body></html>"), 0o600); err != nil {
		t.Fatal(err)
	}

	resRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(resRec, loopbackRequest(http.MethodGet, "/api/v1/applications/demo-bundle/files/resume.html?user=sec", nil))
	if resRec.Code != http.StatusOK {
		t.Fatalf("resume.html preview failed: %d", resRec.Code)
	}
	resCSP := resRec.Header().Get("Content-Security-Policy")
	if !strings.Contains(resCSP, "sandbox;") || strings.Contains(resCSP, "allow-scripts") || strings.Contains(resCSP, "allow-same-origin") {
		t.Fatalf("unexpected resume.html CSP: %q", resCSP)
	}

	prepRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(prepRec, loopbackRequest(http.MethodGet, "/api/v1/applications/demo-bundle/files/prep-app/index.html?user=sec", nil))
	if prepRec.Code != http.StatusOK {
		t.Fatalf("prep-app preview failed: %d", prepRec.Code)
	}
	prepCSP := prepRec.Header().Get("Content-Security-Policy")
	if !strings.Contains(prepCSP, "sandbox allow-scripts;") || strings.Contains(prepCSP, "allow-same-origin") {
		t.Fatalf("unexpected prep-app CSP: %q", prepCSP)
	}

	// HTTP pull-packs must reject file paths escaping state/packs/.
	packReq := loopbackRequest(http.MethodPost, "/api/v1/sources/pull-packs?user=sec", bytes.NewBufferString(`{"file_path":"../../../etc/passwd"}`))
	packReq.Header.Set("Content-Type", "application/json")
	packRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(packRec, packReq)
	if packRec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for escaping pack file_path, got %d %s", packRec.Code, packRec.Body.String())
	}
}

func TestWorkspacesOperationsCancelAgentStopAndAsyncCollect(t *testing.T) {
	root := t.TempDir()
	svc := newTestService(t, root)
	srv, err := NewServer(svc, ServerConfig{Host: DefaultHost, Port: DefaultPort, DefaultUserSlug: "default"}, ui.Assets)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	defer srv.Close()

	// Initialize named independent workspace via JSON body.
	initReq := loopbackRequest(http.MethodPost, "/api/v1/init", bytes.NewBufferString(`{"name":"work-profile"}`))
	initReq.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, initReq)
	if rec.Code != http.StatusOK {
		t.Fatalf("named init failed: %d %s", rec.Code, rec.Body.String())
	}

	// List workspaces returns work-profile.
	rec = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, loopbackRequest(http.MethodGet, "/api/v1/workspaces", nil))
	var wsResp struct {
		Workspaces []app.WorkspaceSummary `json:"workspaces"`
	}
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &wsResp) != nil || len(wsResp.Workspaces) != 1 || wsResp.Workspaces[0].Slug != "work-profile" {
		t.Fatalf("unexpected workspaces response: %d %s", rec.Code, rec.Body.String())
	}

	// Async KB collect returns 202 with op_id.
	colReq := loopbackRequest(http.MethodPost, "/api/v1/kb/collect?user=work-profile", bytes.NewBufferString(`{"async":true}`))
	colReq.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, colReq)
	var colResp map[string]any
	if rec.Code != http.StatusAccepted || json.Unmarshal(rec.Body.Bytes(), &colResp) != nil || colResp["op_id"] == "" || colResp["op_id"] == nil {
		t.Fatalf("expected 202 with op_id from async collect, got %d %s", rec.Code, rec.Body.String())
	}

	// List operations + cancel endpoint + agent stop endpoint respond cleanly.
	rec = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, loopbackRequest(http.MethodGet, "/api/v1/operations?user=work-profile", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"operations"`) {
		t.Fatalf("unexpected operations response: %d %s", rec.Code, rec.Body.String())
	}

	cancelReq := loopbackRequest(http.MethodPost, "/api/v1/operations/cancel?user=work-profile", bytes.NewBufferString(`{"all":true}`))
	cancelReq.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, cancelReq)
	if rec.Code != http.StatusOK {
		t.Fatalf("cancel operations failed: %d %s", rec.Code, rec.Body.String())
	}

	stopReq := loopbackRequest(http.MethodPost, "/api/v1/agent/stop?user=work-profile", nil)
	rec = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, stopReq)
	var stopResp struct {
		Stopped bool `json:"stopped"`
	}
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &stopResp) != nil || !stopResp.Stopped {
		t.Fatalf("agent stop failed: %d %s", rec.Code, rec.Body.String())
	}
}

func TestHealthAuthIsolationAndKBFileRead(t *testing.T) {
	wsRoot := t.TempDir()
	svc := app.NewService(app.Options{
		WorkspacesRoot:     wsRoot,
		Getenv:             func(string) string { return "" },
		DisableAIProviders: true,
		DisableWebSearch:   true,
	})
	defer svc.Close()
	if _, err := svc.InitWorkspace(context.Background(), "alice"); err != nil {
		t.Fatalf("init workspace: %v", err)
	}
	if _, err := svc.InitKB("alice"); err != nil {
		t.Fatalf("init kb: %v", err)
	}

	srv, err := NewServer(svc, ServerConfig{
		Host:            "0.0.0.0",
		Port:            7420,
		AuthToken:       "secret-token-123",
		DefaultUserSlug: "alice",
	}, ui.Assets)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	defer srv.Close()

	// Unauthenticated /api/v1/health must not expose active_operations or default_user.
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/health?user=alice", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 health, got %d", rec.Code)
	}
	var unauthHealth map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &unauthHealth); err != nil {
		t.Fatalf("decode health: %v", err)
	}
	if _, leaked := unauthHealth["active_operations"]; leaked {
		t.Fatalf("unauthenticated health leaked active_operations: %v", unauthHealth)
	}
	if _, leaked := unauthHealth["default_user"]; leaked {
		t.Fatalf("unauthenticated health leaked default_user: %v", unauthHealth)
	}

	// Authenticated KB file read returns confined content and rejects traversal.
	req := httptest.NewRequest(http.MethodGet, "/api/v1/kb/file?user=alice&path=profile.md", nil)
	req.Header.Set("Authorization", "Bearer secret-token-123")
	rec = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Identity") {
		t.Fatalf("expected profile.md content, got %d %s", rec.Code, rec.Body.String())
	}

	badReq := httptest.NewRequest(http.MethodGet, "/api/v1/kb/file?user=alice&path=../config.toml", nil)
	badReq.Header.Set("Authorization", "Bearer secret-token-123")
	rec = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, badReq)
	if rec.Code != http.StatusNotFound && rec.Code != http.StatusBadRequest {
		t.Fatalf("expected traversal rejected, got %d %s", rec.Code, rec.Body.String())
	}
}
