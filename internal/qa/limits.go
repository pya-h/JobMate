package qa

import (
	"fmt"
	"strings"

	"github.com/rivo/uniseg"

	"github.com/pya-h/JobMate/internal/domain"
)

// CheckLimits counts Unicode grapheme clusters (including spaces) and words
// against optional character/word limits.
func CheckLimits(docName, label, answer string, maxChars, maxWords int) []Issue {
	var issues []Issue
	if maxChars > 0 {
		chars := uniseg.GraphemeClusterCount(answer)
		if chars > maxChars {
			issues = append(issues, Issue{
				Code:    "MAX_CHARS_EXCEEDED",
				Doc:     docName,
				Snippet: label,
				Message: fmt.Sprintf("answer has %d chars, limit is %d", chars, maxChars),
				Sev:     SeverityError,
			})
		}
	}
	if maxWords > 0 {
		words := len(strings.Fields(answer))
		if words > maxWords {
			issues = append(issues, Issue{
				Code:    "MAX_WORDS_EXCEEDED",
				Doc:     docName,
				Snippet: label,
				Message: fmt.Sprintf("answer has %d words, limit is %d", words, maxWords),
				Sev:     SeverityError,
			})
		}
	}
	return issues
}

func CheckFormLimits(form *domain.CapturedFormSchema, _ string) []Issue {
	if form == nil {
		return nil
	}
	var issues []Issue
	for _, f := range form.Fields {
		if f.SuggestedValue == "" || (f.MaxChars <= 0 && f.MaxWords <= 0) {
			continue
		}
		issues = append(issues, CheckLimits("application-answers.md", f.Label, f.SuggestedValue, f.MaxChars, f.MaxWords)...)
	}
	return issues
}
