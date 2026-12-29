// Package snowball extracts organization slugs from observed ATS URLs to
// register Type-B zero-token feeds automatically, and optionally seeds slugs
// from the Common Crawl CDX index.
package snowball

import (
	"net/url"
	"regexp"
	"strings"

	"github.com/pya-h/JobMate/internal/sources/registry"
)

var embeddedURLRE = regexp.MustCompile(`https?://[^\s"'<>)\]]+`)

// ExtractURLsFromText returns unique HTTP(S) URLs embedded in plain text or HTML snippets.
func ExtractURLsFromText(text string) []string {
	matches := embeddedURLRE.FindAllString(text, -1)
	if len(matches) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(matches))
	out := make([]string, 0, len(matches))
	for _, m := range matches {
		cleaned := strings.TrimRight(m, ".,;:")
		if cleaned == "" {
			continue
		}
		if _, dup := seen[cleaned]; dup {
			continue
		}
		seen[cleaned] = struct{}{}
		out = append(out, cleaned)
	}
	return out
}

var ignoredSlugs = map[string]struct{}{
	"v1": {}, "v2": {}, "v3": {}, "api": {}, "embed": {}, "jobs": {}, "careers": {}, "j": {},
	"search": {}, "widget": {}, "static": {}, "assets": {}, "favicon.ico": {},
	"robots.txt": {}, "sitemap.xml": {}, "login": {}, "signup": {}, "privacy": {},
	"terms": {}, "pricing": {}, "about": {}, "blog": {}, "docs": {}, "help": {},
	"www": {}, "app": {}, "boards": {}, "apply": {}, "posting-api": {}, "wday": {},
	"support": {}, "status": {}, "cdn": {}, "community": {}, "resources": {},
	"developers": {}, "files": {}, "marketing": {}, "eu": {}, "my": {},
	"admin": {}, "dashboard": {},
}

// ExtractSource inspects a single URL and returns a Type-B Source definition
// if it belongs to a recognized public ATS board.
func ExtractSource(rawURL, discoveredVia string) (registry.Source, bool) {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return registry.Source{}, false
	}
	host := strings.ToLower(u.Hostname())
	segs := pathSegments(u.Path)

	makeSrc := func(adapter, slug, endpoint string) (registry.Source, bool) {
		slug = strings.ToLower(strings.TrimSpace(slug))
		if slug == "" || len(slug) > 80 {
			return registry.Source{}, false
		}
		if _, skip := ignoredSlugs[slug]; skip {
			return registry.Source{}, false
		}
		if strings.ContainsAny(slug, " \t\n/\\?#") {
			return registry.Source{}, false
		}
		return registry.Source{
			ID:               "snowball:" + adapter + ":" + slug,
			Name:             prettySlug(slug),
			Origin:           registry.OriginSnowball,
			DiscoveredVia:    discoveredVia,
			Adapter:          adapter,
			EndpointURL:      endpoint,
			RefreshIntervalS: registry.DefaultBaseIntervalS,
			HealthScore:      0.9,
			Status:           registry.StatusActive,
		}, true
	}

	switch {
	case host == "boards.greenhouse.io" || host == "job-boards.greenhouse.io":
		if len(segs) >= 1 {
			slug := segs[0]
			if slug == "embed" && len(segs) >= 2 && (segs[1] == "job_board" || segs[1] == "job_app") {
				slug = u.Query().Get("for")
			}
			return makeSrc("greenhouse", slug, "https://boards-api.greenhouse.io/v1/boards/"+url.PathEscape(slug)+"/jobs?content=true")
		}
	case host == "boards-api.greenhouse.io":
		// /v1/boards/{slug}/jobs
		if len(segs) >= 3 && segs[0] == "v1" && segs[1] == "boards" {
			slug := segs[2]
			return makeSrc("greenhouse", slug, "https://boards-api.greenhouse.io/v1/boards/"+url.PathEscape(slug)+"/jobs?content=true")
		}
	case host == "boards.eu.greenhouse.io" || host == "job-boards.eu.greenhouse.io":
		if len(segs) >= 1 {
			slug := segs[0]
			if slug == "embed" && len(segs) >= 2 && (segs[1] == "job_board" || segs[1] == "job_app") {
				slug = u.Query().Get("for")
			}
			return makeSrc("greenhouse", slug, "https://boards-api.eu.greenhouse.io/v1/boards/"+url.PathEscape(slug)+"/jobs?content=true")
		}
	case host == "boards-api.eu.greenhouse.io":
		if len(segs) >= 3 && segs[0] == "v1" && segs[1] == "boards" {
			slug := segs[2]
			return makeSrc("greenhouse", slug, "https://boards-api.eu.greenhouse.io/v1/boards/"+url.PathEscape(slug)+"/jobs?content=true")
		}
	case host == "jobs.lever.co":
		if len(segs) >= 1 {
			slug := segs[0]
			return makeSrc("lever", slug, "https://api.lever.co/v0/postings/"+url.PathEscape(slug)+"?mode=json")
		}
	case host == "api.lever.co":
		// /v0/postings/{slug}
		if len(segs) >= 3 && segs[0] == "v0" && segs[1] == "postings" {
			slug := segs[2]
			return makeSrc("lever", slug, "https://api.lever.co/v0/postings/"+url.PathEscape(slug)+"?mode=json")
		}
	case host == "jobs.eu.lever.co":
		if len(segs) >= 1 {
			slug := segs[0]
			return makeSrc("lever", slug, "https://api.eu.lever.co/v0/postings/"+url.PathEscape(slug)+"?mode=json")
		}
	case host == "api.eu.lever.co":
		if len(segs) >= 3 && segs[0] == "v0" && segs[1] == "postings" {
			slug := segs[2]
			return makeSrc("lever", slug, "https://api.eu.lever.co/v0/postings/"+url.PathEscape(slug)+"?mode=json")
		}
	case host == "jobs.ashbyhq.com":
		if len(segs) >= 1 {
			slug := segs[0]
			return makeSrc("ashby", slug, "https://api.ashbyhq.com/posting-api/job-board/"+url.PathEscape(slug)+"?includeCompensation=true")
		}
	case host == "api.ashbyhq.com":
		// /posting-api/job-board/{slug}
		if len(segs) >= 3 && segs[0] == "posting-api" && segs[1] == "job-board" {
			slug := segs[2]
			return makeSrc("ashby", slug, "https://api.ashbyhq.com/posting-api/job-board/"+url.PathEscape(slug)+"?includeCompensation=true")
		}
	case host == "apply.workable.com":
		if len(segs) >= 1 {
			slug := segs[0]
			if slug == "api" && len(segs) >= 4 && segs[2] == "accounts" {
				slug = segs[3]
			}
			return makeSrc("workable", slug, "https://apply.workable.com/api/v3/accounts/"+url.PathEscape(slug)+"/jobs")
		}
	case host == "jobs.smartrecruiters.com":
		if len(segs) >= 1 {
			slug := segs[0]
			return makeSrc("smartrecruiters", slug, "https://api.smartrecruiters.com/v1/companies/"+url.PathEscape(slug)+"/postings")
		}
	case host == "api.smartrecruiters.com":
		// /v1/companies/{slug}/postings
		if len(segs) >= 3 && segs[0] == "v1" && segs[1] == "companies" {
			slug := segs[2]
			return makeSrc("smartrecruiters", slug, "https://api.smartrecruiters.com/v1/companies/"+url.PathEscape(slug)+"/postings")
		}
	case strings.HasSuffix(host, ".recruitee.com"):
		sub := strings.TrimSuffix(host, ".recruitee.com")
		if sub != "" && !strings.Contains(sub, ".") {
			return makeSrc("recruitee", sub, "https://"+host+"/api/offers/")
		}
	case strings.HasSuffix(host, ".jobs.personio.de") || strings.HasSuffix(host, ".jobs.personio.com"):
		idx := strings.Index(host, ".jobs.personio.")
		if idx > 0 {
			sub := host[:idx]
			if !strings.Contains(sub, ".") {
				return makeSrc("personio", sub, "https://"+host+"/xml")
			}
		}
	case strings.HasSuffix(host, ".myworkdayjobs.com"):
		// {tenant}.wd{N}.myworkdayjobs.com/[en-US/]{site}/...
		parts := strings.Split(host, ".")
		if len(parts) >= 4 && strings.HasPrefix(parts[1], "wd") && len(segs) >= 1 {
			tenant := parts[0]
			site := segs[0]
			if isLocaleSegment(site) && len(segs) >= 2 {
				site = segs[1]
			}
			if _, skipT := ignoredSlugs[strings.ToLower(tenant)]; skipT {
				return registry.Source{}, false
			}
			// Allow real Workday site names like "careers" or "jobs", while blocking technical segments.
			switch strings.ToLower(site) {
			case "", "job", "details", "api", "static", "assets", "login", "signup", "robots.txt", "sitemap.xml", "favicon.ico", "wday", "cxs":
				return registry.Source{}, false
			}
			return makeSrc("workday", tenant+"-"+site, "https://"+host+"/wday/cxs/"+url.PathEscape(tenant)+"/"+url.PathEscape(site)+"/jobs")
		}
	case strings.HasSuffix(host, ".bamboohr.com"):
		sub := strings.TrimSuffix(host, ".bamboohr.com")
		if sub != "" && !strings.Contains(sub, ".") {
			return makeSrc("bamboohr", sub, "https://"+host+"/careers/list")
		}
	case strings.HasSuffix(host, ".breezy.hr"):
		sub := strings.TrimSuffix(host, ".breezy.hr")
		if sub != "" && !strings.Contains(sub, ".") {
			return makeSrc("breezy", sub, "https://"+host+"/json")
		}
	case strings.HasSuffix(host, ".pinpointhq.com"):
		sub := strings.TrimSuffix(host, ".pinpointhq.com")
		if sub != "" && !strings.Contains(sub, ".") {
			return makeSrc("pinpoint", sub, "https://"+host+"/postings.json")
		}
	}
	return registry.Source{}, false
}

// ExtractBatch extracts deduplicated Type-B ATS sources from a batch of URLs.
func ExtractBatch(urls []string, discoveredVia string) []registry.Source {
	seen := make(map[string]struct{})
	var out []registry.Source
	for _, raw := range urls {
		src, ok := ExtractSource(raw, discoveredVia)
		if !ok {
			continue
		}
		if _, dup := seen[src.ID]; dup {
			continue
		}
		seen[src.ID] = struct{}{}
		out = append(out, src)
	}
	return out
}

func pathSegments(p string) []string {
	parts := strings.Split(strings.Trim(p, "/"), "/")
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		if part != "" {
			out = append(out, part)
		}
	}
	return out
}

func isLocaleSegment(s string) bool {
	return len(s) == 5 && s[2] == '-'
}

func prettySlug(slug string) string {
	parts := strings.FieldsFunc(slug, func(r rune) bool { return r == '-' || r == '_' })
	for i, p := range parts {
		if len(p) > 0 {
			parts[i] = strings.ToUpper(p[:1]) + p[1:]
		}
	}
	return strings.Join(parts, " ")
}
