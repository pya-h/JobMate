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
