package adapters

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"go.uber.org/goleak"

	"github.com/pya-h/JobMate/internal/domain"
	"github.com/pya-h/JobMate/internal/netguard"
	"github.com/pya-h/JobMate/internal/sources/registry"
)

func TestMain(m *testing.M) {
	goleak.VerifyTestMain(m)
}

func testRegistryClient() *registry.Client {
	return registry.NewClient(registry.ClientOptions{
		RespectRobots: false,
		HTTPClient: netguard.NewHTTPClient(10*time.Second, netguard.Options{
			AllowLoopback: true,
			AllowPrivate:  true,
		}),
	})
}

func TestTypeAAndAggregatorAdapters(t *testing.T) {
	var workdayLimitSeen float64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/gh":
			_, _ = w.Write([]byte(`{"jobs":[{"id":123,"title":"Go Engineer","absolute_url":"https://boards.greenhouse.io/acme/jobs/123","updated_at":"2026-05-01T10:00:00Z","content":"&lt;p&gt;Remote Go role $120k - $150k&lt;/p&gt;","location":{"name":"Remote"}}]}`))
		case "/ashby":
			_, _ = w.Write([]byte(`{"organizationName":"Acme AI","jobs":[{"id":"a1","title":"Platform Engineer","location":"Europe","isRemote":true,"applyUrl":"https://jobs.ashbyhq.com/acme/a1","publishedAt":"2026-05-01T12:00:00Z","descriptionPlain":"Kubernetes and Go","compensation":{"compensationTierSummary":"$130k - $160k"}}]}`))
		case "/lever":
			_, _ = w.Write([]byte(`[{"id":"l1","text":"SRE","hostedUrl":"https://jobs.lever.co/acme/l1","createdAt":1777600000000,"workplaceType":"remote","descriptionPlain":"Reliability work","categories":{"location":"EU"},"lists":[{"text":"Req","content":"<li>Go</li>"}]}]`))
		case "/workday":
			var req map[string]any
			_ = json.NewDecoder(r.Body).Decode(&req)
			workdayLimitSeen = asFloat(req["limit"])
			_, _ = w.Write([]byte(`{"total":1,"jobPostings":[{"title":"Cloud Eng","externalPath":"/job/Cloud-Eng/R1","locationsText":"Remote","postedOn":"Posted 3 Days Ago"}]}`))
		case "/personio":
			_, _ = w.Write([]byte(`<workzag-jobs><position><id>99</id><name>Backend Dev</name><subcompany>Acme DE</subcompany><office>Remote</office><createdAt>2026-05-01T00:00:00+00:00</createdAt><jobDescriptions><jobDescription><name>Desc</name><value>Go APIs</value></jobDescription></jobDescriptions></position></workzag-jobs>`))
		case "/remoteok":
			_, _ = w.Write([]byte(`[{"legal":"Please attribute RemoteOK"},{"id":"r1","position":"Go Dev","company":"Beta","url":"https://remoteok.com/r1","apply_url":"https://jobs.ashbyhq.com/beta/r1","description":"Remote Go","salary_min":100000,"salary_max":140000,"date":"2026-05-01T00:00:00Z","tags":["go"]}]`))
		case "/rss":
			_, _ = w.Write([]byte(`<rss version="2.0"><channel><item><title>Gamma: Staff Engineer</title><link>https://jobs.lever.co/gamma/99</link><guid>g99</guid><description>Build Go systems https://boards.greenhouse.io/gamma/jobs/1</description><pubDate>Fri, 01 May 2026 08:00:00 GMT</pubDate></item></channel></rss>`))
		case "/generic":
			body := `<html><body>` + strings.Repeat("<!-- pad -->", 2200) + `<div class="new-card"><a class="new-link" href="/jobs/42"><span class="new-title">Systems Engineer</span></a></div></body></html>`
			_, _ = w.Write([]byte(body))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	now := time.Date(2026, 5, 4, 12, 0, 0, 0, time.UTC)
	httpc := testRegistryClient()
	runner := NewRunner(RunnerOptions{
		Now: func() time.Time { return now },
		RepairFn: func(_ context.Context, _ registry.Source, skeleton string) (registry.SelectorCache, bool, error) {
			if !strings.Contains(skeleton, "new-card") {
				return registry.SelectorCache{}, false, nil
			}
			return registry.SelectorCache{
				CardSelector:  ".new-card",
				TitleSelector: ".new-title",
				LinkSelector:  "a.new-link",
			}, true, nil
		},
	})

	cases := []struct {
		adapter string
		path    string
		wantN   int
	}{
		{"greenhouse", "/gh", 1},
		{"ashby", "/ashby", 1},
		{"lever", "/lever", 1},
		{"workday", "/workday", 1},
		{"personio", "/personio", 1},
		{"remoteok", "/remoteok", 1},
		{"rss", "/rss", 1},
		{"generic", "/generic", 1},
	}

	for _, tc := range cases {
		res, err := runner.Fetch(context.Background(), registry.Source{
			ID:          "test:" + tc.adapter,
			Name:        "Test",
			Adapter:     tc.adapter,
			EndpointURL: srv.URL + tc.path,
		}, httpc)
		if err != nil {
			t.Fatalf("%s fetch failed: %v", tc.adapter, err)
		}
		if len(res.Jobs) != tc.wantN {
			t.Fatalf("%s expected %d jobs, got %d", tc.adapter, tc.wantN, len(res.Jobs))
		}
		if tc.adapter == "generic" && (!res.DriftDetected || !res.Repaired) {
			t.Fatalf("expected generic drift detection + one-shot repair, got drift=%t repaired=%t", res.DriftDetected, res.Repaired)
		}
		if tc.adapter == "remoteok" && len(res.DiscoveredURLs) == 0 {
			t.Fatal("expected RemoteOK to expose apply_url for snowballing")
		}
	}

	if workdayLimitSeen != 20 {
		t.Fatalf("expected Workday limit=20, got %v", workdayLimitSeen)
	}

	// Disabled opt-in adapters must fail explicitly.
	if _, err := runner.Fetch(context.Background(), registry.Source{Adapter: "linkedin_guest", EndpointURL: srv.URL}, httpc); !domain.IsKind(err, domain.ErrKindAuthRequired) {
		t.Fatalf("expected disabled linkedin_guest to fail closed, got %v", err)
	}
	if _, err := runner.Fetch(context.Background(), registry.Source{Adapter: "exec_jsonl", EndpointURL: "/bin/echo"}, httpc); !domain.IsKind(err, domain.ErrKindAuthRequired) {
		t.Fatalf("expected disabled exec_jsonl to fail closed, got %v", err)
	}
}

func TestParseRelativePostedDate(t *testing.T) {
	now := time.Date(2026, 5, 10, 12, 0, 0, 0, time.UTC)
	if got := ParseRelativePostedDate("Posted Today", now); got == nil || !got.Equal(now) {
		t.Fatalf("today mismatch: %v", got)
	}
	if got := ParseRelativePostedDate("Posted 5 Days Ago", now); got == nil || now.Sub(*got) != 5*24*time.Hour {
		t.Fatalf("5 days ago mismatch: %v", got)
	}
	if got := ParseRelativePostedDate("Posted 30+ Days Ago", now); got == nil || now.Sub(*got) != 30*24*time.Hour {
		t.Fatalf("30+ days ago mismatch: %v", got)
	}
}

func FuzzParseFeedXML(f *testing.F) {
	f.Add([]byte(`<rss><channel><item><title>A: B</title><link>https://example.com/1</link></item></channel></rss>`))
	f.Add([]byte(`<feed><entry><title>X</title><id>1</id><link href="https://example.com/x"/></entry></feed>`))
	f.Add([]byte(`<broken>`))
	src := registry.Source{ID: "fuzz", Name: "Fuzz"}
	now := time.Date(2026, 5, 1, 0, 0, 0, 0, time.UTC)
	f.Fuzz(func(_ *testing.T, data []byte) {
		_, _, _ = ParseFeedXML(src, data, now)
	})
}

func FuzzExtractGenericHTML(f *testing.F) {
	f.Add([]byte(`<html><script type="application/ld+json">{"@type":"JobPosting","title":"Eng","url":"https://a.com/1"}</script></html>`))
	f.Add([]byte(`<div class="card"><a href="/1">Role</a></div>`))
	src := registry.Source{ID: "fuzz", Name: "Fuzz", EndpointURL: "https://example.com/jobs", Selectors: registry.SelectorCache{CardSelector: ".card", TitleSelector: "a", LinkSelector: "a"}}
	now := time.Date(2026, 5, 1, 0, 0, 0, 0, time.UTC)
	f.Fuzz(func(_ *testing.T, data []byte) {
		_, _ = extractGenericHTML(src, data, now)
	})
}

func FuzzParseWorkdayDate(f *testing.F) {
	f.Add("Posted Today")
	f.Add("Posted 14 Days Ago")
	f.Add("2026-05-01")
	now := time.Date(2026, 5, 10, 12, 0, 0, 0, time.UTC)
	f.Fuzz(func(_ *testing.T, s string) {
		_ = ParseRelativePostedDate(s, now)
	})
}

func TestMultilineSectionsATSDomainExclusionAliasesAndNextData(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/gh-rich":
			_, _ = w.Write([]byte(`{"jobs":[{"id":55,"title":"Go Dev","company_name":"Acme","absolute_url":"https://boards.greenhouse.io/acme/jobs/55","updated_at":"2026-05-01T10:00:00Z","content":"&lt;h2&gt;Requirements&lt;/h2&gt;&lt;ul&gt;&lt;li&gt;Production Go and SQL&lt;/li&gt;&lt;li&gt;Take-home assignment&lt;/li&gt;&lt;/ul&gt;","location":{"name":"Remote"}}]}`))
		case "/atom":
			_, _ = w.Write([]byte(`<?xml version="1.0" encoding="utf-8"?><feed xmlns="http://www.w3.org/2005/Atom"><entry><id>e1</id><title>Beta: Go Engineer</title><link href="https://jobs.lever.co/beta/1"/><summary>Build APIs in Go.</summary></entry></feed>`))
		case "/next":
			_, _ = w.Write([]byte(`<html><head><script id="__NEXT_DATA__" type="application/json">{"props":{"pageProps":{"job":{"@type":"JobPosting","title":"Next Role","hiringOrganization":{"name":"NextCo"},"url":"https://nextco.example.test/jobs/7","description":"Build Go systems."}}}}</script></head></html>`))
		}
	}))
	defer srv.Close()

	httpc := testRegistryClient()
	runner := NewRunner(RunnerOptions{Now: func() time.Time { return time.Date(2026, 5, 4, 12, 0, 0, 0, time.UTC) }})

	ghRes, err := runner.Fetch(context.Background(), registry.Source{ID: "gh-rich", Adapter: "greenhouse", EndpointURL: srv.URL + "/gh-rich"}, httpc)
	if err != nil || len(ghRes.Jobs) != 1 {
		t.Fatalf("greenhouse rich fetch failed: len=%d err=%v", len(ghRes.Jobs), err)
	}
	job := ghRes.Jobs[0]
	if job.CompanyDomain != "" {
		t.Fatalf("ATS host must not populate CompanyDomain, got %q", job.CompanyDomain)
	}
	if !strings.Contains(job.DescriptionSections.MustHave, "Production Go") {
		t.Fatalf("expected MustHave populated from multiline JD, got %+v", job.DescriptionSections)
	}
	if len(job.AssessmentSignals) == 0 || job.AssessmentSignals[0] != "take-home" {
		t.Fatalf("expected take-home assessment signal, got %+v", job.AssessmentSignals)
	}

	atomRes, err := runner.Fetch(context.Background(), registry.Source{ID: "atom-1", Adapter: "rss_atom", EndpointURL: srv.URL + "/atom"}, httpc)
	if err != nil || len(atomRes.Jobs) != 1 {
		t.Fatalf("rss_atom alias fetch failed: len=%d err=%v", len(atomRes.Jobs), err)
	}

	nextRes, err := runner.Fetch(context.Background(), registry.Source{ID: "next-1", Adapter: "generic", EndpointURL: srv.URL + "/next"}, httpc)
	if err != nil || len(nextRes.Jobs) != 1 || nextRes.Jobs[0].Title != "Next Role" {
		t.Fatalf("generic __NEXT_DATA__ fetch failed: jobs=%+v err=%v", nextRes.Jobs, err)
	}
}
