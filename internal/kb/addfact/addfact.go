package addfact

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/pya-h/JobMate/internal/ai/provider"
	"github.com/pya-h/JobMate/internal/domain"
	"github.com/pya-h/JobMate/internal/kb"
)

type Category string

const (
	CategoryLearnedFact    Category = "learned_fact"
	CategoryPreference     Category = "preference"
	CategoryAnswerBank     Category = "answer_bank"
	CategoryProudProject   Category = "proud_project"
	CategoryComplexProblem Category = "complex_problem"
)

// FallbackClassifier is an optional T1_NANO hook invoked only when
// deterministic rules do not match with high confidence.
type FallbackClassifier interface {
	Generate(ctx context.Context, req provider.GenerateRequest) (provider.GenerateResponse, error)
}

type Result struct {
	Category      Category              `json:"category"`
	TargetFile    string                `json:"target_file"`
	Confidence    float64               `json:"confidence"`
	UsedAI        bool                  `json:"used_ai"`
	Text          string                `json:"text"`
	Preference    string                `json:"preference,omitempty"`
	Question      string                `json:"question,omitempty"`
	Answer        string                `json:"answer,omitempty"`
	ProudProject  *domain.ProudProject  `json:"proud_project,omitempty"`
	SolvedProblem *domain.SolvedProblem `json:"solved_problem,omitempty"`
}

var (
	urlRe       = regexp.MustCompile(`https?://[^\s,)]+`)
	qaRe        = regexp.MustCompile(`(?is)^(?:q:\s*)(.+?)\s+(?:a:\s*)(.+)$`)
	problemWord = regexp.MustCompile(`(?i)\b(?:deadlock|race condition|memory leak|root cause|outage|production bug|regression|bottleneck|timeout|crash|debugged|diagnosed|fixed a|solved a|p99|oom|latency spike)\b`)
	projectWord = regexp.MustCompile(`(?i)\b(?:proud of|flagship project|built a|built an|shipped|open-source project|my project|architected)\b|github\.com/|gitlab\.com/`)
	prefWord    = regexp.MustCompile(`(?i)\b(?:i prefer|prefer|looking for|only remote|remote only|avoid|no onsite|no crypto|no gambling|minimum salary|target salary|salary expectation|target role|timezone|want to work|don't want|do not want|must be)\b`)
	problemFix  = regexp.MustCompile(`(?i)\b(?:fixed|solved|reduced|resolved|root cause)\b`)
)

// Classify categorizes a free-form sentence or paragraph rule-first, calling
// fallback (T1_NANO) only when rules yield low confidence.
func Classify(ctx context.Context, raw string, fallback FallbackClassifier) (Category, float64, bool) {
	text := strings.TrimSpace(raw)
	lower := strings.ToLower(text)

	// Explicit user prefixes always win with certainty.
	switch {
	case hasAnyPrefix(lower, "problem:", "fix:", "incident:", "bug:"):
		return CategoryComplexProblem, 1.0, false
	case hasAnyPrefix(lower, "project:", "proud project:", "proud:"):
		return CategoryProudProject, 1.0, false
	case hasAnyPrefix(lower, "q:", "faq:", "answer:"):
		return CategoryAnswerBank, 1.0, false
	case hasAnyPrefix(lower, "pref:", "preference:", "filter:"):
		return CategoryPreference, 1.0, false
	case hasAnyPrefix(lower, "fact:", "note:"):
		return CategoryLearnedFact, 1.0, false
	}

	// Strip URLs before checking for '?' so query strings do not route into answer-bank.
	withoutURLs := urlRe.ReplaceAllString(text, "")
	_, afterQ, hasQ := strings.Cut(withoutURLs, "?")
	if qaRe.MatchString(text) || containsAny(lower, "when asked ", "standard answer", "form answer") ||
		(hasQ && len(strings.TrimSpace(afterQ)) > 8) {
		return CategoryAnswerBank, 0.9, false
	}

	problemScore := len(problemWord.FindAllString(lower, -1))
	projectScore := len(projectWord.FindAllString(lower, -1))
	prefScore := len(prefWord.FindAllString(lower, -1))

	hasFixVerb := problemFix.MatchString(lower)
	if (problemScore >= 2 && problemScore > projectScore) || (problemScore >= 1 && hasFixVerb && projectScore == 0) {
		return CategoryComplexProblem, 0.85, false
	}
	if projectScore >= 1 && projectScore >= problemScore {
		return CategoryProudProject, 0.85, false
	}
	if problemScore >= 1 && hasFixVerb {
		return CategoryComplexProblem, 0.85, false
	}
	if prefScore >= 1 && problemScore == 0 && projectScore == 0 {
		return CategoryPreference, 0.85, false
	}

	if fallback != nil {
		if cat, ok := classifyWithAI(ctx, text, fallback); ok {
			return cat, 0.75, true
		}
	}
	return CategoryLearnedFact, 0.6, false
}

// Apply classifies raw text, writes it to the matching KB file, and returns
// structured details so the caller can persist Postgres projections and sync.
func Apply(ctx context.Context, kbDir, raw string, confirmed bool, at time.Time, fallback FallbackClassifier) (Result, error) {
	text := strings.TrimSpace(raw)
	if text == "" {
		return Result{}, domain.NewError(domain.ErrKindValidationFailed, "addfact.Apply", "fact text must not be empty", domain.ErrValidationFailed)
	}
	cat, conf, usedAI := Classify(ctx, text, fallback)
	cleaned := stripExplicitPrefix(text)

	res := Result{
		Category:   cat,
		Confidence: conf,
		UsedAI:     usedAI,
		Text:       cleaned,
	}

	switch cat {
	case CategoryLearnedFact:
		if err := kb.AppendLearnedFact(kbDir, cleaned, confirmed, at); err != nil {
			return Result{}, fmt.Errorf("append learned fact: %w", err)
		}
		res.TargetFile = "learned-facts.md"

	case CategoryPreference:
		if err := kb.AppendPreferenceEntry(kbDir, cleaned); err != nil {
			return Result{}, fmt.Errorf("append preference: %w", err)
		}
		res.TargetFile = kb.PreferencesFile
		res.Preference = cleaned

	case CategoryAnswerBank:
		q, a := splitQA(cleaned)
		if err := kb.AppendAnswerBankEntry(kbDir, q, a); err != nil {
			return Result{}, fmt.Errorf("append answer bank: %w", err)
		}
		res.TargetFile = kb.AnswerBankFile
		res.Question = q
		res.Answer = a

	case CategoryProudProject:
		proj := extractProject(cleaned, confirmed)
		saved, _, err := kb.UpsertProudProjectFile(kbDir, proj)
		if err != nil {
			return Result{}, fmt.Errorf("upsert proud project: %w", err)
		}
		res.TargetFile = kb.ProudProjectsFile
		res.ProudProject = &saved

	case CategoryComplexProblem:
		prob := extractProblem(cleaned, confirmed)
		saved, _, err := kb.UpsertSolvedProblemFile(kbDir, prob)
		if err != nil {
			return Result{}, fmt.Errorf("upsert solved problem: %w", err)
		}
		res.TargetFile = kb.ComplexProblemsFile
		res.SolvedProblem = &saved
	}
	return res, nil
}

func classifyWithAI(ctx context.Context, text string, fallback FallbackClassifier) (Category, bool) {
	schema := []byte(`{"type":"object","properties":{"category":{"type":"string","enum":["learned_fact","preference","answer_bank","proud_project","complex_problem"]}},"required":["category"],"additionalProperties":false}`)
	resp, err := fallback.Generate(ctx, provider.GenerateRequest{
		Tier:       domain.TierNano,
		System:     `Classify the user note into one JSON object {"category":"learned_fact|preference|answer_bank|proud_project|complex_problem"}.`,
		Prompt:     text,
		JSONSchema: schema,
	})
	if err != nil {
		return CategoryLearnedFact, false
	}
	var doc struct {
		Category string `json:"category"`
	}
	if err := json.Unmarshal([]byte(strings.TrimSpace(resp.Text)), &doc); err != nil {
		if parsed, pErr := provider.DecodeStructuredJSON[struct {
			Category string `json:"category"`
		}](resp.Text); pErr == nil {
			doc.Category = parsed.Category
		} else {
			return CategoryLearnedFact, false
		}
	}
	switch Category(strings.ToLower(strings.TrimSpace(doc.Category))) {
	case CategoryLearnedFact, CategoryPreference, CategoryAnswerBank, CategoryProudProject, CategoryComplexProblem:
		return Category(strings.ToLower(strings.TrimSpace(doc.Category))), true
	default:
		return CategoryLearnedFact, false
	}
}

func splitQA(text string) (string, string) {
	if m := qaRe.FindStringSubmatch(text); len(m) == 3 {
		return strings.TrimSpace(m[1]), strings.TrimSpace(m[2])
	}
	if q, a, ok := strings.Cut(text, "?"); ok && strings.TrimSpace(a) != "" {
		return strings.TrimSpace(q) + "?", strings.TrimSpace(a)
	}
	if q, a, ok := strings.Cut(text, "->"); ok && strings.TrimSpace(a) != "" {
		return strings.TrimSpace(q), strings.TrimSpace(a)
	}
	return deriveTitle(text, 72), text
}

func extractProject(text string, confirmed bool) domain.ProudProject {
	repoURL := ""
	if m := urlRe.FindString(text); m != "" {
		repoURL = m
	}
	title := deriveTitle(text, 64)
	if left, _, ok := strings.Cut(text, " - "); ok && len(strings.TrimSpace(left)) >= 3 && len(strings.TrimSpace(left)) <= 64 {
		title = strings.TrimSpace(left)
	} else if left, right, ok := strings.Cut(text, ":"); ok && !strings.HasPrefix(right, "//") && len(strings.TrimSpace(left)) >= 3 && len(strings.TrimSpace(left)) <= 64 {
		title = strings.TrimSpace(left)
	}
	status := domain.ItemConfirmed
	if !confirmed {
		status = domain.ItemAutoMined
	}
	return domain.ProudProject{
		ID:      kb.ProjectID(title),
		Title:   title,
		RepoURL: repoURL,
		Summary: text,
		Status:  status,
	}
}

func extractProblem(text string, confirmed bool) domain.SolvedProblem {
	title := deriveTitle(text, 72)
	if left, _, ok := strings.Cut(text, " - "); ok && len(strings.TrimSpace(left)) >= 4 && len(strings.TrimSpace(left)) <= 72 {
		title = strings.TrimSpace(left)
	}
	symptom := text
	rootCause := "See summary for root cause details"
	solution := text
	lower := strings.ToLower(text)
	if idx := strings.Index(lower, "root cause:"); idx >= 0 {
		rootCause = strings.TrimSpace(text[idx+len("root cause:"):])
	}
	if idx := strings.Index(lower, "fixed by "); idx >= 0 {
		solution = strings.TrimSpace(text[idx:])
	}
	status := domain.ItemConfirmed
	if !confirmed {
		status = domain.ItemAutoMined
	}
	return domain.SolvedProblem{
		ID:                   kb.ProblemID(title),
		Title:                title,
		Symptom:              symptom,
		RootCause:            rootCause,
		SolutionAndTradeoffs: solution,
		Status:               status,
	}
}

func deriveTitle(text string, maxLen int) string {
	line := strings.Join(strings.Fields(text), " ")
	if first, _, ok := strings.Cut(line, ". "); ok && len(first) >= 6 && len(first) <= maxLen {
		return first
	}
	if len(line) <= maxLen {
		return line
	}
	cut := strings.LastIndex(line[:maxLen], " ")
	if cut > 12 {
		return line[:cut]
	}
	return line[:maxLen]
}

func stripExplicitPrefix(text string) string {
	lower := strings.ToLower(text)
	for _, p := range []string{"problem:", "fix:", "incident:", "bug:", "project:", "proud project:", "proud:", "faq:", "answer:", "pref:", "preference:", "filter:", "fact:", "note:"} {
		if strings.HasPrefix(lower, p) {
			return strings.TrimSpace(text[len(p):])
		}
	}
	return text
}

func hasAnyPrefix(lower string, prefixes ...string) bool {
	for _, p := range prefixes {
		if strings.HasPrefix(lower, p) {
			return true
		}
	}
	return false
}

func containsAny(lower string, needles ...string) bool {
	for _, n := range needles {
		if strings.Contains(lower, n) {
			return true
		}
	}
	return false
}
