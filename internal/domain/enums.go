package domain

type ApplicationState string

const (
	StateDiscovered          ApplicationState = "discovered"
	StateFilteredOut         ApplicationState = "filtered_out"
	StateCandidate           ApplicationState = "candidate"
	StateEligibilityRejected ApplicationState = "eligibility_rejected"
	StateExpired             ApplicationState = "expired"
	StateSkipped             ApplicationState = "skipped"
	StateResearching         ApplicationState = "researching"
	StateNeedsUserInput      ApplicationState = "needs_user_input"
	StateTailoring           ApplicationState = "tailoring"
	StateQAFailed            ApplicationState = "qa_failed"
	StateReadyPending        ApplicationState = "ready_pending"
	StateAwaitingApproval    ApplicationState = "awaiting_approval"
	StateSubmitting          ApplicationState = "submitting"
	StateManualHandoff       ApplicationState = "manual_handoff"
	StateApplied             ApplicationState = "applied"
	StateAssessmentPrep      ApplicationState = "assessment_prep"
	StateInterviewing        ApplicationState = "interviewing"
	StateOffer               ApplicationState = "offer"
	StateRejected            ApplicationState = "rejected"
	StateWithdrawn           ApplicationState = "withdrawn"
	StateArchived            ApplicationState = "archived"
)

// IsValidApplicationState reports whether s is a recognized lifecycle state.
func IsValidApplicationState(s ApplicationState) bool {
	switch s {
	case StateDiscovered, StateFilteredOut, StateCandidate, StateEligibilityRejected,
		StateExpired, StateSkipped, StateResearching, StateNeedsUserInput,
		StateTailoring, StateQAFailed, StateReadyPending, StateAwaitingApproval,
		StateSubmitting, StateManualHandoff, StateApplied, StateAssessmentPrep,
		StateInterviewing, StateOffer, StateRejected, StateWithdrawn, StateArchived:
		return true
	default:
		return false
	}
}

type EligibilityStatus string

const (
	EligibilityEligible          EligibilityStatus = "ELIGIBLE"
	EligibilityIneligible        EligibilityStatus = "INELIGIBLE"
	EligibilityNeedsDeepResearch EligibilityStatus = "NEEDS_DEEP_RESEARCH"
)

type TaskTier string

const (
	TierDeterministic TaskTier = "T0_DETERMINISTIC"
	TierNano          TaskTier = "T1_NANO"
	TierStandard      TaskTier = "T2_STANDARD"
	TierDeep          TaskTier = "T3_DEEP"
)

type Capturability string

const (
	CapturabilityFull         Capturability = "FULL"
	CapturabilityPartial      Capturability = "PARTIAL"
	CapturabilityBlockedBot   Capturability = "BLOCKED_ANTIBOT"
	CapturabilityBlockedSPA   Capturability = "BLOCKED_SPA"
	CapturabilityAuthRequired Capturability = "AUTH_REQUIRED"
)

type BlockerCode string

const (
	BlockerNone                BlockerCode = ""
	BlockerOwnWordsRequired    BlockerCode = "OWN_WORDS_REQUIRED"
	BlockerAIInstructionReview BlockerCode = "AI_INSTRUCTION_REVIEW"
	BlockerAntiBot             BlockerCode = "BLOCKED_ANTIBOT"
	BlockerSPA                 BlockerCode = "BLOCKED_SPA"
	BlockerAuthRequired        BlockerCode = "AUTH_REQUIRED"
	BlockerEmailVerification   BlockerCode = "EMAIL_VERIFICATION_REQUIRED"
	BlockerCountryExcluded     BlockerCode = "COUNTRY_DROPDOWN_EXCLUDED"
	BlockerMissingRequiredFact BlockerCode = "MISSING_REQUIRED_FACT"
	BlockerDailyCapReached     BlockerCode = "DAILY_CAP_REACHED"
	BlockerDuplicateJob        BlockerCode = "DUPLICATE_JOB"
	BlockerCompanyCooldown     BlockerCode = "COMPANY_COOLDOWN"
	BlockerUserDeclined        BlockerCode = "USER_DECLINED"
	BlockerPrepareOnly         BlockerCode = "PREPARE_ONLY"
)

type ApplyMode string

const (
	ApplyModePrepareOnly ApplyMode = "prepare_only"
	ApplyModeConfirmEach ApplyMode = "confirm_each"
	ApplyModeFullAuto    ApplyMode = "full_auto"
)

type CoverLetterPolicy string

const (
	CoverLetterAlways             CoverLetterPolicy = "always"
	CoverLetterWhenAsked          CoverLetterPolicy = "when_asked"
	CoverLetterWhenAskedOrUnknown CoverLetterPolicy = "when_asked_or_unknown"
	CoverLetterNever              CoverLetterPolicy = "never"
)

type Track string

const (
	TrackPrimary  Track = "primary"
	TrackPlanB    Track = "plan_b"
	TrackRejected Track = "rejected"
)

type SkillMaturity string

const (
	SkillProduction SkillMaturity = "production"
	SkillProject    SkillMaturity = "project"
	SkillExposure   SkillMaturity = "exposure"
	SkillAbsent     SkillMaturity = "absent"
)

type ItemStatus string

const (
	ItemAutoMined ItemStatus = "auto_mined"
	ItemConfirmed ItemStatus = "confirmed"
	ItemArchived  ItemStatus = "archived"
)

type Confidentiality string

const (
	ConfidentialityPublic        Confidentiality = "public"
	ConfidentialityHighLevelOnly Confidentiality = "high_level_only"
	ConfidentialityPrivate       Confidentiality = "private"
)

type FieldClassification string

const (
	FieldFactualSelectable FieldClassification = "FACTUAL_SELECTABLE"
	FieldFileUpload        FieldClassification = "FILE_UPLOAD"
	FieldFreeText          FieldClassification = "FREE_TEXT"
	FieldConsentGate       FieldClassification = "CONSENT_GATE"
)

type CaptureLayer string

const (
	CaptureLayerHTTPHTTP        CaptureLayer = "http_html"
	CaptureLayerCDPDOM          CaptureLayer = "cdp_dom"
	CaptureLayerSPAXHRIntercept CaptureLayer = "spa_xhr_intercept"
	CaptureLayerNone            CaptureLayer = "none"
)

type HiringModel string

const (
	HiringModelEOR           HiringModel = "eor"
	HiringModelB2BContractor HiringModel = "b2b_contractor"
	HiringModelEntityOnly    HiringModel = "entity_only"
	HiringModelUnknown       HiringModel = "unknown"
)

type AIMode string

const (
	AIModeAuto             AIMode = "auto"
	AIModePinned           AIMode = "pinned"
	AIModeOfflineLocalOnly AIMode = "offline_local_only"
)

type AIModelScope string

const (
	AIModelScopeFree AIModelScope = "free"
	AIModelScopeAll  AIModelScope = "all"
)

type AIExecutionMode string

const (
	AIExecutionSingle AIExecutionMode = "single"
	AIExecutionBatch  AIExecutionMode = "batch"
)

type CouncilTrigger string

const (
	CouncilOff         CouncilTrigger = "off"
	CouncilAutoComplex CouncilTrigger = "auto_complex"
	CouncilAlways      CouncilTrigger = "always"
)

type ApplicationChannel string

const (
	ChannelManual      ApplicationChannel = "manual"
	ChannelConfirmEach ApplicationChannel = "confirm_each"
	ChannelFullAuto    ApplicationChannel = "full_auto"
	ChannelCompanion   ApplicationChannel = "companion"
)

type ApplicationOutcome string

const (
	OutcomePending   ApplicationOutcome = "pending"
	OutcomeGhosted   ApplicationOutcome = "ghosted"
	OutcomeRejected  ApplicationOutcome = "rejected"
	OutcomeScreening ApplicationOutcome = "screening"
	OutcomeInterview ApplicationOutcome = "interview"
	OutcomeOffer     ApplicationOutcome = "offer"
	OutcomeWithdrawn ApplicationOutcome = "withdrawn"
)
