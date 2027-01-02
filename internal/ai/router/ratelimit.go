package router

import (
	"strings"
	"sync"
	"time"

	"github.com/pya-h/JobMate/internal/ai/provider"
)

// ProviderLimits captures conservative free-tier RPM/RPD/TPM ceilings per provider.
// A zero field means no known proactive cap for that dimension.
type ProviderLimits struct {
	RPM           int
	RPD           int
	TPM           int
	ContextTokens int
}

var defaultProviderLimits = map[string]ProviderLimits{
	"groq":          {RPM: 10, RPD: 100, TPM: 8000, ContextTokens: 131072},
	"openrouter":    {RPM: 20, RPD: 50, TPM: 0, ContextTokens: 131072},
	"cloudflare":    {RPM: 30, RPD: 0, TPM: 0, ContextTokens: 128000},
	"gemini":        {RPM: 15, RPD: 500, TPM: 250000, ContextTokens: 1048576},
	"opencode":      {RPM: 15, RPD: 0, TPM: 0, ContextTokens: 128000},
	"github_models": {RPM: 15, RPD: 150, TPM: 0, ContextTokens: 128000},
	"nvidia":        {RPM: 30, RPD: 0, TPM: 0, ContextTokens: 128000},
}

// LimitsForProvider returns conservative proactive limits for cloud providers
// and unlimited limits for local providers.
func LimitsForProvider(provName string, isLocal bool) ProviderLimits {
	if isLocal {
		return ProviderLimits{}
	}
	return defaultProviderLimits[strings.ToLower(strings.TrimSpace(provName))]
}

// HasSharedFreeLimit reports whether a provider enforces account-wide or strict
// shared free-tier rate limits where failing over to a second model on the same
// provider would only burn quota or trigger repeated 429s.
func HasSharedFreeLimit(provName string) bool {
	switch strings.ToLower(strings.TrimSpace(provName)) {
	case "openrouter", "cloudflare", "opencode", "groq", "gemini", "github_models":
		return true
	default:
		return false
	}
}

// EstimateRequestTokens approximates prompt + output tokens (~4 chars/token).
func EstimateRequestTokens(req provider.GenerateRequest) int {
	chars := len(req.System) + len(req.Prompt) + len(req.JSONSchema)
	est := (chars+3)/4 + req.MaxTokens
	if est < 64 {
		return 64
	}
	return est
}

// TokenBucket enforces thread-safe per-provider RPM, RPD, and TPM windows.
type TokenBucket struct {
	mu      sync.Mutex
	limits  ProviderLimits
	minSlot time.Time
	daySlot string
	minReqs int
	dayReqs int
	minToks int
}

// NewTokenBucket creates a bucket initialized at now.
func NewTokenBucket(limits ProviderLimits, now time.Time) *TokenBucket {
	return &TokenBucket{
		limits:  limits,
		minSlot: now.UTC().Truncate(time.Minute),
		daySlot: now.UTC().Format("2006-01-02"),
	}
}

func (b *TokenBucket) rollLocked(now time.Time) {
	u := now.UTC()
	m := u.Truncate(time.Minute)
	if !m.Equal(b.minSlot) {
		b.minSlot = m
		b.minReqs = 0
		b.minToks = 0
	}
	d := u.Format("2006-01-02")
	if d != b.daySlot {
		b.daySlot = d
		b.dayReqs = 0
	}
}

// Reservation records the minute/day bucket windows active when TryReserve
// succeeded so RecordActual and Refund never corrupt a rolled-over window.
type Reservation struct {
	minSlot time.Time
	daySlot string
}

// TryReserve atomically reserves one request and estTokens.
// On rejection:
//   - wait > 0: caller may sleep for wait and retry in the next window
//   - wait < 0: request cannot fit (exceeds TPM or RPD exhausted); skip provider
func (b *TokenBucket) TryReserve(now time.Time, estTokens int) (wait time.Duration, reason string, ok bool) {
	_, wait, reason, ok = b.TryReserveSlot(now, estTokens)
	return wait, reason, ok
}

// TryReserveSlot is like TryReserve and returns the Reservation window handle.
func (b *TokenBucket) TryReserveSlot(now time.Time, estTokens int) (res Reservation, wait time.Duration, reason string, ok bool) {
	if b == nil {
		return Reservation{}, 0, "", true
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.rollLocked(now)

	if b.limits.RPD > 0 && b.dayReqs >= b.limits.RPD {
		return Reservation{}, -1, "daily request limit reached", false
	}
	if b.limits.TPM > 0 && estTokens > b.limits.TPM {
		return Reservation{}, -1, "request exceeds provider TPM limit", false
	}
	var maxWait time.Duration
	if b.limits.RPM > 0 && b.minReqs >= b.limits.RPM {
		w := secondsUntilNextMinute(now)
		if w > maxWait {
			maxWait = w
			reason = "RPM window full"
		}
	}
	if b.limits.TPM > 0 && b.minToks+estTokens > b.limits.TPM {
		w := secondsUntilNextMinute(now)
		if w > maxWait {
			maxWait = w
			reason = "TPM window full"
		}
	}
	if maxWait > 0 {
		return Reservation{}, maxWait, reason, false
	}
	b.minReqs++
	b.dayReqs++
	b.minToks += estTokens
	return Reservation{minSlot: b.minSlot, daySlot: b.daySlot}, 0, "", true
}

// RecordActual reconciles the minute token counter once actual usage is known.
func (b *TokenBucket) RecordActual(now time.Time, actualTokens, estTokens int) {
	b.RecordActualSlot(now, Reservation{}, actualTokens, estTokens)
}

// RecordActualSlot reconciles the minute token counter only when still within
// the reserved minute window.
func (b *TokenBucket) RecordActualSlot(now time.Time, res Reservation, actualTokens, estTokens int) {
	if b == nil || actualTokens <= 0 {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.rollLocked(now)
	if !res.minSlot.IsZero() && !b.minSlot.Equal(res.minSlot) {
		return
	}
	diff := actualTokens - estTokens
	if b.minToks+diff < 0 {
		b.minToks = 0
		return
	}
	b.minToks += diff
}

// Refund returns reserved tokens and (when the call never consumed quota) the request slot.
func (b *TokenBucket) Refund(now time.Time, estTokens int, refundRequest bool) {
	b.RefundSlot(now, Reservation{}, estTokens, refundRequest)
}

// RefundSlot returns reserved tokens/request slots only within the matching
// minute/day window so cross-boundary failures never skew the next window.
func (b *TokenBucket) RefundSlot(now time.Time, res Reservation, estTokens int, refundRequest bool) {
	if b == nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.rollLocked(now)
	sameMin := res.minSlot.IsZero() || b.minSlot.Equal(res.minSlot)
	sameDay := res.daySlot == "" || b.daySlot == res.daySlot
	if sameMin {
		if b.minToks >= estTokens {
			b.minToks -= estTokens
		} else {
			b.minToks = 0
		}
	}
	if refundRequest {
		if sameMin && b.minReqs > 0 {
			b.minReqs--
		}
		if sameDay && b.dayReqs > 0 {
			b.dayReqs--
		}
	}
}

func secondsUntilNextMinute(now time.Time) time.Duration {
	u := now.UTC()
	next := u.Truncate(time.Minute).Add(time.Minute)
	d := next.Sub(u)
	if d <= 0 {
		return time.Second
	}
	return d
}
