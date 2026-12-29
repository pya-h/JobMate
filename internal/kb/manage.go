package kb

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/pya-h/JobMate/internal/domain"
	"github.com/pya-h/JobMate/internal/workspace"
)

type LintReport struct {
	Score    int      `json:"score"`
	Errors   []string `json:"errors,omitempty"`
	Warnings []string `json:"warnings,omitempty"`
	Counts   struct {
		Skills         int `json:"skills"`
		Experiences    int `json:"experiences"`
		Projects       int `json:"projects"`
		ProudProjects  int `json:"proud_projects"`
		SolvedProblems int `json:"solved_problems"`
		NeverClaims    int `json:"never_claims"`
		STARStories    int `json:"star_stories"`
	} `json:"counts"`
}

var starterTemplates = map[string]string{
	ProfileFile: `## Identity
Full Name: Your Name
Email: you@example.com
Residence Country: 
Citizenship: 
Timezone: UTC+00:00
Work Authorization: 
Relocation: Open to remote
Notice Period: 2 weeks
Languages: English (Fluent)

## Links
GitHub: 
LinkedIn: 
Portfolio: 
Website: 
`,
	"experience.md": `## Skills
- Go | production | 4 | 2026
- PostgreSQL | production | 3 | 2026

## Experience
### Senior Backend Engineer @ Example Corp (2023-01 - 2026-06)
- Example achievement with verified metric and concrete mechanism.
`,
	"projects.md": `## Projects
### Example Project
- Repo: https://github.com/example/project
- Stack: Go, PostgreSQL
- Describe what you built and the measurable outcome.
`,
	"proud-projects.md": `## Proud projects
`,
	"complex-problems.md": `## Complex problems
`,
	"rules.md": `## Never claim
- Example unverified claim | Not used in production

## Writing rules
- Voice: Direct, concrete, concise engineering prose.
`,
	"answer-bank.md": `## Answer bank
`,
	"learned-facts.md": `# Learned Facts
<!-- Strictly append-only. Unattended entries are tagged [UNCONFIRMED]. -->
`,
}

// InitTemplates writes missing starter Markdown files without overwriting user edits.
func InitTemplates(kbDir string) ([]string, error) {
	if err := os.MkdirAll(kbDir, 0o700); err != nil {
		return nil, fmt.Errorf("create kb dir: %w", err)
	}
	created := make([]string, 0)
	for name, body := range starterTemplates {
		dst, err := workspace.Confine(kbDir, name)
		if err != nil {
			return nil, fmt.Errorf("confine starter %s: %w", name, err)
		}
		if _, err := os.Stat(dst); err == nil {
			continue
		} else if !os.IsNotExist(err) {
			return nil, fmt.Errorf("stat %s: %w", name, err)
		}
		if err := os.WriteFile(dst, []byte(body), 0o600); err != nil {
			return nil, fmt.Errorf("write starter %s: %w", name, err)
		}
		created = append(created, name)
	}
	return created, nil
}

func Lint(c domain.CompiledKB) LintReport {
	var r LintReport
	r.Counts.Skills = len(c.Skills)
	r.Counts.Experiences = len(c.Experiences)
	r.Counts.Projects = len(c.Projects)
	r.Counts.ProudProjects = len(c.ProudProjects)
	r.Counts.SolvedProblems = len(c.SolvedProblems)
	r.Counts.NeverClaims = len(c.NeverClaims)
	r.Counts.STARStories = len(c.STARStories)

	score := 100
	fullName := strings.TrimSpace(c.Identity.FullName)
	if fullName == "" {
		r.Errors = append(r.Errors, "missing identity.full_name")
		score -= 20
	} else if IsStarterIdentityValue("full_name", fullName) {
		r.Errors = append(r.Errors, "identity.full_name still uses starter placeholder value")
		score -= 20
	}
	email := strings.TrimSpace(c.Identity.Email)
	if email == "" {
		r.Errors = append(r.Errors, "missing identity.email")
		score -= 20
	} else if IsStarterIdentityValue("email", email) {
		r.Errors = append(r.Errors, "identity.email still uses starter placeholder value")
		score -= 20
	}
	if strings.TrimSpace(c.Identity.ResidenceCountry) == "" {
		r.Warnings = append(r.Warnings, "missing identity.residence_country (recommended for eligibility filtering)")
		score -= 10
	}
	if len(c.Skills) == 0 {
		r.Warnings = append(r.Warnings, "no skills listed under ## Skills")
		score -= 15
	}
	if len(c.Experiences) == 0 {
		r.Warnings = append(r.Warnings, "no experiences listed under ## Experience")
		score -= 15
	}
	if len(c.NeverClaims) == 0 {
		r.Warnings = append(r.Warnings, "no guardrails listed under ## Never claim")
		score -= 10
	}
	if len(c.ProudProjects) == 0 {
		r.Warnings = append(r.Warnings, "no proud projects yet (add or run portfolio miner)")
		score -= 5
	}
	if len(c.SolvedProblems) == 0 {
		r.Warnings = append(r.Warnings, "no complex problems yet (add or run commit miner)")
		score -= 5
	}
	if score < 0 {
		score = 0
	}
	r.Score = score
	return r
}

// AppendLearnedFact strictly appends to kb/learned-facts.md without overwriting history.
func AppendLearnedFact(kbDir, fact string, confirmed bool, at time.Time) error {
	clean := strings.TrimSpace(fact)
	if clean == "" {
		return domain.NewError(domain.ErrKindValidationFailed, "kb.AppendLearnedFact", "empty fact", domain.ErrValidationFailed)
	}
	path, err := workspace.Confine(kbDir, "learned-facts.md")
	if err != nil {
		return fmt.Errorf("confine learned-facts.md: %w", err)
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("open learned-facts.md: %w", err)
	}
	tag := ""
	if !confirmed {
		tag = "[UNCONFIRMED] "
	}
	// Flatten newlines so appended entries cannot inject Markdown headings into kb/.
	line := fmt.Sprintf("- [%s] %s%s\n", at.UTC().Format("2006-01-02"), tag, singleLine(clean))
	_, writeErr := f.WriteString(line)
	closeErr := f.Close()
	if writeErr != nil {
		return fmt.Errorf("append learned-facts.md: %w", writeErr)
	}
	if closeErr != nil {
		return fmt.Errorf("close learned-facts.md: %w", closeErr)
	}
	return nil
}

// Reset clears compiled state and staging; wiping kb/ requires wipeKB=true explicitly.
func Reset(ws workspace.Paths, wipeKB bool) error {
	compiledPath := filepath.Join(ws.StateDir, "compiled_kb.json")
	if err := os.Remove(compiledPath); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("remove compiled_kb.json: %w", err)
	}
	if err := os.RemoveAll(ws.StagingDir); err != nil {
		return fmt.Errorf("clear staging dir: %w", err)
	}
	if err := os.MkdirAll(ws.StagingDir, 0o700); err != nil {
		return fmt.Errorf("recreate staging dir: %w", err)
	}
	if wipeKB {
		if err := os.RemoveAll(ws.KBDir); err != nil {
			return fmt.Errorf("clear kb dir: %w", err)
		}
		if err := os.MkdirAll(ws.KBImportsDir, 0o700); err != nil {
			return fmt.Errorf("recreate kb/imports: %w", err)
		}
		if err := os.MkdirAll(ws.KBTplDir, 0o700); err != nil {
			return fmt.Errorf("recreate kb/templates: %w", err)
		}
	}
	return nil
}
