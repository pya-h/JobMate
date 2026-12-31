package app_test

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/pya-h/JobMate/internal/app"
	"github.com/pya-h/JobMate/internal/config"
	"github.com/pya-h/JobMate/internal/domain"
	"github.com/pya-h/JobMate/internal/ports"
	"github.com/pya-h/JobMate/internal/testkit"
	"github.com/pya-h/JobMate/internal/workspace"
)

func settingsStringPtr(v string) *string { return &v }
func settingsIntPtr(v int) *int          { return &v }
func settingsBoolPtr(v bool) *bool       { return &v }

func newSettingsTestService(root string) *app.Service {
	return app.NewService(app.Options{
		WorkspacesRoot:     root,
		Getenv:             func(string) string { return "" },
		DisableAIProviders: true,
		DisableWebSearch:   true,
	})
}

func TestUpdateWorkspaceSettingsRejectsInvalidPatches(t *testing.T) {
	root := t.TempDir()
	svc := newSettingsTestService(root)
	ws, err := workspace.Resolve(root, "alice")
	if err != nil {
		t.Fatalf("workspace.Resolve: %v", err)
	}
	if _, err := svc.InitWorkspace(context.Background(), "alice"); err != nil {
		t.Fatalf("InitWorkspace: %v", err)
	}
	before, err := os.ReadFile(ws.ConfigFile)
	if err != nil {
		t.Fatalf("read config before: %v", err)
	}

	cases := []struct {
		name  string
		patch app.WorkspaceSettingsPatch
	}{
		{"bad apply mode", app.WorkspaceSettingsPatch{ApplyMode: settingsStringPtr("nonsense")}},
		{"bad cover letter policy", app.WorkspaceSettingsPatch{CoverLetterPolicy: settingsStringPtr("sometimes")}},
		{"bad ai mode", app.WorkspaceSettingsPatch{AIMode: settingsStringPtr("fastest")}},
		{"bad model scope", app.WorkspaceSettingsPatch{ModelScope: settingsStringPtr("vip")}},
		{"bad execution mode", app.WorkspaceSettingsPatch{ExecutionMode: settingsStringPtr("swarm")}},
		{"bad batch size low", app.WorkspaceSettingsPatch{BatchSize: settingsIntPtr(1)}},
		{"bad batch size high", app.WorkspaceSettingsPatch{BatchSize: settingsIntPtr(6)}},
		{"pinned without model", app.WorkspaceSettingsPatch{AIMode: settingsStringPtr(string(domain.AIModePinned))}},
		{"zero max candidates", app.WorkspaceSettingsPatch{MaxCandidatesPerRun: settingsIntPtr(0)}},
		{"negative kb refresh", app.WorkspaceSettingsPatch{KBRefreshIntervalHours: settingsIntPtr(-1)}},
		{"negative source refresh", app.WorkspaceSettingsPatch{SourceRefreshIntervalHours: settingsIntPtr(-1)}},
		{"negative daily cap", app.WorkspaceSettingsPatch{DailyApplyCap: settingsIntPtr(-1)}},
		{"negative max ai requests", app.WorkspaceSettingsPatch{MaxAIRequestsPerRun: settingsIntPtr(-1)}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := svc.UpdateWorkspaceSettings(context.Background(), "alice", tc.patch); !domain.IsKind(err, domain.ErrKindValidationFailed) {
				t.Fatalf("got err %v, want ValidationFailed", err)
			}
			after, err := os.ReadFile(ws.ConfigFile)
			if err != nil {
				t.Fatalf("read config after: %v", err)
			}
			if !bytes.Equal(after, before) {
				t.Fatalf("invalid patch rewrote config file")
			}
		})
	}
}

func TestUpdateWorkspaceSettingsInitializesPersistsAndAllowsZeroValues(t *testing.T) {
	root := t.TempDir()
	svc := newSettingsTestService(root)

	view, err := svc.UpdateWorkspaceSettings(context.Background(), "alice", app.WorkspaceSettingsPatch{
		ApplyMode:                  settingsStringPtr(string(domain.ApplyModeConfirmEach)),
		CoverLetterPolicy:          settingsStringPtr(string(domain.CoverLetterNever)),
		AIMode:                     settingsStringPtr(string(domain.AIModePinned)),
		PinnedModel:                settingsStringPtr("  openrouter/model-x  "),
		MaxCandidatesPerRun:        settingsIntPtr(5),
		KBRefreshIntervalHours:     settingsIntPtr(0),
		SourceRefreshIntervalHours: settingsIntPtr(0),
		DailyApplyCap:              settingsIntPtr(0),
		MaxAIRequestsPerRun:        settingsIntPtr(0),
		RedactPIIForCloud:          settingsBoolPtr(false),
		AllowTrainingProviders:     settingsBoolPtr(true),
		RespectRobots:              settingsBoolPtr(false),
	})
	if err != nil {
		t.Fatalf("UpdateWorkspaceSettings: %v", err)
	}
	ws, err := workspace.Resolve(root, "alice")
	if err != nil {
		t.Fatalf("workspace.Resolve: %v", err)
	}
	if view.ApplyMode != string(domain.ApplyModeConfirmEach) ||
		view.CoverLetterPolicy != string(domain.CoverLetterNever) ||
		view.AIMode != string(domain.AIModePinned) ||
		view.PinnedModel != "openrouter/model-x" ||
		view.MaxCandidatesPerRun != 5 ||
		view.KBRefreshIntervalHours != 0 ||
		view.SourceRefreshIntervalHours != 0 ||
		view.DailyApplyCap != 0 ||
		view.MaxAIRequestsPerRun != 0 ||
		view.RedactPIIForCloud ||
		!view.AllowTrainingProviders ||
		view.RespectRobots ||
		view.ConfigFile != ws.ConfigFile {
		t.Fatalf("unexpected updated view: %+v", view)
	}

	info, err := os.Stat(ws.ConfigFile)
	if err != nil {
		t.Fatalf("stat config: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("config mode = %o, want 0600", info.Mode().Perm())
	}
	loaded, err := config.Load(ws.ConfigFile)
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}
	if loaded.Workspace.WorkspacesRoot != ws.Root || loaded.Workspace.DefaultUser != "alice" {
		t.Fatalf("workspace identity not initialized: root=%q user=%q", loaded.Workspace.WorkspacesRoot, loaded.Workspace.DefaultUser)
	}
	if loaded.Limits.PerCompanyCooldownDays != config.Default().Limits.PerCompanyCooldownDays {
		t.Fatalf("unpatched defaults not preserved: %+v", loaded.Limits)
	}

	updated, err := svc.UpdateWorkspaceSettings(context.Background(), "alice", app.WorkspaceSettingsPatch{
		MaxAIRequestsPerRun: settingsIntPtr(12),
	})
	if err != nil {
		t.Fatalf("partial UpdateWorkspaceSettings: %v", err)
	}
	if updated.ApplyMode != view.ApplyMode ||
		updated.CoverLetterPolicy != view.CoverLetterPolicy ||
		updated.AIMode != view.AIMode ||
		updated.PinnedModel != view.PinnedModel ||
		updated.MaxCandidatesPerRun != view.MaxCandidatesPerRun ||
		updated.KBRefreshIntervalHours != 0 ||
		updated.SourceRefreshIntervalHours != 0 ||
		updated.DailyApplyCap != 0 ||
		updated.MaxAIRequestsPerRun != 12 ||
		updated.RedactPIIForCloud != view.RedactPIIForCloud ||
		updated.AllowTrainingProviders != view.AllowTrainingProviders ||
		updated.RespectRobots != view.RespectRobots {
		t.Fatalf("partial patch did not preserve prior values: %+v", updated)
	}

	fresh := newSettingsTestService(root)
	reloaded, err := fresh.GetWorkspaceSettings("alice")
	if err != nil {
		t.Fatalf("GetWorkspaceSettings: %v", err)
	}
	if !reflect.DeepEqual(reloaded, updated) {
		t.Fatalf("persisted settings mismatch:\n got %+v\nwant %+v", reloaded, updated)
	}

	budget := int64(250000)
	floor := 80000.0
	adv, err := svc.UpdateWorkspaceSettings(context.Background(), "alice", app.WorkspaceSettingsPatch{
		ModelScope:                  settingsStringPtr("all"),
		ExecutionMode:               settingsStringPtr("batch"),
		BatchSize:                   settingsIntPtr(4),
		PerCompanyCooldownDays:      settingsIntPtr(21),
		DailyCloudTokenBudget:       &budget,
		PlanBTitles:                 []string{"Platform Engineer"},
		ExcludedTerms:               []string{"unpaid", "intern"},
		AllowedRegions:              []string{"Worldwide", "EMEA"},
		RequiresEOROrContractor:     settingsBoolPtr(true),
		DeepCountryRestrictionCheck: settingsBoolPtr(true),
		MinTimezoneOverlapHours:     settingsIntPtr(4),
		CompMinFloor:                &floor,
		ResumeMaxPages:              settingsIntPtr(2),
		Snowball:                    settingsBoolPtr(false),
	})
	if err != nil {
		t.Fatalf("advanced UpdateWorkspaceSettings: %v", err)
	}
	if adv.ModelScope != "all" || adv.ExecutionMode != "batch" || adv.BatchSize != 4 ||
		adv.PerCompanyCooldownDays != 21 || adv.DailyCloudTokenBudget != 250000 ||
		len(adv.PlanBTitles) != 1 || len(adv.ExcludedTerms) != 2 || len(adv.AllowedRegions) != 2 ||
		!adv.RequiresEOROrContractor || !adv.DeepCountryRestrictionCheck ||
		adv.MinTimezoneOverlapHours != 4 || adv.CompMinFloor != 80000 ||
		adv.ResumeMaxPages != 2 || adv.Snowball {
		t.Fatalf("advanced settings mismatch: %+v", adv)
	}
}

func TestGetKBIdentitySummaryCountsTopSkillsAndOpenQuestions(t *testing.T) {
	root := t.TempDir()
	svc := newSettingsTestService(root)
	if _, err := svc.InitWorkspace(context.Background(), "alice"); err != nil {
		t.Fatalf("InitWorkspace: %v", err)
	}
	ws, err := workspace.Resolve(root, "alice")
	if err != nil {
		t.Fatalf("workspace.Resolve: %v", err)
	}
	profile := strings.Join([]string{
		"## Identity",
		"Full Name: Alice Example",
		"Email: alice@example.test",
		"",
		"## Skills",
		"- Go | production | 5 | 2026",
		"- Rust | project | 2 | 2025",
		"- PostgreSQL | production | 4 | 2026",
		"- Kubernetes | exposure | 1 | 2024",
		"- Terraform | project | 2 | 2024",
		"- Redis | production | 3 | 2025",
		"- gRPC | production | 3 | 2025",
		"- Linux | production | 6 | 2026",
		"- Docker | production | 5 | 2026",
		"- | production | 1 | 2026",
		"",
		"## Experience",
		"### Senior Backend Engineer @ Acme (2023-01 - 2026-06)",
		"- Built reliable APIs.",
		"",
		"## Education",
		"### BSc Computer Science @ Example University (2015 - 2019)",
		"",
		"## Proud projects",
		"### QueueMesh",
		"- Summary: Distributed job queue.",
		"",
		"## Complex problems",
		"### Retry Storm",
		"- Root cause: retries exhausted the pool.",
	}, "\n")
	if err := os.WriteFile(filepath.Join(ws.KBDir, "profile.md"), []byte(profile), 0o600); err != nil {
		t.Fatalf("write profile: %v", err)
	}
	questions := []ports.PendingQuestion{
		{ID: "q-open", Question: "Preferred work mode?", Status: "pending", CreatedAt: testkit.FixedUTC},
		{ID: "q-done", Question: "Notice period?", Status: "answered", Answer: "2 weeks", CreatedAt: testkit.FixedUTC},
	}
	data, err := json.Marshal(questions)
	if err != nil {
		t.Fatalf("marshal questions: %v", err)
	}
	if err := os.WriteFile(filepath.Join(ws.StateDir, "pending_questions.json"), data, 0o600); err != nil {
		t.Fatalf("write questions: %v", err)
	}

	sum, err := svc.GetKBIdentitySummary(context.Background(), "alice")
	if err != nil {
		t.Fatalf("GetKBIdentitySummary: %v", err)
	}
	if sum.Identity.FullName != "Alice Example" || sum.Identity.Email != "alice@example.test" {
		t.Fatalf("unexpected identity: %+v", sum.Identity)
	}
	if sum.SkillsCount != 9 {
		t.Fatalf("SkillsCount = %d, want 9", sum.SkillsCount)
	}
	wantTop := []string{"Go", "Rust", "PostgreSQL", "Kubernetes", "Terraform", "Redis", "gRPC", "Linux"}
	if !reflect.DeepEqual(sum.TopSkills, wantTop) {
		t.Fatalf("TopSkills = %v, want %v", sum.TopSkills, wantTop)
	}
	if sum.ExperienceCount != 1 || sum.EducationCount != 1 ||
		sum.ProudProjectsCount != 1 || sum.SolvedProblemsCount != 1 {
		t.Fatalf("unexpected KB counts: %+v", sum)
	}
	if len(sum.OpenQuestions) != 1 || sum.OpenQuestions[0].ID != "q-open" {
		t.Fatalf("OpenQuestions = %+v, want only q-open", sum.OpenQuestions)
	}
	if sum.CompiledAt.IsZero() {
		t.Fatalf("CompiledAt is zero")
	}
	if sum.VoiceAvgSentenceLen <= 0 {
		t.Fatalf("VoiceAvgSentenceLen = %v, want > 0 from user prose samples", sum.VoiceAvgSentenceLen)
	}
}

func TestGetKBIdentitySummaryRecompilesStaleCache(t *testing.T) {
	root := t.TempDir()
	svc := newSettingsTestService(root)
	if _, err := svc.InitWorkspace(context.Background(), "alice"); err != nil {
		t.Fatalf("InitWorkspace: %v", err)
	}
	ws, err := workspace.Resolve(root, "alice")
	if err != nil {
		t.Fatalf("workspace.Resolve: %v", err)
	}
	profile := "## Identity\nFull Name: Fresh Name\nEmail: fresh@example.test\n\n## Skills\n- Go | production | 5 | 2026\n"
	if err := os.WriteFile(filepath.Join(ws.KBDir, "profile.md"), []byte(profile), 0o600); err != nil {
		t.Fatalf("write profile: %v", err)
	}
	stale, err := json.Marshal(domain.CompiledKB{
		SchemaVersion: 2,
		CompiledAt:    testkit.FixedUTC,
		Identity:      domain.Identity{FullName: "Stale Name"},
	})
	if err != nil {
		t.Fatalf("marshal stale cache: %v", err)
	}
	if err := os.WriteFile(filepath.Join(ws.StateDir, "compiled_kb.json"), stale, 0o600); err != nil {
		t.Fatalf("write stale cache: %v", err)
	}

	sum, err := svc.GetKBIdentitySummary(context.Background(), "alice")
	if err != nil {
		t.Fatalf("GetKBIdentitySummary: %v", err)
	}
	if sum.Identity.FullName != "Fresh Name" {
		t.Fatalf("identity = %q, want Fresh Name", sum.Identity.FullName)
	}
	if sum.SkillsCount != 1 {
		t.Fatalf("SkillsCount = %d, want 1", sum.SkillsCount)
	}
}
