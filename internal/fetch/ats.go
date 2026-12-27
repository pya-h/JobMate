package fetch

import (
	"net/url"
	"strings"
)

// ATSProbe describes the public JSON API endpoint corresponding to a human-facing
// ATS job posting URL.
type ATSProbe struct {
	ATSType     string
	CompanySlug string
	ExternalID  string
	APIURL      string
	PostingURL  string
}

var atsDomains = []string{
	"greenhouse.io",
	"lever.co",
	"ashbyhq.com",
	"smartrecruiters.com",
	"workable.com",
	"recruitee.com",
	"personio.de",
	"personio.com",
	"myworkdayjobs.com",
	"bamboohr.com",
	"breezy.hr",
	"pinpointhq.com",
}

var aggregatorBoardDomains = []string{
	"remotive.com",
	"remoteok.com",
	"himalayas.app",
	"jobicy.com",
	"arbeitnow.com",
	"weworkremotely.com",
	"news.ycombinator.com",
	"linkedin.com",
	"indeed.com",
	"glassdoor.com",
}

func isATSHost(host string) bool {
	h := strings.ToLower(strings.TrimSpace(host))
	for _, d := range atsDomains {
		if h == d || strings.HasSuffix(h, "."+d) {
			return true
		}
	}
	return false
}

// IsKnownATSOrBoardHost reports whether host belongs to a shared ATS vendor or
// job aggregator rather than an employer's primary corporate domain.
func IsKnownATSOrBoardHost(host string) bool {
	h := strings.ToLower(strings.TrimPrefix(strings.TrimSpace(host), "www."))
	if isATSHost(h) {
		return true
	}
	for _, d := range aggregatorBoardDomains {
		if h == d || strings.HasSuffix(h, "."+d) {
			return true
		}
	}
	return false
}

// ResolveATSProbe maps a public job posting URL (or direct API URL) to its
// structured JSON API probe when the ATS is supported.
func ResolveATSProbe(rawURL string) (ATSProbe, bool) {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return ATSProbe{}, false
	}
	host := strings.ToLower(u.Hostname())
	cleanURL := CanonicalizeURL(rawURL)
	segs := splitPathSegments(u.Path)

	switch {
	case host == "boards.greenhouse.io" || host == "job-boards.greenhouse.io" || host == "boards.eu.greenhouse.io" || host == "job-boards.eu.greenhouse.io":
		apiHost := "boards-api.greenhouse.io"
		if strings.Contains(host, ".eu.") {
			apiHost = "boards-api.eu.greenhouse.io"
		}
		// /{board}/jobs/{id}
		if len(segs) >= 3 && strings.EqualFold(segs[1], "jobs") && segs[2] != "" {
			board, id := segs[0], segs[2]
			return ATSProbe{
				ATSType:     "greenhouse",
				CompanySlug: slugify(board),
				ExternalID:  id,
				APIURL:      "https://" + apiHost + "/v1/boards/" + url.PathEscape(board) + "/jobs/" + url.PathEscape(id) + "?questions=true",
				PostingURL:  cleanURL,
			}, true
		}
		// Embedded ?gh_jid={id} with /{board}
		if jid := strings.TrimSpace(u.Query().Get("gh_jid")); jid != "" && len(segs) >= 1 && segs[0] != "" {
			board := segs[0]
			return ATSProbe{
				ATSType:     "greenhouse",
				CompanySlug: slugify(board),
				ExternalID:  jid,
				APIURL:      "https://" + apiHost + "/v1/boards/" + url.PathEscape(board) + "/jobs/" + url.PathEscape(jid) + "?questions=true",
				PostingURL:  cleanURL,
			}, true
		}
	case host == "boards-api.greenhouse.io" || host == "boards-api.eu.greenhouse.io":
		// /v1/boards/{board}/jobs/{id}
		if len(segs) >= 5 && segs[0] == "v1" && segs[1] == "boards" && segs[3] == "jobs" && segs[4] != "" {
			return ATSProbe{
				ATSType:     "greenhouse",
				CompanySlug: slugify(segs[2]),
				ExternalID:  segs[4],
				APIURL:      cleanURL,
				PostingURL:  cleanURL,
			}, true
		}

	case host == "jobs.lever.co" || host == "jobs.eu.lever.co":
		apiHost := "api.lever.co"
		if host == "jobs.eu.lever.co" {
			apiHost = "api.eu.lever.co"
		}
		// /{org}/{id}[/apply]
		if len(segs) >= 2 && segs[0] != "" && segs[1] != "" {
			org, id := segs[0], segs[1]
			return ATSProbe{
				ATSType:     "lever",
				CompanySlug: slugify(org),
				ExternalID:  id,
				APIURL:      "https://" + apiHost + "/v0/postings/" + url.PathEscape(org) + "/" + url.PathEscape(id) + "?mode=json",
				PostingURL:  cleanURL,
			}, true
		}
	case host == "api.lever.co" || host == "api.eu.lever.co":
		// /v0/postings/{org}/{id}
		if len(segs) >= 4 && segs[0] == "v0" && segs[1] == "postings" && segs[3] != "" {
			return ATSProbe{
				ATSType:     "lever",
				CompanySlug: slugify(segs[2]),
				ExternalID:  segs[3],
				APIURL:      cleanURL,
				PostingURL:  cleanURL,
			}, true
		}

	case host == "jobs.ashbyhq.com":
		// /{org}/{id}[/application]
		if len(segs) >= 2 && segs[0] != "" && segs[1] != "" {
			org, id := segs[0], segs[1]
			return ATSProbe{
				ATSType:     "ashby",
				CompanySlug: slugify(org),
				ExternalID:  id,
				APIURL:      "https://api.ashbyhq.com/posting-api/job-board/" + url.PathEscape(org) + "?includeCompensation=true",
				PostingURL:  cleanURL,
			}, true
		}
	case host == "api.ashbyhq.com":
		if len(segs) >= 3 && segs[0] == "posting-api" && segs[1] == "job-board" && segs[2] != "" {
			return ATSProbe{
				ATSType:     "ashby",
				CompanySlug: slugify(segs[2]),
				APIURL:      cleanURL,
				PostingURL:  cleanURL,
			}, true
		}

	case host == "jobs.smartrecruiters.com":
		// /{company}/{id}-slug
		if len(segs) >= 2 && segs[0] != "" && segs[1] != "" {
			company := segs[0]
			id := extractSmartRecruitersID(segs[1])
			return ATSProbe{
				ATSType:     "smartrecruiters",
				CompanySlug: slugify(company),
				ExternalID:  id,
				APIURL:      "https://api.smartrecruiters.com/v1/companies/" + url.PathEscape(company) + "/postings/" + url.PathEscape(id),
				PostingURL:  cleanURL,
			}, true
		}
	case host == "api.smartrecruiters.com":
		if len(segs) >= 5 && segs[0] == "v1" && segs[1] == "companies" && segs[3] == "postings" && segs[4] != "" {
			return ATSProbe{
				ATSType:     "smartrecruiters",
				CompanySlug: slugify(segs[2]),
				ExternalID:  segs[4],
				APIURL:      cleanURL,
				PostingURL:  cleanURL,
			}, true
		}

	case host == "apply.workable.com":
		// /{account}/j/{shortcode}
		if len(segs) >= 3 && strings.EqualFold(segs[1], "j") && segs[2] != "" {
			account, shortcode := segs[0], segs[2]
			return ATSProbe{
				ATSType:     "workable",
				CompanySlug: slugify(account),
				ExternalID:  shortcode,
				APIURL:      "https://apply.workable.com/api/v2/accounts/" + url.PathEscape(account) + "/jobs/" + url.PathEscape(shortcode),
				PostingURL:  cleanURL,
			}, true
		}
		if len(segs) >= 5 && segs[0] == "api" && segs[2] == "accounts" && segs[4] == "jobs" && len(segs) >= 6 {
			return ATSProbe{
				ATSType:     "workable",
				CompanySlug: slugify(segs[3]),
				ExternalID:  segs[5],
				APIURL:      cleanURL,
				PostingURL:  cleanURL,
			}, true
		}

	case strings.HasSuffix(host, ".recruitee.com"):
		company := strings.TrimSuffix(host, ".recruitee.com")
		if company != "" && !strings.Contains(company, ".") {
			if len(segs) >= 2 && segs[0] == "o" && segs[1] != "" {
				return ATSProbe{
					ATSType:     "recruitee",
					CompanySlug: slugify(company),
					ExternalID:  segs[1],
					APIURL:      "https://" + host + "/api/offers/" + url.PathEscape(segs[1]),
					PostingURL:  cleanURL,
				}, true
			}
			if len(segs) >= 3 && segs[0] == "api" && segs[1] == "offers" && segs[2] != "" {
				return ATSProbe{
					ATSType:     "recruitee",
					CompanySlug: slugify(company),
					ExternalID:  segs[2],
					APIURL:      cleanURL,
					PostingURL:  cleanURL,
				}, true
			}
		}

	case strings.HasSuffix(host, ".jobs.personio.de") || strings.HasSuffix(host, ".jobs.personio.com"):
		idx := strings.Index(host, ".jobs.personio.")
		if idx > 0 {
			company := host[:idx]
			if !strings.Contains(company, ".") && len(segs) >= 2 && segs[0] == "job" && segs[1] != "" {
				return ATSProbe{
					ATSType:     "personio",
					CompanySlug: slugify(company),
					ExternalID:  segs[1],
					APIURL:      "https://" + host + "/xml",
					PostingURL:  cleanURL,
				}, true
			}
		}

	case strings.HasSuffix(host, ".bamboohr.com"):
		company := strings.TrimSuffix(host, ".bamboohr.com")
		if company != "" && !strings.Contains(company, ".") && len(segs) >= 2 && segs[0] == "careers" && segs[1] != "" && segs[1] != "list" {
			return ATSProbe{
				ATSType:     "bamboohr",
				CompanySlug: slugify(company),
				ExternalID:  segs[1],
				APIURL:      "https://" + host + "/careers/list",
				PostingURL:  cleanURL,
			}, true
		}

	case strings.HasSuffix(host, ".breezy.hr"):
		company := strings.TrimSuffix(host, ".breezy.hr")
		if company != "" && !strings.Contains(company, ".") && len(segs) >= 2 && segs[0] == "p" && segs[1] != "" {
			return ATSProbe{
				ATSType:     "breezy",
				CompanySlug: slugify(company),
				ExternalID:  segs[1],
				APIURL:      "https://" + host + "/json",
				PostingURL:  cleanURL,
			}, true
		}

	case strings.HasSuffix(host, ".pinpointhq.com"):
		company := strings.TrimSuffix(host, ".pinpointhq.com")
		if company != "" && !strings.Contains(company, ".") {
			pSegs := segs
			if len(pSegs) >= 3 && (len(pSegs[0]) == 2 || (len(pSegs[0]) == 5 && pSegs[0][2] == '-')) {
				pSegs = pSegs[1:]
			}
			if len(pSegs) >= 2 && pSegs[0] == "postings" && pSegs[1] != "" {
				return ATSProbe{
					ATSType:     "pinpoint",
					CompanySlug: slugify(company),
					ExternalID:  pSegs[1],
					APIURL:      "https://" + host + "/postings.json",
					PostingURL:  cleanURL,
				}, true
			}
		}

	case strings.HasSuffix(host, ".myworkdayjobs.com"):
		parts := strings.Split(host, ".")
		if len(parts) >= 4 && strings.HasPrefix(parts[1], "wd") && len(segs) >= 3 {
			tenant := parts[0]
			startIdx := 0
			if len(segs[0]) == 5 && segs[0][2] == '-' {
				startIdx = 1
			}
			if startIdx+2 < len(segs) && segs[startIdx+1] == "job" {
				site := segs[startIdx]
				rawTailSegs := segs[startIdx+2:]
				escapedTail := make([]string, len(rawTailSegs))
				for i, seg := range rawTailSegs {
					escapedTail[i] = url.PathEscape(seg)
				}
				tail := strings.Join(escapedTail, "/")
				if tail != "" {
					// Keep full /job/... externalPath consistent with the Workday board adapter.
					extID := "/job/" + strings.Join(rawTailSegs, "/")
					return ATSProbe{
						ATSType:     "workday",
						CompanySlug: slugify(tenant),
						ExternalID:  extID,
						APIURL:      "https://" + host + "/wday/cxs/" + url.PathEscape(tenant) + "/" + url.PathEscape(site) + "/job/" + tail,
						PostingURL:  cleanURL,
					}, true
				}
			}
		}
	}

	return ATSProbe{}, false
}

func extractSmartRecruitersID(seg string) string {
	left, _, ok := strings.Cut(seg, "-")
	if ok && left != "" && isAllDigits(left) {
		return left
	}
	return seg
}

func isAllDigits(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return len(s) > 0
}

func splitPathSegments(p string) []string {
	parts := strings.Split(strings.Trim(p, "/"), "/")
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		if part != "" {
			out = append(out, part)
		}
	}
	return out
}

// trackingParams lists common analytics/attribution query params stripped when
// canonicalizing job URLs. Meaningful ID params such as gh_jid are preserved.
var trackingParams = map[string]struct{}{
	"ref":           {},
	"source":        {},
	"src":           {},
	"gh_src":        {},
	"ashby_jid_src": {},
	"lever-source":  {},
	"lever-origin":  {},
	"trk":           {},
	"fbclid":        {},
	"gclid":         {},
	"mc_cid":        {},
	"mc_eid":        {},
}

func CanonicalizeURL(rawURL string) string {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return strings.TrimSpace(rawURL)
	}
	if u.Scheme == "" || u.Host == "" {
		return strings.TrimSpace(rawURL)
	}
	u.Scheme = strings.ToLower(u.Scheme)
	u.Host = strings.ToLower(u.Host)
	u.Fragment = ""

	if u.RawQuery != "" {
		q := u.Query()
		for k := range q {
			lk := strings.ToLower(k)
			if strings.HasPrefix(lk, "utm_") {
				q.Del(k)
				continue
			}
			if _, drop := trackingParams[lk]; drop {
				q.Del(k)
			}
		}
		u.RawQuery = q.Encode()
	}
	if u.Path != "/" {
		u.Path = strings.TrimRight(u.Path, "/")
	}
	return u.String()
}

func resolveRelativeURL(baseURL, candidate string) string {
	c := strings.TrimSpace(candidate)
	if c == "" {
		return ""
	}
	cu, err := url.Parse(c)
	if err != nil {
		return c
	}
	if cu.Scheme != "" && cu.Host != "" {
		return CanonicalizeURL(c)
	}
	if baseURL == "" {
		return c
	}
	bu, err := url.Parse(baseURL)
	if err != nil {
		return c
	}
	return CanonicalizeURL(bu.ResolveReference(cu).String())
}
