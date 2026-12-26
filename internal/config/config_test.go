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
}
