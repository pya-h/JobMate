package cli_agent_test

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/pya-h/JobMate/internal/ai/cli_agent"
	"github.com/pya-h/JobMate/internal/ai/provider"
	"github.com/pya-h/JobMate/internal/domain"
	"github.com/pya-h/JobMate/internal/testkit"
)

func TestMain(m *testing.M) {
	testkit.VerifyNoLeaks(m)
}

func writeStubScript(t *testing.T, body string) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("shell stub scripts require POSIX shell")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "stub-agent.sh")
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body+"\n"), 0o700); err != nil {
		t.Fatalf("write stub: %v", err)
	}
	return path
}

func TestHealthCheckMissingBinary(t *testing.T) {
	ad := cli_agent.NewAdapter(cli_agent.Config{
		Name:   "opencode",
		Mode:   cli_agent.ModeOpenCodeRunCLI,
		Binary: "jobmate-nonexistent-cli-agent-bin",
	})
	hs := ad.HealthCheck(context.Background())
	if hs.OK || hs.ErrorKind != string(domain.ErrKindNotFound) {
		t.Fatalf("expected NOT_FOUND health failure, got %+v", hs)
	}
}

func TestOpenCodeRunCLISandboxAndJSONL(t *testing.T) {
	t.Setenv("JOBMATE_SECRET_LEAK_CHECK", "super-secret-value")
	stub := writeStubScript(t, `
if [ -n "$JOBMATE_SECRET_LEAK_CHECK" ]; then
  echo "LEAKED_ENV" >&2
  exit 1
fi
if [ -n "$(ls -A .)" ]; then
  echo "NON_EMPTY_CWD" >&2
  exit 1
fi
printf '%s\n' '{"type":"text","text":"hel"}' '{"type":"text","part":{"text":"lo"}}'
`)
	ad := cli_agent.NewAdapter(cli_agent.Config{
		Name:         "opencode",
		Mode:         cli_agent.ModeOpenCodeRunCLI,
		Binary:       stub,
		DefaultModel: "provider/free-model",
	})
	resp, err := ad.Generate(context.Background(), provider.GenerateRequest{
		System: "system note",
		Prompt: "say hi",
	})
	if err != nil {
		t.Fatalf("Generate failed: %v", err)
	}
	if resp.Text != "hello" || resp.Model != "provider/free-model" {
		t.Fatalf("unexpected response: %+v", resp)
	}
}

func TestGeminiCLISandboxAndJSON(t *testing.T) {
	t.Setenv("UNRELATED_TOKEN", "must-not-leak")
	stub := writeStubScript(t, `
if [ -n "$UNRELATED_TOKEN" ]; then
  echo "LEAKED_ENV" >&2
  exit 1
fi
printf '%s\n' '{"response":"ok-from-gemini"}'
`)
	ad := cli_agent.NewAdapter(cli_agent.Config{
		Name:   "gemini-cli",
		Mode:   cli_agent.ModeGeminiCLI,
		Binary: stub,
	})
	resp, err := ad.Generate(context.Background(), provider.GenerateRequest{
		Prompt: "ping",
	})
	if err != nil {
		t.Fatalf("Generate failed: %v", err)
	}
	if strings.TrimSpace(resp.Text) != "ok-from-gemini" {
		t.Fatalf("unexpected response: %+v", resp)
	}
}
