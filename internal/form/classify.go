package form

import (
	"context"
	"fmt"
	"math"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/pya-h/JobMate/internal/domain"
	"github.com/pya-h/JobMate/internal/ports"
)

const (
	// JaroWinklerThreshold balances ISO alias matching against false positives.
	JaroWinklerThreshold = 0.88
)

var (
	reYearsSkill      = regexp.MustCompile(`(?i)years? of (?:experience|exp).{0,25}\b(go|golang|rust|python|typescript|javascript|react|node|postgres|postgresql|kubernetes|docker|aws|java|c\+\+)\b`)
	reWordTokens      = regexp.MustCompile(`[a-z0-9]+`)
	reProudPrompt     = regexp.MustCompile(`(?i)proud(?:est)? project|project you(?:'re| are) (?:most )?proud|favorite project|significant project|best project|project highlight`)
	reProblemPrompt   = regexp.MustCompile(`(?i)difficult (?:technical |engineering )?problem|hardest (?:bug|problem)|complex (?:problem|challenge|bug)|challenging (?:bug|problem|incident)|production incident|technical challenge|solved a (?:hard|complex|difficult)`)
	reOwnWordsConsent = regexp.MustCompile(`(?i)own words|without.{0,12}ai|solely by you|original work`)
	reEEORace         = regexp.MustCompile(`(?i)\brace(?:\s*/\s*ethnicity)?\b`)
	reRestrictedOpt   = regexp.MustCompile(`(?i)\b(?:only|excluding|except|not eligible|restricted|sanctioned|ofac)\b`)
)

var countryAliases = map[string][]string{
	"afghanistan":                          {"af", "afg"},
	"albania":                              {"al", "alb"},
	"algeria":                              {"dz", "dza"},
	"argentina":                            {"ar", "arg"},
	"armenia":                              {"am", "arm"},
	"australia":                            {"au", "aus"},
	"austria":                              {"at", "aut", "osterreich", "österreich"},
	"azerbaijan":                           {"az", "aze"},
	"bahrain":                              {"bh", "bhr"},
	"bangladesh":                           {"bd", "bgd"},
	"belarus":                              {"by", "blr"},
	"belgium":                              {"be", "bel"},
	"bolivia":                              {"bo", "bol"},
	"bosnia and herzegovina":               {"ba", "bih", "bosnia"},
	"brazil":                               {"br", "bra", "brasil"},
	"bulgaria":                             {"bg", "bgr"},
	"cambodia":                             {"kh", "khm"},
	"cameroon":                             {"cm", "cmr"},
	"canada":                               {"ca", "can"},
	"chile":                                {"cl", "chl"},
	"china":                                {"cn", "chn", "prc"},
	"colombia":                             {"co", "col"},
	"congo":                                {"cg", "cog", "republic of the congo"},
	"costa rica":                           {"cr", "cri"},
	"croatia":                              {"hr", "hrv"},
	"cuba":                                 {"cu", "cub"},
	"cyprus":                               {"cy", "cyp"},
	"czechia":                              {"cz", "cze", "czech republic"},
	"democratic republic of the congo":     {"cd", "cod", "dr congo", "drc"},
	"denmark":                              {"dk", "dnk"},
	"dominica":                             {"dm", "dma"},
	"dominican republic":                   {"do", "dom"},
	"ecuador":                              {"ec", "ecu"},
	"egypt":                                {"eg", "egy"},
	"equatorial guinea":                    {"gq", "gnq"},
	"estonia":                              {"ee", "est"},
	"ethiopia":                             {"et", "eth"},
	"finland":                              {"fi", "fin"},
	"france":                               {"fr", "fra"},
	"georgia":                              {"ge", "geo"},
	"germany":                              {"de", "deu", "federal republic of germany", "deutschland"},
	"ghana":                                {"gh", "gha"},
	"greece":                               {"gr", "grc"},
	"guinea":                               {"gn", "gin"},
	"guinea-bissau":                        {"gw", "gnb"},
	"hong kong":                            {"hk", "hkg"},
	"hungary":                              {"hu", "hun"},
	"iceland":                              {"is", "isl"},
	"india":                                {"in", "ind"},
	"indonesia":                            {"id", "idn"},
	"iran":                                 {"ir", "irn", "islamic republic of iran", "iran, islamic republic of", "persia"},
	"iraq":                                 {"iq", "irq", "republic of iraq"},
	"ireland":                              {"ie", "irl"},
	"northern ireland":                     {"northern ireland"},
	"israel":                               {"il", "isr"},
	"italy":                                {"it", "ita"},
	"japan":                                {"jp", "jpn"},
	"jordan":                               {"jo", "jor"},
	"kazakhstan":                           {"kz", "kaz"},
	"kenya":                                {"ke", "ken"},
	"kuwait":                               {"kw", "kwt"},
	"kyrgyzstan":                           {"kg", "kgz"},
	"latvia":                               {"lv", "lva"},
	"lebanon":                              {"lb", "lbn"},
	"libya":                                {"ly", "lby"},
	"lithuania":                            {"lt", "ltu"},
	"luxembourg":                           {"lu", "lux"},
	"malawi":                               {"mw", "mwi"},
	"malaysia":                             {"my", "mys"},
	"mali":                                 {"ml", "mli"},
	"malta":                                {"mt", "mlt"},
	"mexico":                               {"mx", "mex"},
	"moldova":                              {"md", "mda"},
	"montenegro":                           {"me", "mne"},
	"morocco":                              {"ma", "mar"},
	"nepal":                                {"np", "npl"},
	"netherlands":                          {"nl", "nld", "the netherlands", "holland"},
	"new zealand":                          {"nz", "nzl"},
	"niger":                                {"ne", "ner"},
	"nigeria":                              {"ng", "nga"},
	"north korea":                          {"kp", "prk", "democratic people's republic of korea", "dprk"},
	"north macedonia":                      {"mk", "mkd", "macedonia"},
	"norway":                               {"no", "nor"},
	"oman":                                 {"om", "omn"},
	"pakistan":                             {"pk", "pak"},
	"papua new guinea":                     {"pg", "png"},
	"peru":                                 {"pe", "per"},
	"philippines":                          {"ph", "phl"},
	"poland":                               {"pl", "pol"},
	"portugal":                             {"pt", "prt"},
	"qatar":                                {"qa", "qat"},
	"romania":                              {"ro", "rou"},
	"russia":                               {"ru", "rus", "russian federation"},
	"saudi arabia":                         {"sa", "sau"},
	"serbia":                               {"rs", "srb"},
	"singapore":                            {"sg", "sgp"},
	"slovakia":                             {"sk", "svk", "slovak republic"},
	"slovenia":                             {"si", "svn"},
	"somalia":                              {"so", "som"},
	"south africa":                         {"za", "zaf"},
	"south korea":                          {"kr", "kor", "republic of korea"},
	"south sudan":                          {"ss", "ssd"},
	"spain":                                {"es", "esp"},
	"sri lanka":                            {"lk", "lka"},
	"sudan":                                {"sd", "sdn"},
	"sweden":                               {"se", "swe"},
	"switzerland":                          {"ch", "che"},
	"syria":                                {"sy", "syr", "syrian arab republic"},
	"taiwan":                               {"tw", "twn"},
	"thailand":                             {"th", "tha"},
	"tunisia":                              {"tn", "tun"},
	"turkey":                               {"tr", "tur", "turkiye", "türkiye"},
	"uae":                                  {"ae", "are", "united arab emirates"},
	"ukraine":                              {"ua", "ukr"},
	"united kingdom":                       {"uk", "gb", "gbr", "great britain", "england", "britain"},
	"united states":                        {"us", "usa", "united states of america", "u.s.", "u.s.a."},
	"united states minor outlying islands": {"um", "umi"},
	"uruguay":                              {"uy", "ury"},
	"uzbekistan":                           {"uz", "uzb"},
	"venezuela":                            {"ve", "ven"},
	"vietnam":                              {"vn", "vnm", "viet nam"},
	"yemen":                                {"ye", "yem"},
	"zimbabwe":                             {"zw", "zwe"},
}

var reParenCode = regexp.MustCompile(`\s*\(([^)]+)\)\s*$`)

var countryFallbacks = []string{
	"other", "worldwide", "international", "not listed", "anywhere", "global", "remote - global", "all countries",
}

// ClassifyOptions provides KB facts, optional memory store, and answer policies.
type ClassifyOptions struct {
	KB                domain.CompiledKB
	ProudProjects     []domain.ProudProject
	SolvedProblems    []domain.SolvedProblem
	MemoryStore       ports.Store
	UserID            int64
	SalarySuggestion  string
	HowDidYouHear     string
	EEOPolicy         string
	ResumePDFPath     string
	CoverLetterPath   string
	ResidenceOverride string
}

// AnswerMatch records provenance for a suggested answer.
type AnswerMatch struct {
	FieldID    string  `json:"field_id"`
	FieldLabel string  `json:"field_label"`
	Source     string  `json:"source"`
	SourceID   string  `json:"source_id,omitempty"`
	Confidence float64 `json:"confidence"`
}

// ClassifyAndSuggest classifies every captured field deterministically,
// evaluates the pre-apply country dropdown canary, locks own-words consent
// checkboxes unchecked, and grounds free-text answers from answer_bank,
// star_stories, proud_projects, solved_problems, and memory_entries.
func ClassifyAndSuggest(ctx context.Context, res *CaptureResult, opts ClassifyOptions) []AnswerMatch {
	if res == nil {
		return nil
	}
	kb := opts.KB
	proud := opts.ProudProjects
	if len(proud) == 0 {
		proud = kb.ProudProjects
	}
	solved := opts.SolvedProblems
	if len(solved) == 0 {
		solved = kb.SolvedProblems
	}
	residence := strings.TrimSpace(opts.ResidenceOverride)
	if residence == "" {
		residence = strings.TrimSpace(kb.Identity.ResidenceCountry)
	}

	var matches []AnswerMatch
	for i := range res.Schema.Fields {
		f := &res.Schema.Fields[i]
		text := strings.ToLower(strings.TrimSpace(f.Label + " " + f.Name))

		// Consent gates (always check own-words lock first).
		if f.InputType == "checkbox" && (reOwnWordsConsent.MatchString(text) ||
			(res.Schema.HasOwnWordsClause && (strings.Contains(text, "attest") || strings.Contains(text, "certify") || strings.Contains(text, "confirm") || strings.Contains(text, "i agree")))) {
			f.Classification = domain.FieldConsentGate
			f.MappedKBKey = "own_words_attestation"
			f.SuggestedValue = "false"
			f.RequiresUserRewrite = true
			f.Confidence = 1.0
			continue
		}

		// File uploads.
		if f.InputType == "file" {
			f.Classification = domain.FieldFileUpload
			switch {
			case strings.Contains(text, "cover") || strings.Contains(text, "motivation letter"):
				f.MappedKBKey = "cover_letter_file"
				f.SuggestedValue = opts.CoverLetterPath
				res.Schema.HasCoverLetterInput = true
				f.Confidence = 0.96
			default:
				f.MappedKBKey = "resume_file"
				f.SuggestedValue = opts.ResumePDFPath
				f.Confidence = 0.96
			}
			continue
		}

		// Free-text prompts (textarea or long open-ended question).
		if isFreeTextField(*f, text) {
			f.Classification = domain.FieldFreeText
			if res.Schema.HasOwnWordsClause {
				f.RequiresUserRewrite = true
			}
			if res.Schema.HasAIDirectedInstruction {
				f.SuggestedValue = ""
				f.Confidence = 0
				continue
			}
			if am, val, ok := matchSmartAnswer(ctx, f.Label, kb, proud, solved, opts.MemoryStore, opts.UserID); ok {
				f.MappedKBKey = am.Source
				f.SuggestedValue = val
				f.Confidence = am.Confidence
				am.FieldID = f.ID
				am.FieldLabel = f.Label
				matches = append(matches, am)
			}
			continue
		}

		// Factual / selectable ontology mapping.
		f.Classification = domain.FieldFactualSelectable
		if mapFactualField(f, text, kb, residence, opts) {
			// Check pre-apply country dropdown canary.
			if f.MappedKBKey == "identity.residence_country" && len(f.Options) > 0 && residence != "" {
				matched, score, _ := MatchCountryOption(residence, f.Options)
				if matched != "" {
					f.SuggestedValue = matched
					f.Confidence = score
					// Never let a second dropdown erase a prior exclusion verdict.
					if res.Schema.CountryDropdownHasUsr == nil {
						has := true
						res.Schema.CountryDropdownHasUsr = &has
					}
				} else {
					missing := false
					res.Schema.CountryDropdownHasUsr = &missing
					f.SuggestedValue = ""
					f.Confidence = score
					if res.PrimaryBlocker == domain.BlockerNone {
						res.PrimaryBlocker = domain.BlockerCountryExcluded
						res.PrimaryBlockerNotes = fmt.Sprintf("residence country %q not found in dropdown (%d options)", residence, len(f.Options))
					}
				}
			} else if f.MappedKBKey == "identity.work_authorization_facts" && len(f.Options) > 0 {
				if opt, ok := matchWorkAuthOption(text, f.SuggestedValue, f.Options); ok {
					f.SuggestedValue = opt
					f.Confidence = 0.85
				} else {
					// Avoid suggesting a prose sentence when the field expects a dropdown choice.
					f.SuggestedValue = ""
				}
			} else if len(f.Options) > 0 && f.SuggestedValue != "" {
				if opt, score := BestOptionMatch(f.SuggestedValue, f.Options); opt != "" && score >= JaroWinklerThreshold {
					f.SuggestedValue = opt
					f.Confidence = score
				}
			}
		}
	}

	// If own-words is active, mark all FREE_TEXT fields for user rewrite.
	if res.Schema.HasOwnWordsClause {
		for i := range res.Schema.Fields {
			if res.Schema.Fields[i].Classification == domain.FieldFreeText {
				res.Schema.Fields[i].RequiresUserRewrite = true
			}
		}
	}
	return matches
}

func isFreeTextField(f domain.FormField, lowerLabel string) bool {
	if f.InputType == "textarea" {
		return true
	}
	if f.InputType == "text" && (reProudPrompt.MatchString(lowerLabel) || reProblemPrompt.MatchString(lowerLabel) ||
		strings.Contains(lowerLabel, "why do you want") || strings.Contains(lowerLabel, "why are you interested") ||
		strings.Contains(lowerLabel, "tell us about") || strings.Contains(lowerLabel, "describe a") ||
		strings.Contains(lowerLabel, "additional information")) {
		return true
	}
	return false
}

func mapFactualField(f *domain.FormField, text string, kb domain.CompiledKB, residence string, opts ClassifyOptions) bool {
	first, last := splitName(kb.Identity.FullName)
	switch {
	case strings.Contains(text, "first name") || strings.Contains(text, "first_name") || strings.Contains(text, "given name"):
		f.MappedKBKey, f.SuggestedValue, f.Confidence = "identity.first_name", first, 0.98
	case strings.Contains(text, "last name") || strings.Contains(text, "last_name") || strings.Contains(text, "family name") || strings.Contains(text, "surname"):
		f.MappedKBKey, f.SuggestedValue, f.Confidence = "identity.last_name", last, 0.98
	case strings.Contains(text, "full name") || ((text == "name" || strings.HasPrefix(text, "name ")) &&
		!strings.Contains(text, "employer") && !strings.Contains(text, "company") &&
		!strings.Contains(text, "organization") && !strings.Contains(text, "reference") &&
		!strings.Contains(text, "manager")):
		f.MappedKBKey, f.SuggestedValue, f.Confidence = "identity.full_name", kb.Identity.FullName, 0.95
	case (f.InputType == "email" || strings.Contains(text, "email") || strings.Contains(text, "e-mail")) &&
		!strings.Contains(text, "reference") && !strings.Contains(text, "manager") && !strings.Contains(text, "supervisor") && !strings.Contains(text, "emergency"):
		f.MappedKBKey, f.SuggestedValue, f.Confidence = "identity.email", kb.Identity.Email, 0.99
	case f.InputType == "tel" || strings.Contains(text, "phone") || strings.Contains(text, "mobile") || strings.Contains(text, "telephone") || strings.Contains(text, "whatsapp"):
		f.MappedKBKey, f.SuggestedValue, f.Confidence = "identity.phone", kb.Identity.Phone, 0.97
	case strings.Contains(text, "linkedin"):
		f.MappedKBKey, f.SuggestedValue, f.Confidence = "identity.links.linkedin", kb.Identity.Links.LinkedIn, 0.98
	case strings.Contains(text, "github") || strings.Contains(text, "git profile"):
		f.MappedKBKey, f.SuggestedValue, f.Confidence = "identity.links.github", kb.Identity.Links.GitHub, 0.98
	case strings.Contains(text, "portfolio") || strings.Contains(text, "personal site") || strings.Contains(text, "website"):
		val := kb.Identity.Links.Portfolio
		if val == "" {
			val = kb.Identity.Links.Website
		}
		f.MappedKBKey, f.SuggestedValue, f.Confidence = "identity.links.portfolio", val, 0.95
	// Evaluate sponsorship/work-auth/citizenship before residence country so
	// "require visa sponsorship in the country you are applying to?" never triggers the canary.
	case strings.Contains(text, "legally authorized") || strings.Contains(text, "work authorization") || strings.Contains(text, "require sponsorship") || strings.Contains(text, "visa sponsorship"):
		f.MappedKBKey = "identity.work_authorization_facts"
		if len(kb.Identity.WorkAuthorizationFacts) > 0 {
			f.SuggestedValue = kb.Identity.WorkAuthorizationFacts[0]
			f.Confidence = 0.8
		}
	case (strings.Contains(text, "country") &&
		!strings.Contains(text, "country code") &&
		!strings.Contains(text, "dial code") &&
		!strings.Contains(text, "phone code") &&
		!strings.Contains(text, "calling code") &&
		!strings.Contains(text, "citizenship") &&
		!strings.Contains(text, "country of birth") &&
		!strings.Contains(text, "tax") &&
		!strings.Contains(text, "employer") &&
		!strings.Contains(text, "applying to")) ||
		strings.Contains(text, "where are you located") ||
		strings.Contains(text, "location country"):
		f.MappedKBKey, f.SuggestedValue, f.Confidence = "identity.residence_country", residence, 0.93
	case strings.Contains(text, "timezone") || strings.Contains(text, "time zone") || strings.Contains(text, "utc offset"):
		f.MappedKBKey, f.SuggestedValue, f.Confidence = "identity.timezone", kb.Identity.Timezone, 0.94
	case strings.Contains(text, "notice period") || strings.Contains(text, "earliest start") || strings.Contains(text, "when can you start"):
		f.MappedKBKey, f.SuggestedValue, f.Confidence = "identity.notice_period", kb.Identity.NoticePeriod, 0.92
	case strings.Contains(text, "salary") || strings.Contains(text, "compensation") || strings.Contains(text, "expected pay") || strings.Contains(text, "hourly rate") || strings.Contains(text, "day rate"):
		f.MappedKBKey, f.SuggestedValue, f.Confidence = "compensation.suggestion", opts.SalarySuggestion, 0.85
	case strings.Contains(text, "how did you hear") || strings.Contains(text, "referral source"):
		f.MappedKBKey, f.SuggestedValue, f.Confidence = "answers.how_did_you_hear", formatHowDidYouHear(opts.HowDidYouHear), 0.85
	case strings.Contains(text, "gender") || (reEEORace.MatchString(text) && !strings.Contains(text, "race condition")) || strings.Contains(text, "ethnicity") || strings.Contains(text, "veteran") || strings.Contains(text, "disability"):
		f.MappedKBKey = "answers.eeo"
		if strings.EqualFold(opts.EEOPolicy, "decline") {
			f.SuggestedValue = "Decline to self-identify"
			f.Confidence = 0.9
		}
	case reYearsSkill.MatchString(text):
		m := reYearsSkill.FindStringSubmatch(text)
		if len(m) >= 2 {
			target := strings.ToLower(m[1])
			for _, sk := range kb.Skills {
				if strings.EqualFold(sk.CanonicalName, target) || containsLower(sk.Aliases, target) {
					f.MappedKBKey = "skills." + sk.CanonicalName
					if sk.YearsEstimate > 0 {
						f.SuggestedValue = strconv.FormatFloat(math.Round(sk.YearsEstimate*10)/10, 'f', -1, 64)
					}
					f.Confidence = 0.88
					return true
				}
			}
		}
		return false
	default:
		return false
	}
	return true
}

func matchSmartAnswer(
	ctx context.Context,
	label string,
	kb domain.CompiledKB,
	proud []domain.ProudProject,
	solved []domain.SolvedProblem,
	memStore ports.Store,
	userID int64,
) (AnswerMatch, string, bool) {
	// 1. Route proud-project questions directly to proud_projects.
	if reProudPrompt.MatchString(label) && len(proud) > 0 {
		best := selectBestProudProject(label, proud)
		text := formatProudProjectAnswer(best)
		return AnswerMatch{Source: "proud_projects", SourceID: best.ID, Confidence: 0.94}, text, true
	}

	// 2. Route complex-problem / hard-bug questions directly to solved_problems.
	if reProblemPrompt.MatchString(label) && len(solved) > 0 {
		best := selectBestSolvedProblem(label, solved)
		text := formatSolvedProblemAnswer(best)
		return AnswerMatch{Source: "solved_problems", SourceID: best.ID, Confidence: 0.94}, text, true
	}

	// 3. Search answer_bank by normalized token overlap.
	qToks := tokenSet(label)
	bestBankScore := 0.0
	var bestBank domain.AnswerBankEntry
	for _, entry := range kb.AnswerBank {
		score := overlapScore(qToks, tokenSet(entry.Question))
		if score > bestBankScore {
			bestBankScore = score
			bestBank = entry
		}
	}
	if bestBankScore >= 0.45 && strings.TrimSpace(bestBank.Answer) != "" {
		return AnswerMatch{Source: "answer_bank", SourceID: bestBank.ID, Confidence: bestBankScore}, bestBank.Answer, true
	}

	// 4. Search STAR stories.
	bestStarScore := 0.0
	var bestStar domain.STARStory
	for _, st := range kb.STARStories {
		corpus := st.Title + " " + strings.Join(st.SkillTags, " ") + " " + st.Situation
		score := overlapScore(qToks, tokenSet(corpus))
		if score > bestStarScore {
			bestStarScore = score
			bestStar = st
		}
	}
	if bestStarScore >= 0.40 && strings.TrimSpace(bestStar.Action) != "" {
		ans := fmt.Sprintf("%s %s %s", bestStar.Situation, bestStar.Action, bestStar.Result)
		return AnswerMatch{Source: "star_stories", SourceID: bestStar.ID, Confidence: bestStarScore}, strings.TrimSpace(ans), true
	}

	// 5. Query Postgres memory_entries tsvector index when connected.
	if memStore != nil && userID > 0 {
		if entries, err := memStore.SearchMemory(ctx, userID, "", label, 1); err == nil && len(entries) > 0 {
			if strings.TrimSpace(entries[0].Body) != "" {
				return AnswerMatch{Source: "memory_entries", SourceID: entries[0].ID, Confidence: 0.72}, entries[0].Body, true
			}
		}
	}

	return AnswerMatch{}, "", false
}

func selectBestProudProject(label string, items []domain.ProudProject) domain.ProudProject {
	qToks := tokenSet(label)
	bestIdx := 0
	bestScore := -1.0
	for i, p := range items {
		score := overlapScore(qToks, tokenSet(p.Title+" "+p.Summary+" "+strings.Join(p.Stack, " ")))
		if p.Status == domain.ItemConfirmed {
			score += 0.2
		}
		if score > bestScore {
			bestScore = score
			bestIdx = i
		}
	}
	return items[bestIdx]
}

func formatProudProjectAnswer(p domain.ProudProject) string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "%s: %s", p.Title, strings.TrimSpace(p.Summary))
	if len(p.Stack) > 0 {
		fmt.Fprintf(&sb, " Built with %s.", strings.Join(p.Stack, ", "))
	}
	if len(p.ArchitectureHighlights) > 0 {
		fmt.Fprintf(&sb, " Key decisions: %s.", strings.Join(p.ArchitectureHighlights, "; "))
	}
	if len(p.ImpactMetrics) > 0 {
		fmt.Fprintf(&sb, " Impact: %s.", strings.Join(p.ImpactMetrics, "; "))
	}
	if p.RepoURL != "" {
		fmt.Fprintf(&sb, " Repo: %s", p.RepoURL)
	}
	return strings.TrimSpace(sb.String())
}

func selectBestSolvedProblem(label string, items []domain.SolvedProblem) domain.SolvedProblem {
	qToks := tokenSet(label)
	bestIdx := 0
	bestScore := -1.0
	for i, p := range items {
		score := overlapScore(qToks, tokenSet(p.Title+" "+p.Symptom+" "+p.RootCause+" "+strings.Join(p.Tags, " ")))
		if p.Status == domain.ItemConfirmed {
			score += 0.2
		}
		if score > bestScore {
			bestScore = score
			bestIdx = i
		}
	}
	return items[bestIdx]
}

func formatSolvedProblemAnswer(p domain.SolvedProblem) string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "%s. Symptom: %s Root cause: %s Solution: %s",
		strings.TrimSpace(p.Title),
		strings.TrimSpace(p.Symptom),
		strings.TrimSpace(p.RootCause),
		strings.TrimSpace(p.SolutionAndTradeoffs),
	)
	if strings.TrimSpace(p.Impact) != "" {
		fmt.Fprintf(&sb, " Impact: %s", strings.TrimSpace(p.Impact))
	}
	if p.CommitURL != "" {
		fmt.Fprintf(&sb, " (%s)", p.CommitURL)
	}
	return strings.TrimSpace(sb.String())
}

// MatchCountryOption checks residence against dropdown options using canonical
// ISO-3166 names/aliases, word-bounded matching, and collision-safe Jaro-Winkler
// (>= 0.88) so distinct countries such as Iran/Iraq or Austria/Australia never collide.
func MatchCountryOption(residence string, options []string) (matched string, score float64, usedFallback bool) {
	targetCanon := canonicalCountry(residence)
	candidates := expandCountryAliases(residence)

	// Pass 1: exact match on whole option, stripped base name, or trailing parenthetical code.
	for _, opt := range options {
		clean := strings.TrimSpace(opt)
		if clean == "" || isPlaceholderOption(clean) {
			continue
		}
		low, base, code := parseCountryOption(clean)
		for _, c := range candidates {
			if low == c || base == c || (code != "" && code == c) {
				return clean, 1.0, false
			}
		}
	}

	// Pass 2: word-bounded phrase match for aliases >= 4 chars (prevents "oman" in "romania").
	bestOpt := ""
	bestScore := 0.0
	for _, opt := range options {
		clean := strings.TrimSpace(opt)
		if clean == "" || isPlaceholderOption(clean) {
			continue
		}
		low, base, _ := parseCountryOption(clean)
		optCanon := canonicalCountry(base)
		if optCanon != "" && targetCanon != "" && optCanon != targetCanon {
			continue
		}
		for _, c := range candidates {
			if len(c) >= 4 && (containsWordPhrase(low, c) || containsWordPhrase(base, c)) {
				if 0.95 > bestScore {
					bestScore = 0.95
					bestOpt = clean
				}
			}
		}
	}
	if bestOpt != "" {
		return bestOpt, bestScore, false
	}

	// Pass 3: Jaro-Winkler typo tolerance ONLY when the option does not resolve
	// to a different canonical ISO country (prevents Iran<->Iraq, Austria<->Australia).
	for _, opt := range options {
		clean := strings.TrimSpace(opt)
		if clean == "" || isPlaceholderOption(clean) {
			continue
		}
		_, base, code := parseCountryOption(clean)
		optCanon := canonicalCountry(base)
		if optCanon == "" && code != "" {
			optCanon = canonicalCountry(code)
		}
		if optCanon != "" && targetCanon != "" && optCanon != targetCanon {
			continue
		}
		if optCanon != "" && targetCanon == "" {
			continue
		}
		for _, c := range candidates {
			if len(c) < 4 {
				continue
			}
			if s := JaroWinkler(c, base); s > bestScore {
				bestScore = s
				bestOpt = clean
			}
		}
	}
	if bestScore >= JaroWinklerThreshold {
		return bestOpt, bestScore, false
	}

	// Pass 4: explicit word-bounded fallback entries (rejecting restricted qualifiers).
	for _, opt := range options {
		clean := strings.TrimSpace(opt)
		low := strings.ToLower(clean)
		if reRestrictedOpt.MatchString(low) {
			continue
		}
		for _, fb := range countryFallbacks {
			if low == fb || containsWordPhrase(low, fb) {
				return clean, 0.75, true
			}
		}
	}
	return "", bestScore, false
}

func parseCountryOption(clean string) (low, base, code string) {
	low = strings.ToLower(strings.TrimSpace(clean))
	base = low
	if m := reParenCode.FindStringSubmatchIndex(low); len(m) >= 4 {
		code = strings.TrimSpace(low[m[2]:m[3]])
		base = strings.TrimSpace(low[:m[0]])
	}
	return low, base, code
}

func canonicalCountry(raw string) string {
	low, base, code := parseCountryOption(raw)
	if low == "" {
		return ""
	}
	for _, cand := range []string{low, base, code} {
		if cand == "" {
			continue
		}
		if _, ok := countryAliases[cand]; ok {
			return cand
		}
		for canon, aliases := range countryAliases {
			if containsLower(aliases, cand) {
				return canon
			}
		}
	}
	return ""
}

func containsWordPhrase(text, phrase string) bool {
	if phrase == "" {
		return false
	}
	idx := 0
	for {
		pos := strings.Index(text[idx:], phrase)
		if pos < 0 {
			return false
		}
		start := idx + pos
		end := start + len(phrase)
		leftOK := start == 0 || !isASCIILetterOrDigit(text[start-1])
		rightOK := end == len(text) || !isASCIILetterOrDigit(text[end])
		if leftOK && rightOK {
			return true
		}
		idx = start + 1
	}
}

func isASCIILetterOrDigit(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= '0' && b <= '9')
}

func matchWorkAuthOption(labelLower, fact string, options []string) (string, bool) {
	if opt, score := BestOptionMatch(fact, options); opt != "" && score >= JaroWinklerThreshold {
		return opt, true
	}
	fl := strings.ToLower(fact)
	want := ""
	switch {
	case strings.Contains(labelLower, "require sponsorship") || strings.Contains(labelLower, "visa sponsorship"):
		if strings.Contains(fl, "no sponsorship") || strings.Contains(fl, "without sponsorship") || strings.Contains(fl, "do not require") {
			want = "no"
		} else if strings.Contains(fl, "require") && strings.Contains(fl, "sponsorship") {
			want = "yes"
		}
	case strings.Contains(labelLower, "legally authorized") || strings.Contains(labelLower, "work authorization"):
		if strings.Contains(fl, "not authorized") || strings.Contains(fl, "not legally authorized") {
			want = "no"
		} else if strings.Contains(fl, "authorized") {
			want = "yes"
		}
	}
	if want == "" {
		return "", false
	}
	for _, opt := range options {
		ol := strings.ToLower(strings.TrimSpace(opt))
		if ol == want || strings.HasPrefix(ol, want+" ") || strings.HasPrefix(ol, want+",") {
			return opt, true
		}
	}
	return "", false
}

// BestOptionMatch returns the highest Jaro-Winkler matching dropdown option.
func BestOptionMatch(target string, options []string) (string, float64) {
	normTarget := strings.ToLower(strings.TrimSpace(target))
	bestOpt := ""
	bestScore := 0.0
	for _, opt := range options {
		clean := strings.TrimSpace(opt)
		if clean == "" || isPlaceholderOption(clean) {
			continue
		}
		low := strings.ToLower(clean)
		if low == normTarget {
			return clean, 1.0
		}
		if s := JaroWinkler(normTarget, low); s > bestScore {
			bestScore = s
			bestOpt = clean
		}
	}
	return bestOpt, bestScore
}

func expandCountryAliases(country string) []string {
	low := strings.ToLower(strings.TrimSpace(country))
	out := []string{low}
	if aliases, ok := countryAliases[low]; ok {
		out = append(out, aliases...)
	}
	for canon, aliases := range countryAliases {
		if containsLower(aliases, low) {
			out = append(out, canon)
			out = append(out, aliases...)
		}
	}
	return out
}

func isPlaceholderOption(opt string) bool {
	l := strings.ToLower(strings.TrimSpace(opt))
	return l == "select" || l == "select..." || l == "choose..." || strings.HasPrefix(l, "select ") || l == "--"
}

// JaroWinkler computes string similarity in [0, 1].
func JaroWinkler(a, b string) float64 {
	ra := []rune(a)
	rb := []rune(b)
	la, lb := len(ra), len(rb)
	if la == 0 && lb == 0 {
		return 1.0
	}
	if la == 0 || lb == 0 {
		return 0.0
	}
	matchDist := max(max(la, lb)/2-1, 0)
	aMatches := make([]bool, la)
	bMatches := make([]bool, lb)
	matches := 0
	for i := 0; i < la; i++ {
		start := max(0, i-matchDist)
		end := min(i+matchDist+1, lb)
		for j := start; j < end; j++ {
			if bMatches[j] || ra[i] != rb[j] {
				continue
			}
			aMatches[i] = true
			bMatches[j] = true
			matches++
			break
		}
	}
	if matches == 0 {
		return 0.0
	}
	t := 0.0
	k := 0
	for i := 0; i < la; i++ {
		if !aMatches[i] {
			continue
		}
		for !bMatches[k] {
			k++
		}
		if ra[i] != rb[k] {
			t++
		}
		k++
	}
	m := float64(matches)
	jaro := (m/float64(la) + m/float64(lb) + (m-t/2.0)/m) / 3.0
	prefix := 0
	for i := 0; i < min(min(la, lb), 4); i++ {
		if ra[i] == rb[i] {
			prefix++
		} else {
			break
		}
	}
	return jaro + float64(prefix)*0.1*(1.0-jaro)
}

func formatHowDidYouHear(policy string) string {
	p := strings.TrimSpace(policy)
	switch strings.ToLower(p) {
	case "", "leave_blank":
		return ""
	case "source_board":
		return "Job board"
	case "company_site":
		return "Company careers page"
	case "referral":
		return "Referral"
	default:
		return p
	}
}

func splitName(full string) (first, last string) {
	parts := strings.Fields(strings.TrimSpace(full))
	if len(parts) == 0 {
		return "", ""
	}
	if len(parts) == 1 {
		return parts[0], ""
	}
	return parts[0], strings.Join(parts[1:], " ")
}

func tokenSet(s string) map[string]struct{} {
	stop := map[string]struct{}{
		"the": {}, "a": {}, "an": {}, "is": {}, "are": {}, "to": {}, "of": {}, "in": {}, "for": {}, "and": {}, "or": {}, "with": {}, "your": {}, "you": {}, "about": {}, "this": {}, "that": {},
	}
	out := make(map[string]struct{})
	for _, tok := range reWordTokens.FindAllString(strings.ToLower(s), -1) {
		if utf8.RuneCountInString(tok) < 2 {
			continue
		}
		if _, isStop := stop[tok]; isStop {
			continue
		}
		out[tok] = struct{}{}
	}
	return out
}

func overlapScore(a, b map[string]struct{}) float64 {
	if len(a) == 0 || len(b) == 0 {
		return 0
	}
	shared := 0
	for tok := range a {
		if _, ok := b[tok]; ok {
			shared++
		}
	}
	if len(a) >= 2 && len(b) >= 2 && shared < 2 {
		return 0
	}
	score := float64(2*shared) / float64(len(a)+len(b))
	if score > 1 {
		return 1
	}
	return score
}

func containsLower(slice []string, target string) bool {
	for _, s := range slice {
		if strings.EqualFold(strings.TrimSpace(s), target) {
			return true
		}
	}
	return false
}

// Unused import guard helper kept for clarity when sorting matches deterministically.
func SortAnswerMatches(m []AnswerMatch) {
	sort.Slice(m, func(i, j int) bool {
		return m[i].FieldID < m[j].FieldID
	})
}
