package registry

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/pya-h/JobMate/internal/domain"
	"github.com/pya-h/JobMate/internal/netguard"
)

const (
	DefaultUserAgent     = "JobMate/0.1 (+https://github.com/pya-h/JobMate)"
	MaxResponseBodyBytes = 10 * 1024 * 1024
	maxRedirects         = 8
)

var antiBotMarkers = []string{
	"cf-browser-verification",
	"attention required! | cloudflare",
	"just a moment...",
	"g-recaptcha",
	"hcaptcha",
	"turnstile",
}

// ClientOptions configures the shared polite HTTP client for source polling.
type ClientOptions struct {
	HTTPClient    *http.Client
	UserAgent     string
	RespectRobots bool
	MinInterval   time.Duration
	JitterMax     time.Duration
	Timeout       time.Duration
}

// HTTPResponse captures a conditional GET/POST response.
type HTTPResponse struct {
	StatusCode   int
	NotModified  bool
	Body         []byte
	ETag         string
	LastModified string
	ContentType  string
	FinalURL     string
}

// Client enforces conditional headers, per-host jittered rate limiting,
// robots.txt compliance, body size caps, and typed status error mapping.
type Client struct {
	httpClient    *http.Client
	userAgent     string
	respectRobots bool
	limiter       *HostRateLimiter
	robots        *RobotsChecker
	timeout       time.Duration
}

// NewClient constructs a polite HTTP Client.
func NewClient(opts ClientOptions) *Client {
	ua := opts.UserAgent
	if ua == "" {
		ua = DefaultUserAgent
	}
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	hc := opts.HTTPClient
	var robots *RobotsChecker
	if hc == nil {
		safe := netguard.NewHTTPClient(timeout, netguard.Options{MaxRedirects: maxRedirects})
		if opts.RespectRobots {
			// Use a dedicated client without the robots redirect hook to avoid recursive /robots.txt checks.
			robotsClient := netguard.NewHTTPClient(10*time.Second, netguard.Options{MaxRedirects: 4})
			robots = NewRobotsChecker(robotsClient, ua)
			origCheck := safe.CheckRedirect
			safe.CheckRedirect = func(req *http.Request, via []*http.Request) error {
				if err := origCheck(req, via); err != nil {
					return err
				}
				allowed, _, unavailable := robots.AllowedWithStatus(req.Context(), req.URL.String())
				if unavailable {
					return domain.NewError(domain.ErrKindTransport, "registry.Client", "robots.txt temporarily unavailable for redirect: "+req.URL.String(), ErrRobotsUnavailable)
				}
				if !allowed {
					return domain.NewError(domain.ErrKindAntiBotBlocked, "registry.Client", "redirect disallowed by robots.txt: "+req.URL.String(), ErrRobotsDisallowed)
				}
				return nil
			}
		}
		hc = safe
	} else if opts.RespectRobots {
		robots = NewRobotsChecker(hc, ua)
	}
	return &Client{
		httpClient:    hc,
		userAgent:     ua,
		respectRobots: opts.RespectRobots,
		limiter:       NewHostRateLimiter(opts.MinInterval, opts.JitterMax),
		robots:        robots,
		timeout:       timeout,
	}
}

// RespectsRobots reports whether robots.txt enforcement is enabled.
func (c *Client) RespectsRobots() bool {
	return c != nil && c.respectRobots
}

// CheckRobots verifies robots.txt for rawURL when enabled.
func (c *Client) CheckRobots(ctx context.Context, rawURL string) bool {
	if c == nil || !c.respectRobots || c.robots == nil {
		return true
	}
	allowed, _ := c.robots.Allowed(ctx, rawURL)
	return allowed
}

// Get performs a conditional HTTP GET with polite rate limiting.
func (c *Client) Get(ctx context.Context, target, accept, etag, lastModified string) (HTTPResponse, error) {
	return c.do(ctx, http.MethodGet, target, accept, "", nil, etag, lastModified)
}

// PostJSON performs an HTTP POST with JSON payload and polite rate limiting.
func (c *Client) PostJSON(ctx context.Context, target string, payload []byte) (HTTPResponse, error) {
	return c.do(ctx, http.MethodPost, target, "application/json, */*;q=0.5", "application/json", payload, "", "")
}

func (c *Client) do(ctx context.Context, method, target, accept, contentType string, payload []byte, etag, lastModified string) (HTTPResponse, error) {
	var crawlFloor time.Duration
	if c.respectRobots && c.robots != nil {
		robotsCtx, cancelRobots := context.WithTimeout(ctx, 10*time.Second)
		allowed, crawlDelay, unavailable := c.robots.AllowedWithStatus(robotsCtx, target)
		cancelRobots()
		if unavailable {
			return HTTPResponse{}, domain.NewError(domain.ErrKindTransport, "registry.Client", "robots.txt temporarily unavailable: "+target, ErrRobotsUnavailable)
		}
		if !allowed {
			return HTTPResponse{}, domain.NewError(domain.ErrKindAntiBotBlocked, "registry.Client", "disallowed by robots.txt: "+target, ErrRobotsDisallowed)
		}
		if crawlDelay > 0 {
			if crawlDelay > 5*time.Second {
				crawlDelay = 5 * time.Second
			}
			crawlFloor = crawlDelay
		}
	}
	// Wait on per-host rate limiter before starting the per-request HTTP timeout.
	if err := c.limiter.WaitWithFloor(ctx, HostOf(target), crawlFloor); err != nil {
		return HTTPResponse{}, fmt.Errorf("rate limit wait: %w", err)
	}

	out, err := c.doOnce(ctx, method, target, accept, contentType, payload, etag, lastModified)
	if err != nil && shouldRetryOnce(ctx, out.StatusCode, err) {
		backoff := 500 * time.Millisecond
		if out.StatusCode == http.StatusTooManyRequests || out.StatusCode == http.StatusServiceUnavailable {
			if d := domain.RetryAfter(err); d > 0 && d <= 5*time.Second {
				backoff = d
			} else if d > 5*time.Second {
				return out, err
			}
		}
		t := time.NewTimer(backoff)
		select {
		case <-ctx.Done():
			t.Stop()
			return out, err
		case <-t.C:
		}
		return c.doOnce(ctx, method, target, accept, contentType, payload, etag, lastModified)
	}
	return out, err
}

func shouldRetryOnce(ctx context.Context, statusCode int, err error) bool {
	if ctx.Err() != nil {
		return false
	}
	if statusCode >= 500 && statusCode <= 599 {
		return true
	}
	if statusCode == http.StatusTooManyRequests {
		d := domain.RetryAfter(err)
		return d <= 5*time.Second
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "eof") || strings.Contains(msg, "connection reset")
}

func (c *Client) doOnce(ctx context.Context, method, target, accept, contentType string, payload []byte, etag, lastModified string) (HTTPResponse, error) {
	reqCtx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()

	var bodyReader io.Reader
	if len(payload) > 0 {
		bodyReader = bytes.NewReader(payload)
	}
	req, err := http.NewRequestWithContext(reqCtx, method, target, bodyReader)
	if err != nil {
		return HTTPResponse{}, domain.NewError(domain.ErrKindValidationFailed, "registry.Client", "build request: "+target, err)
	}
	req.Header.Set("User-Agent", c.userAgent)
	if accept != "" {
		req.Header.Set("Accept", accept)
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	if method == http.MethodGet {
		if etag != "" {
			req.Header.Set("If-None-Match", etag)
		}
		if lastModified != "" {
			req.Header.Set("If-Modified-Since", lastModified)
		}
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return HTTPResponse{}, domain.NewError(domain.ErrKindTransport, "registry.Client", "http request failed: "+target, err)
	}
	if resp == nil {
		return HTTPResponse{}, domain.NewError(domain.ErrKindTransport, "registry.Client", "nil http response: "+target, nil)
	}
	defer func() {
		if closeErr := resp.Body.Close(); closeErr != nil {
			return
		}
	}()

	out := HTTPResponse{
		StatusCode:   resp.StatusCode,
		ETag:         strings.TrimSpace(resp.Header.Get("ETag")),
		LastModified: strings.TrimSpace(resp.Header.Get("Last-Modified")),
		ContentType:  strings.TrimSpace(resp.Header.Get("Content-Type")),
	}
	if resp.Request != nil && resp.Request.URL != nil {
		out.FinalURL = resp.Request.URL.String()
	}
	if resp.StatusCode == http.StatusNotModified {
		out.NotModified = true
		return out, nil
	}

	data, err := io.ReadAll(io.LimitReader(resp.Body, MaxResponseBodyBytes+1))
	if err != nil {
		return out, domain.NewError(domain.ErrKindTransport, "registry.Client", "read body: "+target, err)
	}
	if len(data) > MaxResponseBodyBytes {
		return out, domain.NewError(domain.ErrKindValidationFailed, "registry.Client", "response exceeded size cap", nil)
	}
	out.Body = data

	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return out, nil
	}
	return out, classifyStatus(resp.StatusCode, resp.Header, target, data)
}

func classifyStatus(code int, hdr http.Header, target string, body []byte) error {
	switch code {
	case http.StatusNotFound, http.StatusGone:
		return domain.NewError(domain.ErrKindNotFound, "registry.Client", fmt.Sprintf("http %d: %s", code, target), nil)
	case http.StatusTooManyRequests:
		return domain.NewError(domain.ErrKindRateLimited, "registry.Client", fmt.Sprintf("http 429: %s", target), nil).
			WithRetryAfter(parseRetryAfter(hdr.Get("Retry-After")))
	case http.StatusUnauthorized:
		return domain.NewError(domain.ErrKindAuthRequired, "registry.Client", fmt.Sprintf("http 401: %s", target), nil)
	case http.StatusForbidden:
		lower := strings.ToLower(string(body))
		for _, m := range antiBotMarkers {
			if strings.Contains(lower, m) {
				return domain.NewError(domain.ErrKindAntiBotBlocked, "registry.Client", fmt.Sprintf("http 403 anti-bot challenge: %s", target), nil)
			}
		}
		return domain.NewError(domain.ErrKindAuthRequired, "registry.Client", fmt.Sprintf("http 403: %s", target), nil)
	default:
		return domain.NewError(domain.ErrKindTransport, "registry.Client", fmt.Sprintf("http %d: %s", code, target), nil)
	}
}

func parseRetryAfter(raw string) time.Duration {
	return netguard.ParseRetryAfter(raw, time.Now().UTC(), netguard.DefaultMaxRetryAfter)
}
