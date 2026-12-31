package app

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pya-h/JobMate/internal/ai/council"
	"github.com/pya-h/JobMate/internal/ai/provider"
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
		WorkspacesRoot:     root,
		Getenv:             func(string) string { return "" },
		DisableAIProviders: true,
		DisableWebSearch:   true,
	})
	defer svc.Close()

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

type capturingCloudProv struct {
	name    string
	reply   string
	sawName bool
	sawMail bool
}

func (c *capturingCloudProv) Name() string           { return c.name }
func (c *capturingCloudProv) IsLocal() bool          { return false }
func (c *capturingCloudProv) TrainsOnFreeTier() bool { return false }
func (c *capturingCloudProv) CostTier() string       { return "cloud_free" }
func (c *capturingCloudProv) ListModels(context.Context) ([]provider.ModelInfo, error) {
	return []provider.ModelInfo{{ID: c.name + "-free", Provider: c.name, IsFree: true}}, nil
}
func (c *capturingCloudProv) Generate(_ context.Context, req provider.GenerateRequest) (provider.GenerateResponse, error) {
	if strings.Contains(req.Prompt, "Jordan Test") || strings.Contains(req.System, "Jordan Test") {
		c.sawName = true
	}
	if strings.Contains(req.Prompt, "jordan@example.test") || strings.Contains(req.System, "jordan@example.test") {
		c.sawMail = true
	}
	return provider.GenerateResponse{Text: c.reply, Provider: c.name, Model: c.name + "-free"}, nil
}
func (c *capturingCloudProv) HealthCheck(context.Context) provider.HealthStatus {
	return provider.HealthStatus{Provider: c.name, OK: true}
}

func TestCouncilWrappersRedactPII(t *testing.T) {
	cfg := config.Default()
	cfg.Privacy.RedactPIIForCloud = true
	id := domain.Identity{FullName: "Jordan Test", Email: "jordan@example.test"}
	svc := NewService(Options{WorkspacesRoot: t.TempDir(), Getenv: func(string) string { return "" }, DisableAIProviders: true, DisableWebSearch: true})
	defer svc.Close()

	p1 := &capturingCloudProv{name: "cloud-a", reply: "ELIGIBLE: yes"}
	p2 := &capturingCloudProv{name: "cloud-b", reply: "ELIGIBLE: no"}
	judge := &capturingCloudProv{name: "cloud-judge", reply: "FINAL: yes"}

	res, err := council.Run(context.Background(), council.Spec{
		Proposers: []provider.Provider{
			svc.wrapProviderWithRouter("tester", cfg, id, nil, 0, "council:test", p1),
			svc.wrapProviderWithRouter("tester", cfg, id, nil, 0, "council:test", p2),
		},
		Judge: svc.wrapProviderWithRouter("tester", cfg, id, nil, 0, "council:test", judge),
		Parse: func(raw string) (string, []string) {
			if strings.Contains(raw, "yes") {
				return "yes", []string{"a"}
			}
			return "no", []string{"b"}
		},
	}, provider.GenerateRequest{
		Tier:   domain.TierDeep,
		System: "Check eligibility for Jordan Test",
		Prompt: "Contact jordan@example.test for follow-up.",
	})
	if err != nil {
		t.Fatalf("council.Run: %v", err)
	}
	if res.JudgeSkipped {
		t.Fatalf("expected judge invocation on disagreeing proposals, got %+v", res)
	}
	for _, cp := range []*capturingCloudProv{p1, p2, judge} {
		if cp.sawName || cp.sawMail {
			t.Fatalf("cloud provider %s received unredacted PII (name=%v email=%v)", cp.name, cp.sawName, cp.sawMail)
		}
	}
}
