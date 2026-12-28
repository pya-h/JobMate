package render_test

import (
	"strings"
	"testing"
	"time"

	"github.com/pya-h/JobMate/internal/config"
	"github.com/pya-h/JobMate/internal/deliver/plan"
	"github.com/pya-h/JobMate/internal/deliver/render"
	"github.com/pya-h/JobMate/internal/domain"
)

func TestRenderResumeHTMLATSHygieneAndDates(t *testing.T) {
	now := time.Date(2026, 12, 27, 0, 0, 0, 0, time.UTC)
	kb := domain.CompiledKB{
		Identity: domain.Identity{
			FullName:         "Alex Doe",
			Email:            "alex@example.test",
			ResidenceCountry: "Remote",
			Links:            domain.IdentityLinks{GitHub: "https://github.com/alex-example"},
		},
		Experiences: []domain.Experience{
			{
				ID:        "exp-1",
				RoleTitle: "Senior Backend Engineer",
				Company:   "Beta Corp",
				StartDate: "2024-01",
				EndDate:   "Present",
			},
		},
	}
	p := plan.SelectionPlan{
		TargetRoleTitle: "Staff Go Engineer",
		FocusLine:       "Distributed services with Go (Golang)",
		SummaryLines:    []string{"Built reliable backend APIs."},
		SkillGroups:     []plan.SkillGroup{{Category: "Languages", Items: []string{"Go (Golang)"}}},
		Experiences: []plan.ExperiencePlan{
			{
				ExperienceID: "exp-1",
				Bullets: []plan.BulletSelection{
					{BulletID: "b1", Text: "Cut p99 latency by 42%."},
				},
			},
		},
	}

	htmlOut, err := render.RenderResumeHTML(kb, p, config.Default().Resume, now, 1.0)
	if err != nil {
		t.Fatalf("RenderResumeHTML: %v", err)
	}
	if strings.Contains(htmlOut, "Present") {
		t.Fatalf("resume must never contain Present: %s", htmlOut)
	}
	if !strings.Contains(htmlOut, "Jan 2024 \u2013 Dec 2026") {
		t.Fatalf("expected bounded en-dash range ending Dec 2026: %s", htmlOut)
	}
	if !strings.Contains(htmlOut, `data-kb-ref="bullet:exp-1:b1"`) {
		t.Fatal("missing data-kb-ref provenance attribute")
	}
	if strings.Contains(htmlOut, "<table") {
		t.Fatal("resume must not contain layout tables")
	}
}

func TestRenderCoverLetterOmitsEmptyFallbackSections(t *testing.T) {
	p := plan.SelectionPlan{
		TargetRoleTitle: "Frontend Engineer",
		CoverLetter: &plan.CoverLetterPlan{
			Opening: "I am applying for the Frontend Engineer role at Acme.",
			Closing: "Thank you for considering my application.",
		},
	}
	gotHTML, gotText, err := render.RenderCoverLetterHTML(domain.CompiledKB{}, domain.NormalizedJob{Company: "Acme"}, p, time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatalf("RenderCoverLetterHTML: %v", err)
	}
	if strings.Contains(gotHTML, "<p></p>") || strings.Contains(gotHTML, "<p data-kb-ref=") {
		t.Fatalf("empty evidence paragraph should not be rendered: %s", gotHTML)
	}
	if strings.Contains(gotText, "\n\n\n") {
		t.Fatalf("empty evidence paragraphs should not leave blank blocks: %q", gotText)
	}
}

func TestRenderResumeOmitsEmptySummaryAndDuplicateFocusLine(t *testing.T) {
	got, err := render.RenderResumeHTML(domain.CompiledKB{}, plan.SelectionPlan{
		TargetRoleTitle: "Software Engineer",
		FocusLine:       "Software Engineer",
	}, config.Default().Resume, time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), 1)
	if err != nil {
		t.Fatalf("RenderResumeHTML: %v", err)
	}
	if strings.Contains(got, "id=\x22summary\x22") || strings.Contains(got, "class=\x22focus-line\x22") {
		t.Fatalf("empty summary and duplicate focus line should be omitted: %s", got)
	}
}
