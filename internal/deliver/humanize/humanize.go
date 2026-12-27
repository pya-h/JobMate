// Package humanize implements the 4-layer human-voice pipeline:
// Unicode sanitization, Aho-Corasick cliché and cadence detection,
// VoiceProfile-guided surgical 1-sentence rewrites, and edit-diff learning.
package humanize

import (
	"context"
	"strings"

	"github.com/pya-h/JobMate/internal/ai/router"
	"github.com/pya-h/JobMate/internal/domain"
	"github.com/pya-h/JobMate/internal/ports"
)

type Severity string

const (
	SeverityError Severity = "error"
	SeverityWarn  Severity = "warn"
)

type Finding struct {
	Layer   int      `json:"layer"`
	RuleID  string   `json:"rule_id"`
	Snippet string   `json:"snippet"`
	Message string   `json:"message"`
	Sev     Severity `json:"severity"`
}

type Report struct {
	CleanedText string    `json:"cleaned_text"`
	Findings    []Finding `json:"findings,omitempty"`
	Fixes       int       `json:"fixes"`
	Burstiness  float64   `json:"burstiness"`
}

type Options struct {
	Disabled          bool
	SanitizeUnicode   bool
	EnforceBurstiness bool
	BannedPhrases     []string
	LearnedTells      []ports.LearnedAITell
	NeverClaims       []domain.NeverClaim
	VoiceProfile      domain.VoiceProfile
	Router            *router.Router
	NegativeRules     []string
}

// Inspect runs read-only Layer 1 and Layer 2 checks without mutating text.
func Inspect(text string, opts Options) Report {
	if opts.Disabled {
		return Report{CleanedText: text}
	}
	var l1Findings []Finding
	if opts.SanitizeUnicode {
		_, l1Findings = SanitizeLayer1(text)
	}
	l2Findings, burst := AnalyzeLayer2(text, opts)
	all := make([]Finding, 0, len(l1Findings)+len(l2Findings))
	all = append(all, l1Findings...)
	all = append(all, l2Findings...)
	return Report{
		CleanedText: text,
		Findings:    all,
		Burstiness:  burst,
	}
}

// Run executes Layers 1, 2, and 3 (surgical 1-line fixes on flagged lines only),
// returning the cleaned text and any remaining unresolved findings.
func Run(ctx context.Context, text string, opts Options) Report {
	if opts.Disabled {
		return Report{CleanedText: text}
	}
	cur := text
	fixes := 0

	if opts.SanitizeUnicode {
		sanitized, l1 := SanitizeLayer1(cur)
		if sanitized != cur {
			fixes += len(l1)
			cur = sanitized
		}
	}

	l2, _ := AnalyzeLayer2(cur, opts)
	if len(l2) > 0 {
		rewritten, n := RewriteLayer3(ctx, cur, l2, opts)
		if rewritten != cur {
			fixes += n
			cur = rewritten
			if opts.SanitizeUnicode {
				cur, _ = SanitizeLayer1(cur)
			}
		}
	}

	postL1 := []Finding(nil)
	if opts.SanitizeUnicode {
		_, postL1 = SanitizeLayer1(cur)
	}
	postL2, burst := AnalyzeLayer2(cur, opts)
	remaining := make([]Finding, 0, len(postL1)+len(postL2))
	remaining = append(remaining, postL1...)
	remaining = append(remaining, postL2...)

	return Report{
		CleanedText: strings.TrimSpace(cur),
		Findings:    remaining,
		Fixes:       fixes,
		Burstiness:  burst,
	}
}

// HasBlockingFindings reports whether any Layer 1 or banned-phrase finding remains.
func (r Report) HasBlockingFindings() bool {
	for _, f := range r.Findings {
		if f.Sev == SeverityError {
			return true
		}
	}
	return false
}
