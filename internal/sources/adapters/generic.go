package adapters

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"time"

	"golang.org/x/net/html"

	"github.com/pya-h/JobMate/internal/domain"
	"github.com/pya-h/JobMate/internal/fetch"
	"github.com/pya-h/JobMate/internal/sources/registry"
)

const (
	driftMinBodyBytes = 20 * 1024
	driftMinFillRate  = 0.70
	repairCooldown    = 7 * 24 * time.Hour
	maxSkeletonRunes  = 12000 // ~3-4k tokens
)

// SelectorRepairFunc asks a T2 model for a replacement CSS SelectorCache JSON
// spec given a compacted HTML skeleton. Returns (spec, true, nil) on success.
type SelectorRepairFunc func(ctx context.Context, src registry.Source, skeleton string) (registry.SelectorCache, bool, error)

// genericAdapter implements Type-C extraction: JSON-LD -> __NEXT_DATA__ ->
// cached CSS selectors -> drift detection + bounded one-shot repair -> fallback.
type genericAdapter struct {
	now      func() time.Time
	repairFn SelectorRepairFunc
}

func (a genericAdapter) Name() string { return "generic" }

func (a genericAdapter) Fetch(ctx context.Context, src registry.Source, httpc *registry.Client) (FetchResult, error) {
	resp, err := httpc.Get(ctx, src.EndpointURL, "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8", src.ETag, src.LastModified)
	if err != nil {
		return FetchResult{StatusCode: resp.StatusCode}, formatRespErr("generic", err)
	}
	res := FetchResult{
		StatusCode:   resp.StatusCode,
		NotModified:  resp.NotModified,
		ETag:         resp.ETag,
		LastModified: resp.LastModified,
	}
	if resp.NotModified {
		return res, nil
	}

	now := a.now()
	jobs, fillRate := extractGenericHTML(src, resp.Body, now)
	if len(jobs) > 0 {
		sel := src.Selectors
		sel.AvgFillRate = fillRate
		res.Jobs = jobs
		res.SelectorCache = &sel
		for _, j := range jobs {
			res.DiscoveredURLs = append(res.DiscoveredURLs, j.ApplyURL)
		}
		// Check for fill-rate drift even when some rows extracted.
		if fillRate < driftMinFillRate && src.Selectors.CardSelector != "" {
			res.DriftDetected = true
		}
		return res, nil
	}

	// Drift check: large HTTP 200 HTML with zero yield.
	if resp.StatusCode == 200 && len(resp.Body) > driftMinBodyBytes {
		res.DriftDetected = true
		canRepair := a.repairFn != nil && (src.Selectors.LastRepairAt == nil || now.Sub(*src.Selectors.LastRepairAt) >= repairCooldown)
		if canRepair {
			skeleton := CompactHTMLSkeleton(resp.Body, maxSkeletonRunes)
			if proposed, ok, repErr := a.repairFn(ctx, src, skeleton); repErr == nil && ok && proposed.CardSelector != "" {
				repairedJobs, rFill := extractWithSelectors(src, resp.Body, proposed, now)
				if len(repairedJobs) > 0 && rFill >= driftMinFillRate {
					ts := now.UTC()
					proposed.LastRepairAt = &ts
					proposed.AvgFillRate = rFill
					proposed.ZeroYieldStreak = 0
					res.Jobs = repairedJobs
					res.SelectorCache = &proposed
					res.Repaired = true
					for _, j := range repairedJobs {
						res.DiscoveredURLs = append(res.DiscoveredURLs, j.ApplyURL)
					}
					return res, nil
				}
			}
		}
	}

	// Still collect outbound links for Type-B ATS slug snowballing.
	res.DiscoveredURLs = extractLinksFromHTML(src.EndpointURL, resp.Body)
	return res, nil
}

func extractGenericHTML(src registry.Source, body []byte, now time.Time) ([]domain.NormalizedJob, float64) {
	// 1. Single/multi JobPosting via JSON-LD / __NEXT_DATA__ via fetch package.
	if job, ok, err := fetch.ExtractJobFromHTMLWithURL(body, src.EndpointURL); err == nil && ok {
		if job.ATSType == "jsonld" || job.ATSType == "next_data" {
			job.SourceRefs = []domain.SourceRef{{SourceID: src.ID, URL: job.ApplyURL, SeenAt: now.UTC()}}
			return []domain.NormalizedJob{job}, 1.0
		}
	}

	// 2. Multi-job JSON-LD ItemList / array.
	if jobs := extractMultiJSONLDJobs(src, body, now); len(jobs) > 0 {
		return jobs, 1.0
	}

	// 3. Cached CSS selectors.
	if src.Selectors.CardSelector != "" {
		if jobs, fill := extractWithSelectors(src, body, src.Selectors, now); len(jobs) > 0 {
			return jobs, fill
		}
	}

	return nil, 0
}

func extractMultiJSONLDJobs(src registry.Source, body []byte, now time.Time) []domain.NormalizedJob {
	doc, err := html.Parse(bytes.NewReader(body))
	if err != nil {
		return nil
	}
	var out []domain.NormalizedJob
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.ElementNode && n.Data == "script" && strings.EqualFold(attrValue(n, "type"), "application/ld+json") {
			raw := strings.TrimSpace(textContent(n))
			if raw != "" {
				var v any
				if json.Unmarshal([]byte(raw), &v) == nil {
					var nodes []map[string]any
					collectLDJobPostings(v, &nodes)
					for _, m := range nodes {
						title := asStr(m["title"])
						applyURL := firstNonEmpty(asStr(m["url"]), src.EndpointURL)
						var comp string
						if org, ok := m["hiringOrganization"].(map[string]any); ok {
							comp = asStr(org["name"])
						}
						desc := asStr(m["description"])
						if job, ok := buildNormalizedJob(src, "jsonld", asStr(m["identifier"]), title, comp, resolveAbsURL(src.EndpointURL, applyURL), "", desc, parseDateValue(asStr(m["datePosted"])), nil, nil, now); ok {
							out = append(out, job)
						}
					}
				}
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(doc)
	return out
}

func collectLDJobPostings(v any, out *[]map[string]any) {
	switch x := v.(type) {
	case []any:
		for _, el := range x {
			collectLDJobPostings(el, out)
		}
	case map[string]any:
		if t := asStr(x["@type"]); strings.EqualFold(t, "JobPosting") {
			*out = append(*out, x)
			return
		}
		if g, ok := x["@graph"]; ok {
			collectLDJobPostings(g, out)
		}
		if items, ok := x["itemListElement"]; ok {
			collectLDJobPostings(items, out)
		}
		if item, ok := x["item"]; ok {
			collectLDJobPostings(item, out)
		}
	}
}

func extractWithSelectors(src registry.Source, body []byte, sel registry.SelectorCache, now time.Time) ([]domain.NormalizedJob, float64) {
	doc, err := html.Parse(bytes.NewReader(body))
	if err != nil {
		return nil, 0
	}
	cards := selectAll(doc, sel.CardSelector)
	if len(cards) == 0 {
		return nil, 0
	}
	var jobs []domain.NormalizedJob
	valid := 0
	for _, card := range cards {
		title := selText(card, sel.TitleSelector)
		href := selHref(card, sel.LinkSelector)
		if title == "" || href == "" {
			continue
		}
		company := firstNonEmpty(selText(card, sel.CompanySelector), src.Name)
		loc := selText(card, sel.LocationSelector)
		abs := resolveAbsURL(src.EndpointURL, href)
		if job, ok := buildNormalizedJob(src, "generic", "", title, company, abs, loc, textContent(card), nil, nil, nil, now); ok {
			jobs = append(jobs, job)
			valid++
		}
	}
	return jobs, float64(valid) / float64(len(cards))
}

// CompactHTMLSkeleton strips scripts, styles, SVGs, and long text nodes so
// one-shot selector repair stays under ~4k tokens.
func CompactHTMLSkeleton(body []byte, maxRunes int) string {
	if maxRunes <= 0 {
		maxRunes = maxSkeletonRunes
	}
	doc, err := html.Parse(bytes.NewReader(body))
	if err != nil {
		return ""
	}
	var b strings.Builder
	var walk func(*html.Node, int)
	walk = func(n *html.Node, depth int) {
		if b.Len() >= maxRunes || depth > 14 {
			return
		}
		switch n.Type {
		case html.ElementNode:
			switch n.Data {
			case "script", "style", "svg", "noscript", "path", "meta", "link", "head":
				return
			}
			b.WriteByte('<')
			b.WriteString(n.Data)
			for _, a := range n.Attr {
				if a.Key == "class" || a.Key == "id" || a.Key == "href" || a.Key == "data-testid" {
					val := truncateRunes(a.Val, 80)
					b.WriteByte(' ')
					b.WriteString(a.Key)
					b.WriteString(`="`)
					b.WriteString(val)
					b.WriteByte('"')
				}
			}
			b.WriteByte('>')
			for c := n.FirstChild; c != nil; c = c.NextSibling {
				walk(c, depth+1)
			}
			b.WriteString("</")
			b.WriteString(n.Data)
			b.WriteByte('>')
		case html.TextNode:
			t := strings.TrimSpace(n.Data)
			if t == "" {
				return
			}
			if len([]rune(t)) > 48 {
				t = truncateRunes(t, 48) + "..."
			}
			b.WriteString(t)
		case html.DocumentNode:
			for c := n.FirstChild; c != nil; c = c.NextSibling {
				walk(c, depth)
			}
		case html.ErrorNode, html.CommentNode, html.DoctypeNode, html.RawNode:
			return
		}
	}
	walk(doc, 0)
	return truncateRunes(b.String(), maxRunes)
}

func truncateRunes(s string, maxLen int) string {
	if maxLen <= 0 || len(s) <= maxLen {
		return s
	}
	count := 0
	for i := range s {
		if count == maxLen {
			return s[:i]
		}
		count++
	}
	return s
}

func extractLinksFromHTML(baseURL string, body []byte) []string {
	doc, err := html.Parse(bytes.NewReader(body))
	if err != nil {
		return nil
	}
	var urls []string
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.ElementNode && n.Data == "a" {
			if href := attrValue(n, "href"); href != "" && !strings.HasPrefix(href, "#") && !strings.HasPrefix(strings.ToLower(href), "javascript:") {
				urls = append(urls, resolveAbsURL(baseURL, href))
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(doc)
	return uniqueStrings(urls)
}

// Lightweight pure-Go CSS selector matcher supporting tag, .class, #id,
// [attr], [attr=val], and descendant chains (space-separated).
type simpleSel struct {
	tag   string
	id    string
	class []string
	attrK string
	attrV string
}

func parseSimpleSelector(raw string) simpleSel {
	var s simpleSel
	rest := strings.TrimSpace(raw)
	if idx := strings.IndexByte(rest, '['); idx >= 0 {
		end := strings.IndexByte(rest[idx:], ']')
		if end > 0 {
			expr := rest[idx+1 : idx+end]
			if k, v, ok := strings.Cut(expr, "="); ok {
				s.attrK = strings.TrimSpace(k)
				s.attrV = strings.Trim(strings.TrimSpace(v), `"'`)
			} else {
				s.attrK = strings.TrimSpace(expr)
			}
			rest = rest[:idx] + rest[idx+end+1:]
		}
	}
	// Parse tag, #id, .class tokens.
	var cur strings.Builder
	mode := byte(0)
	flush := func() {
		tok := cur.String()
		cur.Reset()
		if tok == "" {
			return
		}
		switch mode {
		case 0:
			s.tag = strings.ToLower(tok)
		case '#':
			s.id = tok
		case '.':
			s.class = append(s.class, tok)
		}
	}
	for i := 0; i < len(rest); i++ {
		ch := rest[i]
		if ch == '#' || ch == '.' {
			flush()
			mode = ch
			continue
		}
		cur.WriteByte(ch)
	}
	flush()
	return s
}

func (s simpleSel) matches(n *html.Node) bool {
	if n.Type != html.ElementNode {
		return false
	}
	if s.tag != "" && !strings.EqualFold(n.Data, s.tag) {
		return false
	}
	if s.id != "" && attrValue(n, "id") != s.id {
		return false
	}
	for _, cls := range s.class {
		if !hasClass(n, cls) {
			return false
		}
	}
	if s.attrK != "" {
		val, found := attrLookup(n, s.attrK)
		if !found {
			return false
		}
		if s.attrV != "" && val != s.attrV {
			return false
		}
	}
	return true
}

func selectAll(root *html.Node, selector string) []*html.Node {
	parts := strings.Fields(strings.TrimSpace(selector))
	if len(parts) == 0 {
		return nil
	}
	current := []*html.Node{root}
	for _, part := range parts {
		sel := parseSimpleSelector(part)
		var next []*html.Node
		for _, base := range current {
			var walk func(*html.Node)
			walk = func(n *html.Node) {
				if n != base && sel.matches(n) {
					next = append(next, n)
				}
				for c := n.FirstChild; c != nil; c = c.NextSibling {
					walk(c)
				}
			}
			walk(base)
		}
		current = next
	}
	return current
}

func selText(card *html.Node, selector string) string {
	if strings.TrimSpace(selector) == "" {
		return ""
	}
	nodes := selectAll(card, selector)
	if len(nodes) == 0 {
		return ""
	}
	return strings.Join(strings.Fields(textContent(nodes[0])), " ")
}

func selHref(card *html.Node, selector string) string {
	if strings.TrimSpace(selector) == "" {
		if card.Type == html.ElementNode && card.Data == "a" {
			return attrValue(card, "href")
		}
		nodes := selectAll(card, "a")
		if len(nodes) > 0 {
			return attrValue(nodes[0], "href")
		}
		return ""
	}
	nodes := selectAll(card, selector)
	if len(nodes) == 0 {
		return ""
	}
	return attrValue(nodes[0], "href")
}

func attrLookup(n *html.Node, key string) (string, bool) {
	for _, a := range n.Attr {
		if strings.EqualFold(a.Key, key) {
			return a.Val, true
		}
	}
	return "", false
}

func attrValue(n *html.Node, key string) string {
	v, _ := attrLookup(n, key)
	return v
}

func hasClass(n *html.Node, class string) bool {
	for _, c := range strings.Fields(attrValue(n, "class")) {
		if c == class {
			return true
		}
	}
	return false
}

func textContent(n *html.Node) string {
	var b strings.Builder
	var walk func(*html.Node)
	walk = func(cur *html.Node) {
		if cur.Type == html.TextNode {
			b.WriteString(cur.Data)
			b.WriteByte(' ')
		}
		for c := cur.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(n)
	return strings.TrimSpace(b.String())
}

func firstTextByClass(root *html.Node, cls string) string {
	nodes := selectAll(root, "."+cls)
	if len(nodes) == 0 {
		return ""
	}
	return strings.Join(strings.Fields(textContent(nodes[0])), " ")
}

func firstHrefByClass(root *html.Node, cls string) string {
	nodes := selectAll(root, "."+cls)
	if len(nodes) == 0 {
		return ""
	}
	return attrValue(nodes[0], "href")
}
