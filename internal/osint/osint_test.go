package osint

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"go.uber.org/goleak"

	"github.com/pya-h/JobMate/internal/ai/provider"
	"github.com/pya-h/JobMate/internal/domain"
	"github.com/pya-h/JobMate/internal/search"
	"github.com/pya-h/JobMate/internal/sources/discoverweb"
)

type fakeLLM struct {
	name string
	text string
}

func (f fakeLLM) Name() string           { return f.name }
func (f fakeLLM) IsLocal() bool          { return true }
func (f fakeLLM) TrainsOnFreeTier() bool { return false }
func (f fakeLLM) CostTier() string       { return "local_free" }
func (f fakeLLM) ListModels(_ context.Context) ([]provider.ModelInfo, error) {
	return nil, nil
}
func (f fakeLLM) HealthCheck(_ context.Context) provider.HealthStatus {
	return provider.HealthStatus{Provider: f.name, OK: true}
}
func (f fakeLLM) Generate(_ context.Context, _ provider.GenerateRequest) (provider.GenerateResponse, error) {
	return provider.GenerateResponse{Model: f.name, Text: f.text}, nil
}

type fakeSearch struct {
	hits []discoverweb.SearchHit
}

func (f fakeSearch) Name() string { return "fake" }
func (f fakeSearch) Search(_ context.Context, _ string, _ int) ([]discoverweb.SearchHit, error) {
	return f.hits, nil
}

func TestPreselectPassagesFiltersBoilerplate(t *testing.T) {
	docs := map[string]string{
		"https://acme.test/about": "Welcome to our lovely blog page with recipes and cats. " +
			"Acme is headquartered in Berlin, Germany and hires international contractors via Deel.",
		"https://acme.test/interview": "Our engineering interview process includes a HackerRank assessment and a short take-home exercise. " +
			"Here are ten nice gardening tips for spring.",
	}
	got := PreselectPassages(docs, osintQueryTerms, 3)
	if len(got) == 0 {
		t.Fatalf("expected non-empty preselected passages")
	}
	joined := strings.ToLower(got[0].Text)
	if !strings.Contains(joined, "deel") && !strings.Contains(joined, "hackerrank") {
		t.Fatalf("expected high-signal passage first, got %q", got[0].Text)
	}
}

func TestResearchDeterministicAndCouncil(t *testing.T) {
	defer goleak.VerifyNone(t)

	article := strings.Repeat("Acme is headquartered in Berlin, Germany and uses Deel as an EOR partner for international engineers. ", 4) +
		"Our process uses HackerRank assessments and our code lives at https://github.com/acme-labs. " +
		"Compensation band disclosed around $110,000 - $140,000. Some reviews mention a hiring freeze in 2025."

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(`<html><body><article><p>` + article + `</p></article></body></html>`))
	}))
	defer srv.Close()

	sr := search.NewRouter(search.Options{HTTPClient: srv.Client(), AllowLoopback: true}, search.ProviderEntry{
		Provider: fakeSearch{hits: []discoverweb.SearchHit{
			{Title: "About Acme", URL: srv.URL, Snippet: "Acme headquartered in Berlin Germany via Deel"},
		}},
	})

	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	res, err := Research(context.Background(), sr, ResearchRequest{
		CompanyName:   "Acme",
		CompanySlug:   "acme",
		AmbiguousElig: true,
		CouncilProposer: []provider.Provider{
			fakeLLM{name: "p1", text: "ELIGIBLE per " + srv.URL},
			fakeLLM{name: "p2", text: "ELIGIBLE per " + srv.URL},
		},
		CouncilJudge: fakeLLM{name: "judge", text: "should be skipped"},
		Now:          func() time.Time { return now },
	})
	if err != nil {
		t.Fatalf("unexpected research error: %v", err)
	}
	if !res.UsedCouncil || !res.JudgeSkipped {
		t.Fatalf("expected unanimous council early exit, got used=%v skipped=%v", res.UsedCouncil, res.JudgeSkipped)
	}
	if res.Brief.HiringModelEvidence != domain.HiringModelEOR {
		t.Fatalf("expected EOR evidence, got %s", res.Brief.HiringModelEvidence)
	}
	if !res.Brief.AssessmentDetected || len(res.Brief.PublicGitHubOrgs) == 0 || len(res.Brief.CompBenchmarks) == 0 {
		t.Fatalf("expected assessment, github org, and comp benchmark detection: %+v", res.Brief)
	}
	if len(res.Brief.EmployeeSentiment.Warnings) == 0 {
		t.Fatalf("expected hiring freeze warning")
	}
	if res.FactTTLs.LegalJurisdiction.Sub(now) != TTLLegalJurisdiction {
		t.Fatalf("unexpected jurisdiction TTL delta: %v", res.FactTTLs.LegalJurisdiction.Sub(now))
	}
	if res.FactTTLs.Sentiment.Sub(now) != TTLSentiment {
		t.Fatalf("unexpected sentiment TTL delta: %v", res.FactTTLs.Sentiment.Sub(now))
	}
	if !IsBriefFresh(res.Brief, now.Add(24*time.Hour)) {
		t.Fatalf("expected brief to be fresh after 1 day")
	}
}

func TestCouncilIneligibleAndDeterministicNoiseGuards(t *testing.T) {
	defer goleak.VerifyNone(t)
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)

	// Lowercase prose and ambiguous English nouns must not fabricate HQ/parent/EOR.
	noisy := ExtractDeterministicBrief("acme", "Acme", []Passage{
		{URL: "https://acme.test", Text: "We are based in our distributed culture, part of our mission to be a force multiplier for engineers eating oyster soup."},
	}, nil, now)
	if noisy.LegalJurisdiction != "" || noisy.ParentEntity != "" || noisy.HiringModelEvidence != domain.HiringModelUnknown {
		t.Fatalf("unexpected false-positive extraction: %+v", noisy)
	}

	// Council INELIGIBLE maps to canonical USEUNexusRisk="high" + EligibilityVerdict.
	article := strings.Repeat("Acme requires strict local entity hiring only and enforces export control restrictions. ", 4)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(`<html><body><article><p>` + article + `</p></article></body></html>`))
	}))
	defer srv.Close()

	sr := search.NewRouter(search.Options{HTTPClient: srv.Client(), AllowLoopback: true}, search.ProviderEntry{
		Provider: fakeSearch{hits: []discoverweb.SearchHit{{Title: "Policy", URL: srv.URL, Snippet: "export control entity only"}}},
	})
	res, err := Research(context.Background(), sr, ResearchRequest{
		CompanyName:   "Acme",
		CompanySlug:   "acme",
		AmbiguousElig: true,
		CouncilProposer: []provider.Provider{
			fakeLLM{name: "p1", text: `{"verdict":"INELIGIBLE"} ` + srv.URL},
			fakeLLM{name: "p2", text: "NOT ELIGIBLE per " + srv.URL},
		},
		Now: func() time.Time { return now },
	})
	if err != nil {
		t.Fatalf("Research failed: %v", err)
	}
	if res.EligibilityVerdict != domain.EligibilityIneligible || res.Brief.USEUNexusRisk != "high" {
		t.Fatalf("expected INELIGIBLE + high nexus, got verdict=%s nexus=%q", res.EligibilityVerdict, res.Brief.USEUNexusRisk)
	}
}
