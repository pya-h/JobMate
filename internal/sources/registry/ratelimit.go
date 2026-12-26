package registry

import (
	"context"
	"fmt"
	"math/rand/v2"
	"strings"
	"sync"
	"time"
)

// HostRateLimiter enforces polite per-host minimum spacing with jitter and
// respects context cancellation while waiting.
type HostRateLimiter struct {
	mu          sync.Mutex
	minInterval time.Duration
	jitterMax   time.Duration
	nextAllowed map[string]time.Time
	now         func() time.Time
}

// NewHostRateLimiter constructs a per-host rate limiter.
func NewHostRateLimiter(minInterval, jitterMax time.Duration) *HostRateLimiter {
	if minInterval < 0 {
		minInterval = 0
	}
	if jitterMax < 0 {
		jitterMax = 0
	}
	return &HostRateLimiter{
		minInterval: minInterval,
		jitterMax:   jitterMax,
		nextAllowed: make(map[string]time.Time),
		now:         time.Now,
	}
}

// Wait blocks until the caller may issue the next request to host.
func (l *HostRateLimiter) Wait(ctx context.Context, host string) error {
	if l == nil {
		return nil
	}
	h := strings.ToLower(strings.TrimSpace(host))
	if h == "" || (l.minInterval == 0 && l.jitterMax == 0) {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("rate limit context: %w", err)
		}
		return nil
	}

	var jitter time.Duration
	if l.jitterMax > 0 {
		jitter = time.Duration(rand.Int64N(int64(l.jitterMax) + 1)) //nolint:gosec // polite jitter only
	}
	step := l.minInterval + jitter

	l.mu.Lock()
	now := l.now()
	target := l.nextAllowed[h]
	if target.Before(now) {
		target = now
	}
	wait := target.Sub(now)
	l.nextAllowed[h] = target.Add(step)
	l.mu.Unlock()

	if wait <= 0 {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("rate limit context: %w", err)
		}
		return nil
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return fmt.Errorf("rate limit wait: %w", ctx.Err())
	case <-timer.C:
		return nil
	}
}
