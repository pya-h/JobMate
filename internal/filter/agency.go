package filter

import (
	"regexp"
	"strings"

	"github.com/pya-h/JobMate/internal/domain"
)

var (
	agencyPhraseRE  = regexp.MustCompile(`(?i)\b(?:confidential client|on behalf of our client|end client|one of our clients|leading client|our partner client|our client is (?:seeking|looking|hiring))\b`)
	defaultAgencies = []string{
		"robert half", "randstad", "hays", "adecco", "manpower", "teksystems",
		"insight global", "kforce", "cybercoders", "michael page", "nigel frank",
		"harvey nash", "motion recruitment", "jefferson frank", "toptal", "turing",
		"andela", "bairesdev", "crossover",
	}
)

// DetectStaffingAgency tags third-party recruiters and staffing agencies via
// phrase cues and known agency names (extensible from registry packs).
func DetectStaffingAgency(job domain.NormalizedJob, extraAgencies []string) bool {
	comp := strings.ToLower(strings.TrimSpace(job.Company))
	for _, ag := range defaultAgencies {
		if matchAgencyName(comp, ag) {
			return true
		}
	}
	for _, ag := range extraAgencies {
		if matchAgencyName(comp, ag) {
			return true
		}
	}
	return agencyPhraseRE.MatchString(job.RawDescription)
}

func matchAgencyName(companyLower, agency string) bool {
	a := strings.ToLower(strings.TrimSpace(agency))
	if a == "" || companyLower == "" {
		return false
	}
	if companyLower == a {
		return true
	}
	re, err := regexp.Compile(`\b` + regexp.QuoteMeta(a) + `\b`)
	if err != nil {
		return false
	}
	// Avoid false positives such as "Turing Labs" or "Crossover Health" for ambiguous single words.
	if a == "turing" && (strings.Contains(companyLower, "turing labs") || strings.Contains(companyLower, "alan turing")) {
		return false
	}
	if a == "crossover" && strings.Contains(companyLower, "crossover health") {
		return false
	}
	return re.MatchString(companyLower)
}
