package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/pya-h/JobMate/internal/domain"
)

type ModelInfo struct {
	ID            string `json:"id"`
	Provider      string `json:"provider"`
	IsFree        bool   `json:"is_free"`
	ContextWindow int    `json:"context_window,omitempty"`
}

// StreamChunk delivers incremental reasoning or assistant output during streaming generation.
type StreamChunk struct {
	Kind string `json:"kind"` // "thinking" or "delta"
	Text string `json:"text"`
}

type GenerateRequest struct {
	Tier        domain.TaskTier   `json:"tier"`
	Task        string            `json:"-"`
	Model       string            `json:"model,omitempty"`
	System      string            `json:"system,omitempty"`
	Prompt      string            `json:"prompt"`
	JSONSchema  []byte            `json:"json_schema,omitempty"`
	MaxTokens   int               `json:"max_tokens,omitempty"`
	Temperature float64           `json:"temperature,omitempty"`
	OnStream    func(StreamChunk) `json:"-"`
}

type RateLimitSnapshot struct {
	RemainingRequests *int
	RemainingTokens   *int
	RetryAfter        time.Duration
}

type GenerateResponse struct {
	Text       string            `json:"text"`
	Thinking   string            `json:"thinking,omitempty"`
	Provider   string            `json:"provider"`
	Model      string            `json:"model"`
	TokensIn   int               `json:"tokens_in"`
	TokensOut  int               `json:"tokens_out"`
	LatencyMs  int64             `json:"latency_ms"`
	RateLimits RateLimitSnapshot `json:"-"`
}

type HealthStatus struct {
	Provider    string `json:"provider"`
	OK          bool   `json:"ok"`
	Local       bool   `json:"local"`
	LatencyMs   int64  `json:"latency_ms"`
	ModelCount  int    `json:"model_count"`
	ErrorKind   string `json:"error_kind,omitempty"`
	ErrorDetail string `json:"error_detail,omitempty"`
}

// IsChatModel filters out audio, embedding, rerank, moderation, image, video,
// and safety-classifier models so chat model selection only considers text
// generation models.
func IsChatModel(modelID string) bool {
	low := strings.ToLower(strings.TrimSpace(modelID))
	if low == "" {
		return false
	}
	for _, kw := range nonChatModelKeywords {
		if strings.Contains(low, kw) {
			return false
		}
	}
	return true
}

var nonChatModelKeywords = []string{
	"whisper",
	"tts",
	"text-to-speech",
	"speech",
	"transcribe",
	"embedding",
	"embed",
	"rerank",
	"moderation",
	"dall-e",
	"flux",
	"stable-diffusion",
	"sdxl",
	"imagen",
	"midjourney",
	"realtime",
	"audio",
	"guard",
	"shieldgemma",
	"prompt-guard",
	"bge-",
	"e5-",
	"jina-embeddings",
	"sora",
	"veo",
	"music",
	"vision-only",
	"ocr",
}

// EndpointProvider is implemented by providers backed by an HTTP base URL.
type EndpointProvider interface {
	BaseURL() string
}

type Provider interface {
	Name() string
	IsLocal() bool
	TrainsOnFreeTier() bool
	CostTier() string
	ListModels(ctx context.Context) ([]ModelInfo, error)
	Generate(ctx context.Context, req GenerateRequest) (GenerateResponse, error)
	HealthCheck(ctx context.Context) HealthStatus
}

// DecodeStructuredJSON extracts a JSON object/array from an LLM response
// (stripping optional Markdown code fences) and strictly decodes it into T.
func DecodeStructuredJSON[T any](raw string) (T, error) {
	var zero T
	cleaned := extractJSONPayload(raw)
	if cleaned == "" {
		return zero, domain.NewError(domain.ErrKindValidationFailed, "provider.DecodeStructuredJSON", "empty JSON payload", domain.ErrValidationFailed)
	}
	var out T
	if err := json.Unmarshal([]byte(cleaned), &out); err != nil {
		return zero, domain.NewError(domain.ErrKindValidationFailed, "provider.DecodeStructuredJSON", fmt.Sprintf("invalid structured JSON: %v", err), err)
	}
	return out, nil
}

func extractJSONPayload(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if strings.HasPrefix(s, "```") {
		if nl := strings.IndexByte(s, '\n'); nl >= 0 {
			s = s[nl+1:]
		}
		if end := strings.LastIndex(s, "```"); end >= 0 {
			s = s[:end]
		}
		s = strings.TrimSpace(s)
	}
	if json.Valid([]byte(s)) {
		return s
	}
	objStart := strings.IndexByte(s, '{')
	objEnd := strings.LastIndexByte(s, '}')
	arrStart := strings.IndexByte(s, '[')
	arrEnd := strings.LastIndexByte(s, ']')

	tryObj := func() (string, bool) {
		if objStart >= 0 && objEnd > objStart {
			cand := s[objStart : objEnd+1]
			if json.Valid([]byte(cand)) {
				return cand, true
			}
		}
		return "", false
	}
	tryArr := func() (string, bool) {
		if arrStart >= 0 && arrEnd > arrStart {
			cand := s[arrStart : arrEnd+1]
			if json.Valid([]byte(cand)) {
				return cand, true
			}
		}
		return "", false
	}

	// Try whichever outer delimiter appears first so a single-element JSON array
	// inside prose is not stripped down to its inner object.
	if arrStart >= 0 && (objStart < 0 || arrStart < objStart) {
		if cand, ok := tryArr(); ok {
			return cand
		}
		if cand, ok := tryObj(); ok {
			return cand
		}
	} else {
		if cand, ok := tryObj(); ok {
			return cand
		}
		if cand, ok := tryArr(); ok {
			return cand
		}
	}
	return s
}
