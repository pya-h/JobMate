package app

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/pya-h/JobMate/internal/config"
	"github.com/pya-h/JobMate/internal/domain"
	"github.com/pya-h/JobMate/internal/workspace"
)

func TestInspectFormCachesCaptureAndReusesIt(t *testing.T) {
	root := t.TempDir()
	ws, err := workspace.Resolve(root, "tester")
	if err != nil {
		t.Fatal(err)
	}
	if err := ws.EnsureDirs(); err != nil {
		t.Fatal(err)
	}
	cfg := config.Default()
	cfg.Filters.Location.ResidenceCountry = "Germany"
	if err := os.WriteFile(ws.ConfigFile, []byte(cfg.RenderStarterTOML()), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws.KBDir, "profile.md"), []byte("## Identity\n- Full Name: Jordan Test\n- Email: jordan@example.test\n- Residence Country: Germany\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	hits := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits++
		_, _ = w.Write([]byte(`<form><label for="c">Country</label><select id="c"><option>Germany</option></select></form>`))
	}))
	defer srv.Close()

	svc := NewService(Options{
		WorkspacesRoot: root,
		Getenv:         func(string) string { return "" },
	})

	first, err := svc.InspectForm(context.Background(), "tester", srv.URL, FormInspectOptions{
		JobID:      "job-cache-1",
		HTTPClient: srv.Client(),
	})
	if err != nil {
		t.Fatalf("first InspectForm failed: %v", err)
	}
	if first.CacheHit || hits != 1 {
		t.Fatalf("expected cache miss with 1 HTTP hit, got cache=%v hits=%d", first.CacheHit, hits)
	}
	if first.CanaryPassed == nil || !*first.CanaryPassed {
		t.Fatalf("expected country canary passed")
	}

	second, err := svc.InspectForm(context.Background(), "tester", srv.URL, FormInspectOptions{
		JobID:      "job-cache-1",
		HTTPClient: srv.Client(),
	})
	if err != nil {
		t.Fatalf("second InspectForm failed: %v", err)
	}
	if !second.CacheHit || hits != 1 {
		t.Fatalf("expected cache hit with still 1 HTTP hit, got cache=%v hits=%d", second.CacheHit, hits)
	}
	if second.Capture.Schema.CaptureLayer != domain.CaptureLayerHTTPHTTP {
		t.Fatalf("expected cached http_html layer, got %s", second.Capture.Schema.CaptureLayer)
	}
}
