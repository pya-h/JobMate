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
	maxRobotsBodyBytes = 512 * 1024
)

type robotsRule struct {
	allow   bool
	pattern string
}

type robotsPolicy struct {
	rules      []robotsRule
	crawlDelay time.Duration
	fetchedAt  time.Time
}

// RobotsChecker fetches, caches, and evaluates robots.txt directives.
type RobotsChecker struct {
	client    *http.Client
	userAgent string
	ttl       time.Duration
	now       func() time.Time

	mu    sync.Mutex
	cache map[string]robotsPolicy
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
	}
}

// Allowed reports whether fetching rawURL is allowed by the host's robots.txt.
// Missing or unreachable robots.txt (404/network error) allows fetching unless
// an explicit Disallow matches.
func (c *RobotsChecker) Allowed(ctx context.Context, rawURL string) (allowed bool, crawlDelay time.Duration) {
	if c == nil {
		return true, 0
	}
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return false, 0
	}
	origin := strings.ToLower(u.Scheme + "://" + u.Host)
	policy := c.getPolicy(ctx, origin)
	path := u.EscapedPath()
	if path == "" {
		path = "/"
	}
	if u.RawQuery != "" {
		path += "?" + u.RawQuery
	}
	return evalRobotsRules(policy.rules, path), policy.crawlDelay
}

func (c *RobotsChecker) getPolicy(ctx context.Context, origin string) robotsPolicy {
	c.mu.Lock()
	if cached, ok := c.cache[origin]; ok && c.now().Sub(cached.fetchedAt) < c.ttl {
		c.mu.Unlock()
		return cached
	}
	c.mu.Unlock()

	policy := robotsPolicy{fetchedAt: c.now()}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, origin+"/robots.txt", nil)
	if err == nil {
		req.Header.Set("User-Agent", c.userAgent)
		resp, doErr := c.client.Do(req)
		if doErr == nil && resp != nil {
			if resp.StatusCode == http.StatusOK {
				body, readErr := io.ReadAll(io.LimitReader(resp.Body, maxRobotsBodyBytes))
				if readErr == nil {
					policy = parseRobotsTxt(string(body), c.userAgent, c.now())
				}
			}
			if closeErr := resp.Body.Close(); closeErr != nil {
				return policy
			}
		}
	}

	c.mu.Lock()
	c.cache[origin] = policy
	c.mu.Unlock()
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
	parts := strings.Split(pattern, "*")
	pos := 0
	for i, part := range parts {
		if part == "" {
			continue
		}
		if i == 0 {
			if !strings.HasPrefix(path, part) {
				return false
			}
			pos = len(part)
			continue
		}
		idx := strings.Index(path[pos:], part)
		if idx < 0 {
			return false
		}
		pos += idx + len(part)
	}
	if anchored {
		last := parts[len(parts)-1]
		if last == "" {
			return true
		}
		return strings.HasSuffix(path, last)
	}
	return true
}
