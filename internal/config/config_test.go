package config_test

import (
	"strings"
	"testing"

	"github.com/pya-h/JobMate/internal/config"
	"github.com/pya-h/JobMate/internal/domain"
	"github.com/pya-h/JobMate/internal/testkit"
)

func TestMain(m *testing.M) {
	testkit.VerifyNoLeaks(m)
}

func TestStarterTOMLRoundTrip(t *testing.T) {
	starter := config.Default().RenderStarterTOML()
	parsed, err := config.Parse([]byte(starter))
	if err != nil {
		t.Fatalf("Parse starter TOML: %v", err)
	}
	if parsed.Automation.ApplyMode != domain.ApplyModePrepareOnly {
		t.Fatalf("got apply_mode %q, want prepare_only", parsed.Automation.ApplyMode)
	}
	if parsed.Database.URLEnv != config.DefaultDatabaseURLEnv {
		t.Fatalf("got url_env %q, want %q", parsed.Database.URLEnv, config.DefaultDatabaseURLEnv)
	}
}

func TestParseRejectsUnknownKeyAndInlineSecret(t *testing.T) {
	if _, err := config.Parse([]byte("bogus_key = true\n")); !domain.IsKind(err, domain.ErrKindValidationFailed) {
		t.Fatalf("unknown key err = %v, want ValidationFailed", err)
	}

	inlineDSN := `[database]
url_env = "postgres://user:pass@localhost:5432/jobmate"
`
	err := func() error {
		_, e := config.Parse([]byte(inlineDSN))
		return e
	}()
	if !domain.IsKind(err, domain.ErrKindValidationFailed) {
		t.Fatalf("inline DSN err = %v, want ValidationFailed", err)
	}
	if strings.Contains(err.Error(), "pass@localhost") {
		t.Fatalf("error must never echo secret value: %v", err)
	}

	if _, err := config.Parse([]byte("[search]\nbrave_api_key_env = \"sk-secret\"\n")); !domain.IsKind(err, domain.ErrKindValidationFailed) {
		t.Fatalf("inline search secret err = %v, want ValidationFailed", err)
	}
}

func TestPartialProviderOverrideAndNestedArrays(t *testing.T) {
	raw := `
[ai.providers.gemini]
auto_free = false

[[ai.providers.custom]]
name = "llama-local"
base_url = "http://127.0.0.1:8081/v1"
enabled = true

[[ai.providers.cli_agent]]
name = "gemini-cli"
command = ["gemini", "-p", "{{prompt}}", "--output-format", "json"]
trains_on_free_tier = true
enabled = false
`
	cfg, err := config.Parse([]byte(raw))
	if err != nil {
		t.Fatalf("Parse nested providers: %v", err)
	}
	gem := cfg.AI.Providers["gemini"]
	if !gem.TrainsOnFreeTier || gem.APIKeyEnv != "GEMINI_API_KEY" || gem.AutoFree {
		t.Fatalf("partial override wiped defaults: %+v", gem)
	}
	if len(cfg.AI.Custom) != 1 || cfg.AI.Custom[0].Name != "llama-local" {
		t.Fatalf("expected custom provider under ai.providers.custom, got %+v", cfg.AI.Custom)
	}
	if len(cfg.AI.CLIAgents) != 1 || cfg.AI.CLIAgents[0].Name != "gemini-cli" {
		t.Fatalf("expected cli_agent under ai.providers.cli_agent, got %+v", cfg.AI.CLIAgents)
	}

	if _, err := config.Parse([]byte("[ai.providers.strata]\nunknown_opt = 1\n")); !domain.IsKind(err, domain.ErrKindValidationFailed) {
		t.Fatalf("expected unknown key under ai.providers.strata to fail, got %v", err)
	}
	if _, err := config.Parse([]byte("[[ai.providers.custom]]\nname = \"x\"\nbogus = 1\n")); !domain.IsKind(err, domain.ErrKindValidationFailed) {
		t.Fatalf("expected unknown key under ai.providers.custom to fail, got %v", err)
	}
}

func TestValidateRejectsBadRangesSlugsConflictsAndSecretPrefixes(t *testing.T) {
	cases := []struct {
		name string
		toml string
	}{
		{"bad slug", "[workspace]\ndefault_user = \"bad slug!\"\n"},
		{"zero max candidates", "[workspace]\nmax_candidates_per_run = 0\n"},
		{"negative limit", "[limits]\ndaily_apply_cap = -1\n"},
		{"pinned mode without model", "[ai]\nmode = \"pinned\"\n"},
		{"pinned mode with blank model", "[ai]\nmode = \"pinned\"\npinned_model = \"   \"\n"},
		{"min above target", "[compensation]\nmin_floor = 120000\ntarget_ask = 90000\n"},
		{"bad digest time", "[schedule]\ndigest_time = \"25:99\"\n"},
		{"strata port conflict", "[ai.providers.strata]\nenabled = true\nbase_url = \"http://localhost:8080/v1\"\n[ai.providers.llama_cpp]\nenabled = true\nbase_url = \"http://127.0.0.1:8080/v1\"\n"},
		{"ghp prefix", "[ai.providers.github_models]\napi_key_env = \"ghp_exampletoken\"\n"},
		{"aiza prefix", "[ai.providers.gemini]\napi_key_env = \"AIzaFakeKeyValue\"\n"},
		{"gsk prefix", "[ai.providers.groq]\napi_key_env = \"gsk_fakekeyvalue\"\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := config.Parse([]byte(tc.toml)); !domain.IsKind(err, domain.ErrKindValidationFailed) {
				t.Fatalf("%s: expected ValidationFailed, got %v", tc.name, err)
			}
		})
	}
}

func TestParseAcceptsPinnedModeWithModelAndPositiveCandidateLimit(t *testing.T) {
	cfg, err := config.Parse([]byte("[ai]\nmode = \"pinned\"\npinned_model = \"openrouter/model-x\"\n\n[workspace]\nmax_candidates_per_run = 1\n"))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if cfg.AI.Mode != domain.AIModePinned || cfg.AI.PinnedModel != "openrouter/model-x" {
		t.Fatalf("unexpected AI config: %+v", cfg.AI)
	}
	if cfg.Workspace.MaxCandidatesPerRun != 1 {
		t.Fatalf("max_candidates_per_run = %d, want 1", cfg.Workspace.MaxCandidatesPerRun)
	}
	if cfg.AI.ModelScope != domain.AIModelScopeFree || cfg.AI.ExecutionMode != domain.AIExecutionSingle || cfg.AI.BatchSize != 3 {
		t.Fatalf("expected default scope/exec/batch_size (free, single, 3), got (%s, %s, %d)", cfg.AI.ModelScope, cfg.AI.ExecutionMode, cfg.AI.BatchSize)
	}
}

func TestParseAIModelScopeAndExecutionMode(t *testing.T) {
	cfg, err := config.Parse([]byte("[ai]\nmodel_scope = \"all\"\nexecution_mode = \"batch\"\nbatch_size = 4\n"))
	if err != nil {
		t.Fatalf("Parse valid scope/exec: %v", err)
	}
	if cfg.AI.ModelScope != domain.AIModelScopeAll || cfg.AI.ExecutionMode != domain.AIExecutionBatch || cfg.AI.BatchSize != 4 {
		t.Fatalf("unexpected AI config: %+v", cfg.AI)
	}
	for _, tc := range []struct {
		name string
		toml string
	}{
		{"bad model_scope", "[ai]\nmodel_scope = \"paid_only\"\n"},
		{"bad execution_mode", "[ai]\nexecution_mode = \"swarm\"\n"},
		{"batch_size too small", "[ai]\nbatch_size = 1\n"},
		{"batch_size too large", "[ai]\nbatch_size = 6\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := config.Parse([]byte(tc.toml)); !domain.IsKind(err, domain.ErrKindValidationFailed) {
				t.Fatalf("%s: expected ValidationFailed, got %v", tc.name, err)
			}
		})
	}
}

func FuzzConfigParse(f *testing.F) {
	f.Add([]byte(config.Default().RenderStarterTOML()))
	f.Add([]byte("[ai.providers.openrouter]\nauto_free = true\n"))
	f.Add([]byte("[[ai.providers.custom]]\nname = \"x\"\nbase_url = \"http://127.0.0.1:9000/v1\"\n"))
	f.Add([]byte("not = [valid toml"))
	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) > 64*1024 {
			t.Skip()
		}
		_, _ = config.Parse(data)
	})
}
