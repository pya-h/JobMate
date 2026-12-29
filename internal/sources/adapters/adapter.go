// Package adapters implements zero-token Type-A ATS board clients, free public
// aggregator APIs, RSS/Atom feeds, Type-C generic HTML extractors with drift
// detection, and external exec_jsonl plugin runners.
package adapters

import (
	"context"
	"encoding/hex"
	"fmt"
	stdhtml "html"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"golang.org/x/net/html"
	"lukechampine.com/blake3"

	"github.com/pya-h/JobMate/internal/compute"
	"github.com/pya-h/JobMate/internal/domain"
	"github.com/pya-h/JobMate/internal/fetch"
	"github.com/pya-h/JobMate/internal/sources/registry"
)

// FetchResult holds normalized jobs plus HTTP conditional headers and any
// discovered outbound URLs for Type-B ATS slug snowballing.
type FetchResult struct {
	Jobs           []domain.NormalizedJob
	NotModified    bool
	ETag           string
	LastModified   string
	DiscoveredURLs []string
	StatusCode     int
	SelectorCache  *registry.SelectorCache
	DriftDetected  bool
	Repaired       bool
	Attribution    string
}

// Adapter fetches and normalizes postings from a single Source.
type Adapter interface {
	Name() string
	Fetch(ctx context.Context, src registry.Source, httpc *registry.Client) (FetchResult, error)
}

// RunnerOptions configures the adapter dispatcher.
type RunnerOptions struct {
	LinkedInGuest bool
	Now           func() time.Time
	RepairFn      SelectorRepairFunc
	AllowExec     bool
}

// Runner dispatches source fetches to the matching registered adapter.
type Runner struct {
	adapters      map[string]Adapter
	linkedInGuest bool
	now           func() time.Time
	repairFn      SelectorRepairFunc
	allowExec     bool
}

// NewRunner builds a Runner with all built-in Type-A/aggregator/Type-C adapters.
func NewRunner(opts RunnerOptions) *Runner {
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	r := &Runner{
		adapters:      make(map[string]Adapter),
		linkedInGuest: opts.LinkedInGuest,
		now:           nowFn,
		repairFn:      opts.RepairFn,
		allowExec:     opts.AllowExec,
	}
	r.register(greenhouseAdapter{now: nowFn})
	r.register(ashbyAdapter{now: nowFn})
	r.register(leverAdapter{now: nowFn})
	r.register(workableAdapter{now: nowFn})
	r.register(smartRecruitersAdapter{now: nowFn})
	r.register(recruiteeAdapter{now: nowFn})
	r.register(personioAdapter{now: nowFn})
	r.register(workdayAdapter{now: nowFn})
	r.register(bamboohrAdapter{now: nowFn})
	r.register(breezyAdapter{now: nowFn})
	r.register(pinpointAdapter{now: nowFn})
	r.register(remotiveAdapter{now: nowFn})
	r.register(remoteOKAdapter{now: nowFn})
	r.register(himalayasAdapter{now: nowFn})
	r.register(jobicyAdapter{now: nowFn})
	r.register(arbeitnowAdapter{now: nowFn})
	r.register(rssAdapter{now: nowFn})
	r.adapters["rss_atom"] = rssAdapter{now: nowFn}
	r.adapters["atom"] = rssAdapter{now: nowFn}
	r.register(hnAlgoliaAdapter{now: nowFn})
	r.register(linkedInGuestAdapter{now: nowFn, enabled: opts.LinkedInGuest})
	gen := genericAdapter{now: nowFn, repairFn: opts.RepairFn}
	r.register(gen)
	r.adapters["json_ld"] = gen
	r.adapters["dom_scraper"] = gen
	r.register(execJSONLAdapter{now: nowFn, enabled: opts.AllowExec})
	return r
}

func (r *Runner) register(a Adapter) {
	r.adapters[strings.ToLower(a.Name())] = a
}

// Fetch runs the adapter named by src.Adapter.
func (r *Runner) Fetch(ctx context.Context, src registry.Source, httpc *registry.Client) (FetchResult, error) {
	key := strings.ToLower(strings.TrimSpace(src.Adapter))
	if key == "" {
		key = "generic"
	}
	a, ok := r.adapters[key]
	if !ok {
		return FetchResult{}, domain.NewError(domain.ErrKindValidationFailed, "adapters.Fetch", "unknown adapter: "+key, nil)
	}
	res, err := a.Fetch(ctx, src, httpc)
	if err != nil {
		return res, fmt.Errorf("adapter %s: %w", key, err)
	}
	if res.Attribution == "" {
		res.Attribution = src.Selectors.Attribution
	}
	return res, nil
}

// InferAdapter guesses the best adapter name for an arbitrary URL.
func InferAdapter(rawURL string) string {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return "generic"
	}
	host := strings.ToLower(u.Hostname())
	path := strings.ToLower(u.Path)
	switch {
	case strings.Contains(host, "greenhouse.io"):
		return "greenhouse"
	case strings.Contains(host, "ashbyhq.com"):
		return "ashby"
	case strings.Contains(host, "lever.co"):
		return "lever"
	case strings.Contains(host, "workable.com"):
		return "workable"
	case strings.Contains(host, "smartrecruiters.com"):
		return "smartrecruiters"
	case strings.HasSuffix(host, ".recruitee.com"):
		return "recruitee"
	case strings.HasSuffix(host, ".jobs.personio.de") || strings.HasSuffix(host, ".jobs.personio.com"):
		return "personio"
	case strings.Contains(host, "myworkdayjobs.com"):
		return "workday"
	case strings.HasSuffix(host, ".bamboohr.com"):
		return "bamboohr"
	case strings.HasSuffix(host, ".breezy.hr"):
		return "breezy"
	case strings.HasSuffix(host, ".pinpointhq.com"):
		return "pinpoint"
	case host == "remotive.com":
		return "remotive"
	case host == "remoteok.com":
		return "remoteok"
	case host == "himalayas.app":
		return "himalayas"
	case host == "jobicy.com":
		return "jobicy"
	case strings.HasSuffix(host, "arbeitnow.com"):
		return "arbeitnow"
	case host == "hn.algolia.com":
		return "hn_algolia"
	case strings.HasSuffix(path, ".rss") || strings.HasSuffix(path, ".atom") || strings.HasSuffix(path, "/feed") || strings.HasSuffix(path, "/feed.xml"):
		return "rss"
	default:
		return "generic"
	}
}

var (
	dateLayouts = []string{
		time.RFC3339Nano,
		time.RFC3339,
		"2006-01-02T15:04:05Z07:00",
		"2006-01-02T15:04:05-0700",
		"2006-01-02 15:04:05",
		"2006-01-02",
		time.RFC1123Z,
		time.RFC1123,
		"Mon, 02 Jan 2006 15:04:05 GMT",
		"Mon, 02 Jan 2006 15:04:05 MST",
	}
	relativeDaysRE = regexp.MustCompile(`(?i)posted\s+(\d+)\+?\s+days?\s+ago`)
	relativeHrsRE  = regexp.MustCompile(`(?i)posted\s+(\d+)\+?\s+hours?\s+ago`)
	salaryRangeRE  = regexp.MustCompile(`(?i)(?:(\$|€|£|USD|EUR|GBP)\s*)?(\d{2,3}(?:,\d{3})+|\d{2,3}k)\s*(?:[-–—]|to)\s*(?:(\$|€|£|USD|EUR|GBP)\s*)?(\d{2,3}(?:,\d{3})+|\d{2,3}k)`)
	urlExtractRE   = regexp.MustCompile(`https?://[^\s"'<>)\]]+`)
)

func buildNormalizedJob(src registry.Source, atsType, externalID, title, company, applyURL, location, rawDesc string, postedAt *time.Time, comp *domain.CompensationRange, tags []string, now time.Time) (domain.NormalizedJob, bool) {
	title = strings.TrimSpace(title)
	applyURL = fetch.CanonicalizeURL(applyURL)
	if title == "" || applyURL == "" {
		return domain.NormalizedJob{}, false
	}
	desc := cleanHTMLText(rawDesc)
	company = strings.TrimSpace(company)
	if company == "" {
		company = src.Name
	}
	compSlug := compute.NormalizeCompanySlug(company)
	normTitle := compute.NormalizeJobTitle(title)
	seed := canonicalSeed(atsType, compSlug, externalID, applyURL, normTitle)
	sum := blake3.Sum256([]byte(seed))
	canonID := hex.EncodeToString(sum[:])

	workMode := inferWorkMode(location, desc)
	if comp == nil {
		comp = parseSalaryText(desc)
	}
	var domainStr string
	if u, err := url.Parse(applyURL); err == nil {
		host := strings.ToLower(strings.TrimPrefix(u.Hostname(), "www."))
		if host != "" && !fetch.IsKnownATSOrBoardHost(host) {
			domainStr = host
		}
	}

	ts := now.UTC()
	return domain.NormalizedJob{
		CanonicalID:         canonID,
		SimHash64:           compute.SimHash64(desc),
		SourceRefs:          []domain.SourceRef{{SourceID: src.ID, ExternalID: externalID, URL: applyURL, SeenAt: ts}},
		Title:               title,
		NormalizedTitle:     normTitle,
		Company:             company,
		CompanySlug:         compSlug,
		CompanyDomain:       domainStr,
		ApplyURL:            applyURL,
		ATSType:             atsType,
		LocationRaw:         strings.TrimSpace(location),
		WorkMode:            workMode,
		CompensationParsed:  comp,
		RequiredSkills:      uniqueStrings(tags),
		RawDescription:      desc,
		DescriptionSections: fetch.SplitDescriptionSections(desc),
		PostedAt:            postedAt,
		FirstSeenAt:         ts,
		LastSeenAt:          ts,
		AssessmentSignals:   fetch.DetectAssessmentSignals(desc),
	}, true
}

func canonicalSeed(atsType, companySlug, externalID, applyURL, normTitle string) string {
	switch {
	case isDirectATS(atsType) && companySlug != "" && externalID != "":
		return "ats|" + atsType + "|" + companySlug + "|" + externalID
	case applyURL != "":
		return "url|" + fetch.CanonicalizeURL(applyURL)
	default:
		return "title|" + companySlug + "|" + normTitle
	}
}

func isDirectATS(ats string) bool {
	switch strings.ToLower(ats) {
	case "greenhouse", "ashby", "lever", "workable", "smartrecruiters", "recruitee", "personio", "workday", "bamboohr", "breezy", "pinpoint":
		return true
	default:
		return false
	}
}

func cleanHTMLText(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if strings.Contains(s, "&lt;") && strings.Contains(s, "&gt;") {
		s = stdhtml.UnescapeString(s)
	}
	if !strings.Contains(s, "<") {
		return normalizeMultiline(stdhtml.UnescapeString(s))
	}
	doc, err := html.Parse(strings.NewReader(s))
	if err != nil {
		return normalizeMultiline(stdhtml.UnescapeString(s))
	}
	var b strings.Builder
	var walk func(n *html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.ElementNode {
			switch n.Data {
			case "script", "style", "svg", "noscript":
				return
			case "br":
				b.WriteByte('\n')
			case "p", "div", "section", "ul", "ol", "h1", "h2", "h3", "h4", "h5", "h6", "tr":
				if b.Len() > 0 {
					b.WriteByte('\n')
				}
			case "li":
				if b.Len() > 0 {
					b.WriteByte('\n')
				}
				b.WriteString("- ")
			}
		}
		if n.Type == html.TextNode {
			b.WriteString(n.Data)
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
		if n.Type == html.ElementNode {
			switch n.Data {
			case "p", "h1", "h2", "h3", "h4", "h5", "h6", "li", "tr":
				b.WriteByte('\n')
			}
		}
	}
	walk(doc)
	return normalizeMultiline(b.String())
}

func normalizeMultiline(s string) string {
	lines := strings.Split(strings.ReplaceAll(s, "\r\n", "\n"), "\n")
	out := make([]string, 0, len(lines))
	for _, line := range lines {
		cleaned := strings.Join(strings.Fields(line), " ")
		if cleaned != "" {
			out = append(out, cleaned)
		}
	}
	return strings.Join(out, "\n")
}

func parseDateValue(raw string) *time.Time {
	s := strings.TrimSpace(raw)
	if s == "" {
		return nil
	}
	for _, layout := range dateLayouts {
		if t, err := time.Parse(layout, s); err == nil {
			u := t.UTC()
			return &u
		}
	}
	return nil
}

// ParseRelativePostedDate parses Workday-style strings such as "Posted Today",
// "Posted Yesterday", "Posted 3 Days Ago", and "Posted 30+ Days Ago".
func ParseRelativePostedDate(raw string, now time.Time) *time.Time {
	s := strings.ToLower(strings.TrimSpace(raw))
	if s == "" {
		return nil
	}
	base := now.UTC()
	switch {
	case strings.Contains(s, "today") || strings.Contains(s, "just posted"):
		return &base
	case strings.Contains(s, "yesterday"):
		t := base.Add(-24 * time.Hour)
		return &t
	}
	if m := relativeHrsRE.FindStringSubmatch(s); len(m) == 2 {
		if n, err := strconv.Atoi(m[1]); err == nil && n >= 0 {
			t := base.Add(-time.Duration(n) * time.Hour)
			return &t
		}
	}
	if m := relativeDaysRE.FindStringSubmatch(s); len(m) == 2 {
		if n, err := strconv.Atoi(m[1]); err == nil && n >= 0 {
			t := base.Add(-time.Duration(n) * 24 * time.Hour)
			return &t
		}
	}
	return parseDateValue(raw)
}

func parseEpochMs(ms int64) *time.Time {
	if ms <= 0 {
		return nil
	}
	if ms < 1_000_000_000_000 {
		t := time.Unix(ms, 0).UTC()
		return &t
	}
	t := time.UnixMilli(ms).UTC()
	return &t
}

func inferWorkMode(location, desc string) string {
	loc := strings.ToLower(location)
	if strings.Contains(loc, "remote") || strings.Contains(loc, "worldwide") || strings.Contains(loc, "anywhere") {
		return "remote"
	}
	if strings.Contains(loc, "hybrid") {
		return "hybrid"
	}
	d := strings.ToLower(desc)
	hasNegatedRemote := strings.Contains(d, "not remote") || strings.Contains(d, "no remote") || strings.Contains(d, "not a remote") || strings.Contains(d, "in-office") || strings.Contains(d, "in office")
	if !hasNegatedRemote && (strings.Contains(d, "fully remote") || strings.Contains(d, "100% remote") || strings.Contains(d, "remote-first")) {
		return "remote"
	}
	if strings.Contains(d, "hybrid role") || strings.Contains(d, "hybrid work") || strings.Contains(d, "hybrid schedule") || strings.Contains(d, "hybrid position") {
		return "hybrid"
	}
	hasNegatedOnsite := strings.Contains(d, "onsite retreat") || strings.Contains(d, "on-site retreat") || strings.Contains(d, "onsite offsite") || strings.Contains(d, "annual onsite") || strings.Contains(d, "quarterly onsite") || strings.Contains(d, "company onsite") || strings.Contains(d, "team onsite")
	if !hasNegatedOnsite && (strings.Contains(d, "on-site") || strings.Contains(d, "onsite")) {
		return "onsite"
	}
	return ""
}

func parseSalaryText(text string) *domain.CompensationRange {
	m := salaryRangeRE.FindStringSubmatch(text)
	if len(m) < 5 {
		return nil
	}
	lo := parseSalaryNum(m[2])
	hi := parseSalaryNum(m[4])
	if lo <= 0 && hi <= 0 {
		return nil
	}
	cur := m[1]
	if cur == "" {
		cur = m[3]
	}
	switch strings.ToUpper(cur) {
	case "$", "USD":
		cur = "USD"
	case "€", "EUR":
		cur = "EUR"
	case "£", "GBP":
		cur = "GBP"
	default:
		cur = ""
	}
	period := ""
	if lo >= 1000 || hi >= 1000 {
		period = "annual"
	}
	return &domain.CompensationRange{Min: lo, Max: hi, Currency: cur, Period: period}
}

func parseSalaryNum(raw string) float64 {
	s := strings.ToLower(strings.TrimSpace(strings.ReplaceAll(raw, ",", "")))
	mult := 1.0
	if strings.HasSuffix(s, "k") {
		mult = 1000
		s = strings.TrimSuffix(s, "k")
	}
	v, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return 0
	}
	return v * mult
}

func extractURLsFromText(text string) []string {
	matches := urlExtractRE.FindAllString(text, 64)
	out := make([]string, 0, len(matches))
	for _, m := range matches {
		clean := strings.TrimRight(m, ".,;:!?\"')")
		if clean != "" {
			out = append(out, clean)
		}
	}
	return uniqueStrings(out)
}

func uniqueStrings(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(in))
	out := make([]string, 0, len(in))
	for _, s := range in {
		v := strings.TrimSpace(s)
		if v == "" {
			continue
		}
		k := strings.ToLower(v)
		if _, ok := seen[k]; ok {
			continue
		}
		seen[k] = struct{}{}
		out = append(out, v)
	}
	return out
}

func asStr(v any) string {
	switch x := v.(type) {
	case string:
		return strings.TrimSpace(x)
	case float64:
		return strconv.FormatInt(int64(x), 10)
	case int64:
		return strconv.FormatInt(x, 10)
	case int:
		return strconv.Itoa(x)
	case bool:
		return strconv.FormatBool(x)
	default:
		return ""
	}
}

func asFloat(v any) float64 {
	switch x := v.(type) {
	case float64:
		return x
	case int:
		return float64(x)
	case int64:
		return float64(x)
	case string:
		f, err := strconv.ParseFloat(strings.TrimSpace(x), 64)
		if err != nil {
			return 0
		}
		return f
	default:
		return 0
	}
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func formatRespErr(op string, err error) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("%s: %w", op, err)
}

func resolveAbsURL(base, raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	cu, err := url.Parse(raw)
	if err != nil {
		return raw
	}
	if cu.Scheme != "" && cu.Host != "" {
		return fetch.CanonicalizeURL(raw)
	}
	bu, err := url.Parse(base)
	if err != nil {
		return raw
	}
	return fetch.CanonicalizeURL(bu.ResolveReference(cu).String())
}
