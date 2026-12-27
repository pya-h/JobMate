package adapters

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/pya-h/JobMate/internal/domain"
	"github.com/pya-h/JobMate/internal/sources/registry"
)

const (
	execPluginTimeout     = 30 * time.Second
	execPluginMaxOutBytes = 8 * 1024 * 1024
)

// execJSONLAdapter executes a local helper binary directly (no shell) passing
// the source definition on stdin and reading JSONL job objects from stdout.
// src.EndpointURL holds the executable path or "exec:<path>".
type execJSONLAdapter struct {
	now     func() time.Time
	enabled bool
}

func (a execJSONLAdapter) Name() string { return "exec_jsonl" }

func (a execJSONLAdapter) Fetch(ctx context.Context, src registry.Source, _ *registry.Client) (res FetchResult, retErr error) {
	if !a.enabled {
		return FetchResult{}, domain.NewError(domain.ErrKindAuthRequired, "exec_jsonl", "external plugin execution is disabled", nil)
	}
	cmdPath := strings.TrimPrefix(strings.TrimSpace(src.EndpointURL), "exec:")
	if cmdPath == "" {
		return FetchResult{}, domain.NewError(domain.ErrKindValidationFailed, "exec_jsonl", "empty plugin command path", nil)
	}
	reqBytes, err := json.Marshal(map[string]any{
		"source_id": src.ID,
		"name":      src.Name,
		"etag":      src.ETag,
	})
	if err != nil {
		return FetchResult{}, fmt.Errorf("exec_jsonl marshal input: %w", err)
	}

	runCtx, cancel := context.WithTimeout(ctx, execPluginTimeout)
	defer cancel()

	sandboxDir, err := os.MkdirTemp("", "jobmate-plugin-*")
	if err != nil {
		return FetchResult{}, fmt.Errorf("exec_jsonl create sandbox: %w", err)
	}
	defer func() {
		if rmErr := os.RemoveAll(sandboxDir); rmErr != nil && retErr == nil {
			retErr = fmt.Errorf("cleanup plugin sandbox: %w", rmErr)
		}
	}()

	cmd := exec.CommandContext(runCtx, cmdPath) //nolint:gosec // explicitly opt-in local plugin runner
	cmd.Dir = sandboxDir
	// Pass a minimal allowlist so parent secrets (DB URL, API keys, tokens) never leak to plugins.
	cmd.Env = minimalPluginEnv(sandboxDir)
	cmd.Stdin = bytes.NewReader(reqBytes)
	var outBuf, errBuf bytes.Buffer
	cmd.Stdout = &limitedWriter{w: &outBuf, limit: execPluginMaxOutBytes}
	cmd.Stderr = &limitedWriter{w: &errBuf, limit: 64 * 1024}

	if err := cmd.Run(); err != nil {
		return FetchResult{}, domain.NewError(domain.ErrKindTransport, "exec_jsonl", strings.TrimSpace(errBuf.String()), err)
	}

	now := a.now()
	res = FetchResult{StatusCode: 200}
	sc := bufio.NewScanner(bytes.NewReader(outBuf.Bytes()))
	sc.Buffer(make([]byte, 64*1024), 1024*1024)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var item struct {
			ID          string   `json:"id"`
			Title       string   `json:"title"`
			Company     string   `json:"company"`
			URL         string   `json:"url"`
			Location    string   `json:"location"`
			Description string   `json:"description"`
			PostedAt    string   `json:"posted_at"`
			Skills      []string `json:"skills"`
		}
		if err := json.Unmarshal([]byte(line), &item); err != nil {
			continue
		}
		job, ok := buildNormalizedJob(src, "exec_jsonl", item.ID, item.Title, item.Company, item.URL, item.Location, item.Description, parseDateValue(item.PostedAt), nil, item.Skills, now)
		if !ok {
			continue
		}
		res.Jobs = append(res.Jobs, job)
		res.DiscoveredURLs = append(res.DiscoveredURLs, job.ApplyURL)
	}
	if err := sc.Err(); err != nil {
		return res, domain.NewError(domain.ErrKindValidationFailed, "exec_jsonl", "plugin stdout scan failed", err)
	}
	return res, nil
}

func minimalPluginEnv(home string) []string {
	out := []string{"HOME=" + home, "TMPDIR=" + home}
	for _, k := range []string{"PATH", "LANG", "LC_ALL", "HTTPS_PROXY", "HTTP_PROXY", "NO_PROXY"} {
		if v, ok := os.LookupEnv(k); ok {
			out = append(out, k+"="+v)
		}
	}
	return out
}

type limitedWriter struct {
	w     io.Writer
	limit int
	n     int
}

func (l *limitedWriter) Write(p []byte) (int, error) {
	if l.n >= l.limit {
		return 0, domain.NewError(domain.ErrKindValidationFailed, "exec_jsonl", "plugin output exceeded size limit", nil)
	}
	rem := l.limit - l.n
	if len(p) > rem {
		n, err := l.w.Write(p[:rem])
		l.n += n
		if err != nil {
			return n, fmt.Errorf("limited write: %w", err)
		}
		return n, domain.NewError(domain.ErrKindValidationFailed, "exec_jsonl", "plugin output exceeded size limit", nil)
	}
	n, err := l.w.Write(p)
	l.n += n
	if err != nil {
		return n, fmt.Errorf("limited write: %w", err)
	}
	return n, nil
}
