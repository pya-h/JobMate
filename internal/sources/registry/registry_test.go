package registry

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"go.uber.org/goleak"

	"github.com/pya-h/JobMate/internal/domain"
)

func TestMain(m *testing.M) {
	goleak.VerifyTestMain(m)
}

func TestRobotsParsingAndPrecedence(t *testing.T) {
	policy := parseRobotsTxt(`
User-agent: *
Disallow: /private/
Allow: /private/public/
Crawl-delay: 1.5

User-agent: JobMate
Disallow: /blocked/
Allow: /private/
`, "JobMate/0.1", time.Now())

	if !evalRobotsRules(policy.rules, "/private/jobs") {
		t.Fatal("expected JobMate-specific Allow to take precedence")
	}
	if evalRobotsRules(policy.rules, "/blocked/jobs") {
		t.Fatal("expected /blocked/jobs to be disallowed")
	}
}

func TestConditionalGetAndRobotsEnforcement(t *testing.T) {
	var sawIfNoneMatch string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/robots.txt":
			_, _ = w.Write([]byte("User-agent: *\nDisallow: /secret/\n"))
		case "/feed":
			sawIfNoneMatch = r.Header.Get("If-None-Match")
			if sawIfNoneMatch == `"v1"` {
				w.WriteHeader(http.StatusNotModified)
				return
			}
			w.Header().Set("ETag", `"v1"`)
			_, _ = w.Write([]byte(`{"jobs":[]}`))
		case "/secret/jobs":
			_, _ = w.Write([]byte(`ok`))
		}
	}))
	defer srv.Close()

	c := NewClient(ClientOptions{RespectRobots: true, MinInterval: 0, JitterMax: 0})
	resp1, err := c.Get(context.Background(), srv.URL+"/feed", "application/json", "", "")
	if err != nil {
		t.Fatalf("first GET: %v", err)
	}
	if resp1.ETag != `"v1"` {
		t.Fatalf("expected ETag v1, got %q", resp1.ETag)
	}
	resp2, err := c.Get(context.Background(), srv.URL+"/feed", "application/json", resp1.ETag, "")
	if err != nil {
		t.Fatalf("second GET: %v", err)
	}
	if !resp2.NotModified {
		t.Fatal("expected 304 NotModified on matching ETag")
	}
	if _, err := c.Get(context.Background(), srv.URL+"/secret/jobs", "text/plain", "", ""); !domain.IsKind(err, domain.ErrKindAntiBotBlocked) {
		t.Fatalf("expected robots disallow error, got %v", err)
	}
}

func TestApplyPollOutcomeBackoffAndPruning(t *testing.T) {
	now := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)
	src := Source{
		ID:               "s1",
		Origin:           OriginSnowball,
		RefreshIntervalS: DefaultBaseIntervalS,
		HealthScore:      1.0,
		Status:           StatusActive,
	}
	// 5 zero-yield polls trigger adaptive interval backoff.
	for i := 0; i < ZeroYieldBackoffRun; i++ {
		ApplyPollOutcome(&src, PollOutcome{TotalJobs: 0}, now.Add(time.Duration(i)*time.Hour), 5)
	}
	if src.RefreshIntervalS <= DefaultBaseIntervalS {
		t.Fatalf("expected backoff interval > %d, got %d", DefaultBaseIntervalS, src.RefreshIntervalS)
	}
	// 404 increments failure_count by 2 and prunes quickly.
	deadErr := domain.NewError(domain.ErrKindNotFound, "test", "404", nil)
	ApplyPollOutcome(&src, PollOutcome{Err: deadErr}, now, 4)
	if !ApplyPollOutcome(&src, PollOutcome{Err: deadErr}, now, 4) || src.Status != StatusPruned {
		t.Fatalf("expected source to be pruned on repeated 404, status=%s fail=%d", src.Status, src.FailureCount)
	}
}
