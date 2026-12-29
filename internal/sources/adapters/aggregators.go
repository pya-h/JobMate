package adapters

import (
	"context"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"net/url"
	"strings"
	"time"

	"golang.org/x/net/html"

	"github.com/pya-h/JobMate/internal/domain"
	"github.com/pya-h/JobMate/internal/sources/registry"
)

// Remotive: GET https://remotive.com/api/remote-jobs
type remotiveAdapter struct{ now func() time.Time }

func (a remotiveAdapter) Name() string { return "remotive" }

func (a remotiveAdapter) Fetch(ctx context.Context, src registry.Source, httpc *registry.Client) (FetchResult, error) {
	resp, err := httpc.Get(ctx, src.EndpointURL, "application/json", src.ETag, src.LastModified)
	if err != nil {
		return FetchResult{StatusCode: resp.StatusCode}, formatRespErr("remotive", err)
	}
	res := FetchResult{
		StatusCode:   resp.StatusCode,
		NotModified:  resp.NotModified,
		ETag:         resp.ETag,
		LastModified: resp.LastModified,
		Attribution:  "Source: Remotive (remotive.com)",
	}
	if resp.NotModified {
		return res, nil
	}
	var payload struct {
		Jobs []struct {
			ID                        any      `json:"id"`
			URL                       string   `json:"url"`
			Title                     string   `json:"title"`
			CompanyName               string   `json:"company_name"`
			Tags                      []string `json:"tags"`
			PublicationDate           string   `json:"publication_date"`
			CandidateRequiredLocation string   `json:"candidate_required_location"`
			Salary                    string   `json:"salary"`
			Description               string   `json:"description"`
		} `json:"jobs"`
	}
	if err := json.Unmarshal(resp.Body, &payload); err != nil {
		return res, domain.NewError(domain.ErrKindValidationFailed, "remotive", "invalid json", err)
	}
	now := a.now()
	for _, j := range payload.Jobs {
		loc := firstNonEmpty(j.CandidateRequiredLocation, "Remote")
		job, ok := buildNormalizedJob(src, "remotive", asStr(j.ID), j.Title, j.CompanyName, j.URL, loc, j.Description, parseDateValue(j.PublicationDate), parseSalaryText(j.Salary), j.Tags, now)
		if !ok {
			continue
		}
		if job.WorkMode == "" {
			job.WorkMode = "remote"
		}
		res.Jobs = append(res.Jobs, job)
		res.DiscoveredURLs = append(res.DiscoveredURLs, j.URL)
		res.DiscoveredURLs = append(res.DiscoveredURLs, extractURLsFromText(j.Description)...)
	}
	return res, nil
}

// RemoteOK: GET https://remoteok.com/api (element 0 holds terms/attribution).
type remoteOKAdapter struct{ now func() time.Time }

func (a remoteOKAdapter) Name() string { return "remoteok" }

func (a remoteOKAdapter) Fetch(ctx context.Context, src registry.Source, httpc *registry.Client) (FetchResult, error) {
	resp, err := httpc.Get(ctx, src.EndpointURL, "application/json", src.ETag, src.LastModified)
	if err != nil {
		return FetchResult{StatusCode: resp.StatusCode}, formatRespErr("remoteok", err)
	}
	res := FetchResult{
		StatusCode:   resp.StatusCode,
		NotModified:  resp.NotModified,
		ETag:         resp.ETag,
		LastModified: resp.LastModified,
		Attribution:  "Source: RemoteOK (remoteok.com)",
	}
	if resp.NotModified {
		return res, nil
	}
	var items []map[string]any
	if err := json.Unmarshal(resp.Body, &items); err != nil {
		return res, domain.NewError(domain.ErrKindValidationFailed, "remoteok", "invalid json", err)
	}
	now := a.now()
	for _, m := range items {
		// Skip the legal/terms metadata object at index 0.
		if _, hasLegal := m["legal"]; hasLegal {
			continue
		}
		title := firstNonEmpty(asStr(m["position"]), asStr(m["title"]))
		applyURL := firstNonEmpty(asStr(m["apply_url"]), asStr(m["url"]))
		if title == "" || applyURL == "" {
			continue
		}
		var comp *domain.CompensationRange
		if lo, hi := asFloat(m["salary_min"]), asFloat(m["salary_max"]); lo > 0 || hi > 0 {
			comp = &domain.CompensationRange{Min: lo, Max: hi, Currency: "USD", Period: "annual"}
		}
		var tags []string
		if rawTags, ok := m["tags"].([]any); ok {
			for _, t := range rawTags {
				if s := asStr(t); s != "" {
					tags = append(tags, s)
				}
			}
		}
		loc := firstNonEmpty(asStr(m["location"]), "Remote")
		desc := asStr(m["description"])
		job, ok := buildNormalizedJob(src, "remoteok", asStr(m["id"]), title, asStr(m["company"]), applyURL, loc, desc, parseDateValue(asStr(m["date"])), comp, tags, now)
		if !ok {
			continue
		}
		if job.WorkMode == "" {
			job.WorkMode = "remote"
		}
		res.Jobs = append(res.Jobs, job)
		if u := asStr(m["apply_url"]); u != "" {
			res.DiscoveredURLs = append(res.DiscoveredURLs, u)
		}
		if u := asStr(m["url"]); u != "" {
			res.DiscoveredURLs = append(res.DiscoveredURLs, u)
		}
	}
	return res, nil
}

// Himalayas: GET https://himalayas.app/jobs/api
type himalayasAdapter struct{ now func() time.Time }

func (a himalayasAdapter) Name() string { return "himalayas" }

func (a himalayasAdapter) Fetch(ctx context.Context, src registry.Source, httpc *registry.Client) (FetchResult, error) {
	resp, err := httpc.Get(ctx, src.EndpointURL, "application/json", src.ETag, src.LastModified)
	if err != nil {
		return FetchResult{StatusCode: resp.StatusCode}, formatRespErr("himalayas", err)
	}
	res := FetchResult{
		StatusCode:   resp.StatusCode,
		NotModified:  resp.NotModified,
		ETag:         resp.ETag,
		LastModified: resp.LastModified,
		Attribution:  "Source: Himalayas (himalayas.app)",
	}
	if resp.NotModified {
		return res, nil
	}
	var payload struct {
		Jobs []struct {
			GUID                 string   `json:"guid"`
			Title                string   `json:"title"`
			CompanyName          string   `json:"companyName"`
			ApplicationLink      string   `json:"applicationLink"`
			PubDate              any      `json:"pubDate"`
			LocationRestrictions []string `json:"locationRestrictions"`
			MinSalary            float64  `json:"minSalary"`
			MaxSalary            float64  `json:"maxSalary"`
			Currency             string   `json:"currency"`
			Description          string   `json:"description"`
			Excerpt              string   `json:"excerpt"`
			Categories           []string `json:"categories"`
		} `json:"jobs"`
	}
	if err := json.Unmarshal(resp.Body, &payload); err != nil {
		return res, domain.NewError(domain.ErrKindValidationFailed, "himalayas", "invalid json", err)
	}
	now := a.now()
	for _, j := range payload.Jobs {
		loc := strings.Join(j.LocationRestrictions, ", ")
		if loc == "" {
			loc = "Worldwide Remote"
		}
		var comp *domain.CompensationRange
		if j.MinSalary > 0 || j.MaxSalary > 0 {
			comp = &domain.CompensationRange{Min: j.MinSalary, Max: j.MaxSalary, Currency: j.Currency, Period: "annual"}
		}
		var posted *time.Time
		switch v := j.PubDate.(type) {
		case float64:
			posted = parseEpochMs(int64(v))
		case string:
			posted = parseDateValue(v)
		}
		applyURL := firstNonEmpty(j.ApplicationLink, j.GUID)
		desc := firstNonEmpty(j.Description, j.Excerpt)
		job, ok := buildNormalizedJob(src, "himalayas", j.GUID, j.Title, j.CompanyName, applyURL, loc, desc, posted, comp, j.Categories, now)
		if !ok {
			continue
		}
		if job.WorkMode == "" {
			job.WorkMode = "remote"
		}
		res.Jobs = append(res.Jobs, job)
		if j.ApplicationLink != "" {
			res.DiscoveredURLs = append(res.DiscoveredURLs, j.ApplicationLink)
		}
	}
	return res, nil
}

// Jobicy: GET https://jobicy.com/api/v2/remote-jobs
type jobicyAdapter struct{ now func() time.Time }

func (a jobicyAdapter) Name() string { return "jobicy" }

func (a jobicyAdapter) Fetch(ctx context.Context, src registry.Source, httpc *registry.Client) (FetchResult, error) {
	resp, err := httpc.Get(ctx, src.EndpointURL, "application/json", src.ETag, src.LastModified)
	if err != nil {
		return FetchResult{StatusCode: resp.StatusCode}, formatRespErr("jobicy", err)
	}
	res := FetchResult{
		StatusCode:   resp.StatusCode,
		NotModified:  resp.NotModified,
		ETag:         resp.ETag,
		LastModified: resp.LastModified,
		Attribution:  "Source: Jobicy (jobicy.com)",
	}
	if resp.NotModified {
		return res, nil
	}
	var payload struct {
		Jobs []struct {
			ID              any      `json:"id"`
			URL             string   `json:"url"`
			JobTitle        string   `json:"jobTitle"`
			CompanyName     string   `json:"companyName"`
			JobGeo          string   `json:"jobGeo"`
			PubDate         string   `json:"pubDate"`
			JobDescription  string   `json:"jobDescription"`
			JobExcerpt      string   `json:"jobExcerpt"`
			AnnualSalaryMin any      `json:"annualSalaryMin"`
			AnnualSalaryMax any      `json:"annualSalaryMax"`
			SalaryCurrency  string   `json:"salaryCurrency"`
			JobIndustry     []string `json:"jobIndustry"`
		} `json:"jobs"`
	}
	if err := json.Unmarshal(resp.Body, &payload); err != nil {
		return res, domain.NewError(domain.ErrKindValidationFailed, "jobicy", "invalid json", err)
	}
	now := a.now()
	for _, j := range payload.Jobs {
		var comp *domain.CompensationRange
		lo, hi := asFloat(j.AnnualSalaryMin), asFloat(j.AnnualSalaryMax)
		if lo > 0 || hi > 0 {
			comp = &domain.CompensationRange{Min: lo, Max: hi, Currency: j.SalaryCurrency, Period: "annual"}
		}
		desc := firstNonEmpty(j.JobDescription, j.JobExcerpt)
		job, ok := buildNormalizedJob(src, "jobicy", asStr(j.ID), j.JobTitle, j.CompanyName, j.URL, firstNonEmpty(j.JobGeo, "Remote"), desc, parseDateValue(j.PubDate), comp, j.JobIndustry, now)
		if !ok {
			continue
		}
		if job.WorkMode == "" {
			job.WorkMode = "remote"
		}
		res.Jobs = append(res.Jobs, job)
		res.DiscoveredURLs = append(res.DiscoveredURLs, j.URL)
	}
	return res, nil
}

// Arbeitnow: GET https://www.arbeitnow.com/api/job-board-api
type arbeitnowAdapter struct{ now func() time.Time }

func (a arbeitnowAdapter) Name() string { return "arbeitnow" }

func (a arbeitnowAdapter) Fetch(ctx context.Context, src registry.Source, httpc *registry.Client) (FetchResult, error) {
	resp, err := httpc.Get(ctx, src.EndpointURL, "application/json", src.ETag, src.LastModified)
	if err != nil {
		return FetchResult{StatusCode: resp.StatusCode}, formatRespErr("arbeitnow", err)
	}
	res := FetchResult{
		StatusCode:   resp.StatusCode,
		NotModified:  resp.NotModified,
		ETag:         resp.ETag,
		LastModified: resp.LastModified,
		Attribution:  "Source: Arbeitnow (arbeitnow.com)",
	}
	if resp.NotModified {
		return res, nil
	}
	var payload struct {
		Data []struct {
			Slug        string   `json:"slug"`
			CompanyName string   `json:"company_name"`
			Title       string   `json:"title"`
			Description string   `json:"description"`
			Remote      bool     `json:"remote"`
			URL         string   `json:"url"`
			Tags        []string `json:"tags"`
			Location    string   `json:"location"`
			CreatedAt   int64    `json:"created_at"`
		} `json:"data"`
	}
	if err := json.Unmarshal(resp.Body, &payload); err != nil {
		return res, domain.NewError(domain.ErrKindValidationFailed, "arbeitnow", "invalid json", err)
	}
	now := a.now()
	for _, j := range payload.Data {
		loc := j.Location
		if j.Remote && !strings.Contains(strings.ToLower(loc), "remote") {
			loc = strings.TrimSpace(loc + " Remote")
		}
		job, ok := buildNormalizedJob(src, "arbeitnow", j.Slug, j.Title, j.CompanyName, j.URL, loc, j.Description, parseEpochMs(j.CreatedAt), nil, j.Tags, now)
		if !ok {
			continue
		}
		if j.Remote {
			job.WorkMode = "remote"
		}
		res.Jobs = append(res.Jobs, job)
		res.DiscoveredURLs = append(res.DiscoveredURLs, j.URL)
		res.DiscoveredURLs = append(res.DiscoveredURLs, extractURLsFromText(j.Description)...)
	}
	return res, nil
}

// RSS / Atom feed adapter (WeWorkRemotely and arbitrary remote RSS/Atom feeds).
type rssAdapter struct{ now func() time.Time }

func (a rssAdapter) Name() string { return "rss" }

func (a rssAdapter) Fetch(ctx context.Context, src registry.Source, httpc *registry.Client) (FetchResult, error) {
	resp, err := httpc.Get(ctx, src.EndpointURL, "application/rss+xml, application/atom+xml, application/xml, text/xml;q=0.9", src.ETag, src.LastModified)
	if err != nil {
		return FetchResult{StatusCode: resp.StatusCode}, formatRespErr("rss", err)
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
	jobs, urls, err := ParseFeedXML(src, resp.Body, a.now())
	if err != nil {
		return res, err
	}
	res.Jobs = jobs
	res.DiscoveredURLs = urls
	return res, nil
}

// ParseFeedXML parses RSS 2.0 or Atom XML feeds into NormalizedJobs.
func ParseFeedXML(src registry.Source, body []byte, now time.Time) ([]domain.NormalizedJob, []string, error) {
	// Try RSS 2.0 first.
	var rss struct {
		Channel struct {
			Items []struct {
				Title       string `xml:"title"`
				Link        string `xml:"link"`
				GUID        string `xml:"guid"`
				Description string `xml:"description"`
				PubDate     string `xml:"pubDate"`
				Region      string `xml:"region"`
				Type        string `xml:"type"`
			} `xml:"item"`
		} `xml:"channel"`
	}
	if err := xml.Unmarshal(body, &rss); err == nil && len(rss.Channel.Items) > 0 {
		jobs := make([]domain.NormalizedJob, 0, len(rss.Channel.Items))
		var urls []string
		for _, it := range rss.Channel.Items {
			company, title := splitCompanyTitle(it.Title, src.Name)
			link := resolveAbsURL(src.EndpointURL, firstNonEmpty(it.Link, it.GUID))
			job, ok := buildNormalizedJob(src, "rss", firstNonEmpty(it.GUID, link), title, company, link, it.Region, it.Description, parseDateValue(it.PubDate), nil, nil, now)
			if !ok {
				continue
			}
			jobs = append(jobs, job)
			urls = append(urls, link)
			urls = append(urls, extractURLsFromText(it.Description)...)
		}
		return jobs, uniqueStrings(urls), nil
	}

	// Fallback: Atom feed.
	var atom struct {
		Entries []struct {
			ID      string `xml:"id"`
			Title   string `xml:"title"`
			Updated string `xml:"updated"`
			Summary string `xml:"summary"`
			Content string `xml:"content"`
			Links   []struct {
				Href string `xml:"href,attr"`
				Rel  string `xml:"rel,attr"`
			} `xml:"link"`
		} `xml:"entry"`
	}
	if err := xml.Unmarshal(body, &atom); err != nil {
		return nil, nil, domain.NewError(domain.ErrKindValidationFailed, "rss", "invalid rss/atom xml", err)
	}
	jobs := make([]domain.NormalizedJob, 0, len(atom.Entries))
	var urls []string
	for _, e := range atom.Entries {
		var link string
		for _, l := range e.Links {
			if l.Href != "" && (l.Rel == "" || l.Rel == "alternate") {
				link = l.Href
				break
			}
		}
		if link == "" {
			link = e.ID
		}
		link = resolveAbsURL(src.EndpointURL, link)
		company, title := splitCompanyTitle(e.Title, src.Name)
		desc := firstNonEmpty(e.Content, e.Summary)
		job, ok := buildNormalizedJob(src, "rss", firstNonEmpty(e.ID, link), title, company, link, "", desc, parseDateValue(e.Updated), nil, nil, now)
		if !ok {
			continue
		}
		jobs = append(jobs, job)
		urls = append(urls, link)
		urls = append(urls, extractURLsFromText(desc)...)
	}
	return jobs, uniqueStrings(urls), nil
}

func splitCompanyTitle(raw, fallbackCompany string) (company, title string) {
	s := strings.TrimSpace(raw)
	if left, right, ok := strings.Cut(s, ": "); ok && left != "" && right != "" {
		return strings.TrimSpace(left), strings.TrimSpace(right)
	}
	return fallbackCompany, s
}

// HN Algolia: fetches latest "Ask HN: Who is hiring?" thread and extracts ATS
// links & posting headers from top-level comments.
type hnAlgoliaAdapter struct{ now func() time.Time }

func (a hnAlgoliaAdapter) Name() string { return "hn_algolia" }

func (a hnAlgoliaAdapter) Fetch(ctx context.Context, src registry.Source, httpc *registry.Client) (FetchResult, error) {
	resp, err := httpc.Get(ctx, src.EndpointURL, "application/json", src.ETag, src.LastModified)
	if err != nil {
		return FetchResult{StatusCode: resp.StatusCode}, formatRespErr("hn_algolia", err)
	}
	res := FetchResult{
		StatusCode:   resp.StatusCode,
		NotModified:  resp.NotModified,
		ETag:         resp.ETag,
		LastModified: resp.LastModified,
		Attribution:  "Source: Hacker News Who Is Hiring",
	}
	if resp.NotModified {
		return res, nil
	}
	var search struct {
		Hits []struct {
			ObjectID string `json:"objectID"`
			Title    string `json:"title"`
		} `json:"hits"`
	}
	if err := json.Unmarshal(resp.Body, &search); err != nil {
		return res, domain.NewError(domain.ErrKindValidationFailed, "hn_algolia", "invalid search json", err)
	}
	if len(search.Hits) == 0 {
		return res, nil
	}
	storyID := ""
	for _, h := range search.Hits {
		if h.ObjectID != "" && strings.Contains(strings.ToLower(h.Title), "who is hiring") {
			storyID = h.ObjectID
			break
		}
	}
	if storyID == "" {
		storyID = search.Hits[0].ObjectID
	}
	if storyID == "" {
		return res, nil
	}
	itemOrigin := "https://hn.algolia.com"
	if su, err := url.Parse(src.EndpointURL); err == nil && su.Scheme != "" && su.Host != "" {
		itemOrigin = su.Scheme + "://" + su.Host
	}
	itemURL := itemOrigin + "/api/v1/items/" + url.PathEscape(storyID)
	itemResp, err := httpc.Get(ctx, itemURL, "application/json", "", "")
	if err != nil {
		return res, formatRespErr("hn_algolia.item", err)
	}
	var story struct {
		Children []struct {
			ID        any    `json:"id"`
			Text      string `json:"text"`
			CreatedAt string `json:"created_at"`
		} `json:"children"`
	}
	if err := json.Unmarshal(itemResp.Body, &story); err != nil {
		return res, domain.NewError(domain.ErrKindValidationFailed, "hn_algolia", "invalid item json", err)
	}
	now := a.now()
	for _, c := range story.Children {
		clean := cleanHTMLText(c.Text)
		if clean == "" {
			continue
		}
		urls := extractURLsFromText(cleanHTMLTextWithLinks(c.Text))
		res.DiscoveredURLs = append(res.DiscoveredURLs, urls...)
		company, title, loc := parseHNHeader(clean)
		applyURL := fmt.Sprintf("https://news.ycombinator.com/item?id=%s", asStr(c.ID))
		if preferred := pickPreferredATSURL(urls); preferred != "" {
			applyURL = preferred
		} else if len(urls) > 0 {
			applyURL = urls[0]
		}
		job, ok := buildNormalizedJob(src, "hn_algolia", asStr(c.ID), title, company, applyURL, loc, clean, parseDateValue(c.CreatedAt), nil, nil, now)
		if !ok {
			continue
		}
		res.Jobs = append(res.Jobs, job)
	}
	res.DiscoveredURLs = uniqueStrings(res.DiscoveredURLs)
	return res, nil
}

func pickPreferredATSURL(urls []string) string {
	for _, raw := range urls {
		lower := strings.ToLower(raw)
		for _, host := range []string{"greenhouse.io", "ashbyhq.com", "lever.co", "workable.com", "smartrecruiters.com", "recruitee.com", "personio.", "myworkdayjobs.com", "bamboohr.com", "breezy.hr", "pinpointhq.com"} {
			if strings.Contains(lower, host) {
				return raw
			}
		}
	}
	return ""
}

func cleanHTMLTextWithLinks(raw string) string {
	doc, err := html.Parse(strings.NewReader(raw))
	if err != nil {
		return raw
	}
	var out strings.Builder
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.ElementNode && n.Data == "a" {
			for _, a := range n.Attr {
				if a.Key == "href" {
					out.WriteByte(' ')
					out.WriteString(a.Val)
					out.WriteByte(' ')
				}
			}
		}
		if n.Type == html.TextNode {
			out.WriteString(n.Data)
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(doc)
	return out.String()
}

func parseHNHeader(text string) (company, title, loc string) {
	first := text
	if idx := strings.IndexAny(first, "\n."); idx > 0 && idx < 180 {
		first = first[:idx]
	}
	parts := strings.Split(first, "|")
	if len(parts) >= 2 {
		company = strings.TrimSpace(parts[0])
		title = strings.TrimSpace(parts[1])
		if len(parts) >= 3 {
			loc = strings.TrimSpace(parts[2])
		}
		return company, title, loc
	}
	return "HN Hiring", strings.TrimSpace(first), ""
}

// Opt-in LinkedIn guest public endpoint (no username/password login ever).
type linkedInGuestAdapter struct {
	now     func() time.Time
	enabled bool
}

func (a linkedInGuestAdapter) Name() string { return "linkedin_guest" }

func (a linkedInGuestAdapter) Fetch(ctx context.Context, src registry.Source, httpc *registry.Client) (FetchResult, error) {
	if !a.enabled {
		return FetchResult{}, domain.NewError(domain.ErrKindAuthRequired, "linkedin_guest", "disabled by config (set sources.linkedin_guest = true to opt in)", nil)
	}
	resp, err := httpc.Get(ctx, src.EndpointURL, "text/html", src.ETag, src.LastModified)
	if err != nil {
		return FetchResult{StatusCode: resp.StatusCode}, formatRespErr("linkedin_guest", err)
	}
	res := FetchResult{StatusCode: resp.StatusCode, NotModified: resp.NotModified, ETag: resp.ETag, LastModified: resp.LastModified}
	if resp.NotModified {
		return res, nil
	}
	doc, err := html.Parse(strings.NewReader(string(resp.Body)))
	if err != nil {
		return res, domain.NewError(domain.ErrKindValidationFailed, "linkedin_guest", "html parse failed", err)
	}
	now := a.now()
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.ElementNode && n.Data == "li" {
			title := firstTextByClass(n, "base-search-card__title")
			company := firstTextByClass(n, "base-search-card__subtitle")
			loc := firstTextByClass(n, "job-search-card__location")
			href := firstHrefByClass(n, "base-card__full-link")
			if title != "" && href != "" {
				if job, ok := buildNormalizedJob(src, "linkedin_guest", "", title, company, resolveAbsURL(src.EndpointURL, href), loc, title+" "+company+" "+loc, nil, nil, nil, now); ok {
					res.Jobs = append(res.Jobs, job)
					res.DiscoveredURLs = append(res.DiscoveredURLs, job.ApplyURL)
				}
			}
			return
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(doc)
	return res, nil
}
