package app

import (
	"context"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/pya-h/JobMate/internal/config"
	"github.com/pya-h/JobMate/internal/domain"
	"github.com/pya-h/JobMate/internal/workspace"
)

// WorkspaceSettingsView is the UI-editable subset of the workspace config,
// rendered as plain current values.
type WorkspaceSettingsView struct {
	ApplyMode                   string   `json:"apply_mode"`
	CoverLetterPolicy           string   `json:"cover_letter_policy"`
	AIMode                      string   `json:"ai_mode"`
	ModelScope                  string   `json:"model_scope"`
	ExecutionMode               string   `json:"execution_mode"`
	BatchSize                   int      `json:"batch_size"`
	PinnedModel                 string   `json:"pinned_model"`
	ForceCheapForTrivial        bool     `json:"force_cheap_for_trivial"`
	CouncilEnabled              bool     `json:"council_enabled"`
	CouncilTrigger              string   `json:"council_trigger"`
	MaxCandidatesPerRun         int      `json:"max_candidates_per_run"`
	KBRefreshIntervalHours      int      `json:"kb_refresh_interval_hours"`
	SourceRefreshIntervalHours  int      `json:"source_refresh_interval_hours"`
	DailyApplyCap               int      `json:"daily_apply_cap"`
	PerCompanyCooldownDays      int      `json:"per_company_cooldown_days"`
	MaxAIRequestsPerRun         int      `json:"max_ai_requests_per_run"`
	DailyCloudTokenBudget       int64    `json:"daily_cloud_token_budget"`
	PrimaryTitles               []string `json:"primary_titles,omitempty"`
	PlanBTitles                 []string `json:"plan_b_titles,omitempty"`
	ExcludedTerms               []string `json:"excluded_terms,omitempty"`
	WorkModes                   []string `json:"work_modes,omitempty"`
	ResidenceCountry            string   `json:"residence_country,omitempty"`
	AllowedRegions              []string `json:"allowed_regions,omitempty"`
	RequiresEOROrContractor     bool     `json:"requires_eor_or_contractor"`
	DeepCountryRestrictionCheck bool     `json:"deep_country_restriction_check"`
	MinTimezoneOverlapHours     int      `json:"min_timezone_overlap_hours"`
	MinScore                    float64  `json:"min_score"`
	FreshnessMaxDays            int      `json:"freshness_max_days"`
	HumanizerEnabled            bool     `json:"humanizer_enabled"`
	LearnFromEdits              bool     `json:"learn_from_edits"`
	SalaryAnswerStyle           string   `json:"salary_answer_style,omitempty"`
	CompCurrency                string   `json:"comp_currency,omitempty"`
	CompPeriod                  string   `json:"comp_period,omitempty"`
	CompMinFloor                float64  `json:"comp_min_floor"`
	CompTargetAsk               float64  `json:"comp_target_ask"`
	ResumeMaxPages              int      `json:"resume_max_pages"`
	RedactPIIForCloud           bool     `json:"redact_pii_for_cloud"`
	AllowTrainingProviders      bool     `json:"allow_training_providers"`
	RespectRobots               bool     `json:"respect_robots"`
	Snowball                    bool     `json:"snowball"`
	ConfigFile                  string   `json:"config_file"`
}

// WorkspaceSettingsPatch carries optional updates; nil fields are left
// unchanged so clients can send partial updates.
type WorkspaceSettingsPatch struct {
	ApplyMode                   *string  `json:"apply_mode"`
	CoverLetterPolicy           *string  `json:"cover_letter_policy"`
	AIMode                      *string  `json:"ai_mode"`
	ModelScope                  *string  `json:"model_scope"`
	ExecutionMode               *string  `json:"execution_mode"`
	BatchSize                   *int     `json:"batch_size"`
	PinnedModel                 *string  `json:"pinned_model"`
	ForceCheapForTrivial        *bool    `json:"force_cheap_for_trivial"`
	CouncilEnabled              *bool    `json:"council_enabled"`
	CouncilTrigger              *string  `json:"council_trigger"`
	MaxCandidatesPerRun         *int     `json:"max_candidates_per_run"`
	KBRefreshIntervalHours      *int     `json:"kb_refresh_interval_hours"`
	SourceRefreshIntervalHours  *int     `json:"source_refresh_interval_hours"`
	DailyApplyCap               *int     `json:"daily_apply_cap"`
	PerCompanyCooldownDays      *int     `json:"per_company_cooldown_days"`
	MaxAIRequestsPerRun         *int     `json:"max_ai_requests_per_run"`
	DailyCloudTokenBudget       *int64   `json:"daily_cloud_token_budget"`
	PrimaryTitles               []string `json:"primary_titles"`
	PlanBTitles                 []string `json:"plan_b_titles"`
	ExcludedTerms               []string `json:"excluded_terms"`
	WorkModes                   []string `json:"work_modes"`
	ResidenceCountry            *string  `json:"residence_country"`
	AllowedRegions              []string `json:"allowed_regions"`
	RequiresEOROrContractor     *bool    `json:"requires_eor_or_contractor"`
	DeepCountryRestrictionCheck *bool    `json:"deep_country_restriction_check"`
	MinTimezoneOverlapHours     *int     `json:"min_timezone_overlap_hours"`
	MinScore                    *float64 `json:"min_score"`
	FreshnessMaxDays            *int     `json:"freshness_max_days"`
	HumanizerEnabled            *bool    `json:"humanizer_enabled"`
	LearnFromEdits              *bool    `json:"learn_from_edits"`
	SalaryAnswerStyle           *string  `json:"salary_answer_style"`
	CompCurrency                *string  `json:"comp_currency"`
	CompPeriod                  *string  `json:"comp_period"`
	CompMinFloor                *float64 `json:"comp_min_floor"`
	CompTargetAsk               *float64 `json:"comp_target_ask"`
	ResumeMaxPages              *int     `json:"resume_max_pages"`
	RedactPIIForCloud           *bool    `json:"redact_pii_for_cloud"`
	AllowTrainingProviders      *bool    `json:"allow_training_providers"`
	RespectRobots               *bool    `json:"respect_robots"`
	Snowball                    *bool    `json:"snowball"`
}

func (s *Service) GetWorkspaceSettings(userSlug string) (WorkspaceSettingsView, error) {
	ws, cfg, err := s.resolveUserAndConfig(userSlug)
	if err != nil {
		return WorkspaceSettingsView{}, err
	}
	return workspaceSettingsView(ws, cfg), nil
}

// UpdateWorkspaceSettings patches the loaded workspace config under the
// workspace lock when Postgres is configured, validates it, and re-renders it
// atomically. Secrets stay strictly in environment variables referenced by name.
func (s *Service) UpdateWorkspaceSettings(ctx context.Context, userSlug string, patch WorkspaceSettingsPatch) (WorkspaceSettingsView, error) {
	ws, cfg, err := s.resolveUserAndConfig(userSlug)
	if err != nil {
		return WorkspaceSettingsView{}, err
	}

	st, owned, _, dbErr := s.openStoreIfAvailable(ctx, cfg)
	if dbErr != nil {
		st = nil
		owned = false
	}
	if owned && st != nil {
		defer st.Close()
	}
	var userID int64
	if st != nil {
		if u, uErr := st.EnsureUser(ctx, ws.UserSlug); uErr == nil {
			userID = u.ID
		} else {
			st = nil
		}
	}

	var out WorkspaceSettingsView
	err = s.withWorkspaceLock(ctx, st, userID, ws.UserSlug, func() error {
		// Re-read config inside the lock so concurrent updates do not clobber each other.
		wsLocked, cfgLocked, rErr := s.resolveUserAndConfig(userSlug)
		if rErr != nil {
			return rErr
		}
		ws = wsLocked
		cfg = cfgLocked

		if patch.ApplyMode != nil {
			mode := domain.ApplyMode(strings.TrimSpace(*patch.ApplyMode))
			switch mode {
			case domain.ApplyModePrepareOnly, domain.ApplyModeConfirmEach, domain.ApplyModeFullAuto:
				cfg.Automation.ApplyMode = mode
			default:
				return invalidSetting("apply_mode", *patch.ApplyMode)
			}
		}
		if patch.CoverLetterPolicy != nil {
			policy := domain.CoverLetterPolicy(strings.TrimSpace(*patch.CoverLetterPolicy))
			switch policy {
			case domain.CoverLetterAlways, domain.CoverLetterWhenAsked, domain.CoverLetterWhenAskedOrUnknown, domain.CoverLetterNever:
				cfg.Automation.CoverLetterPolicy = policy
			default:
				return invalidSetting("cover_letter_policy", *patch.CoverLetterPolicy)
			}
		}
		if patch.AIMode != nil {
			mode := domain.AIMode(strings.TrimSpace(*patch.AIMode))
			switch mode {
			case domain.AIModeAuto, domain.AIModePinned, domain.AIModeOfflineLocalOnly:
				cfg.AI.Mode = mode
			default:
				return invalidSetting("ai.mode", *patch.AIMode)
			}
		}
		if patch.ModelScope != nil {
			sc := domain.AIModelScope(strings.ToLower(strings.TrimSpace(*patch.ModelScope)))
			switch sc {
			case domain.AIModelScopeFree, domain.AIModelScopeAll:
				cfg.AI.ModelScope = sc
			default:
				return invalidSetting("model_scope", *patch.ModelScope)
			}
		}
		if patch.ExecutionMode != nil {
			ex := domain.AIExecutionMode(strings.ToLower(strings.TrimSpace(*patch.ExecutionMode)))
			switch ex {
			case domain.AIExecutionSingle, domain.AIExecutionBatch:
				cfg.AI.ExecutionMode = ex
			default:
				return invalidSetting("execution_mode", *patch.ExecutionMode)
			}
		}
		if patch.BatchSize != nil {
			if *patch.BatchSize < 2 || *patch.BatchSize > 5 {
				return invalidSetting("batch_size", fmt.Sprintf("%d", *patch.BatchSize))
			}
			cfg.AI.BatchSize = *patch.BatchSize
		}
		if patch.PinnedModel != nil {
			cfg.AI.PinnedModel = strings.TrimSpace(*patch.PinnedModel)
		}
		if patch.ForceCheapForTrivial != nil {
			cfg.AI.ForceCheapForTrivial = *patch.ForceCheapForTrivial
		}
		if patch.CouncilEnabled != nil {
			cfg.AI.Council.Enabled = *patch.CouncilEnabled
		}
		if patch.CouncilTrigger != nil {
			tr := domain.CouncilTrigger(strings.TrimSpace(*patch.CouncilTrigger))
			switch tr {
			case domain.CouncilOff, domain.CouncilAutoComplex, domain.CouncilAlways:
				cfg.AI.Council.Trigger = tr
			default:
				return invalidSetting("council_trigger", *patch.CouncilTrigger)
			}
		}
		if err := applyIntPatch("max_candidates_per_run", patch.MaxCandidatesPerRun, &cfg.Workspace.MaxCandidatesPerRun, 1); err != nil {
			return err
		}
		if err := applyIntPatch("kb_refresh_interval_hours", patch.KBRefreshIntervalHours, &cfg.Workspace.KBRefreshIntervalHours, 0); err != nil {
			return err
		}
		if err := applyIntPatch("source_refresh_interval_hours", patch.SourceRefreshIntervalHours, &cfg.Workspace.SourceRefreshIntervalHours, 0); err != nil {
			return err
		}
		if err := applyIntPatch("daily_apply_cap", patch.DailyApplyCap, &cfg.Limits.DailyApplyCap, 0); err != nil {
			return err
		}
		if err := applyIntPatch("per_company_cooldown_days", patch.PerCompanyCooldownDays, &cfg.Limits.PerCompanyCooldownDays, 0); err != nil {
			return err
		}
		if err := applyIntPatch("max_ai_requests_per_run", patch.MaxAIRequestsPerRun, &cfg.Limits.MaxAIRequestsPerRun, 0); err != nil {
			return err
		}
		if patch.DailyCloudTokenBudget != nil {
			if *patch.DailyCloudTokenBudget < 0 {
				return invalidSetting("daily_cloud_token_budget", fmt.Sprintf("%d", *patch.DailyCloudTokenBudget))
			}
			cfg.Limits.DailyCloudTokenBudget = *patch.DailyCloudTokenBudget
		}
		if patch.PrimaryTitles != nil {
			cfg.Filters.PrimaryTitles = cleanStringList(patch.PrimaryTitles)
		}
		if patch.PlanBTitles != nil {
			cfg.Filters.PlanBTitles = cleanStringList(patch.PlanBTitles)
		}
		if patch.ExcludedTerms != nil {
			cfg.Filters.ExcludedTerms = cleanStringList(patch.ExcludedTerms)
		}
		if patch.WorkModes != nil {
			cfg.Filters.WorkModes = cleanStringList(patch.WorkModes)
		}
		if patch.ResidenceCountry != nil {
			cfg.Filters.Location.ResidenceCountry = strings.TrimSpace(*patch.ResidenceCountry)
		}
		if patch.AllowedRegions != nil {
			cfg.Filters.Location.AllowedRegions = cleanStringList(patch.AllowedRegions)
		}
		if patch.RequiresEOROrContractor != nil {
			cfg.Filters.Location.RequiresEOROrContractor = *patch.RequiresEOROrContractor
		}
		if patch.DeepCountryRestrictionCheck != nil {
			cfg.Filters.Location.DeepCountryRestrictionCheck = *patch.DeepCountryRestrictionCheck
		}
		if err := applyIntPatch("min_timezone_overlap_hours", patch.MinTimezoneOverlapHours, &cfg.Filters.Location.MinTimezoneOverlapHours, 0); err != nil {
			return err
		}
		if patch.MinScore != nil {
			if *patch.MinScore < 0 || *patch.MinScore > 100 {
				return invalidSetting("min_score", fmt.Sprintf("%.2f", *patch.MinScore))
			}
			cfg.Filters.MinScore = *patch.MinScore
		}
		if err := applyIntPatch("freshness_max_days", patch.FreshnessMaxDays, &cfg.Filters.FreshnessMaxDays, 0); err != nil {
			return err
		}
		if patch.HumanizerEnabled != nil {
			cfg.Humanizer.Enabled = *patch.HumanizerEnabled
		}
		if patch.LearnFromEdits != nil {
			cfg.Humanizer.LearnFromEdits = *patch.LearnFromEdits
		}
		if patch.SalaryAnswerStyle != nil {
			cfg.Answers.SalaryAnswerStyle = strings.TrimSpace(*patch.SalaryAnswerStyle)
		}
		if patch.CompCurrency != nil {
			cfg.Compensation.Currency = strings.ToUpper(strings.TrimSpace(*patch.CompCurrency))
		}
		if patch.CompPeriod != nil {
			p := strings.ToLower(strings.TrimSpace(*patch.CompPeriod))
			switch p {
			case "", "annual", "monthly", "hourly":
				cfg.Compensation.Period = p
			default:
				return invalidSetting("comp_period", *patch.CompPeriod)
			}
		}
		if patch.CompMinFloor != nil {
			if *patch.CompMinFloor < 0 {
				return invalidSetting("comp_min_floor", fmt.Sprintf("%.2f", *patch.CompMinFloor))
			}
			cfg.Compensation.MinFloor = *patch.CompMinFloor
		}
		if patch.CompTargetAsk != nil {
			if *patch.CompTargetAsk < 0 {
				return invalidSetting("comp_target_ask", fmt.Sprintf("%.2f", *patch.CompTargetAsk))
			}
			cfg.Compensation.TargetAsk = *patch.CompTargetAsk
		}
		if err := applyIntPatch("resume_max_pages", patch.ResumeMaxPages, &cfg.Resume.MaxPages, 1); err != nil {
			return err
		}
		if patch.RedactPIIForCloud != nil {
			cfg.Privacy.RedactPIIForCloud = *patch.RedactPIIForCloud
		}
		if patch.AllowTrainingProviders != nil {
			cfg.Privacy.AllowTrainingProviders = *patch.AllowTrainingProviders
		}
		if patch.RespectRobots != nil {
			cfg.Sources.RespectRobots = *patch.RespectRobots
		}
		if patch.Snowball != nil {
			cfg.Sources.Snowball = *patch.Snowball
		}

		if _, statErr := os.Stat(ws.ConfigFile); os.IsNotExist(statErr) {
			cfg.Workspace.WorkspacesRoot = ws.Root
			cfg.Workspace.DefaultUser = ws.UserSlug
		} else if statErr != nil {
			return fmt.Errorf("stat config: %w", statErr)
		}
		if err := cfg.Validate(); err != nil {
			return fmt.Errorf("invalid settings: %w", err)
		}
		if err := ws.EnsureDirs(); err != nil {
			return fmt.Errorf("ensure workspace dirs: %w", err)
		}
		if err := atomicWriteFile(ws.ConfigFile, []byte(cfg.RenderStarterTOML()), 0o600); err != nil {
			return fmt.Errorf("write config: %w", err)
		}
		out = workspaceSettingsView(ws, cfg)
		return nil
	})
	if err != nil {
		return WorkspaceSettingsView{}, err
	}
	s.events.Emit(Event{
		Kind:      EventProgress,
		Stage:     "workspace",
		Message:   "workspace settings updated",
		UserSlug:  ws.UserSlug,
		Timestamp: time.Now().UTC(),
	})
	return out, nil
}

func cleanStringList(items []string) []string {
	out := make([]string, 0, len(items))
	for _, it := range items {
		if t := strings.TrimSpace(it); t != "" {
			out = append(out, t)
		}
	}
	return out
}

func workspaceSettingsView(ws workspace.Paths, cfg config.Config) WorkspaceSettingsView {
	scope := cfg.AI.ModelScope
	if scope == "" {
		scope = domain.AIModelScopeFree
	}
	execMode := cfg.AI.ExecutionMode
	if execMode == "" {
		execMode = domain.AIExecutionSingle
	}
	batchSize := cfg.AI.BatchSize
	if batchSize == 0 {
		batchSize = 3
	}
	return WorkspaceSettingsView{
		ApplyMode:                   string(cfg.Automation.ApplyMode),
		CoverLetterPolicy:           string(cfg.Automation.CoverLetterPolicy),
		AIMode:                      string(cfg.AI.Mode),
		ModelScope:                  string(scope),
		ExecutionMode:               string(execMode),
		BatchSize:                   batchSize,
		PinnedModel:                 cfg.AI.PinnedModel,
		ForceCheapForTrivial:        cfg.AI.ForceCheapForTrivial,
		CouncilEnabled:              cfg.AI.Council.Enabled,
		CouncilTrigger:              string(cfg.AI.Council.Trigger),
		MaxCandidatesPerRun:         cfg.Workspace.MaxCandidatesPerRun,
		KBRefreshIntervalHours:      cfg.Workspace.KBRefreshIntervalHours,
		SourceRefreshIntervalHours:  cfg.Workspace.SourceRefreshIntervalHours,
		DailyApplyCap:               cfg.Limits.DailyApplyCap,
		PerCompanyCooldownDays:      cfg.Limits.PerCompanyCooldownDays,
		MaxAIRequestsPerRun:         cfg.Limits.MaxAIRequestsPerRun,
		DailyCloudTokenBudget:       cfg.Limits.DailyCloudTokenBudget,
		PrimaryTitles:               cfg.Filters.PrimaryTitles,
		PlanBTitles:                 cfg.Filters.PlanBTitles,
		ExcludedTerms:               cfg.Filters.ExcludedTerms,
		WorkModes:                   cfg.Filters.WorkModes,
		ResidenceCountry:            cfg.Filters.Location.ResidenceCountry,
		AllowedRegions:              cfg.Filters.Location.AllowedRegions,
		RequiresEOROrContractor:     cfg.Filters.Location.RequiresEOROrContractor,
		DeepCountryRestrictionCheck: cfg.Filters.Location.DeepCountryRestrictionCheck,
		MinTimezoneOverlapHours:     cfg.Filters.Location.MinTimezoneOverlapHours,
		MinScore:                    cfg.Filters.MinScore,
		FreshnessMaxDays:            cfg.Filters.FreshnessMaxDays,
		HumanizerEnabled:            cfg.Humanizer.Enabled,
		LearnFromEdits:              cfg.Humanizer.LearnFromEdits,
		SalaryAnswerStyle:           cfg.Answers.SalaryAnswerStyle,
		CompCurrency:                cfg.Compensation.Currency,
		CompPeriod:                  cfg.Compensation.Period,
		CompMinFloor:                cfg.Compensation.MinFloor,
		CompTargetAsk:               cfg.Compensation.TargetAsk,
		ResumeMaxPages:              cfg.Resume.MaxPages,
		RedactPIIForCloud:           cfg.Privacy.RedactPIIForCloud,
		AllowTrainingProviders:      cfg.Privacy.AllowTrainingProviders,
		RespectRobots:               cfg.Sources.RespectRobots,
		Snowball:                    cfg.Sources.Snowball,
		ConfigFile:                  ws.ConfigFile,
	}
}

func invalidSetting(field, value string) error {
	return domain.NewError(
		domain.ErrKindValidationFailed,
		"app.UpdateWorkspaceSettings",
		fmt.Sprintf("invalid %s %q", field, value),
		domain.ErrValidationFailed,
	)
}

func applyIntPatch(name string, patch *int, dst *int, minValue int) error {
	if patch == nil {
		return nil
	}
	if *patch < minValue {
		return domain.NewError(
			domain.ErrKindValidationFailed,
			"app.UpdateWorkspaceSettings",
			fmt.Sprintf("invalid %s %d: must be >= %d", name, *patch, minValue),
			domain.ErrValidationFailed,
		)
	}
	*dst = *patch
	return nil
}
