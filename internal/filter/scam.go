// Package filter implements deterministic scam detection, staffing-agency
// tagging, and tri-state geopolitical eligibility triage.
package filter

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/pya-h/JobMate/internal/domain"
)

const (
	rdapMinAgeDays  = 90
	rdapCacheTTL    = 30 * 24 * time.Hour
	rdapNotFoundTTL = 24 * time.Hour
	maxRDAPCache    = 2048
)

var (
	scamRules = []struct {
		flag string
		re   *regexp.Regexp
	}{
		{"upfront_fee", regexp.MustCompile(`(?i)\b(?:upfront fee|training fee|registration fee|equipment deposit|pay to apply|processing fee)\b`)},
		{"check_scam", regexp.MustCompile(`(?i)\b(?:send you a check|cashier'?s? check|purchase equipment from our vendor)\b`)},
		{"crypto_deposit", regexp.MustCompile(`(?i)\b(?:crypto deposit|bitcoin deposit|wire transfer fee|usdt deposit)\b`)},
		{"chat_only_interview", regexp.MustCompile(`(?i)\b(?:telegram[- ]only|whatsapp[- ]only|interview (?:only )?(?:on|via) (?:telegram|whatsapp|signal)|text us on whatsapp)\b`)},
		{"freemail_contact", regexp.MustCompile(`(?i)[a-z0-9._%+-]+@(?:gmail|yahoo|hotmail|outlook|protonmail|yandex)\.(?:com|ru|net)\b`)},
	}
	freeMailDomains = map[string]struct{}{
		"gmail.com": {}, "yahoo.com": {}, "hotmail.com": {}, "outlook.com": {}, "yandex.com": {},
	}
)

// RDAPChecker queries public RDAP endpoints once per domain with long TTL
// caching to detect newly registered domains (<90 days old).
type RDAPChecker struct {
	Client  *http.Client
	BaseURL string // optional override for testing
	Now     func() time.Time

	mu    sync.Mutex
	cache map[string]rdapCacheEntry
}

type rdapCacheEntry struct {
	registeredAt time.Time
	known        bool
	notFound     bool
	fetchedAt    time.Time
}

// NewRDAPChecker constructs a cached RDAP age checker.
func NewRDAPChecker(client *http.Client) *RDAPChecker {
	if client == nil {
		client = &http.Client{Timeout: 8 * time.Second}
	}
	return &RDAPChecker{
		Client: client,
		Now:    time.Now,
		cache:  make(map[string]rdapCacheEntry),
	}
}

// DomainAgeDays returns (ageDays, true) when RDAP registration date is known.
func (c *RDAPChecker) DomainAgeDays(ctx context.Context, rawDomain string) (int, bool) {
	if c == nil {
		return 0, false
	}
	dom := strings.ToLower(strings.TrimSpace(rawDomain))
	if dom == "" || !strings.Contains(dom, ".") {
		return 0, false
	}
	now := time.Now()
	if c.Now != nil {
		now = c.Now()
	}

	c.mu.Lock()
	if ent, ok := c.cache[dom]; ok {
		ttl := rdapCacheTTL
		if ent.notFound {
			ttl = rdapNotFoundTTL
		}
		if now.Sub(ent.fetchedAt) < ttl {
			c.mu.Unlock()
			if !ent.known {
				return 0, false
			}
			return int(now.Sub(ent.registeredAt).Hours() / 24), true
		}
	}
	c.mu.Unlock()

	endpoint := "https://rdap.org/domain/" + url.PathEscape(dom)
	if c.BaseURL != "" {
		endpoint = strings.TrimRight(c.BaseURL, "/") + "/domain/" + url.PathEscape(dom)
	}
	ent, shouldCache := c.fetchRDAPEntry(ctx, endpoint, now)
	if shouldCache {
		c.mu.Lock()
		if len(c.cache) >= maxRDAPCache {
			clear(c.cache)
		}
		c.cache[dom] = ent
		c.mu.Unlock()
	}
	if !ent.known {
		return 0, false
	}
	return int(now.Sub(ent.registeredAt).Hours() / 24), true
}

func (c *RDAPChecker) fetchRDAPEntry(ctx context.Context, endpoint string, now time.Time) (rdapCacheEntry, bool) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return rdapCacheEntry{}, false
	}
	resp, err := c.Client.Do(req)
	if err != nil || resp == nil {
		// Transient network errors must not poison the negative cache.
		return rdapCacheEntry{}, false
	}
	defer func() {
		if closeErr := resp.Body.Close(); closeErr != nil {
			_ = closeErr
		}
	}()
	switch resp.StatusCode {
	case http.StatusOK:
		body, readErr := io.ReadAll(io.LimitReader(resp.Body, 256*1024))
		if readErr != nil {
			return rdapCacheEntry{}, false
		}
		if ts, ok := parseRDAPRegistration(body); ok {
			return rdapCacheEntry{registeredAt: ts, known: true, fetchedAt: now}, true
		}
		return rdapCacheEntry{}, false
	case http.StatusNotFound:
		return rdapCacheEntry{notFound: true, fetchedAt: now}, true
	default:
		return rdapCacheEntry{}, false
	}
}

func parseRDAPRegistration(body []byte) (time.Time, bool) {
	var payload struct {
		Events []struct {
			Action string `json:"eventAction"`
			Date   string `json:"eventDate"`
		} `json:"events"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return time.Time{}, false
	}
	for _, ev := range payload.Events {
		if strings.EqualFold(ev.Action, "registration") {
			for _, layout := range []string{time.RFC3339Nano, time.RFC3339, "2006-01-02"} {
				if t, err := time.Parse(layout, ev.Date); err == nil {
					return t.UTC(), true
				}
			}
		}
	}
	return time.Time{}, false
}

// DetectScamFlags evaluates deterministic fraud/scam red flags on a job.
// RDAP checks are optional (pass nil to stay strictly offline/sub-millisecond).
func DetectScamFlags(ctx context.Context, job domain.NormalizedJob, rdap *RDAPChecker) []string {
	text := job.Title + "\n" + job.RawDescription
	var flags []string
	seen := make(map[string]struct{})
	add := func(f string) {
		if _, ok := seen[f]; ok {
			return
		}
		seen[f] = struct{}{}
		flags = append(flags, f)
	}

	for _, rule := range scamRules {
		if !rule.re.MatchString(text) {
			continue
		}
		if rule.flag == "freemail_contact" {
			locs := rule.re.FindAllStringIndex(text, -1)
			allNegated := len(locs) > 0
			for _, loc := range locs {
				winStart := loc[0] - 64
				if winStart < 0 {
					winStart = 0
				}
				prefix := strings.ToLower(text[winStart:loc[0]])
				if !strings.Contains(prefix, "never ") && !strings.Contains(prefix, "not ") && !strings.Contains(prefix, "do not ") && !strings.Contains(prefix, "scam") && !strings.Contains(prefix, "beware") {
					allNegated = false
					break
				}
			}
			if allNegated {
				continue
			}
		}
		add(rule.flag)
	}
	dom := strings.ToLower(strings.TrimSpace(job.CompanyDomain))
	if _, isFree := freeMailDomains[dom]; isFree {
		add("freemail_domain")
	}
	// Unrealistic high pay band combined with short vague boilerplate.
	if job.CompensationParsed != nil {
		maxPay := job.CompensationParsed.Max
		period := strings.ToLower(strings.TrimSpace(job.CompensationParsed.Period))
		cur := strings.ToUpper(strings.TrimSpace(job.CompensationParsed.Currency))
		highUnitCurrency := cur == "" || cur == "USD" || cur == "EUR" || cur == "GBP" || cur == "CAD" || cur == "AUD" || cur == "CHF"
		if highUnitCurrency {
			switch period {
			case "hour", "hr", "hourly":
				if maxPay >= 250 && len(job.RawDescription) < 250 {
					add("unrealistic_pay_vague_jd")
				}
			case "month", "monthly":
				if maxPay >= 40_000 && len(job.RawDescription) < 300 {
					add("unrealistic_pay_vague_jd")
				}
			case "", "year", "annual", "yearly":
				if maxPay >= 450_000 && len(job.RawDescription) < 300 {
					add("unrealistic_pay_vague_jd")
				}
			}
		}
	}
	if rdap != nil && dom != "" {
		if age, ok := rdap.DomainAgeDays(ctx, dom); ok && age >= 0 && age < rdapMinAgeDays {
			add("new_domain_under_90d")
		}
	}
	return flags
}
