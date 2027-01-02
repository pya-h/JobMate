// Package discoverweb performs periodic Search-Router + AI discovery of new
// job boards/APIs, validates robots.txt + structured extractability + live
// non-empty yield before promotion, and prunes dead/broken sources.
package discoverweb

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/pya-h/JobMate/internal/domain"
	"github.com/pya-h/JobMate/internal/netguard"
	"github.com/pya-h/JobMate/internal/sources/adapters"
	"github.com/pya-h/JobMate/internal/sources/registry"
	"github.com/pya-h/JobMate/internal/sources/snowball"
)

// SearchHit represents a single web search result.
type SearchHit struct {
	Title   string `json:"title"`
	URL     string `json:"url"`
	Snippet string `json:"snippet,omitempty"`
}

// SearchProvider abstracts SearXNG, Serper, Tavily, Brave, or mock searchers.
type SearchProvider interface {
	Name() string
	Search(ctx context.Context, query string, maxResults int) ([]SearchHit, error)
}

// Report summarizes a discover-web execution.
type Report struct {
	QueriesRun        []string `json:"queries_run"`
	CandidatesFound   int      `json:"candidates_found"`
	Promoted          []string `json:"promoted,omitempty"`
	Rejected          []string `json:"rejected,omitempty"`
	Pruned            []string `json:"pruned,omitempty"`
	Errors            []string `json:"errors,omitempty"`
	SearchProvider    string   `json:"search_provider,omitempty"`
	ValidationAttempt int      `json:"validation_attempts"`
}

// Options configures a discover-web pass.
type Options struct {
	Search            SearchProvider
	HTTPClient        *registry.Client
	Runner            *adapters.Runner
	Queries           []string
	Existing          []registry.Source
	DeadThreshold     int
	MaxCandidates     int
	QueryExpandFn     func(ctx context.Context, base []string) ([]string, error)
	OnProgress        func(phase, msg string, current, total int)
	Now               func() time.Time
	PruneExistingOnly bool
}

// Run executes candidate search, live verification (robots + structured yield),
// and dead-source pruning.
func Run(ctx context.Context, opts Options) (Report, []registry.Source, []registry.Source, error) {
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	now := nowFn().UTC()
	deadThreshold := opts.DeadThreshold
	if deadThreshold <= 0 {
		deadThreshold = 5
	}
	maxCandidates := opts.MaxCandidates
	if maxCandidates <= 0 {
		maxCandidates = 20
	}

	report := Report{
		QueriesRun: append([]string(nil), opts.Queries...),
	}
	existingByID := make(map[string]registry.Source, len(opts.Existing))
	existingByURL := make(map[string]struct{}, len(opts.Existing))
	for _, s := range opts.Existing {
		existingByID[s.ID] = s
		existingByURL[strings.TrimRight(strings.ToLower(s.EndpointURL), "/")] = struct{}{}
	}

	emit := func(phase, msg string, cur, total int) {
		if opts.OnProgress != nil {
			opts.OnProgress(phase, msg, cur, total)
		}
	}

	var promoted []registry.Source
	if !opts.PruneExistingOnly && opts.Search != nil && opts.HTTPClient != nil && opts.Runner != nil {
		report.SearchProvider = opts.Search.Name()
		queries := opts.Queries
		if len(queries) == 0 {
			queries = DefaultQueries(nil)
		}
		if opts.QueryExpandFn != nil {
			emit("expand", "expanding discovery search queries...", 0, len(queries))
			if extra, err := opts.QueryExpandFn(ctx, queries); err == nil && len(extra) > 0 {
				queries = appendUnique(queries, extra)
			}
		}
		report.QueriesRun = queries

		var candidateSources []registry.Source
		seenCand := make(map[string]struct{})
		for qi, q := range queries {
			if ctx.Err() != nil {
				break
			}
			emit("search", fmt.Sprintf("searching web (%d/%d): %s", qi+1, len(queries), q), qi+1, len(queries))
			hits, err := opts.Search.Search(ctx, q, 10)
			if err != nil {
				report.Errors = append(report.Errors, fmt.Sprintf("search %q: %v", q, err))
				continue
			}
			for _, h := range hits {
				var cand registry.Source
				if sb, ok := snowball.ExtractSource(h.URL, "web_discovery:"+opts.Search.Name()); ok {
					cand = sb
					cand.Origin = registry.OriginWebDiscovery
				} else if isCandidateFeedURL(h.URL) {
					ad := adapters.InferAdapter(h.URL)
					cand = registry.Source{
						ID:               "web:" + ad + ":" + slugID(h.URL),
						Name:             firstNonEmpty(h.Title, registry.HostOf(h.URL)),
						Origin:           registry.OriginWebDiscovery,
						DiscoveredVia:    "web_discovery:" + opts.Search.Name(),
						Adapter:          ad,
						EndpointURL:      h.URL,
						RefreshIntervalS: registry.DefaultBaseIntervalS,
						HealthScore:      0.85,
						Status:           registry.StatusActive,
					}
				} else {
					continue
				}
				if _, exists := existingByID[cand.ID]; exists {
					continue
				}
				urlKey := strings.TrimRight(strings.ToLower(cand.EndpointURL), "/")
				if _, exists := existingByURL[urlKey]; exists {
					continue
				}
				if _, dup := seenCand[cand.ID]; dup {
					continue
				}
				seenCand[cand.ID] = struct{}{}
				candidateSources = append(candidateSources, cand)
				if len(candidateSources) >= maxCandidates {
					break
				}
			}
			if len(candidateSources) >= maxCandidates {
				break
			}
		}

		report.CandidatesFound = len(candidateSources)
		for ci, cand := range candidateSources {
			if ctx.Err() != nil {
				break
			}
			emit("validate", fmt.Sprintf("validating candidate %d/%d: %s", ci+1, len(candidateSources), cand.EndpointURL), ci+1, len(candidateSources))
			report.ValidationAttempt++
			if !opts.HTTPClient.CheckRobots(ctx, cand.EndpointURL) {
				report.Rejected = append(report.Rejected, cand.EndpointURL+" (robots.txt disallowed)")
				continue
			}
			res, err := opts.Runner.Fetch(ctx, cand, opts.HTTPClient)
			if err != nil {
				report.Rejected = append(report.Rejected, fmt.Sprintf("%s (%v)", cand.EndpointURL, err))
				continue
			}
			if len(res.Jobs) == 0 {
				report.Rejected = append(report.Rejected, cand.EndpointURL+" (zero yield)")
				continue
			}
			// Leave LastPolledAt nil so the very next DiscoverJobs run actually fetches and stores its jobs.
			cand.LastPolledAt = nil
			cand.ETag = ""
			cand.LastModified = ""
			cand.HealthScore = 0.95
			cand.FailureCount = 0
			cand.Status = registry.StatusActive
			if res.SelectorCache != nil {
				cand.Selectors = *res.SelectorCache
			}
			promoted = append(promoted, cand)
			report.Promoted = append(report.Promoted, cand.ID)
		}
	}

	// Prune dead existing sources (404/410/NXDOMAIN/threshold failures).
	// Do not re-poll healthy due sources here because discoverweb discards fetched jobs;
	// let DiscoverJobs poll healthy sources so their postings are persisted.
	var updatedExisting []registry.Source
	if opts.HTTPClient != nil && opts.Runner != nil {
		var toProbe []registry.Source
		for _, src := range opts.Existing {
			if src.Status != registry.StatusActive {
				continue
			}
			if src.FailureCount >= deadThreshold {
				src.Status = registry.StatusPruned
				updatedExisting = append(updatedExisting, src)
				report.Pruned = append(report.Pruned, src.ID)
				continue
			}
			if src.FailureCount > 0 {
				toProbe = append(toProbe, src)
			}
		}
		for pi, src := range toProbe {
			if ctx.Err() != nil {
				break
			}
			emit("prune", fmt.Sprintf("re-checking failing source %d/%d: %s", pi+1, len(toProbe), src.ID), pi+1, len(toProbe))
			res, fetchErr := opts.Runner.Fetch(ctx, src, opts.HTTPClient)
			if res.SelectorCache != nil {
				src.Selectors = *res.SelectorCache
			}
			pruned := registry.ApplyPollOutcome(&src, registry.PollOutcome{
				NotModified:  res.NotModified,
				TotalJobs:    len(res.Jobs),
				ETag:         res.ETag,
				LastModified: res.LastModified,
				Err:          fetchErr,
			}, now, deadThreshold)
			updatedExisting = append(updatedExisting, src)
			if pruned {
				report.Pruned = append(report.Pruned, src.ID)
			}
		}
	}

	if err := ctx.Err(); err != nil {
		return report, promoted, updatedExisting, fmt.Errorf("discoverweb canceled: %w", err)
	}
	return report, promoted, updatedExisting, nil
}

// DefaultQueries builds baseline web source-discovery queries from user target titles.
func DefaultQueries(titles []string) []string {
	clean := make([]string, 0, 3)
	for _, t := range titles {
		if s := strings.TrimSpace(t); s != "" {
			clean = append(clean, s)
			if len(clean) >= 3 {
				break
			}
		}
	}
	if len(clean) == 0 {
		clean = []string{"software engineer"}
	}
	role := clean[0]
	queries := []string{
		`site:boards.greenhouse.io "remote" ` + role,
		`site:jobs.ashbyhq.com "remote" ` + role,
		`site:jobs.lever.co "remote" ` + role,
		`site:apply.workable.com "remote" ` + role,
		`site:jobs.smartrecruiters.com "remote" ` + role,
		`(site:recruitee.com OR site:personio.com OR site:bamboohr.com OR site:breezy.hr OR site:pinpointhq.com) "remote" ` + role,
		role + ` remote job board rss OR api`,
	}
	for _, extra := range clean[1:] {
		queries = append(queries,
			`site:boards.greenhouse.io "remote" `+extra,
			`site:jobs.ashbyhq.com "remote" `+extra,
		)
	}
	return queries
}

func isCandidateFeedURL(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return false
	}
	lower := strings.ToLower(u.Path)
	return strings.HasSuffix(lower, ".rss") ||
		strings.HasSuffix(lower, ".atom") ||
		strings.HasSuffix(lower, "/feed") ||
		strings.HasSuffix(lower, "/api/jobs") ||
		strings.Contains(lower, "/remote-jobs") ||
		strings.Contains(lower, "/careers")
}

func slugID(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return "unknown"
	}
	s := strings.ToLower(u.Hostname() + u.Path)
	var b strings.Builder
	for _, r := range s {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9'):
			b.WriteRune(r)
		default:
			if b.Len() > 0 && b.String()[b.Len()-1] != '-' {
				b.WriteByte('-')
			}
		}
	}
	out := strings.Trim(b.String(), "-")
	if len(out) > 48 {
		out = out[:48]
	}
	if out == "" {
		return "unknown"
	}
	return out
}

func appendUnique(base, extra []string) []string {
	seen := make(map[string]struct{}, len(base))
	out := make([]string, 0, len(base)+len(extra))
	for _, s := range base {
		k := strings.ToLower(strings.TrimSpace(s))
		if k == "" {
			continue
		}
		if _, ok := seen[k]; ok {
			continue
		}
		seen[k] = struct{}{}
		out = append(out, strings.TrimSpace(s))
	}
	for _, s := range extra {
		k := strings.ToLower(strings.TrimSpace(s))
		if k == "" {
			continue
		}
		if _, ok := seen[k]; ok {
			continue
		}
		seen[k] = struct{}{}
		out = append(out, strings.TrimSpace(s))
	}
	return out
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

// SearXNGClient queries a self-hosted SearXNG JSON instance.
type SearXNGClient struct {
	BaseURL string
	Client  *http.Client
}

func (c SearXNGClient) Name() string { return "searxng" }

func (c SearXNGClient) Search(ctx context.Context, query string, maxResults int) ([]SearchHit, error) {
	hc := c.Client
	if hc == nil {
		hc = &http.Client{Timeout: 15 * time.Second}
	}
	u := strings.TrimRight(c.BaseURL, "/") + "/search?format=json&q=" + url.QueryEscape(query)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, fmt.Errorf("searxng request: %w", err)
	}
	resp, err := hc.Do(req)
	if err != nil {
		return nil, domain.NewError(domain.ErrKindTransport, "searxng", "search failed", err)
	}
	if resp == nil {
		return nil, domain.NewError(domain.ErrKindTransport, "searxng", "nil response", nil)
	}
	defer func() {
		if closeErr := resp.Body.Close(); closeErr != nil {
			return
		}
	}()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("searxng request: %w", netguard.StatusError("searxng", "searxng", resp, time.Now().UTC()))
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 2*1024*1024))
	if err != nil {
		return nil, fmt.Errorf("searxng read: %w", err)
	}
	var payload struct {
		Results []struct {
			Title   string `json:"title"`
			URL     string `json:"url"`
			Content string `json:"content"`
		} `json:"results"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil, fmt.Errorf("searxng decode: %w", err)
	}
	hits := make([]SearchHit, 0, len(payload.Results))
	for _, r := range payload.Results {
		hits = append(hits, SearchHit{Title: r.Title, URL: r.URL, Snippet: r.Content})
		if maxResults > 0 && len(hits) >= maxResults {
			break
		}
	}
	return hits, nil
}

// SerperClient queries Google Serper (POST https://google.serper.dev/search).
type SerperClient struct {
	APIKey string
	Client *http.Client
}

func (c SerperClient) Name() string { return "serper" }

func (c SerperClient) Search(ctx context.Context, query string, maxResults int) ([]SearchHit, error) {
	hc := c.Client
	if hc == nil {
		hc = &http.Client{Timeout: 15 * time.Second}
	}
	if maxResults <= 0 {
		maxResults = 10
	}
	raw, err := json.Marshal(map[string]any{"q": query, "num": maxResults})
	if err != nil {
		return nil, fmt.Errorf("serper marshal: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://google.serper.dev/search", bytes.NewReader(raw))
	if err != nil {
		return nil, fmt.Errorf("serper request: %w", err)
	}
	req.Header.Set("X-API-KEY", c.APIKey)
	req.Header.Set("Content-Type", "application/json")
	resp, err := hc.Do(req)
	if err != nil {
		return nil, domain.NewError(domain.ErrKindTransport, "serper", "search failed", err)
	}
	if resp == nil {
		return nil, domain.NewError(domain.ErrKindTransport, "serper", "nil response", nil)
	}
	defer func() {
		if closeErr := resp.Body.Close(); closeErr != nil {
			return
		}
	}()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("serper request: %w", netguard.StatusError("serper", "serper", resp, time.Now().UTC()))
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 2*1024*1024))
	if err != nil {
		return nil, fmt.Errorf("serper read: %w", err)
	}
	var payload struct {
		Organic []struct {
			Title   string `json:"title"`
			Link    string `json:"link"`
			Snippet string `json:"snippet"`
		} `json:"organic"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil, fmt.Errorf("serper decode: %w", err)
	}
	hits := make([]SearchHit, 0, len(payload.Organic))
	for _, r := range payload.Organic {
		hits = append(hits, SearchHit{Title: r.Title, URL: r.Link, Snippet: r.Snippet})
	}
	return hits, nil
}

// TavilyClient queries Tavily Search API (POST https://api.tavily.com/search).
type TavilyClient struct {
	APIKey string
	Client *http.Client
}

func (c TavilyClient) Name() string { return "tavily" }

func (c TavilyClient) Search(ctx context.Context, query string, maxResults int) ([]SearchHit, error) {
	hc := c.Client
	if hc == nil {
		hc = &http.Client{Timeout: 15 * time.Second}
	}
	if maxResults <= 0 {
		maxResults = 10
	}
	raw, err := json.Marshal(map[string]any{"api_key": c.APIKey, "query": query, "max_results": maxResults})
	if err != nil {
		return nil, fmt.Errorf("tavily marshal: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://api.tavily.com/search", bytes.NewReader(raw))
	if err != nil {
		return nil, fmt.Errorf("tavily request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := hc.Do(req)
	if err != nil {
		return nil, domain.NewError(domain.ErrKindTransport, "tavily", "search failed", err)
	}
	if resp == nil {
		return nil, domain.NewError(domain.ErrKindTransport, "tavily", "nil response", nil)
	}
	defer func() {
		if closeErr := resp.Body.Close(); closeErr != nil {
			return
		}
	}()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("tavily request: %w", netguard.StatusError("tavily", "tavily", resp, time.Now().UTC()))
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 2*1024*1024))
	if err != nil {
		return nil, fmt.Errorf("tavily read: %w", err)
	}
	var payload struct {
		Results []struct {
			Title   string `json:"title"`
			URL     string `json:"url"`
			Content string `json:"content"`
		} `json:"results"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil, fmt.Errorf("tavily decode: %w", err)
	}
	hits := make([]SearchHit, 0, len(payload.Results))
	for _, r := range payload.Results {
		hits = append(hits, SearchHit{Title: r.Title, URL: r.URL, Snippet: r.Content})
	}
	return hits, nil
}

// BraveClient queries Brave Web Search API.
type BraveClient struct {
	APIKey string
	Client *http.Client
}

func (c BraveClient) Name() string { return "brave" }

func (c BraveClient) Search(ctx context.Context, query string, maxResults int) ([]SearchHit, error) {
	hc := c.Client
	if hc == nil {
		hc = &http.Client{Timeout: 15 * time.Second}
	}
	if maxResults <= 0 {
		maxResults = 10
	}
	u := fmt.Sprintf("https://api.search.brave.com/res/v1/web/search?q=%s&count=%d", url.QueryEscape(query), maxResults)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, fmt.Errorf("brave request: %w", err)
	}
	req.Header.Set("X-Subscription-Token", c.APIKey)
	req.Header.Set("Accept", "application/json")
	resp, err := hc.Do(req)
	if err != nil {
		return nil, domain.NewError(domain.ErrKindTransport, "brave", "search failed", err)
	}
	if resp == nil {
		return nil, domain.NewError(domain.ErrKindTransport, "brave", "nil response", nil)
	}
	defer func() {
		if closeErr := resp.Body.Close(); closeErr != nil {
			return
		}
	}()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("brave request: %w", netguard.StatusError("brave", "brave", resp, time.Now().UTC()))
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 2*1024*1024))
	if err != nil {
		return nil, fmt.Errorf("brave read: %w", err)
	}
	var payload struct {
		Web struct {
			Results []struct {
				Title       string `json:"title"`
				URL         string `json:"url"`
				Description string `json:"description"`
			} `json:"results"`
		} `json:"web"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil, fmt.Errorf("brave decode: %w", err)
	}
	hits := make([]SearchHit, 0, len(payload.Web.Results))
	for _, r := range payload.Web.Results {
		hits = append(hits, SearchHit{Title: r.Title, URL: r.URL, Snippet: r.Description})
	}
	return hits, nil
}
