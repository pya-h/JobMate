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

func TestBuildAnswersFormSuggestedValueLimitsAndCompensation(t *testing.T) {
	kb := sampleKB()
	cfg := config.Default()
	cfg.Compensation = config.CompensationConfig{
		Currency:  "USD",
		Period:    "annual",
		MinFloor:  90000,
		TargetAsk: 0,
		TaxBasis:  "b2b_contractor",
	}
	cfg.Answers.SalaryAnswerStyle = "range_plus_ask"

	form := &domain.CapturedFormSchema{
		Capturability: domain.CapturabilityFull,
		Fields: []domain.FormField{
			{
				ID:             "q-custom",
				Label:          "Briefly describe your API work",
				InputType:      "textarea",
				Classification: domain.FieldFreeText,
				SuggestedValue: "I built low-latency Go and PostgreSQL backend services with strict schema checks and automated CI verification across production.",
				MaxWords:       8,
			},
			{
				ID:             "q-sal",
				Label:          "Expected monthly rate?",
				InputType:      "text",
				Classification: domain.FieldFreeText,
			},
			{
				ID:             "q-file",
				Label:          "Upload Resume",
				InputType:      "file",
				Classification: domain.FieldFileUpload,
			},
		},
	}
	job := domain.NormalizedJob{
		Title:   "Backend Engineer",
		Company: "Acme Corp",
		CompensationParsed: &domain.CompensationRange{
			Min:      96000,
			Max:      120000,
			Currency: "USD",
			Period:   "annual",
		},
	}
	p := plan.Build(context.Background(), plan.Input{
		KB:     kb,
		Job:    job,
		Form:   form,
		Config: cfg,
	})
	var gotCustom, gotSal string
	for _, a := range p.Answers {
		if a.FieldID == "q-file" {
			t.Fatalf("file upload field must not produce a text answer: %+v", a)
		}
		if a.FieldID == "q-custom" {
			gotCustom = a.Answer
		}
		if a.FieldID == "q-sal" {
			gotSal = a.Answer
		}
	}
	if gotCustom == "" || len(strings.Fields(gotCustom)) > 8 {
		t.Fatalf("expected suggested value trimmed to <=8 words, got %q", gotCustom)
	}
	// B2B buffer applies 1.25x to annual 96k-120k => 120k-150k annual => 10000-12500/mo, midpoint 11250/mo.
	if !strings.Contains(gotSal, "10000-12500 USD/mo") || !strings.Contains(gotSal, "11250 USD/mo") {
		t.Fatalf("unexpected B2B monthly compensation recommendation: %q", gotSal)
	}

	singleCfg := cfg
	singleCfg.Compensation.TargetAsk = 120000
	singleCfg.Answers.SalaryAnswerStyle = "single_ask"
	if got := plan.RecommendCompensation(singleCfg.Compensation, singleCfg.Answers, nil, "What is your hourly rate?"); got != "60 USD/hr" {
		t.Fatalf("expected 60 USD/hr single_ask, got %q", got)
	}

	negCfg := cfg
	negCfg.Answers.SalaryAnswerStyle = "negotiable_text"
	if got := plan.RecommendCompensation(negCfg.Compensation, negCfg.Answers, nil, "Salary expectations?"); !strings.Contains(strings.ToLower(got), "open to discussing") {
		t.Fatalf("expected negotiable text, got %q", got)
	}
}

func TestBuildSuppressesFreeTextAnswersForAIDirectedForm(t *testing.T) {
	form := &domain.CapturedFormSchema{
		Capturability:            domain.CapturabilityFull,
		HasAIDirectedInstruction: true,
		Fields: []domain.FormField{{
			ID:             "q-problem",
			Label:          "Describe a difficult technical problem you solved",
			InputType:      "textarea",
			Classification: domain.FieldFreeText,
			SuggestedValue: "This should be ignored.",
		}},
	}
	p := plan.Build(context.Background(), plan.Input{
		KB:     sampleKB(),
		Job:    domain.NormalizedJob{Title: "Backend Engineer"},
		Form:   form,
		Config: config.Default(),
	})
	if len(p.Answers) != 1 || p.Answers[0].Answer != "[MANUAL REVIEW REQUIRED]" || !p.Answers[0].NeedsUserInput {
		t.Fatalf("expected a manual review marker instead of a free-text answer, got %+v", p.Answers)
	}
	if p.Answers[0].KBRef != "" {
		t.Fatalf("withheld answer must not carry a suggested KB source: %+v", p.Answers[0])
	}
	noFields := plan.Build(context.Background(), plan.Input{
		KB:     sampleKB(),
		Job:    domain.NormalizedJob{Title: "Backend Engineer"},
		Form:   &domain.CapturedFormSchema{HasAIDirectedInstruction: true},
		Config: config.Default(),
	})
	if len(noFields.Answers) != 1 || noFields.Answers[0].FieldID != "manual_review" {
		t.Fatalf("uncaptured AI-directed form must still require manual review: %+v", noFields.Answers)
	}
}

func TestFallbackWritingDoesNotInventPersonalClaims(t *testing.T) {
	cfg := config.Default()
	cfg.Automation.CoverLetterPolicy = domain.CoverLetterAlways
	p := plan.Build(context.Background(), plan.Input{
		KB:     domain.CompiledKB{},
		Job:    domain.NormalizedJob{Title: "Frontend Engineer", Company: "Acme", WorkMode: "remote"},
		Config: cfg,
	})

	if len(p.SummaryLines) != 0 {
		t.Fatalf("unexpected unsupported resume summary: %+v", p.SummaryLines)
	}
	if p.CoverLetter == nil || p.CoverLetter.Opening != "I am applying for the Frontend Engineer role at Acme." {
		t.Fatalf("unexpected cover letter opening: %+v", p.CoverLetter)
	}
	if p.CoverLetter.ProofParagraph != "" || p.CoverLetter.CompanyPara != "" {
		t.Fatalf("cover letter must omit unsupported experience and preference claims: %+v", p.CoverLetter)
	}
	joined := strings.ToLower(strings.Join(p.SummaryLines, " ") + " " + p.CoverLetter.Opening + " " + p.CoverLetter.Closing)
	for _, claim := range []string{"backend engineer", "production systems", "comfortable", "i prefer", "i am happy"} {
		if strings.Contains(joined, claim) {
			t.Errorf("unsupported fallback claim %q remains in %q", claim, joined)
		}
	}
}

func TestCompensationStylesAndHowDidYouHear(t *testing.T) {
	cfg := config.Default()
	cfg.Compensation = config.CompensationConfig{
		Currency:  "USD",
		Period:    "annual",
		TargetAsk: 120000,
		TaxBasis:  "b2b_contractor",
	}
	cfg.Answers.SalaryAnswerStyle = "leave_blank"
	if got := plan.RecommendCompensation(cfg.Compensation, cfg.Answers, nil, "Expected salary?"); got != "" {
		t.Fatalf("leave_blank must return empty, got %q", got)
	}
	cfg.Answers.SalaryAnswerStyle = "ask_only"
	if got := plan.RecommendCompensation(cfg.Compensation, cfg.Answers, nil, "Expected salary?"); got != "120000 USD/yr" {
		t.Fatalf("ask_only got %q, want 120000 USD/yr", got)
	}
	cfg.Answers.SalaryAnswerStyle = "range_only"
	if got := plan.RecommendCompensation(cfg.Compensation, cfg.Answers, nil, "Expected salary?"); got != "108000-132000 USD/yr" {
		t.Fatalf("range_only got %q, want 108000-132000 USD/yr", got)
	}

	if got := plan.FormatHowDidYouHear("source_board"); got != "Job board" {
		t.Fatalf("source_board -> %q", got)
	}
	if got := plan.FormatHowDidYouHear("company_site"); got != "Company careers page" {
		t.Fatalf("company_site -> %q", got)
	}
	if got := plan.FormatHowDidYouHear("leave_blank"); got != "" {
		t.Fatalf("leave_blank -> %q", got)
	}
	if got := plan.FormatHowDidYouHear("Friend referral"); got != "Friend referral" {
		t.Fatalf("custom -> %q", got)
	}
}
