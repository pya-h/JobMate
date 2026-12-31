// Package search provides a local-first web search router with per-provider
// quotas, cooldowns, permanent session disabling on auth/region errors, and
// automatic failover across SearXNG, Serper, Tavily, Brave, Jina, and HN Algolia.
package search

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/markusmobius/go-trafilatura/v2"

	"github.com/pya-h/JobMate/internal/domain"
	"github.com/pya-h/JobMate/internal/netguard"
	"github.com/pya-h/JobMate/internal/sources/discoverweb"
)

const (
	defaultCooldown      = 60 * time.Second
	defaultHTTPTimeout   = 15 * time.Second
	maxResponseBytes     = 2 * 1024 * 1024
	minLocalExtractRunes = 180
)

// ProviderEntry wraps a SearchProvider with optional daily quota and policy flags.
type ProviderEntry struct {
	Provider   discoverweb.SearchProvider
	DailyLimit int
}

// ProviderStatus reports runtime health and quota consumption for a search backend.
type ProviderStatus struct {
	Name           string     `json:"name"`
	UsedToday      int        `json:"used_today"`
	DailyLimit     int        `json:"daily_limit,omitempty"`
	CooldownUntil  *time.Time `json:"cooldown_until,omitempty"`
	DisabledReason string     `json:"disabled_reason,omitempty"`
}

// Options configures a Search Router.
type Options struct {
	DefaultCooldown time.Duration
	Now             func() time.Time
	AllowJinaReader bool
	AllowLoopback   bool
	HTTPClient      *http.Client
}

// Router dispatches web search queries in priority order with automatic failover.
type Router struct {
	mu              sync.Mutex
	entries         []*entryState
	defaultCooldown time.Duration
	now             func() time.Time
	allowJinaReader bool
	allowLoopback   bool
	httpClient      *http.Client
	lastProvider    string
}

type entryState struct {
	prov           discoverweb.SearchProvider
	dailyLimit     int
	usedToday      int
	usageDay       string
	cooldownUntil  time.Time
	disabledReason string
}

// NewRouter builds a Search Router preserving the supplied priority order.
func NewRouter(opts Options, entries ...ProviderEntry) *Router {
	cd := opts.DefaultCooldown
	if cd <= 0 {
		cd = defaultCooldown
	}
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	hc := opts.HTTPClient
	if hc == nil {
		hc = netguard.NewHTTPClient(defaultHTTPTimeout, netguard.Options{AllowLoopback: opts.AllowLoopback})
	}
	states := make([]*entryState, 0, len(entries))
	today := nowFn().UTC().Format("2006-01-02")
	for _, e := range entries {
		if e.Provider == nil {
			continue
		}
		states = append(states, &entryState{
			prov:       e.Provider,
			dailyLimit: e.DailyLimit,
			usageDay:   today,
		})
	}
	return &Router{
		entries:         states,
		defaultCooldown: cd,
		now:             nowFn,
		allowJinaReader: opts.AllowJinaReader,
		allowLoopback:   opts.AllowLoopback,
		httpClient:      hc,
	}
}

func (r *Router) Name() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.lastProvider != "" {
		return "router:" + r.lastProvider
	}
	return "router"
}

// Close releases idle keep-alive connections held by the router's HTTP client.
func (r *Router) Close() {
	if r != nil && r.httpClient != nil {
		r.httpClient.CloseIdleConnections()
	}
}

// ResetDisabled clears cooldowns and disabled flags on all search backends.
func (r *Router) ResetDisabled() {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, st := range r.entries {
		st.disabledReason = ""
		st.cooldownUntil = time.Time{}
	}
}

// Status returns a snapshot of all registered search providers and their quota state.
func (r *Router) Status() []ProviderStatus {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := r.now().UTC()
	out := make([]ProviderStatus, 0, len(r.entries))
	for _, st := range r.entries {
		r.resetIfNewDayLocked(st, now)
		ps := ProviderStatus{
			Name:           st.prov.Name(),
			UsedToday:      st.usedToday,
			DailyLimit:     st.dailyLimit,
			DisabledReason: st.disabledReason,
		}
		if st.cooldownUntil.After(now) {
			t := st.cooldownUntil
			ps.CooldownUntil = &t
		}
		out = append(out, ps)
	}
	return out
}

// Search queries registered providers in priority order, returning the first
// successful result alongside the winning provider name.
func (r *Router) SearchWithMeta(ctx context.Context, query string, maxResults int) ([]discoverweb.SearchHit, string, error) {
	q := strings.TrimSpace(query)
	if q == "" {
		return nil, "", domain.NewError(domain.ErrKindValidationFailed, "search.Router", "empty query", domain.ErrValidationFailed)
	}
	if maxResults <= 0 {
		maxResults = 10
	}

	r.mu.Lock()
	snapshot := make([]*entryState, len(r.entries))
	copy(snapshot, r.entries)
	r.mu.Unlock()

	if len(snapshot) == 0 {
		return nil, "", domain.NewError(domain.ErrKindNotFound, "search.Router", "no search providers configured", domain.ErrNotFound)
	}

	var errs []string
	for _, st := range snapshot {
		if err := ctx.Err(); err != nil {
			return nil, "", fmt.Errorf("search router canceled: %w", err)
		}
		r.mu.Lock()
		now := r.now().UTC()
		r.resetIfNewDayLocked(st, now)
		skipReason := ""
		switch {
		case st.disabledReason != "":
			skipReason = st.disabledReason
		case st.cooldownUntil.After(now):
			skipReason = "cooldown"
		case st.dailyLimit > 0 && st.usedToday >= st.dailyLimit:
			skipReason = "daily quota exhausted"
		default:
			// Reserve quota atomically before dispatching so concurrent callers
			// cannot overshoot dailyLimit.
			st.usedToday++
		}
		name := st.prov.Name()
		r.mu.Unlock()
		if skipReason != "" {
			errs = append(errs, fmt.Sprintf("%s: skipped (%s)", name, skipReason))
			continue
		}

		hits, err := st.prov.Search(ctx, q, maxResults)
		if err != nil {
			// Caller cancellation must not poison healthy providers with cooldowns.
			if errors.Is(err, context.Canceled) || ctx.Err() != nil {
				r.mu.Lock()
				if st.usedToday > 0 && st.usageDay == r.now().UTC().Format("2006-01-02") {
					st.usedToday--
				}
				r.mu.Unlock()
				return nil, "", fmt.Errorf("search router canceled: %w", err)
			}
			r.recordFailure(st, err)
			errs = append(errs, fmt.Sprintf("%s: %v", name, err))
			continue
		}
		if len(hits) == 0 {
			// Zero-hit success fails over to the next provider so empty results don't mask real matches.
			errs = append(errs, fmt.Sprintf("%s: 0 hits", name))
			continue
		}
		r.mu.Lock()
		r.lastProvider = name
		r.mu.Unlock()
		if maxResults > 0 && len(hits) > maxResults {
			hits = hits[:maxResults]
		}
		return hits, name, nil
	}

	return nil, "", domain.NewError(
		domain.ErrKindTransport,
		"search.Router",
		"all search providers failed: "+strings.Join(errs, "; "),
		domain.ErrTransport,
	)
}

// Search satisfies discoverweb.SearchProvider.
func (r *Router) Search(ctx context.Context, query string, maxResults int) ([]discoverweb.SearchHit, error) {
	hits, _, err := r.SearchWithMeta(ctx, query, maxResults)
	return hits, err
}

func (r *Router) resetIfNewDayLocked(st *entryState, now time.Time) {
	today := now.Format("2006-01-02")
	if st.usageDay != today {
		st.usageDay = today
		st.usedToday = 0
	}
}

func (r *Router) recordFailure(st *entryState, err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := r.now().UTC()
	msg := strings.ToLower(err.Error())
	switch {
	case errors.Is(err, domain.ErrRegionRefused), strings.Contains(msg, "http 403"), strings.Contains(msg, "http 401"):
		st.disabledReason = "auth/region refused"
	case errors.Is(err, domain.ErrRateLimited), strings.Contains(msg, "http 429"):
		if ra := domain.RetryAfter(err); ra > 0 {
			if ra > netguard.DefaultMaxRetryAfter {
				ra = netguard.DefaultMaxRetryAfter
			}
			st.cooldownUntil = now.Add(ra)
		} else if secs, ok := parseRetryAfterSeconds(msg); ok {
			d := time.Duration(secs) * time.Second
			if d > netguard.DefaultMaxRetryAfter {
				d = netguard.DefaultMaxRetryAfter
			}
			st.cooldownUntil = now.Add(d)
		} else {
			st.cooldownUntil = now.Add(r.defaultCooldown * 2)
		}
	default:
		st.cooldownUntil = now.Add(r.defaultCooldown)
	}
}

func parseRetryAfterSeconds(msg string) (int, bool) {
	idx := strings.Index(msg, "retry-after=")
	if idx < 0 {
		return 0, false
	}
	rest := msg[idx+len("retry-after="):]
	end := 0
	for end < len(rest) && rest[end] >= '0' && rest[end] <= '9' {
		end++
	}
	if end == 0 {
		return 0, false
	}
	n, err := strconv.Atoi(rest[:end])
	if err != nil || n <= 0 {
		return 0, false
	}
	return n, true
}

// FetchPageText retrieves a page and extracts main text locally with
// go-trafilatura, falling back to Jina Reader only when enabled and local
// extraction yields too little content.
func (r *Router) FetchPageText(ctx context.Context, pageURL string) (string, string, error) {
	u, err := url.Parse(strings.TrimSpace(pageURL))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return "", "", domain.NewError(domain.ErrKindValidationFailed, "search.FetchPageText", "invalid URL", domain.ErrValidationFailed)
	}

	if err := netguard.ValidateURL(u, netguard.Options{AllowLoopback: r.allowLoopback}); err != nil {
		return "", "", fmt.Errorf("validate page URL: %w", err)
	}
	if r.httpClient == nil {
		r.httpClient = netguard.NewHTTPClient(defaultHTTPTimeout, netguard.Options{AllowLoopback: r.allowLoopback})
	}
	// Never exfiltrate private/loopback URLs or netguard-blocked targets to the remote Jina Reader service.
	isLocalTarget := netguard.IsLoopbackURL(u.String())

	rawHTML, fetchErr := r.httpGet(ctx, u.String(), map[string]string{
		"Accept": "text/html,application/xhtml+xml;q=0.9,*/*;q=0.8",
	})
	var shortText string
	if fetchErr == nil && len(rawHTML) > 0 {
		parsed, extErr := trafilatura.Extract(strings.NewReader(string(rawHTML)), trafilatura.Options{
			OriginalURL:    u,
			ExcludeTables:  false,
			IncludeLinks:   false,
			EnableFallback: true,
		})
		if extErr == nil && parsed != nil {
			txt := strings.TrimSpace(parsed.ContentText)
			if len([]rune(txt)) >= minLocalExtractRunes {
				return txt, "trafilatura", nil
			}
			shortText = txt
		}
	}

	if r.allowJinaReader && !isLocalTarget && !isJinaFallbackBlocked(fetchErr) {
		jinaURL := "https://r.jina.ai/" + u.String()
		body, jErr := r.httpGet(ctx, jinaURL, map[string]string{
			"Accept": "text/plain",
		})
		if jErr == nil {
			txt := strings.TrimSpace(string(body))
			if txt != "" {
				return txt, "jina_reader", nil
			}
		}
		if fetchErr == nil && shortText == "" {
			fetchErr = jErr
		}
	}

	if shortText != "" {
		return shortText, "trafilatura", nil
	}
	if fetchErr != nil {
		return "", "", fetchErr
	}
	return "", "empty", nil
}

func isJinaFallbackBlocked(err error) bool {
	return errors.Is(err, domain.ErrValidationFailed) ||
		errors.Is(err, domain.ErrRegionRefused) ||
		errors.Is(err, domain.ErrAntiBotBlocked) ||
		errors.Is(err, domain.ErrAuthRequired)
}

func (r *Router) httpGet(ctx context.Context, rawURL string, headers map[string]string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, fmt.Errorf("build request: %w", err)
	}
	req.Header.Set("User-Agent", "JobMate/0.1 (+local-research)")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := r.httpClient.Do(req)
	if err != nil {
		return nil, domain.NewError(domain.ErrKindTransport, "search.httpGet", "request failed", err)
	}
	if resp == nil {
		return nil, domain.NewError(domain.ErrKindTransport, "search.httpGet", "nil response", nil)
	}
	defer func() {
		if closeErr := resp.Body.Close(); closeErr != nil {
			return
		}
	}()
	if resp.StatusCode == http.StatusTooManyRequests {
		return nil, rateLimitedError("search.httpGet", resp.Header.Get("Retry-After"), r.now().UTC())
	}
	if resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusUnauthorized {
		return nil, domain.NewError(domain.ErrKindRegionRefused, "search.httpGet", fmt.Sprintf("http %d", resp.StatusCode), domain.ErrRegionRefused)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, domain.NewError(domain.ErrKindTransport, "search.httpGet", fmt.Sprintf("http %d", resp.StatusCode), nil)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read response: %w", err)
	}
	if len(body) > maxResponseBytes {
		return nil, domain.NewError(domain.ErrKindValidationFailed, "search.httpGet", "response exceeds max size", domain.ErrValidationFailed)
	}
	return body, nil
}

// JinaSearchClient queries Jina Search (https://s.jina.ai/) in JSON mode.
type JinaSearchClient struct {
	BaseURL string
	APIKey  string
	Client  *http.Client
}

func (c JinaSearchClient) Name() string { return "jina" }

func (c JinaSearchClient) Search(ctx context.Context, query string, maxResults int) ([]discoverweb.SearchHit, error) {
	hc := c.Client
	if hc == nil {
		hc = netguard.NewHTTPClient(defaultHTTPTimeout, netguard.Options{})
	}
	base := strings.TrimRight(c.BaseURL, "/")
	if base == "" {
		base = "https://s.jina.ai"
	}
	u := base + "/?q=" + url.QueryEscape(query)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, fmt.Errorf("jina request: %w", err)
	}
	req.Header.Set("Accept", "application/json")
	if strings.TrimSpace(c.APIKey) != "" {
		req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(c.APIKey))
	}
	resp, err := hc.Do(req)
	if err != nil {
		return nil, domain.NewError(domain.ErrKindTransport, "jina", "search failed", err)
	}
	if resp == nil {
		return nil, domain.NewError(domain.ErrKindTransport, "jina", "nil response", nil)
	}
	defer func() {
		if closeErr := resp.Body.Close(); closeErr != nil {
			return
		}
	}()
	if err := mapSearchHTTPStatus("jina", resp.StatusCode, resp.Header.Get("Retry-After")); err != nil {
		return nil, err
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		return nil, fmt.Errorf("jina read: %w", err)
	}
	if len(body) > maxResponseBytes {
		return nil, domain.NewError(domain.ErrKindValidationFailed, "jina", "response exceeds max size", domain.ErrValidationFailed)
	}
	var payload struct {
		Data []struct {
			Title       string `json:"title"`
			URL         string `json:"url"`
			Description string `json:"description"`
			Content     string `json:"content"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil, fmt.Errorf("jina decode: %w", err)
	}
	hits := make([]discoverweb.SearchHit, 0, len(payload.Data))
	for _, item := range payload.Data {
		snip := strings.TrimSpace(item.Description)
		if snip == "" {
			snip = strings.TrimSpace(item.Content)
		}
		hits = append(hits, discoverweb.SearchHit{
			Title:   item.Title,
			URL:     item.URL,
			Snippet: snip,
		})
		if maxResults > 0 && len(hits) >= maxResults {
			break
		}
	}
	return hits, nil
}

// HNAlgoliaClient searches Hacker News stories/comments via the free Algolia API.
type HNAlgoliaClient struct {
	BaseURL string
	Client  *http.Client
}

func (c HNAlgoliaClient) Name() string { return "hn_algolia" }

func (c HNAlgoliaClient) Search(ctx context.Context, query string, maxResults int) ([]discoverweb.SearchHit, error) {
	hc := c.Client
	if hc == nil {
		hc = netguard.NewHTTPClient(defaultHTTPTimeout, netguard.Options{})
	}
	if maxResults <= 0 {
		maxResults = 10
	}
	base := strings.TrimRight(c.BaseURL, "/")
	if base == "" {
		base = "https://hn.algolia.com"
	}
	u := base + "/api/v1/search?query=" + url.QueryEscape(query) + "&hitsPerPage=" + strconv.Itoa(maxResults)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, fmt.Errorf("hn_algolia request: %w", err)
	}
	resp, err := hc.Do(req)
	if err != nil {
		return nil, domain.NewError(domain.ErrKindTransport, "hn_algolia", "search failed", err)
	}
	if resp == nil {
		return nil, domain.NewError(domain.ErrKindTransport, "hn_algolia", "nil response", nil)
	}
	defer func() {
		if closeErr := resp.Body.Close(); closeErr != nil {
			return
		}
	}()
	if err := mapSearchHTTPStatus("hn_algolia", resp.StatusCode, resp.Header.Get("Retry-After")); err != nil {
		return nil, err
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		return nil, fmt.Errorf("hn_algolia read: %w", err)
	}
	if len(body) > maxResponseBytes {
		return nil, domain.NewError(domain.ErrKindValidationFailed, "hn_algolia", "response exceeds max size", domain.ErrValidationFailed)
	}
	var payload struct {
		Hits []struct {
			Title       string `json:"title"`
			StoryTitle  string `json:"story_title"`
			URL         string `json:"url"`
			ObjectID    string `json:"objectID"`
			CommentText string `json:"comment_text"`
			StoryText   string `json:"story_text"`
		} `json:"hits"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil, fmt.Errorf("hn_algolia decode: %w", err)
	}
	hits := make([]discoverweb.SearchHit, 0, len(payload.Hits))
	for _, h := range payload.Hits {
		title := strings.TrimSpace(h.Title)
		if title == "" {
			title = strings.TrimSpace(h.StoryTitle)
		}
		target := strings.TrimSpace(h.URL)
		if target == "" && h.ObjectID != "" {
			target = "https://news.ycombinator.com/item?id=" + h.ObjectID
		}
		snip := strings.TrimSpace(h.CommentText)
		if snip == "" {
			snip = strings.TrimSpace(h.StoryText)
		}
		snip = stripSimpleHTML(snip)
		hits = append(hits, discoverweb.SearchHit{
			Title:   title,
			URL:     target,
			Snippet: snip,
		})
	}
	return hits, nil
}

func stripSimpleHTML(s string) string {
	if s == "" || (!strings.ContainsRune(s, '<') && !strings.ContainsRune(s, '&')) {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	inTag := false
	for _, r := range s {
		switch r {
		case '<':
			inTag = true
		case '>':
			if inTag {
				inTag = false
				b.WriteByte(' ')
			}
		default:
			if !inTag {
				b.WriteRune(r)
			}
		}
	}
	out := b.String()
	repl := strings.NewReplacer("&#x2F;", "/", "&#x27;", "'", "&amp;", "&", "&lt;", "<", "&gt;", ">", "&quot;", "\"")
	return strings.Join(strings.Fields(repl.Replace(out)), " ")
}

func mapSearchHTTPStatus(provider string, status int, retryAfter string) error {
	switch status {
	case http.StatusOK:
		return nil
	case http.StatusTooManyRequests:
		return rateLimitedError(provider, retryAfter, time.Now().UTC())
	case http.StatusForbidden, http.StatusUnauthorized:
		return domain.NewError(domain.ErrKindRegionRefused, provider, fmt.Sprintf("http %d", status), domain.ErrRegionRefused)
	default:
		return domain.NewError(domain.ErrKindTransport, provider, fmt.Sprintf("http %d", status), nil)
	}
}

func rateLimitedError(op, retryAfter string, now time.Time) error {
	d := netguard.ParseRetryAfter(retryAfter, now, netguard.DefaultMaxRetryAfter)
	msg := "http 429"
	if d > 0 {
		msg = fmt.Sprintf("http 429 retry-after=%d", int(d.Seconds()))
	}
	return domain.NewError(domain.ErrKindRateLimited, op, msg, domain.ErrRateLimited).WithRetryAfter(d)
}

var _ discoverweb.SearchProvider = (*Router)(nil)
var _ discoverweb.SearchProvider = JinaSearchClient{}
var _ discoverweb.SearchProvider = HNAlgoliaClient{}
