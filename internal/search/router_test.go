package search

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"go.uber.org/goleak"

	"github.com/pya-h/JobMate/internal/domain"
	"github.com/pya-h/JobMate/internal/sources/discoverweb"
)

type stubProvider struct {
	name  string
	hits  []discoverweb.SearchHit
	err   error
	calls int
}

func (s *stubProvider) Name() string { return s.name }
func (s *stubProvider) Search(_ context.Context, _ string, _ int) ([]discoverweb.SearchHit, error) {
	s.calls++
	if s.err != nil {
		return nil, s.err
	}
	return s.hits, nil
}

func TestRouterFailoverQuotaCooldownAndDisable(t *testing.T) {
	defer goleak.VerifyNone(t)

	now := time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)
	p1 := &stubProvider{name: "searxng", err: domain.NewError(domain.ErrKindRateLimited, "searxng", "http 429", domain.ErrRateLimited)}
	p2 := &stubProvider{name: "serper", err: domain.NewError(domain.ErrKindRegionRefused, "serper", "http 403", domain.ErrRegionRefused)}
	p3 := &stubProvider{name: "tavily", hits: []discoverweb.SearchHit{{Title: "Result", URL: "https://example.com"}}}
	p4 := &stubProvider{name: "brave", hits: []discoverweb.SearchHit{{Title: "Backup", URL: "https://backup.example.com"}}}

	r := NewRouter(Options{
		DefaultCooldown: 30 * time.Second,
		Now:             func() time.Time { return now },
	},
		ProviderEntry{Provider: p1},
		ProviderEntry{Provider: p2},
		ProviderEntry{Provider: p3, DailyLimit: 1},
		ProviderEntry{Provider: p4},
	)

	hits, winner, err := r.SearchWithMeta(context.Background(), "acme EOR remote", 5)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if winner != "tavily" || len(hits) != 1 {
		t.Fatalf("expected tavily with 1 hit, got winner=%s hits=%d", winner, len(hits))
	}

	// Second call: p1 is in cooldown, p2 permanently disabled, p3 daily quota exhausted -> p4 wins.
	hits, winner, err = r.SearchWithMeta(context.Background(), "acme layoffs", 5)
	if err != nil {
		t.Fatalf("unexpected error on second call: %v", err)
	}
	if winner != "brave" || len(hits) != 1 {
		t.Fatalf("expected brave, got winner=%s", winner)
	}
	if p1.calls != 1 || p2.calls != 1 || p3.calls != 1 || p4.calls != 1 {
		t.Fatalf("expected single call per skipped provider, got p1=%d p2=%d p3=%d p4=%d", p1.calls, p2.calls, p3.calls, p4.calls)
	}

	// Advance past cooldown (still same day): p1 recovers and succeeds when error cleared.
	now = now.Add(2 * time.Minute)
	p1.err = nil
	p1.hits = []discoverweb.SearchHit{{Title: "Recovered", URL: "https://ok.example.com"}}
	_, winner, err = r.SearchWithMeta(context.Background(), "acme hq", 5)
	if err != nil {
		t.Fatalf("unexpected error after cooldown: %v", err)
	}
	if winner != "searxng" {
		t.Fatalf("expected searxng recovery, got %s", winner)
	}

	// Verify p2 stays permanently disabled.
	statuses := r.Status()
	if statuses[1].DisabledReason == "" {
		t.Fatalf("expected serper to remain disabled")
	}

	// Advance to next UTC day: p3 daily quota resets.
	now = now.Add(24 * time.Hour)
	statuses = r.Status()
	if statuses[2].UsedToday != 0 {
		t.Fatalf("expected tavily daily quota reset, got %d", statuses[2].UsedToday)
	}
}

func TestRouterAllFailedError(t *testing.T) {
	r := NewRouter(Options{}, ProviderEntry{
		Provider: &stubProvider{name: "broken", err: errors.New("boom")},
	})
	_, _, err := r.SearchWithMeta(context.Background(), "test", 5)
	if err == nil || !errors.Is(err, domain.ErrTransport) {
		t.Fatalf("expected ErrTransport, got %v", err)
	}
}

func TestJinaAndHNAlgoliaClients(t *testing.T) {
	defer goleak.VerifyNone(t)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		switch {
		case strings.HasPrefix(req.URL.Path, "/api/v1/search"):
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"hits":[{"title":"HN Ask","objectID":"42","story_text":"Uses Go and Postgres"}]}`))
		default:
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"data":[{"title":"Acme About","url":"https://acme.test/about","description":"Berlin HQ"}]}`))
		}
	}))
	defer srv.Close()

	jina := JinaSearchClient{BaseURL: srv.URL, Client: srv.Client()}
	jhits, err := jina.Search(context.Background(), "acme hq", 5)
	if err != nil || len(jhits) != 1 || jhits[0].URL != "https://acme.test/about" {
		t.Fatalf("unexpected jina result: %+v err=%v", jhits, err)
	}

	hn := HNAlgoliaClient{BaseURL: srv.URL, Client: srv.Client()}
	hhits, err := hn.Search(context.Background(), "acme", 5)
	if err != nil || len(hhits) != 1 || !strings.Contains(hhits[0].URL, "item?id=42") {
		t.Fatalf("unexpected hn result: %+v err=%v", hhits, err)
	}
}

func TestFetchPageTextTrafilatura(t *testing.T) {
	defer goleak.VerifyNone(t)

	longArticle := strings.Repeat("Acme builds distributed cloud infrastructure from headquarters in Berlin, Germany and hires contractors globally via Deel. ", 6)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(`<html><body><nav>Home Pricing Login</nav><article><h1>About Acme</h1><p>` + longArticle + `</p></article><footer>Copyright</footer></body></html>`))
	}))
	defer srv.Close()

	r := NewRouter(Options{HTTPClient: srv.Client(), AllowJinaReader: false, AllowLoopback: true})
	txt, src, err := r.FetchPageText(context.Background(), srv.URL)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if src != "trafilatura" {
		t.Fatalf("expected trafilatura extractor, got %s", src)
	}
	if !strings.Contains(txt, "Berlin, Germany") || !strings.Contains(txt, "Deel") {
		t.Fatalf("expected extracted body content, got: %q", txt)
	}
}

func TestFetchPageTextRejectsLoopbackByDefault(t *testing.T) {
	defer goleak.VerifyNone(t)

	var hits int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits++
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(`<html><body><article><p>Should not be fetched.</p></article></body></html>`))
	}))
	defer srv.Close()

	r := NewRouter(Options{HTTPClient: srv.Client(), AllowJinaReader: false})
	if _, _, err := r.FetchPageText(context.Background(), srv.URL); !errors.Is(err, domain.ErrValidationFailed) {
		t.Fatalf("expected loopback URL validation failure, got %v", err)
	}
	if hits != 0 {
		t.Fatalf("expected loopback request to be blocked before fetch, got %d hits", hits)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func TestFetchPageTextSkipsJinaForBlockedTarget(t *testing.T) {
	defer goleak.VerifyNone(t)

	var requests []string
	hc := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		requests = append(requests, req.URL.String())
		return nil, domain.NewError(domain.ErrKindValidationFailed, "netguard.CheckAddr", "private address blocked", domain.ErrValidationFailed)
	})}
	r := NewRouter(Options{HTTPClient: hc, AllowJinaReader: true})
	if _, _, err := r.FetchPageText(context.Background(), "https://internal.example.test/page"); err == nil {
		t.Fatalf("expected blocked target error")
	}
	if len(requests) != 1 || strings.Contains(requests[0], "r.jina.ai") {
		t.Fatalf("expected blocked target not to reach Jina fallback, requests=%v", requests)
	}
}

func TestFetchPageTextSkipsJinaForForbiddenPage(t *testing.T) {
	defer goleak.VerifyNone(t)

	var requests []string
	hc := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		requests = append(requests, req.URL.String())
		return &http.Response{
			StatusCode: http.StatusForbidden,
			Status:     http.StatusText(http.StatusForbidden),
			Header:     make(http.Header),
			Body:       io.NopCloser(strings.NewReader("access denied")),
			Request:    req,
		}, nil
	})}
	r := NewRouter(Options{HTTPClient: hc, AllowJinaReader: true})
	if _, _, err := r.FetchPageText(context.Background(), "https://public.example.test/restricted"); !errors.Is(err, domain.ErrRegionRefused) {
		t.Fatalf("expected forbidden page to remain blocked, got %v", err)
	}
	if len(requests) != 1 || strings.Contains(requests[0], "r.jina.ai") {
		t.Fatalf("expected forbidden target not to reach Jina, requests=%v", requests)
	}
}

func TestFetchPageTextUsesJinaForPublicFetchFailure(t *testing.T) {
	defer goleak.VerifyNone(t)

	var requests []string
	hc := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		requests = append(requests, req.URL.String())
		body := "unavailable"
		status := http.StatusInternalServerError
		if strings.HasPrefix(req.URL.String(), "https://r.jina.ai/") {
			body = strings.Repeat("Recovered public article body from Jina Reader. ", 8)
			status = http.StatusOK
		}
		return &http.Response{
			StatusCode: status,
			Status:     http.StatusText(status),
			Header:     make(http.Header),
			Body:       io.NopCloser(strings.NewReader(body)),
			Request:    req,
		}, nil
	})}
	r := NewRouter(Options{HTTPClient: hc, AllowJinaReader: true})
	txt, src, err := r.FetchPageText(context.Background(), "https://public.example.test/page")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if src != "jina_reader" || !strings.Contains(txt, "Recovered public") {
		t.Fatalf("expected Jina fallback text, got src=%s txt=%q", src, txt)
	}
	if len(requests) != 2 || !strings.HasPrefix(requests[1], "https://r.jina.ai/") {
		t.Fatalf("expected local attempt then Jina fallback, requests=%v", requests)
	}
}

func TestFetchPageTextKeepsShortTrafilaturaContent(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(`<html><body><article><p>Acme hires in Berlin via Deel EOR.</p></article></body></html>`))
	}))
	defer srv.Close()

	r := NewRouter(Options{HTTPClient: srv.Client(), AllowJinaReader: false, AllowLoopback: true})
	txt, src, err := r.FetchPageText(context.Background(), srv.URL)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if src != "trafilatura" || !strings.Contains(txt, "Deel") {
		t.Fatalf("expected short trafilatura text preserved, got src=%s txt=%q", src, txt)
	}
}

func TestRouterConcurrentDailyQuotaAtomic(t *testing.T) {
	defer goleak.VerifyNone(t)
	prov := &countingProvider{name: "capped"}
	r := NewRouter(Options{}, ProviderEntry{Provider: prov, DailyLimit: 2})

	var wg sync.WaitGroup
	var okCount int
	var mu sync.Mutex
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, _, err := r.SearchWithMeta(context.Background(), "q", 1); err == nil {
				mu.Lock()
				okCount++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if okCount != 2 || prov.calls != 2 {
		t.Fatalf("expected exactly 2 allowed calls under concurrency, got ok=%d calls=%d", okCount, prov.calls)
	}
}

type countingProvider struct {
	name  string
	mu    sync.Mutex
	calls int
}

func (c *countingProvider) Name() string { return c.name }
func (c *countingProvider) Search(_ context.Context, _ string, _ int) ([]discoverweb.SearchHit, error) {
	c.mu.Lock()
	c.calls++
	c.mu.Unlock()
	time.Sleep(10 * time.Millisecond)
	return []discoverweb.SearchHit{{Title: "ok", URL: "https://example.test"}}, nil
}
