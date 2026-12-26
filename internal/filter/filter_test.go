package filter

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/pya-h/JobMate/internal/compute"
	"github.com/pya-h/JobMate/internal/domain"
)

func TestScamAndAgencyDetectors(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"events":[{"eventAction":"registration","eventDate":"2026-12-01T00:00:00Z"}]}`))
	}))
	defer srv.Close()

	rdap := NewRDAPChecker(srv.Client())
	rdap.BaseURL = srv.URL
	rdap.Now = func() time.Time { return time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC) }

	scamJob := domain.NormalizedJob{
		Title:          "Remote Data Entry",
		Company:        "Shady Corp",
		CompanyDomain:  "fresh-scam.example",
		RawDescription: "Pay a small upfront fee and interview only via Telegram with hiring@gmail.com.",
	}
	flags := DetectScamFlags(context.Background(), scamJob, rdap)
	want := map[string]bool{"upfront_fee": false, "chat_only_interview": false, "freemail_contact": false, "new_domain_under_90d": false}
	for _, f := range flags {
		if _, ok := want[f]; ok {
			want[f] = true
		}
	}
	for k, seen := range want {
		if !seen {
			t.Fatalf("expected scam flag %q, got %v", k, flags)
		}
	}

	agJob := domain.NormalizedJob{
		Company:        "Acme Talent",
		RawDescription: "We are hiring on behalf of our client for a Go engineer role.",
	}
	if !DetectStaffingAgency(agJob, nil) {
		t.Fatal("expected staffing agency detected")
	}
}

func TestTriStateGeopoliticalTriage(t *testing.T) {
	lex := compute.DefaultLexiconBundle()
	cfg := TriageConfig{
		PrimaryTitles:               []string{"backend engineer", "go engineer"},
		TargetLanguages:             []string{"en"},
		DeepCountryRestrictionCheck: false,
	}

	// 1. Explicit hard disqualifier -> INELIGIBLE (0 tokens).
	inel := EvaluateTriage(context.Background(), TriageInput{
		Job: domain.NormalizedJob{
			Title:          "Senior Go Engineer",
			RawDescription: "US citizens only with active secret clearance.",
		},
		DetectedLanguage: "en",
		Lexicon:          lex,
	}, cfg, nil)
	if inel.EligibilityStatus != domain.EligibilityIneligible || inel.HardFilterPassed {
		t.Fatalf("expected INELIGIBLE, got %+v", inel)
	}

	// 2. Explicit worldwide + EOR -> ELIGIBLE.
	elig := EvaluateTriage(context.Background(), TriageInput{
		Job: domain.NormalizedJob{
			Title:          "Senior Go Engineer",
			LocationRaw:    "Remote",
			RawDescription: "Work from anywhere! We hire via Deel or B2B contract.",
		},
		DetectedLanguage: "en",
		Lexicon:          lex,
	}, cfg, nil)
	if elig.EligibilityStatus != domain.EligibilityEligible {
		t.Fatalf("expected ELIGIBLE, got %+v", elig)
	}

	// 3. Ambiguous EMEA / Web3 / sanctions mention -> NEEDS_DEEP_RESEARCH.
	amb := EvaluateTriage(context.Background(), TriageInput{
		Job: domain.NormalizedJob{
			Title:          "Backend Engineer",
			LocationRaw:    "Remote (EMEA)",
			RawDescription: "Join our global Web3 team building open-source Go infrastructure.",
		},
		DetectedLanguage: "en",
		Lexicon:          lex,
	}, cfg, nil)
	if amb.EligibilityStatus != domain.EligibilityNeedsDeepResearch {
		t.Fatalf("expected NEEDS_DEEP_RESEARCH, got %+v", amb)
	}

	// 4. Cached country canary exclusion short-circuits to INELIGIBLE.
	no := false
	canary := EvaluateTriage(context.Background(), TriageInput{
		Job: domain.NormalizedJob{
			Title:          "Backend Engineer",
			RawDescription: "Work from anywhere!",
		},
		DetectedLanguage:      "en",
		CachedCountryCanaryOK: &no,
		Lexicon:               lex,
	}, cfg, nil)
	if canary.EligibilityStatus != domain.EligibilityIneligible {
		t.Fatalf("expected cached canary INELIGIBLE, got %+v", canary)
	}

	// 5. FreshnessMaxDays enforces stale_posting rejection.
	staleCfg := cfg
	staleCfg.FreshnessMaxDays = 30
	stale := EvaluateTriage(context.Background(), TriageInput{
		Job: domain.NormalizedJob{
			Title:          "Backend Engineer",
			RawDescription: "Work from anywhere!",
		},
		DetectedLanguage: "en",
		FreshnessDays:    45,
		Lexicon:          lex,
	}, staleCfg, nil)
	if stale.EligibilityStatus != domain.EligibilityIneligible || len(stale.Disqualifiers) == 0 || stale.Disqualifiers[0] != "stale_posting" {
		t.Fatalf("expected stale_posting INELIGIBLE, got %+v", stale)
	}
}
