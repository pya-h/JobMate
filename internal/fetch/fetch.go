// Package fetch normalizes single job postings from public ATS JSON APIs and
// HTML pages (Schema.org JSON-LD, Next.js hydration data, or trafilatura main
// text) into domain.NormalizedJob values.
package fetch

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	stdhtml "html"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/markusmobius/go-trafilatura/v2"
	"golang.org/x/net/html"
	"lukechampine.com/blake3"

	"github.com/pya-h/JobMate/internal/compute"
	"github.com/pya-h/JobMate/internal/domain"
	"github.com/pya-h/JobMate/internal/netguard"
)

const (
	// maxFetchResponseBytes caps a single fetched page so a hostile server
	// cannot exhaust memory.
	maxFetchResponseBytes = 10 * 1024 * 1024

	fetchTimeoutDefault = 30 * time.Second
	maxRedirects        = 10
	userAgent           = "JobMate/0.1 (+https://github.com/pya-h/JobMate)"
)

var (
	antiBotMarkers = []string{
		"cf-browser-verification",
		"attention required! | cloudflare",
		"just a moment...",
		"g-recaptcha",
		"hcaptcha",
		"turnstile",
		"enable javascript and cookies",
	}
	assessmentPatterns = []struct {
		label string
		re    *regexp.Regexp
	}{
		{"HackerRank", regexp.MustCompile(`(?i)\bhackerrank\b`)},
		{"Codility", regexp.MustCompile(`(?i)\bcodility\b`)},
		{"CodeSignal", regexp.MustCompile(`(?i)\bcodesignal\b`)},
		{"take-home", regexp.MustCompile(`(?i)\btake[- ]?home\b`)},
		{"live coding", regexp.MustCompile(`(?i)\blive[- ]?coding\b`)},
		{"technical assessment", regexp.MustCompile(`(?i)\btechnical (?:assessment|test|challenge)\b`)},
		{"system design", regexp.MustCompile(`(?i)\bsystem design\b`)},
		{"pair programming", regexp.MustCompile(`(?i)\bpair programming\b`)},
	}
	salaryRangeRE = regexp.MustCompile(`(?i)(?:(\$|€|£|USD|EUR|GBP)\s*)?(\d{1,3}(?:[,.]\d{3})+|\d{2,3}k|\d{2,4})\s*(?:[-–—]|to)\s*(?:(\$|€|£|USD|EUR|GBP)\s*)?(\d{1,3}(?:[,.]\d{3})+|\d{2,3}k|\d{2,4})(?:\s*(?:/|per\s+)?(year|yr|annual|annually|month|mo|monthly|week|wk|weekly|day|daily|hour|hr|hourly))?`)
	dateLayouts   = []string{
		time.RFC3339Nano,
		time.RFC3339,
		"2006-01-02T15:04:05Z07:00",
		"2006-01-02T15:04:05-0700",
		"2006-01-02 15:04:05",
		"2006-01-02",
		"Mon, 02 Jan 2006 15:04:05 GMT",
		"Mon, 02 Jan 2006 15:04:05 MST",
	}
)

// Options configures a Fetcher.
type Options struct {
	HTTPClient *http.Client
	Timeout    time.Duration
	Now        func() time.Time
}

// Fetcher fetches http(s) URLs and normalizes the first job posting found.
type Fetcher struct {
	client  *http.Client
	timeout time.Duration
	now     func() time.Time
}

// NewFetcher builds a Fetcher, applying defaults for zero-valued options.
func NewFetcher(opts Options) *Fetcher {
	if opts.Timeout <= 0 {
		opts.Timeout = fetchTimeoutDefault
	}
	client := opts.HTTPClient
	if client == nil {
		client = netguard.NewHTTPClient(opts.Timeout, netguard.Options{MaxRedirects: maxRedirects})
	}
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	return &Fetcher{
		client:  client,
		timeout: opts.Timeout,
		now:     nowFn,
	}
}

// ExtractJobFromHTML extracts the first job posting from an HTML page.
// Schema.org JSON-LD postings take precedence, followed by __NEXT_DATA__
// hydration blobs, then trafilatura main text.
func ExtractJobFromHTML(data []byte) (domain.NormalizedJob, bool, error) {
	return ExtractJobFromHTMLWithURL(data, "")
}

// ExtractJobFromHTMLWithURL extracts the first job posting from HTML while
// resolving relative apply URLs and falling back to pageURL when missing.
func ExtractJobFromHTMLWithURL(data []byte, pageURL string) (domain.NormalizedJob, bool, error) {
	raws, err := extractJobFromHTMLRaw(data)
	if err != nil {
		return domain.NormalizedJob{}, false, err
	}
	now := time.Now().UTC()
	for _, raw := range raws {
		if job, ok := normalizeJob(raw, ATSProbe{}, pageURL, now); ok {
			return job, true, nil
		}
	}
	return domain.NormalizedJob{}, false, nil
}

// ExtractJobsFromHTMLWithURL extracts all job postings found in HTML
// (JSON-LD, __NEXT_DATA__, or trafilatura fallback) while resolving relative URLs.
func ExtractJobsFromHTMLWithURL(data []byte, pageURL string) ([]domain.NormalizedJob, error) {
	raws, err := extractJobFromHTMLRaw(data)
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	out := make([]domain.NormalizedJob, 0, len(raws))
	for _, raw := range raws {
		if job, ok := normalizeJob(raw, ATSProbe{}, pageURL, now); ok {
			out = append(out, job)
		}
	}
	return out, nil
}

// DetectAssessmentSignals scans job descriptions for known coding-test and
// interview-assessment keywords.
func DetectAssessmentSignals(desc string) []string {
	return detectAssessmentSignals(desc)
}

// SplitDescriptionSections splits plain-text job descriptions into must-have,
// nice-to-have, about, and benefits buckets.
func SplitDescriptionSections(desc string) domain.DescriptionSections {
	return splitDescriptionSections(desc)
}

// ExtractJobFromJSON decodes ATS API JSON objects, arrays, or wrapper payloads
// into the first valid NormalizedJob.
func ExtractJobFromJSON(data []byte, probe ATSProbe, pageURL string) (domain.NormalizedJob, bool, error) {
	raws, err := extractJobsFromJSON(data, probe)
	if err != nil {
		return domain.NormalizedJob{}, false, err
	}
	now := time.Now().UTC()
	for _, raw := range raws {
		if job, ok := normalizeJob(raw, probe, pageURL, now); ok {
			return job, true, nil
		}
	}
	return domain.NormalizedJob{}, false, nil
}

// FetchJob probes the public ATS JSON API when target matches a known board
// URL, falling back to fetching target directly (JSON, JSON-LD, __NEXT_DATA__,
// or trafilatura). The second return value is false when no job is found.
func (f *Fetcher) FetchJob(ctx context.Context, target string) (domain.NormalizedJob, bool, error) {
	cleanTarget := CanonicalizeURL(target)
	if cleanTarget == "" {
		return domain.NormalizedJob{}, false, domain.NewError(domain.ErrKindValidationFailed, "fetch.FetchJob", "target url is required", nil)
	}
	u, err := url.Parse(cleanTarget)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return domain.NormalizedJob{}, false, domain.NewError(domain.ErrKindValidationFailed, "fetch.FetchJob", fmt.Sprintf("target must be an absolute http or https url: %s", target), nil)
	}

	now := f.now().UTC()
	if probe, ok := ResolveATSProbe(cleanTarget); ok && probe.APIURL != "" {
		if body, fetchErr := f.doGET(ctx, probe.APIURL, "application/json, application/xml, text/xml;q=0.9, */*;q=0.5"); fetchErr == nil {
			trimmedAPI := bytes.TrimSpace(body)
			if len(trimmedAPI) > 0 && trimmedAPI[0] == '<' && probe.ATSType == "personio" {
				if raws, parseErr := extractPersonioXML(trimmedAPI, probe); parseErr == nil {
					for _, raw := range raws {
						if job, normOK := normalizeJob(raw, probe, cleanTarget, now); normOK {
							return job, true, nil
						}
					}
				}
			} else if raws, parseErr := extractJobsFromJSON(body, probe); parseErr == nil {
				for _, raw := range raws {
					if job, normOK := normalizeJob(raw, probe, cleanTarget, now); normOK {
						return job, true, nil
					}
				}
			}
		} else if probe.APIURL == cleanTarget || domain.IsKind(fetchErr, domain.ErrKindRateLimited) || domain.IsKind(fetchErr, domain.ErrKindAntiBotBlocked) {
			return domain.NormalizedJob{}, false, fetchErr
		}
	}

	body, err := f.doGET(ctx, cleanTarget, "text/html,application/xhtml+xml,application/json;q=0.9,*/*;q=0.8")
	if err != nil {
		return domain.NormalizedJob{}, false, err
	}
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 {
		return domain.NormalizedJob{}, false, nil
	}
	probe, _ := ResolveATSProbe(cleanTarget)
	if trimmed[0] == '{' || trimmed[0] == '[' {
		raws, rawErr := extractJobsFromJSON(trimmed, probe)
		if rawErr != nil {
			return domain.NormalizedJob{}, false, domain.NewError(domain.ErrKindValidationFailed, "fetch.FetchJob", rawErr.Error(), rawErr)
		}
		for _, raw := range raws {
			if job, ok := normalizeJob(raw, probe, cleanTarget, now); ok {
				return job, true, nil
			}
		}
		return domain.NormalizedJob{}, false, nil
	}
	raws, rawErr := extractJobFromHTMLRaw(trimmed)
	if rawErr != nil {
		return domain.NormalizedJob{}, false, domain.NewError(domain.ErrKindTransport, "fetch.FetchJob", rawErr.Error(), rawErr)
	}
	for _, raw := range raws {
		if job, ok := normalizeJob(raw, probe, cleanTarget, now); ok {
			return job, true, nil
		}
	}
	return domain.NormalizedJob{}, false, nil
}

func (f *Fetcher) doGET(ctx context.Context, target, accept string) ([]byte, error) {
	reqCtx, cancel := context.WithTimeout(ctx, f.timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, target, nil)
	if err != nil {
		return nil, domain.NewError(domain.ErrKindTransport, "fetch.doGET", "build request", err)
	}
	req.Header.Set("User-Agent", userAgent)
	if accept != "" {
		req.Header.Set("Accept", accept)
	}
	resp, err := f.client.Do(req)
	if err != nil {
		return nil, domain.NewError(domain.ErrKindTransport, "fetch.doGET", fmt.Sprintf("request %s", target), err)
	}
	if resp == nil {
		return nil, domain.NewError(domain.ErrKindTransport, "fetch.doGET", "client returned no response", nil)
	}
	defer func() {
		if cErr := resp.Body.Close(); cErr != nil {
			_ = cErr
		}
	}()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxFetchResponseBytes+1))
	if err != nil {
		return nil, domain.NewError(domain.ErrKindTransport, "fetch.doGET", "read response body", err)
	}
	if int64(len(body)) > maxFetchResponseBytes {
		return nil, domain.NewError(domain.ErrKindValidationFailed, "fetch.doGET", "response exceeds max size", domain.ErrValidationFailed)
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return nil, classifyHTTPStatus(resp.StatusCode, resp.Header, target, body, f.now())
	}
	return body, nil
}

func classifyHTTPStatus(code int, hdr http.Header, target string, body []byte, now time.Time) error {
	msg := fmt.Sprintf("fetch %s: status %d", target, code)
	switch code {
	case http.StatusNotFound, http.StatusGone:
		return domain.NewError(domain.ErrKindNotFound, "fetch.doGET", msg, domain.ErrNotFound)
	case http.StatusTooManyRequests:
		derr := domain.NewError(domain.ErrKindRateLimited, "fetch.doGET", msg, domain.ErrRateLimited)
		if ra := parseRetryAfter(hdr.Get("Retry-After"), now); ra > 0 {
			derr = derr.WithRetryAfter(ra)
		}
		return derr
	case http.StatusUnauthorized:
		return domain.NewError(domain.ErrKindAuthRequired, "fetch.doGET", msg, domain.ErrAuthRequired)
	case http.StatusForbidden:
		lower := strings.ToLower(string(body))
		for _, m := range antiBotMarkers {
			if strings.Contains(lower, m) {
				return domain.NewError(domain.ErrKindAntiBotBlocked, "fetch.doGET", msg, domain.ErrAntiBotBlocked)
			}
		}
		return domain.NewError(domain.ErrKindAuthRequired, "fetch.doGET", msg, domain.ErrAuthRequired)
	default:
		return domain.NewError(domain.ErrKindTransport, "fetch.doGET", msg, domain.ErrTransport)
	}
}

func parseRetryAfter(raw string, now time.Time) time.Duration {
	s := strings.TrimSpace(raw)
	if s == "" {
		return 0
	}
	if secs, err := strconv.Atoi(s); err == nil && secs > 0 {
		return time.Duration(secs) * time.Second
	}
	if ts, err := http.ParseTime(s); err == nil {
		if d := ts.Sub(now); d > 0 {
			return d
		}
	}
	return 0
}

type rawJob struct {
	ID             string
	Title          string
	Company        string
	CompanyDomain  string
	ApplyURL       string
	Description    string
	Location       string
	WorkMode       string
	ATSType        string
	PostedAt       string
	RequiredSkills []string
	OptionalSkills []string
	Compensation   *domain.CompensationRange
	SourceID       string
}

func extractJobsFromJSON(data []byte, probe ATSProbe) ([]rawJob, error) {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || (trimmed[0] != '{' && trimmed[0] != '[') {
		return nil, errors.New("expected a json object or array")
	}
	var root any
	if err := json.Unmarshal(trimmed, &root); err != nil {
		return nil, fmt.Errorf("decode json: %w", err)
	}

	switch v := root.(type) {
	case []any:
		return filterRawJobsSlice(v, "", probe), nil
	case map[string]any:
		// Multi-job board wrappers (Ashby "jobs", BambooHR "result", Pinpoint "data",
		// Recruitee "offers", SmartRecruiters "content").
		for _, key := range []string{"jobs", "result", "data", "offers", "content"} {
			if jobsSlice, ok := v[key].([]any); ok {
				orgName := asString(v["organizationName"])
				return filterRawJobsSlice(jobsSlice, orgName, probe), nil
			}
		}
		// Workday CXS single-job payload {"jobPostingInfo": {...}}.
		if wp, ok := v["jobPostingInfo"].(map[string]any); ok {
			raw := rawJob{
				ATSType:     firstNonEmpty(probe.ATSType, "workday"),
				ID:          firstNonEmpty(asIDString(wp["jobReqId"]), probe.ExternalID),
				Title:       asString(wp["title"]),
				Company:     asString(wp["companyName"]),
				ApplyURL:    firstNonEmpty(asString(wp["externalUrl"]), probe.PostingURL),
				Description: htmlToCleanText(asString(wp["jobDescription"])),
				Location:    asString(wp["location"]),
				PostedAt:    asDateString(wp["startDate"]),
			}
			if strings.TrimSpace(raw.Title) != "" {
				return []rawJob{raw}, nil
			}
		}
		// Recruitee single-offer wrapper {"offer": {...}}.
		if offer, ok := v["offer"].(map[string]any); ok {
			if raw, rok := rawJobFromAnyMap(offer, probe); rok {
				return []rawJob{raw}, nil
			}
		}
		if raw, ok := rawJobFromAnyMap(v, probe); ok {
			return []rawJob{raw}, nil
		}
		return nil, nil
	default:
		return nil, nil
	}
}

func filterRawJobsSlice(items []any, defaultOrg string, probe ATSProbe) []rawJob {
	var matched []rawJob
	var all []rawJob
	for _, item := range items {
		m, mok := item.(map[string]any)
		if !mok {
			continue
		}
		raw, rok := rawJobFromAnyMap(m, probe)
		if !rok {
			continue
		}
		if raw.Company == "" {
			raw.Company = defaultOrg
		}
		if probe.ExternalID != "" {
			if matchesExternalID(m, raw, probe.ExternalID) {
				matched = append(matched, raw)
			}
			continue
		}
		all = append(all, raw)
	}
	// Never return an unrelated posting from a multi-job board when an explicit ExternalID misses.
	if probe.ExternalID != "" {
		return matched
	}
	return all
}

func extractPersonioXML(data []byte, probe ATSProbe) ([]rawJob, error) {
	var doc struct {
		Positions []struct {
			ID              string `xml:"id"`
			Name            string `xml:"name"`
			Subcompany      string `xml:"subcompany"`
			Office          string `xml:"office"`
			CreatedAt       string `xml:"createdAt"`
			JobDescriptions struct {
				Items []struct {
					Name  string `xml:"name"`
					Value string `xml:"value"`
				} `xml:"jobDescription"`
			} `xml:"jobDescriptions"`
		} `xml:"position"`
	}
	if err := xml.Unmarshal(data, &doc); err != nil {
		return nil, fmt.Errorf("decode personio xml: %w", err)
	}
	var out []rawJob
	for _, p := range doc.Positions {
		if probe.ExternalID != "" && !strings.EqualFold(strings.TrimSpace(p.ID), strings.TrimSpace(probe.ExternalID)) {
			continue
		}
		var sb strings.Builder
		for _, jd := range p.JobDescriptions.Items {
			sb.WriteString(jd.Name)
			sb.WriteByte('\n')
			sb.WriteString(htmlToCleanText(jd.Value))
			sb.WriteString("\n\n")
		}
		out = append(out, rawJob{
			ID:          p.ID,
			Title:       p.Name,
			Company:     p.Subcompany,
			ApplyURL:    probe.PostingURL,
			Description: strings.TrimSpace(sb.String()),
			Location:    p.Office,
			ATSType:     "personio",
			PostedAt:    p.CreatedAt,
		})
	}
	return out, nil
}

func matchesExternalID(m map[string]any, raw rawJob, want string) bool {
	if strings.EqualFold(raw.ID, want) {
		return true
	}
	wantLow := strings.ToLower(strings.TrimSpace(want))
	if wantLow == "" {
		return false
	}
	if u := firstNonEmpty(asString(m["jobUrl"]), asString(m["applyUrl"]), asString(m["url"])); u != "" {
		if parsed, err := url.Parse(u); err == nil {
			for _, seg := range strings.Split(strings.Trim(parsed.Path, "/"), "/") {
				if strings.EqualFold(seg, wantLow) {
					return true
				}
			}
			for _, vals := range parsed.Query() {
				for _, v := range vals {
					if strings.EqualFold(v, wantLow) {
						return true
					}
				}
			}
		}
	}
	return false
}

func rawJobFromAnyMap(m map[string]any, probe ATSProbe) (rawJob, bool) {
	var raw rawJob
	raw.ATSType = firstNonEmpty(asString(m["ats_type"]), probe.ATSType)
	raw.ID = firstNonEmpty(
		asIDString(m["id"]),
		asIDString(m["shortcode"]),
		asIDString(m["slug"]),
		extractIdentifier(m["identifier"]),
	)

	// Lever uses "text" as the job title; standard ATS/Schema.org payloads use "title", "name", or BambooHR "jobOpeningName".
	raw.Title = firstNonEmpty(asString(m["title"]), asString(m["name"]), asString(m["jobOpeningName"]))
	if raw.Title == "" && (probe.ATSType == "lever" || hasLeverShape(m)) {
		raw.Title = asString(m["text"])
	}

	raw.Company, raw.CompanyDomain = extractCompany(m)

	raw.ApplyURL = firstNonEmpty(
		asString(m["apply_url"]),
		asString(m["applyUrl"]),
		asString(m["absolute_url"]),
		asString(m["hostedUrl"]),
		asString(m["jobUrl"]),
		asString(m["careers_apply_url"]),
		asString(m["application_url"]),
		asString(m["url"]),
	)

	raw.Description = extractDescription(m, probe)
	raw.Location = extractLocation(m)
	raw.WorkMode = extractWorkMode(m, raw.Location)
	raw.PostedAt = firstNonEmpty(
		asDateString(m["posted_at"]),
		asDateString(m["datePosted"]),
		asDateString(m["datePublished"]),
		asDateString(m["releasedDate"]),
		asDateString(m["publishedAt"]),
		asDateString(m["published_at"]),
		asDateString(m["updated_at"]),
		asDateString(m["createdAt"]),
		asDateString(m["created_at"]),
	)

	raw.RequiredSkills = appendStringList(raw.RequiredSkills, m["required_skills"])
	if len(raw.RequiredSkills) == 0 {
		raw.RequiredSkills = appendStringList(raw.RequiredSkills, m["skills"])
	}
	if len(raw.RequiredSkills) == 0 {
		raw.RequiredSkills = appendStringList(raw.RequiredSkills, m["keywords"])
	}
	raw.OptionalSkills = appendStringList(raw.OptionalSkills, m["optional_skills"])
	if len(raw.OptionalSkills) == 0 {
		raw.OptionalSkills = appendStringList(raw.OptionalSkills, m["nice_to_have"])
	}
	raw.Compensation = extractCompensation(m)

	if strings.TrimSpace(raw.Title) == "" {
		return rawJob{}, false
	}
	return raw, true
}

func hasLeverShape(m map[string]any) bool {
	if _, ok := m["hostedUrl"]; ok {
		return true
	}
	if _, ok := m["descriptionPlain"]; ok {
		return true
	}
	if _, ok := m["categories"]; ok {
		return true
	}
	return false
}

func extractCompany(m map[string]any) (name, domainStr string) {
	if s := firstNonEmpty(asString(m["company_name"]), asString(m["organizationName"])); s != "" {
		name = s
	}
	switch c := m["company"].(type) {
	case string:
		if name == "" {
			name = strings.TrimSpace(c)
		}
	case map[string]any:
		if name == "" {
			name = asString(c["name"])
		}
		if dom := firstNonEmpty(asString(c["website"]), asString(c["sameAs"])); dom != "" {
			if host, ok := cleanDomain(dom); ok && strings.Contains(host, ".") {
				domainStr = host
			}
		}
	}
	if org, ok := m["hiringOrganization"].(map[string]any); ok {
		if name == "" {
			name = asString(org["name"])
		}
		if u := firstNonEmpty(asString(org["sameAs"]), asString(org["url"])); u != "" {
			if host, ok := cleanDomain(u); ok {
				domainStr = host
			}
		}
	}
	return strings.TrimSpace(name), domainStr
}

func extractDescription(m map[string]any, probe ATSProbe) string {
	var parts []string
	// Greenhouse stores HTML-escaped posting markup in "content".
	if s := asString(m["content"]); s != "" {
		parts = append(parts, htmlToCleanText(s))
	}
	if s := firstNonEmpty(asString(m["descriptionPlain"]), asString(m["description"])); s != "" {
		parts = append(parts, htmlToCleanText(s))
	}
	if s := asString(m["full_description"]); s != "" {
		parts = append(parts, htmlToCleanText(s))
	}
	if s := asString(m["requirements"]); s != "" {
		parts = append(parts, "Requirements:\n"+htmlToCleanText(s))
	}
	if s := asString(m["benefits"]); s != "" {
		parts = append(parts, "Benefits:\n"+htmlToCleanText(s))
	}
	// Lever structured lists.
	if lists, ok := m["lists"].([]any); ok {
		for _, item := range lists {
			lm, lok := item.(map[string]any)
			if !lok {
				continue
			}
			heading := asString(lm["text"])
			body := htmlToCleanText(asString(lm["content"]))
			if body != "" {
				if heading != "" {
					parts = append(parts, heading+"\n"+body)
				} else {
					parts = append(parts, body)
				}
			}
		}
	}
	if add := asString(m["additionalPlain"]); add != "" {
		parts = append(parts, add)
	} else if addHTML := asString(m["additional"]); addHTML != "" {
		parts = append(parts, htmlToCleanText(addHTML))
	}
	// SmartRecruiters jobAd.sections.
	if ad, ok := m["jobAd"].(map[string]any); ok {
		if secs, ok := ad["sections"].(map[string]any); ok {
			for _, key := range []string{"companyDescription", "jobDescription", "qualifications", "additionalInformation"} {
				if sm, ok := secs[key].(map[string]any); ok {
					title := asString(sm["title"])
					text := htmlToCleanText(asString(sm["text"]))
					if text != "" {
						if title != "" {
							parts = append(parts, title+"\n"+text)
						} else {
							parts = append(parts, text)
						}
					}
				}
			}
		}
	}
	if len(parts) == 0 && probe.ATSType != "lever" && !hasLeverShape(m) {
		if s := asString(m["text"]); s != "" {
			parts = append(parts, htmlToCleanText(s))
		}
	}
	return strings.TrimSpace(strings.Join(uniqueNonEmpty(parts), "\n\n"))
}

func extractLocation(m map[string]any) string {
	if loc := formatLocationValue(m["location"]); loc != "" {
		return loc
	}
	if loc := formatLocationValue(m["jobLocation"]); loc != "" {
		return loc
	}
	if cats, ok := m["categories"].(map[string]any); ok {
		if loc := asString(cats["location"]); loc != "" {
			return loc
		}
	}
	if s := asString(m["locationName"]); s != "" {
		return s
	}
	if reqs := formatApplicantLocation(m["applicantLocationRequirements"]); reqs != "" {
		return reqs
	}
	return ""
}

func formatLocationValue(v any) string {
	switch x := v.(type) {
	case string:
		return strings.TrimSpace(x)
	case map[string]any:
		if n := asString(x["name"]); n != "" {
			return n
		}
		if addr, ok := x["address"].(map[string]any); ok {
			return formatPostalAddress(addr)
		}
		return formatPostalAddress(x)
	case []any:
		var out []string
		for _, item := range x {
			if s := formatLocationValue(item); s != "" {
				out = append(out, s)
			}
		}
		return strings.Join(uniqueNonEmpty(out), "; ")
	default:
		return ""
	}
}

func formatPostalAddress(addr map[string]any) string {
	parts := []string{
		firstNonEmpty(asString(addr["addressLocality"]), asString(addr["city"])),
		firstNonEmpty(asString(addr["addressRegion"]), asString(addr["region"])),
		firstNonEmpty(asString(addr["addressCountry"]), asString(addr["country"])),
	}
	return strings.Join(uniqueNonEmpty(parts), ", ")
}

func formatApplicantLocation(v any) string {
	switch x := v.(type) {
	case map[string]any:
		return asString(x["name"])
	case []any:
		var names []string
		for _, item := range x {
			if m, ok := item.(map[string]any); ok {
				if n := asString(m["name"]); n != "" {
					names = append(names, n)
				}
			}
		}
		return strings.Join(uniqueNonEmpty(names), ", ")
	default:
		return ""
	}
}

func extractWorkMode(m map[string]any, location string) string {
	for _, key := range []string{"work_mode", "workplaceType", "jobLocationType"} {
		v := strings.ToLower(asString(m[key]))
		switch {
		case strings.Contains(v, "telecommute") || strings.Contains(v, "remote"):
			return "remote"
		case strings.Contains(v, "hybrid"):
			return "hybrid"
		case strings.Contains(v, "onsite") || strings.Contains(v, "on-site") || strings.Contains(v, "on_site"):
			return "onsite"
		}
	}
	for _, boolKey := range []string{"isRemote", "remote", "telecommuting"} {
		if b, ok := m[boolKey].(bool); ok && b {
			return "remote"
		}
	}
	if locObj, ok := m["location"].(map[string]any); ok {
		if b, ok := locObj["remote"].(bool); ok && b {
			return "remote"
		}
	}
	lowerLoc := strings.ToLower(location)
	switch {
	case strings.Contains(lowerLoc, "remote"):
		return "remote"
	case strings.Contains(lowerLoc, "hybrid"):
		return "hybrid"
	case strings.Contains(lowerLoc, "on-site") || strings.Contains(lowerLoc, "onsite"):
		return "onsite"
	}
	return ""
}

func extractCompensation(m map[string]any) *domain.CompensationRange {
	if bs, ok := m["baseSalary"].(map[string]any); ok {
		cur := asString(bs["currency"])
		if val, ok := bs["value"].(map[string]any); ok {
			cr := &domain.CompensationRange{
				Min:      asFloat(val["minValue"]),
				Max:      asFloat(val["maxValue"]),
				Currency: cur,
				Period:   normalizePeriod(asString(val["unitText"])),
			}
			if cr.Min == 0 && cr.Max == 0 {
				v := asFloat(val["value"])
				cr.Min, cr.Max = v, v
			}
			if cr.Min > 0 || cr.Max > 0 {
				return cr
			}
		}
	}
	if sr, ok := m["salaryRange"].(map[string]any); ok {
		cr := &domain.CompensationRange{
			Min:      asFloat(sr["min"]),
			Max:      asFloat(sr["max"]),
			Currency: asString(sr["currency"]),
			Period:   normalizePeriod(asString(sr["interval"])),
		}
		if cr.Min > 0 || cr.Max > 0 {
			return cr
		}
	}
	if comp, ok := m["compensation"].(map[string]any); ok {
		if summary := asString(comp["compensationTierSummary"]); summary != "" {
			if parsed := parseSalaryText(summary); parsed != nil {
				return parsed
			}
		}
	}
	return nil
}

func extractJobFromHTMLRaw(data []byte) ([]rawJob, error) {
	doc, err := html.Parse(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("parse html: %w", err)
	}
	var raws []rawJob
	var nextData []string
	var metaSiteName string
	var walk func(n *html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.ElementNode && n.Data == "meta" {
			if hasAttr(n, "property", "og:site_name") || hasAttr(n, "name", "application-name") {
				if v := attrVal(n, "content"); v != "" && metaSiteName == "" {
					metaSiteName = strings.TrimSpace(v)
				}
			}
		}
		if n.Type == html.ElementNode && n.Data == "script" {
			if hasLDJSONType(n) {
				text := strings.TrimSpace(scriptText(n))
				if text != "" {
					var root any
					if json.Unmarshal([]byte(text), &root) == nil {
						var found []map[string]any
						collectJobPostings(root, &found)
						for _, block := range found {
							if raw, ok := rawJobFromAnyMap(block, ATSProbe{}); ok {
								if raw.ATSType == "" {
									raw.ATSType = "jsonld"
								}
								raws = append(raws, raw)
							}
						}
					}
				}
			} else if hasAttr(n, "id", "__NEXT_DATA__") {
				if text := strings.TrimSpace(scriptText(n)); text != "" {
					nextData = append(nextData, text)
				}
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(doc)

	if len(raws) > 0 {
		if raws[0].Description == "" {
			if text := trafilaturaDescription(data); text != "" {
				raws[0].Description = text
			}
		}
		if raws[0].Company == "" && metaSiteName != "" {
			raws[0].Company = metaSiteName
		}
		return raws, nil
	}

	for _, blob := range nextData {
		var root any
		if json.Unmarshal([]byte(blob), &root) != nil {
			continue
		}
		var found []map[string]any
		collectJobPostings(root, &found)
		for _, block := range found {
			if raw, ok := rawJobFromAnyMap(block, ATSProbe{}); ok {
				if raw.ATSType == "" {
					raw.ATSType = "next_data"
				}
				raws = append(raws, raw)
			}
		}
		if len(raws) > 0 {
			return raws, nil
		}
	}

	text := trafilaturaDescription(data)
	if text == "" {
		return nil, nil
	}
	title, company := extractHTMLTitleAndCompany(doc, metaSiteName)
	raws = append(raws, rawJob{
		Title:       title,
		Company:     company,
		Description: text,
	})
	return raws, nil
}

func collectJobPostings(v any, out *[]map[string]any) {
	switch x := v.(type) {
	case []any:
		for _, item := range x {
			collectJobPostings(item, out)
		}
	case map[string]any:
		if isJobPosting(x) {
			*out = append(*out, x)
			return
		}
		if graph, ok := x["@graph"].([]any); ok {
			collectJobPostings(graph, out)
		}
		if props, ok := x["props"].(map[string]any); ok {
			collectJobPostings(props, out)
		}
		if pageProps, ok := x["pageProps"].(map[string]any); ok {
			collectJobPostings(pageProps, out)
		}
		if jp, ok := x["jobPosting"].(map[string]any); ok {
			collectJobPostings(jp, out)
		}
		if job, ok := x["job"].(map[string]any); ok {
			collectJobPostings(job, out)
		}
	}
}

func isJobPosting(block map[string]any) bool {
	switch rt := block["@type"].(type) {
	case string:
		return strings.Contains(rt, "JobPosting")
	case []any:
		for _, item := range rt {
			if s, ok := item.(string); ok && strings.Contains(s, "JobPosting") {
				return true
			}
		}
	}
	return false
}

func trafilaturaDescription(data []byte) string {
	dr, err := trafilatura.Extract(bytes.NewReader(data), trafilatura.Options{
		InputEncoding:   "utf-8",
		ExcludeComments: true,
	})
	if err != nil || dr == nil {
		return ""
	}
	return strings.TrimSpace(dr.ContentText)
}

func normalizeJob(raw rawJob, probe ATSProbe, pageURL string, now time.Time) (domain.NormalizedJob, bool) {
	title := strings.TrimSpace(raw.Title)
	if title == "" {
		return domain.NormalizedJob{}, false
	}
	company := strings.TrimSpace(raw.Company)
	companySlug := compute.NormalizeCompanySlug(company)
	if companySlug == "" {
		companySlug = compute.NormalizeCompanySlug(probe.CompanySlug)
	}
	if company == "" && probe.CompanySlug != "" {
		company = titleFromSlug(probe.CompanySlug)
	}
	applyURL := resolveRelativeURL(pageURL, raw.ApplyURL)
	if applyURL == "" {
		applyURL = CanonicalizeURL(firstNonEmpty(probe.PostingURL, pageURL))
	}
	atsType := firstNonEmpty(raw.ATSType, probe.ATSType)
	externalID := firstNonEmpty(raw.ID, probe.ExternalID)
	description := strings.TrimSpace(raw.Description)
	workMode := strings.TrimSpace(raw.WorkMode)
	if workMode == "" {
		workMode = inferWorkMode(raw.Location, description)
	}
	comp := raw.Compensation
	if comp == nil {
		comp = parseSalaryText(description)
	}
	companyDomain := raw.CompanyDomain
	if companyDomain == "" && applyURL != "" {
		if host, ok := cleanDomain(applyURL); ok && !IsKnownATSOrBoardHost(host) {
			companyDomain = host
		}
	}

	normTitle := normalizeTitle(title)
	canonicalSeed := buildCanonicalSeed(atsType, companySlug, externalID, applyURL, normTitle)
	job := domain.NormalizedJob{
		CanonicalID:         compute.HashBLAKE3Hex([]byte(canonicalSeed)),
		SimHash64:           compute.SimHash64(description),
		Title:               title,
		NormalizedTitle:     normTitle,
		Company:             company,
		CompanySlug:         companySlug,
		CompanyDomain:       companyDomain,
		ApplyURL:            applyURL,
		ATSType:             atsType,
		LocationRaw:         strings.TrimSpace(raw.Location),
		WorkMode:            workMode,
		CompensationParsed:  comp,
		RequiredSkills:      uniqueNonEmpty(raw.RequiredSkills),
		OptionalSkills:      uniqueNonEmpty(raw.OptionalSkills),
		RawDescription:      description,
		DescriptionSections: splitDescriptionSections(description),
		FirstSeenAt:         now,
		LastSeenAt:          now,
		AssessmentSignals:   detectAssessmentSignals(description),
	}
	if applyURL != "" {
		srcID := firstNonEmpty(atsType, companyDomain, "url")
		job.SourceRefs = []domain.SourceRef{
			{SourceID: srcID, ExternalID: externalID, URL: applyURL, SeenAt: now},
		}
	}
	if posted, ok := parseDate(raw.PostedAt); ok {
		t := posted.UTC()
		job.PostedAt = &t
	}
	return job, true
}

func buildCanonicalSeed(atsType, companySlug, externalID, applyURL, normTitle string) string {
	switch {
	case isDirectATSSeed(atsType) && companySlug != "" && externalID != "":
		return "ats|" + atsType + "|" + companySlug + "|" + externalID
	case applyURL != "":
		return "url|" + CanonicalizeURL(applyURL)
	default:
		return "title|" + companySlug + "|" + normTitle
	}
}

func isDirectATSSeed(ats string) bool {
	switch strings.ToLower(ats) {
	case "greenhouse", "ashby", "lever", "workable", "smartrecruiters", "recruitee", "personio", "workday", "bamboohr", "breezy", "pinpoint":
		return true
	default:
		return false
	}
}

func computeSimHash64(text string) uint64 {
	words := strings.Fields(strings.ToLower(text))
	if len(words) == 0 {
		return 0
	}
	var weights [64]int
	addShingle := func(s string) {
		sum := blake3.Sum256([]byte(s))
		h := binary.LittleEndian.Uint64(sum[:8])
		for bit := 0; bit < 64; bit++ {
			if (h>>bit)&1 == 1 {
				weights[bit]++
			} else {
				weights[bit]--
			}
		}
	}
	if len(words) < 3 {
		for _, w := range words {
			addShingle(w)
		}
	} else {
		for i := 0; i <= len(words)-3; i++ {
			addShingle(words[i] + " " + words[i+1] + " " + words[i+2])
		}
	}
	var out uint64
	for bit := 0; bit < 64; bit++ {
		if weights[bit] > 0 {
			out |= uint64(1) << bit
		}
	}
	return out
}

func htmlToCleanText(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	// Greenhouse and some JSON-LD feeds double-escape HTML markup.
	if strings.Contains(s, "&lt;") && strings.Contains(s, "&gt;") {
		s = stdhtml.UnescapeString(s)
	}
	if !strings.Contains(s, "<") {
		return strings.TrimSpace(stdhtml.UnescapeString(s))
	}
	doc, err := html.Parse(strings.NewReader(s))
	if err != nil {
		return strings.TrimSpace(stdhtml.UnescapeString(s))
	}
	var b strings.Builder
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.ElementNode && (n.Data == "script" || n.Data == "style") {
			return
		}
		if n.Type == html.ElementNode {
			switch n.Data {
			case "br":
				b.WriteByte('\n')
			case "p", "div", "section", "ul", "ol", "h1", "h2", "h3", "h4", "tr":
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
			case "p", "h1", "h2", "h3", "h4", "li", "tr":
				b.WriteByte('\n')
			}
		}
	}
	walk(doc)
	lines := strings.Split(b.String(), "\n")
	var cleaned []string
	for _, line := range lines {
		t := strings.Join(strings.Fields(line), " ")
		if t != "" {
			cleaned = append(cleaned, t)
		}
	}
	return strings.Join(cleaned, "\n")
}

func splitDescriptionSections(desc string) domain.DescriptionSections {
	var secs domain.DescriptionSections
	if desc == "" {
		return secs
	}
	current := ""
	var mustBuf, niceBuf, aboutBuf, benBuf []string
	appendLine := func(line string) {
		switch current {
		case "must":
			mustBuf = append(mustBuf, line)
		case "nice":
			niceBuf = append(niceBuf, line)
		case "about":
			aboutBuf = append(aboutBuf, line)
		case "benefits":
			benBuf = append(benBuf, line)
		}
	}
	for _, line := range strings.Split(desc, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		lower := strings.ToLower(strings.TrimRight(trimmed, ":"))
		if len(lower) <= 48 && !strings.HasPrefix(lower, "- ") {
			switch {
			case strings.Contains(lower, "nice to have") || strings.Contains(lower, "bonus") || strings.Contains(lower, "preferred"):
				current = "nice"
				continue
			case strings.Contains(lower, "requirement") || strings.Contains(lower, "qualification") || strings.Contains(lower, "what you bring") || strings.Contains(lower, "must have") || strings.Contains(lower, "responsibilit"):
				current = "must"
				continue
			case strings.Contains(lower, "benefit") || strings.Contains(lower, "perk") || strings.Contains(lower, "what we offer"):
				current = "benefits"
				continue
			case strings.Contains(lower, "about ") || strings.Contains(lower, "who we are") || strings.Contains(lower, "company"):
				current = "about"
				continue
			}
		}
		appendLine(trimmed)
	}
	secs.MustHave = strings.Join(mustBuf, "\n")
	secs.NiceToHave = strings.Join(niceBuf, "\n")
	secs.About = strings.Join(aboutBuf, "\n")
	secs.Benefits = strings.Join(benBuf, "\n")
	return secs
}

func detectAssessmentSignals(desc string) []string {
	var hits []string
	for _, pat := range assessmentPatterns {
		if pat.re.MatchString(desc) {
			hits = append(hits, pat.label)
		}
	}
	return hits
}

func inferWorkMode(location, desc string) string {
	combined := strings.ToLower(location + " " + desc)
	switch {
	case strings.Contains(combined, "fully remote") || strings.Contains(strings.ToLower(location), "remote"):
		return "remote"
	case strings.Contains(strings.ToLower(location), "hybrid"):
		return "hybrid"
	case strings.Contains(strings.ToLower(location), "on-site") || strings.Contains(strings.ToLower(location), "onsite"):
		return "onsite"
	default:
		return ""
	}
}

func parseSalaryText(text string) *domain.CompensationRange {
	m := salaryRangeRE.FindStringSubmatch(text)
	if len(m) < 6 {
		return nil
	}
	cur := normalizeCurrency(firstNonEmpty(m[1], m[3]))
	minVal := parseSalaryNumber(m[2])
	maxVal := parseSalaryNumber(m[4])
	if minVal == 0 && maxVal == 0 {
		return nil
	}
	period := normalizePeriod(m[5])
	if period == "" && minVal >= 1000 {
		period = "annual"
	}
	return &domain.CompensationRange{
		Min:      minVal,
		Max:      maxVal,
		Currency: cur,
		Period:   period,
	}
}

func normalizeCurrency(raw string) string {
	switch strings.ToUpper(strings.TrimSpace(raw)) {
	case "$", "USD":
		return "USD"
	case "€", "EUR":
		return "EUR"
	case "£", "GBP":
		return "GBP"
	default:
		return strings.ToUpper(strings.TrimSpace(raw))
	}
}

func normalizePeriod(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "year", "yr", "annual", "annually", "per-year-salary":
		return "annual"
	case "month", "mo", "monthly":
		return "monthly"
	case "week", "wk", "weekly":
		return "weekly"
	case "day", "daily":
		return "daily"
	case "hour", "hr", "hourly":
		return "hourly"
	default:
		return ""
	}
}

func parseSalaryNumber(raw string) float64 {
	s := strings.ToLower(strings.TrimSpace(raw))
	mult := 1.0
	if strings.HasSuffix(s, "k") {
		mult = 1000.0
		s = strings.TrimSuffix(s, "k")
	}
	// Treat European thousands separators (e.g. "80.000") consistently with commas.
	if strings.Count(s, ".") >= 1 && !strings.Contains(s, ",") {
		parts := strings.Split(s, ".")
		if len(parts[len(parts)-1]) == 3 {
			s = strings.ReplaceAll(s, ".", "")
		}
	}
	s = strings.ReplaceAll(s, ",", "")
	v, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return 0
	}
	return v * mult
}

func hasLDJSONType(n *html.Node) bool {
	return strings.Contains(strings.ToLower(attrVal(n, "type")), "application/ld+json")
}

func hasAttr(n *html.Node, key, want string) bool {
	return strings.EqualFold(attrVal(n, key), want)
}

func attrVal(n *html.Node, key string) string {
	for _, attr := range n.Attr {
		if strings.EqualFold(attr.Key, key) {
			return attr.Val
		}
	}
	return ""
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func asString(v any) string {
	if s, ok := v.(string); ok {
		return strings.TrimSpace(s)
	}
	return ""
}

func asIDString(v any) string {
	switch x := v.(type) {
	case string:
		return strings.TrimSpace(x)
	case float64:
		if x == float64(int64(x)) {
			return strconv.FormatInt(int64(x), 10)
		}
		return strconv.FormatFloat(x, 'f', -1, 64)
	case json.Number:
		return x.String()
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
		return parseSalaryNumber(x)
	default:
		return 0
	}
}

func asDateString(v any) string {
	switch x := v.(type) {
	case string:
		return strings.TrimSpace(x)
	case float64:
		// Lever encodes createdAt as millisecond Unix epoch timestamps.
		ms := int64(x)
		if ms > 1_000_000_000_000 {
			return time.UnixMilli(ms).UTC().Format(time.RFC3339)
		}
		if ms > 1_000_000_000 {
			return time.Unix(ms, 0).UTC().Format(time.RFC3339)
		}
		return ""
	default:
		return ""
	}
}

func extractIdentifier(v any) string {
	switch x := v.(type) {
	case string, float64:
		return asIDString(x)
	case map[string]any:
		return asIDString(x["value"])
	default:
		return ""
	}
}

func appendStringList(dst []string, v any) []string {
	switch x := v.(type) {
	case string:
		for _, part := range strings.Split(x, ",") {
			if t := strings.TrimSpace(part); t != "" {
				dst = append(dst, t)
			}
		}
	case []any:
		for _, item := range x {
			if s, ok := item.(string); ok {
				if t := strings.TrimSpace(s); t != "" {
					dst = append(dst, t)
				}
			}
		}
	}
	return dst
}

func uniqueNonEmpty(in []string) []string {
	seen := make(map[string]struct{}, len(in))
	out := make([]string, 0, len(in))
	for _, s := range in {
		t := strings.TrimSpace(s)
		if t == "" {
			continue
		}
		key := strings.ToLower(t)
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, t)
	}
	return out
}

func normalizeTitle(title string) string {
	return strings.Join(strings.Fields(strings.ToLower(title)), " ")
}

func slugify(s string) string {
	var b strings.Builder
	lastDash := false
	for _, r := range strings.ToLower(strings.TrimSpace(s)) {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9'):
			b.WriteRune(r)
			lastDash = false
		default:
			if !lastDash && b.Len() > 0 {
				b.WriteByte('-')
				lastDash = true
			}
		}
	}
	return strings.Trim(b.String(), "-")
}

func titleFromSlug(slug string) string {
	parts := strings.Split(slug, "-")
	for i, p := range parts {
		if len(p) > 0 {
			parts[i] = strings.ToUpper(p[:1]) + p[1:]
		}
	}
	return strings.Join(parts, " ")
}

func cleanDomain(rawURL string) (string, bool) {
	s := strings.TrimSpace(rawURL)
	if s == "" {
		return "", false
	}
	if !strings.Contains(s, "://") {
		s = "https://" + s
	}
	u, err := url.Parse(s)
	if err != nil || u.Hostname() == "" {
		return "", false
	}
	host := strings.ToLower(u.Hostname())
	host = strings.TrimPrefix(host, "www.")
	return host, true
}

func parseDate(s string) (time.Time, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return time.Time{}, false
	}
	for _, layout := range dateLayouts {
		if t, err := time.Parse(layout, s); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}

func nodeText(n *html.Node) string {
	var b strings.Builder
	var walk func(n *html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.TextNode {
			b.WriteString(n.Data)
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(n)
	return b.String()
}

func scriptText(n *html.Node) string {
	var b strings.Builder
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if c.Type == html.TextNode {
			b.WriteString(c.Data)
		}
	}
	return b.String()
}

func extractHTMLTitleAndCompany(doc *html.Node, metaSiteName string) (title, company string) {
	var h1Title, docTitle string
	var find func(n *html.Node)
	find = func(n *html.Node) {
		if n.Type == html.ElementNode {
			switch n.Data {
			case "h1":
				if h1Title == "" {
					h1Title = strings.TrimSpace(nodeText(n))
				}
			case "title":
				if docTitle == "" {
					docTitle = strings.TrimSpace(nodeText(n))
				}
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			find(c)
		}
	}
	find(doc)

	company = strings.TrimSpace(metaSiteName)
	if docTitle != "" {
		for _, sep := range []string{" | ", " - ", " — ", " – "} {
			if left, right, ok := strings.Cut(docTitle, sep); ok {
				if h1Title == "" {
					h1Title = strings.TrimSpace(left)
				}
				if company == "" {
					company = strings.TrimSpace(right)
				}
				break
			}
		}
	}
	title = firstNonEmpty(h1Title, docTitle)
	return title, company
}
