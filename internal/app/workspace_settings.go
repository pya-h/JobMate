package app

import (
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
	ApplyMode                  string `json:"apply_mode"`
	CoverLetterPolicy          string `json:"cover_letter_policy"`
	AIMode                     string `json:"ai_mode"`
	PinnedModel                string `json:"pinned_model"`
	MaxCandidatesPerRun        int    `json:"max_candidates_per_run"`
	KBRefreshIntervalHours     int    `json:"kb_refresh_interval_hours"`
	SourceRefreshIntervalHours int    `json:"source_refresh_interval_hours"`
	DailyApplyCap              int    `json:"daily_apply_cap"`
	MaxAIRequestsPerRun        int    `json:"max_ai_requests_per_run"`
	RedactPIIForCloud          bool   `json:"redact_pii_for_cloud"`
	AllowTrainingProviders     bool   `json:"allow_training_providers"`
	RespectRobots              bool   `json:"respect_robots"`
	ConfigFile                 string `json:"config_file"`
}

// WorkspaceSettingsPatch carries optional updates; nil fields are left
// unchanged so clients can send partial updates.
type WorkspaceSettingsPatch struct {
	ApplyMode                  *string `json:"apply_mode"`
	CoverLetterPolicy          *string `json:"cover_letter_policy"`
	AIMode                     *string `json:"ai_mode"`
	PinnedModel                *string `json:"pinned_model"`
	MaxCandidatesPerRun        *int    `json:"max_candidates_per_run"`
	KBRefreshIntervalHours     *int    `json:"kb_refresh_interval_hours"`
	SourceRefreshIntervalHours *int    `json:"source_refresh_interval_hours"`
	DailyApplyCap              *int    `json:"daily_apply_cap"`
	MaxAIRequestsPerRun        *int    `json:"max_ai_requests_per_run"`
	RedactPIIForCloud          *bool   `json:"redact_pii_for_cloud"`
	AllowTrainingProviders     *bool   `json:"allow_training_providers"`
	RespectRobots              *bool   `json:"respect_robots"`
}

func (s *Service) GetWorkspaceSettings(userSlug string) (WorkspaceSettingsView, error) {
	ws, cfg, err := s.resolveUserAndConfig(userSlug)
	if err != nil {
		return WorkspaceSettingsView{}, err
	}
	return workspaceSettingsView(ws, cfg), nil
}

// UpdateWorkspaceSettings patches the loaded workspace config, validates it,
// and re-renders it to the workspace config file. Secrets are never touched:
// they stay in environment variables referenced by name.
func (s *Service) UpdateWorkspaceSettings(userSlug string, patch WorkspaceSettingsPatch) (WorkspaceSettingsView, error) {
	ws, cfg, err := s.resolveUserAndConfig(userSlug)
	if err != nil {
		return WorkspaceSettingsView{}, err
	}

	if patch.ApplyMode != nil {
		mode := domain.ApplyMode(strings.TrimSpace(*patch.ApplyMode))
		switch mode {
		case domain.ApplyModePrepareOnly, domain.ApplyModeConfirmEach, domain.ApplyModeFullAuto:
			cfg.Automation.ApplyMode = mode
		default:
			return WorkspaceSettingsView{}, invalidSetting("apply_mode", *patch.ApplyMode)
		}
	}
	if patch.CoverLetterPolicy != nil {
		policy := domain.CoverLetterPolicy(strings.TrimSpace(*patch.CoverLetterPolicy))
		switch policy {
		case domain.CoverLetterAlways, domain.CoverLetterWhenAsked, domain.CoverLetterWhenAskedOrUnknown, domain.CoverLetterNever:
			cfg.Automation.CoverLetterPolicy = policy
		default:
			return WorkspaceSettingsView{}, invalidSetting("cover_letter_policy", *patch.CoverLetterPolicy)
		}
	}
	if patch.AIMode != nil {
		mode := domain.AIMode(strings.TrimSpace(*patch.AIMode))
		switch mode {
		case domain.AIModeAuto, domain.AIModePinned, domain.AIModeOfflineLocalOnly:
			cfg.AI.Mode = mode
		default:
			return WorkspaceSettingsView{}, invalidSetting("ai.mode", *patch.AIMode)
		}
	}
	if patch.PinnedModel != nil {
		cfg.AI.PinnedModel = strings.TrimSpace(*patch.PinnedModel)
	}
	if err := applyIntPatch("max_candidates_per_run", patch.MaxCandidatesPerRun, &cfg.Workspace.MaxCandidatesPerRun, 1); err != nil {
		return WorkspaceSettingsView{}, err
	}
	if err := applyIntPatch("kb_refresh_interval_hours", patch.KBRefreshIntervalHours, &cfg.Workspace.KBRefreshIntervalHours, 0); err != nil {
		return WorkspaceSettingsView{}, err
	}
	if err := applyIntPatch("source_refresh_interval_hours", patch.SourceRefreshIntervalHours, &cfg.Workspace.SourceRefreshIntervalHours, 0); err != nil {
		return WorkspaceSettingsView{}, err
	}
	if err := applyIntPatch("daily_apply_cap", patch.DailyApplyCap, &cfg.Limits.DailyApplyCap, 0); err != nil {
		return WorkspaceSettingsView{}, err
	}
	if err := applyIntPatch("max_ai_requests_per_run", patch.MaxAIRequestsPerRun, &cfg.Limits.MaxAIRequestsPerRun, 0); err != nil {
		return WorkspaceSettingsView{}, err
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

	if _, statErr := os.Stat(ws.ConfigFile); os.IsNotExist(statErr) {
		cfg.Workspace.WorkspacesRoot = ws.Root
		cfg.Workspace.DefaultUser = ws.UserSlug
	} else if statErr != nil {
		return WorkspaceSettingsView{}, fmt.Errorf("stat config: %w", statErr)
	}
	if err := cfg.Validate(); err != nil {
		return WorkspaceSettingsView{}, fmt.Errorf("invalid settings: %w", err)
	}
	if err := ws.EnsureDirs(); err != nil {
		return WorkspaceSettingsView{}, fmt.Errorf("ensure workspace dirs: %w", err)
	}
	if err := atomicWriteFile(ws.ConfigFile, []byte(cfg.RenderStarterTOML()), 0o600); err != nil {
		return WorkspaceSettingsView{}, fmt.Errorf("write config: %w", err)
	}
	s.events.Emit(Event{
		Kind:      EventProgress,
		Stage:     "workspace",
		Message:   "workspace settings updated",
		UserSlug:  ws.UserSlug,
		Timestamp: time.Now().UTC(),
	})
	return s.GetWorkspaceSettings(userSlug)
}

func workspaceSettingsView(ws workspace.Paths, cfg config.Config) WorkspaceSettingsView {
	return WorkspaceSettingsView{
		ApplyMode:                  string(cfg.Automation.ApplyMode),
		CoverLetterPolicy:          string(cfg.Automation.CoverLetterPolicy),
		AIMode:                     string(cfg.AI.Mode),
		PinnedModel:                cfg.AI.PinnedModel,
		MaxCandidatesPerRun:        cfg.Workspace.MaxCandidatesPerRun,
		KBRefreshIntervalHours:     cfg.Workspace.KBRefreshIntervalHours,
		SourceRefreshIntervalHours: cfg.Workspace.SourceRefreshIntervalHours,
		DailyApplyCap:              cfg.Limits.DailyApplyCap,
		MaxAIRequestsPerRun:        cfg.Limits.MaxAIRequestsPerRun,
		RedactPIIForCloud:          cfg.Privacy.RedactPIIForCloud,
		AllowTrainingProviders:     cfg.Privacy.AllowTrainingProviders,
		RespectRobots:              cfg.Sources.RespectRobots,
		ConfigFile:                 ws.ConfigFile,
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
