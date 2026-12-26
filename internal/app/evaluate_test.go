package app

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/pya-h/JobMate/internal/config"
	"github.com/pya-h/JobMate/internal/domain"
)

func TestEvaluateWhyAndDigestOver220Jobs(t *testing.T) {
	tmp := t.TempDir()
	svc := NewService(Options{WorkspacesRoot: tmp, Getenv: func(string) string { return "" }})
	if _, err := svc.InitWorkspace(context.Background(), "eval-user"); err != nil {
		t.Fatalf("InitWorkspace: %v", err)
	}

	now := time.Date(2026, 5, 10, 12, 0, 0, 0, time.UTC)
	jobs := make([]domain.NormalizedJob, 220)
	for i := 0; i < 220; i++ {
		title := "Senior Go Backend Engineer"
		desc := "Build Go and PostgreSQL distributed services. Work from anywhere via Deel EOR."
		loc := "Remote"
		switch i {
		case 0:
			desc = "US citizens only. Active secret clearance required for this Go role."
		case 1:
			loc = "Remote (EMEA)"
			desc = "Join our Web3 open-source Go platform team working across Europe."
		case 2:
			desc = "Interview only via Telegram and pay an upfront fee for training."
		case 3:
			desc = "We are hiring on behalf of our client for a senior Go backend role."
		}
		jobs[i] = domain.NormalizedJob{
			CanonicalID:    fmt.Sprintf("job-%03d", i),
			Title:          title,
			Company:        fmt.Sprintf("Company %d", i),
			CompanySlug:    fmt.Sprintf("company-%d", i),
			ApplyURL:       fmt.Sprintf("https://example.com/jobs/%d", i),
			ATSType:        "greenhouse",
			LocationRaw:    loc,
			WorkMode:       "remote",
			RawDescription: desc,
			PostedAt:       &now,
			FirstSeenAt:    now,
			LastSeenAt:     now,
		}
	}

	res, err := svc.EvaluateJobs(context.Background(), "eval-user", EvaluateOptions{
		Jobs: jobs,
		Now:  func() time.Time { return now },
	})
	if err != nil {
		t.Fatalf("EvaluateJobs: %v", err)
	}
	if res.AICalls != 0 {
		t.Fatalf("expected 0 AI calls, got %d", res.AICalls)
	}
	if res.JobsEvaluated != 220 {
		t.Fatalf("expected 220 evaluated, got %d", res.JobsEvaluated)
	}
	if res.IneligibleCount < 1 || res.NeedsResearchCnt < 1 || res.ScamFlaggedCount < 1 || res.AgencyCount < 1 {
		t.Fatalf("expected rejected/ambiguous/scam/agency counts >= 1, got %+v", res)
	}

	// Verify digest reads persisted evaluations.
	dig, err := svc.BuildDigest(context.Background(), "eval-user", 5)
	if err != nil {
		t.Fatalf("BuildDigest: %v", err)
	}
	if len(dig.TopEligible) == 0 || dig.TotalEvaluated != 220 {
		t.Fatalf("unexpected digest: %+v", dig)
	}

	// Verify EvaluateBatch explanations for rejected, ambiguous, scam, and agency cases.
	whyRes, _, err := EvaluateBatch(context.Background(), jobs[:4], domain.CompiledKB{}, config.Default(), EvaluateOptions{}, nil, 0, now)
	if err != nil {
		t.Fatalf("EvaluateBatch: %v", err)
	}
	if whyRes[0].EligibilityStatus != domain.EligibilityIneligible {
		t.Fatalf("expected job-000 INELIGIBLE, got %s", whyRes[0].EligibilityStatus)
	}
	if whyRes[1].EligibilityStatus != domain.EligibilityNeedsDeepResearch {
		t.Fatalf("expected job-001 NEEDS_DEEP_RESEARCH, got %s", whyRes[1].EligibilityStatus)
	}
	if len(whyRes[2].ScamFlags) == 0 {
		t.Fatalf("expected job-002 scam flags")
	}
	if !whyRes[3].AgencyFlag {
		t.Fatalf("expected job-003 agency flag")
	}

	// Scam-flagged job must not appear in TopCandidateIDs.
	for _, cid := range res.TopCandidateIDs {
		if cid == "job-002" {
			t.Fatal("scam-flagged job-002 must not appear in TopCandidateIDs")
		}
	}

	// Timezone string with bare "UTC+" must not panic.
	if got := estimateTimezoneFit(domain.NormalizedJob{TimezoneBounds: "UTC+ (flexible)"}, 4); got <= 0 {
		t.Fatalf("unexpected timezone fit: %v", got)
	}
}
