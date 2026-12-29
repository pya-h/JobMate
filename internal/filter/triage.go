package filter

import (
	"context"
	"strings"

	"github.com/pya-h/JobMate/internal/compute"
	"github.com/pya-h/JobMate/internal/domain"
	"github.com/pya-h/JobMate/internal/ports"
)

// TriageConfig holds user location, language, track, and cached-fact inputs
// for zero-token deterministic tri-state eligibility evaluation.
type TriageConfig struct {
	ResidenceCountry            string
	CitizenshipCountries        []string
	AllowedRegions              []string
	RequiresEOROrContractor     bool
	PrimaryTitles               []string
	PlanBTitles                 []string
	ExcludedTerms               []string
	AllowedWorkModes            []string
	TargetLanguages             []string
	FreshnessMaxDays            int
	DeepCountryRestrictionCheck bool
	ExtraAgencies               []string
}

// TriageInput bundles a posting with any previously cached company brief or
// country-dropdown canary result (never makes live network or LLM calls).
type TriageInput struct {
	Job                   domain.NormalizedJob
	DetectedLanguage      string
	FreshnessDays         float64
	CachedBrief           *domain.CompanyIntelBrief
	CachedCountryCanaryOK *bool
	CachedSponsorHits     []string
	Lexicon               *compute.LexiconBundle
}

// TriageResult carries the never-silent decision and exact evidence codes.
type TriageResult struct {
	Track               domain.Track
	HardFilterPassed    bool
	Disqualifiers       []string
	EligibilityStatus   domain.EligibilityStatus
	EligibilityNotes    []string
	RiskFlags           []string
	ScamFlags           []string
	AgencyFlag          bool
	SponsorRegistryHits []string
	AssessmentSignals   []string
	ExtractedSkills     []string
}

// EvaluateTriage runs deterministic filtering and tri-state
// geopolitical eligibility triage strictly from cached facts and lexicons.
func EvaluateTriage(ctx context.Context, in TriageInput, cfg TriageConfig, rdap *RDAPChecker) TriageResult {
	job := in.Job
	res := TriageResult{
		HardFilterPassed:    true,
		EligibilityStatus:   domain.EligibilityNeedsDeepResearch,
		SponsorRegistryHits: append([]string(nil), in.CachedSponsorHits...),
	}
	lex := in.Lexicon
	if lex == nil {
		lex = compute.DefaultLexiconBundle()
	}

	fullText := strings.TrimSpace(job.Title + "\n" + job.LocationRaw + "\n" + job.RawDescription)
	lowerTitle := strings.ToLower(job.Title)
	lowerFull := strings.ToLower(fullText)

	res.ExtractedSkills = uniqueSlice(append(lex.ExtractSkills(fullText), job.RequiredSkills...))

	// 1. Track classification (primary vs plan_b vs rejected).
	res.Track = classifyTrack(lowerTitle, cfg.PrimaryTitles, cfg.PlanBTitles)

	// 2. Excluded terms (user config).
	for _, term := range cfg.ExcludedTerms {
		t := strings.ToLower(strings.TrimSpace(term))
		if t != "" && strings.Contains(lowerTitle, t) {
			res.HardFilterPassed = false
			res.Disqualifiers = append(res.Disqualifiers, "excluded_term:"+t)
		}
	}

	// 2b. Freshness max days check (when configured).
	if cfg.FreshnessMaxDays > 0 && in.FreshnessDays > float64(cfg.FreshnessMaxDays) {
		res.HardFilterPassed = false
		res.Disqualifiers = appendUnique(res.Disqualifiers, "stale_posting")
	}

	// 3. Language check (when user specifies target languages, default ["en"]).
	if len(cfg.TargetLanguages) > 0 && in.DetectedLanguage != "" && in.DetectedLanguage != "und" {
		if !containsFold(cfg.TargetLanguages, in.DetectedLanguage) {
			res.HardFilterPassed = false
			res.Disqualifiers = append(res.Disqualifiers, "language_mismatch:"+in.DetectedLanguage)
		}
	}

	// 4. Work mode filter.
	if len(cfg.AllowedWorkModes) > 0 && job.WorkMode != "" {
		if !containsFold(cfg.AllowedWorkModes, job.WorkMode) {
			res.HardFilterPassed = false
			res.Disqualifiers = append(res.Disqualifiers, "work_mode:"+job.WorkMode)
		}
	}

	// 5. Lexicon checks: hard disqualifiers (user-independent), positive remote/EOR, geo/assessment.
	disqHits := lex.MatchSignals(fullText, compute.LexiconDisqualifier)
	for _, h := range disqHits {
		if disqualifierExemptForUser(h.Term, cfg) {
			continue
		}
		res.HardFilterPassed = false
		res.Disqualifiers = appendUnique(res.Disqualifiers, "disqualifier:"+h.Term)
	}
	remHits := lex.MatchSignals(fullText, compute.LexiconRemoteEOR)
	geoHits := lex.MatchSignals(fullText, compute.LexiconGeoAssess)
	hasGeoCaution := false
	for _, h := range geoHits {
		if strings.HasPrefix(h.Term, "assessment_") {
			res.AssessmentSignals = appendUnique(res.AssessmentSignals, strings.TrimPrefix(h.Term, "assessment_"))
		} else {
			hasGeoCaution = true
			res.RiskFlags = appendUnique(res.RiskFlags, "geo:"+h.Term)
		}
	}

	// 6. Scam & agency detectors.
	res.ScamFlags = DetectScamFlags(ctx, job, rdap)
	if len(res.ScamFlags) > 0 {
		res.RiskFlags = appendUnique(res.RiskFlags, "scam_signals")
	}
	res.AgencyFlag = DetectStaffingAgency(job, cfg.ExtraAgencies)
	if res.AgencyFlag {
		res.RiskFlags = appendUnique(res.RiskFlags, "staffing_agency")
	}

	// 7. Tri-state geopolitical & eligibility decision (cached facts only).
	res.Disqualifiers = uniqueSlice(res.Disqualifiers)
	switch {
	case in.CachedCountryCanaryOK != nil && !*in.CachedCountryCanaryOK:
		res.HardFilterPassed = false
		res.EligibilityStatus = domain.EligibilityIneligible
		res.Disqualifiers = appendUnique(res.Disqualifiers, "cached_country_canary_excluded")
		res.EligibilityNotes = append(res.EligibilityNotes, "cached pre-apply country dropdown excluded residence country")

	case !res.HardFilterPassed:
		res.EligibilityStatus = domain.EligibilityIneligible
		res.EligibilityNotes = append(res.EligibilityNotes, "failed deterministic hard filter(s)")

	case in.CachedBrief != nil && (strings.EqualFold(in.CachedBrief.USEUNexusRisk, "high") || strings.EqualFold(in.CachedBrief.USEUNexusRisk, "ineligible")):
		res.HardFilterPassed = false
		res.EligibilityStatus = domain.EligibilityIneligible
		if in.CachedBrief.HiringModelEvidence == domain.HiringModelEntityOnly {
			res.Disqualifiers = appendUnique(res.Disqualifiers, "cached_brief_entity_only_high_nexus")
			res.EligibilityNotes = append(res.EligibilityNotes, "cached company brief confirmed entity-only hiring with high jurisdiction risk")
		} else {
			res.Disqualifiers = appendUnique(res.Disqualifiers, "cached_brief_high_jurisdiction_risk")
			res.EligibilityNotes = append(res.EligibilityNotes, "cached company brief confirmed high jurisdiction/sanctions risk")
		}

	case in.CachedBrief != nil && strings.EqualFold(in.CachedBrief.USEUNexusRisk, "review_required"):
		res.EligibilityStatus = domain.EligibilityNeedsDeepResearch
		res.EligibilityNotes = append(res.EligibilityNotes, "cached company brief flags jurisdiction review required")

	case in.CachedBrief != nil && in.CachedBrief.HiringModelEvidence == domain.HiringModelEntityOnly && cfg.RequiresEOROrContractor:
		res.EligibilityStatus = domain.EligibilityNeedsDeepResearch
		res.RiskFlags = appendUnique(res.RiskFlags, "entity_only_hiring")
		res.EligibilityNotes = append(res.EligibilityNotes, "cached company brief reports entity-only hiring while EOR/contractor is required")

	case in.CachedBrief != nil && (in.CachedBrief.HiringModelEvidence == domain.HiringModelEOR || in.CachedBrief.HiringModelEvidence == domain.HiringModelB2BContractor) && !hasGeoCaution:
		res.EligibilityStatus = domain.EligibilityEligible
		res.EligibilityNotes = append(res.EligibilityNotes, "cached company brief confirmed EOR/B2B contractor model")

	case hasStrongWorldwideSignal(remHits) && !hasGeoCaution:
		if cfg.DeepCountryRestrictionCheck && isAmbiguousLocation(job.LocationRaw, lowerFull, cfg.AllowedRegions) {
			res.EligibilityStatus = domain.EligibilityNeedsDeepResearch
			res.EligibilityNotes = append(res.EligibilityNotes, "worldwide cue present alongside regional ambiguity; verify jurisdiction")
		} else {
			res.EligibilityStatus = domain.EligibilityEligible
			res.EligibilityNotes = append(res.EligibilityNotes, "explicit worldwide/EOR/B2B signal without conflict")
		}

	case hasGeoCaution || isAmbiguousLocation(job.LocationRaw, lowerFull, cfg.AllowedRegions) || cfg.DeepCountryRestrictionCheck:
		res.EligibilityStatus = domain.EligibilityNeedsDeepResearch
		if hasGeoCaution {
			res.EligibilityNotes = append(res.EligibilityNotes, "sanctions/export-control cue requires deep OSINT research")
		} else {
			res.EligibilityNotes = append(res.EligibilityNotes, "location/contractor eligibility requires deep eligibility verification")
		}

	default:
		res.EligibilityStatus = domain.EligibilityEligible
		res.EligibilityNotes = append(res.EligibilityNotes, "no exclusion or ambiguity signals detected")
	}

	return res
}

func classifyTrack(lowerTitle string, primary, planB []string) domain.Track {
	if len(primary) == 0 && len(planB) == 0 {
		return domain.TrackPrimary
	}
	for _, p := range primary {
		pt := strings.ToLower(strings.TrimSpace(p))
		if pt != "" && strings.Contains(lowerTitle, pt) {
			return domain.TrackPrimary
		}
	}
	for _, b := range planB {
		bt := strings.ToLower(strings.TrimSpace(b))
		if bt != "" && strings.Contains(lowerTitle, bt) {
			return domain.TrackPlanB
		}
	}
	return domain.TrackRejected
}

func hasStrongWorldwideSignal(hits []ports.LexiconMatch) bool {
	for _, h := range hits {
		if h.Term == "worldwide" || h.Term == "eor" || h.Term == "contractor" || strings.HasPrefix(h.Term, "eor:") {
			return true
		}
	}
	return false
}

// isAmbiguousLocation checks cues such as "EMEA", "global", "remote (anywhere)",
// or Web3/OSS companies that commonly differ on sanctions/contractor handling.
// Explicit "Worldwide" / "Remote - Worldwide" locations (and user-allowed regions)
// are not treated as ambiguous here when there is no geo-caution flag.
func isAmbiguousLocation(locRaw, lowerFull string, allowedRegions []string) bool {
	loc := strings.ToLower(strings.TrimSpace(locRaw))
	for _, allowed := range allowedRegions {
		a := strings.ToLower(strings.TrimSpace(allowed))
		if a != "" && strings.Contains(loc, a) {
			return false
		}
	}
	if strings.Contains(loc, "worldwide") || strings.Contains(loc, "anywhere") {
		return false
	}
	for _, cue := range []string{"emea", "global", "international", "apac", "latam", "europe", "distributed"} {
		if strings.Contains(loc, cue) {
			return true
		}
	}
	for _, cue := range []string{"web3", "crypto", "blockchain", "open source", "open-source", "oss"} {
		if strings.Contains(lowerFull, cue) {
			return true
		}
	}
	return false
}

func containsFold(list []string, target string) bool {
	t := strings.ToLower(strings.TrimSpace(target))
	for _, item := range list {
		if strings.ToLower(strings.TrimSpace(item)) == t {
			return true
		}
	}
	return false
}

func appendUnique(dst []string, val string) []string {
	for _, existing := range dst {
		if existing == val {
			return dst
		}
	}
	return append(dst, val)
}

var euCountries = map[string]struct{}{
	"austria": {}, "belgium": {}, "bulgaria": {}, "croatia": {}, "cyprus": {}, "czechia": {},
	"czech republic": {}, "denmark": {}, "estonia": {}, "finland": {}, "france": {}, "germany": {},
	"greece": {}, "hungary": {}, "ireland": {}, "italy": {}, "latvia": {}, "lithuania": {},
	"luxembourg": {}, "malta": {}, "netherlands": {}, "poland": {}, "portugal": {}, "romania": {},
	"slovakia": {}, "slovenia": {}, "spain": {}, "sweden": {}, "eu": {}, "european union": {},
}

func isUSCountry(s string) bool {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "us", "usa", "u.s.", "u.s.a.", "united states", "united states of america":
		return true
	default:
		return false
	}
}

func disqualifierExemptForUser(term string, cfg TriageConfig) bool {
	switch term {
	case "us_citizens_only":
		for _, c := range cfg.CitizenshipCountries {
			if isUSCountry(c) {
				return true
			}
		}
	case "must_reside_us":
		if isUSCountry(cfg.ResidenceCountry) {
			return true
		}
	case "eu_citizens_only":
		for _, c := range cfg.CitizenshipCountries {
			if _, ok := euCountries[strings.ToLower(strings.TrimSpace(c))]; ok {
				return true
			}
		}
	case "onsite_required":
		if containsFold(cfg.AllowedWorkModes, "onsite") {
			return true
		}
	case "no_contractors":
		if !cfg.RequiresEOROrContractor && isUSCountry(cfg.ResidenceCountry) {
			return true
		}
	}
	return false
}

func uniqueSlice(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	var out []string
	for _, s := range in {
		out = appendUnique(out, s)
	}
	return out
}
