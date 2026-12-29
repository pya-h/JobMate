package registry

import (
	"bufio"
	"context"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	defaultRobotsTTL   = 6 * time.Hour
	robotsErrorTTL     = 5 * time.Minute
	maxRobotsBodyBytes = 512 * 1024
)

type robotsRule struct {
	allow   bool
	pattern string
}

type robotsPolicy struct {
	rules       []robotsRule
	crawlDelay  time.Duration
	fetchedAt   time.Time
	ttlOverride time.Duration
	unavailable bool
}

// RobotsChecker fetches, caches, and evaluates robots.txt directives.
type RobotsChecker struct {
	client    *http.Client
	userAgent string
	ttl       time.Duration
	now       func() time.Time

	mu       sync.Mutex
	cache    map[string]robotsPolicy
	inFlight map[string]chan struct{}
}

// NewRobotsChecker builds a cached robots.txt checker.
func NewRobotsChecker(client *http.Client, userAgent string) *RobotsChecker {
	if client == nil {
		client = &http.Client{Timeout: 10 * time.Second}
	}
	if userAgent == "" {
		userAgent = "JobMate"
	}
	return &RobotsChecker{
		client:    client,
		userAgent: userAgent,
		ttl:       defaultRobotsTTL,
		now:       time.Now,
		cache:     make(map[string]robotsPolicy),
		inFlight:  make(map[string]chan struct{}),
	}
}

// Allowed reports whether fetching rawURL is allowed by the host's robots.txt.
func (c *RobotsChecker) Allowed(ctx context.Context, rawURL string) (allowed bool, crawlDelay time.Duration) {
	ok, delay, _ := c.AllowedWithStatus(ctx, rawURL)
	return ok, delay
}

// AllowedWithStatus reports whether fetching rawURL is allowed by robots.txt
// and distinguishes a transient fetch failure (unavailable=true) from an
// explicit Disallow directive.
func (c *RobotsChecker) AllowedWithStatus(ctx context.Context, rawURL string) (allowed bool, crawlDelay time.Duration, unavailable bool) {
	if c == nil {
		return true, 0, false
	}
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return false, 0, false
	}
	origin := strings.ToLower(u.Scheme + "://" + u.Host)
	policy := c.getPolicy(ctx, origin)
	if policy.unavailable {
		return false, 0, true
	}
	path := u.EscapedPath()
	if path == "" {
		path = "/"
	}
	if u.RawQuery != "" {
		path += "?" + u.RawQuery
	}
	return evalRobotsRules(policy.rules, path), policy.crawlDelay, false
}

func (c *RobotsChecker) getPolicy(ctx context.Context, origin string) robotsPolicy {
	for {
		c.mu.Lock()
		if cached, ok := c.cache[origin]; ok {
			ttl := c.ttl
			if cached.ttlOverride > 0 {
				ttl = cached.ttlOverride
			}
			if c.now().Sub(cached.fetchedAt) < ttl {
				c.mu.Unlock()
				return cached
			}
		}
		if wait, busy := c.inFlight[origin]; busy {
			c.mu.Unlock()
			select {
			case <-wait:
				continue
			case <-ctx.Done():
				return robotsPolicy{unavailable: true, fetchedAt: c.now(), ttlOverride: robotsErrorTTL}
			}
		}
		ch := make(chan struct{})
		if c.inFlight == nil {
			c.inFlight = make(map[string]chan struct{})
		}
		c.inFlight[origin] = ch
		c.mu.Unlock()

		policy := c.fetchPolicy(ctx, origin)

		c.mu.Lock()
		c.cache[origin] = policy
		delete(c.inFlight, origin)
		close(ch)
		c.mu.Unlock()
		return policy
	}
}

func (c *RobotsChecker) fetchPolicy(ctx context.Context, origin string) robotsPolicy {
	policy := robotsPolicy{fetchedAt: c.now()}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, origin+"/robots.txt", nil)
	if err != nil {
		return robotsPolicy{unavailable: true, fetchedAt: c.now(), ttlOverride: robotsErrorTTL}
	}
	req.Header.Set("User-Agent", c.userAgent)
	resp, doErr := c.client.Do(req)
	if doErr != nil || resp == nil {
		// Fail closed briefly on unreachable robots.txt without marking the source permanently disallowed.
		return robotsPolicy{
			unavailable: true,
			fetchedAt:   c.now(),
			ttlOverride: robotsErrorTTL,
		}
	}
	switch {
	case resp.StatusCode == http.StatusOK:
		body, readErr := io.ReadAll(io.LimitReader(resp.Body, maxRobotsBodyBytes))
		if readErr == nil {
			policy = parseRobotsTxt(string(body), c.userAgent, c.now())
		}
	case resp.StatusCode >= 500:
		policy = robotsPolicy{
			unavailable: true,
			fetchedAt:   c.now(),
			ttlOverride: robotsErrorTTL,
		}
	default:
		// RFC 9309: 4xx (including 404) means unavailable/no restrictions.
	}
	if closeErr := resp.Body.Close(); closeErr != nil {
		_ = closeErr
	}
	return policy
}

func parseRobotsTxt(content, userAgent string, fetchedAt time.Time) robotsPolicy {
	uaToken := strings.ToLower(userAgent)
	if slash := strings.IndexByte(uaToken, '/'); slash > 0 {
		uaToken = uaToken[:slash]
	}

	var (
		exactRules   []robotsRule
		starRules    []robotsRule
		exactDelay   time.Duration
		starDelay    time.Duration
		matchedExact bool
		inExact      bool
		inStar       bool
		sawRule      bool
	)

	sc := bufio.NewScanner(strings.NewReader(content))
	for sc.Scan() {
		line := sc.Text()
		if idx := strings.IndexByte(line, '#'); idx >= 0 {
			line = line[:idx]
		}
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		key, val, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		key = strings.ToLower(strings.TrimSpace(key))
		val = strings.TrimSpace(val)

		switch key {
		case "user-agent":
			if sawRule {
				inExact = false
				inStar = false
				sawRule = false
			}
			agent := strings.ToLower(val)
			switch {
			case agent == "*":
				inStar = true
			case uaToken != "" && (agent == uaToken || agent == strings.ToLower(userAgent)):
				inExact = true
				matchedExact = true
			}
		case "disallow":
			sawRule = true
			if val == "" {
				continue
			}
			if inExact {
				exactRules = append(exactRules, robotsRule{allow: false, pattern: val})
			} else if inStar {
				starRules = append(starRules, robotsRule{allow: false, pattern: val})
			}
		case "allow":
			sawRule = true
			if val == "" {
				continue
			}
			if inExact {
				exactRules = append(exactRules, robotsRule{allow: true, pattern: val})
			} else if inStar {
				starRules = append(starRules, robotsRule{allow: true, pattern: val})
			}
		case "crawl-delay":
			sawRule = true
			if secs, err := strconv.ParseFloat(val, 64); err == nil && secs > 0 && secs <= 60 {
				d := time.Duration(secs * float64(time.Second))
				if inExact {
					exactDelay = d
				} else if inStar {
					starDelay = d
				}
			}
		}
	}

	if matchedExact {
		return robotsPolicy{rules: exactRules, crawlDelay: exactDelay, fetchedAt: fetchedAt}
	}
	return robotsPolicy{rules: starRules, crawlDelay: starDelay, fetchedAt: fetchedAt}
}

// evalRobotsRules applies longest-match precedence, favoring Allow on ties.
func evalRobotsRules(rules []robotsRule, path string) bool {
	bestLen := -1
	allowed := true
	for _, r := range rules {
		if matchRobotsPattern(r.pattern, path) {
			patLen := len(strings.TrimSuffix(r.pattern, "$"))
			if patLen > bestLen || (patLen == bestLen && r.allow) {
				bestLen = patLen
				allowed = r.allow
			}
		}
	}
	return allowed
}

func matchRobotsPattern(pattern, path string) bool {
	anchored := strings.HasSuffix(pattern, "$")
	if anchored {
		pattern = strings.TrimSuffix(pattern, "$")
	}
	// Match '*' wildcards with DP so '$'-anchored rules require consuming the exact end of path.
	pLen := len(pattern)
	sLen := len(path)
	prev := make([]bool, sLen+1)
	curr := make([]bool, sLen+1)
	prev[0] = true
	for i := 1; i <= pLen; i++ {
		pch := pattern[i-1]
		if pch == '*' {
			curr[0] = prev[0]
			for j := 1; j <= sLen; j++ {
				curr[j] = prev[j] || curr[j-1]
			}
		} else {
			curr[0] = false
			for j := 1; j <= sLen; j++ {
				curr[j] = prev[j-1] && path[j-1] == pch
			}
		}
		prev, curr = curr, prev
		clear(curr)
	}
	if anchored {
		return prev[sLen]
	}
	for j := 0; j <= sLen; j++ {
		if prev[j] {
			return true
		}
	}
	return false
}
