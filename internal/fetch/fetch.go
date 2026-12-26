// Package fetch normalizes single job postings from ATS JSON API responses
// and from HTML pages (schema.org JSON-LD or trafilatura-extracted text)
// into domain.NormalizedJob values.
package fetch

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"golang.org/x/net/html"

	"github.com/markusmobius/go-trafilatura/v2"

	"github.com/pya-h/JobMate/internal/domain"
)

const (
	// maxFetchResponseBytes caps a single fetched page so a hostile server
	// cannot exhaust memory.
	maxFetchResponseBytes = 10 * 1024 * 1024

	fetchTimeoutDefault = 30 * time.Second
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
	if opts.HTTPClient == nil {
		opts.HTTPClient = &http.Client{}
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	return &Fetcher{
		client:  opts.HTTPClient,
		timeout: opts.Timeout,
		now:     opts.Now,
	}
}

// ExtractJobFromHTML extracts the first job posting from an HTML page.
// schema.org JSON-LD postings take precedence; pages without JSON-LD use
// the trafilatura-extracted main text as the description.
func ExtractJobFromHTML(data []byte) (domain.NormalizedJob, bool, error) {
	raws, err := extractJobFromHTMLRaw(data)
	if err != nil {
		return domain.NormalizedJob{}, false, err
	}
	now := time.Now()
	for _, raw := range raws {
		if job, ok := normalizeJob(raw, now); ok {
			return job, true, nil
		}
	}
	return domain.NormalizedJob{}, false, nil
}

// FetchJob fetches target (an http or https URL) and normalizes the first
// job posting found in the response. The second return is false when the
// response contains no job posting.
func (f *Fetcher) FetchJob(ctx context.Context, target string) (domain.NormalizedJob, bool, error) {
	if target == "" {
		return domain.NormalizedJob{}, false, domain.NewError(domain.ErrKindValidationFailed, "fetch.FetchJob", "target url is required", nil)
	}
	u, err := url.Parse(target)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return domain.NormalizedJob{}, false, domain.NewError(domain.ErrKindValidationFailed, "fetch.FetchJob", fmt.Sprintf("target must be an absolute http or https url: %s", target), nil)
	}
	ctx, cancel := context.WithTimeout(ctx, f.timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return domain.NormalizedJob{}, false, domain.NewError(domain.ErrKindTransport, "fetch.FetchJob", fmt.Sprintf("build request: %v", err), err)
	}
	resp, err := f.client.Do(req)
	if err != nil {
		return domain.NormalizedJob{}, false, domain.NewError(domain.ErrKindTransport, "fetch.FetchJob", fmt.Sprintf("fetch %s: %v", target, err), err)
	}
	if resp == nil {
		return domain.NormalizedJob{}, false, domain.NewError(domain.ErrKindTransport, "fetch.FetchJob", "client returned no response", nil)
	}
	// The body is drained by the time this defer runs, so a close error
	// cannot be acted on.
	defer resp.Body.Close() //nolint:errcheck
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return domain.NormalizedJob{}, false, domain.NewError(domain.ErrKindTransport, "fetch.FetchJob", fmt.Sprintf("fetch %s: status %d", target, resp.StatusCode), nil)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxFetchResponseBytes+1))
	if err != nil {
		return domain.NormalizedJob{}, false, domain.NewError(domain.ErrKindTransport, "fetch.FetchJob", fmt.Sprintf("read response: %v", err), err)
	}
	if int64(len(body)) > maxFetchResponseBytes {
		return domain.NormalizedJob{}, false, domain.NewError(domain.ErrKindTransport, "fetch.FetchJob", "response exceeds max size", nil)
	}
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 {
		return domain.NormalizedJob{}, false, nil
	}
	if trimmed[0] == '{' || trimmed[0] == '[' {
		raws, rawErr := extractJobFromJSONData(trimmed)
		if rawErr != nil {
			return domain.NormalizedJob{}, false, domain.NewError(domain.ErrKindValidationFailed, "fetch.FetchJob", rawErr.Error(), rawErr)
		}
		for _, raw := range raws {
			if job, ok := normalizeJob(raw, f.now()); ok {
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
		if job, ok := normalizeJob(raw, f.now()); ok {
			return job, true, nil
		}
	}
	return domain.NormalizedJob{}, false, nil
}

// rawJob is the shared input shape for ATS JSON API payloads and
// schema.org JSON-LD blocks.
type rawJob struct {
	ID             string   `json:"id"`
	Title          string   `json:"title"`
	Company        string   `json:"company"`
	CompanyName    string   `json:"company_name"`
	ApplyURL       string   `json:"apply_url"`
	URL            string   `json:"url"`
	Description    string   `json:"description"`
	Text           string   `json:"text"`
	Location       string   `json:"location"`
	PostedAt       string   `json:"posted_at"`
	DatePosted     string   `json:"datePosted"`
	DatePublished  string   `json:"datePublished"`
	RequiredSkills []string `json:"required_skills"`
	OptionalSkills []string `json:"optional_skills"`
	NiceToHave     []string `json:"nice_to_have"`
	Keywords       []string `json:"keywords"`
	Skills         []string `json:"skills"`
	WorkMode       string   `json:"work_mode"`
	ATSType        string   `json:"ats_type"`
}

func extractJobFromJSONData(data []byte) ([]rawJob, error) {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || (trimmed[0] != '{' && trimmed[0] != '[') {
		return nil, fmt.Errorf("expected a json object or array")
	}
	if trimmed[0] == '[' {
		var arr []rawJob
		if err := json.Unmarshal(trimmed, &arr); err != nil {
			return nil, fmt.Errorf("decode json array: %w", err)
		}
		return arr, nil
	}
	var single rawJob
	if err := json.Unmarshal(trimmed, &single); err != nil {
		return nil, fmt.Errorf("decode json object: %w", err)
	}
	return []rawJob{single}, nil
}

func extractJobFromHTMLRaw(data []byte) ([]rawJob, error) {
	doc, err := html.Parse(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("parse html: %w", err)
	}
	var raws []rawJob
	var walk func(n *html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.ElementNode && n.Data == "script" && hasLDJSONType(n) {
			text := scriptText(n)
			if strings.TrimSpace(text) == "" {
				return
			}
			var block map[string]any
			if blockErr := json.Unmarshal([]byte(text), &block); blockErr != nil {
				// A malformed block must not fail the whole page.
				return
			}
			if !isJobPosting(block) {
				return
			}
			if raw, ok := rawJobFromMap(block); ok {
				raws = append(raws, raw)
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(doc)
	if len(raws) > 0 {
		// A JSON-LD block without a description falls back to the
		// trafilatura-extracted main text.
		if raws[0].Description == "" {
			if text := trafilaturaDescription(data); text != "" {
				raws[0].Description = text
			}
		}
		return raws, nil
	}
	text := trafilaturaDescription(data)
	if text == "" {
		return nil, nil
	}
	raws = append(raws, rawJob{Title: htmlTitleFromNode(doc), Description: text})
	return raws, nil
}

// trafilaturaDescription extracts the main text of a page with trafilatura.
// Pages without extractable text return an empty string.
func trafilaturaDescription(data []byte) string {
	dr, err := trafilatura.Extract(bytes.NewReader(data), trafilatura.Options{
		InputEncoding:   "utf-8",
		ExcludeComments: true,
	})
	if err != nil {
		return ""
	}
	return strings.TrimSpace(dr.ContentText)
}

func hasLDJSONType(n *html.Node) bool {
	for _, attr := range n.Attr {
		if attr.Key == "type" && strings.Contains(attr.Val, "application/ld+json") {
			return true
		}
	}
	return false
}

func isJobPosting(block map[string]any) bool {
	rt, ok := block["@type"].(string)
	return ok && strings.Contains(rt, "JobPosting")
}

func rawJobFromMap(block map[string]any) (rawJob, bool) {
	var raw rawJob
	if s, ok := block["name"].(string); ok && s != "" {
		raw.Title = s
	}
	if s, ok := block["title"].(string); ok && raw.Title == "" {
		raw.Title = s
	}
	if s, ok := block["description"].(string); ok {
		raw.Description = s
	}
	if s, ok := block["url"].(string); ok && raw.ApplyURL == "" {
		raw.ApplyURL = s
	}
	if s, ok := block["id"].(string); ok {
		raw.ID = s
	}
	if s, ok := block["company"].(string); ok {
		raw.Company = s
	}
	if s, ok := block["jobLocation"].(string); ok {
		raw.Location = s
	}
	if s, ok := block["datePublished"].(string); ok {
		raw.DatePublished = s
	}
	if k, ok := block["keywords"].([]any); ok {
		for _, item := range k {
			if s, ok := item.(string); ok {
				raw.Keywords = append(raw.Keywords, s)
			}
		}
	}
	if raw.Title == "" {
		return raw, false
	}
	return raw, true
}

func normalizeJob(raw rawJob, now time.Time) (domain.NormalizedJob, bool) {
	title := strings.TrimSpace(raw.Title)
	if title == "" {
		return domain.NormalizedJob{}, false
	}
	company := strings.TrimSpace(raw.Company)
	if company == "" {
		company = strings.TrimSpace(raw.CompanyName)
	}
	applyURL := strings.TrimSpace(raw.ApplyURL)
	if applyURL == "" {
		applyURL = strings.TrimSpace(raw.URL)
	}
	description := firstNonEmpty(raw.Description, raw.Text)
	required := raw.RequiredSkills
	if len(required) == 0 {
		required = raw.Skills
	}
	if len(required) == 0 {
		required = raw.Keywords
	}
	optional := raw.OptionalSkills
	if len(optional) == 0 {
		optional = raw.NiceToHave
	}
	job := domain.NormalizedJob{
		CanonicalID:     canonicalID(raw, applyURL),
		Title:           title,
		NormalizedTitle: normalizeTitle(title),
		Company:         company,
		CompanySlug:     slugify(company),
		ApplyURL:        applyURL,
		ATSType:         raw.ATSType,
		LocationRaw:     raw.Location,
		WorkMode:        raw.WorkMode,
		RequiredSkills:  required,
		OptionalSkills:  optional,
		RawDescription:  description,
		FirstSeenAt:     now,
		LastSeenAt:      now,
		SourceRefs: []domain.SourceRef{
			{SourceID: applyURL, ExternalID: raw.ID, URL: applyURL, SeenAt: now},
		},
	}
	if host, ok := applyURLHost(applyURL); ok {
		job.CompanyDomain = host
	}
	if posted, ok := parseDate(firstNonEmpty(raw.PostedAt, raw.DatePosted, raw.DatePublished)); ok {
		t := posted
		job.PostedAt = &t
	}
	return job, true
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

func normalizeTitle(title string) string {
	return strings.Join(strings.Fields(strings.ToLower(title)), " ")
}

func slugify(s string) string {
	var b strings.Builder
	lastDash := false
	for _, r := range strings.ToLower(strings.TrimSpace(s)) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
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

func canonicalID(raw rawJob, applyURL string) string {
	if raw.ID != "" {
		return raw.ID
	}
	if applyURL != "" {
		if u, uErr := url.Parse(applyURL); uErr == nil {
			p := strings.Trim(u.Path, "/")
			if p != "" {
				return slugify(p)
			}
		}
	}
	return "job"
}

func applyURLHost(rawURL string) (string, bool) {
	u, err := url.Parse(rawURL)
	if err != nil || u.Host == "" {
		return "", false
	}
	return u.Hostname(), true
}

func parseDate(s string) (time.Time, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return time.Time{}, false
	}
	layouts := []string{time.RFC3339, "2006-01-02T15:04:05Z07:00", "2006-01-02 15:04:05", "2006-01-02", "Mon, 02 Jan 2006 15:04:05 GMT"}
	for _, layout := range layouts {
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

// scriptText returns the raw text of a script element, which the HTML
// parser models as an element node holding the script body.
func scriptText(n *html.Node) string {
	var b strings.Builder
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if c.Type == html.TextNode || c.Type == html.ElementNode {
			b.WriteString(c.Data)
		}
	}
	return b.String()
}

func htmlTitleFromNode(doc *html.Node) string {
	var title string
	var find func(n *html.Node)
	find = func(n *html.Node) {
		if n.Type == html.ElementNode {
			switch n.Data {
			case "title":
				if title == "" {
					title = strings.TrimSpace(nodeText(n))
				}
			case "h1", "h2":
				if title == "" {
					title = strings.TrimSpace(nodeText(n))
				}
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			find(c)
		}
	}
	find(doc)
	return title
}
