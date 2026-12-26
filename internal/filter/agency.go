package filter

import (
	"regexp"
	"strings"

	"github.com/pya-h/JobMate/internal/domain"
)

var (
	agencyPhraseRE  = regexp.MustCompile(`(?i)\b(?:our client|confidential client|on behalf of our client|end client|one of our clients|leading client|our partner client)\b`)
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
		if ag != "" && strings.Contains(comp, ag) {
			return true
		}
	}
	for _, ag := range extraAgencies {
		a := strings.ToLower(strings.TrimSpace(ag))
		if a != "" && strings.Contains(comp, a) {
			return true
		}
	}
	return agencyPhraseRE.MatchString(job.RawDescription)
}
