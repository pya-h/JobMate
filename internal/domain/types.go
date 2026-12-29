package domain

import "time"

type Provenance struct {
	File       string   `json:"file"`
	LineStart  int      `json:"line_start"`
	LineEnd    int      `json:"line_end"`
	SourceRefs []string `json:"source_refs,omitempty"`
}

type LanguageSkill struct {
	Name  string `json:"name"`
	Level string `json:"level"`
}

type IdentityLinks struct {
	GitHub    string   `json:"github,omitempty"`
	GitHubs   []string `json:"githubs,omitempty"`
	LinkedIn  string   `json:"linkedin,omitempty"`
	Portfolio string   `json:"portfolio,omitempty"`
	Website   string   `json:"website,omitempty"`
	X         string   `json:"x,omitempty"`
	Custom    []string `json:"custom,omitempty"`
}

type Identity struct {
	FullName               string          `json:"full_name"`
	DisplayName            string          `json:"display_name,omitempty"`
	Email                  string          `json:"email"`
	Phone                  string          `json:"phone,omitempty"`
	ResidenceCountry       string          `json:"residence_country,omitempty"`
	CitizenshipCountries   []string        `json:"citizenship_countries,omitempty"`
	Timezone               string          `json:"timezone,omitempty"`
	WorkAuthorizationFacts []string        `json:"work_authorization_facts,omitempty"`
	RelocationWillingness  string          `json:"relocation_willingness,omitempty"`
	NoticePeriod           string          `json:"notice_period,omitempty"`
	Languages              []LanguageSkill `json:"languages,omitempty"`
	Links                  IdentityLinks   `json:"links"`
}

type SkillEntry struct {
	CanonicalName string        `json:"canonical_name"`
	Aliases       []string      `json:"aliases,omitempty"`
	Category      string        `json:"category,omitempty"`
	Maturity      SkillMaturity `json:"maturity"`
	YearsEstimate float64       `json:"years_estimate,omitempty"`
	LastUsedYear  int           `json:"last_used_year,omitempty"`
	EvidenceRefs  []string      `json:"evidence_refs,omitempty"`
}

type BulletFact struct {
	ID              string          `json:"id"`
	Text            string          `json:"text"`
	SkillTags       []string        `json:"skill_tags,omitempty"`
	MetricRefs      []string        `json:"metric_refs,omitempty"`
	Confidentiality Confidentiality `json:"confidentiality"`
	Provenance      Provenance      `json:"provenance"`
}

type Experience struct {
	ID             string       `json:"id"`
	RoleTitle      string       `json:"role_title"`
	Company        string       `json:"company"`
	EmploymentType string       `json:"employment_type,omitempty"`
	StartDate      string       `json:"start_date"`
	EndDate        string       `json:"end_date,omitempty"`
	Location       string       `json:"location,omitempty"`
	Bullets        []BulletFact `json:"bullets,omitempty"`
}

type Project struct {
	ID        string       `json:"id"`
	Name      string       `json:"name"`
	RepoURL   string       `json:"repo_url,omitempty"`
	LiveURL   string       `json:"live_url,omitempty"`
	ScopeNote string       `json:"scope_note,omitempty"`
	Stack     []string     `json:"stack,omitempty"`
	Bullets   []BulletFact `json:"bullets,omitempty"`
	Status    string       `json:"status,omitempty"`
}

type ProudProject struct {
	ID                     string     `json:"id"`
	Title                  string     `json:"title"`
	RepoURL                string     `json:"repo_url,omitempty"`
	LiveURL                string     `json:"live_url,omitempty"`
	Summary                string     `json:"summary"`
	Stack                  []string   `json:"stack,omitempty"`
	ArchitectureHighlights []string   `json:"architecture_highlights,omitempty"`
	ImpactMetrics          []string   `json:"impact_metrics,omitempty"`
	Status                 ItemStatus `json:"status"`
	Provenance             Provenance `json:"provenance"`
}

type SolvedProblem struct {
	ID                   string     `json:"id"`
	Title                string     `json:"title"`
	ProjectRef           string     `json:"project_ref,omitempty"`
	CommitSHA            string     `json:"commit_sha,omitempty"`
	CommitURL            string     `json:"commit_url,omitempty"`
	Symptom              string     `json:"symptom"`
	RootCause            string     `json:"root_cause"`
	SolutionAndTradeoffs string     `json:"solution_and_tradeoffs"`
	Impact               string     `json:"impact,omitempty"`
	Tags                 []string   `json:"tags,omitempty"`
	Status               ItemStatus `json:"status"`
	Provenance           Provenance `json:"provenance"`
}

type VoiceProfile struct {
	AvgSentenceLen  float64  `json:"avg_sentence_len"`
	LenStdDev       float64  `json:"len_stddev"`
	ContractionRate float64  `json:"contraction_rate"`
	CommonOpeners   []string `json:"common_openers,omitempty"`
	AvoidedWords    []string `json:"avoided_words,omitempty"`
	SampleRefs      []string `json:"sample_refs,omitempty"`
}

type Education struct {
	Institution string `json:"institution"`
	Degree      string `json:"degree"`
	Field       string `json:"field,omitempty"`
	StartDate   string `json:"start_date,omitempty"`
	EndDate     string `json:"end_date,omitempty"`
	Notes       string `json:"notes,omitempty"`
}

type VerifiedMetric struct {
	ID         string     `json:"id"`
	EntityID   string     `json:"entity_id"`
	Value      string     `json:"value"`
	Unit       string     `json:"unit,omitempty"`
	Context    string     `json:"context,omitempty"`
	Provenance Provenance `json:"provenance"`
}

type STARStory struct {
	ID         string     `json:"id"`
	Title      string     `json:"title"`
	Situation  string     `json:"situation"`
	Task       string     `json:"task"`
	Action     string     `json:"action"`
	Result     string     `json:"result"`
	MetricRefs []string   `json:"metric_refs,omitempty"`
	SkillTags  []string   `json:"skill_tags,omitempty"`
	Provenance Provenance `json:"provenance"`
}

type NeverClaim struct {
	ID               string `json:"id"`
	PatternOrConcept string `json:"pattern_or_concept"`
	Reason           string `json:"reason"`
	Severity         string `json:"severity"`
}

type WritingRules struct {
	BannedPhrases       []string `json:"banned_phrases,omitempty"`
	VoiceNotes          string   `json:"voice_notes,omitempty"`
	FormattingOverrides string   `json:"formatting_overrides,omitempty"`
}

type AnswerBankEntry struct {
	ID         string     `json:"id"`
	Question   string     `json:"question"`
	Answer     string     `json:"answer"`
	Provenance Provenance `json:"provenance"`
}

type BaseTemplate struct {
	ID       string            `json:"id"`
	Kind     string            `json:"kind"`
	HTMLPath string            `json:"html_path"`
	SlotMap  map[string]string `json:"slot_map,omitempty"`
}

type CompiledKB struct {
	SchemaVersion   uint32            `json:"schema_version"`
	CompiledAt      time.Time         `json:"compiled_at"`
	SourceHashes    map[string]string `json:"source_hashes,omitempty"`
	ChunkHashes     map[string]string `json:"chunk_hashes,omitempty"`
	Identity        Identity          `json:"identity"`
	Skills          []SkillEntry      `json:"skills,omitempty"`
	Experiences     []Experience      `json:"experiences,omitempty"`
	Projects        []Project         `json:"projects,omitempty"`
	ProudProjects   []ProudProject    `json:"proud_projects,omitempty"`
	SolvedProblems  []SolvedProblem   `json:"solved_problems,omitempty"`
	VoiceProfile    VoiceProfile      `json:"voice_profile"`
	Education       []Education       `json:"education,omitempty"`
	VerifiedMetrics []VerifiedMetric  `json:"verified_metrics,omitempty"`
	STARStories     []STARStory       `json:"star_stories,omitempty"`
	NeverClaims     []NeverClaim      `json:"never_claims,omitempty"`
	WritingRules    WritingRules      `json:"writing_rules"`
	Preferences     []string          `json:"preferences,omitempty"`
	AnswerBank      []AnswerBankEntry `json:"answer_bank,omitempty"`
	BaseTemplates   []BaseTemplate    `json:"base_templates,omitempty"`
}

type SourceRef struct {
	SourceID   string    `json:"source_id"`
	ExternalID string    `json:"external_id,omitempty"`
	URL        string    `json:"url"`
	SeenAt     time.Time `json:"seen_at"`
}

type CompensationRange struct {
	Min      float64 `json:"min,omitempty"`
	Max      float64 `json:"max,omitempty"`
	Currency string  `json:"currency,omitempty"`
	Period   string  `json:"period,omitempty"`
	TaxBasis string  `json:"tax_basis,omitempty"`
}

type DescriptionSections struct {
	MustHave   string `json:"must_have,omitempty"`
	NiceToHave string `json:"nice_to_have,omitempty"`
	About      string `json:"about,omitempty"`
	Benefits   string `json:"benefits,omitempty"`
}

type NormalizedJob struct {
	CanonicalID         string              `json:"canonical_id"`
	SimHash64           uint64              `json:"simhash_64"`
	SourceRefs          []SourceRef         `json:"source_refs,omitempty"`
	Title               string              `json:"title"`
	NormalizedTitle     string              `json:"normalized_title"`
	Company             string              `json:"company"`
	CompanySlug         string              `json:"company_slug"`
	CompanyDomain       string              `json:"company_domain,omitempty"`
	ApplyURL            string              `json:"apply_url"`
	ATSType             string              `json:"ats_type,omitempty"`
	LocationRaw         string              `json:"location_raw,omitempty"`
	WorkMode            string              `json:"work_mode,omitempty"`
	TimezoneBounds      string              `json:"timezone_bounds,omitempty"`
	CompensationParsed  *CompensationRange  `json:"compensation_parsed,omitempty"`
	RequiredSkills      []string            `json:"required_skills,omitempty"`
	OptionalSkills      []string            `json:"optional_skills,omitempty"`
	RawDescription      string              `json:"raw_description,omitempty"`
	DescriptionSections DescriptionSections `json:"description_sections"`
	PostedAt            *time.Time          `json:"posted_at,omitempty"`
	FirstSeenAt         time.Time           `json:"first_seen_at"`
	LastSeenAt          time.Time           `json:"last_seen_at"`
	RepostCount         uint32              `json:"repost_count"`
	AssessmentSignals   []string            `json:"assessment_signals,omitempty"`
}

type ScoreBreakdown struct {
	BM25FText           float64 `json:"bm25f_text"`
	SkillDAGCoverage    float64 `json:"skill_dag_coverage"`
	SeniorityFit        float64 `json:"seniority_fit"`
	TimezoneFit         float64 `json:"timezone_fit"`
	CompensationFit     float64 `json:"compensation_fit"`
	FreshnessDecay      float64 `json:"freshness_decay"`
	GhostJobPenalty     float64 `json:"ghost_job_penalty"`
	UCBExplorationBonus float64 `json:"ucb_exploration_bonus"`
}

type EvaluationResult struct {
	JobID               string            `json:"job_id"`
	Track               Track             `json:"track"`
	HardFilterPassed    bool              `json:"hard_filter_passed"`
	Disqualifiers       []string          `json:"disqualifiers,omitempty"`
	EligibilityStatus   EligibilityStatus `json:"eligibility_status"`
	EligibilityNotes    []string          `json:"eligibility_notes,omitempty"`
	ScoreTotal          float64           `json:"score_total"`
	ScoreBreakdown      ScoreBreakdown    `json:"score_breakdown"`
	RiskFlags           []string          `json:"risk_flags,omitempty"`
	ScamFlags           []string          `json:"scam_flags,omitempty"`
	AgencyFlag          bool              `json:"agency_flag"`
	SponsorRegistryHits []string          `json:"sponsor_registry_hits,omitempty"`
	EvaluatedAt         time.Time         `json:"evaluated_at"`
	SelectionRunID      string            `json:"selection_run_id,omitempty"`
}

type EmployeeSentiment struct {
	SourcesChecked []string `json:"sources_checked,omitempty"`
	Positives      []string `json:"positives,omitempty"`
	Warnings       []string `json:"warnings,omitempty"`
	CultureNotes   string   `json:"culture_notes,omitempty"`
}

type KeyContact struct {
	Name      string `json:"name"`
	Role      string `json:"role,omitempty"`
	PublicURL string `json:"public_url,omitempty"`
	Source    string `json:"source,omitempty"`
}

type CompanyIntelBrief struct {
	CompanySlug           string            `json:"company_slug"`
	ResearchedAt          time.Time         `json:"researched_at"`
	TTLExpiresAt          time.Time         `json:"ttl_expires_at"`
	LegalJurisdiction     string            `json:"legal_jurisdiction,omitempty"`
	ParentEntity          string            `json:"parent_entity,omitempty"`
	USEUNexusRisk         string            `json:"us_eu_nexus_risk,omitempty"`
	HiringModelEvidence   HiringModel       `json:"hiring_model_evidence"`
	EORPartnersSeen       []string          `json:"eor_partners_seen,omitempty"`
	ProductSummary        string            `json:"product_summary,omitempty"`
	RecentNews            []string          `json:"recent_news,omitempty"`
	VerifiedTechStack     []string          `json:"verified_tech_stack,omitempty"`
	PublicGitHubOrgs      []string          `json:"public_github_orgs,omitempty"`
	EmployeeSentiment     EmployeeSentiment `json:"employee_sentiment"`
	InterviewProcessNotes string            `json:"interview_process_notes,omitempty"`
	AssessmentDetected    bool              `json:"assessment_detected"`
	AssessmentHints       []string          `json:"assessment_hints,omitempty"`
	CompBenchmarks        []string          `json:"comp_benchmarks,omitempty"`
	KeyContacts           []KeyContact      `json:"key_contacts,omitempty"`
}

type FormField struct {
	ID                  string              `json:"id"`
	Name                string              `json:"name"`
	Label               string              `json:"label"`
	InputType           string              `json:"input_type"`
	Required            bool                `json:"required"`
	MaxChars            int                 `json:"max_chars,omitempty"`
	MaxWords            int                 `json:"max_words,omitempty"`
	Options             []string            `json:"options,omitempty"`
	Classification      FieldClassification `json:"classification"`
	MappedKBKey         string              `json:"mapped_kb_key,omitempty"`
	SuggestedValue      string              `json:"suggested_value,omitempty"`
	RequiresUserRewrite bool                `json:"requires_user_rewrite"`
	Confidence          float64             `json:"confidence"`
}

type CapturedFormSchema struct {
	JobID                    string        `json:"job_id"`
	ApplyURL                 string        `json:"apply_url"`
	CapturedAt               time.Time     `json:"captured_at"`
	CaptureLayer             CaptureLayer  `json:"capture_layer"`
	Capturability            Capturability `json:"capturability"`
	BlockerDetail            string        `json:"blocker_detail,omitempty"`
	HasOwnWordsClause        bool          `json:"has_own_words_clause"`
	OwnWordsExcerpt          string        `json:"own_words_excerpt,omitempty"`
	HasAIDirectedInstruction bool          `json:"has_ai_directed_instruction,omitempty"`
	HasCoverLetterInput      bool          `json:"has_cover_letter_input"`
	CountryDropdownHasUsr    *bool         `json:"country_dropdown_has_user_country,omitempty"`
	Fields                   []FormField   `json:"fields,omitempty"`
}

type ApplicationRecord struct {
	JobID          string             `json:"job_id"`
	Slug           string             `json:"slug"`
	State          ApplicationState   `json:"state"`
	Channel        ApplicationChannel `json:"channel"`
	ResumeVariant  string             `json:"resume_variant,omitempty"`
	BulletIDs      []string           `json:"bullet_ids,omitempty"`
	DiscoveredAt   time.Time          `json:"discovered_at"`
	ReadyAt        *time.Time         `json:"ready_at,omitempty"`
	SubmittedAt    *time.Time         `json:"submitted_at,omitempty"`
	UpdatedAt      time.Time          `json:"updated_at"`
	Blocker        BlockerCode        `json:"blocker,omitempty"`
	Outcome        ApplicationOutcome `json:"outcome"`
	NextFollowupAt *time.Time         `json:"next_followup_at,omitempty"`
}

type RunReport struct {
	RunID                 string         `json:"run_id"`
	UserSlug              string         `json:"user_slug"`
	StartedAt             time.Time      `json:"started_at"`
	FinishedAt            time.Time      `json:"finished_at"`
	DiscoveredCount       int            `json:"discovered_count"`
	DedupedCount          int            `json:"deduped_count"`
	RejectedCount         int            `json:"rejected_count"`
	RejectedByReason      map[string]int `json:"rejected_by_reason,omitempty"`
	AppliedSlugs          []string       `json:"applied_slugs,omitempty"`
	PendingSlugs          []string       `json:"pending_slugs,omitempty"`
	ArchivedSlugs         []string       `json:"archived_slugs,omitempty"`
	PendingQuestionsCount int            `json:"pending_questions_count"`
	AICallsCount          int            `json:"ai_calls_count"`
	CloudTokensUsed       int64          `json:"cloud_tokens_used"`
	LocalTokensUsed       int64          `json:"local_tokens_used"`
	DeterministicSaved    int            `json:"deterministic_saved"`
}
