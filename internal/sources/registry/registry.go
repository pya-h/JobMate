// Package registry manages job source definitions, EWMA health scoring,
// adaptive poll intervals, dead-source pruning, per-host polite rate limiting,
// and robots.txt enforcement.
package registry

import (
	"encoding/json"
	"errors"
	"math"
	"net"
	"net/url"
	"strings"
	"time"

	"github.com/pya-h/JobMate/internal/domain"
	"github.com/pya-h/JobMate/internal/ports"
)

// ErrRobotsDisallowed signals an explicit robots.txt block so health updates
// pause the source politely without relying on error string matching.
var ErrRobotsDisallowed = errors.New("disallowed by robots.txt")

// ErrRobotsUnavailable signals a transient robots.txt fetch failure (network
// error or 5xx) so callers skip the fetch without permanently pausing the source.
var ErrRobotsUnavailable = errors.New("robots.txt temporarily unavailable")

const (
	StatusActive = "active"
	StatusPaused = "paused"
	StatusPruned = "pruned"

	OriginSeed         = "seed"
	OriginSnowball     = "snowball"
	OriginUser         = "user"
	OriginWebDiscovery = "web_discovery"
	OriginPack         = "pack"

	DefaultBaseIntervalS = 12 * 3600 // 12h
	MinIntervalS         = 1 * 3600  // 1h
	MaxIntervalS         = 48 * 3600 // 48h
	DefaultEWMAAlpha     = 0.35
	ZeroYieldBackoffRun  = 5
)

// SelectorCache stores validated Type-C CSS selectors and drift metadata.
type SelectorCache struct {
	CardSelector     string     `json:"card_selector,omitempty"`
	TitleSelector    string     `json:"title_selector,omitempty"`
	LinkSelector     string     `json:"link_selector,omitempty"`
	CompanySelector  string     `json:"company_selector,omitempty"`
	LocationSelector string     `json:"location_selector,omitempty"`
	ZeroYieldStreak  int        `json:"zero_yield_streak,omitempty"`
	AvgFillRate      float64    `json:"avg_fill_rate,omitempty"`
	LastRepairAt     *time.Time `json:"last_repair_at,omitempty"`
	Attribution      string     `json:"attribution,omitempty"`
}

// Source is the in-memory view of a persisted source record.
type Source struct {
	ID               string
	Name             string
	Origin           string
	DiscoveredVia    string
	Adapter          string
	EndpointURL      string
	Selectors        SelectorCache
	RefreshIntervalS int
	ETag             string
	LastModified     string
	LastPolledAt     *time.Time
	HealthScore      float64
	FailureCount     int
	Status           string
}

func FromRecord(rec ports.SourceRecord) Source {
	var sel SelectorCache
	if len(rec.SelectorCache) > 0 && string(rec.SelectorCache) != "null" {
		if err := json.Unmarshal(rec.SelectorCache, &sel); err != nil {
			sel = SelectorCache{}
		}
	}
	interval := rec.RefreshIntervalS
	if interval <= 0 {
		interval = DefaultBaseIntervalS
	}
	status := rec.Status
	if status == "" {
		status = StatusActive
	}
	origin := rec.Origin
	if origin == "" {
		origin = OriginSeed
	}
	return Source{
		ID:               rec.ID,
		Name:             rec.Name,
		Origin:           origin,
		DiscoveredVia:    rec.DiscoveredVia,
		Adapter:          strings.ToLower(strings.TrimSpace(rec.Adapter)),
		EndpointURL:      strings.TrimSpace(rec.EndpointURL),
		Selectors:        sel,
		RefreshIntervalS: interval,
		ETag:             rec.ETag,
		LastModified:     rec.LastModified,
		LastPolledAt:     rec.LastPolledAt,
		HealthScore:      rec.HealthScore,
		FailureCount:     rec.FailureCount,
		Status:           status,
	}
}

func (s Source) ToRecord() ports.SourceRecord {
	selBytes, err := json.Marshal(s.Selectors)
	if err != nil {
		selBytes = []byte("{}")
	}
	interval := s.RefreshIntervalS
	if interval <= 0 {
		interval = DefaultBaseIntervalS
	}
	status := s.Status
	if status == "" {
		status = StatusActive
	}
	origin := s.Origin
	if origin == "" {
		origin = OriginSeed
	}
	return ports.SourceRecord{
		ID:               s.ID,
		Name:             s.Name,
		Origin:           origin,
		DiscoveredVia:    s.DiscoveredVia,
		Adapter:          strings.ToLower(strings.TrimSpace(s.Adapter)),
		EndpointURL:      strings.TrimSpace(s.EndpointURL),
		SelectorCache:    json.RawMessage(selBytes),
		RefreshIntervalS: interval,
		ETag:             s.ETag,
		LastModified:     s.LastModified,
		LastPolledAt:     s.LastPolledAt,
		HealthScore:      s.HealthScore,
		FailureCount:     s.FailureCount,
		Status:           status,
	}
}

// IsDue reports whether an active source is due to be polled at now.
func (s Source) IsDue(now time.Time) bool {
	if s.Status != StatusActive {
		return false
	}
	if s.LastPolledAt == nil || s.LastPolledAt.IsZero() {
		return true
	}
	interval := time.Duration(s.RefreshIntervalS) * time.Second
	if interval <= 0 {
		interval = time.Duration(DefaultBaseIntervalS) * time.Second
	}
	return !now.Before(s.LastPolledAt.Add(interval))
}

// PollOutcome captures the result of one source poll for health/backoff updates.
type PollOutcome struct {
	NotModified  bool
	NewJobs      int
	TotalJobs    int
	ETag         string
	LastModified string
	Err          error
}

// ApplyPollOutcome updates EWMA health_score, adaptive refresh interval,
// failure_count, and prunes dead sources when deadThreshold is reached.
func ApplyPollOutcome(s *Source, outcome PollOutcome, now time.Time, deadThreshold int) (pruned bool) {
	if deadThreshold <= 0 {
		deadThreshold = 5
	}
	ts := now.UTC()
	s.LastPolledAt = &ts
	if outcome.ETag != "" {
		s.ETag = outcome.ETag
	}
	if outcome.LastModified != "" {
		s.LastModified = outcome.LastModified
	}

	if outcome.Err != nil {
		// Transient rate-limit/timeout/5xx back off without pruning healthy or user/seed sources.
		// Only permanent 404/410/NXDOMAIN errors converge to pruning.
		s.HealthScore = clamp01((1-DefaultEWMAAlpha)*s.HealthScore + DefaultEWMAAlpha*0.0)
		if errors.Is(outcome.Err, ErrRobotsDisallowed) {
			s.Status = StatusPaused
			return false
		}
		permanent := domain.IsKind(outcome.Err, domain.ErrKindNotFound) || isNXDOMAIN(outcome.Err)
		switch {
		case domain.IsKind(outcome.Err, domain.ErrKindNotFound):
			s.FailureCount += 2 // 404/410 converges faster to pruning
		case isNXDOMAIN(outcome.Err):
			s.FailureCount += 2
		default:
			next := int(math.Min(float64(MaxIntervalS), float64(s.RefreshIntervalS)*1.5))
			if next > s.RefreshIntervalS {
				s.RefreshIntervalS = next
			}
			// Cap transient failure accumulation so a burst of outages cannot prune a healthy source.
			if s.FailureCount < deadThreshold-1 {
				s.FailureCount++
			}
		}
		if permanent && s.FailureCount >= deadThreshold {
			s.Status = StatusPruned
			return true
		}
		return false
	}

	// Successful poll (200 or 304).
	s.FailureCount = 0
	if outcome.NotModified {
		s.HealthScore = clamp01((1-DefaultEWMAAlpha)*s.HealthScore + DefaultEWMAAlpha*0.85)
		return false
	}

	if outcome.NewJobs > 0 {
		s.HealthScore = clamp01((1-DefaultEWMAAlpha)*s.HealthScore + DefaultEWMAAlpha*1.0)
		s.Selectors.ZeroYieldStreak = 0
		if s.RefreshIntervalS > DefaultBaseIntervalS {
			s.RefreshIntervalS = DefaultBaseIntervalS
		}
		return false
	}

	if outcome.TotalJobs > 0 {
		// Alive board, just no net-new listings since last check.
		s.HealthScore = clamp01((1-DefaultEWMAAlpha)*s.HealthScore + DefaultEWMAAlpha*0.75)
		s.Selectors.ZeroYieldStreak = 0
		return false
	}

	// HTTP 200 with zero jobs extracted: back off smoothly and track streak.
	s.Selectors.ZeroYieldStreak++
	s.HealthScore = clamp01((1-DefaultEWMAAlpha)*s.HealthScore + DefaultEWMAAlpha*0.25)
	if s.Selectors.ZeroYieldStreak >= ZeroYieldBackoffRun {
		next := int(math.Round(float64(s.RefreshIntervalS) * 1.5))
		if next > MaxIntervalS {
			next = MaxIntervalS
		}
		if next < MinIntervalS {
			next = DefaultBaseIntervalS
		}
		s.RefreshIntervalS = next
	}
	if s.Selectors.ZeroYieldStreak >= deadThreshold*2 && s.Origin != OriginUser && s.Origin != OriginSeed {
		s.Status = StatusPruned
		return true
	}
	return false
}

// HostOf extracts the lowercased hostname from a URL.
func HostOf(rawURL string) string {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return ""
	}
	return strings.ToLower(u.Hostname())
}

func isNXDOMAIN(err error) bool {
	var dnsErr *net.DNSError
	if errors.As(err, &dnsErr) {
		return dnsErr.IsNotFound
	}
	return false
}

func clamp01(v float64) float64 {
	if v < 0 {
		return 0
	}
	if v > 1 {
		return 1
	}
	return v
}
