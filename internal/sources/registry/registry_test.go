package registry

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"go.uber.org/goleak"

	"github.com/pya-h/JobMate/internal/domain"
	"github.com/pya-h/JobMate/internal/netguard"
)

func TestMain(m *testing.M) {
	goleak.VerifyTestMain(m)
}

func testHTTPClient() *http.Client {
	return netguard.NewHTTPClient(10*time.Second, netguard.Options{
		AllowLoopback: true,
		AllowPrivate:  true,
	})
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

	c := NewClient(ClientOptions{HTTPClient: testHTTPClient(), RespectRobots: true, MinInterval: 0, JitterMax: 0})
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

	// robots.txt disallow pauses politely instead of pruning.
	seed := Source{ID: "seed:x", Origin: OriginSeed, RefreshIntervalS: DefaultBaseIntervalS, HealthScore: 1.0, Status: StatusActive}
	robotsErr := domain.NewError(domain.ErrKindAntiBotBlocked, "registry.Client", "disallowed by robots.txt: https://x/api", ErrRobotsDisallowed)
	if pruned := ApplyPollOutcome(&seed, PollOutcome{Err: robotsErr}, now, 2); pruned || seed.Status != StatusPaused {
		t.Fatalf("expected robots.txt disallow to pause without pruning, pruned=%t status=%s", pruned, seed.Status)
	}
}

func TestRobotsEdgeCases(t *testing.T) {
	// "User-agent: job" must not match "JobMate/0.1".
	p1 := parseRobotsTxt("User-agent: job\nDisallow: /\n\nUser-agent: *\nAllow: /\n", "JobMate/0.1", time.Now())
	if !evalRobotsRules(p1.rules, "/jobs") {
		t.Fatal("partial user-agent 'job' should not match JobMate")
	}
	// Explicit empty Disallow for JobMate overrides wildcard Disallow: /.
	p2 := parseRobotsTxt("User-agent: *\nDisallow: /\n\nUser-agent: JobMate\nDisallow:\n", "JobMate/0.1", time.Now())
	if !evalRobotsRules(p2.rules, "/api/jobs") {
		t.Fatal("explicit empty Disallow for JobMate should allow crawling")
	}
	// Anchored wildcard with repeated substring.
	if !matchRobotsPattern("/jobs/*foo$", "/jobs/foobarfoo") {
		t.Fatal("anchored wildcard should match trailing suffix even when substring repeats")
	}
}
