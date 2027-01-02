package cli_agent

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"

	"github.com/pya-h/JobMate/internal/ai/provider"
	"github.com/pya-h/JobMate/internal/domain"
)

const (
	maxCLIStdoutBytes = 4 * 1024 * 1024
	maxCLIStderrBytes = 256 * 1024
)

type cappedBuffer struct {
	buf bytes.Buffer
	max int
}

func (c *cappedBuffer) Write(p []byte) (int, error) {
	rem := c.max - c.buf.Len()
	if rem > 0 {
		if len(p) <= rem {
			_, _ = c.buf.Write(p)
		} else {
			_, _ = c.buf.Write(p[:rem])
		}
	}
	return len(p), nil
}

func (c *cappedBuffer) Bytes() []byte  { return c.buf.Bytes() }
func (c *cappedBuffer) String() string { return c.buf.String() }

type Mode string

const (
	ModeOpenCodeServe  Mode = "serve"
	ModeOpenCodeRunCLI Mode = "run_cli"
	ModeGeminiCLI      Mode = "gemini_cli"
	ModeCustom         Mode = "custom"
)

type Config struct {
	Name             string
	Mode             Mode
	Binary           string
	Command          []string
	ServeURL         string
	DefaultModel     string
	Local            bool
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
	if len(cfg.Command) > 0 && cfg.Binary == "" {
		cfg.Binary = cfg.Command[0]
	}
	if cfg.Mode == "" {
		probe := strings.ToLower(cfg.Binary + " " + cfg.Name)
		switch {
		case strings.Contains(probe, "gemini"):
			cfg.Mode = ModeGeminiCLI
		case strings.Contains(probe, "opencode"):
			cfg.Mode = ModeOpenCodeRunCLI
		default:
			cfg.Mode = ModeCustom
		}
	}
	if cfg.Binary == "" {
		switch cfg.Mode {
		case ModeOpenCodeServe, ModeOpenCodeRunCLI:
			cfg.Binary = "opencode"
		case ModeGeminiCLI:
			cfg.Binary = "gemini"
		case ModeCustom:
		}
	}
	return &Adapter{cfg: cfg}
}

func (a *Adapter) Name() string           { return a.cfg.Name }
func (a *Adapter) IsLocal() bool          { return a.cfg.Local }
func (a *Adapter) TrainsOnFreeTier() bool { return a.cfg.TrainsOnFreeTier }
func (a *Adapter) CostTier() string       { return "cli_agent_free" }
func (a *Adapter) BaseURL() string {
	if a.cfg.Mode == ModeOpenCodeServe {
		return a.cfg.ServeURL
	}
	return ""
}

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
	if a.cfg.Mode == ModeOpenCodeServe && strings.TrimSpace(a.cfg.ServeURL) != "" {
		if u, uErr := url.Parse(strings.TrimSpace(a.cfg.ServeURL)); uErr == nil && u.Host != "" {
			host := u.Hostname()
			port := u.Port()
			if port == "" {
				if strings.EqualFold(u.Scheme, "https") {
					port = "443"
				} else {
					port = "80"
				}
			}
			conn, dErr := net.DialTimeout("tcp", net.JoinHostPort(host, port), 500*time.Millisecond)
			if dErr != nil {
				return provider.HealthStatus{
					Provider:    a.cfg.Name,
					OK:          false,
					Local:       a.IsLocal(),
					ErrorKind:   string(domain.ErrKindTransport),
					ErrorDetail: fmt.Sprintf("serve_url %s unreachable: %v", a.cfg.ServeURL, dErr),
				}
			}
			if cErr := conn.Close(); cErr != nil {
				return provider.HealthStatus{Provider: a.cfg.Name, OK: true, Local: a.IsLocal(), ModelCount: 1}
			}
		}
	}
	return provider.HealthStatus{Provider: a.cfg.Name, OK: true, Local: a.IsLocal(), ModelCount: 1}
}

func (a *Adapter) Generate(ctx context.Context, req provider.GenerateRequest) (provider.GenerateResponse, error) {
	cctx, cancel := context.WithTimeout(ctx, a.cfg.Timeout)
	defer cancel()

	baseDir, err := os.MkdirTemp("", "jobmate-cliagent-*")
	if err != nil {
		return provider.GenerateResponse{}, fmt.Errorf("create cli_agent sandbox: %w", err)
	}
	defer func() {
		if rmErr := os.RemoveAll(baseDir); rmErr != nil {
			return
		}
	}()
	sandboxDir := filepath.Join(baseDir, "work")
	if mkErr := os.MkdirAll(sandboxDir, 0o700); mkErr != nil {
		return provider.GenerateResponse{}, fmt.Errorf("create cli_agent work dir: %w", mkErr)
	}

	model := req.Model
	if model == "" {
		model = a.cfg.DefaultModel
	}
	prompt := req.Prompt
	if req.System != "" {
		prompt = req.System + "\n\n" + req.Prompt
	}

	var args []string
	if len(a.cfg.Command) > 0 {
		hasPrompt := false
		for _, tok := range a.cfg.Command[1:] {
			if strings.Contains(tok, "{{prompt}}") {
				hasPrompt = true
			}
			replaced := strings.ReplaceAll(tok, "{{prompt}}", prompt)
			replaced = strings.ReplaceAll(replaced, "{{model}}", model)
			args = append(args, replaced)
		}
		if !hasPrompt {
			args = append(args, safePositionalPrompt(prompt))
		}
	} else {
		switch a.cfg.Mode {
		case ModeOpenCodeServe, ModeOpenCodeRunCLI:
			args = []string{"run", "--format", "json"}
			if model != "" {
				args = append(args, "-m", model)
			}
			if a.cfg.Mode == ModeOpenCodeServe && a.cfg.ServeURL != "" {
				args = append(args, "--attach", a.cfg.ServeURL)
			}
			args = append(args, safePositionalPrompt(prompt))
		case ModeGeminiCLI:
			args = []string{"-p", prompt, "--output-format", "json"}
			if model != "" {
				args = append(args, "-m", model)
			}
		case ModeCustom:
			return provider.GenerateResponse{}, domain.NewError(domain.ErrKindValidationFailed, a.cfg.Name+".Generate", "custom cli_agent requires command template", domain.ErrValidationFailed)
		}
	}

	homeDir := filepath.Join(baseDir, "home")
	if err := os.MkdirAll(homeDir, 0o700); err != nil {
		return provider.GenerateResponse{}, fmt.Errorf("create cli_agent home: %w", err)
	}
	cmd := exec.CommandContext(cctx, a.cfg.Binary, args...)
	cmd.Dir = sandboxDir
	cmd.Env = filteredEnv(a.cfg.Mode, homeDir)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
	cmd.WaitDelay = 2 * time.Second
	stdout := &cappedBuffer{max: maxCLIStdoutBytes}
	stderr := &cappedBuffer{max: maxCLIStderrBytes}
	cmd.Stderr = stderr

	start := time.Now()
	if req.OnStream != nil {
		pipe, pErr := cmd.StdoutPipe()
		if pErr != nil {
			return provider.GenerateResponse{}, fmt.Errorf("cli_agent stdout pipe: %w", pErr)
		}
		if sErr := cmd.Start(); sErr != nil {
			return provider.GenerateResponse{}, domain.NewError(domain.ErrKindTransport, a.cfg.Name+".Generate", "cli_agent start failed", sErr)
		}
		sc := bufio.NewScanner(pipe)
		sc.Buffer(make([]byte, 0, 64*1024), maxCLIStdoutBytes)
		var streamedText, streamedThink strings.Builder
		for sc.Scan() {
			line := sc.Bytes()
			if _, wErr := stdout.Write(line); wErr != nil {
				return provider.GenerateResponse{}, fmt.Errorf("cli_agent buffer stdout: %w", wErr)
			}
			if _, wErr := stdout.Write([]byte("\n")); wErr != nil {
				return provider.GenerateResponse{}, fmt.Errorf("cli_agent buffer newline: %w", wErr)
			}
			if kind, chunk := parseCLILineEvent(a.cfg.Mode, line); chunk != "" {
				if kind == "thinking" {
					streamedThink.WriteString(chunk)
				} else {
					streamedText.WriteString(chunk)
				}
				req.OnStream(provider.StreamChunk{Kind: kind, Text: chunk})
			}
		}
		scanErr := sc.Err()
		if err := cmd.Wait(); err != nil {
			msg := strings.TrimSpace(stderr.String())
			if msg == "" {
				msg = strings.TrimSpace(stdout.String())
			}
			kind := domain.ErrKindTransport
			if cctx.Err() == nil {
				kind = classifyCLIError(msg)
			}
			return provider.GenerateResponse{}, domain.NewError(kind, a.cfg.Name+".Generate", fmt.Sprintf("cli_agent failed: %s", msg), err)
		}
		if scanErr != nil {
			return provider.GenerateResponse{}, domain.NewError(domain.ErrKindTransport, a.cfg.Name+".Generate", "cli_agent stdout scan failed", scanErr)
		}
		text := streamedText.String()
		if text == "" {
			text = parseCLIOutput(a.cfg.Mode, stdout.Bytes())
		}
		return provider.GenerateResponse{
			Text:      text,
			Thinking:  strings.TrimSpace(streamedThink.String()),
			Provider:  a.cfg.Name,
			Model:     model,
			LatencyMs: time.Since(start).Milliseconds(),
		}, nil
	}

	cmd.Stdout = stdout
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = strings.TrimSpace(stdout.String())
		}
		kind := domain.ErrKindTransport
		if cctx.Err() == nil {
			kind = classifyCLIError(msg)
		}
		return provider.GenerateResponse{}, domain.NewError(
			kind,
			a.cfg.Name+".Generate",
			fmt.Sprintf("cli_agent failed: %s", msg),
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

func parseCLILineEvent(mode Mode, line []byte) (kind, chunk string) {
	trimmed := bytes.TrimSpace(line)
	if len(trimmed) == 0 {
		return "", ""
	}
	if mode == ModeOpenCodeServe || mode == ModeOpenCodeRunCLI {
		var ev struct {
			Type string `json:"type"`
			Text string `json:"text"`
			Part struct {
				Text string `json:"text"`
			} `json:"part"`
		}
		if json.Unmarshal(trimmed, &ev) == nil {
			txt := ev.Text
			if txt == "" {
				txt = ev.Part.Text
			}
			switch strings.ToLower(ev.Type) {
			case "reasoning", "thinking":
				return "thinking", txt
			case "error", "step_start", "step_finish", "tool_use":
				return "", ""
			default:
				if txt != "" {
					return "delta", txt
				}
			}
		}
	}
	return "", ""
}

func safePositionalPrompt(prompt string) string {
	// Prefix leading hyphens so positional prompt text is not parsed as a CLI flag.
	if strings.HasPrefix(prompt, "-") {
		return " " + prompt
	}
	return prompt
}

var (
	cliRateLimitRE = regexp.MustCompile(`(?i)\b(?:http|status|error|code)[:\s]+429\b|\brate[_\s-]*limit(?:ed)?\b|\bquota\s+exceeded\b`)
	cliForbiddenRE = regexp.MustCompile(`(?i)\b(?:http|status|error|code)[:\s]+403\b|\bunsupported\s+region\b|\bcountry\s+not\s+supported\b`)
	cliUnauthRE    = regexp.MustCompile(`(?i)\b(?:http|status|error|code)[:\s]+401\b|\bunauthorized\b|\binvalid\s+api\s+key\b`)
)

func classifyCLIError(detail string) domain.ErrorKind {
	switch {
	case cliRateLimitRE.MatchString(detail):
		return domain.ErrKindRateLimited
	case cliForbiddenRE.MatchString(detail):
		return domain.ErrKindRegionRefused
	case cliUnauthRE.MatchString(detail):
		return domain.ErrKindAuthRequired
	default:
		return domain.ErrKindTransport
	}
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
				// Skip reasoning and error events so only assistant output text is returned.
				switch strings.ToLower(ev.Type) {
				case "reasoning", "thinking", "error", "step_start", "step_finish", "tool_use":
					continue
				}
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
	case ModeCustom:
		var doc struct {
			Response string `json:"response"`
			Text     string `json:"text"`
		}
		if json.Unmarshal(bytes.TrimSpace(raw), &doc) == nil {
			if doc.Response != "" {
				return doc.Response
			}
			if doc.Text != "" {
				return doc.Text
			}
		}
	}
	return strings.TrimSpace(string(raw))
}

func filteredEnv(mode Mode, sandboxHome string) []string {
	allow := []string{"PATH", "TMPDIR", "LANG", "HTTPS_PROXY", "HTTP_PROXY", "NO_PROXY"}
	switch mode {
	case ModeGeminiCLI:
		allow = append(allow, "GEMINI_API_KEY")
	case ModeOpenCodeServe, ModeOpenCodeRunCLI:
		allow = append(allow, "OPENCODE_API_KEY", "OPENCODE_SERVER_PASSWORD")
	case ModeCustom:
	}
	out := make([]string, 0, len(allow)+2)
	// Isolate HOME and XDG_CONFIG_HOME so global user MCP/auto-approve configs never load.
	out = append(out, "HOME="+sandboxHome, "XDG_CONFIG_HOME="+filepath.Join(sandboxHome, ".config"))
	for _, k := range allow {
		if v, ok := os.LookupEnv(k); ok {
			out = append(out, k+"="+v)
		}
	}
	return out
}

var _ provider.Provider = (*Adapter)(nil)
