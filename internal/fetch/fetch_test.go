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
	"github.com/pya-h/JobMate/internal/testkit"
)

func TestMain(m *testing.M) {
	testkit.VerifyNoLeaks(m)
}

func fixedNow() time.Time {
	return testkit.FixedUTC
}

func TestFetchJobFromJSONArray(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`[
			{"id":"job-1","title":"Senior Go Engineer","company":"Acme","apply_url":"https://acme.example.test/jobs/1","description":"Build things.","required_skills":["Go"]},
			{"id":"job-2"}
		]`))
	}))
	defer srv.Close()

	f := fetch.NewFetcher(fetch.Options{Now: fixedNow})
	job, ok, err := f.FetchJob(context.Background(), srv.URL)
	if err != nil {
		t.Fatalf("FetchJob: %v", err)
	}
	if !ok {
		t.Fatal("expected a job, got none")
	}
	if job.Title != "Senior Go Engineer" {
		t.Fatalf("title = %q", job.Title)
	}
	if job.CanonicalID != "job-1" {
		t.Fatalf("canonical id = %q", job.CanonicalID)
	}
	if job.Company != "Acme" || job.CompanySlug != "acme" {
		t.Fatalf("company = %q slug = %q", job.Company, job.CompanySlug)
	}
	if job.CompanyDomain != "acme.example.test" {
		t.Fatalf("company domain = %q", job.CompanyDomain)
	}
	if job.ApplyURL != "https://acme.example.test/jobs/1" {
		t.Fatalf("apply url = %q", job.ApplyURL)
	}
	if len(job.RequiredSkills) != 1 || job.RequiredSkills[0] != "Go" {
		t.Fatalf("required skills = %v", job.RequiredSkills)
	}
	if job.RawDescription != "Build things." {
		t.Fatalf("description = %q", job.RawDescription)
	}
	if job.NormalizedTitle != "senior go engineer" {
		t.Fatalf("normalized title = %q", job.NormalizedTitle)
	}
	if job.PostedAt != nil {
		t.Fatal("posted at should be nil for a job without a date")
	}
}

func TestFetchJobFromJSONLDHTML(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.Write([]byte(`<html><head><script type="application/ld+json">{"@type":"JobPosting","id":"job-2","name":"Platform Engineer","description":"Runs services.","url":"https://acme.example.test/jobs/2","datePublished":"2024-05-01","company":"Acme","keywords":["Go","PostgreSQL"]}</script></head><body></body></html>`))
	}))
	defer srv.Close()

	f := fetch.NewFetcher(fetch.Options{Now: fixedNow})
	job, ok, err := f.FetchJob(context.Background(), srv.URL)
	if err != nil {
		t.Fatalf("FetchJob: %v", err)
	}
	if !ok {
		t.Fatal("expected a job, got none")
	}
	if job.Title != "Platform Engineer" || job.CanonicalID != "job-2" {
		t.Fatalf("title = %q id = %q", job.Title, job.CanonicalID)
	}
	if job.RawDescription != "Runs services." {
		t.Fatalf("description = %q", job.RawDescription)
	}
	if len(job.RequiredSkills) != 2 || job.RequiredSkills[0] != "Go" || job.RequiredSkills[1] != "PostgreSQL" {
		t.Fatalf("required skills = %v", job.RequiredSkills)
	}
	if job.PostedAt == nil || !job.PostedAt.Equal(mustParseDate(t, "2024-05-01")) {
		t.Fatalf("posted at = %v", job.PostedAt)
	}
}

func TestExtractJobFromHTMLFallback(t *testing.T) {
	data := []byte(`<html><head><title>Software Engineer</title></head><body><article><h1>SWE</h1><p>We build APIs with Go and PostgreSQL.</p></article></body></html>`)
	job, ok, err := fetch.ExtractJobFromHTML(data)
	if err != nil {
		t.Fatalf("ExtractJobFromHTML: %v", err)
	}
	if !ok {
		t.Fatal("expected a job, got none")
	}
	if job.Title != "Software Engineer" {
		t.Fatalf("title = %q", job.Title)
	}
	if job.RawDescription == "" {
		t.Fatal("expected a trafilatura description")
	}
}

func TestExtractJobFromHTMLJSONLDWithoutDescription(t *testing.T) {
	data := []byte(`<html><head><script type="application/ld+json">{"@type":"JobPosting","id":"job-9","name":"Data Engineer","url":"https://acme.example.test/jobs/9"}</script></head><body><article><p>Build data pipelines.</p></article></body></html>`)
	job, ok, err := fetch.ExtractJobFromHTML(data)
	if err != nil {
		t.Fatalf("ExtractJobFromHTML: %v", err)
	}
	if !ok {
		t.Fatal("expected a job, got none")
	}
	if job.Title != "Data Engineer" {
		t.Fatalf("title = %q", job.Title)
	}
	if job.RawDescription == "" || !strings.Contains(job.RawDescription, "Build data pipelines.") {
		t.Fatalf("description = %q", job.RawDescription)
	}
}

func TestExtractJobFromHTMLNoJob(t *testing.T) {
	data := []byte(`<html><body></body></html>`)
	job, ok, err := fetch.ExtractJobFromHTML(data)
	if err != nil || ok || job.Title != "" {
		t.Fatalf("ok=%v err=%v job=%+v", ok, err, job)
	}
}

func TestFetchJobRejectsNonHTTPTarget(t *testing.T) {
	f := fetch.NewFetcher(fetch.Options{})
	_, ok, err := f.FetchJob(context.Background(), "ftp://example.com/x")
	if err == nil {
		t.Fatal("expected an error for a non-http target")
	}
	if ok {
		t.Fatal("expected ok=false")
	}
	if !domain.IsKind(err, domain.ErrKindValidationFailed) {
		t.Fatalf("expected validation error, got %v", err)
	}
}

func TestFetchJobServerError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()
	f := fetch.NewFetcher(fetch.Options{})
	_, ok, err := f.FetchJob(context.Background(), srv.URL)
	if err == nil || ok {
		t.Fatalf("expected error and ok=false, got ok=%v err=%v", ok, err)
	}
}

func mustParseDate(t *testing.T, s string) time.Time {
	t.Helper()
	parsed, err := time.Parse("2006-01-02", s)
	if err != nil {
		t.Fatal(err)
	}
	return parsed
}

func FuzzExtractJobFromHTML(f *testing.F) {
	f.Add([]byte(`<html><head><script type="application/ld+json">{"@type":"JobPosting"}</script></head></html>`))
	f.Add([]byte("<html><body>hello</body></html>"))
	f.Add([]byte("not html at all"))
	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) > 64*1024 {
			t.Skip()
		}
		_, _, _ = fetch.ExtractJobFromHTML(data)
	})
}
