package qa

import (
	"strings"

	"github.com/pya-h/JobMate/internal/compute"
	"github.com/pya-h/JobMate/internal/domain"
)

// VerifyNeverClaims scans text against CompiledKB.NeverClaims via Aho-Corasick
// with word-boundary guards on single-word concepts.
func VerifyNeverClaims(text string, claims []domain.NeverClaim, docName string) []Issue {
	if strings.TrimSpace(text) == "" || len(claims) == 0 {
		return nil
	}
	patterns := make([]compute.Pattern, 0, len(claims))
	reasons := make(map[string]domain.NeverClaim, len(claims))
	for _, nc := range claims {
		p := strings.TrimSpace(nc.PatternOrConcept)
		if p == "" {
			continue
		}
		id := nc.ID
		if id == "" {
			id = strings.ToLower(p)
		}
		reasons[id] = nc
		patterns = append(patterns, compute.Pattern{
			ID:           id,
			Phrase:       p,
			Kind:         "never_claim",
			WordBoundary: !strings.Contains(p, " "),
		})
	}
	if len(patterns) == 0 {
		return nil
	}

	auto := compute.NewAutomaton(patterns)
	matches := auto.FindAll(text)
	issues := make([]Issue, 0, len(matches))
	seen := make(map[string]struct{})
	for _, m := range matches {
		if _, dup := seen[m.PatternID]; dup {
			continue
		}
		seen[m.PatternID] = struct{}{}
		nc := reasons[m.PatternID]
		sev := SeverityError
		if strings.EqualFold(nc.Severity, "warn") {
			sev = SeverityWarn
		}
		msg := "matches never-claim rule: " + nc.PatternOrConcept
		if nc.Reason != "" {
			msg += " (" + nc.Reason + ")"
		}
		issues = append(issues, Issue{
			Code:    "NEVER_CLAIM",
			Doc:     docName,
			Snippet: text[m.Start:m.End],
			Message: msg,
			Sev:     sev,
		})
	}
	return issues
}
