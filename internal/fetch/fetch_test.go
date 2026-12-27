package fetch_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/pya-h/JobMate/internal/domain"
	"github.com/pya-h/JobMate/internal/fetch"
	"github.com/pya-h/JobMate/internal/netguard"
	"github.com/pya-h/JobMate/internal/testkit"
)

func TestMain(m *testing.M) {
	testkit.VerifyNoLeaks(m)
}

func fixedNow() time.Time {
	return testkit.FixedUTC
}

func testHTTPClient() *http.Client {
	return netguard.NewHTTPClient(30*time.Second, netguard.Options{
		AllowLoopback: true,
		AllowPrivate:  true,
	})
}

func TestResolveATSProbe(t *testing.T) {
	tests := []struct {
		raw     string
		wantATS string
		wantCo  string
		wantID  string
		wantAPI string
		wantOK  bool
	}{
		{
			raw:     "https://boards.greenhouse.io/acme-labs/jobs/4918273?gh_src=abc123&utm_source=x",
			wantATS: "greenhouse",
			wantCo:  "acme-labs",
			wantID:  "4918273",
			wantAPI: "https://boards-api.greenhouse.io/v1/boards/acme-labs/jobs/4918273?questions=true",
			wantOK:  true,
		},
		{
			raw:     "https://job-boards.eu.greenhouse.io/euroco/jobs/99",
			wantATS: "greenhouse",
			wantCo:  "euroco",
			wantID:  "99",
			wantAPI: "https://boards-api.eu.greenhouse.io/v1/boards/euroco/jobs/99?questions=true",
			wantOK:  true,
		},
		{
			raw:     "https://jobs.lever.co/globex/abcd-1234/apply",
			wantATS: "lever",
			wantCo:  "globex",
			wantID:  "abcd-1234",
			wantAPI: "https://api.lever.co/v0/postings/globex/abcd-1234?mode=json",
			wantOK:  true,
		},
		{
			raw:     "https://jobs.ashbyhq.com/widget/11111111-2222-3333-4444-555555555555",
			wantATS: "ashby",
			wantCo:  "widget",
			wantID:  "11111111-2222-3333-4444-555555555555",
			wantAPI: "https://api.ashbyhq.com/posting-api/job-board/widget?includeCompensation=true",
			wantOK:  true,
		},
		{
			raw:     "https://jobs.smartrecruiters.com/MegaCorp/744000012345678-senior-go-engineer",
			wantATS: "smartrecruiters",
			wantCo:  "megacorp",
			wantID:  "744000012345678",
			wantAPI: "https://api.smartrecruiters.com/v1/companies/MegaCorp/postings/744000012345678",
			wantOK:  true,
		},
		{
			raw:     "https://apply.workable.com/nordic/j/AB12CD34EF/",
			wantATS: "workable",
			wantCo:  "nordic",
			wantID:  "AB12CD34EF",
			wantAPI: "https://apply.workable.com/api/v2/accounts/nordic/jobs/AB12CD34EF",
			wantOK:  true,
		},
		{
			raw:     "https://initech.recruitee.com/o/backend-engineer",
			wantATS: "recruitee",
			wantCo:  "initech",
			wantID:  "backend-engineer",
			wantAPI: "https://initech.recruitee.com/api/offers/backend-engineer",
			wantOK:  true,
		},
		{
			raw:    "https://careers.example.test/jobs/backend",
			wantOK: false,
		},
	}

	for _, tc := range tests {
		got, ok := fetch.ResolveATSProbe(tc.raw)
		if ok != tc.wantOK {
			t.Fatalf("ResolveATSProbe(%q) ok=%v want=%v", tc.raw, ok, tc.wantOK)
		}
		if !ok {
			continue
		}
		if got.ATSType != tc.wantATS || got.CompanySlug != tc.wantCo || got.ExternalID != tc.wantID || got.APIURL != tc.wantAPI {
			t.Fatalf("ResolveATSProbe(%q) = %+v", tc.raw, got)
		}
	}
}

func TestExtractJobFromGreenhouseJSON(t *testing.T) {
	body := []byte(`{
		"id": 4918273,
		"title": "Senior Backend Engineer (Go)",
		"company_name": "Acme Labs",
		"absolute_url": "https://boards.greenhouse.io/acme-labs/jobs/4918273?gh_src=x",
		"location": {"name": "Remote - EMEA"},
		"updated_at": "2026-10-12T10:00:00Z",
		"content": "&lt;h2&gt;Requirements&lt;/h2&gt;&lt;ul&gt;&lt;li&gt;Production Go and PostgreSQL&lt;/li&gt;&lt;li&gt;Take-home coding exercise&lt;/li&gt;&lt;/ul&gt;&lt;h2&gt;Nice to Have&lt;/h2&gt;&lt;p&gt;Kubernetes&lt;/p&gt;"
	}`)
	probe := fetch.ATSProbe{ATSType: "greenhouse", CompanySlug: "acme-labs", ExternalID: "4918273"}
	job, ok, err := fetch.ExtractJobFromJSON(body, probe, "")
	if err != nil || !ok {
		t.Fatalf("ExtractJobFromJSON: ok=%v err=%v", ok, err)
	}
	if len(job.CanonicalID) != 64 || job.CanonicalID == "job" {
		t.Fatalf("expected 64-char BLAKE3 canonical id, got %q", job.CanonicalID)
	}
	if job.CompanyDomain != "" {
		t.Fatalf("ATS host must not populate CompanyDomain, got %q", job.CompanyDomain)
	}
	if job.LocationRaw != "Remote - EMEA" || job.WorkMode != "remote" {
		t.Fatalf("location=%q work_mode=%q", job.LocationRaw, job.WorkMode)
	}
	if !strings.Contains(job.RawDescription, "Production Go and PostgreSQL") || strings.Contains(job.RawDescription, "&lt;") {
		t.Fatalf("description not cleaned: %q", job.RawDescription)
	}
	if !strings.Contains(job.DescriptionSections.MustHave, "Production Go") {
		t.Fatalf("missing must-have section: %+v", job.DescriptionSections)
	}
	if !strings.Contains(job.DescriptionSections.NiceToHave, "Kubernetes") {
		t.Fatalf("missing nice-to-have section: %+v", job.DescriptionSections)
	}
	if len(job.AssessmentSignals) == 0 || job.AssessmentSignals[0] != "take-home" {
		t.Fatalf("expected take-home signal, got %v", job.AssessmentSignals)
	}
	if job.SimHash64 == 0 {
		t.Fatal("expected non-zero SimHash64")
	}
}

func TestExtractJobFromLeverAndAshbyJSON(t *testing.T) {
	leverBody := []byte(`{
		"id": "lev-1",
		"text": "Platform Engineer",
		"hostedUrl": "https://jobs.lever.co/globex/lev-1",
		"createdAt": 1760000000000,
		"workplaceType": "remote",
		"categories": {"location": "Europe"},
		"descriptionPlain": "Run resilient Go services.",
		"lists": [{"text": "Requirements", "content": "<li>Go &amp; Docker</li>"}],
		"salaryRange": {"min": 110000, "max": 140000, "currency": "USD", "interval": "per-year-salary"}
	}`)
	probe := fetch.ATSProbe{ATSType: "lever", CompanySlug: "globex", ExternalID: "lev-1"}
	job, ok, err := fetch.ExtractJobFromJSON(leverBody, probe, "")
	if err != nil || !ok {
		t.Fatalf("Lever: ok=%v err=%v", ok, err)
	}
	if job.Title != "Platform Engineer" {
		t.Fatalf("lever title = %q", job.Title)
	}
	if job.PostedAt == nil || job.PostedAt.Year() != 2025 {
		t.Fatalf("lever postedAt = %v", job.PostedAt)
	}
	if job.CompensationParsed == nil || job.CompensationParsed.Min != 110000 || job.CompensationParsed.Period != "annual" {
		t.Fatalf("lever comp = %+v", job.CompensationParsed)
	}

	ashbyBody := []byte(`{
		"organizationName": "Widget Corp",
		"jobs": [
			{"id": "other-id", "title": "Sales Rep", "jobUrl": "https://jobs.ashbyhq.com/widget/other-id"},
			{"id": "want-id", "title": "Systems Engineer", "jobUrl": "https://jobs.ashbyhq.com/widget/want-id", "isRemote": true, "descriptionPlain": "Build distributed systems with Go."}
		]
	}`)
	ashbyProbe := fetch.ATSProbe{ATSType: "ashby", CompanySlug: "widget", ExternalID: "want-id"}
	aJob, ok, err := fetch.ExtractJobFromJSON(ashbyBody, ashbyProbe, "")
	if err != nil || !ok {
		t.Fatalf("Ashby: ok=%v err=%v", ok, err)
	}
	if aJob.Title != "Systems Engineer" || aJob.Company != "Widget Corp" || aJob.WorkMode != "remote" {
		t.Fatalf("ashby job = %+v", aJob)
	}
}

func TestExtractJobFromJSONLDGraphAndRelativeURL(t *testing.T) {
	data := []byte(`<html><head><script type="application/ld+json">{
		"@context": "https://schema.org",
		"@graph": [
			{"@type": "Organization", "name": "Ignored"},
			{
				"@type": ["JobPosting"],
				"identifier": {"@type": "PropertyValue", "value": "REQ-42"},
				"title": "Distributed Systems Engineer",
				"hiringOrganization": {"@type": "Organization", "name": "Northstar", "sameAs": "https://northstar.example.test"},
				"jobLocationType": "TELECOMMUTE",
				"jobLocation": [{"@type": "Place", "address": {"addressLocality": "Berlin", "addressCountry": "DE"}}],
				"datePosted": "2026-09-15",
				"url": "/careers/req-42",
				"keywords": "Go, PostgreSQL, Docker",
				"baseSalary": {"@type": "MonetaryAmount", "currency": "EUR", "value": {"minValue": 90000, "maxValue": 120000, "unitText": "YEAR"}},
				"description": "<p>Build low-latency services.</p>"
			}
		]
	}</script></head><body></body></html>`)

	job, ok, err := fetch.ExtractJobFromHTMLWithURL(data, "https://northstar.example.test/jobs/index.html?utm_source=feed")
	if err != nil || !ok {
		t.Fatalf("ExtractJobFromHTMLWithURL: ok=%v err=%v", ok, err)
	}
	if job.Company != "Northstar" || job.CompanyDomain != "northstar.example.test" {
		t.Fatalf("company=%q domain=%q", job.Company, job.CompanyDomain)
	}
	if job.ApplyURL != "https://northstar.example.test/careers/req-42" {
		t.Fatalf("apply url = %q", job.ApplyURL)
	}
	if job.WorkMode != "remote" || job.LocationRaw != "Berlin, DE" {
		t.Fatalf("workMode=%q loc=%q", job.WorkMode, job.LocationRaw)
	}
	if len(job.RequiredSkills) != 3 {
		t.Fatalf("skills = %v", job.RequiredSkills)
	}
	if job.PostedAt == nil || job.PostedAt.Format("2006-01-02") != "2026-09-15" {
		t.Fatalf("postedAt = %v", job.PostedAt)
	}
	if job.CompensationParsed == nil || job.CompensationParsed.Currency != "EUR" || job.CompensationParsed.Max != 120000 {
		t.Fatalf("comp = %+v", job.CompensationParsed)
	}
}

func TestExtractJobFromHTMLFallbackPrefersH1(t *testing.T) {
	data := []byte(`<html><head><title>Senior Go Engineer | Acme Corp</title></head><body><article><h1>Senior Go Engineer</h1><p>We build reliable APIs with Go and PostgreSQL.</p></article></body></html>`)
	job, ok, err := fetch.ExtractJobFromHTMLWithURL(data, "https://acme.example.test/jobs/1")
	if err != nil || !ok {
		t.Fatalf("ExtractJobFromHTMLWithURL: ok=%v err=%v", ok, err)
	}
	if job.Title != "Senior Go Engineer" || job.Company != "Acme Corp" {
		t.Fatalf("title=%q company=%q", job.Title, job.Company)
	}
	if job.ApplyURL != "https://acme.example.test/jobs/1" {
		t.Fatalf("applyURL = %q", job.ApplyURL)
	}
	if job.CanonicalID == "job" || len(job.CanonicalID) != 64 {
		t.Fatalf("canonicalID = %q", job.CanonicalID)
	}
}

func TestFetchJobErrorKinds(t *testing.T) {
	cases := []struct {
		code int
		body string
		want domain.ErrorKind
	}{
		{http.StatusNotFound, "missing", domain.ErrKindNotFound},
		{http.StatusGone, "gone", domain.ErrKindNotFound},
		{http.StatusTooManyRequests, "slow down", domain.ErrKindRateLimited},
		{http.StatusUnauthorized, "login", domain.ErrKindAuthRequired},
		{http.StatusForbidden, "cf-browser-verification turnstile", domain.ErrKindAntiBotBlocked},
		{http.StatusInternalServerError, "boom", domain.ErrKindTransport},
	}
	for _, tc := range cases {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			if tc.code == http.StatusTooManyRequests {
				w.Header().Set("Retry-After", "12")
			}
			w.WriteHeader(tc.code)
			_, _ = w.Write([]byte(tc.body))
		}))
		f := fetch.NewFetcher(fetch.Options{Now: fixedNow, HTTPClient: testHTTPClient()})
		_, ok, err := f.FetchJob(context.Background(), srv.URL)
		srv.Close()
		if ok || !domain.IsKind(err, tc.want) {
			t.Fatalf("status %d: ok=%v err=%v want=%s", tc.code, ok, err, tc.want)
		}
		if tc.code == http.StatusTooManyRequests && domain.RetryAfter(err) != 12*time.Second {
			t.Fatalf("expected RetryAfter=12s, got %v", domain.RetryAfter(err))
		}
	}
}

func TestFetchJobRejectsNonHTTPTarget(t *testing.T) {
	f := fetch.NewFetcher(fetch.Options{})
	_, ok, err := f.FetchJob(context.Background(), "ftp://example.com/x")
	if ok || !domain.IsKind(err, domain.ErrKindValidationFailed) {
		t.Fatalf("expected validation error, got ok=%v err=%v", ok, err)
	}
}

func FuzzExtractJobFromHTML(f *testing.F) {
	f.Add([]byte(`<html><head><script type="application/ld+json">{"@type":"JobPosting"}</script></head></html>`))
	f.Add([]byte(`<html><head><script id="__NEXT_DATA__" type="application/json">{"props":{"pageProps":{"job":{"@type":"JobPosting","title":"X"}}}}</script></head></html>`))
	f.Add([]byte("not html at all"))
	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) > 64*1024 {
			t.Skip()
		}
		_, _, _ = fetch.ExtractJobFromHTMLWithURL(data, "https://example.test/job")
	})
}

func FuzzExtractJobFromJSON(f *testing.F) {
	f.Add([]byte(`{"id":1,"title":"Go Dev","location":{"name":"Remote"}}`))
	f.Add([]byte(`{"jobs":[{"id":"a","text":"Lever Dev"}]}`))
	f.Add([]byte(`[]`))
	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) > 64*1024 {
			t.Skip()
		}
		_, _, _ = fetch.ExtractJobFromJSON(data, fetch.ATSProbe{ATSType: "greenhouse"}, "https://example.test/job")
	})
}

func TestMultiJobBoardRejectsUnmatchedIDAndTagsHTMLATSType(t *testing.T) {
	ashbyBoard := []byte(`{
		"organizationName": "Widget Corp",
		"jobs": [
			{"id": "other-1", "title": "Account Exec", "jobUrl": "https://jobs.ashbyhq.com/widget/other-1"},
			{"id": "other-2", "title": "Recruiter", "jobUrl": "https://jobs.ashbyhq.com/widget/other-2"}
		]
	}`)
	if _, ok, err := fetch.ExtractJobFromJSON(ashbyBoard, fetch.ATSProbe{ATSType: "ashby", CompanySlug: "widget", ExternalID: "missing-id"}, ""); err != nil || ok {
		t.Fatalf("expected unmatched multi-job board to return ok=false, got ok=%v err=%v", ok, err)
	}

	jsonldHTML := []byte(`<html><head><script type="application/ld+json">{"@type":"JobPosting","title":"Backend Dev","hiringOrganization":{"name":"Co"},"url":"https://co.example.test/j/1"}</script></head></html>`)
	j1, ok, err := fetch.ExtractJobFromHTMLWithURL(jsonldHTML, "https://co.example.test/j/1")
	if err != nil || !ok || j1.ATSType != "jsonld" {
		t.Fatalf("expected ATSType=jsonld, got ok=%v err=%v ats=%q", ok, err, j1.ATSType)
	}

	nextHTML := []byte(`<html><head><script id="__NEXT_DATA__" type="application/json">{"props":{"pageProps":{"job":{"@type":"JobPosting","title":"Next Dev","url":"https://co.example.test/j/2"}}}}</script></head></html>`)
	j2, ok, err := fetch.ExtractJobFromHTMLWithURL(nextHTML, "https://co.example.test/j/2")
	if err != nil || !ok || j2.ATSType != "next_data" {
		t.Fatalf("expected ATSType=next_data, got ok=%v err=%v ats=%q", ok, err, j2.ATSType)
	}
}

func TestSingleJobATSProbesAndHTTPDateRetryAfter(t *testing.T) {
	probes := []struct {
		url     string
		wantATS string
	}{
		{"https://acme.jobs.personio.de/job/12345", "personio"},
		{"https://acme.bamboohr.com/careers/42", "bamboohr"},
		{"https://acme.breezy.hr/p/abc123", "breezy"},
		{"https://acme.pinpointhq.com/en/postings/xyz-99", "pinpoint"},
		{"https://acme.wd5.myworkdayjobs.com/en-US/Careers/job/Remote/Backend-Dev_R-100", "workday"},
	}
	for _, tc := range probes {
		p, ok := fetch.ResolveATSProbe(tc.url)
		if !ok || p.ATSType != tc.wantATS {
			t.Fatalf("ResolveATSProbe(%q) = %+v ok=%v, want %s", tc.url, p, ok, tc.wantATS)
		}
	}

	if !fetch.IsKnownATSOrBoardHost("acme.jobs.personio.de") {
		t.Fatal("expected personio host classified as ATS/board")
	}

	futureDate := fixedNow().Add(45 * time.Second).UTC().Format(http.TimeFormat)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Retry-After", futureDate)
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte("slow"))
	}))
	defer srv.Close()
	f := fetch.NewFetcher(fetch.Options{Now: fixedNow, HTTPClient: testHTTPClient()})
	_, ok, err := f.FetchJob(context.Background(), srv.URL)
	if ok || !domain.IsKind(err, domain.ErrKindRateLimited) {
		t.Fatalf("expected rate limit error, got ok=%v err=%v", ok, err)
	}
	if ra := domain.RetryAfter(err); ra < 40*time.Second || ra > 50*time.Second {
		t.Fatalf("expected HTTP-date Retry-After ~45s, got %v", ra)
	}
}
