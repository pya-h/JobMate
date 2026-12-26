package qa

import (
	"regexp"
	"strings"

	"github.com/pya-h/JobMate/internal/domain"
)

var placeholderRE = regexp.MustCompile(`\{\{[^}]+\}\}|\[COMPANY\]|\[ROLE\]|<COMPANY>|<ROLE>`)

// VerifyNoCompanyLeaks ensures no other tracked company name or unrendered
// template placeholder leaks into this role's deliverables.
func VerifyNoCompanyLeaks(text, targetCompany string, kb domain.CompiledKB, otherCompanies []string) []Issue {
	var issues []Issue
	if m := placeholderRE.FindString(text); m != "" {
		issues = append(issues, Issue{
			Code:    "TEMPLATE_PLACEHOLDER",
			Doc:     "bundle",
			Snippet: m,
			Message: "unrendered template placeholder left in output",
			Sev:     SeverityError,
		})
	}
	if len(otherCompanies) == 0 {
		return issues
	}

	allowed := make(map[string]struct{})
	if t := strings.ToLower(strings.TrimSpace(targetCompany)); t != "" {
		allowed[t] = struct{}{}
	}
	for _, e := range kb.Experiences {
		if c := strings.ToLower(strings.TrimSpace(e.Company)); c != "" {
			allowed[c] = struct{}{}
		}
	}
	for _, p := range kb.Projects {
		if n := strings.ToLower(strings.TrimSpace(p.Name)); n != "" {
			allowed[n] = struct{}{}
		}
	}
	for _, pp := range kb.ProudProjects {
		if n := strings.ToLower(strings.TrimSpace(pp.Title)); n != "" {
			allowed[n] = struct{}{}
		}
	}

	lower := strings.ToLower(text)
	for _, other := range otherCompanies {
		c := strings.ToLower(strings.TrimSpace(other))
		if len(c) < 3 {
			continue
		}
		if _, ok := allowed[c]; ok {
			continue
		}
		re, err := regexp.Compile(`\b` + regexp.QuoteMeta(c) + `\b`)
		if err != nil {
			continue
		}
		if re.MatchString(lower) {
			issues = append(issues, Issue{
				Code:    "CROSS_COMPANY_LEAK",
				Doc:     "bundle",
				Snippet: other,
				Message: "other batch company leaked into deliverables: " + other,
				Sev:     SeverityError,
			})
		}
	}
	return issues
}
