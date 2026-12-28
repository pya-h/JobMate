package humanize

import (
	"context"
	"fmt"
	"regexp"
	"strings"

	"github.com/pya-h/JobMate/internal/ai/provider"
	"github.com/pya-h/JobMate/internal/domain"
)

var deterministicReplacements = []struct {
	re   *regexp.Regexp
	repl string
}{
	{regexp.MustCompile(`(?i)\bleveraging\b`), "using"},
	{regexp.MustCompile(`(?i)\bleveraged\b`), "used"},
	{regexp.MustCompile(`(?i)\bleverage\b`), "use"},
	{regexp.MustCompile(`(?i)\butilizing\b`), "using"},
	{regexp.MustCompile(`(?i)\butilize\b`), "use"},
	{regexp.MustCompile(`(?i)\bspearheaded\b`), "led"},
	{regexp.MustCompile(`(?i)\bdelve\b`), "look"},
	{regexp.MustCompile(`(?i)\brobust\b`), "reliable"},
	{regexp.MustCompile(`(?i)\bseamlessly\b`), "cleanly"},
	{regexp.MustCompile(`(?i)\bseamless\b`), "direct"},
	{regexp.MustCompile(`(?i)\bpassionate\b`), "focused"},
	{regexp.MustCompile(`(?i)\bthrive\b`), "work well"},
	{regexp.MustCompile(`(?i)\bfoster\b`), "support"},
	{regexp.MustCompile(`(?i)\bpivotal\b`), "key"},
	{regexp.MustCompile(`(?i)\bfurthermore,\s*`), "Also, "},
	{regexp.MustCompile(`(?i)\bmoreover,\s*`), "Also, "},
	{regexp.MustCompile(`(?i)\bmeticulous\b`), "careful"},
	{regexp.MustCompile(`(?i)\bcutting-edge\b`), "modern"},
	{regexp.MustCompile(`(?i)\btransformative\b`), "significant"},
	{regexp.MustCompile(`(?i)\bgame-changer\b`), "major improvement"},
	{regexp.MustCompile(`(?i)\bI am writing to apply for\b`), "I am applying for"},
	{regexp.MustCompile(`(?i)\bI(?:'m| am) excited to\b`), "I want to"},
	{regexp.MustCompile(`(?i)\bin today's fast-paced\b`), "in modern"},
	{regexp.MustCompile(`(?i)\bI believe I would be a great fit\b`), "my background fits this role"},
	{regexp.MustCompile(`(?i)\bperfect fit\b`), "strong match"},
	{regexp.MustCompile(`(?i)\bhardworking\b`), "consistent"},
	{regexp.MustCompile(`(?i)\bnot only\b([^.]{2,50})\bbut also\b`), "$1 and"},
	{regexp.MustCompile(`(?i)\bsynergy\b`), "alignment"},
	{regexp.MustCompile(`(?i)\btapestry\b`), "mix"},
	{regexp.MustCompile(`(?i)\blandscape\b`), "environment"},
	{regexp.MustCompile(`(?i)\btestament to\b`), "proof of"},
}

var rewriteNumTokenRE = regexp.MustCompile(`(?:[$€£]\s*)?\d+(?:[.,]\d+)?\s*(?:%|x\b|ms\b|s\b|gb\b|mb\b|kb\b|req/s\b|rps\b|qps\b|users\b|k\b|m\b|b\b|\+)?`)

// RewriteLayer3 applies surgical single-line rewrites strictly to flagged lines,
// using the VoiceProfile-guided LLM router when available and deterministic
// plain-English substitutions offline.
func RewriteLayer3(ctx context.Context, text string, findings []Finding, opts Options) (string, int) {
	if text == "" || len(findings) == 0 {
		return text, 0
	}

	lines := strings.Split(text, "\n")
	fixes := 0
	for i, line := range lines {
		flagged := lineFindings(line, findings)
		if len(flagged) == 0 {
			continue
		}
		// Try zero-token deterministic cleanup first; only escalate to the AI
		// router when blocking tells still remain afterward.
		detLine := applyDeterministicRewrites(line)
		updated := detLine
		if opts.Router != nil {
			prevErrs := countBlockingFindings(flagged)
			detErrs := 0
			if detLine != line {
				postDet := Inspect(detLine, Options{
					SanitizeUnicode: opts.SanitizeUnicode,
					BannedPhrases:   opts.BannedPhrases,
					LearnedTells:    opts.LearnedTells,
					VoiceProfile:    opts.VoiceProfile,
				})
				detErrs = countBlockingFindings(postDet.Findings)
			} else {
				detErrs = prevErrs
			}
			if detLine == line || detErrs > 0 {
				if aiLine, ok := rewriteLineWithAI(ctx, detLine, flagged, prevErrs, opts); ok {
					updated = aiLine
				}
			}
		}
		if updated != line {
			lines[i] = updated
			fixes++
		}
	}
	return strings.Join(lines, "\n"), fixes
}

func lineFindings(line string, findings []Finding) []Finding {
	lower := strings.ToLower(line)
	var hits []Finding
	for _, f := range findings {
		if f.Snippet == "" {
			continue
		}
		if strings.Contains(lower, strings.ToLower(f.Snippet)) {
			hits = append(hits, f)
		}
	}
	return hits
}

func applyDeterministicRewrites(line string) string {
	out := line
	for _, item := range deterministicReplacements {
		out = item.re.ReplaceAllString(out, item.repl)
	}
	return out
}

func rewriteLineWithAI(ctx context.Context, line string, flagged []Finding, prevErrors int, opts Options) (string, bool) {
	reasons := make([]string, 0, len(flagged))
	for _, f := range flagged {
		reasons = append(reasons, f.RuleID+":"+f.Snippet)
	}
	// Tell the model up front which words the candidate avoids, so rewrites
	// never reintroduce them (validateAIRewrite would reject them anyway).
	avoid := make([]string, 0, len(reasons)+len(opts.NegativeRules)+len(opts.VoiceProfile.AvoidedWords))
	avoid = append(avoid, reasons...)
	avoid = append(avoid, opts.NegativeRules...)
	avoid = append(avoid, opts.VoiceProfile.AvoidedWords...)
	sys := fmt.Sprintf(
		"Rewrite ONLY this single line in plain human engineering prose. Preserve every factual detail and number verbatim. Target avg sentence length %.1f words (stddev %.1f), contraction rate %.2f. Avoid: %s. Write in correct spelling and grammar — match the candidate's tone, never imitate their typos or grammatical mistakes.",
		opts.VoiceProfile.AvgSentenceLen,
		opts.VoiceProfile.LenStdDev,
		opts.VoiceProfile.ContractionRate,
		strings.Join(avoid, "; "),
	)
	resp, err := opts.Router.Generate(ctx, provider.GenerateRequest{
		Tier:      domain.TierNano,
		System:    sys,
		Prompt:    line,
		MaxTokens: 120,
	})
	if err != nil {
		return "", false
	}
	candidate := strings.TrimSpace(resp.Text)
	if len(candidate) >= 2 && candidate[0] == '"' && candidate[len(candidate)-1] == '"' {
		candidate = strings.TrimSpace(candidate[1 : len(candidate)-1])
	}
	if candidate == "" || strings.Contains(candidate, "\n") {
		return "", false
	}
	return validateAIRewrite(line, candidate, prevErrors, opts)
}

func validateAIRewrite(origLine, candidate string, prevErrors int, opts Options) (string, bool) {
	if !sameNumericTokens(origLine, candidate) {
		return "", false
	}
	lowerCand := strings.ToLower(candidate)
	for _, nc := range opts.NeverClaims {
		if strings.EqualFold(nc.Severity, "warn") {
			continue
		}
		pat := strings.ToLower(strings.TrimSpace(nc.PatternOrConcept))
		if pat != "" && strings.Contains(lowerCand, pat) {
			return "", false
		}
	}
	cleaned := applyDeterministicRewrites(candidate)
	post := Inspect(cleaned, Options{
		SanitizeUnicode: opts.SanitizeUnicode,
		BannedPhrases:   opts.BannedPhrases,
		LearnedTells:    opts.LearnedTells,
		VoiceProfile:    opts.VoiceProfile,
	})
	postErrs := countBlockingFindings(post.Findings)
	if prevErrors > 0 && postErrs >= prevErrors {
		return "", false
	}
	if prevErrors == 0 && postErrs > 0 {
		return "", false
	}
	return cleaned, true
}

func countBlockingFindings(findings []Finding) int {
	n := 0
	for _, f := range findings {
		if f.Sev == SeverityError {
			n++
		}
	}
	return n
}

func sameNumericTokens(a, b string) bool {
	counts := func(s string) map[string]int {
		m := make(map[string]int)
		for _, tok := range rewriteNumTokenRE.FindAllString(strings.ToLower(s), -1) {
			norm := strings.ReplaceAll(strings.ReplaceAll(tok, ",", ""), " ", "")
			m[norm]++
		}
		return m
	}
	ma, mb := counts(a), counts(b)
	if len(ma) != len(mb) {
		return false
	}
	for k, v := range ma {
		if mb[k] != v {
			return false
		}
	}
	return true
}
