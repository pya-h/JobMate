// Package plan builds compact Bullet-AST selection plans (~250 tokens JSON)
// referencing verified CompiledKB entity IDs so resume and answer rendering
// never fabricates raw HTML from scratch.
package plan

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strings"

	"github.com/rivo/uniseg"

	"github.com/pya-h/JobMate/internal/ai/provider"
	"github.com/pya-h/JobMate/internal/ai/router"
	"github.com/pya-h/JobMate/internal/applog"
	"github.com/pya-h/JobMate/internal/compute"
	"github.com/pya-h/JobMate/internal/config"
	"github.com/pya-h/JobMate/internal/domain"
)

const (
	maxBulletsPerRole  = 6
	minBulletsPerRole  = 3
	maxResumeMetrics   = 6
	maxSelectedProject = 4
	maxSkillGroups     = 7
)

var (
	wordTokenRE  = regexp.MustCompile(`[a-zA-Z0-9][a-zA-Z0-9+#._-]*`)
	dualFormList = []struct {
		canonical string
		expanded  string
		tokens    []string
	}{
		{"go", "Go (Golang)", []string{"go", "golang"}},
		{"postgresql", "PostgreSQL (Postgres)", []string{"postgresql", "postgres"}},
		{"kubernetes", "Kubernetes (K8s)", []string{"kubernetes", "k8s"}},
		{"typescript", "TypeScript (TS)", []string{"typescript", "ts"}},
		{"javascript", "JavaScript (JS)", []string{"javascript", "js"}},
		{"amazon web services", "Amazon Web Services (AWS)", []string{"aws", "amazon web services"}},
		{"google cloud platform", "Google Cloud Platform (GCP)", []string{"gcp", "google cloud platform"}},
		{"ci/cd", "CI/CD (Continuous Integration)", []string{"ci/cd", "continuous integration"}},
	}
	metricNumRE = regexp.MustCompile(`\d+(?:[.,]\d+)?\s*(?:%|x|ms|s|k|m|b|\+)?`)
)

type SkillGroup struct {
	Category string   `json:"category"`
	Items    []string `json:"items"`
}

type BulletSelection struct {
	BulletID   string   `json:"bullet_id"`
	Text       string   `json:"text"`
	Score      float64  `json:"score"`
	HasMetric  bool     `json:"has_metric"`
	SkillTags  []string `json:"skill_tags,omitempty"`
	MetricRefs []string `json:"metric_refs,omitempty"`
}

type ExperiencePlan struct {
	ExperienceID string            `json:"experience_id"`
	Bullets      []BulletSelection `json:"bullets"`
}

type ProjectSelection struct {
	ID      string   `json:"id"`
	Kind    string   `json:"kind"` // "project" or "proud"
	Name    string   `json:"name"`
	RepoURL string   `json:"repo_url,omitempty"`
	LiveURL string   `json:"live_url,omitempty"`
	Stack   []string `json:"stack,omitempty"`
	Summary string   `json:"summary"`
	Score   float64  `json:"score"`
}

type GapBridge struct {
	Requirement string `json:"requirement"`
	Bridge      string `json:"bridge"`
	Maturity    string `json:"maturity"`
	KBEvidence  string `json:"kb_evidence,omitempty"`
}

type CoverLetterPlan struct {
	Opening        string `json:"opening"`
	ProofParagraph string `json:"proof_paragraph"`
	ProofRef       string `json:"proof_ref,omitempty"`
	CompanyPara    string `json:"company_paragraph"`
	GapParagraph   string `json:"gap_paragraph,omitempty"`
	Closing        string `json:"closing"`
}

type AnswerPlan struct {
	FieldID             string `json:"field_id"`
	Question            string `json:"question"`
	Answer              string `json:"answer"`
	KBRef               string `json:"kb_ref,omitempty"`
	MaxChars            int    `json:"max_chars,omitempty"`
	MaxWords            int    `json:"max_words,omitempty"`
	RequiresUserRewrite bool   `json:"requires_user_rewrite,omitempty"`
	NeedsUserInput      bool   `json:"needs_user_input,omitempty"`
}

// SelectionPlan is the compact structured plan driving deterministic HTML/text
// rendering and QA provenance checks.
type SelectionPlan struct {
	TargetRoleTitle    string             `json:"target_role_title"`
	FocusLine          string             `json:"focus_line"`
	SummaryLines       []string           `json:"summary_lines"`
	MatchedKeywords    []string           `json:"matched_keywords,omitempty"`
	SkillGroups        []SkillGroup       `json:"skill_groups"`
	Experiences        []ExperiencePlan   `json:"experiences"`
	SelectedProjects   []ProjectSelection `json:"selected_projects"`
	GapBridges         []GapBridge        `json:"gap_bridges,omitempty"`
	IncludeCoverLetter bool               `json:"include_cover_letter"`
	CoverLetterReason  string             `json:"cover_letter_reason,omitempty"`
	CoverLetter        *CoverLetterPlan   `json:"cover_letter,omitempty"`
	Answers            []AnswerPlan       `json:"answers,omitempty"`
	ModelUsed          string             `json:"model_used,omitempty"`
}

type Input struct {
	KB                  domain.CompiledKB
	Job                 domain.NormalizedJob
	Brief               *domain.CompanyIntelBrief
	Form                *domain.CapturedFormSchema
	Config              config.Config
	Router              *router.Router
	NegativeConstraints []string
}

// experienceBulletMap accepts both the strict array schema
// [{"experience_id":"...","bullet_ids":["..."]}] and legacy map form
// {"exp_id":["..."]} so cached or non-strict responses still decode cleanly.
type experienceBulletMap map[string][]string

func (m *experienceBulletMap) UnmarshalJSON(data []byte) error {
	trimmed := strings.TrimSpace(string(data))
	if trimmed == "" || trimmed == "null" {
		*m = nil
		return nil
	}
	if strings.HasPrefix(trimmed, "[") {
		var rows []struct {
			ExperienceID string   `json:"experience_id"`
			BulletIDs    []string `json:"bullet_ids"`
		}
		if err := json.Unmarshal(data, &rows); err != nil {
			return fmt.Errorf("decode experience_bullets array: %w", err)
		}
		out := make(map[string][]string, len(rows))
		for _, r := range rows {
			id := strings.TrimSpace(r.ExperienceID)
			if id == "" {
				continue
			}
			out[id] = r.BulletIDs
		}
		*m = out
		return nil
	}
	var legacy map[string][]string
	if err := json.Unmarshal(data, &legacy); err != nil {
		return fmt.Errorf("decode experience_bullets map: %w", err)
	}
	*m = legacy
	return nil
}

type compactLLMPlan struct {
	TargetRoleTitle    string              `json:"target_role_title,omitempty"`
	FocusLine          string              `json:"focus_line,omitempty"`
	SummaryLines       []string            `json:"summary_lines,omitempty"`
	ExperienceBullets  experienceBulletMap `json:"experience_bullets,omitempty"`
	SelectedProjectIDs []string            `json:"selected_project_ids,omitempty"`
}

// Build constructs a deterministic baseline SelectionPlan and optionally refines
// bullet ordering and summary lines via a T2_STANDARD LLM JSON response when a
// Router is provided. Every returned ID is strictly validated against kb.
func Build(ctx context.Context, in Input) SelectionPlan {
	p := buildDeterministic(in)
	if in.Router != nil {
		if refined, model, ok := refineWithLLM(ctx, in, p); ok {
			p = refined
			p.ModelUsed = model
		}
	}
	return p
}

// DecodeCompactJSON decodes and sanitizes a compact LLM plan payload.
func DecodeCompactJSON(raw string) (compactLLMPlan, error) {
	parsed, err := provider.DecodeStructuredJSON[compactLLMPlan](raw)
	if err != nil {
		return compactLLMPlan{}, fmt.Errorf("decode compact plan: %w", err)
	}
	return parsed, nil
}

func buildDeterministic(in Input) SelectionPlan {
	jdTokens := tokenizeSet(in.Job.Title + " " + in.Job.RawDescription + " " + strings.Join(in.Job.RequiredSkills, " ") + " " + strings.Join(in.Job.OptionalSkills, " "))
	jdLower := strings.ToLower(in.Job.Title + "\n" + in.Job.RawDescription + "\n" + strings.Join(in.Job.RequiredSkills, " "))

	matchedSkills, matchedKeywords := matchSkills(in.KB, jdTokens, jdLower)
	skillGroups := groupSkills(matchedSkills, in.KB.Skills, in.KB.NeverClaims)
	gapBridges := buildGapBridges(in.KB, in.Job, jdLower)

	expPlans := selectExperienceBullets(in.KB, jdTokens, jdLower)
	projects := selectProjects(in.KB, jdTokens, jdLower)

	targetTitle := strings.TrimSpace(in.Job.Title)
	if targetTitle == "" {
		targetTitle = "Software Engineer"
	}
	topLabels := topSkillLabels(matchedKeywords, skillGroups, 3)
	focusLine := buildFocusLine(targetTitle, topLabels)
	summaryLines := buildSummaryLines(in.Job, topLabels, expPlans)

	includeCL, clReason := shouldIncludeCoverLetter(in.Config.Automation.CoverLetterPolicy, in.Form)
	var cl *CoverLetterPlan
	if includeCL {
		clVal := buildCoverLetterPlan(in.KB, in.Job, in.Brief, expPlans, projects, gapBridges, topLabels)
		cl = &clVal
	}

	answers := buildAnswers(in.KB, in.Job, in.Form, in.Config)

	return SelectionPlan{
		TargetRoleTitle:    targetTitle,
		FocusLine:          focusLine,
		SummaryLines:       summaryLines,
		MatchedKeywords:    matchedKeywords,
		SkillGroups:        skillGroups,
		Experiences:        expPlans,
		SelectedProjects:   projects,
		GapBridges:         gapBridges,
		IncludeCoverLetter: includeCL,
		CoverLetterReason:  clReason,
		CoverLetter:        cl,
		Answers:            answers,
		ModelUsed:          "deterministic",
	}
}

func refineWithLLM(ctx context.Context, in Input, base SelectionPlan) (SelectionPlan, string, bool) {
	validProjects := make(map[string]ProjectSelection, len(base.SelectedProjects))
	type projSnippet struct {
		ID      string `json:"id"`
		Name    string `json:"n"`
		Summary string `json:"s,omitempty"`
	}
	projSnippets := make([]projSnippet, 0, len(base.SelectedProjects))
	for _, pr := range base.SelectedProjects {
		validProjects[pr.ID] = pr
		projSnippets = append(projSnippets, projSnippet{
			ID:      pr.ID,
			Name:    pr.Name,
			Summary: clipRunes(pr.Summary, 110),
		})
	}

	type bulletSnippet struct {
		ID   string `json:"id"`
		Text string `json:"t"`
	}
	type expMeta struct {
		ID      string          `json:"id"`
		Role    string          `json:"role"`
		Bullets []bulletSnippet `json:"bullets"`
	}
	exps := make([]expMeta, 0, len(in.KB.Experiences))
	validBullets := make(map[string]map[string]domain.BulletFact, len(in.KB.Experiences))
	rankTerms := make(map[string]struct{}, len(in.Job.RequiredSkills)+len(base.MatchedKeywords))
	for _, s := range in.Job.RequiredSkills {
		if k := strings.ToLower(strings.TrimSpace(s)); k != "" {
			rankTerms[k] = struct{}{}
		}
	}
	for _, s := range base.MatchedKeywords {
		if k := strings.ToLower(strings.TrimSpace(s)); k != "" {
			rankTerms[k] = struct{}{}
		}
	}
	for _, e := range in.KB.Experiences {
		m := make(map[string]domain.BulletFact, len(e.Bullets))
		type scoredBullet struct {
			id    string
			text  string
			score int
			idx   int
		}
		eligible := make([]scoredBullet, 0, len(e.Bullets))
		for bi, b := range e.Bullets {
			if b.Confidentiality == domain.ConfidentialityPrivate || containsNeverClaim(b.Text, in.KB.NeverClaims) {
				continue
			}
			m[b.ID] = b
			lower := strings.ToLower(b.Text)
			score := 0
			for term := range rankTerms {
				if strings.Contains(lower, term) {
					score += 2
				}
			}
			if strings.ContainsAny(b.Text, "0123456789") {
				score++
			}
			eligible = append(eligible, scoredBullet{id: b.ID, text: clipRunes(b.Text, 110), score: score, idx: bi})
		}
		sort.SliceStable(eligible, func(i, j int) bool {
			if eligible[i].score != eligible[j].score {
				return eligible[i].score > eligible[j].score
			}
			return eligible[i].idx < eligible[j].idx
		})
		capN := min(len(eligible), 12)
		items := make([]bulletSnippet, 0, capN)
		for _, sb := range eligible[:capN] {
			items = append(items, bulletSnippet{ID: sb.id, Text: sb.text})
		}
		validBullets[e.ID] = m
		exps = append(exps, expMeta{ID: e.ID, Role: e.RoleTitle, Bullets: items})
	}

	jdExcerpt := strings.TrimSpace(in.Job.DescriptionSections.MustHave)
	if jdExcerpt == "" {
		jdExcerpt = strings.TrimSpace(in.Job.RawDescription)
	}
	promptPayload := map[string]any{
		"target_role":     in.Job.Title,
		"company":         in.Job.Company,
		"required_skills": in.Job.RequiredSkills,
		"matched_skills":  base.MatchedKeywords,
		"jd_excerpt":      clipRunes(jdExcerpt, 1200),
		"experiences":     exps,
		"projects":        projSnippets,
	}
	rawPayload, err := json.Marshal(promptPayload)
	if err != nil {
		return base, "", false
	}

	sys := `Return ONLY compact JSON matching {"target_role_title":"","focus_line":"","summary_lines":[""],"experience_bullets":[{"experience_id":"","bullet_ids":[""]}],"selected_project_ids":[""]}. Pick the most relevant bullet IDs and project IDs using their snippets (t/s) against jd_excerpt and required_skills. Use ONLY provided IDs. Never invent skills, metrics, or claims.`
	if len(in.NegativeConstraints) > 0 {
		sys += " Avoid: " + strings.Join(in.NegativeConstraints, "; ") + "."
	}
	sys += voiceGuidanceSuffix(in.KB)

	schema := []byte(`{"type":"object","additionalProperties":false,"required":["target_role_title","focus_line","summary_lines","experience_bullets","selected_project_ids"],"properties":{"target_role_title":{"type":"string"},"focus_line":{"type":"string"},"summary_lines":{"type":"array","items":{"type":"string"}},"experience_bullets":{"type":"array","items":{"type":"object","additionalProperties":false,"required":["experience_id","bullet_ids"],"properties":{"experience_id":{"type":"string"},"bullet_ids":{"type":"array","items":{"type":"string"}}}}},"selected_project_ids":{"type":"array","items":{"type":"string"}}}}`)
	resp, err := in.Router.Generate(ctx, provider.GenerateRequest{
		Task:       "tailor_plan",
		Tier:       domain.TierStandard,
		System:     sys,
		Prompt:     string(rawPayload),
		JSONSchema: schema,
		MaxTokens:  900,
	})
	if err != nil {
		applog.FromContext(ctx).Warn("tailor_plan", fmt.Sprintf("LLM tailoring failed, using deterministic plan: %v", err), map[string]any{"job_id": in.Job.CanonicalID})
		return base, "", false
	}
	parsed, err := DecodeCompactJSON(resp.Text)
	if err != nil {
		applog.FromContext(ctx).Warn("tailor_plan", fmt.Sprintf("invalid LLM tailoring JSON, using deterministic plan: %v", err), map[string]any{"job_id": in.Job.CanonicalID})
		return base, "", false
	}

	out := base
	if s := strings.TrimSpace(parsed.FocusLine); s != "" && !containsNeverClaim(s, in.KB.NeverClaims) {
		out.FocusLine = s
	}
	if len(parsed.SummaryLines) > 0 && len(parsed.SummaryLines) <= 4 {
		cleanLines := make([]string, 0, len(parsed.SummaryLines))
		for _, line := range parsed.SummaryLines {
			t := strings.TrimSpace(line)
			if t != "" && !containsNeverClaim(t, in.KB.NeverClaims) {
				cleanLines = append(cleanLines, t)
			}
		}
		if len(cleanLines) > 0 {
			out.SummaryLines = cleanLines
		}
	}
	if len(parsed.ExperienceBullets) > 0 {
		for i, ep := range out.Experiences {
			allowed := validBullets[ep.ExperienceID]
			wanted := parsed.ExperienceBullets[ep.ExperienceID]
			if len(wanted) == 0 || len(allowed) == 0 {
				continue
			}
			seen := make(map[string]struct{}, len(wanted))
			var next []BulletSelection
			for _, bid := range wanted {
				if _, dup := seen[bid]; dup {
					continue
				}
				b, ok := allowed[bid]
				if !ok {
					continue
				}
				seen[bid] = struct{}{}
				next = append(next, BulletSelection{
					BulletID:   b.ID,
					Text:       b.Text,
					Score:      float64(len(wanted) - len(next)),
					HasMetric:  len(b.MetricRefs) > 0 || metricNumRE.MatchString(b.Text),
					SkillTags:  b.SkillTags,
					MetricRefs: b.MetricRefs,
				})
				if len(next) >= maxBulletsPerRole {
					break
				}
			}
			if len(next) > 0 {
				out.Experiences[i].Bullets = next
			}
		}
	}
	if len(parsed.SelectedProjectIDs) > 0 {
		seen := make(map[string]struct{})
		var nextProj []ProjectSelection
		for _, pid := range parsed.SelectedProjectIDs {
			if _, dup := seen[pid]; dup {
				continue
			}
			pr, ok := validProjects[pid]
			if !ok {
				continue
			}
			seen[pid] = struct{}{}
			nextProj = append(nextProj, pr)
			if len(nextProj) >= maxSelectedProject {
				break
			}
		}
		if len(nextProj) > 0 {
			out.SelectedProjects = nextProj
		}
	}
	modelLabel := resp.Provider + ":" + resp.Model
	if resp.Provider == "" {
		modelLabel = resp.Model
	}
	return out, modelLabel, true
}

// voiceGuidanceSuffix tells the model to write candidate-facing prose in the
// candidate's learned voice — the sentence rhythm and vocabulary of their own
// writing — while keeping correct spelling and grammar. JobMate learns the
// user's tone, never their typos or grammatical mistakes.
func voiceGuidanceSuffix(kb domain.CompiledKB) string {
	var parts []string
	vp := kb.VoiceProfile
	if vp.AvgSentenceLen > 0 {
		parts = append(parts, fmt.Sprintf("natural sentence rhythm of roughly %.0f words per sentence", vp.AvgSentenceLen))
	}
	if avoid := trimmedWords(vp.AvoidedWords); len(avoid) > 0 {
		parts = append(parts, "never use words like: "+strings.Join(avoid, ", "))
	}
	if vn := strings.TrimSpace(kb.WritingRules.VoiceNotes); vn != "" {
		parts = append(parts, "voice notes: "+vn)
	}
	suffix := " Write the way the candidate writes: concrete, plain, human wording — never corporate boilerplate."
	if len(parts) > 0 {
		suffix += " Match their learned voice: " + strings.Join(parts, "; ") + "."
	}
	suffix += " Always use correct spelling and grammar; do not imitate the candidate's typos or grammatical mistakes."
	return suffix
}

func trimmedWords(in []string) []string {
	out := make([]string, 0, len(in))
	for _, s := range in {
		if t := strings.TrimSpace(s); t != "" {
			out = append(out, t)
		}
	}
	return out
}

// TrimLowestRelevanceBullet removes one lowest-scored bullet so the PDF
// auto-balancer can fit overflowing resumes back onto one A4 page.
func TrimLowestRelevanceBullet(p *SelectionPlan) bool {
	if p == nil {
		return false
	}
	bestExp := -1
	bestBullet := -1
	bestScore := 1e9
	for ei, exp := range p.Experiences {
		if len(exp.Bullets) <= 2 {
			continue
		}
		for bi, b := range exp.Bullets {
			if b.Score < bestScore {
				bestScore = b.Score
				bestExp = ei
				bestBullet = bi
			}
		}
	}
	if bestExp < 0 {
		return false
	}
	bullets := p.Experiences[bestExp].Bullets
	p.Experiences[bestExp].Bullets = append(bullets[:bestBullet], bullets[bestBullet+1:]...)
	return true
}

func shouldIncludeCoverLetter(policy domain.CoverLetterPolicy, form *domain.CapturedFormSchema) (bool, string) {
	switch policy {
	case domain.CoverLetterAlways:
		return true, "cover_letter_policy=always"
	case domain.CoverLetterNever:
		return false, "cover_letter_policy=never"
	case domain.CoverLetterWhenAsked:
		if form != nil && form.HasCoverLetterInput {
			return true, "form requests cover letter"
		}
		return false, "form does not request cover letter"
	case domain.CoverLetterWhenAskedOrUnknown:
		if form == nil || form.Capturability != domain.CapturabilityFull {
			return true, "form capture unknown (in doubt, included)"
		}
		if form.HasCoverLetterInput {
			return true, "form requests cover letter"
		}
		return false, "form does not request cover letter"
	default:
		return true, "default policy (unknown form)"
	}
}

type scoredSkill struct {
	entry   domain.SkillEntry
	display string
	matched bool
	score   float64
}

func matchSkills(kb domain.CompiledKB, jdTokens map[string]struct{}, jdLower string) ([]scoredSkill, []string) {
	out := make([]scoredSkill, 0, len(kb.Skills))
	var matchedKeywords []string
	seenKW := make(map[string]struct{})

	for _, sk := range kb.Skills {
		if sk.Maturity == domain.SkillAbsent {
			continue
		}
		if containsNeverClaim(sk.CanonicalName, kb.NeverClaims) {
			continue
		}
		lowerName := strings.ToLower(strings.TrimSpace(sk.CanonicalName))
		if lowerName == "" {
			continue
		}
		matched := tokenPresent(lowerName, jdTokens, jdLower)
		for _, alias := range sk.Aliases {
			if tokenPresent(strings.ToLower(alias), jdTokens, jdLower) {
				matched = true
			}
		}
		display := sk.CanonicalName
		// Honest dual-form mirroring only for production/project skills matching the JD.
		if matched && (sk.Maturity == domain.SkillProduction || sk.Maturity == domain.SkillProject) {
			for _, df := range dualFormList {
				if lowerName == df.canonical || containsAnyToken(df.tokens, lowerName) {
					display = df.expanded
					break
				}
			}
			key := strings.ToLower(display)
			if _, dup := seenKW[key]; !dup {
				seenKW[key] = struct{}{}
				matchedKeywords = append(matchedKeywords, display)
			}
		}

		score := 0.0
		if matched {
			score += 10
		}
		switch sk.Maturity {
		case domain.SkillProduction:
			score += 4
		case domain.SkillProject:
			score += 2
		case domain.SkillExposure:
			score += 0.5
		case domain.SkillAbsent:
		}
		out = append(out, scoredSkill{
			entry:   sk,
			display: display,
			matched: matched,
			score:   score,
		})
	}

	sort.SliceStable(out, func(i, j int) bool {
		if out[i].score != out[j].score {
			return out[i].score > out[j].score
		}
		return out[i].entry.CanonicalName < out[j].entry.CanonicalName
	})
	return out, matchedKeywords
}

func groupSkills(scored []scoredSkill, _ []domain.SkillEntry, never []domain.NeverClaim) []SkillGroup {
	order := make([]string, 0)
	byCat := make(map[string][]string)
	for _, s := range scored {
		if containsNeverClaim(s.display, never) {
			continue
		}
		if s.entry.Maturity == domain.SkillExposure && !s.matched {
			continue
		}
		cat := strings.TrimSpace(s.entry.Category)
		if cat == "" {
			cat = "Core Technologies"
		}
		if _, exists := byCat[cat]; !exists {
			if len(order) >= maxSkillGroups {
				cat = order[len(order)-1]
			} else {
				order = append(order, cat)
			}
		}
		byCat[cat] = append(byCat[cat], s.display)
	}
	groups := make([]SkillGroup, 0, len(order))
	for _, cat := range order {
		items := byCat[cat]
		if len(items) > 0 {
			groups = append(groups, SkillGroup{Category: cat, Items: items})
		}
	}
	return groups
}

func buildGapBridges(kb domain.CompiledKB, job domain.NormalizedJob, jdLower string) []GapBridge {
	known := make(map[string]domain.SkillMaturity, len(kb.Skills))
	for _, s := range kb.Skills {
		known[strings.ToLower(s.CanonicalName)] = s.Maturity
		for _, a := range s.Aliases {
			known[strings.ToLower(a)] = s.Maturity
		}
	}
	var gaps []GapBridge
	for _, req := range job.RequiredSkills {
		r := strings.TrimSpace(req)
		if r == "" {
			continue
		}
		mat, ok := known[strings.ToLower(r)]
		if ok && (mat == domain.SkillProduction || mat == domain.SkillProject) {
			continue
		}
		status := "missing"
		evidence := "No direct KB record"
		bridge := fmt.Sprintf("No direct production experience listed for %s; transferable engineering fundamentals apply.", r)
		if ok && mat == domain.SkillExposure {
			status = "exposure"
			evidence = "Recorded at exposure maturity"
			bridge = fmt.Sprintf("Brief exposure to %s rather than core production use; can ramp using existing backend experience.", r)
		}
		if strings.Contains(jdLower, strings.ToLower(r)) || ok || len(gaps) < 5 {
			gaps = append(gaps, GapBridge{
				Requirement: r,
				Maturity:    status,
				KBEvidence:  evidence,
				Bridge:      bridge,
			})
		}
		if len(gaps) >= 5 {
			break
		}
	}
	return gaps
}

func selectExperienceBullets(kb domain.CompiledKB, jdTokens map[string]struct{}, jdLower string) []ExperiencePlan {
	exps := make([]domain.Experience, len(kb.Experiences))
	copy(exps, kb.Experiences)
	sort.SliceStable(exps, func(i, j int) bool {
		return exps[i].StartDate > exps[j].StartDate
	})

	metricsBudget := maxResumeMetrics
	plans := make([]ExperiencePlan, 0, len(exps))
	for _, e := range exps {
		cands := make([]BulletSelection, 0, len(e.Bullets))
		for idx, b := range e.Bullets {
			if b.Confidentiality == domain.ConfidentialityPrivate {
				continue
			}
			if containsNeverClaim(b.Text, kb.NeverClaims) {
				continue
			}
			score := scoreTextOverlap(b.Text+" "+strings.Join(b.SkillTags, " "), jdTokens, jdLower)
			hasMetric := len(b.MetricRefs) > 0 || metricNumRE.MatchString(b.Text)
			if hasMetric {
				score += 2.0
			}
			// Preserve mild tie-break preference for earlier author-ordered bullets.
			score += float64(len(e.Bullets)-idx) * 0.05
			cands = append(cands, BulletSelection{
				BulletID:   b.ID,
				Text:       strings.TrimSpace(b.Text),
				Score:      score,
				HasMetric:  hasMetric,
				SkillTags:  b.SkillTags,
				MetricRefs: b.MetricRefs,
			})
		}
		sort.SliceStable(cands, func(i, j int) bool {
			return cands[i].Score > cands[j].Score
		})
		limit := maxBulletsPerRole
		if len(cands) < limit {
			limit = len(cands)
		}
		selected := make([]BulletSelection, 0, limit)
		for _, c := range cands {
			if len(selected) >= limit {
				break
			}
			if c.HasMetric && metricsBudget == 0 && len(selected) >= minBulletsPerRole {
				continue
			}
			if c.HasMetric && metricsBudget > 0 {
				metricsBudget--
			}
			selected = append(selected, c)
		}
		plans = append(plans, ExperiencePlan{
			ExperienceID: e.ID,
			Bullets:      selected,
		})
	}
	return plans
}

func selectProjects(kb domain.CompiledKB, jdTokens map[string]struct{}, jdLower string) []ProjectSelection {
	var all []ProjectSelection
	for _, p := range kb.Projects {
		summary := ""
		if len(p.Bullets) > 0 {
			summary = strings.TrimSpace(p.Bullets[0].Text)
		} else {
			summary = strings.TrimSpace(p.ScopeNote)
		}
		if summary == "" || containsNeverClaim(summary, kb.NeverClaims) {
			continue
		}
		score := scoreTextOverlap(p.Name+" "+summary+" "+strings.Join(p.Stack, " "), jdTokens, jdLower)
		all = append(all, ProjectSelection{
			ID:      p.ID,
			Kind:    "project",
			Name:    p.Name,
			RepoURL: p.RepoURL,
			LiveURL: p.LiveURL,
			Stack:   p.Stack,
			Summary: summary,
			Score:   score,
		})
	}
	for _, pp := range kb.ProudProjects {
		if pp.Status == domain.ItemArchived {
			continue
		}
		if containsNeverClaim(pp.Summary, kb.NeverClaims) {
			continue
		}
		score := scoreTextOverlap(pp.Title+" "+pp.Summary+" "+strings.Join(pp.Stack, " "), jdTokens, jdLower) + 0.5
		if pp.Status == domain.ItemConfirmed {
			score += 1.0
		}
		all = append(all, ProjectSelection{
			ID:      pp.ID,
			Kind:    "proud",
			Name:    pp.Title,
			RepoURL: pp.RepoURL,
			LiveURL: pp.LiveURL,
			Stack:   pp.Stack,
			Summary: strings.TrimSpace(pp.Summary),
			Score:   score,
		})
	}
	sort.SliceStable(all, func(i, j int) bool {
		if all[i].Score != all[j].Score {
			return all[i].Score > all[j].Score
		}
		return all[i].Name < all[j].Name
	})
	if len(all) > maxSelectedProject {
		all = all[:maxSelectedProject]
	}
	return all
}

func buildFocusLine(targetTitle string, topSkills []string) string {
	if len(topSkills) == 0 {
		return targetTitle
	}
	return fmt.Sprintf("%s focused on %s", targetTitle, strings.Join(topSkills, ", "))
}

func buildSummaryLines(job domain.NormalizedJob, topSkills []string, exps []ExperiencePlan) []string {
	lines := make([]string, 0, 3)
	roleLabel := strings.TrimSpace(job.Title)
	if roleLabel == "" {
		roleLabel = "software engineering"
	}
	if len(topSkills) > 0 {
		lines = append(lines, fmt.Sprintf("Applying for %s with a background in %s.", roleLabel, strings.Join(topSkills, ", ")))
	}
	if len(exps) > 0 && len(exps[0].Bullets) > 0 {
		lines = append(lines, exps[0].Bullets[0].Text)
	}
	return lines
}

func buildCoverLetterPlan(kb domain.CompiledKB, job domain.NormalizedJob, brief *domain.CompanyIntelBrief, exps []ExperiencePlan, projects []ProjectSelection, gaps []GapBridge, topSkills []string) CoverLetterPlan {
	company := strings.TrimSpace(job.Company)
	if company == "" {
		company = "your team"
	}
	role := strings.TrimSpace(job.Title)
	if role == "" {
		role = "this engineering role"
	}
	opening := fmt.Sprintf("I am applying for the %s role at %s.", role, company)
	if len(topSkills) > 0 {
		opening += fmt.Sprintf(" My background includes %s.", strings.Join(topSkills, ", "))
	}
	proof := ""
	proofRef := ""
	if len(exps) > 0 && len(exps[0].Bullets) > 0 {
		proof = exps[0].Bullets[0].Text
		proofRef = "bullet:" + exps[0].ExperienceID + ":" + exps[0].Bullets[0].BulletID
		if len(exps[0].Bullets) > 1 {
			proof += " " + exps[0].Bullets[1].Text
		}
	} else if len(projects) > 0 {
		proof = fmt.Sprintf("In %s, %s", projects[0].Name, projects[0].Summary)
		proofRef = projects[0].Kind + ":" + projects[0].ID
	}

	companyPara := ""
	if brief != nil {
		var details []string
		if s := strings.TrimSpace(brief.ProductSummary); s != "" {
			details = append(details, strings.TrimSuffix(s, ".")+".")
		}
		if len(brief.RecentNews) > 0 && strings.TrimSpace(brief.RecentNews[0]) != "" {
			details = append(details, "Recent update noted: "+strings.TrimSuffix(strings.TrimSpace(brief.RecentNews[0]), ".")+".")
		}
		if len(brief.VerifiedTechStack) > 0 {
			stack := brief.VerifiedTechStack
			if len(stack) > 4 {
				stack = stack[:4]
			}
			details = append(details, fmt.Sprintf("Public stack references include %s.", strings.Join(stack, ", ")))
		}
		if brief.HiringModelEvidence == domain.HiringModelEOR && len(brief.EORPartnersSeen) > 0 {
			details = append(details, fmt.Sprintf("Public hiring records mention EOR support (%s).", strings.Join(brief.EORPartnersSeen, ", ")))
		}
		if len(details) > 0 {
			companyPara = fmt.Sprintf("Public information about %s includes the following: %s", company, strings.Join(details, " "))
		}
	}

	gapPara := ""
	if len(gaps) > 0 {
		gapPara = fmt.Sprintf("One gap to flag upfront: %s", gaps[0].Bridge)
	}

	closing := "Thank you for considering my application."
	if np := strings.TrimSpace(kb.Identity.NoticePeriod); np != "" {
		closing = fmt.Sprintf("My current notice period is %s. Thank you for considering my application.", np)
	}

	return CoverLetterPlan{
		Opening:        opening,
		ProofParagraph: proof,
		ProofRef:       proofRef,
		CompanyPara:    companyPara,
		GapParagraph:   gapPara,
		Closing:        closing,
	}
}

func buildAnswers(kb domain.CompiledKB, job domain.NormalizedJob, form *domain.CapturedFormSchema, cfg config.Config) []AnswerPlan {
	var out []AnswerPlan
	if form != nil && form.HasAIDirectedInstruction && len(form.Fields) == 0 {
		return []AnswerPlan{{
			FieldID:        "manual_review",
			Question:       "Application form instructions",
			Answer:         "[MANUAL REVIEW REQUIRED]",
			NeedsUserInput: true,
		}}
	}
	if form != nil && len(form.Fields) > 0 {
		for _, f := range form.Fields {
			if f.Classification == domain.FieldFileUpload || f.Classification == domain.FieldConsentGate {
				continue
			}
			if f.Classification != domain.FieldFreeText && f.Classification != domain.FieldFactualSelectable {
				continue
			}
			ap := AnswerPlan{
				FieldID:             f.ID,
				Question:            f.Label,
				MaxChars:            f.MaxChars,
				MaxWords:            f.MaxWords,
				RequiresUserRewrite: form.HasOwnWordsClause || f.RequiresUserRewrite,
			}
			if form.HasAIDirectedInstruction && f.Classification == domain.FieldFreeText {
				ap.Answer = "[MANUAL REVIEW REQUIRED]"
				ap.NeedsUserInput = true
				out = append(out, ap)
				continue
			}
			if sv := strings.TrimSpace(f.SuggestedValue); sv != "" {
				ap.Answer = fitAnswerLimits(sv, f.MaxChars, f.MaxWords)
				ap.KBRef = f.MappedKBKey
				out = append(out, ap)
				continue
			}
			ans, ref, found := resolveAnswerFromKB(kb, job, f.Label, cfg)
			if found {
				ap.Answer = fitAnswerLimits(ans, f.MaxChars, f.MaxWords)
				ap.KBRef = ref
			} else {
				ap.NeedsUserInput = true
				ap.Answer = "[NEEDS USER INPUT]"
			}
			out = append(out, ap)
		}
		return out
	}

	// Default common application questions when no form schema was captured.
	if len(kb.ProudProjects) > 0 {
		pp := kb.ProudProjects[0]
		out = append(out, AnswerPlan{
			FieldID:  "proud_project",
			Question: "Tell us about a project you are proud of.",
			Answer:   fmt.Sprintf("%s: %s", pp.Title, pp.Summary),
			KBRef:    "proud:" + pp.ID,
		})
	}
	if len(kb.SolvedProblems) > 0 {
		sp := kb.SolvedProblems[0]
		out = append(out, AnswerPlan{
			FieldID:  "complex_problem",
			Question: "Describe a difficult technical problem you solved.",
			Answer:   formatSolvedProblemAnswer(sp),
			KBRef:    "problem:" + sp.ID,
		})
	}
	if len(kb.AnswerBank) > 0 {
		for _, ab := range kb.AnswerBank {
			if len(out) >= 5 {
				break
			}
			out = append(out, AnswerPlan{
				FieldID:  ab.ID,
				Question: ab.Question,
				Answer:   ab.Answer,
				KBRef:    "answer_bank:" + ab.ID,
			})
		}
	}
	return out
}

func clipRunes(s string, maxRunes int) string {
	clean := strings.Join(strings.Fields(s), " ")
	r := []rune(clean)
	if len(r) <= maxRunes {
		return clean
	}
	if maxRunes <= 3 {
		return string(r[:maxRunes])
	}
	return strings.TrimSpace(string(r[:maxRunes-3])) + "..."
}

// FormatHowDidYouHear translates config policy enum tokens into human-friendly
// form values so enum names like "source_board" are never typed into employer forms.
func FormatHowDidYouHear(policy string) string {
	p := strings.TrimSpace(policy)
	switch strings.ToLower(p) {
	case "", "leave_blank":
		return ""
	case "source_board":
		return "Job board"
	case "company_site":
		return "Company careers page"
	case "referral":
		return "Referral"
	default:
		return p
	}
}

// RecommendCompensation formats a grounded salary answer converted to the
// requested period (annual, monthly, or hourly) and answer style.
func RecommendCompensation(compCfg config.CompensationConfig, ansCfg config.AnswersConfig, jobComp *domain.CompensationRange, question string) string {
	style := strings.ToLower(strings.TrimSpace(ansCfg.SalaryAnswerStyle))
	if style == "leave_blank" {
		return ""
	}
	if style == "negotiable_text" {
		return "Open to discussing compensation based on full role scope and contract structure."
	}
	targetPeriod := detectCompPeriod(question, compCfg.Period)
	cur := strings.TrimSpace(compCfg.Currency)
	if cur == "" && jobComp != nil {
		cur = strings.TrimSpace(jobComp.Currency)
	}
	if cur == "" {
		cur = "USD"
	}

	basePeriod := normalizeCompPeriod(compCfg.Period)
	ask := convertCompAmount(compCfg.TargetAsk, basePeriod, targetPeriod)
	floor := convertCompAmount(compCfg.MinFloor, basePeriod, targetPeriod)

	var marketMin, marketMax float64
	if jobComp != nil && (jobComp.Min > 0 || jobComp.Max > 0) {
		jobCur := strings.ToUpper(strings.TrimSpace(jobComp.Currency))
		cfgCur := strings.ToUpper(strings.TrimSpace(cur))
		// Only triangulate against posting compensation when currencies match.
		if jobCur == "" || jobCur == cfgCur {
			jp := normalizeCompPeriod(jobComp.Period)
			marketMin = convertCompAmount(jobComp.Min, jp, targetPeriod)
			marketMax = convertCompAmount(jobComp.Max, jp, targetPeriod)
			if strings.EqualFold(compCfg.TaxBasis, "b2b_contractor") && ask == 0 {
				// Apply a 25% contractor buffer when triangulating from gross employee bands.
				marketMin *= 1.25
				marketMax *= 1.25
			}
		}
	}

	if ask == 0 && marketMax > 0 {
		ask = (marketMin + marketMax) / 2.0
		if marketMin == 0 {
			ask = marketMax
		}
	}
	if ask == 0 && floor == 0 {
		return ""
	}
	if ask == 0 {
		ask = floor
	}
	if style == "single_ask" || style == "ask_only" {
		return fmt.Sprintf("%.0f %s/%s", ask, cur, periodShort(targetPeriod))
	}
	if style == "range_only" {
		if marketMin > 0 && marketMax > 0 {
			return fmt.Sprintf("%.0f-%.0f %s/%s", marketMin, marketMax, cur, periodShort(targetPeriod))
		}
		return fmt.Sprintf("%.0f-%.0f %s/%s", ask*0.90, ask*1.10, cur, periodShort(targetPeriod))
	}
	// Never expose private MinFloor as a public "Market range".
	if marketMin > 0 && marketMax > 0 {
		return fmt.Sprintf("Market range %.0f-%.0f %s/%s; target ask %.0f %s/%s (%s).", marketMin, marketMax, cur, periodShort(targetPeriod), ask, cur, periodShort(targetPeriod), firstNonEmptyPlan(compCfg.TaxBasis, "gross"))
	}
	lo := ask * 0.90
	hi := ask * 1.10
	return fmt.Sprintf("Target range %.0f-%.0f %s/%s; target ask %.0f %s/%s (%s).", lo, hi, cur, periodShort(targetPeriod), ask, cur, periodShort(targetPeriod), firstNonEmptyPlan(compCfg.TaxBasis, "gross"))
}

func detectCompPeriod(question, fallback string) string {
	ql := strings.ToLower(question)
	switch {
	case strings.Contains(ql, "hourly") || strings.Contains(ql, "/hr") || strings.Contains(ql, "per hour"):
		return "hourly"
	case strings.Contains(ql, "monthly") || strings.Contains(ql, "/mo") || strings.Contains(ql, "per month"):
		return "monthly"
	case strings.Contains(ql, "annual") || strings.Contains(ql, "yearly") || strings.Contains(ql, "per year"):
		return "annual"
	default:
		return normalizeCompPeriod(fallback)
	}
}

func normalizeCompPeriod(p string) string {
	switch strings.ToLower(strings.TrimSpace(p)) {
	case "hour", "hr", "hourly":
		return "hourly"
	case "month", "mo", "monthly":
		return "monthly"
	default:
		return "annual"
	}
}

func convertCompAmount(val float64, from, to string) float64 {
	if val <= 0 || from == to {
		return val
	}
	annual := val
	switch from {
	case "monthly":
		annual = val * 12.0
	case "hourly":
		annual = val * 2000.0
	}
	switch to {
	case "monthly":
		return annual / 12.0
	case "hourly":
		return annual / 2000.0
	default:
		return annual
	}
}

func periodShort(p string) string {
	switch p {
	case "hourly":
		return "hr"
	case "monthly":
		return "mo"
	default:
		return "yr"
	}
}

func firstNonEmptyPlan(a, b string) string {
	if strings.TrimSpace(a) != "" {
		return strings.TrimSpace(a)
	}
	return b
}

func fitAnswerLimits(text string, maxChars, maxWords int) string {
	out := strings.TrimSpace(text)
	if maxWords > 0 {
		words := strings.Fields(out)
		if len(words) > maxWords {
			out = strings.Join(words[:maxWords], " ")
		}
	}
	if maxChars > 0 {
		if uniseg.GraphemeClusterCount(out) > maxChars {
			gr := uniseg.NewGraphemes(out)
			lastSafe := 0
			count := 0
			var builder strings.Builder
			for gr.Next() {
				if count >= maxChars {
					break
				}
				cl := gr.Str()
				builder.WriteString(cl)
				count++
				if count > maxChars/2 && (cl == "." || cl == " ") {
					lastSafe = builder.Len()
				}
			}
			if lastSafe > 0 {
				out = strings.TrimSpace(builder.String()[:lastSafe])
			} else {
				out = strings.TrimSpace(builder.String())
			}
		}
	}
	return out
}

var planEEORaceRE = regexp.MustCompile(`(?i)\brace(?:\s*/\s*ethnicity)?\b`)

func resolveAnswerFromKB(kb domain.CompiledKB, job domain.NormalizedJob, question string, cfg config.Config) (answer, ref string, ok bool) {
	ql := strings.ToLower(question)
	firstName, lastName := splitPlanName(kb.Identity.FullName)
	switch {
	case strings.Contains(ql, "first name") || strings.Contains(ql, "given name"):
		if firstName != "" {
			return firstName, "identity:first_name", true
		}
	case strings.Contains(ql, "last name") || strings.Contains(ql, "family name") || strings.Contains(ql, "surname"):
		if lastName != "" {
			return lastName, "identity:last_name", true
		}
	case strings.Contains(ql, "full name") && !strings.Contains(ql, "employer") && !strings.Contains(ql, "company") && !strings.Contains(ql, "reference"):
		if kb.Identity.FullName != "" {
			return kb.Identity.FullName, "identity:full_name", true
		}
	case (strings.Contains(ql, "email") || strings.Contains(ql, "e-mail")) &&
		!strings.Contains(ql, "reference") && !strings.Contains(ql, "manager") && !strings.Contains(ql, "supervisor") && !strings.Contains(ql, "emergency"):
		if kb.Identity.Email != "" {
			return kb.Identity.Email, "identity:email", true
		}
	case strings.Contains(ql, "phone") || strings.Contains(ql, "mobile"):
		if kb.Identity.Phone != "" {
			return kb.Identity.Phone, "identity:phone", true
		}
	case strings.Contains(ql, "work authorization") || strings.Contains(ql, "sponsorship") || strings.Contains(ql, "legally authorized"):
		if len(kb.Identity.WorkAuthorizationFacts) > 0 {
			return kb.Identity.WorkAuthorizationFacts[0], "identity:work_authorization", true
		}
	case (strings.Contains(ql, "country") &&
		!strings.Contains(ql, "country code") &&
		!strings.Contains(ql, "dial code") &&
		!strings.Contains(ql, "phone code") &&
		!strings.Contains(ql, "calling code") &&
		!strings.Contains(ql, "citizenship") &&
		!strings.Contains(ql, "tax") &&
		!strings.Contains(ql, "applying to")) || strings.Contains(ql, "where are you located"):
		if kb.Identity.ResidenceCountry != "" {
			return kb.Identity.ResidenceCountry, "identity:residence_country", true
		}
	case strings.Contains(ql, "portfolio") || strings.Contains(ql, "website"):
		if v := firstNonEmptyPlan(kb.Identity.Links.Portfolio, kb.Identity.Links.Website); v != "" {
			return v, "identity:links.portfolio", true
		}
	case strings.Contains(ql, "how did you hear"):
		if v := FormatHowDidYouHear(cfg.Answers.HowDidYouHear); v != "" {
			return v, "config:answers.how_did_you_hear", true
		}
	case strings.Contains(ql, "gender") || (planEEORaceRE.MatchString(ql) && !strings.Contains(ql, "race condition")) || strings.Contains(ql, "ethnicity") || strings.Contains(ql, "veteran") || strings.Contains(ql, "disability"):
		if strings.EqualFold(cfg.Answers.EEOPolicy, "decline") {
			return "Decline to self-identify", "config:answers.eeo_policy", true
		}
	}
	if strings.Contains(ql, "proud") && len(kb.ProudProjects) > 0 {
		pp := kb.ProudProjects[0]
		return fmt.Sprintf("%s: %s", pp.Title, pp.Summary), "proud:" + pp.ID, true
	}
	if (strings.Contains(ql, "hardest") || strings.Contains(ql, "complex") || strings.Contains(ql, "difficult") || strings.Contains(ql, "bug") || strings.Contains(ql, "outage")) && len(kb.SolvedProblems) > 0 {
		sp := kb.SolvedProblems[0]
		return formatSolvedProblemAnswer(sp), "problem:" + sp.ID, true
	}
	if strings.Contains(ql, "salary") || strings.Contains(ql, "compensation") ||
		strings.Contains(ql, "hourly rate") || strings.Contains(ql, "monthly rate") ||
		strings.Contains(ql, "expected rate") || strings.Contains(ql, "desired rate") ||
		strings.Contains(ql, "pay rate") || strings.Contains(ql, "expected pay") {
		if rec := RecommendCompensation(cfg.Compensation, cfg.Answers, job.CompensationParsed, question); rec != "" {
			return rec, "config:compensation", true
		}
		return "", "", false
	}
	if strings.Contains(ql, "notice") && !strings.Contains(ql, "privacy notice") && !strings.Contains(ql, "legal notice") && kb.Identity.NoticePeriod != "" {
		return kb.Identity.NoticePeriod, "identity:notice_period", true
	}
	if strings.Contains(ql, "relocat") && kb.Identity.RelocationWillingness != "" {
		return kb.Identity.RelocationWillingness, "identity:relocation", true
	}
	if strings.Contains(ql, "timezone") && kb.Identity.Timezone != "" {
		return kb.Identity.Timezone, "identity:timezone", true
	}
	if strings.Contains(ql, "github") && kb.Identity.Links.GitHub != "" {
		return kb.Identity.Links.GitHub, "identity:links.github", true
	}
	if strings.Contains(ql, "linkedin") && kb.Identity.Links.LinkedIn != "" {
		return kb.Identity.Links.LinkedIn, "identity:links.linkedin", true
	}
	qToks := tokenizeSet(ql)
	bestScore := 0.0
	for _, ab := range kb.AnswerBank {
		score := scoreTextOverlap(ab.Question, qToks, ql)
		if score > bestScore && score >= 2.0 {
			bestScore = score
			answer = ab.Answer
			ref = "answer_bank:" + ab.ID
			ok = true
		}
	}
	if !ok {
		for _, st := range kb.STARStories {
			score := scoreTextOverlap(st.Title+" "+strings.Join(st.SkillTags, " ")+" "+st.Situation, qToks, ql)
			if score > bestScore && score >= 2.0 && strings.TrimSpace(st.Action) != "" {
				bestScore = score
				answer = strings.TrimSpace(st.Situation + " " + st.Action + " " + st.Result)
				ref = "star:" + st.ID
				ok = true
			}
		}
	}
	return answer, ref, ok
}

func splitPlanName(full string) (first, last string) {
	parts := strings.Fields(strings.TrimSpace(full))
	if len(parts) == 0 {
		return "", ""
	}
	if len(parts) == 1 {
		return parts[0], ""
	}
	return parts[0], strings.Join(parts[1:], " ")
}

func containsNeverClaim(text string, claims []domain.NeverClaim) bool {
	if strings.TrimSpace(text) == "" || len(claims) == 0 {
		return false
	}
	var pats []compute.Pattern
	for i, nc := range claims {
		if strings.EqualFold(nc.Severity, "warn") {
			continue
		}
		pat := strings.TrimSpace(nc.PatternOrConcept)
		if pat == "" {
			continue
		}
		pats = append(pats, compute.Pattern{
			ID:           fmt.Sprintf("nc-%d", i),
			Phrase:       pat,
			Kind:         "never_claim",
			Weight:       1.0,
			WordBoundary: true,
		})
	}
	if len(pats) == 0 {
		return false
	}
	return len(compute.NewAutomaton(pats).FindAll(text)) > 0
}

func tokenizeSet(s string) map[string]struct{} {
	matches := wordTokenRE.FindAllString(strings.ToLower(s), -1)
	out := make(map[string]struct{}, len(matches))
	for _, m := range matches {
		if len(m) >= 2 {
			out[m] = struct{}{}
		}
	}
	return out
}

func tokenPresent(term string, jdTokens map[string]struct{}, jdLower string) bool {
	t := strings.TrimSpace(strings.ToLower(term))
	if t == "" {
		return false
	}
	if strings.Contains(t, " ") {
		return strings.Contains(jdLower, t)
	}
	_, ok := jdTokens[t]
	return ok
}

func containsAnyToken(tokens []string, val string) bool {
	for _, tok := range tokens {
		if val == tok {
			return true
		}
	}
	return false
}

func scoreTextOverlap(text string, jdTokens map[string]struct{}, jdLower string) float64 {
	toks := tokenizeSet(text)
	score := 0.0
	for tok := range toks {
		if _, ok := jdTokens[tok]; ok {
			score += 1.0
		}
	}
	if jdLower != "" && strings.Contains(jdLower, "postgres") && strings.Contains(strings.ToLower(text), "postgresql") {
		score += 1.0
	}
	return score
}

func formatSolvedProblemAnswer(sp domain.SolvedProblem) string {
	var parts []string
	add := func(label, val string) {
		v := strings.TrimSpace(val)
		if v == "" {
			return
		}
		if !strings.HasSuffix(v, ".") && !strings.HasSuffix(v, "!") && !strings.HasSuffix(v, "?") {
			v += "."
		}
		if label != "" {
			parts = append(parts, label+": "+v)
		} else {
			parts = append(parts, v)
		}
	}
	add("", sp.Title)
	add("Root cause", sp.RootCause)
	add("Fix", sp.SolutionAndTradeoffs)
	return strings.Join(parts, " ")
}

func topSkillLabels(matched []string, groups []SkillGroup, limit int) []string {
	out := make([]string, 0, limit)
	seen := make(map[string]struct{}, limit)
	add := func(item string) bool {
		t := strings.TrimSpace(item)
		if t == "" {
			return false
		}
		k := strings.ToLower(t)
		if _, dup := seen[k]; dup {
			return false
		}
		seen[k] = struct{}{}
		out = append(out, t)
		return len(out) >= limit
	}
	for _, m := range matched {
		if add(m) {
			return out
		}
	}
	for _, g := range groups {
		for _, item := range g.Items {
			if add(item) {
				return out
			}
		}
	}
	return out
}
