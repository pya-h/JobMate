package netguard

import (
	"context"
	"net/http"
	"net/netip"
	"net/url"
	"testing"
	"time"

	"github.com/pya-h/JobMate/internal/domain"
)

func TestCheckAddrAndValidateURL(t *testing.T) {
	t.Parallel()
	blocked := []string{
		"127.0.0.1", "::1", "10.0.0.5", "172.16.0.1", "192.168.1.1",
		"169.254.169.254", "0.0.0.0", "224.0.0.1", "::ffff:127.0.0.1",
	}
	for _, s := range blocked {
		if err := CheckAddr(netip.MustParseAddr(s), Options{}); err == nil {
			t.Errorf("expected %s to be blocked", s)
		}
	}
	if err := CheckAddr(netip.MustParseAddr("127.0.0.1"), Options{AllowLoopback: true}); err != nil {
		t.Errorf("expected loopback allowed when opted in: %v", err)
	}
	if err := CheckAddr(netip.MustParseAddr("93.184.216.34"), Options{}); err != nil {
		t.Errorf("expected public IP allowed: %v", err)
	}
	for _, raw := range []string{"file:///etc/passwd", "http://localhost:7420/", "http://169.254.169.254/latest/meta-data/"} {
		u, _ := url.Parse(raw)
		if err := ValidateURL(u, Options{}); err == nil {
			t.Errorf("expected URL %s to be blocked", raw)
		}
	}
	// Dialing literal loopback must fail fast without touching the network.
	dial := SafeDialContext(Options{})
	if _, err := dial(context.Background(), "tcp", "127.0.0.1:1"); err == nil {
		t.Fatal("expected SafeDialContext to block 127.0.0.1")
	}
}

func TestParseRetryAfterAndStatusError(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)
	if got := ParseRetryAfter("42", now, time.Hour); got != 42*time.Second {
		t.Fatalf("int seconds = %v, want 42s", got)
	}
	if got := ParseRetryAfter("999999", now, 5*time.Minute); got != 5*time.Minute {
		t.Fatalf("cap = %v, want 5m", got)
	}
	httpDate := now.Add(15 * time.Second).Format(http.TimeFormat)
	if got := ParseRetryAfter(httpDate, now, time.Hour); got != 15*time.Second {
		t.Fatalf("http-date = %v, want 15s", got)
	}
	if got := ParseRetryAfter(now.Add(400*time.Millisecond).Format(http.TimeFormat), now, time.Hour); got != 0 {
		t.Fatalf("past truncated http-date = %v, want 0", got)
	}
	resp := &http.Response{
		StatusCode: http.StatusTooManyRequests,
		Header:     http.Header{"Retry-After": []string{"17"}},
	}
	err := StatusError("test.op", "svc", resp, now)
	if !domain.IsKind(err, domain.ErrKindRateLimited) || domain.RetryAfter(err) != 17*time.Second {
		t.Fatalf("unexpected StatusError: %v retry=%v", err, domain.RetryAfter(err))
	}
}
