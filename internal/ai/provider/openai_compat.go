package provider

import (
	"bufio"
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
	maxStreamScannerBytes  = 1 * 1024 * 1024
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
	streamClient       *http.Client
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
	var streamClient *http.Client
	if cfg.HTTPClient == nil {
		cfg.HTTPClient = &http.Client{Timeout: defaultTimeout}
		if base, ok := http.DefaultTransport.(*http.Transport); ok {
			tr := base.Clone()
			tr.ResponseHeaderTimeout = defaultTimeout
			streamClient = &http.Client{Transport: tr}
		} else {
			streamClient = &http.Client{}
		}
	} else {
		streamClient = cfg.HTTPClient
	}
	var sem chan struct{}
	if cfg.MaxInFlight > 0 {
		sem = make(chan struct{}, cfg.MaxInFlight)
	}
	return &OpenAICompat{cfg: cfg, streamClient: streamClient, sem: sem}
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
	case DialectCloudflare:
		if p.cfg.AccountID != "" {
			return fmt.Sprintf("https://api.cloudflare.com/client/v4/accounts/%s/ai/models/search?task=Text+Generation", p.cfg.AccountID)
		}
		if strings.Contains(p.cfg.BaseURL, "/ai/v1") {
			return strings.Replace(p.cfg.BaseURL, "/ai/v1", "/ai/models/search?task=Text+Generation", 1)
		}
		return p.cfg.BaseURL + "/models"
	case DialectOpenAICompat, DialectOpenRouter:
		return p.cfg.BaseURL + "/models"
	}
	return p.cfg.BaseURL + "/models"
}

var defaultCloudflareFreeModels = []string{
	"@cf/meta/llama-3.3-70b-instruct-fp8-fast",
	"@cf/qwen/qwen2.5-coder-32b-instruct",
	"@cf/meta/llama-3.1-8b-instruct",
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
		httpErr := classifyHTTPError(p.cfg.Name+".ListModels", resp, body)
		// Only fall back to curated Cloudflare models when the failure is not an auth/region refusal.
		if p.cfg.Dialect == DialectCloudflare &&
			!domain.IsKind(httpErr, domain.ErrKindAuthRequired) &&
			!domain.IsKind(httpErr, domain.ErrKindRegionRefused) {
			models := p.cloudflareFallbackModels()
			p.mu.Lock()
			p.cachedModels = append([]ModelInfo(nil), models...)
			p.modelsLoaded = true
			p.modelsRetryAfterAt = time.Time{}
			p.mu.Unlock()
			return models, nil
		}
		return nil, httpErr
	}

	models := parseModelsBody(p.cfg.Name, p.cfg.Dialect, p.cfg.CostTier, body)
	if p.cfg.Dialect == DialectCloudflare && len(models) == 0 {
		models = p.cloudflareFallbackModels()
	}
	seen := make(map[string]bool, len(models))
	for _, m := range models {
		seen[m.ID] = true
	}
	for _, extra := range p.cfg.ExtraModels {
		if extra != "" && !seen[extra] {
			seen[extra] = true
			extraFree := p.cfg.Local || p.cfg.CostTier == "local_free" ||
				(p.cfg.CostTier != "paid" && (p.cfg.Dialect != DialectOpenRouter || strings.HasSuffix(extra, ":free") || extra == "openrouter/free"))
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

func (p *OpenAICompat) cloudflareFallbackModels() []ModelInfo {
	isFree := p.cfg.CostTier != "paid"
	out := make([]ModelInfo, 0, len(defaultCloudflareFreeModels)+len(p.cfg.ExtraModels))
	seen := make(map[string]bool, len(defaultCloudflareFreeModels))
	for _, id := range defaultCloudflareFreeModels {
		if !seen[id] {
			seen[id] = true
			out = append(out, ModelInfo{ID: id, Provider: p.cfg.Name, IsFree: isFree})
		}
	}
	for _, extra := range p.cfg.ExtraModels {
		if extra != "" && !seen[extra] {
			seen[extra] = true
			out = append(out, ModelInfo{ID: extra, Provider: p.cfg.Name, IsFree: isFree})
		}
	}
	return out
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
				if m.Name != "" && IsChatModel(m.Name) {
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
				if m.ID != "" && IsChatModel(m.ID) {
					out = append(out, ModelInfo{ID: m.ID, Provider: provName, IsFree: true})
				}
			}
		}
	case DialectCloudflare:
		var cfDoc struct {
			Data []struct {
				ID string `json:"id"`
			} `json:"data"`
			Result []struct {
				ID   string `json:"id"`
				Name string `json:"name"`
			} `json:"result"`
		}
		if json.Unmarshal(body, &cfDoc) == nil {
			seen := make(map[string]bool)
			isFree := costTier != "paid"
			for _, m := range cfDoc.Data {
				if m.ID != "" && IsChatModel(m.ID) && !seen[m.ID] {
					seen[m.ID] = true
					out = append(out, ModelInfo{ID: m.ID, Provider: provName, IsFree: isFree})
				}
			}
			for _, m := range cfDoc.Result {
				id := strings.TrimSpace(m.Name)
				if id == "" {
					id = strings.TrimSpace(m.ID)
				}
				if id != "" && IsChatModel(id) && !seen[id] {
					seen[id] = true
					out = append(out, ModelInfo{ID: id, Provider: provName, IsFree: isFree})
				}
			}
		}
	case DialectOpenAICompat, DialectOpenRouter:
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
				if m.ID == "" || !IsChatModel(m.ID) {
					continue
				}
				isFree := costTier != "paid" && dialect != DialectOpenRouter
				if dialect == DialectOpenRouter {
					isFree = m.ID == "openrouter/free" ||
						strings.HasSuffix(m.ID, ":free") ||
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

	wantStream := req.OnStream != nil
	includeSchema := len(req.JSONSchema) > 0 && json.Valid(req.JSONSchema)
	includeStreamOpts := wantStream && p.cfg.Dialect != DialectCloudflare

	buildPayload := func(withSchema, withStreamOpts bool) ([]byte, bool, error) {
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
		if wantStream {
			payload["stream"] = true
			if withStreamOpts {
				payload["stream_options"] = map[string]any{"include_usage": true}
			}
		}
		sentSchema := false
		if withSchema {
			var schemaObj any
			if err := json.Unmarshal(req.JSONSchema, &schemaObj); err == nil {
				sentSchema = true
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
		b, err := json.Marshal(payload)
		if err != nil {
			return nil, sentSchema, fmt.Errorf("marshal chat payload: %w", err)
		}
		return b, sentSchema, nil
	}

	client := p.cfg.HTTPClient
	if wantStream && p.streamClient != nil {
		client = p.streamClient
	}

	doRequest := func(bodyBytes []byte) (*http.Response, error) {
		httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, p.cfg.BaseURL+"/chat/completions", bytes.NewReader(bodyBytes))
		if err != nil {
			return nil, fmt.Errorf("%s build request: %w", p.cfg.Name, err)
		}
		httpReq.Header.Set("Content-Type", "application/json")
		if wantStream {
			httpReq.Header.Set("Accept", "text/event-stream, application/json")
		}
		p.applyAuth(httpReq)
		resp, err := client.Do(httpReq)
		if err != nil {
			return nil, domain.NewError(domain.ErrKindTransport, p.cfg.Name+".Generate", "request failed", err)
		}
		if resp == nil {
			return nil, domain.NewError(domain.ErrKindTransport, p.cfg.Name+".Generate", "empty http response", domain.ErrTransport)
		}
		return resp, nil
	}

	bodyBytes, sentSchema, err := buildPayload(includeSchema, includeStreamOpts)
	if err != nil {
		return GenerateResponse{}, fmt.Errorf("%s marshal request: %w", p.cfg.Name, err)
	}

	start := time.Now()
	resp, err := doRequest(bodyBytes)
	if err != nil {
		return GenerateResponse{}, err
	}

	// Retry once without strict response_format / stream_options when a provider rejects them with 400/422.
	if (resp.StatusCode == http.StatusBadRequest || resp.StatusCode == http.StatusUnprocessableEntity) && (sentSchema || includeStreamOpts) {
		if _, drainErr := readAndClose(resp); drainErr != nil {
			return GenerateResponse{}, drainErr
		}
		retryBytes, _, mErr := buildPayload(false, false)
		if mErr != nil {
			return GenerateResponse{}, fmt.Errorf("%s marshal fallback request: %w", p.cfg.Name, mErr)
		}
		retryResp, rErr := doRequest(retryBytes)
		if rErr != nil {
			return GenerateResponse{}, rErr
		}
		resp = retryResp
	}
	respOwned := true
	defer func() {
		if respOwned && resp != nil && resp.Body != nil {
			if cErr := resp.Body.Close(); cErr != nil {
				return
			}
		}
	}()

	if resp.StatusCode >= 400 {
		respOwned = false
		respBody, readErr := readAndClose(resp)
		if readErr != nil {
			return GenerateResponse{}, readErr
		}
		return GenerateResponse{}, classifyHTTPError(p.cfg.Name+".Generate", resp, respBody)
	}

	ct := strings.ToLower(resp.Header.Get("Content-Type"))
	if wantStream && strings.Contains(ct, "text/event-stream") {
		respOwned = false
		return p.readSSEResponse(resp, model, start, req.OnStream)
	}

	respOwned = false
	respBody, readErr := readAndClose(resp)
	if readErr != nil {
		return GenerateResponse{}, readErr
	}
	out, err := p.parseChatCompletionJSON(respBody, model, start, parseRateLimitHeaders(resp.Header))
	if err != nil {
		return GenerateResponse{}, err
	}
	if wantStream {
		if out.Thinking != "" {
			req.OnStream(StreamChunk{Kind: "thinking", Text: out.Thinking})
		}
		if out.Text != "" {
			req.OnStream(StreamChunk{Kind: "delta", Text: out.Text})
		}
	}
	return out, nil
}

func (p *OpenAICompat) parseChatCompletionJSON(respBody []byte, fallbackModel string, start time.Time, rl RateLimitSnapshot) (GenerateResponse, error) {
	var parsed struct {
		Model   string `json:"model"`
		Choices []struct {
			Message struct {
				Content          string `json:"content"`
				ReasoningContent string `json:"reasoning_content"`
				Reasoning        string `json:"reasoning"`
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
		usedModel = fallbackModel
	}
	msg := parsed.Choices[0].Message
	extraThink := strings.TrimSpace(msg.ReasoningContent)
	if extraThink == "" {
		extraThink = strings.TrimSpace(msg.Reasoning)
	}
	inlineThink, cleanText := extractThinkTags(msg.Content)
	thinking := joinThinking(extraThink, inlineThink)
	return GenerateResponse{
		Text:       cleanText,
		Thinking:   thinking,
		Provider:   p.cfg.Name,
		Model:      usedModel,
		TokensIn:   parsed.Usage.PromptTokens,
		TokensOut:  parsed.Usage.CompletionTokens,
		LatencyMs:  time.Since(start).Milliseconds(),
		RateLimits: rl,
	}, nil
}

func (p *OpenAICompat) readSSEResponse(resp *http.Response, fallbackModel string, start time.Time, onStream func(StreamChunk)) (GenerateResponse, error) {
	defer func() {
		if err := resp.Body.Close(); err != nil {
			return
		}
	}()
	rl := parseRateLimitHeaders(resp.Header)

	var (
		textBuf     strings.Builder
		thinkingBuf strings.Builder
		usedModel   = fallbackModel
		tokensIn    int
		tokensOut   int
		bytesRead   int64
	)

	splitter := newThinkSplitter(func(kind, chunk string) {
		if chunk == "" {
			return
		}
		if kind == "thinking" {
			thinkingBuf.WriteString(chunk)
		} else {
			textBuf.WriteString(chunk)
		}
		if onStream != nil {
			onStream(StreamChunk{Kind: kind, Text: chunk})
		}
	})

	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 0, 64*1024), maxStreamScannerBytes)
	for sc.Scan() {
		line := sc.Text()
		bytesRead += int64(len(line)) + 1
		if bytesRead > maxResponseBytes {
			break
		}
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, ":") {
			continue
		}
		if !strings.HasPrefix(trimmed, "data:") {
			continue
		}
		payload := strings.TrimSpace(strings.TrimPrefix(trimmed, "data:"))
		if payload == "[DONE]" {
			break
		}
		var chunk struct {
			Model   string `json:"model"`
			Choices []struct {
				Delta struct {
					Content          string `json:"content"`
					ReasoningContent string `json:"reasoning_content"`
					Reasoning        string `json:"reasoning"`
				} `json:"delta"`
			} `json:"choices"`
			Usage *struct {
				PromptTokens     int `json:"prompt_tokens"`
				CompletionTokens int `json:"completion_tokens"`
			} `json:"usage"`
		}
		if json.Unmarshal([]byte(payload), &chunk) != nil {
			continue
		}
		if chunk.Model != "" {
			usedModel = chunk.Model
		}
		if chunk.Usage != nil {
			if chunk.Usage.PromptTokens > 0 {
				tokensIn = chunk.Usage.PromptTokens
			}
			if chunk.Usage.CompletionTokens > 0 {
				tokensOut = chunk.Usage.CompletionTokens
			}
		}
		for _, ch := range chunk.Choices {
			reason := ch.Delta.ReasoningContent
			if reason == "" {
				reason = ch.Delta.Reasoning
			}
			if reason != "" {
				thinkingBuf.WriteString(reason)
				if onStream != nil {
					onStream(StreamChunk{Kind: "thinking", Text: reason})
				}
			}
			if ch.Delta.Content != "" {
				splitter.Write(ch.Delta.Content)
			}
		}
	}
	if err := sc.Err(); err != nil {
		return GenerateResponse{}, domain.NewError(domain.ErrKindTransport, p.cfg.Name+".Generate", "stream read failed", err)
	}
	splitter.Flush()

	return GenerateResponse{
		Text:       textBuf.String(),
		Thinking:   strings.TrimSpace(thinkingBuf.String()),
		Provider:   p.cfg.Name,
		Model:      usedModel,
		TokensIn:   tokensIn,
		TokensOut:  tokensOut,
		LatencyMs:  time.Since(start).Milliseconds(),
		RateLimits: rl,
	}, nil
}

func joinThinking(a, b string) string {
	a = strings.TrimSpace(a)
	b = strings.TrimSpace(b)
	switch {
	case a == "":
		return b
	case b == "":
		return a
	default:
		return a + "\n" + b
	}
}

func extractThinkTags(raw string) (thinking, clean string) {
	if !strings.Contains(raw, "<think>") {
		return "", raw
	}
	var thinkBuf, cleanBuf strings.Builder
	s := newThinkSplitter(func(kind, chunk string) {
		if kind == "thinking" {
			thinkBuf.WriteString(chunk)
		} else {
			cleanBuf.WriteString(chunk)
		}
	})
	s.Write(raw)
	s.Flush()
	return strings.TrimSpace(thinkBuf.String()), strings.TrimSpace(cleanBuf.String())
}

// thinkSplitter incrementally splits inline <think>...</think> blocks from
// streamed delta.content without leaking partial tag prefixes into output.
type thinkSplitter struct {
	emit    func(kind, chunk string)
	inThink bool
	pending string
}

func newThinkSplitter(emit func(kind, chunk string)) *thinkSplitter {
	return &thinkSplitter{emit: emit}
}

func (s *thinkSplitter) Write(chunk string) {
	s.pending += chunk
	for len(s.pending) > 0 {
		if s.inThink {
			const closeTag = "</think>"
			if idx := strings.Index(s.pending, closeTag); idx >= 0 {
				if idx > 0 {
					s.emit("thinking", s.pending[:idx])
				}
				s.pending = s.pending[idx+len(closeTag):]
				s.inThink = false
				continue
			}
			keep := partialSuffixLen(s.pending, closeTag)
			if len(s.pending) > keep {
				s.emit("thinking", s.pending[:len(s.pending)-keep])
				s.pending = s.pending[len(s.pending)-keep:]
			}
			return
		}
		const openTag = "<think>"
		if idx := strings.Index(s.pending, openTag); idx >= 0 {
			if idx > 0 {
				s.emit("delta", s.pending[:idx])
			}
			s.pending = s.pending[idx+len(openTag):]
			s.inThink = true
			continue
		}
		keep := partialSuffixLen(s.pending, openTag)
		if len(s.pending) > keep {
			s.emit("delta", s.pending[:len(s.pending)-keep])
			s.pending = s.pending[len(s.pending)-keep:]
		}
		return
	}
}

func (s *thinkSplitter) Flush() {
	if s.pending == "" {
		return
	}
	if s.inThink {
		s.emit("thinking", s.pending)
	} else {
		s.emit("delta", s.pending)
	}
	s.pending = ""
}

func partialSuffixLen(s, tag string) int {
	maxCheck := min(len(s), len(tag)-1)
	for n := maxCheck; n > 0; n-- {
		if strings.HasSuffix(s, tag[:n]) {
			return n
		}
	}
	return 0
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
	case http.StatusPaymentRequired:
		return domain.NewError(domain.ErrKindRateLimited, op, fmt.Sprintf("http 402 payment/credits required: %s", snippet), domain.ErrRateLimited)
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
