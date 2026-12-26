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
