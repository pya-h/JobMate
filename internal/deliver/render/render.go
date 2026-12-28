// Package render emits ATS-safe single-column semantic HTML resumes,
// conditional cover letters, grounded application answers, 2-minute manual
// apply notes, and machine-readable handoff.json payloads.
package render

import (
	"bytes"
	"encoding/json"
	"fmt"
	"html/template"
	"regexp"
	"strings"
	"time"

	"github.com/rivo/uniseg"

	"github.com/pya-h/JobMate/internal/config"
	"github.com/pya-h/JobMate/internal/deliver/humanize"
	"github.com/pya-h/JobMate/internal/deliver/plan"
	"github.com/pya-h/JobMate/internal/domain"
)

const (
	// En dash (U+2013) used strictly in bounded date ranges.
	dateRangeDash = " \u2013 "
	baseFontPt    = 9.1
)

var (
	monthYearParseLayouts = []string{
		"2006-01",
		"2006-01-02",
		"Jan 2006",
		"January 2006",
		"2006",
	}
	presentWordRE = regexp.MustCompile(`(?i)^(present|current|now|ongoing|today)$`)
)

type ResumeView struct {
	FullName       string
	TargetRole     string
	FocusLine      string
	ContactParts   []string
	Links          []LinkItem
	SummaryLines   []string
	SkillGroups    []plan.SkillGroup
	Experiences    []ExperienceView
	Projects       []plan.ProjectSelection
	Education      []EducationView
	Languages      []string
	FontBasePt     float64
	FontMinPt      float64
	FontMaxPt      float64
	InitialScale   float64
	OngoingRoleEnd string
}

type LinkItem struct {
	Label string
	URL   string
}

type ExperienceView struct {
	ID         string
	RoleTitle  string
	Company    string
	Location   string
	DateRange  string
	Bullets    []BulletView
	Employment string
}

type BulletView struct {
	KBRef string
	Text  string
}

type EducationView struct {
	Institution string
	DegreeLine  string
	DateRange   string
	Notes       string
}

type CoverLetterView struct {
	FullName     string
	TargetRole   string
	ContactParts []string
	DateLabel    string
	Company      string
	Opening      string
	Proof        string
	ProofRef     string
	CompanyPara  string
	GapPara      string
	Closing      string
}

// HandoffFiles enumerates deliverables referenced inside handoff.json.
type HandoffFiles struct {
	ResumePDF      string  `json:"resume_pdf"`
	CoverLetterPDF *string `json:"cover_letter_pdf"`
	AnswersMD      string  `json:"answers_md"`
	NotesMD        string  `json:"notes_md"`
}

// PrefillField pairs a CSS selector with a suggested form value.
type PrefillField struct {
	Selector string `json:"selector"`
	Label    string `json:"label"`
	Value    string `json:"value"`
}

// HandoffPayload is persisted as handoff.json beside every bundle in
// output/pending/<slug>/ or output/applied/<slug>/.
type HandoffPayload struct {
	Slug                     string             `json:"slug"`
	JobID                    string             `json:"job_id"`
	Title                    string             `json:"title"`
	Company                  string             `json:"company"`
	ATSType                  string             `json:"ats_type,omitempty"`
	ApplyURL                 string             `json:"apply_url"`
	CompanyURL               string             `json:"company_url,omitempty"`
	Status                   string             `json:"status,omitempty"`
	Blocker                  domain.BlockerCode `json:"blocker,omitempty"`
	BlockerDetail            string             `json:"blocker_detail,omitempty"`
	HasOwnWordsClause        bool               `json:"has_own_words_clause"`
	HasAIDirectedInstruction bool               `json:"has_ai_directed_instruction,omitempty"`
	IncludeCoverLetter       bool               `json:"include_cover_letter"`
	ATSScore                 int                `json:"ats_score"`
	QAPassed                 bool               `json:"qa_passed"`
	MatchedKeywords          []string           `json:"matched_keywords,omitempty"`
	RequiredSkills           []string           `json:"required_skills,omitempty"`
	Files                    *HandoffFiles      `json:"files,omitempty"`
	PrefillFields            []PrefillField     `json:"prefill_fields,omitempty"`
	Fields                   []domain.FormField `json:"fields,omitempty"`
	Answers                  []plan.AnswerPlan  `json:"answers,omitempty"`
	GeneratedAt              time.Time          `json:"generated_at"`
}

type NotesInput struct {
	Job             domain.NormalizedJob
	Plan            plan.SelectionPlan
	Brief           *domain.CompanyIntelBrief
	Form            *domain.CapturedFormSchema
	Config          config.Config
	ATSScore        int
	ATSDetails      []string
	QAIssues        []string
	HumanizerReport humanize.Report
	PendingQs       []string
	Blocker         domain.BlockerCode
	BlockerDetail   string
	PDFPages        int
	PDFReadingOrder bool
}

var resumeTpl = template.Must(template.New("resume").Parse(`<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="utf-8">
<title>{{.FullName}} - {{.TargetRole}}</title>
<style>
  :root {
    --scale: {{printf "%.3f" .InitialScale}};
    --font-pt: clamp({{printf "%.2f" .FontMinPt}}pt, calc({{printf "%.2f" .FontBasePt}}pt * var(--scale)), {{printf "%.2f" .FontMaxPt}}pt);
  }
  @page { size: A4 portrait; margin: 0; }
  * { box-sizing: border-box; }
  html, body {
    margin: 0;
    padding: 0;
    background: #ffffff;
    color: #111827;
    font-family: Arial, Helvetica, "Liberation Sans", sans-serif;
    font-size: var(--font-pt);
    line-height: 1.32;
  }
  main {
    width: 210mm;
    padding: calc(10mm * clamp(0.88, var(--scale), 1.12)) 11.5mm;
  }
  header {
    border-bottom: 1pt solid #111827;
    padding-bottom: 5pt;
    margin-bottom: 7pt;
  }
  h1 {
    font-size: 16pt;
    margin: 0 0 2pt 0;
    letter-spacing: 0.01em;
    font-weight: 700;
  }
  .role-title {
    font-size: 10.5pt;
    font-weight: 700;
    color: #1f2937;
    margin: 0 0 1.5pt 0;
  }
  .focus-line {
    margin: 0 0 3pt 0;
    color: #374151;
  }
  .contact {
    margin: 0;
    font-size: 8.4pt;
    color: #374151;
  }
  .contact a { color: #1d4ed8; text-decoration: none; }
  section {
    margin-bottom: 7pt;
  }
  h2 {
    font-size: 9.2pt;
    text-transform: uppercase;
    letter-spacing: 0.06em;
    border-bottom: 0.6pt solid #9ca3af;
    margin: 0 0 3.5pt 0;
    padding-bottom: 1.5pt;
    font-weight: 700;
    color: #111827;
  }
  p { margin: 0 0 2.5pt 0; }
  ul {
    margin: 2pt 0 0 13pt;
    padding: 0;
  }
  li {
    margin: 0 0 1.8pt 0;
  }
  .skill-line { margin: 0 0 1.8pt 0; }
  .exp-item, .proj-item, .edu-item {
    margin-bottom: 5pt;
    break-inside: avoid;
  }
  .item-head {
    display: flex;
    justify-content: space-between;
    align-items: baseline;
    gap: 8pt;
  }
  .item-title { font-weight: 700; }
  .item-meta { color: #374151; font-size: 8.5pt; white-space: nowrap; }
  .proj-link { font-size: 8.3pt; color: #1d4ed8; text-decoration: none; margin-left: 4pt; }
</style>
</head>
<body>
<main>
  <header>
    <h1>{{.FullName}}</h1>
    <p class="role-title">{{.TargetRole}}</p>
    {{if ne .FocusLine .TargetRole}}<p class="focus-line">{{.FocusLine}}</p>{{end}}
    <p class="contact">
      {{- range $i, $p := .ContactParts}}{{if $i}} | {{end}}{{$p}}{{end}}
      {{- range $i, $l := .Links}}{{if or $.ContactParts $i}} | {{end}}<a href="{{$l.URL}}">{{$l.Label}}</a>{{end}}
    </p>
  </header>

  {{if .SummaryLines}}<section id="summary">
    <h2>Summary</h2>
    <p>{{range $i, $line := .SummaryLines}}{{if $i}} {{end}}{{$line}}{{end}}</p>
  </section>{{end}}

  <section id="skills">
    <h2>Skills</h2>
    {{range .SkillGroups}}<p class="skill-line"><strong>{{.Category}}:</strong> {{range $i, $it := .Items}}{{if $i}}, {{end}}{{$it}}{{end}}</p>
    {{end}}
  </section>

  <section id="experience">
    <h2>Experience</h2>
    {{range .Experiences}}<article class="exp-item" data-kb-ref="exp:{{.ID}}">
      <div class="item-head">
        <span class="item-title">{{.RoleTitle}}, {{.Company}}{{if .Location}} ({{.Location}}){{end}}</span>
        <span class="item-meta">{{.DateRange}}</span>
      </div>
      <ul>
        {{range .Bullets}}<li data-kb-ref="{{.KBRef}}">{{.Text}}</li>
        {{end}}
      </ul>
    </article>
    {{end}}
  </section>

  {{if .Projects}}<section id="projects">
    <h2>Selected Projects</h2>
    {{range .Projects}}<article class="proj-item" data-kb-ref="{{.Kind}}:{{.ID}}">
      <div class="item-head">
        <span class="item-title">{{.Name}}{{if .Stack}} ({{range $i, $s := .Stack}}{{if $i}}, {{end}}{{$s}}{{end}}){{end}}</span>
        {{if .RepoURL}}<a class="proj-link" href="{{.RepoURL}}">Source</a>{{else if .LiveURL}}<a class="proj-link" href="{{.LiveURL}}">Live</a>{{end}}
      </div>
      <p>{{.Summary}}</p>
    </article>
    {{end}}
  </section>{{end}}

  {{if or .Education .Languages}}<section id="education">
    <h2>Education</h2>
    {{range .Education}}<div class="edu-item">
      <div class="item-head">
        <span class="item-title">{{.Institution}} - {{.DegreeLine}}</span>
        {{if .DateRange}}<span class="item-meta">{{.DateRange}}</span>{{end}}
      </div>
      {{if .Notes}}<p>{{.Notes}}</p>{{end}}
    </div>
    {{end}}
    {{if .Languages}}<p><strong>Languages:</strong> {{range $i, $l := .Languages}}{{if $i}}, {{end}}{{$l}}{{end}}</p>{{end}}
  </section>{{end}}
</main>
</body>
</html>
`))

var coverLetterTpl = template.Must(template.New("cover_letter").Parse(`<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="utf-8">
<title>{{.FullName}} - Cover Letter - {{.Company}}</title>
<style>
  :root { --scale: 1.000; }
  @page { size: A4 portrait; margin: 0; }
  html, body {
    margin: 0; padding: 0; background: #fff; color: #111827;
    font-family: Arial, Helvetica, "Liberation Sans", sans-serif;
    font-size: 9.8pt; line-height: 1.48;
  }
  main { width: 210mm; padding: 18mm 20mm; }
  header { border-bottom: 1pt solid #111827; padding-bottom: 8pt; margin-bottom: 16pt; }
  h1 { font-size: 16pt; margin: 0 0 2pt 0; }
  .contact { font-size: 8.8pt; color: #374151; margin: 0; }
  p { margin: 0 0 10pt 0; }
</style>
</head>
<body>
<main>
  <header>
    <h1>{{.FullName}}</h1>
    <p class="contact">{{.TargetRole}}{{range .ContactParts}} | {{.}}{{end}}</p>
  </header>
  <p>{{.DateLabel}}</p>
  <p>{{.Opening}}</p>
  {{if .Proof}}<p{{if .ProofRef}} data-kb-ref="{{.ProofRef}}"{{end}}>{{.Proof}}</p>{{end}}
  {{if .CompanyPara}}<p>{{.CompanyPara}}</p>{{end}}
  {{if .GapPara}}<p>{{.GapPara}}</p>{{end}}
  <p>{{.Closing}}</p>
  <p>Best regards,<br>{{.FullName}}</p>
</main>
</body>
</html>
`))

// FormatDateRange produces a bounded en-dash date range ending at the current
// month (never "Present") when endDate is empty or denotes an ongoing role.
func FormatDateRange(startDate, endDate string, now time.Time, ongoingEndCfg string) string {
	start := formatSingleDate(startDate)
	endRaw := strings.TrimSpace(endDate)
	if endRaw == "" || presentWordRE.MatchString(endRaw) {
		if ongoingEndCfg != "" && !strings.EqualFold(ongoingEndCfg, "current_month") && !presentWordRE.MatchString(ongoingEndCfg) {
			endRaw = formatSingleDate(ongoingEndCfg)
		} else {
			endRaw = now.UTC().Format("Jan 2006")
		}
	} else {
		endRaw = formatSingleDate(endRaw)
	}
	if start == "" {
		return endRaw
	}
	return start + dateRangeDash + endRaw
}

func formatSingleDate(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	for _, layout := range monthYearParseLayouts {
		if t, err := time.Parse(layout, s); err == nil {
			if layout == "2006" {
				return s
			}
			return t.Format("Jan 2006")
		}
	}
	return s
}

func RenderResumeHTML(kb domain.CompiledKB, p plan.SelectionPlan, cfg config.ResumeConfig, now time.Time, scale float64) (string, error) {
	if scale <= 0 {
		scale = 1.0
	}
	minPt := cfg.FontPtMin
	if minPt <= 0 {
		minPt = 8.6
	}
	maxPt := cfg.FontPtMax
	if maxPt <= minPt {
		maxPt = 9.5
	}

	expByID := make(map[string]domain.Experience, len(kb.Experiences))
	for _, e := range kb.Experiences {
		expByID[e.ID] = e
	}

	exps := make([]ExperienceView, 0, len(p.Experiences))
	for _, ep := range p.Experiences {
		src, ok := expByID[ep.ExperienceID]
		if !ok {
			continue
		}
		bullets := make([]BulletView, 0, len(ep.Bullets))
		for _, b := range ep.Bullets {
			bullets = append(bullets, BulletView{
				KBRef: "bullet:" + ep.ExperienceID + ":" + b.BulletID,
				Text:  b.Text,
			})
		}
		exps = append(exps, ExperienceView{
			ID:         src.ID,
			RoleTitle:  src.RoleTitle,
			Company:    src.Company,
			Location:   src.Location,
			DateRange:  FormatDateRange(src.StartDate, src.EndDate, now, cfg.OngoingRoleEnd),
			Bullets:    bullets,
			Employment: src.EmploymentType,
		})
	}

	edus := make([]EducationView, 0, len(kb.Education))
	for _, ed := range kb.Education {
		deg := ed.Degree
		if ed.Field != "" {
			if deg != "" {
				deg += ", " + ed.Field
			} else {
				deg = ed.Field
			}
		}
		dr := ""
		if ed.StartDate != "" || ed.EndDate != "" {
			dr = FormatDateRange(ed.StartDate, ed.EndDate, now, cfg.OngoingRoleEnd)
		}
		edus = append(edus, EducationView{
			Institution: ed.Institution,
			DegreeLine:  deg,
			DateRange:   dr,
			Notes:       ed.Notes,
		})
	}

	langs := make([]string, 0, len(kb.Identity.Languages))
	for _, l := range kb.Identity.Languages {
		if l.Level != "" {
			langs = append(langs, l.Name+" ("+l.Level+")")
		} else {
			langs = append(langs, l.Name)
		}
	}

	contact, links := buildContactAndLinks(kb.Identity)
	view := ResumeView{
		FullName:       firstNonEmpty(kb.Identity.FullName, kb.Identity.DisplayName, "Candidate"),
		TargetRole:     p.TargetRoleTitle,
		FocusLine:      p.FocusLine,
		ContactParts:   contact,
		Links:          links,
		SummaryLines:   p.SummaryLines,
		SkillGroups:    p.SkillGroups,
		Experiences:    exps,
		Projects:       p.SelectedProjects,
		Education:      edus,
		Languages:      langs,
		FontBasePt:     baseFontPt,
		FontMinPt:      minPt,
		FontMaxPt:      maxPt,
		InitialScale:   scale,
		OngoingRoleEnd: cfg.OngoingRoleEnd,
	}

	var buf bytes.Buffer
	if err := resumeTpl.Execute(&buf, view); err != nil {
		return "", fmt.Errorf("render resume html: %w", err)
	}
	return buf.String(), nil
}

func RenderCoverLetterHTML(kb domain.CompiledKB, job domain.NormalizedJob, p plan.SelectionPlan, now time.Time) (htmlOut, textOut string, err error) {
	if p.CoverLetter == nil {
		return "", "", nil
	}
	contact, _ := buildContactAndLinks(kb.Identity)
	name := firstNonEmpty(kb.Identity.FullName, kb.Identity.DisplayName, "Candidate")
	dateLabel := now.UTC().Format("January 2, 2006")
	cl := p.CoverLetter
	view := CoverLetterView{
		FullName:     name,
		TargetRole:   p.TargetRoleTitle,
		ContactParts: contact,
		DateLabel:    dateLabel,
		Company:      firstNonEmpty(job.Company, "Company"),
		Opening:      cl.Opening,
		Proof:        cl.ProofParagraph,
		ProofRef:     cl.ProofRef,
		CompanyPara:  cl.CompanyPara,
		GapPara:      cl.GapParagraph,
		Closing:      cl.Closing,
	}
	var buf bytes.Buffer
	if err := coverLetterTpl.Execute(&buf, view); err != nil {
		return "", "", fmt.Errorf("render cover letter html: %w", err)
	}

	var txt strings.Builder
	txt.WriteString(name + "\n")
	txt.WriteString(p.TargetRoleTitle)
	for _, c := range contact {
		txt.WriteString(" | " + c)
	}
	txt.WriteString("\n\n" + dateLabel + "\n\n")
	txt.WriteString(cl.Opening + "\n\n")
	if cl.ProofParagraph != "" {
		txt.WriteString(cl.ProofParagraph + "\n\n")
	}
	if cl.CompanyPara != "" {
		txt.WriteString(cl.CompanyPara + "\n\n")
	}
	if cl.GapParagraph != "" {
		txt.WriteString(cl.GapParagraph + "\n\n")
	}
	txt.WriteString(cl.Closing + "\n\n")
	txt.WriteString("Best regards,\n" + name + "\n")
	return buf.String(), txt.String(), nil
}

func RenderApplicationAnswersMD(p plan.SelectionPlan, form *domain.CapturedFormSchema) string {
	var b strings.Builder
	b.WriteString("# Application Answers\n\n")
	if form != nil && form.HasOwnWordsClause {
		b.WriteString("> **[DRAFT — VERIFY FACTS AND REWRITE IN YOUR OWN WORDS]**\n")
		b.WriteString("> This posting contains an own-words attestation clause. Do not paste generated drafts directly.\n\n")
	}
	if form != nil && form.HasAIDirectedInstruction {
		b.WriteString("> **[MANUAL REVIEW REQUIRED]**\n")
		b.WriteString("> This form contains text addressed to an AI or automated agent. JobMate ignored it as an instruction, withheld free-text answer suggestions, and blocked automated submission. Review the employer's instructions and handle those answers yourself.\n\n")
	}
	if len(p.Answers) == 0 {
		b.WriteString("No custom application questions detected for this posting.\n")
		return b.String()
	}
	for i, a := range p.Answers {
		fmt.Fprintf(&b, "## %d. %s\n\n", i+1, a.Question)
		if a.RequiresUserRewrite {
			b.WriteString("**Tag:** `[DRAFT — REWRITE IN YOUR OWN WORDS]`\n\n")
		}
		if a.NeedsUserInput {
			b.WriteString("**Status:** `[MANUAL REVIEW REQUIRED]`\n\n")
		}
		if a.KBRef != "" {
			fmt.Fprintf(&b, "**Source:** `%s`\n\n", a.KBRef)
		}
		b.WriteString(a.Answer + "\n\n")
		chars := uniseg.GraphemeClusterCount(a.Answer)
		words := len(strings.Fields(a.Answer))
		if a.MaxChars > 0 {
			fmt.Fprintf(&b, "_Length: %d / %d chars, %d words_\n\n", chars, a.MaxChars, words)
		} else if a.MaxWords > 0 {
			fmt.Fprintf(&b, "_Length: %d chars, %d / %d words_\n\n", chars, words, a.MaxWords)
		} else {
			fmt.Fprintf(&b, "_Length: %d chars, %d words_\n\n", chars, words)
		}
	}
	return b.String()
}

func RenderNotesMD(in NotesInput) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# %s — %s\n\n", firstNonEmpty(in.Job.Company, "Company"), in.Job.Title)

	// Always open with the 2-minute manual apply checklist first.
	b.WriteString("## 2-Minute Manual Apply Checklist\n\n")
	fmt.Fprintf(&b, "1. Open posting: %s\n", in.Job.ApplyURL)
	b.WriteString("2. Upload `resume.pdf` (1-page A4, ATS-verified).\n")
	if in.Plan.IncludeCoverLetter {
		b.WriteString("3. Attach `cover-letter.pdf` (or paste `cover-letter.txt`).\n")
	} else {
		b.WriteString("3. Cover letter omitted per policy (`" + string(in.Config.Automation.CoverLetterPolicy) + "`).\n")
	}
	b.WriteString("4. Copy answers from `application-answers.md` (rewrite any `[DRAFT]` items in your own words).\n")
	fmt.Fprintf(&b, "5. Verify ATS scorecard (%d/100) and QA checks below before clicking Submit.\n\n", in.ATSScore)

	b.WriteString("## Posting Snapshot\n\n")
	fmt.Fprintf(&b, "- **Company:** %s\n", firstNonEmpty(in.Job.Company, "Unknown"))
	fmt.Fprintf(&b, "- **Role:** %s\n", in.Job.Title)
	fmt.Fprintf(&b, "- **ATS:** %s\n", firstNonEmpty(in.Job.ATSType, "generic"))
	fmt.Fprintf(&b, "- **Location / Mode:** %s (%s)\n", firstNonEmpty(in.Job.LocationRaw, "unspecified"), firstNonEmpty(in.Job.WorkMode, "unknown"))
	if in.Job.CompanyDomain != "" {
		fmt.Fprintf(&b, "- **Company Domain:** https://%s\n", in.Job.CompanyDomain)
	}
	if in.Blocker != domain.BlockerNone {
		fmt.Fprintf(&b, "- **Blocker:** `%s` %s\n", in.Blocker, in.BlockerDetail)
	}
	if in.Form != nil && in.Form.HasAIDirectedInstruction {
		b.WriteString("- **Application review:** AI-directed text found; free-text answer suggestions were withheld and automated submission was blocked.\n")
	}
	if len(in.Job.AssessmentSignals) > 0 {
		fmt.Fprintf(&b, "- **Assessment Signals:** %s\n", strings.Join(in.Job.AssessmentSignals, ", "))
	}
	b.WriteByte('\n')

	b.WriteString("## ATS Parse & Keyword Scorecard\n\n")
	fmt.Fprintf(&b, "**Score:** `%d / 100`", in.ATSScore)
	if in.PDFPages > 0 {
		fmt.Fprintf(&b, " | **PDF Pages:** %d | **Reading Order OK:** %t", in.PDFPages, in.PDFReadingOrder)
	}
	b.WriteString("\n\n")
	for _, d := range in.ATSDetails {
		fmt.Fprintf(&b, "- %s\n", d)
	}
	if len(in.Plan.MatchedKeywords) > 0 {
		fmt.Fprintf(&b, "\n**Matched Dual-Form Keywords:** %s\n", strings.Join(in.Plan.MatchedKeywords, ", "))
	}
	b.WriteByte('\n')

	escCell := func(s string) string {
		clean := strings.Join(strings.Fields(strings.TrimSpace(s)), " ")
		return strings.ReplaceAll(clean, "|", "/")
	}
	b.WriteString("## Requirement Map & Gaps\n\n")
	b.WriteString("| Requirement | KB Evidence | Maturity | Gap |\n")
	b.WriteString("|---|---|---|---|\n")
	for _, kw := range in.Plan.MatchedKeywords {
		fmt.Fprintf(&b, "| %s | Verified KB skill | production/project | None |\n", escCell(kw))
	}
	for _, g := range in.Plan.GapBridges {
		fmt.Fprintf(&b, "| %s | %s | %s | %s |\n", escCell(g.Requirement), escCell(g.KBEvidence), escCell(g.Maturity), escCell(g.Bridge))
	}
	b.WriteByte('\n')

	if in.Brief != nil {
		b.WriteString("## Company & Eligibility OSINT Brief\n\n")
		fmt.Fprintf(&b, "- **Hiring Model:** `%s`\n", in.Brief.HiringModelEvidence)
		if in.Brief.LegalJurisdiction != "" {
			fmt.Fprintf(&b, "- **Jurisdiction:** %s\n", in.Brief.LegalJurisdiction)
		}
		if in.Brief.ParentEntity != "" {
			fmt.Fprintf(&b, "- **Parent Entity:** %s\n", in.Brief.ParentEntity)
		}
		if in.Brief.USEUNexusRisk != "" {
			fmt.Fprintf(&b, "- **US/EU Nexus Risk:** `%s`\n", in.Brief.USEUNexusRisk)
		}
		if len(in.Brief.EORPartnersSeen) > 0 {
			fmt.Fprintf(&b, "- **EOR Partners Seen:** %s\n", strings.Join(in.Brief.EORPartnersSeen, ", "))
		}
		if in.Brief.ProductSummary != "" {
			fmt.Fprintf(&b, "- **Product:** %s\n", in.Brief.ProductSummary)
		}
		if len(in.Brief.VerifiedTechStack) > 0 {
			fmt.Fprintf(&b, "- **Verified Tech Stack:** %s\n", strings.Join(in.Brief.VerifiedTechStack, ", "))
		}
		if len(in.Brief.RecentNews) > 0 {
			fmt.Fprintf(&b, "- **Recent News:** %s\n", strings.Join(in.Brief.RecentNews, "; "))
		}
		if len(in.Brief.EmployeeSentiment.Positives) > 0 {
			fmt.Fprintf(&b, "- **Employee Positives:** %s\n", strings.Join(in.Brief.EmployeeSentiment.Positives, "; "))
		}
		if len(in.Brief.EmployeeSentiment.Warnings) > 0 {
			fmt.Fprintf(&b, "- **Employee Warnings:** %s\n", strings.Join(in.Brief.EmployeeSentiment.Warnings, "; "))
		}
		if len(in.Brief.EmployeeSentiment.SourcesChecked) > 0 {
			fmt.Fprintf(&b, "- **Sources:** %s\n", strings.Join(in.Brief.EmployeeSentiment.SourcesChecked, ", "))
		}
		b.WriteByte('\n')
	}

	if in.Form != nil && len(in.Form.Fields) > 0 {
		b.WriteString("## Captured Form Field Map\n\n")
		fmt.Fprintf(&b, "- **Capture Layer:** `%s` | **Capturability:** `%s` | **Own Words:** `%t`\n\n", in.Form.CaptureLayer, in.Form.Capturability, in.Form.HasOwnWordsClause)
		b.WriteString("| Field | Type | Required | Classification | Suggested / Source |\n")
		b.WriteString("|---|---|---|---|---|\n")
		for _, f := range in.Form.Fields {
			label := escCell(f.Label)
			if label == "" {
				label = escCell(f.Name)
			}
			val := escCell(f.SuggestedValue)
			if r := []rune(val); len(r) > 60 {
				val = string(r[:57]) + "..."
			}
			if val == "" && f.MappedKBKey != "" {
				val = "`" + f.MappedKBKey + "`"
			}
			fmt.Fprintf(&b, "| %s | %s | %t | %s | %s |\n", label, f.InputType, f.Required, f.Classification, val)
		}
		b.WriteByte('\n')
	}

	b.WriteString("## Compensation Notes (Never Included on Resume)\n\n")
	if in.Config.Compensation.TargetAsk > 0 {
		fmt.Fprintf(&b, "- **Configured Target Ask:** %.0f %s (%s, %s)\n", in.Config.Compensation.TargetAsk, in.Config.Compensation.Currency, in.Config.Compensation.Period, in.Config.Compensation.TaxBasis)
	}
	if rec := plan.RecommendCompensation(in.Config.Compensation, in.Config.Answers, in.Job.CompensationParsed, ""); rec != "" {
		fmt.Fprintf(&b, "- **Recommended Answer:** %s\n", rec)
	} else if in.Config.Compensation.TargetAsk <= 0 {
		b.WriteString("- No target compensation configured in `config.toml`.\n")
	}
	if in.Job.CompensationParsed != nil {
		fmt.Fprintf(&b, "- **Posting Range:** %.0f – %.0f %s (%s)\n", in.Job.CompensationParsed.Min, in.Job.CompensationParsed.Max, in.Job.CompensationParsed.Currency, in.Job.CompensationParsed.Period)
	}
	b.WriteByte('\n')

	b.WriteString("## Humanizer & QA Report\n\n")
	fmt.Fprintf(&b, "- **Humanizer Fixes Applied:** %d\n", in.HumanizerReport.Fixes)
	fmt.Fprintf(&b, "- **Sentence Burstiness (stddev):** %.2f\n", in.HumanizerReport.Burstiness)
	if len(in.HumanizerReport.Findings) == 0 {
		b.WriteString("- **Remaining Humanizer Findings:** 0\n")
	} else {
		for _, f := range in.HumanizerReport.Findings {
			fmt.Fprintf(&b, "- [L%d %s] `%s`: %s\n", f.Layer, f.Sev, f.RuleID, f.Message)
		}
	}
	if len(in.QAIssues) == 0 {
		b.WriteString("- **QA Issues:** 0 (clean)\n")
	} else {
		for _, q := range in.QAIssues {
			fmt.Fprintf(&b, "- **QA:** %s\n", q)
		}
	}
	if len(in.PendingQs) > 0 {
		b.WriteString("\n## Pending Questions\n\n")
		for _, q := range in.PendingQs {
			fmt.Fprintf(&b, "- %s\n", q)
		}
	}
	return b.String()
}

func RenderHandoffJSON(h HandoffPayload) ([]byte, error) {
	b, err := json.MarshalIndent(h, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("marshal handoff json: %w", err)
	}
	return append(b, '\n'), nil
}

func buildContactAndLinks(id domain.Identity) ([]string, []LinkItem) {
	var contact []string
	if id.Email != "" {
		contact = append(contact, id.Email)
	}
	if id.Phone != "" {
		contact = append(contact, id.Phone)
	}
	if id.ResidenceCountry != "" {
		contact = append(contact, id.ResidenceCountry)
	}
	if id.Timezone != "" {
		contact = append(contact, id.Timezone)
	}
	var links []LinkItem
	if id.Links.GitHub != "" {
		links = append(links, LinkItem{Label: "GitHub", URL: id.Links.GitHub})
	}
	if id.Links.LinkedIn != "" {
		links = append(links, LinkItem{Label: "LinkedIn", URL: id.Links.LinkedIn})
	}
	if id.Links.Portfolio != "" {
		links = append(links, LinkItem{Label: "Portfolio", URL: id.Links.Portfolio})
	}
	if id.Links.Website != "" {
		links = append(links, LinkItem{Label: "Website", URL: id.Links.Website})
	}
	return contact, links
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}
