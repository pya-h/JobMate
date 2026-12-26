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

func TestIsLocalDefaultFalseForOpenCodeServe(t *testing.T) {
	ad := cli_agent.NewAdapter(cli_agent.Config{
		Name:     "opencode",
		Mode:     cli_agent.ModeOpenCodeServe,
		ServeURL: "http://127.0.0.1:4096",
	})
	if ad.IsLocal() {
		t.Fatalf("opencode serve can route to cloud models and must default IsLocal()=false")
	}
}

func TestCustomCommandLeadingHyphenAndErrorClassification(t *testing.T) {
	stub := writeStubScript(t, `
printf '%s\n' "$*"
`)
	ad := cli_agent.NewAdapter(cli_agent.Config{
		Name:    "custom-agent",
		Command: []string{stub, "--model", "{{model}}", "--prompt", "{{prompt}}"},
	})
	resp, err := ad.Generate(context.Background(), provider.GenerateRequest{
		Model:  "m-1",
		Prompt: "hello world",
	})
	if err != nil {
		t.Fatalf("custom command Generate: %v", err)
	}
	if !strings.Contains(resp.Text, "--model m-1 --prompt hello world") {
		t.Fatalf("unexpected template substitution output: %q", resp.Text)
	}

	// Leading hyphen prompt in opencode run_cli must not be passed as raw flag.
	flagStub := writeStubScript(t, `
last=""
for arg in "$@"; do last="$arg"; done
case "$last" in
  -*) echo "PARSED_AS_FLAG" >&2; exit 2 ;;
esac
printf '%s\n' '{"type":"text","text":"safe"}'
`)
	oc := cli_agent.NewAdapter(cli_agent.Config{
		Name:   "opencode",
		Mode:   cli_agent.ModeOpenCodeRunCLI,
		Binary: flagStub,
	})
	resp2, err := oc.Generate(context.Background(), provider.GenerateRequest{Prompt: "--help"})
	if err != nil || resp2.Text != "safe" {
		t.Fatalf("leading-hyphen prompt failed: resp=%+v err=%v", resp2, err)
	}

	rateStub := writeStubScript(t, `echo "HTTP 429 rate limit exceeded" >&2; exit 1`)
	rateAd := cli_agent.NewAdapter(cli_agent.Config{Name: "opencode", Mode: cli_agent.ModeOpenCodeRunCLI, Binary: rateStub})
	if _, err := rateAd.Generate(context.Background(), provider.GenerateRequest{Prompt: "x"}); !domain.IsKind(err, domain.ErrKindRateLimited) {
		t.Fatalf("expected RateLimited, got %v", err)
	}

	forbidStub := writeStubScript(t, `echo "403 unsupported region" >&2; exit 1`)
	forbidAd := cli_agent.NewAdapter(cli_agent.Config{Name: "opencode", Mode: cli_agent.ModeOpenCodeRunCLI, Binary: forbidStub})
	if _, err := forbidAd.Generate(context.Background(), provider.GenerateRequest{Prompt: "x"}); !domain.IsKind(err, domain.ErrKindRegionRefused) {
		t.Fatalf("expected RegionRefused, got %v", err)
	}
}
