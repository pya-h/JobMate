package app

import (
	"fmt"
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
			return WorkspaceSettingsView{}, fmt.Errorf("invalid apply_mode %q", strings.TrimSpace(*patch.ApplyMode))
		}
	}
	if patch.CoverLetterPolicy != nil {
		policy := domain.CoverLetterPolicy(strings.TrimSpace(*patch.CoverLetterPolicy))
		switch policy {
		case domain.CoverLetterAlways, domain.CoverLetterWhenAsked, domain.CoverLetterWhenAskedOrUnknown, domain.CoverLetterNever:
			cfg.Automation.CoverLetterPolicy = policy
		default:
			return WorkspaceSettingsView{}, fmt.Errorf("invalid cover_letter_policy %q", strings.TrimSpace(*patch.CoverLetterPolicy))
		}
	}
	if patch.AIMode != nil {
		mode := domain.AIMode(strings.TrimSpace(*patch.AIMode))
		switch mode {
		case domain.AIModeAuto, domain.AIModePinned, domain.AIModeOfflineLocalOnly:
			cfg.AI.Mode = mode
		default:
			return WorkspaceSettingsView{}, fmt.Errorf("invalid ai.mode %q", strings.TrimSpace(*patch.AIMode))
		}
	}
	if patch.PinnedModel != nil {
		cfg.AI.PinnedModel = strings.TrimSpace(*patch.PinnedModel)
	}
	if err := applyPositiveIntPatch("max_candidates_per_run", patch.MaxCandidatesPerRun, &cfg.Workspace.MaxCandidatesPerRun); err != nil {
		return WorkspaceSettingsView{}, err
	}
	if err := applyPositiveIntPatch("kb_refresh_interval_hours", patch.KBRefreshIntervalHours, &cfg.Workspace.KBRefreshIntervalHours); err != nil {
		return WorkspaceSettingsView{}, err
	}
	if err := applyPositiveIntPatch("source_refresh_interval_hours", patch.SourceRefreshIntervalHours, &cfg.Workspace.SourceRefreshIntervalHours); err != nil {
		return WorkspaceSettingsView{}, err
	}
	if patch.DailyApplyCap != nil {
		if *patch.DailyApplyCap < 0 {
			return WorkspaceSettingsView{}, fmt.Errorf("invalid daily_apply_cap %d", *patch.DailyApplyCap)
		}
		cfg.Limits.DailyApplyCap = *patch.DailyApplyCap
	}
	if err := applyPositiveIntPatch("max_ai_requests_per_run", patch.MaxAIRequestsPerRun, &cfg.Limits.MaxAIRequestsPerRun); err != nil {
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

	if err := cfg.Validate(); err != nil {
		return WorkspaceSettingsView{}, fmt.Errorf("invalid settings: %w", err)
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

func applyPositiveIntPatch(name string, patch *int, dst *int) error {
	if patch == nil {
		return nil
	}
	if *patch <= 0 {
		return fmt.Errorf("invalid %s %d: must be positive", name, *patch)
	}
	*dst = *patch
	return nil
}
