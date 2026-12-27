package adapters

import (
	"context"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/pya-h/JobMate/internal/domain"
	"github.com/pya-h/JobMate/internal/sources/registry"
)

// Greenhouse: GET https://boards-api.greenhouse.io/v1/boards/{board}/jobs?content=true
type greenhouseAdapter struct{ now func() time.Time }

func (a greenhouseAdapter) Name() string { return "greenhouse" }

func (a greenhouseAdapter) Fetch(ctx context.Context, src registry.Source, httpc *registry.Client) (FetchResult, error) {
	endpoint := src.EndpointURL
	if !strings.Contains(endpoint, "content=true") {
		if strings.Contains(endpoint, "?") {
			endpoint += "&content=true"
		} else {
			endpoint += "?content=true"
		}
	}
	resp, err := httpc.Get(ctx, endpoint, "application/json", src.ETag, src.LastModified)
	if err != nil {
		return FetchResult{StatusCode: resp.StatusCode}, formatRespErr("greenhouse", err)
	}
	res := FetchResult{StatusCode: resp.StatusCode, NotModified: resp.NotModified, ETag: resp.ETag, LastModified: resp.LastModified}
	if resp.NotModified {
		return res, nil
	}
	var payload struct {
		Jobs []struct {
			ID          any    `json:"id"`
			Title       string `json:"title"`
			AbsoluteURL string `json:"absolute_url"`
			UpdatedAt   string `json:"updated_at"`
			Content     string `json:"content"`
			CompanyName string `json:"company_name"`
			Location    struct {
				Name string `json:"name"`
			} `json:"location"`
		} `json:"jobs"`
	}
	if err := json.Unmarshal(resp.Body, &payload); err != nil {
		return res, domain.NewError(domain.ErrKindValidationFailed, "greenhouse", "invalid json", err)
	}
	now := a.now()
	for _, j := range payload.Jobs {
		company := firstNonEmpty(j.CompanyName, src.Name)
		job, ok := buildNormalizedJob(src, "greenhouse", asStr(j.ID), j.Title, company, j.AbsoluteURL, j.Location.Name, j.Content, parseDateValue(j.UpdatedAt), nil, nil, now)
		if !ok {
			continue
		}
		res.Jobs = append(res.Jobs, job)
		res.DiscoveredURLs = append(res.DiscoveredURLs, job.ApplyURL)
	}
	return res, nil
}

// Ashby: GET https://api.ashbyhq.com/posting-api/job-board/{org}?includeCompensation=true
type ashbyAdapter struct{ now func() time.Time }

func (a ashbyAdapter) Name() string { return "ashby" }

func (a ashbyAdapter) Fetch(ctx context.Context, src registry.Source, httpc *registry.Client) (FetchResult, error) {
	endpoint := src.EndpointURL
	if !strings.Contains(endpoint, "includeCompensation") {
		if strings.Contains(endpoint, "?") {
			endpoint += "&includeCompensation=true"
		} else {
			endpoint += "?includeCompensation=true"
		}
	}
	resp, err := httpc.Get(ctx, endpoint, "application/json", src.ETag, src.LastModified)
	if err != nil {
		return FetchResult{StatusCode: resp.StatusCode}, formatRespErr("ashby", err)
	}
	res := FetchResult{StatusCode: resp.StatusCode, NotModified: resp.NotModified, ETag: resp.ETag, LastModified: resp.LastModified}
	if resp.NotModified {
		return res, nil
	}
	var payload struct {
		OrganizationName string `json:"organizationName"`
		Jobs             []struct {
			ID               string `json:"id"`
			Title            string `json:"title"`
			Location         string `json:"location"`
			IsRemote         bool   `json:"isRemote"`
			JobURL           string `json:"jobUrl"`
			ApplyURL         string `json:"applyUrl"`
			PublishedAt      string `json:"publishedAt"`
			DescriptionHTML  string `json:"descriptionHtml"`
			DescriptionPlain string `json:"descriptionPlain"`
			Compensation     *struct {
				CompensationTierSummary string `json:"compensationTierSummary"`
			} `json:"compensation"`
		} `json:"jobs"`
	}
	if err := json.Unmarshal(resp.Body, &payload); err != nil {
		return res, domain.NewError(domain.ErrKindValidationFailed, "ashby", "invalid json", err)
	}
	now := a.now()
	company := firstNonEmpty(payload.OrganizationName, src.Name)
	for _, j := range payload.Jobs {
		loc := j.Location
		if j.IsRemote && !strings.Contains(strings.ToLower(loc), "remote") {
			loc = strings.TrimSpace(loc + " Remote")
		}
		var comp *domain.CompensationRange
		if j.Compensation != nil && j.Compensation.CompensationTierSummary != "" {
			comp = parseSalaryText(j.Compensation.CompensationTierSummary)
		}
		applyURL := firstNonEmpty(j.ApplyURL, j.JobURL)
		desc := firstNonEmpty(j.DescriptionPlain, j.DescriptionHTML)
		job, ok := buildNormalizedJob(src, "ashby", j.ID, j.Title, company, applyURL, loc, desc, parseDateValue(j.PublishedAt), comp, nil, now)
		if !ok {
			continue
		}
		if j.IsRemote {
			job.WorkMode = "remote"
		}
		res.Jobs = append(res.Jobs, job)
		res.DiscoveredURLs = append(res.DiscoveredURLs, job.ApplyURL)
	}
	return res, nil
}

// Lever: GET https://api.lever.co/v0/postings/{org}?mode=json
type leverAdapter struct{ now func() time.Time }

func (a leverAdapter) Name() string { return "lever" }

func (a leverAdapter) Fetch(ctx context.Context, src registry.Source, httpc *registry.Client) (FetchResult, error) {
	endpoint := src.EndpointURL
	if !strings.Contains(endpoint, "mode=json") {
		if strings.Contains(endpoint, "?") {
			endpoint += "&mode=json"
		} else {
			endpoint += "?mode=json"
		}
	}
	resp, err := httpc.Get(ctx, endpoint, "application/json", src.ETag, src.LastModified)
	if err != nil {
		return FetchResult{StatusCode: resp.StatusCode}, formatRespErr("lever", err)
	}
	res := FetchResult{StatusCode: resp.StatusCode, NotModified: resp.NotModified, ETag: resp.ETag, LastModified: resp.LastModified}
	if resp.NotModified {
		return res, nil
	}
	var items []struct {
		ID               string `json:"id"`
		Text             string `json:"text"`
		HostedURL        string `json:"hostedUrl"`
		ApplyURL         string `json:"applyUrl"`
		CreatedAt        int64  `json:"createdAt"`
		WorkplaceType    string `json:"workplaceType"`
		DescriptionPlain string `json:"descriptionPlain"`
		Description      string `json:"description"`
		Categories       struct {
			Location   string `json:"location"`
			Team       string `json:"team"`
			Commitment string `json:"commitment"`
		} `json:"categories"`
		Lists []struct {
			Text    string `json:"text"`
			Content string `json:"content"`
		} `json:"lists"`
	}
	if err := json.Unmarshal(resp.Body, &items); err != nil {
		return res, domain.NewError(domain.ErrKindValidationFailed, "lever", "invalid json", err)
	}
	now := a.now()
	for _, j := range items {
		var sb strings.Builder
		sb.WriteString(firstNonEmpty(j.DescriptionPlain, j.Description))
		for _, l := range j.Lists {
			sb.WriteByte('\n')
			sb.WriteString(l.Text)
			sb.WriteByte('\n')
			sb.WriteString(l.Content)
		}
		applyURL := firstNonEmpty(j.HostedURL, j.ApplyURL)
		loc := j.Categories.Location
		if j.WorkplaceType != "" && !strings.Contains(strings.ToLower(loc), strings.ToLower(j.WorkplaceType)) {
			loc = strings.TrimSpace(loc + " " + j.WorkplaceType)
		}
		job, ok := buildNormalizedJob(src, "lever", j.ID, j.Text, src.Name, applyURL, loc, sb.String(), parseEpochMs(j.CreatedAt), nil, nil, now)
		if !ok {
			continue
		}
		res.Jobs = append(res.Jobs, job)
		res.DiscoveredURLs = append(res.DiscoveredURLs, job.ApplyURL)
	}
	return res, nil
}

// Workable (unofficial): POST https://apply.workable.com/api/v3/accounts/{org}/jobs
type workableAdapter struct{ now func() time.Time }

func (a workableAdapter) Name() string { return "workable" }

func (a workableAdapter) Fetch(ctx context.Context, src registry.Source, httpc *registry.Client) (FetchResult, error) {
	body := []byte(`{"query":"","location":[],"department":[],"worktype":[],"remote":[]}`)
	resp, err := httpc.PostJSON(ctx, src.EndpointURL, body)
	if err != nil {
		return FetchResult{StatusCode: resp.StatusCode}, formatRespErr("workable", err)
	}
	res := FetchResult{StatusCode: resp.StatusCode, ETag: resp.ETag, LastModified: resp.LastModified}
	var payload struct {
		Results []struct {
			ID        any    `json:"id"`
			Shortcode string `json:"shortcode"`
			Title     string `json:"title"`
			Remote    bool   `json:"remote"`
			Published string `json:"published"`
			Location  struct {
				City    string `json:"city"`
				Country string `json:"country"`
			} `json:"location"`
		} `json:"results"`
	}
	if err := json.Unmarshal(resp.Body, &payload); err != nil {
		return res, domain.NewError(domain.ErrKindValidationFailed, "workable", "invalid json", err)
	}
	account := extractWorkableAccount(src.EndpointURL)
	now := a.now()
	for _, j := range payload.Results {
		id := firstNonEmpty(j.Shortcode, asStr(j.ID))
		applyURL := src.EndpointURL
		if account != "" && j.Shortcode != "" {
			applyURL = "https://apply.workable.com/" + url.PathEscape(account) + "/j/" + url.PathEscape(j.Shortcode) + "/"
		}
		loc := strings.Trim(strings.Join([]string{j.Location.City, j.Location.Country}, ", "), ", ")
		if j.Remote {
			loc = strings.TrimSpace(loc + " Remote")
		}
		job, ok := buildNormalizedJob(src, "workable", id, j.Title, firstNonEmpty(src.Name, account), applyURL, loc, j.Title, parseDateValue(j.Published), nil, nil, now)
		if !ok {
			continue
		}
		if j.Remote {
			job.WorkMode = "remote"
		}
		res.Jobs = append(res.Jobs, job)
		res.DiscoveredURLs = append(res.DiscoveredURLs, job.ApplyURL)
	}
	return res, nil
}

func extractWorkableAccount(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	segs := strings.Split(strings.Trim(u.Path, "/"), "/")
	for i := 0; i < len(segs)-1; i++ {
		if segs[i] == "accounts" && segs[i+1] != "" {
			return segs[i+1]
		}
	}
	return ""
}

// SmartRecruiters: GET https://api.smartrecruiters.com/v1/companies/{org}/postings
type smartRecruitersAdapter struct{ now func() time.Time }

func (a smartRecruitersAdapter) Name() string { return "smartrecruiters" }

func (a smartRecruitersAdapter) Fetch(ctx context.Context, src registry.Source, httpc *registry.Client) (FetchResult, error) {
	resp, err := httpc.Get(ctx, src.EndpointURL, "application/json", src.ETag, src.LastModified)
	if err != nil {
		return FetchResult{StatusCode: resp.StatusCode}, formatRespErr("smartrecruiters", err)
	}
	res := FetchResult{StatusCode: resp.StatusCode, NotModified: resp.NotModified, ETag: resp.ETag, LastModified: resp.LastModified}
	if resp.NotModified {
		return res, nil
	}
	var payload struct {
		Content []struct {
			ID           string `json:"id"`
			Name         string `json:"name"`
			ReleasedDate string `json:"releasedDate"`
			Ref          string `json:"ref"`
			Company      struct {
				Name       string `json:"name"`
				Identifier string `json:"identifier"`
			} `json:"company"`
			Location struct {
				City    string `json:"city"`
				Country string `json:"country"`
				Remote  bool   `json:"remote"`
			} `json:"location"`
		} `json:"content"`
	}
	if err := json.Unmarshal(resp.Body, &payload); err != nil {
		return res, domain.NewError(domain.ErrKindValidationFailed, "smartrecruiters", "invalid json", err)
	}
	now := a.now()
	for _, j := range payload.Content {
		comp := firstNonEmpty(j.Company.Name, src.Name)
		applyURL := j.Ref
		if j.Company.Identifier != "" && j.ID != "" {
			applyURL = "https://jobs.smartrecruiters.com/" + url.PathEscape(j.Company.Identifier) + "/" + url.PathEscape(j.ID)
		}
		loc := strings.Trim(strings.Join([]string{j.Location.City, j.Location.Country}, ", "), ", ")
		if j.Location.Remote {
			loc = strings.TrimSpace(loc + " Remote")
		}
		job, ok := buildNormalizedJob(src, "smartrecruiters", j.ID, j.Name, comp, applyURL, loc, j.Name, parseDateValue(j.ReleasedDate), nil, nil, now)
		if !ok {
			continue
		}
		if j.Location.Remote {
			job.WorkMode = "remote"
		}
		res.Jobs = append(res.Jobs, job)
		res.DiscoveredURLs = append(res.DiscoveredURLs, job.ApplyURL)
	}
	return res, nil
}

// Recruitee: GET https://{org}.recruitee.com/api/offers/
type recruiteeAdapter struct{ now func() time.Time }

func (a recruiteeAdapter) Name() string { return "recruitee" }

func (a recruiteeAdapter) Fetch(ctx context.Context, src registry.Source, httpc *registry.Client) (FetchResult, error) {
	resp, err := httpc.Get(ctx, src.EndpointURL, "application/json", src.ETag, src.LastModified)
	if err != nil {
		return FetchResult{StatusCode: resp.StatusCode}, formatRespErr("recruitee", err)
	}
	res := FetchResult{StatusCode: resp.StatusCode, NotModified: resp.NotModified, ETag: resp.ETag, LastModified: resp.LastModified}
	if resp.NotModified {
		return res, nil
	}
	var payload struct {
		Offers []struct {
			ID           any      `json:"id"`
			Title        string   `json:"title"`
			CareersURL   string   `json:"careers_url"`
			CompanyName  string   `json:"company_name"`
			Location     string   `json:"location"`
			Remote       bool     `json:"remote"`
			PublishedAt  string   `json:"published_at"`
			Description  string   `json:"description"`
			Requirements string   `json:"requirements"`
			Tags         []string `json:"tags"`
		} `json:"offers"`
	}
	if err := json.Unmarshal(resp.Body, &payload); err != nil {
		return res, domain.NewError(domain.ErrKindValidationFailed, "recruitee", "invalid json", err)
	}
	now := a.now()
	for _, j := range payload.Offers {
		loc := j.Location
		if j.Remote && !strings.Contains(strings.ToLower(loc), "remote") {
			loc = strings.TrimSpace(loc + " Remote")
		}
		desc := strings.TrimSpace(j.Description + "\n" + j.Requirements)
		job, ok := buildNormalizedJob(src, "recruitee", asStr(j.ID), j.Title, firstNonEmpty(j.CompanyName, src.Name), j.CareersURL, loc, desc, parseDateValue(j.PublishedAt), nil, j.Tags, now)
		if !ok {
			continue
		}
		if j.Remote {
			job.WorkMode = "remote"
		}
		res.Jobs = append(res.Jobs, job)
		res.DiscoveredURLs = append(res.DiscoveredURLs, job.ApplyURL)
	}
	return res, nil
}

// Personio: GET https://{org}.jobs.personio.de/xml
type personioAdapter struct{ now func() time.Time }

func (a personioAdapter) Name() string { return "personio" }

func (a personioAdapter) Fetch(ctx context.Context, src registry.Source, httpc *registry.Client) (FetchResult, error) {
	resp, err := httpc.Get(ctx, src.EndpointURL, "application/xml, text/xml;q=0.9", src.ETag, src.LastModified)
	if err != nil {
		return FetchResult{StatusCode: resp.StatusCode}, formatRespErr("personio", err)
	}
	res := FetchResult{StatusCode: resp.StatusCode, NotModified: resp.NotModified, ETag: resp.ETag, LastModified: resp.LastModified}
	if resp.NotModified {
		return res, nil
	}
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
	if err := xml.Unmarshal(resp.Body, &doc); err != nil {
		return res, domain.NewError(domain.ErrKindValidationFailed, "personio", "invalid xml", err)
	}
	base := src.EndpointURL
	if pu, err := url.Parse(src.EndpointURL); err == nil {
		pu.RawQuery = ""
		pu.Fragment = ""
		pu.Path = strings.TrimSuffix(pu.Path, "/xml")
		base = pu.String()
	} else {
		base = strings.TrimSuffix(src.EndpointURL, "/xml")
	}
	now := a.now()
	for _, p := range doc.Positions {
		var sb strings.Builder
		for _, jd := range p.JobDescriptions.Items {
			sb.WriteString(jd.Name)
			sb.WriteByte('\n')
			sb.WriteString(jd.Value)
			sb.WriteByte('\n')
		}
		applyURL := fmt.Sprintf("%s/job/%s", strings.TrimRight(base, "/"), url.PathEscape(p.ID))
		job, ok := buildNormalizedJob(src, "personio", p.ID, p.Name, firstNonEmpty(p.Subcompany, src.Name), applyURL, p.Office, sb.String(), parseDateValue(p.CreatedAt), nil, nil, now)
		if !ok {
			continue
		}
		res.Jobs = append(res.Jobs, job)
		res.DiscoveredURLs = append(res.DiscoveredURLs, job.ApplyURL)
	}
	return res, nil
}

// BambooHR: GET https://{org}.bamboohr.com/careers/list
type bamboohrAdapter struct{ now func() time.Time }

func (a bamboohrAdapter) Name() string { return "bamboohr" }

func (a bamboohrAdapter) Fetch(ctx context.Context, src registry.Source, httpc *registry.Client) (FetchResult, error) {
	resp, err := httpc.Get(ctx, src.EndpointURL, "application/json", src.ETag, src.LastModified)
	if err != nil {
		return FetchResult{StatusCode: resp.StatusCode}, formatRespErr("bamboohr", err)
	}
	res := FetchResult{StatusCode: resp.StatusCode, NotModified: resp.NotModified, ETag: resp.ETag, LastModified: resp.LastModified}
	if resp.NotModified {
		return res, nil
	}
	var payload struct {
		Result []struct {
			ID            any    `json:"id"`
			JobOpening    string `json:"jobOpeningName"`
			Department    string `json:"departmentLabel"`
			LocationLabel string `json:"location"`
			Location      struct {
				City  string `json:"city"`
				State string `json:"state"`
			} `json:"locationObject"`
		} `json:"result"`
	}
	if err := json.Unmarshal(resp.Body, &payload); err != nil {
		return res, domain.NewError(domain.ErrKindValidationFailed, "bamboohr", "invalid json (endpoint may be disabled)", err)
	}
	base := "https://" + registry.HostOf(src.EndpointURL)
	now := a.now()
	for _, j := range payload.Result {
		id := asStr(j.ID)
		applyURL := base + "/careers/" + url.PathEscape(id)
		loc := firstNonEmpty(j.LocationLabel, strings.Trim(j.Location.City+", "+j.Location.State, ", "))
		job, ok := buildNormalizedJob(src, "bamboohr", id, j.JobOpening, src.Name, applyURL, loc, j.JobOpening+" "+j.Department, nil, nil, nil, now)
		if !ok {
			continue
		}
		res.Jobs = append(res.Jobs, job)
		res.DiscoveredURLs = append(res.DiscoveredURLs, job.ApplyURL)
	}
	return res, nil
}

// Breezy: GET https://{org}.breezy.hr/json
type breezyAdapter struct{ now func() time.Time }

func (a breezyAdapter) Name() string { return "breezy" }

func (a breezyAdapter) Fetch(ctx context.Context, src registry.Source, httpc *registry.Client) (FetchResult, error) {
	resp, err := httpc.Get(ctx, src.EndpointURL, "application/json", src.ETag, src.LastModified)
	if err != nil {
		return FetchResult{StatusCode: resp.StatusCode}, formatRespErr("breezy", err)
	}
	res := FetchResult{StatusCode: resp.StatusCode, NotModified: resp.NotModified, ETag: resp.ETag, LastModified: resp.LastModified}
	if resp.NotModified {
		return res, nil
	}
	var items []struct {
		ID            string `json:"id"`
		Name          string `json:"name"`
		URL           string `json:"url"`
		PublishedDate string `json:"published_date"`
		Company       struct {
			Name string `json:"name"`
		} `json:"company"`
		Location struct {
			Name     string `json:"name"`
			IsRemote bool   `json:"is_remote"`
		} `json:"location"`
	}
	if err := json.Unmarshal(resp.Body, &items); err != nil {
		return res, domain.NewError(domain.ErrKindValidationFailed, "breezy", "invalid json (endpoint may be disabled)", err)
	}
	now := a.now()
	for _, j := range items {
		loc := j.Location.Name
		if j.Location.IsRemote && !strings.Contains(strings.ToLower(loc), "remote") {
			loc = strings.TrimSpace(loc + " Remote")
		}
		job, ok := buildNormalizedJob(src, "breezy", j.ID, j.Name, firstNonEmpty(j.Company.Name, src.Name), j.URL, loc, j.Name, parseDateValue(j.PublishedDate), nil, nil, now)
		if !ok {
			continue
		}
		if j.Location.IsRemote {
			job.WorkMode = "remote"
		}
		res.Jobs = append(res.Jobs, job)
		res.DiscoveredURLs = append(res.DiscoveredURLs, job.ApplyURL)
	}
	return res, nil
}

// Pinpoint: GET https://{org}.pinpointhq.com/postings.json
type pinpointAdapter struct{ now func() time.Time }

func (a pinpointAdapter) Name() string { return "pinpoint" }

func (a pinpointAdapter) Fetch(ctx context.Context, src registry.Source, httpc *registry.Client) (FetchResult, error) {
	resp, err := httpc.Get(ctx, src.EndpointURL, "application/json", src.ETag, src.LastModified)
	if err != nil {
		return FetchResult{StatusCode: resp.StatusCode}, formatRespErr("pinpoint", err)
	}
	res := FetchResult{StatusCode: resp.StatusCode, NotModified: resp.NotModified, ETag: resp.ETag, LastModified: resp.LastModified}
	if resp.NotModified {
		return res, nil
	}
	var payload struct {
		Data []struct {
			ID          any    `json:"id"`
			Title       string `json:"title"`
			URL         string `json:"url"`
			Description string `json:"description"`
			Workplace   string `json:"workplace_type"`
			Location    struct {
				Name string `json:"name"`
			} `json:"location"`
		} `json:"data"`
	}
	if err := json.Unmarshal(resp.Body, &payload); err != nil {
		return res, domain.NewError(domain.ErrKindValidationFailed, "pinpoint", "invalid json (endpoint may be disabled)", err)
	}
	now := a.now()
	for _, j := range payload.Data {
		loc := strings.TrimSpace(j.Location.Name + " " + j.Workplace)
		job, ok := buildNormalizedJob(src, "pinpoint", asStr(j.ID), j.Title, src.Name, j.URL, loc, firstNonEmpty(j.Description, j.Title), nil, nil, nil, now)
		if !ok {
			continue
		}
		res.Jobs = append(res.Jobs, job)
		res.DiscoveredURLs = append(res.DiscoveredURLs, job.ApplyURL)
	}
	return res, nil
}
