package plan_test

import (
	"context"
	"strings"
	"testing"

	"github.com/pya-h/JobMate/internal/config"
	"github.com/pya-h/JobMate/internal/deliver/plan"
	"github.com/pya-h/JobMate/internal/domain"
)

func sampleKB() domain.CompiledKB {
	return domain.CompiledKB{
		Identity: domain.Identity{
			FullName:     "Alex Doe",
			Email:        "alex@example.test",
			NoticePeriod: "2 weeks",
		},
		Skills: []domain.SkillEntry{
			{CanonicalName: "Go", Category: "Languages", Maturity: domain.SkillProduction},
			{CanonicalName: "PostgreSQL", Category: "Data", Maturity: domain.SkillProduction},
			{CanonicalName: "Kubernetes", Category: "Infra", Maturity: domain.SkillAbsent},
		},
		Experiences: []domain.Experience{
			{
				ID:        "exp-1",
				RoleTitle: "Senior Backend Engineer",
				Company:   "Beta Systems",
				StartDate: "2024-01",
				Bullets: []domain.BulletFact{
					{ID: "b1", Text: "Reduced API p99 latency by 42% using Go and PostgreSQL pooling.", MetricRefs: []string{"m1"}, Confidentiality: domain.ConfidentialityPublic},
					{ID: "b2", Text: "Built secret internal key tool.", Confidentiality: domain.ConfidentialityPrivate},
					{ID: "b3", Text: "Migrated billing jobs to Kafka queues.", Confidentiality: domain.ConfidentialityPublic},
					{ID: "b4", Text: "Wrote integration tests for ingestion workers.", Confidentiality: domain.ConfidentialityPublic},
				},
			},
		},
		ProudProjects: []domain.ProudProject{
			{ID: "pp-1", Title: "LogPipe", Summary: "Streaming log aggregator in Go.", Stack: []string{"Go"}, Status: domain.ItemConfirmed},
		},
		SolvedProblems: []domain.SolvedProblem{
			{ID: "sp-1", Title: "Race fix", RootCause: "Shared map mutation", SolutionAndTradeoffs: "Added sync.RWMutex", Status: domain.ItemConfirmed},
		},
		NeverClaims: []domain.NeverClaim{
			{ID: "nc-1", PatternOrConcept: "Kubernetes", Reason: "No production K8s", Severity: "hard"},
			{ID: "nc-2", PatternOrConcept: "Kafka", Reason: "Excluded scope", Severity: "hard"},
		},
	}
}

func TestBuildPlanDualFormAndNeverClaims(t *testing.T) {
	kb := sampleKB()
	job := domain.NormalizedJob{
		Title:          "Backend Go Engineer",
		Company:        "Acme Corp",
		WorkMode:       "remote",
		RequiredSkills: []string{"Go", "PostgreSQL", "Kubernetes"},
		RawDescription: "Build scalable Go and PostgreSQL services on Kubernetes.",
	}
	cfg := config.Default()

	p := plan.Build(context.Background(), plan.Input{
		KB:     kb,
		Job:    job,
		Config: cfg,
	})

	joined := strings.Join(p.MatchedKeywords, ", ")
	if !strings.Contains(joined, "Go (Golang)") || !strings.Contains(joined, "PostgreSQL (Postgres)") {
		t.Fatalf("expected dual-form keywords, got %v", p.MatchedKeywords)
	}
	if strings.Contains(joined, "Kubernetes") {
		t.Fatalf("absent/never-claim skill leaked into keywords: %v", p.MatchedKeywords)
	}
	if !p.IncludeCoverLetter || p.CoverLetter == nil {
		t.Fatal("expected cover letter for unknown form under when_asked_or_unknown")
	}
	for _, b := range p.Experiences[0].Bullets {
		if b.BulletID == "b2" {
			t.Fatal("private bullet must be excluded")
		}
		if b.BulletID == "b3" {
			t.Fatal("never-claim bullet must be excluded")
		}
	}
	if len(p.GapBridges) == 0 || p.GapBridges[0].Requirement != "Kubernetes" {
		t.Fatalf("expected Kubernetes gap bridge, got %+v", p.GapBridges)
	}

	if !plan.TrimLowestRelevanceBullet(&p) {
		// Only 2 bullets left (b1, b4) because b2 private and b3 never-claim; add one and verify trim.
		p.Experiences[0].Bullets = append(p.Experiences[0].Bullets, plan.BulletSelection{BulletID: "b5", Text: "Extra", Score: 0.1})
		if !plan.TrimLowestRelevanceBullet(&p) {
			t.Fatal("expected TrimLowestRelevanceBullet to succeed with 3 bullets")
		}
	}
}

func FuzzSelectionPlanDecode(f *testing.F) {
	f.Add(`{"focus_line":"Go engineer","experience_bullets":{"exp-1":["b1"]}}`)
	f.Add("```json\n{}\n```")
	f.Add("not json")
	f.Fuzz(func(t *testing.T, s string) {
		if len(s) > 16*1024 {
			t.Skip()
		}
		_, _ = plan.DecodeCompactJSON(s)
	})
}
