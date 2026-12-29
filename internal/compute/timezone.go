package compute

import (
	"regexp"
	"strings"
)

var (
	reTZOffset   = regexp.MustCompile(`(?i)\b(?:UTC|GMT)\s*([+-]\s*\d{1,2}(?::\d{2})?(?:\s*(?:-|to|–)\s*(?:UTC|GMT)?\s*[+-]?\d{1,2}(?::\d{2})?)?)`)
	reTZAbbrev   = regexp.MustCompile(`\b(EST|EDT|CST|CDT|MST|MDT|PST|PDT|CET|CEST|EET|EEST|BST|IST|IRST|JST|AEST)\b`)
	reTZRegionRE = regexp.MustCompile(`(?i)\b(EMEA|Americas|Europe|APAC|EU\s+time\s*zone|US\s+time\s*zone|European\s+time\s*zone|North\s+America(?:n)?\s+time\s*zone)\b`)
)

// ExtractTimezoneBounds extracts the strongest deterministic timezone hint from
// a job's location label and description without calling any LLM.
func ExtractTimezoneBounds(locationRaw, desc string) string {
	for _, src := range []string{locationRaw, desc} {
		if strings.TrimSpace(src) == "" {
			continue
		}
		if m := reTZOffset.FindString(src); m != "" {
			return strings.TrimSpace(strings.Join(strings.Fields(m), " "))
		}
		if m := reTZAbbrev.FindString(src); m != "" {
			return strings.ToUpper(strings.TrimSpace(m))
		}
		if m := reTZRegionRE.FindString(src); m != "" {
			return strings.TrimSpace(m)
		}
	}
	return ""
}
