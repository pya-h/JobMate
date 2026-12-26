package config_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pya-h/JobMate/internal/config"
	"github.com/pya-h/JobMate/internal/domain"
)

func TestParseDotEnv(t *testing.T) {
	input := "\xEF\xBB\xBF" + strings.Join([]string{
		"# comment line",
		"",
		"JOBMATE_DATABASE_URL=postgres://u:p#frag@localhost:5432/jobmate # trailing comment",
		"export GITHUB_TOKEN='ghp_abc#123' # single quoted",
		`QUOTED="line1\nline2\t\"ok\""`,
		"EMPTY=",
	}, "\r\n")

	vars, err := config.ParseDotEnv([]byte(input))
	if err != nil {
		t.Fatalf("ParseDotEnv: %v", err)
	}
	want := []config.EnvVar{
		{Key: "JOBMATE_DATABASE_URL", Value: "postgres://u:p#frag@localhost:5432/jobmate"},
		{Key: "GITHUB_TOKEN", Value: "ghp_abc#123"},
		{Key: "QUOTED", Value: "line1\nline2\t\"ok\""},
		{Key: "EMPTY", Value: ""},
	}
	if len(vars) != len(want) {
		t.Fatalf("got %d vars, want %d: %+v", len(vars), len(want), vars)
	}
	for i := range want {
		if vars[i] != want[i] {
			t.Fatalf("var[%d] = %+v, want %+v", i, vars[i], want[i])
		}
	}
}

func TestParseDotEnvErrorsHideSecrets(t *testing.T) {
	_, err := config.ParseDotEnv([]byte(`API_KEY="super-secret-value`))
	if !domain.IsKind(err, domain.ErrKindValidationFailed) {
		t.Fatalf("unterminated quote err = %v, want ValidationFailed", err)
	}
	if strings.Contains(err.Error(), "super-secret-value") {
		t.Fatalf("error echoed secret value: %v", err)
	}

	if _, err := config.ParseDotEnv([]byte("1INVALID=value\n")); !domain.IsKind(err, domain.ErrKindValidationFailed) {
		t.Fatalf("invalid key err = %v, want ValidationFailed", err)
	}

	if _, err := config.ParseDotEnv([]byte(`FOO="bar" extra`)); !domain.IsKind(err, domain.ErrKindValidationFailed) {
		t.Fatalf("trailing junk err = %v, want ValidationFailed", err)
	}
}

func TestLoadDotEnvPrecedenceAndMissing(t *testing.T) {
	dir := t.TempDir()
	if err := config.LoadDotEnv(filepath.Join(dir, "missing.env")); err != nil {
		t.Fatalf("missing .env should be ignored: %v", err)
	}

	envPath := filepath.Join(dir, ".env")
	content := "JOBMATE_TEST_EXISTING=from_file\nJOBMATE_TEST_NEW=loaded_ok\n"
	if err := os.WriteFile(envPath, []byte(content), 0o600); err != nil {
		t.Fatalf("write temp .env: %v", err)
	}

	t.Setenv("JOBMATE_TEST_EXISTING", "from_env")
	t.Setenv("JOBMATE_TEST_NEW", "")
	if err := os.Unsetenv("JOBMATE_TEST_NEW"); err != nil {
		t.Fatalf("unset JOBMATE_TEST_NEW: %v", err)
	}

	if err := config.LoadDotEnv(envPath); err != nil {
		t.Fatalf("LoadDotEnv: %v", err)
	}
	if got := os.Getenv("JOBMATE_TEST_EXISTING"); got != "from_env" {
		t.Fatalf("existing env overridden: got %q, want %q", got, "from_env")
	}
	if got := os.Getenv("JOBMATE_TEST_NEW"); got != "loaded_ok" {
		t.Fatalf("new env not loaded: got %q, want %q", got, "loaded_ok")
	}
}
