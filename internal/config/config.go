package config

import (
	"fmt"
	"net"
	"net/url"
	"os"
	"regexp"
	"sort"
	"strings"

	"github.com/BurntSushi/toml"

	"github.com/pya-h/JobMate/internal/domain"
)

const (
	DefaultDatabaseURLEnv = "JOBMATE_DATABASE_URL"
	DefaultWorkspacesRoot = "./workspaces"
)

type Config struct {
	Workspace    WorkspaceConfig    `toml:"workspace"`
	Database     DatabaseConfig     `toml:"database"`
	Discovery    DiscoveryConfig    `toml:"discovery"`
	Humanizer    HumanizerConfig    `toml:"humanizer"`
	Automation   AutomationConfig   `toml:"automation"`
	Limits       LimitsConfig       `toml:"limits"`
	Privacy      PrivacyConfig      `toml:"privacy"`
	Answers      AnswersConfig      `toml:"answers"`
	Resume       ResumeConfig       `toml:"resume"`
	Schedule     ScheduleConfig     `toml:"schedule"`
	Notify       NotifyConfig       `toml:"notify"`
	Search       SearchConfig       `toml:"search"`
	Browser      BrowserConfig      `toml:"browser"`
	Sources      SourcesConfig      `toml:"sources"`
	AI           AIConfig           `toml:"ai"`
	Filters      FiltersConfig      `toml:"filters"`
	Compensation CompensationConfig `toml:"compensation"`
}

type WorkspaceConfig struct {
	WorkspacesRoot             string `toml:"workspaces_root"`
	DefaultUser                string `toml:"default_user"`
	KBDir                      string `toml:"kb_dir"`
	StateDir                   string `toml:"state_dir"`
	OutputDir                  string `toml:"output_dir"`
	KBRefreshIntervalHours     int    `toml:"kb_refresh_interval_hours"`
	SourceRefreshIntervalHours int    `toml:"source_refresh_interval_hours"`
	MaxCandidatesPerRun        int    `toml:"max_candidates_per_run"`
}

type DatabaseConfig struct {
	URLEnv   string `toml:"url_env"`
	MaxConns int32  `toml:"max_conns"`
}

type DiscoveryConfig struct {
	WebSourceRefreshIntervalHours int    `toml:"web_source_refresh_interval_hours"`
	RegistryPackURL               string `toml:"registry_pack_url"`
	DeadSourceFailureThreshold    int    `toml:"dead_source_failure_threshold"`
}

type HumanizerConfig struct {
	Enabled                  bool `toml:"enabled"`
	SanitizeInvisibleUnicode bool `toml:"sanitize_invisible_unicode"`
	EnforceBurstiness        bool `toml:"enforce_burstiness"`
	LearnFromEdits           bool `toml:"learn_from_edits"`
}

type AutomationConfig struct {
	ApplyMode          domain.ApplyMode         `toml:"apply_mode"`
	InteractivePrompts bool                     `toml:"interactive_prompts"`
	CoverLetterPolicy  domain.CoverLetterPolicy `toml:"cover_letter_policy"`
	OwnWordsPolicy     string                   `toml:"own_words_policy"`
}

type LimitsConfig struct {
	DailyApplyCap          int   `toml:"daily_apply_cap"`
	PerCompanyCooldownDays int   `toml:"per_company_cooldown_days"`
	MaxAIRequestsPerRun    int   `toml:"max_ai_requests_per_run"`
	DailyCloudTokenBudget  int64 `toml:"daily_cloud_token_budget"`
}

type PrivacyConfig struct {
	RedactPIIForCloud      bool `toml:"redact_pii_for_cloud"`
	AllowTrainingProviders bool `toml:"allow_training_providers"`
}

type AnswersConfig struct {
	EEOPolicy         string `toml:"eeo_policy"`
	HowDidYouHear     string `toml:"how_did_you_hear"`
	SalaryAnswerStyle string `toml:"salary_answer_style"`
}

type ResumeConfig struct {
	FontPtMin      float64 `toml:"font_pt_min"`
	FontPtMax      float64 `toml:"font_pt_max"`
	OngoingRoleEnd string  `toml:"ongoing_role_end"`
	MaxPages       int     `toml:"max_pages"`
}

type ScheduleConfig struct {
	DiscoverEveryHours int    `toml:"discover_every_hours"`
	DigestTime         string `toml:"digest_time"`
}

type NotifyConfig struct {
	Channels          []string `toml:"channels"`
	TelegramTokenEnv  string   `toml:"telegram_token_env"`
	TelegramChatIDEnv string   `toml:"telegram_chat_id_env"`
}

type SearchConfig struct {
	SearXNGURL      string `toml:"searxng_url"`
	SerperAPIKeyEnv string `toml:"serper_api_key_env"`
	BraveAPIKeyEnv  string `toml:"brave_api_key_env"`
	TavilyAPIKeyEnv string `toml:"tavily_api_key_env"`
}

type BrowserConfig struct {
	Headless     bool   `toml:"headless"`
	ChromiumPath string `toml:"chromium_path"`
	MaxTabs      int    `toml:"max_tabs"`
}

type CustomSourceConfig struct {
	Name    string `toml:"name"`
	URL     string `toml:"url"`
	Adapter string `toml:"adapter"`
}

type SourcesConfig struct {
	RespectRobots bool                 `toml:"respect_robots"`
	LinkedInGuest bool                 `toml:"linkedin_guest"`
	Snowball      bool                 `toml:"snowball"`
	Custom        []CustomSourceConfig `toml:"custom"`
}

type ProviderConfig struct {
	Enabled          bool     `toml:"enabled"`
	Disabled         bool     `toml:"disabled,omitempty"`
	BaseURL          string   `toml:"base_url"`
	ServeURL         string   `toml:"serve_url"`
	Mode             string   `toml:"mode"`
	APIKeyEnv        string   `toml:"api_key_env"`
	AccountIDEnv     string   `toml:"account_id_env"`
	AutoFree         bool     `toml:"auto_free"`
	Models           []string `toml:"models"`
	ExtraModels      []string `toml:"extra_models"`
	CostTier         string   `toml:"cost_tier"`
	MaxInFlight      int      `toml:"max_in_flight"`
	TrainsOnFreeTier bool     `toml:"trains_on_free_tier"`
}

type CustomProviderConfig struct {
	Name      string `toml:"name"`
	BaseURL   string `toml:"base_url"`
	APIKeyEnv string `toml:"api_key_env"`
	Enabled   bool   `toml:"enabled"`
}

type CLIAgentConfig struct {
	Name             string   `toml:"name"`
	Command          []string `toml:"command"`
	TrainsOnFreeTier bool     `toml:"trains_on_free_tier"`
	Enabled          bool     `toml:"enabled"`
}

type CouncilConfig struct {
	Enabled      bool                  `toml:"enabled"`
	Trigger      domain.CouncilTrigger `toml:"trigger"`
	ApplyToTasks []string              `toml:"apply_to_tasks"`
	Proposers    []string              `toml:"proposers"`
	Judge        string                `toml:"judge"`
}

type AIConfig struct {
	Mode                   domain.AIMode             `toml:"mode"`
	ModelScope             domain.AIModelScope       `toml:"model_scope"`
	ExecutionMode          domain.AIExecutionMode    `toml:"execution_mode"`
	BatchSize              int                       `toml:"batch_size"`
	PinnedModel            string                    `toml:"pinned_model"`
	ForceCheapForTrivial   bool                      `toml:"force_cheap_for_trivial"`
	AutoDiscoverFreeModels bool                      `toml:"auto_discover_free_models"`
	Providers              map[string]ProviderConfig `toml:"providers"`
	Custom                 []CustomProviderConfig    `toml:"custom"`
	CLIAgents              []CLIAgentConfig          `toml:"cli_agent"`
	Council                CouncilConfig             `toml:"council"`
}

type LocationFilterConfig struct {
	ResidenceCountry            string   `toml:"residence_country"`
	AllowedRegions              []string `toml:"allowed_regions"`
	MinTimezoneOverlapHours     int      `toml:"min_timezone_overlap_hours"`
	RequiresEOROrContractor     bool     `toml:"requires_eor_or_contractor"`
	DeepCountryRestrictionCheck bool     `toml:"deep_country_restriction_check"`
}

type FiltersConfig struct {
	PrimaryTitles    []string             `toml:"primary_titles"`
	PlanBTitles      []string             `toml:"plan_b_titles"`
	ExcludedTerms    []string             `toml:"excluded_terms"`
	WorkModes        []string             `toml:"work_modes"`
	FreshnessMaxDays int                  `toml:"freshness_max_days"`
	MinScore         float64              `toml:"min_score"`
	Location         LocationFilterConfig `toml:"location"`
}

type CompensationConfig struct {
	Currency    string  `toml:"currency"`
	Period      string  `toml:"period"`
	TaxBasis    string  `toml:"tax_basis"`
	MinFloor    float64 `toml:"min_floor"`
	TargetAsk   float64 `toml:"target_ask"`
	IncludeOnCV bool    `toml:"include_on_cv"`
	Strategy    string  `toml:"strategy"`
}

func Default() Config {
	return Config{
		Workspace: WorkspaceConfig{
			WorkspacesRoot:             DefaultWorkspacesRoot,
			DefaultUser:                "default",
			KBDir:                      "./kb",
			StateDir:                   "./state",
			OutputDir:                  "./output",
			KBRefreshIntervalHours:     24,
			SourceRefreshIntervalHours: 12,
			MaxCandidatesPerRun:        15,
		},
		Database: DatabaseConfig{
			URLEnv:   DefaultDatabaseURLEnv,
			MaxConns: 10,
		},
		Discovery: DiscoveryConfig{
			WebSourceRefreshIntervalHours: 72,
			DeadSourceFailureThreshold:    5,
		},
		Humanizer: HumanizerConfig{
			Enabled:                  true,
			SanitizeInvisibleUnicode: true,
			EnforceBurstiness:        true,
			LearnFromEdits:           true,
		},
		Automation: AutomationConfig{
			ApplyMode:          domain.ApplyModePrepareOnly,
			InteractivePrompts: true,
			CoverLetterPolicy:  domain.CoverLetterWhenAskedOrUnknown,
			OwnWordsPolicy:     "draft_and_handoff",
		},
		Limits: LimitsConfig{
			DailyApplyCap:          10,
			PerCompanyCooldownDays: 30,
			MaxAIRequestsPerRun:    100,
			DailyCloudTokenBudget:  200_000,
		},
		Privacy: PrivacyConfig{
			RedactPIIForCloud:      true,
			AllowTrainingProviders: false,
		},
		Answers: AnswersConfig{
			EEOPolicy:         "decline",
			HowDidYouHear:     "source_board",
			SalaryAnswerStyle: "range_plus_ask",
		},
		Resume: ResumeConfig{
			FontPtMin:      8.6,
			FontPtMax:      9.5,
			OngoingRoleEnd: "current_month",
			MaxPages:       1,
		},
		Schedule: ScheduleConfig{
			DiscoverEveryHours: 12,
			DigestTime:         "09:00",
		},
		Notify: NotifyConfig{
			Channels:          []string{"cli"},
			TelegramTokenEnv:  "TELEGRAM_BOT_TOKEN",
			TelegramChatIDEnv: "TELEGRAM_CHAT_ID",
		},
		Search: SearchConfig{
			SerperAPIKeyEnv: "SERPER_API_KEY",
			BraveAPIKeyEnv:  "BRAVE_API_KEY",
			TavilyAPIKeyEnv: "TAVILY_API_KEY",
		},
		Browser: BrowserConfig{
			Headless: true,
			MaxTabs:  2,
		},
		Sources: SourcesConfig{
			RespectRobots: true,
			LinkedInGuest: false,
			Snowball:      true,
		},
		AI: AIConfig{
			Mode:                   domain.AIModeAuto,
			ModelScope:             domain.AIModelScopeFree,
			ExecutionMode:          domain.AIExecutionSingle,
			BatchSize:              3,
			ForceCheapForTrivial:   true,
			AutoDiscoverFreeModels: true,
			Providers: map[string]ProviderConfig{
				"strata": {
					Enabled:     true,
					BaseURL:     "http://127.0.0.1:8080/v1",
					CostTier:    "local_free",
					MaxInFlight: 1,
				},
				"ollama": {
					Enabled: false,
					BaseURL: "http://127.0.0.1:11434/v1",
				},
				"openrouter": {
					APIKeyEnv: "OPENROUTER_API_KEY",
					AutoFree:  true,
				},
				"groq": {
					APIKeyEnv: "GROQ_API_KEY",
					AutoFree:  true,
				},
				"cloudflare": {
					APIKeyEnv:    "CLOUDFLARE_API_TOKEN",
					AccountIDEnv: "CLOUDFLARE_ACCOUNT_ID",
					AutoFree:     true,
				},
				"gemini": {
					APIKeyEnv:        "GEMINI_API_KEY",
					AutoFree:         true,
					TrainsOnFreeTier: true,
				},
				"github_models": {
					APIKeyEnv: "GITHUB_TOKEN",
					AutoFree:  true,
				},
				"nvidia": {
					APIKeyEnv: "NVIDIA_API_KEY",
					AutoFree:  true,
				},
				"openai": {
					APIKeyEnv: "OPENAI_API_KEY",
					CostTier:  "paid",
				},
				"opencode": {
					Mode:      "serve",
					ServeURL:  "http://127.0.0.1:4096",
					APIKeyEnv: "OPENCODE_API_KEY",
					Enabled:   false,
				},
			},
			Council: CouncilConfig{
				Enabled:      true,
				Trigger:      domain.CouncilAutoComplex,
				ApplyToTasks: []string{"eligibility_deep", "cover_letter", "high_value_answers"},
				Proposers:    []string{"strata:auto", "openrouter:auto_best_free"},
				Judge:        "openrouter:auto_best_reasoning",
			},
		},
		Filters: FiltersConfig{
			WorkModes:        []string{"remote"},
			FreshnessMaxDays: 14,
			MinScore:         55.0,
			Location: LocationFilterConfig{
				AllowedRegions:              []string{"Worldwide", "Global", "EMEA", "Async"},
				MinTimezoneOverlapHours:     4,
				RequiresEOROrContractor:     true,
				DeepCountryRestrictionCheck: true,
			},
		},
		Compensation: CompensationConfig{
			Currency:    "USD",
			Period:      "annual",
			TaxBasis:    "b2b_contractor",
			IncludeOnCV: false,
			Strategy:    "market_range_plus_recommended",
		},
	}
}

// Load parses path on top of defaults and rejects unknown TOML keys so typos
// fail fast instead of silently disabling privacy or policy flags.
func Load(path string) (Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return Config{}, fmt.Errorf("read config %s: %w", path, err)
	}
	return Parse(data)
}

type rawAIConfig struct {
	Mode                   domain.AIMode             `toml:"mode"`
	ModelScope             domain.AIModelScope       `toml:"model_scope"`
	ExecutionMode          domain.AIExecutionMode    `toml:"execution_mode"`
	BatchSize              int                       `toml:"batch_size"`
	PinnedModel            string                    `toml:"pinned_model"`
	ForceCheapForTrivial   bool                      `toml:"force_cheap_for_trivial"`
	AutoDiscoverFreeModels bool                      `toml:"auto_discover_free_models"`
	Providers              map[string]toml.Primitive `toml:"providers"`
	Custom                 []CustomProviderConfig    `toml:"custom"`
	CLIAgents              []CLIAgentConfig          `toml:"cli_agent"`
	Council                CouncilConfig             `toml:"council"`
}

type rawConfig struct {
	Workspace    WorkspaceConfig    `toml:"workspace"`
	Database     DatabaseConfig     `toml:"database"`
	Discovery    DiscoveryConfig    `toml:"discovery"`
	Humanizer    HumanizerConfig    `toml:"humanizer"`
	Automation   AutomationConfig   `toml:"automation"`
	Limits       LimitsConfig       `toml:"limits"`
	Privacy      PrivacyConfig      `toml:"privacy"`
	Answers      AnswersConfig      `toml:"answers"`
	Resume       ResumeConfig       `toml:"resume"`
	Schedule     ScheduleConfig     `toml:"schedule"`
	Notify       NotifyConfig       `toml:"notify"`
	Search       SearchConfig       `toml:"search"`
	Browser      BrowserConfig      `toml:"browser"`
	Sources      SourcesConfig      `toml:"sources"`
	AI           rawAIConfig        `toml:"ai"`
	Filters      FiltersConfig      `toml:"filters"`
	Compensation CompensationConfig `toml:"compensation"`
}

func Parse(data []byte) (Config, error) {
	defaults := Default()
	raw := rawConfig{
		Workspace:    defaults.Workspace,
		Database:     defaults.Database,
		Discovery:    defaults.Discovery,
		Humanizer:    defaults.Humanizer,
		Automation:   defaults.Automation,
		Limits:       defaults.Limits,
		Privacy:      defaults.Privacy,
		Answers:      defaults.Answers,
		Resume:       defaults.Resume,
		Schedule:     defaults.Schedule,
		Notify:       defaults.Notify,
		Search:       defaults.Search,
		Browser:      defaults.Browser,
		Sources:      defaults.Sources,
		Filters:      defaults.Filters,
		Compensation: defaults.Compensation,
		AI: rawAIConfig{
			Mode:                   defaults.AI.Mode,
			ModelScope:             defaults.AI.ModelScope,
			ExecutionMode:          defaults.AI.ExecutionMode,
			BatchSize:              defaults.AI.BatchSize,
			PinnedModel:            defaults.AI.PinnedModel,
			ForceCheapForTrivial:   defaults.AI.ForceCheapForTrivial,
			AutoDiscoverFreeModels: defaults.AI.AutoDiscoverFreeModels,
			Custom:                 defaults.AI.Custom,
			CLIAgents:              defaults.AI.CLIAgents,
			Council:                defaults.AI.Council,
		},
	}

	meta, err := toml.Decode(string(data), &raw)
	if err != nil {
		return Config{}, domain.NewError(domain.ErrKindValidationFailed, "config.Parse", "invalid TOML syntax", err)
	}

	providers := make(map[string]ProviderConfig, len(defaults.AI.Providers))
	for k, v := range defaults.AI.Providers {
		providers[k] = v
	}
	customs := append([]CustomProviderConfig(nil), raw.AI.Custom...)
	cliAgents := append([]CLIAgentConfig(nil), raw.AI.CLIAgents...)

	for key, prim := range raw.AI.Providers {
		switch key {
		case "custom":
			var extra []CustomProviderConfig
			if err := meta.PrimitiveDecode(prim, &extra); err != nil {
				return Config{}, domain.NewError(domain.ErrKindValidationFailed, "config.Parse", "invalid ai.providers.custom", err)
			}
			customs = append(customs, extra...)
		case "cli_agent":
			var extra []CLIAgentConfig
			if err := meta.PrimitiveDecode(prim, &extra); err != nil {
				return Config{}, domain.NewError(domain.ErrKindValidationFailed, "config.Parse", "invalid ai.providers.cli_agent", err)
			}
			cliAgents = append(cliAgents, extra...)
		default:
			// Merge onto the default entry so partial overrides preserve privacy and endpoint fields.
			base := providers[key]
			if err := meta.PrimitiveDecode(prim, &base); err != nil {
				return Config{}, domain.NewError(domain.ErrKindValidationFailed, "config.Parse", fmt.Sprintf("invalid ai.providers.%s", key), err)
			}
			providers[key] = base
		}
	}

	if undecoded := meta.Undecoded(); len(undecoded) > 0 {
		keys := make([]string, 0, len(undecoded))
		for _, k := range undecoded {
			keys = append(keys, k.String())
		}
		return Config{}, domain.NewError(
			domain.ErrKindValidationFailed,
			"config.Parse",
			fmt.Sprintf("unknown config keys: %s", strings.Join(keys, ", ")),
			domain.ErrValidationFailed,
		)
	}

	cfg := Config{
		Workspace:    raw.Workspace,
		Database:     raw.Database,
		Discovery:    raw.Discovery,
		Humanizer:    raw.Humanizer,
		Automation:   raw.Automation,
		Limits:       raw.Limits,
		Privacy:      raw.Privacy,
		Answers:      raw.Answers,
		Resume:       raw.Resume,
		Schedule:     raw.Schedule,
		Notify:       raw.Notify,
		Search:       raw.Search,
		Browser:      raw.Browser,
		Sources:      raw.Sources,
		Filters:      raw.Filters,
		Compensation: raw.Compensation,
		AI: AIConfig{
			Mode:                   raw.AI.Mode,
			ModelScope:             raw.AI.ModelScope,
			ExecutionMode:          raw.AI.ExecutionMode,
			BatchSize:              raw.AI.BatchSize,
			PinnedModel:            raw.AI.PinnedModel,
			ForceCheapForTrivial:   raw.AI.ForceCheapForTrivial,
			AutoDiscoverFreeModels: raw.AI.AutoDiscoverFreeModels,
			Providers:              providers,
			Custom:                 customs,
			CLIAgents:              cliAgents,
			Council:                raw.AI.Council,
		},
	}
	if err := cfg.Validate(); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

func (c Config) Validate() error {
	switch c.Automation.ApplyMode {
	case domain.ApplyModePrepareOnly, domain.ApplyModeConfirmEach, domain.ApplyModeFullAuto:
	default:
		return invalid("automation.apply_mode", string(c.Automation.ApplyMode))
	}
	switch c.Automation.CoverLetterPolicy {
	case domain.CoverLetterAlways, domain.CoverLetterWhenAsked, domain.CoverLetterWhenAskedOrUnknown, domain.CoverLetterNever:
	default:
		return invalid("automation.cover_letter_policy", string(c.Automation.CoverLetterPolicy))
	}
	switch c.AI.Mode {
	case domain.AIModeAuto, domain.AIModeOfflineLocalOnly:
	case domain.AIModePinned:
		if strings.TrimSpace(c.AI.PinnedModel) == "" {
			return invalid("ai.pinned_model", "required when ai.mode is pinned")
		}
	default:
		return invalid("ai.mode", string(c.AI.Mode))
	}
	switch c.AI.ModelScope {
	case "", domain.AIModelScopeFree, domain.AIModelScopeAll:
	default:
		return invalid("ai.model_scope", string(c.AI.ModelScope))
	}
	switch c.AI.ExecutionMode {
	case "", domain.AIExecutionSingle, domain.AIExecutionBatch:
	default:
		return invalid("ai.execution_mode", string(c.AI.ExecutionMode))
	}
	if c.AI.BatchSize != 0 && (c.AI.BatchSize < 2 || c.AI.BatchSize > 5) {
		return invalid("ai.batch_size", fmt.Sprintf("%d", c.AI.BatchSize))
	}
	switch c.AI.Council.Trigger {
	case domain.CouncilOff, domain.CouncilAutoComplex, domain.CouncilAlways:
	default:
		return invalid("ai.council.trigger", string(c.AI.Council.Trigger))
	}
	if c.Database.MaxConns <= 0 {
		return invalid("database.max_conns", fmt.Sprintf("%d", c.Database.MaxConns))
	}
	if strings.TrimSpace(c.Database.URLEnv) == "" {
		return invalid("database.url_env", "empty")
	}
	if c.Discovery.DeadSourceFailureThreshold <= 0 {
		return invalid("discovery.dead_source_failure_threshold", fmt.Sprintf("%d", c.Discovery.DeadSourceFailureThreshold))
	}
	if c.Limits.DailyApplyCap < 0 || c.Limits.MaxAIRequestsPerRun < 0 || c.Limits.DailyCloudTokenBudget < 0 {
		return invalid("limits", "negative limit value")
	}
	if c.Resume.FontPtMin <= 0 || c.Resume.FontPtMax < c.Resume.FontPtMin {
		return invalid("resume.font_pt", fmt.Sprintf("%.2f..%.2f", c.Resume.FontPtMin, c.Resume.FontPtMax))
	}
	if c.Resume.MaxPages <= 0 {
		return invalid("resume.max_pages", fmt.Sprintf("%d", c.Resume.MaxPages))
	}
	if c.Browser.MaxTabs <= 0 {
		return invalid("browser.max_tabs", fmt.Sprintf("%d", c.Browser.MaxTabs))
	}
	if slug := strings.TrimSpace(strings.ToLower(c.Workspace.DefaultUser)); slug != "" && !validConfigSlugRE.MatchString(slug) {
		return invalid("workspace.default_user", c.Workspace.DefaultUser)
	}
	if c.Workspace.MaxCandidatesPerRun < 1 {
		return invalid("workspace.max_candidates_per_run", fmt.Sprintf("%d", c.Workspace.MaxCandidatesPerRun))
	}
	if c.Workspace.KBRefreshIntervalHours < 0 || c.Workspace.SourceRefreshIntervalHours < 0 {
		return invalid("workspace", "negative refresh interval")
	}
	if c.Discovery.WebSourceRefreshIntervalHours < 0 || c.Limits.PerCompanyCooldownDays < 0 || c.Schedule.DiscoverEveryHours < 0 || c.Filters.FreshnessMaxDays < 0 {
		return invalid("intervals", "negative day/hour interval")
	}
	if c.Compensation.MinFloor < 0 || c.Compensation.TargetAsk < 0 || (c.Compensation.MinFloor > 0 && c.Compensation.TargetAsk > 0 && c.Compensation.MinFloor > c.Compensation.TargetAsk) {
		return invalid("compensation", fmt.Sprintf("min_floor=%.2f target_ask=%.2f", c.Compensation.MinFloor, c.Compensation.TargetAsk))
	}
	switch c.Automation.OwnWordsPolicy {
	case "", "draft_and_handoff", "skip":
	default:
		return invalid("automation.own_words_policy", c.Automation.OwnWordsPolicy)
	}
	switch c.Answers.EEOPolicy {
	case "", "decline", "from_kb":
	default:
		return invalid("answers.eeo_policy", c.Answers.EEOPolicy)
	}
	switch c.Answers.HowDidYouHear {
	case "", "source_board", "company_site", "referral", "leave_blank":
	default:
		return invalid("answers.how_did_you_hear", c.Answers.HowDidYouHear)
	}
	switch c.Answers.SalaryAnswerStyle {
	case "", "range_plus_ask", "ask_only", "single_ask", "range_only", "negotiable_text", "leave_blank":
	default:
		return invalid("answers.salary_answer_style", c.Answers.SalaryAnswerStyle)
	}
	switch c.Resume.OngoingRoleEnd {
	case "", "current_month":
	default:
		return invalid("resume.ongoing_role_end", c.Resume.OngoingRoleEnd)
	}
	if c.Schedule.DigestTime != "" && !digestTimeRE.MatchString(c.Schedule.DigestTime) {
		return invalid("schedule.digest_time", c.Schedule.DigestTime)
	}
	if err := checkLocalPortConflicts(c.AI.Providers, c.AI.Custom); err != nil {
		return err
	}
	// Reject accidental inline secrets where env-var names are expected.
	if looksLikeSecretValue(c.Database.URLEnv) {
		return domain.NewError(domain.ErrKindValidationFailed, "config.Validate", "database.url_env must name an env var, not contain a DSN", domain.ErrValidationFailed)
	}
	for name, prov := range c.AI.Providers {
		if looksLikeSecretValue(prov.APIKeyEnv) {
			return domain.NewError(domain.ErrKindValidationFailed, "config.Validate", fmt.Sprintf("ai.providers.%s.api_key_env must name an env var, not contain a secret", name), domain.ErrValidationFailed)
		}
		if looksLikeSecretValue(prov.AccountIDEnv) {
			return domain.NewError(domain.ErrKindValidationFailed, "config.Validate", fmt.Sprintf("ai.providers.%s.account_id_env must name an env var, not contain a secret", name), domain.ErrValidationFailed)
		}
	}
	for i, custom := range c.AI.Custom {
		if looksLikeSecretValue(custom.APIKeyEnv) {
			return domain.NewError(domain.ErrKindValidationFailed, "config.Validate", fmt.Sprintf("ai.custom[%d].api_key_env must name an env var, not contain a secret", i), domain.ErrValidationFailed)
		}
	}
	envFields := []struct{ field, val string }{
		{"search.serper_api_key_env", c.Search.SerperAPIKeyEnv},
		{"search.brave_api_key_env", c.Search.BraveAPIKeyEnv},
		{"search.tavily_api_key_env", c.Search.TavilyAPIKeyEnv},
		{"notify.telegram_token_env", c.Notify.TelegramTokenEnv},
		{"notify.telegram_chat_id_env", c.Notify.TelegramChatIDEnv},
	}
	for _, ef := range envFields {
		if looksLikeSecretValue(ef.val) {
			return domain.NewError(domain.ErrKindValidationFailed, "config.Validate", fmt.Sprintf("%s must name an env var, not contain a secret", ef.field), domain.ErrValidationFailed)
		}
	}
	return nil
}

// ResolveDatabaseURL returns the DSN strictly from the configured environment variable.
func (c Config) ResolveDatabaseURL(getenv func(string) string) (string, bool) {
	if getenv == nil {
		getenv = os.Getenv
	}
	if strings.TrimSpace(c.Database.URLEnv) == "" {
		return "", false
	}
	val := strings.TrimSpace(getenv(c.Database.URLEnv))
	return val, val != ""
}

// ResolveSecret returns the env var value without ever placing it in errors or logs.
func ResolveSecret(envName string, getenv func(string) string) (string, bool) {
	if getenv == nil {
		getenv = os.Getenv
	}
	name := strings.TrimSpace(envName)
	if name == "" {
		return "", false
	}
	val := strings.TrimSpace(getenv(name))
	return val, val != ""
}

func (c Config) RenderStarterTOML() string {
	var b strings.Builder
	b.WriteString("# JobMate workspace configuration. Secrets are read strictly from env vars.\n\n")
	if err := toml.NewEncoder(&b).Encode(c); err != nil {
		// Encoding an in-memory Config struct with primitive fields cannot fail.
		panic(fmt.Sprintf("encode starter config: %v", err))
	}
	return b.String()
}

func invalid(field, val string) error {
	return domain.NewError(
		domain.ErrKindValidationFailed,
		"config.Validate",
		fmt.Sprintf("invalid %s: %q", field, val),
		domain.ErrValidationFailed,
	)
}

var (
	validConfigSlugRE = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)
	digestTimeRE      = regexp.MustCompile(`^(?:[01]\d|2[0-3]):[0-5]\d$`)
)

func checkLocalPortConflicts(providers map[string]ProviderConfig, customs []CustomProviderConfig) error {
	seen := make(map[string]string)
	register := func(label, rawURL string) error {
		key := normalizedLoopbackHostPort(rawURL)
		if key == "" || !strings.HasPrefix(key, "127.0.0.1:") {
			return nil
		}
		if prev, exists := seen[key]; exists {
			return domain.NewError(
				domain.ErrKindValidationFailed,
				"config.Validate",
				fmt.Sprintf("%s shares loopback endpoint %s with %s", label, key, prev),
				domain.ErrValidationFailed,
			)
		}
		seen[key] = label
		return nil
	}
	names := make([]string, 0, len(providers))
	for name := range providers {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		p := providers[name]
		if !p.Enabled || p.Disabled {
			continue
		}
		if p.BaseURL != "" {
			if err := register("ai.providers."+name, p.BaseURL); err != nil {
				return err
			}
		}
		if name == "opencode" && p.ServeURL != "" && strings.ToLower(strings.TrimSpace(p.Mode)) != "zen_http" {
			if err := register("ai.providers."+name+".serve_url", p.ServeURL); err != nil {
				return err
			}
		}
	}
	for i, c := range customs {
		if !c.Enabled || c.BaseURL == "" {
			continue
		}
		label := fmt.Sprintf("ai.custom[%d]", i)
		if c.Name != "" {
			label = "ai.custom." + c.Name
		}
		if err := register(label, c.BaseURL); err != nil {
			return err
		}
	}
	return nil
}

func normalizedLoopbackHostPort(rawURL string) string {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || u.Host == "" {
		return ""
	}
	host := strings.ToLower(u.Hostname())
	port := u.Port()
	if port == "" {
		switch strings.ToLower(u.Scheme) {
		case "https":
			port = "443"
		default:
			port = "80"
		}
	}
	switch host {
	case "localhost", "127.0.0.1", "::1", "0.0.0.0":
		return net.JoinHostPort("127.0.0.1", port)
	default:
		return net.JoinHostPort(host, port)
	}
}

func looksLikeSecretValue(s string) bool {
	if s == "" {
		return false
	}
	for _, prefix := range []string{"sk-", "ghp_", "github_pat_", "AIza", "gsk_", "nvapi-", "xoxb-", "xoxp-"} {
		if strings.HasPrefix(s, prefix) {
			return true
		}
	}
	return strings.Contains(s, "://") || strings.Contains(s, "sk-") || strings.ContainsAny(s, " \t\n")
}
