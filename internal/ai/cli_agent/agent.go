package cli_agent

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/pya-h/JobMate/internal/ai/provider"
	"github.com/pya-h/JobMate/internal/domain"
)

type Mode string

const (
	ModeOpenCodeServe  Mode = "serve"
	ModeOpenCodeRunCLI Mode = "run_cli"
	ModeGeminiCLI      Mode = "gemini_cli"
)

type Config struct {
	Name             string
	Mode             Mode
	Binary           string
	ServeURL         string
	DefaultModel     string
	TrainsOnFreeTier bool
	Timeout          time.Duration
}

// Adapter invokes official CLI-agent runtimes inside an isolated empty temp
// directory with agent tools and auto-approve disabled.
type Adapter struct {
	cfg Config
}

func NewAdapter(cfg Config) *Adapter {
	if cfg.Timeout <= 0 {
		cfg.Timeout = 90 * time.Second
	}
	if cfg.Binary == "" {
		switch cfg.Mode {
		case ModeOpenCodeServe, ModeOpenCodeRunCLI:
			cfg.Binary = "opencode"
		case ModeGeminiCLI:
			cfg.Binary = "gemini"
		}
	}
	return &Adapter{cfg: cfg}
}

func (a *Adapter) Name() string           { return a.cfg.Name }
func (a *Adapter) IsLocal() bool          { return a.cfg.Mode == ModeOpenCodeServe }
func (a *Adapter) TrainsOnFreeTier() bool { return a.cfg.TrainsOnFreeTier }
func (a *Adapter) CostTier() string       { return "cli_agent_free" }

func (a *Adapter) ListModels(_ context.Context) ([]provider.ModelInfo, error) {
	if a.cfg.DefaultModel == "" {
		return []provider.ModelInfo{}, nil
	}
	return []provider.ModelInfo{{ID: a.cfg.DefaultModel, Provider: a.cfg.Name, IsFree: true}}, nil
}

func (a *Adapter) HealthCheck(_ context.Context) provider.HealthStatus {
	_, err := exec.LookPath(a.cfg.Binary)
	if err != nil {
		return provider.HealthStatus{
			Provider:    a.cfg.Name,
			OK:          false,
			Local:       a.IsLocal(),
			ErrorKind:   string(domain.ErrKindNotFound),
			ErrorDetail: fmt.Sprintf("binary %q not found on PATH", a.cfg.Binary),
		}
	}
	return provider.HealthStatus{Provider: a.cfg.Name, OK: true, Local: a.IsLocal(), ModelCount: 1}
}

func (a *Adapter) Generate(ctx context.Context, req provider.GenerateRequest) (provider.GenerateResponse, error) {
	cctx, cancel := context.WithTimeout(ctx, a.cfg.Timeout)
	defer cancel()

	sandboxDir, err := os.MkdirTemp("", "jobmate-cliagent-*")
	if err != nil {
		return provider.GenerateResponse{}, fmt.Errorf("create cli_agent sandbox: %w", err)
	}
	defer func() {
		if rmErr := os.RemoveAll(sandboxDir); rmErr != nil {
			return
		}
	}()

	model := req.Model
	if model == "" {
		model = a.cfg.DefaultModel
	}
	prompt := req.Prompt
	if req.System != "" {
		prompt = req.System + "\n\n" + req.Prompt
	}

	var args []string
	switch a.cfg.Mode {
	case ModeOpenCodeServe, ModeOpenCodeRunCLI:
		args = []string{"run", "--format", "json"}
		if model != "" {
			args = append(args, "-m", model)
		}
		if a.cfg.Mode == ModeOpenCodeServe && a.cfg.ServeURL != "" {
			args = append(args, "--attach", a.cfg.ServeURL)
		}
		args = append(args, prompt)
	case ModeGeminiCLI:
		args = []string{"-p", prompt, "--output-format", "json"}
	}

	cmd := exec.CommandContext(cctx, a.cfg.Binary, args...)
	cmd.Dir = sandboxDir
	cmd.Env = filteredEnv()
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	start := time.Now()
	if err := cmd.Run(); err != nil {
		return provider.GenerateResponse{}, domain.NewError(
			domain.ErrKindTransport,
			a.cfg.Name+".Generate",
			fmt.Sprintf("cli_agent failed: %s", strings.TrimSpace(stderr.String())),
			err,
		)
	}
	text := parseCLIOutput(a.cfg.Mode, stdout.Bytes())
	return provider.GenerateResponse{
		Text:      text,
		Provider:  a.cfg.Name,
		Model:     model,
		LatencyMs: time.Since(start).Milliseconds(),
	}, nil
}

func parseCLIOutput(mode Mode, raw []byte) string {
	switch mode {
	case ModeOpenCodeServe, ModeOpenCodeRunCLI:
		var parts []string
		for _, line := range bytes.Split(raw, []byte("\n")) {
			line = bytes.TrimSpace(line)
			if len(line) == 0 {
				continue
			}
			var ev struct {
				Type string `json:"type"`
				Text string `json:"text"`
				Part struct {
					Text string `json:"text"`
				} `json:"part"`
			}
			if json.Unmarshal(line, &ev) == nil {
				if ev.Text != "" {
					parts = append(parts, ev.Text)
				} else if ev.Part.Text != "" {
					parts = append(parts, ev.Part.Text)
				}
			}
		}
		if len(parts) > 0 {
			return strings.Join(parts, "")
		}
	case ModeGeminiCLI:
		var doc struct {
			Response string `json:"response"`
		}
		if json.Unmarshal(bytes.TrimSpace(raw), &doc) == nil && doc.Response != "" {
			return doc.Response
		}
	}
	return strings.TrimSpace(string(raw))
}

func filteredEnv() []string {
	allow := []string{"PATH", "HOME", "TMPDIR", "LANG", "HTTPS_PROXY", "HTTP_PROXY", "NO_PROXY", "GEMINI_API_KEY", "OPENCODE_API_KEY", "OPENCODE_SERVER_PASSWORD"}
	out := make([]string, 0, len(allow))
	for _, k := range allow {
		if v, ok := os.LookupEnv(k); ok {
			out = append(out, k+"="+v)
		}
	}
	return out
}

var _ provider.Provider = (*Adapter)(nil)
