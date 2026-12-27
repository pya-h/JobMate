package netguard

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/pya-h/JobMate/internal/domain"
)

const (
	// DefaultMaxRedirects bounds HTTP redirect chains across scrapers and fetchers.
	DefaultMaxRedirects = 10
	// DefaultMaxRetryAfter caps parsed Retry-After values so a bad header cannot
	// park a healthy host or overflow time.Duration.
	DefaultMaxRetryAfter = 1 * time.Hour
)

// Options configures SafeTransport and redirect checking.
type Options struct {
	AllowLoopback bool
	AllowPrivate  bool
	MaxRedirects  int
	DialTimeout   time.Duration
}

// NewHTTPClient returns an HTTP client whose dialer and redirect hook block
// private/loopback/link-local/metadata IPs unless explicitly opted in.
func NewHTTPClient(timeout time.Duration, opts Options) *http.Client {
	if opts.DialTimeout <= 0 {
		opts.DialTimeout = 10 * time.Second
	}
	if opts.MaxRedirects <= 0 {
		opts.MaxRedirects = DefaultMaxRedirects
	}
	baseTransport, ok := http.DefaultTransport.(*http.Transport)
	if !ok {
		baseTransport = &http.Transport{}
	}
	base := baseTransport.Clone()
	base.DialContext = SafeDialContext(opts)
	return &http.Client{
		Timeout:   timeout,
		Transport: base,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= opts.MaxRedirects {
				return fmt.Errorf("stopped after %d redirects", opts.MaxRedirects)
			}
			if err := ValidateURL(req.URL, opts); err != nil {
				return err
			}
			// Strip sensitive custom headers when redirecting across hosts.
			if len(via) > 0 && !strings.EqualFold(via[len(via)-1].URL.Hostname(), req.URL.Hostname()) {
				req.Header.Del("Authorization")
				req.Header.Del("PRIVATE-TOKEN")
				req.Header.Del("Cookie")
			}
			return nil
		},
	}
}

// ValidateURL checks scheme and blocks literal disallowed IPs before dialing.
func ValidateURL(u *url.URL, opts Options) error {
	if u == nil {
		return domain.NewError(domain.ErrKindValidationFailed, "netguard.ValidateURL", "empty URL", domain.ErrValidationFailed)
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return domain.NewError(domain.ErrKindValidationFailed, "netguard.ValidateURL", fmt.Sprintf("unsupported scheme %q", u.Scheme), domain.ErrValidationFailed)
	}
	host := strings.TrimSpace(u.Hostname())
	if host == "" {
		return domain.NewError(domain.ErrKindValidationFailed, "netguard.ValidateURL", "empty host", domain.ErrValidationFailed)
	}
	if !opts.AllowLoopback && strings.EqualFold(host, "localhost") {
		return domain.NewError(domain.ErrKindValidationFailed, "netguard.ValidateURL", "loopback host blocked", domain.ErrValidationFailed)
	}
	if addr, err := netip.ParseAddr(host); err == nil {
		if err := CheckAddr(addr, opts); err != nil {
			return err
		}
	}
	return nil
}

// SafeDialContext resolves DNS and checks every resolved IP before opening a TCP socket,
// defeating DNS-rebinding bypasses against literal-IP URL checks.
func SafeDialContext(opts Options) func(ctx context.Context, network, addr string) (net.Conn, error) {
	dialer := &net.Dialer{
		Timeout:   opts.DialTimeout,
		KeepAlive: 30 * time.Second,
	}
	if opts.AllowLoopback && opts.AllowPrivate {
		return dialer.DialContext
	}
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(addr)
		if err != nil {
			return nil, fmt.Errorf("split host port: %w", err)
		}
		if ip, parseErr := netip.ParseAddr(host); parseErr == nil {
			if err := CheckAddr(ip, opts); err != nil {
				return nil, err
			}
			return dialer.DialContext(ctx, network, addr)
		}
		ips, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
		if err != nil {
			return nil, fmt.Errorf("resolve host %q: %w", host, err)
		}
		if len(ips) == 0 {
			return nil, domain.NewError(domain.ErrKindTransport, "netguard.SafeDialContext", fmt.Sprintf("no addresses for %q", host), domain.ErrTransport)
		}
		for _, ip := range ips {
			if err := CheckAddr(ip, opts); err != nil {
				return nil, err
			}
		}
		// Connect to the first validated literal IP so a second DNS lookup cannot rebind.
		var lastErr error
		for _, ip := range ips {
			conn, dErr := dialer.DialContext(ctx, network, net.JoinHostPort(ip.Unmap().String(), port))
			if dErr == nil {
				return conn, nil
			}
			lastErr = dErr
		}
		return nil, fmt.Errorf("dial %q failed: %w", host, lastErr)
	}
}

// CheckAddr enforces IP-range policy against metadata, link-local, multicast,
// unspecified, loopback, and private addresses.
func CheckAddr(addr netip.Addr, opts Options) error {
	ip := addr.Unmap()
	if ip.IsUnspecified() || ip.IsMulticast() || ip.IsLinkLocalMulticast() || ip.IsLinkLocalUnicast() {
		return domain.NewError(domain.ErrKindValidationFailed, "netguard.CheckAddr", fmt.Sprintf("disallowed target address %s", ip), domain.ErrValidationFailed)
	}
	if ip.IsLoopback() && !opts.AllowLoopback {
		return domain.NewError(domain.ErrKindValidationFailed, "netguard.CheckAddr", fmt.Sprintf("loopback address %s blocked", ip), domain.ErrValidationFailed)
	}
	if ip.IsPrivate() && !opts.AllowPrivate {
		return domain.NewError(domain.ErrKindValidationFailed, "netguard.CheckAddr", fmt.Sprintf("private address %s blocked", ip), domain.ErrValidationFailed)
	}
	return nil
}

// IsLoopbackURL reports whether rawURL targets localhost, 127.0.0.1, or ::1.
func IsLoopbackURL(rawURL string) bool {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return false
	}
	host := strings.ToLower(u.Hostname())
	if host == "localhost" {
		return true
	}
	addr, err := netip.ParseAddr(host)
	return err == nil && addr.Unmap().IsLoopback()
}

// ParseRetryAfter parses RFC 7231 integer-second or HTTP-date Retry-After headers
// relative to now, rounding positive sub-second delays up to 1s and clamping to maxCap.
func ParseRetryAfter(headerVal string, now time.Time, maxCap time.Duration) time.Duration {
	raw := strings.TrimSpace(headerVal)
	if raw == "" {
		return 0
	}
	if maxCap <= 0 {
		maxCap = DefaultMaxRetryAfter
	}
	var d time.Duration
	if secs, err := strconv.Atoi(raw); err == nil {
		if secs <= 0 {
			return 0
		}
		d = time.Duration(secs) * time.Second
	} else if t, err := http.ParseTime(raw); err == nil {
		if now.IsZero() {
			now = time.Now().UTC()
		}
		delta := t.Sub(now)
		if delta <= 0 {
			return 0
		}
		// Round positive sub-second deltas up so callers never retry immediately in a tight loop.
		if delta < time.Second {
			d = time.Second
		} else {
			d = delta.Round(time.Second)
		}
	} else {
		return 0
	}
	if d > maxCap {
		return maxCap
	}
	return d
}

// StatusError maps non-2xx HTTP responses to typed domain errors carrying Retry-After.
func StatusError(op, label string, resp *http.Response, now time.Time) error {
	if resp == nil {
		return domain.NewError(domain.ErrKindTransport, op, label, domain.ErrTransport)
	}
	msg := fmt.Sprintf("%s: http %d", label, resp.StatusCode)
	switch resp.StatusCode {
	case http.StatusNotFound, http.StatusGone:
		return domain.NewError(domain.ErrKindNotFound, op, msg, domain.ErrNotFound)
	case http.StatusUnauthorized:
		return domain.NewError(domain.ErrKindAuthRequired, op, msg, domain.ErrAuthRequired)
	case http.StatusForbidden:
		return domain.NewError(domain.ErrKindAntiBotBlocked, op, msg, domain.ErrAntiBotBlocked)
	case http.StatusTooManyRequests:
		ra := ParseRetryAfter(resp.Header.Get("Retry-After"), now, DefaultMaxRetryAfter)
		return domain.NewError(domain.ErrKindRateLimited, op, msg, domain.ErrRateLimited).WithRetryAfter(ra)
	default:
		return domain.NewError(domain.ErrKindTransport, op, msg, domain.ErrTransport)
	}
}
