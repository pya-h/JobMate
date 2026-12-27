package provider

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/pya-h/JobMate/internal/domain"
	"github.com/pya-h/JobMate/internal/netguard"
)

const (
	// Cap provider response reads so a misbehaving endpoint cannot exhaust RAM.
	maxResponseBytes       = 4 * 1024 * 1024
	defaultTimeout         = 60 * time.Second
	modelDiscoveryRetryTTL = 30 * time.Second
)

type Dialect string

const (
	DialectOpenAICompat Dialect = "openai_compat"
	DialectOpenRouter   Dialect = "openrouter"
	DialectOllama       Dialect = "ollama"
	DialectGitHubModels Dialect = "github_models"
	DialectCloudflare   Dialect = "cloudflare"
)

type OpenAICompatConfig struct {
	Name             string
	BaseURL          string
	APIKey           string
	AccountID        string
	Local            bool
	AutoFree         bool
	TrainsOnFreeTier bool
	CostTier         string
	Dialect          Dialect
	DefaultModel     string
	ExtraModels      []string
	MaxInFlight      int
	HTTPClient       *http.Client
	ModelsURL        string
}

type OpenAICompat struct {
	cfg                OpenAICompatConfig
	sem                chan struct{}
	mu                 sync.Mutex
	cachedModels       []ModelInfo
	modelsLoaded       bool
	modelsRetryAfterAt time.Time
}

func NewOpenAICompat(cfg OpenAICompatConfig) *OpenAICompat {
	cfg.BaseURL = strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/")
	if cfg.Dialect == "" {
		cfg.Dialect = DialectOpenAICompat
	}
	if cfg.CostTier == "" {
		if cfg.Local {
			cfg.CostTier = "local_free"
		} else {
			cfg.CostTier = "cloud_free"
		}
	}
	if cfg.HTTPClient == nil {
		cfg.HTTPClient = &http.Client{Timeout: defaultTimeout}
	}
	var sem chan struct{}
	if cfg.MaxInFlight > 0 {
		sem = make(chan struct{}, cfg.MaxInFlight)
	}
	return &OpenAICompat{cfg: cfg, sem: sem}
}

func (p *OpenAICompat) Name() string           { return p.cfg.Name }
func (p *OpenAICompat) IsLocal() bool          { return p.cfg.Local }
func (p *OpenAICompat) TrainsOnFreeTier() bool { return p.cfg.TrainsOnFreeTier }
func (p *OpenAICompat) CostTier() string       { return p.cfg.CostTier }
func (p *OpenAICompat) BaseURL() string        { return p.cfg.BaseURL }

func (p *OpenAICompat) acquire(ctx context.Context) error {
	if p.sem == nil {
		return nil
	}
	select {
	case p.sem <- struct{}{}:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("%s wait slot: %w", p.cfg.Name, ctx.Err())
	}
}

func (p *OpenAICompat) release() {
	if p.sem != nil {
		<-p.sem
	}
}

func (p *OpenAICompat) modelsEndpoint() string {
	if p.cfg.ModelsURL != "" {
		return p.cfg.ModelsURL
	}
	switch p.cfg.Dialect {
	case DialectOllama:
		base := strings.TrimSuffix(p.cfg.BaseURL, "/v1")
		return base + "/api/tags"
	case DialectGitHubModels:
		return "https://models.github.ai/catalog/models"
	case DialectOpenAICompat, DialectOpenRouter, DialectCloudflare:
		return p.cfg.BaseURL + "/models"
	}
	return p.cfg.BaseURL + "/models"
}

func (p *OpenAICompat) ListModels(ctx context.Context) ([]ModelInfo, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, p.modelsEndpoint(), nil)
	if err != nil {
		return nil, fmt.Errorf("%s build models request: %w", p.cfg.Name, err)
	}
	p.applyAuth(req)

	resp, err := p.cfg.HTTPClient.Do(req)
	if err != nil {
		return nil, domain.NewError(domain.ErrKindTransport, p.cfg.Name+".ListModels", "request failed", err)
	}
	if resp == nil {
		return nil, domain.NewError(domain.ErrKindTransport, p.cfg.Name+".ListModels", "empty http response", domain.ErrTransport)
	}
	body, readErr := readAndClose(resp)
	if readErr != nil {
		return nil, readErr
	}
	if resp.StatusCode >= 400 {
		return nil, classifyHTTPError(p.cfg.Name+".ListModels", resp, body)
	}

	models := parseModelsBody(p.cfg.Name, p.cfg.Dialect, p.cfg.CostTier, body)
	seen := make(map[string]bool, len(models))
	for _, m := range models {
		seen[m.ID] = true
	}
	extraFree := p.cfg.Local || p.cfg.CostTier == "local_free"
	for _, extra := range p.cfg.ExtraModels {
		if extra != "" && !seen[extra] {
			seen[extra] = true
			models = append(models, ModelInfo{ID: extra, Provider: p.cfg.Name, IsFree: extraFree})
		}
	}
	p.mu.Lock()
	p.cachedModels = append([]ModelInfo(nil), models...)
	p.modelsLoaded = true
	p.modelsRetryAfterAt = time.Time{}
	p.mu.Unlock()
	return models, nil
}

func (p *OpenAICompat) resolveDefaultModel(ctx context.Context) string {
	if p.cfg.DefaultModel != "" {
		return p.cfg.DefaultModel
	}
	if len(p.cfg.ExtraModels) > 0 && p.cfg.ExtraModels[0] != "" {
		return p.cfg.ExtraModels[0]
	}
	p.mu.Lock()
	loaded := p.modelsLoaded
	retryAfter := p.modelsRetryAfterAt
	models := append([]ModelInfo(nil), p.cachedModels...)
	p.mu.Unlock()

	if !loaded && (retryAfter.IsZero() || time.Now().After(retryAfter)) {
		discovered, err := p.ListModels(ctx)
		if err == nil {
			models = discovered
		} else {
			p.mu.Lock()
			p.modelsRetryAfterAt = time.Now().Add(modelDiscoveryRetryTTL)
			p.mu.Unlock()
		}
	}
	if len(models) == 0 {
		return ""
	}
	if p.cfg.AutoFree || p.cfg.Local {
		for _, m := range models {
			if m.IsFree && m.ID != "" {
				return m.ID
			}
		}
	}
	for _, m := range models {
		if m.ID != "" {
			return m.ID
		}
	}
	return ""
}

func isZeroPrice(s string) bool {
	trimmed := strings.TrimSpace(s)
	if trimmed == "" {
		return false
	}
	v, err := strconv.ParseFloat(trimmed, 64)
	return err == nil && v == 0
}

func parseModelsBody(provName string, dialect Dialect, costTier string, body []byte) []ModelInfo {
	out := make([]ModelInfo, 0)
	switch dialect {
	case DialectOllama:
		var doc struct {
			Models []struct {
				Name string `json:"name"`
			} `json:"models"`
		}
		if json.Unmarshal(body, &doc) == nil {
			for _, m := range doc.Models {
				if m.Name != "" {
					out = append(out, ModelInfo{ID: m.Name, Provider: provName, IsFree: true})
				}
			}
		}
	case DialectGitHubModels:
		var items []struct {
			ID string `json:"id"`
		}
		if json.Unmarshal(body, &items) == nil {
			for _, m := range items {
				if m.ID != "" {
					out = append(out, ModelInfo{ID: m.ID, Provider: provName, IsFree: true})
				}
			}
		}
	case DialectOpenAICompat, DialectOpenRouter, DialectCloudflare:
		var doc struct {
			Data []struct {
				ID            string `json:"id"`
				ContextLength int    `json:"context_length"`
				Pricing       *struct {
					Prompt     string `json:"prompt"`
					Completion string `json:"completion"`
				} `json:"pricing"`
			} `json:"data"`
		}
		if json.Unmarshal(body, &doc) == nil {
			for _, m := range doc.Data {
				if m.ID == "" {
					continue
				}
				isFree := costTier != "paid" && dialect != DialectOpenRouter
				if dialect == DialectOpenRouter {
					isFree = strings.HasSuffix(m.ID, ":free") ||
						(m.Pricing != nil && isZeroPrice(m.Pricing.Prompt) && isZeroPrice(m.Pricing.Completion))
				}
				out = append(out, ModelInfo{
					ID:            m.ID,
					Provider:      provName,
					IsFree:        isFree,
					ContextWindow: m.ContextLength,
				})
			}
		}
	}
	return out
}

func (p *OpenAICompat) Generate(ctx context.Context, req GenerateRequest) (GenerateResponse, error) {
	if err := p.acquire(ctx); err != nil {
		return GenerateResponse{}, err
	}
	defer p.release()

	model := req.Model
	if model == "" {
		model = p.resolveDefaultModel(ctx)
	}

	messages := make([]map[string]string, 0, 2)
	if req.System != "" {
		messages = append(messages, map[string]string{"role": "system", "content": req.System})
	}
	messages = append(messages, map[string]string{"role": "user", "content": req.Prompt})

	payload := map[string]any{
		"model":    model,
		"messages": messages,
	}
	if req.MaxTokens > 0 {
		payload["max_tokens"] = req.MaxTokens
	}
	if req.Temperature > 0 {
		payload["temperature"] = req.Temperature
	}
	if len(req.JSONSchema) > 0 && json.Valid(req.JSONSchema) {
		var schemaObj any
		if err := json.Unmarshal(req.JSONSchema, &schemaObj); err == nil {
			if p.cfg.Dialect == DialectOllama {
				payload["format"] = schemaObj
			} else {
				payload["response_format"] = map[string]any{
					"type": "json_schema",
					"json_schema": map[string]any{
						"name":   "jobmate_output",
						"strict": true,
						"schema": schemaObj,
					},
				}
			}
		}
	}

	bodyBytes, err := json.Marshal(payload)
	if err != nil {
		return GenerateResponse{}, fmt.Errorf("%s marshal request: %w", p.cfg.Name, err)
	}

	start := time.Now()
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, p.cfg.BaseURL+"/chat/completions", bytes.NewReader(bodyBytes))
	if err != nil {
		return GenerateResponse{}, fmt.Errorf("%s build request: %w", p.cfg.Name, err)
	}
	httpReq.Header.Set("Content-Type", "application/json")
	p.applyAuth(httpReq)

	resp, err := p.cfg.HTTPClient.Do(httpReq)
	if err != nil {
		return GenerateResponse{}, domain.NewError(domain.ErrKindTransport, p.cfg.Name+".Generate", "request failed", err)
	}
	if resp == nil {
		return GenerateResponse{}, domain.NewError(domain.ErrKindTransport, p.cfg.Name+".Generate", "empty http response", domain.ErrTransport)
	}
	respBody, readErr := readAndClose(resp)
	if readErr != nil {
		return GenerateResponse{}, readErr
	}
	if resp.StatusCode >= 400 {
		return GenerateResponse{}, classifyHTTPError(p.cfg.Name+".Generate", resp, respBody)
	}

	var parsed struct {
		Model   string `json:"model"`
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
		Usage struct {
			PromptTokens     int `json:"prompt_tokens"`
			CompletionTokens int `json:"completion_tokens"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(respBody, &parsed); err != nil {
		return GenerateResponse{}, domain.NewError(domain.ErrKindValidationFailed, p.cfg.Name+".Generate", "invalid chat response JSON", err)
	}
	if len(parsed.Choices) == 0 {
		return GenerateResponse{}, domain.NewError(domain.ErrKindValidationFailed, p.cfg.Name+".Generate", "empty choices in response", domain.ErrValidationFailed)
	}
	usedModel := parsed.Model
	if usedModel == "" {
		usedModel = model
	}
	return GenerateResponse{
		Text:       parsed.Choices[0].Message.Content,
		Provider:   p.cfg.Name,
		Model:      usedModel,
		TokensIn:   parsed.Usage.PromptTokens,
		TokensOut:  parsed.Usage.CompletionTokens,
		LatencyMs:  time.Since(start).Milliseconds(),
		RateLimits: parseRateLimitHeaders(resp.Header),
	}, nil
}

func (p *OpenAICompat) HealthCheck(ctx context.Context) HealthStatus {
	start := time.Now()
	models, err := p.ListModels(ctx)
	hs := HealthStatus{
		Provider:  p.cfg.Name,
		Local:     p.cfg.Local,
		LatencyMs: time.Since(start).Milliseconds(),
	}
	if err != nil {
		hs.OK = false
		hs.ErrorDetail = err.Error()
		for _, kind := range []domain.ErrorKind{domain.ErrKindRateLimited, domain.ErrKindRegionRefused, domain.ErrKindAuthRequired, domain.ErrKindTransport} {
			if domain.IsKind(err, kind) {
				hs.ErrorKind = string(kind)
				break
			}
		}
		return hs
	}
	hs.OK = true
	hs.ModelCount = len(models)
	return hs
}

// FetchOpenRouterKeyStatus queries GET /api/v1/key for live credit/rate-limit metadata.
func (p *OpenAICompat) FetchOpenRouterKeyStatus(ctx context.Context) (remainingCredits float64, ok bool, err error) {
	if p.cfg.Dialect != DialectOpenRouter {
		return 0, false, nil
	}
	base := strings.TrimSuffix(p.cfg.BaseURL, "/v1")
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/v1/key", nil)
	if err != nil {
		return 0, false, fmt.Errorf("openrouter key request: %w", err)
	}
	p.applyAuth(req)
	resp, err := p.cfg.HTTPClient.Do(req)
	if err != nil {
		return 0, false, domain.NewError(domain.ErrKindTransport, "openrouter.KeyStatus", "request failed", err)
	}
	if resp == nil {
		return 0, false, domain.NewError(domain.ErrKindTransport, "openrouter.KeyStatus", "empty http response", domain.ErrTransport)
	}
	body, readErr := readAndClose(resp)
	if readErr != nil {
		return 0, false, readErr
	}
	if resp.StatusCode >= 400 {
		return 0, false, classifyHTTPError("openrouter.KeyStatus", resp, body)
	}
	var doc struct {
		Data struct {
			LimitRemaining *float64 `json:"limit_remaining"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &doc); err != nil {
		return 0, false, fmt.Errorf("decode openrouter key status: %w", err)
	}
	if doc.Data.LimitRemaining == nil {
		return 0, false, nil
	}
	return *doc.Data.LimitRemaining, true, nil
}

func (p *OpenAICompat) applyAuth(req *http.Request) {
	if p.cfg.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+p.cfg.APIKey)
	}
}

func readAndClose(resp *http.Response) ([]byte, error) {
	data, readErr := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	closeErr := resp.Body.Close()
	if readErr != nil {
		return nil, fmt.Errorf("read response body: %w", readErr)
	}
	if closeErr != nil {
		return nil, fmt.Errorf("close response body: %w", closeErr)
	}
	return data, nil
}

func classifyHTTPError(op string, resp *http.Response, body []byte) error {
	snippet := strings.TrimSpace(string(body))
	if len(snippet) > 200 {
		snippet = snippet[:200]
	}
	switch resp.StatusCode {
	case http.StatusTooManyRequests:
		snap := parseRateLimitHeaders(resp.Header)
		return domain.NewError(domain.ErrKindRateLimited, op, fmt.Sprintf("http 429: %s", snippet), domain.ErrRateLimited).WithRetryAfter(snap.RetryAfter)
	case http.StatusUnauthorized:
		return domain.NewError(domain.ErrKindAuthRequired, op, fmt.Sprintf("http 401: %s", snippet), domain.ErrAuthRequired)
	case http.StatusForbidden:
		lower := strings.ToLower(snippet)
		if strings.Contains(lower, "region") || strings.Contains(lower, "country") || strings.Contains(lower, "unsupported") || strings.Contains(lower, "terms") || strings.Contains(lower, "territory") || strings.Contains(lower, "not available in your") {
			return domain.NewError(domain.ErrKindRegionRefused, op, fmt.Sprintf("http 403 region/tos refusal: %s", snippet), domain.ErrRegionRefused)
		}
		return domain.NewError(domain.ErrKindAuthRequired, op, fmt.Sprintf("http 403 forbidden: %s", snippet), domain.ErrAuthRequired)
	default:
		return domain.NewError(domain.ErrKindTransport, op, fmt.Sprintf("http %d: %s", resp.StatusCode, snippet), domain.ErrTransport)
	}
}

func parseRateLimitHeaders(h http.Header) RateLimitSnapshot {
	var snap RateLimitSnapshot
	if v := h.Get("x-ratelimit-remaining-requests"); v != "" {
		if n, err := strconv.Atoi(strings.TrimSpace(v)); err == nil {
			snap.RemainingRequests = &n
		}
	}
	if v := h.Get("x-ratelimit-remaining-tokens"); v != "" {
		if n, err := strconv.Atoi(strings.TrimSpace(v)); err == nil {
			snap.RemainingTokens = &n
		}
	}
	if v := h.Get("retry-after"); v != "" {
		if d := netguard.ParseRetryAfter(v, time.Now().UTC(), netguard.DefaultMaxRetryAfter); d > 0 {
			snap.RetryAfter = d
		}
	}
	return snap
}

// DetectPortCollisions catches llama-server colliding with Strata on loopback :8080.
func DetectPortCollisions(endpoints map[string]string) []string {
	byHostPort := make(map[string][]string)
	for name, rawURL := range endpoints {
		u, err := url.Parse(rawURL)
		if err != nil || u.Host == "" {
			continue
		}
		host := strings.ToLower(u.Hostname())
		port := u.Port()
		if port == "" {
			if strings.EqualFold(u.Scheme, "https") {
				port = "443"
			} else {
				port = "80"
			}
		}
		switch host {
		case "localhost", "127.0.0.1", "::1", "0.0.0.0":
			host = "127.0.0.1"
		}
		key := net.JoinHostPort(host, port)
		byHostPort[key] = append(byHostPort[key], name)
	}
	var warnings []string
	for hp, names := range byHostPort {
		if len(names) > 1 {
			warnings = append(warnings, fmt.Sprintf("port collision on %s between %s (move llama-server off :8080 when running alongside Strata)", hp, strings.Join(names, ", ")))
		}
	}
	return warnings
}
