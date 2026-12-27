package discoverweb

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"go.uber.org/goleak"

	"github.com/pya-h/JobMate/internal/netguard"
	"github.com/pya-h/JobMate/internal/sources/adapters"
	"github.com/pya-h/JobMate/internal/sources/registry"
)

func TestMain(m *testing.M) {
	goleak.VerifyTestMain(m)
}

func testRegistryClient() *registry.Client {
	return registry.NewClient(registry.ClientOptions{
		RespectRobots: true,
		MinInterval:   0,
		JitterMax:     0,
		HTTPClient: netguard.NewHTTPClient(10*time.Second, netguard.Options{
			AllowLoopback: true,
			AllowPrivate:  true,
		}),
	})
}

type mockSearch struct{ hits []SearchHit }

func (m mockSearch) Name() string { return "mock" }
func (m mockSearch) Search(_ context.Context, _ string, _ int) ([]SearchHit, error) {
	return m.hits, nil
}

func TestDiscoverWebPromotesValidAndPrunesDead(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/robots.txt":
			_, _ = w.Write([]byte("User-agent: *\nDisallow: /private-jobs.rss\n"))
		case "/valid-jobs.rss":
			_, _ = w.Write([]byte(`<rss><channel><item><title>Acme: Go Dev</title><link>https://example.com/1</link></item></channel></rss>`))
		case "/empty-jobs.rss":
			_, _ = w.Write([]byte(`<rss><channel></channel></rss>`))
		case "/private-jobs.rss":
			_, _ = w.Write([]byte(`<rss><channel><item><title>Hidden: Dev</title><link>https://example.com/2</link></item></channel></rss>`))
		case "/dead-feed":
			w.WriteHeader(http.StatusNotFound)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	httpc := testRegistryClient()
	runner := adapters.NewRunner(adapters.RunnerOptions{})
	deadSrc := registry.Source{
		ID:           "dead-source",
		Name:         "Dead Board",
		Origin:       registry.OriginWebDiscovery,
		Adapter:      "rss",
		EndpointURL:  srv.URL + "/dead-feed",
		FailureCount: 2,
		HealthScore:  0.3,
		Status:       registry.StatusActive,
	}

	report, promoted, updated, err := Run(context.Background(), Options{
		Search: mockSearch{hits: []SearchHit{
			{Title: "Valid Feed", URL: srv.URL + "/valid-jobs.rss"},
			{Title: "Empty Feed", URL: srv.URL + "/empty-jobs.rss"},
			{Title: "Blocked Feed", URL: srv.URL + "/private-jobs.rss"},
		}},
		HTTPClient:    httpc,
		Runner:        runner,
		Queries:       []string{"remote go jobs rss"},
		Existing:      []registry.Source{deadSrc},
		DeadThreshold: 3,
		Now:           func() time.Time { return time.Date(2026, 5, 1, 0, 0, 0, 0, time.UTC) },
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(promoted) != 1 || !strings.Contains(promoted[0].EndpointURL, "/valid-jobs.rss") {
		t.Fatalf("expected exactly 1 promoted valid feed, got %#v (rejected=%#v)", promoted, report.Rejected)
	}
	if len(report.Pruned) != 1 || report.Pruned[0] != "dead-source" {
		t.Fatalf("expected dead-source pruned, got %#v (updated=%#v)", report.Pruned, updated)
	}
}
