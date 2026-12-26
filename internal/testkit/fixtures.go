package testkit

import (
	"time"

	"github.com/pya-h/JobMate/internal/domain"
)

// FixedUTC guarantees tests never depend on host clock or local timezone.
var FixedUTC = time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)

func SyntheticKB() domain.CompiledKB {
	return domain.CompiledKB{
		SchemaVersion: 1,
		CompiledAt:    FixedUTC,
		Identity: domain.Identity{
			FullName:             "Alex Example",
			DisplayName:          "Alex Example",
			Email:                "alex@example.test",
			ResidenceCountry:     "Exampleland",
			CitizenshipCountries: []string{"Exampleland"},
			Timezone:             "UTC+00:00",
			NoticePeriod:         "2 weeks",
			Links: domain.IdentityLinks{
				GitHub:    "https://github.com/example/alex",
				Portfolio: "https://alex.example.test",
			},
		},
		Skills: []domain.SkillEntry{
			{
				CanonicalName: "Go",
				Aliases:       []string{"Golang"},
				Category:      "language",
				Maturity:      domain.SkillProduction,
				YearsEstimate: 5,
				LastUsedYear:  2026,
			},
			{
				CanonicalName: "PostgreSQL",
				Aliases:       []string{"Postgres"},
				Category:      "database",
				Maturity:      domain.SkillProduction,
				YearsEstimate: 4,
				LastUsedYear:  2026,
			},
		},
		Experiences: []domain.Experience{
			{
				ID:        "exp-acme",
				RoleTitle: "Senior Backend Engineer",
				Company:   "Acme Systems",
				StartDate: "2023-01",
				EndDate:   "2026-06",
				Location:  "Remote",
				Bullets: []domain.BulletFact{
					{
						ID:              "b-acme-1",
						Text:            "Reduced API p99 latency by 42% using PostgreSQL partial indexes and bounded Go worker pools.",
						SkillTags:       []string{"Go", "PostgreSQL"},
						MetricRefs:      []string{"m-p99"},
						Confidentiality: domain.ConfidentialityPublic,
						Provenance:      domain.Provenance{File: "experience.md", LineStart: 10, LineEnd: 12},
					},
				},
			},
		},
		ProudProjects: []domain.ProudProject{
			{
				ID:      "pp-1",
				Title:   "StreamQueue",
				RepoURL: "https://github.com/example/streamqueue",
				Summary: "Bounded zero-allocation job queue written in pure Go.",
				Stack:   []string{"Go", "PostgreSQL"},
				Status:  domain.ItemConfirmed,
				Provenance: domain.Provenance{
					File:      "proud-projects.md",
					LineStart: 1,
					LineEnd:   8,
				},
			},
		},
		SolvedProblems: []domain.SolvedProblem{
			{
				ID:                   "sp-1",
				Title:                "Eliminated Postgres pool starvation under burst retries",
				ProjectRef:           "exp-acme",
				CommitSHA:            "abc1234",
				Symptom:              "HTTP 503 spikes during downstream timeouts.",
				RootCause:            "Unbounded retry goroutines held DB connections across outbound calls.",
				SolutionAndTradeoffs: "Moved external calls outside transactions and added jittered backoff.",
				Impact:               "Zero pool exhaustion alerts across peak traffic.",
				Tags:                 []string{"Go", "PostgreSQL", "concurrency"},
				Status:               domain.ItemConfirmed,
				Provenance: domain.Provenance{
					File:      "complex-problems.md",
					LineStart: 1,
					LineEnd:   10,
				},
			},
		},
		NeverClaims: []domain.NeverClaim{
			{
				ID:               "nc-1",
				PatternOrConcept: "Kubernetes cluster admin",
				Reason:           "Only used hosted containers; never operated clusters.",
				Severity:         "hard",
			},
		},
	}
}

func SyntheticJob() domain.NormalizedJob {
	posted := FixedUTC.Add(-24 * time.Hour)
	return domain.NormalizedJob{
		CanonicalID:     "job-synth-001",
		Title:           "Senior Backend Engineer (Go)",
		NormalizedTitle: "senior backend engineer go",
		Company:         "Northwind Cloud",
		CompanySlug:     "northwind-cloud",
		CompanyDomain:   "northwind.example.test",
		ApplyURL:        "https://jobs.example.test/northwind/backend-go",
		ATSType:         "greenhouse",
		LocationRaw:     "Remote - Worldwide",
		WorkMode:        "remote",
		RequiredSkills:  []string{"Go", "PostgreSQL"},
		RawDescription:  "We are hiring a Senior Backend Engineer experienced with Go and PostgreSQL.",
		PostedAt:        &posted,
		FirstSeenAt:     posted,
		LastSeenAt:      FixedUTC,
	}
}
