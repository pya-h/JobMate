package provider_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/pya-h/JobMate/internal/ai/provider"
	"github.com/pya-h/JobMate/internal/domain"
	"github.com/pya-h/JobMate/internal/testkit"
)

func TestMain(m *testing.M) {
	testkit.VerifyNoLeaks(m)
}

func TestOpenAICompatModelsGenerateAndErrors(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/models":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"data":[{"id":"free-model","pricing":{"prompt":"0","completion":"0"}},{"id":"paid-model","pricing":{"prompt":"0.01","completion":"0.02"}}]}`))
		case "/v1/chat/completions":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body["model"] == "trigger-429" {
				w.Header().Set("Retry-After", "12")
				w.WriteHeader(http.StatusTooManyRequests)
				_, _ = w.Write([]byte("slow down"))
				return
			}
			if body["model"] == "trigger-403" {
				w.WriteHeader(http.StatusForbidden)
				_, _ = w.Write([]byte("unsupported region"))
				return
			}
			w.Header().Set("x-ratelimit-remaining-requests", "42")
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"model":"free-model","choices":[{"message":{"content":"{\"ok\":true}"}}],"usage":{"prompt_tokens":10,"completion_tokens":5}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	p := provider.NewOpenAICompat(provider.OpenAICompatConfig{
		Name:    "openrouter-test",
		BaseURL: srv.URL + "/v1",
		Dialect: provider.DialectOpenRouter,
		Local:   false,
	})

	ctx := context.Background()
	models, err := p.ListModels(ctx)
	if err != nil {
		t.Fatalf("ListModels: %v", err)
	}
	if len(models) != 2 || !models[0].IsFree || models[1].IsFree {
		t.Fatalf("unexpected free model detection: %+v", models)
	}

	resp, err := p.Generate(ctx, provider.GenerateRequest{
		Tier:       domain.TierNano,
		Model:      "free-model",
		Prompt:     "test",
		JSONSchema: []byte(`{"type":"object","properties":{"ok":{"type":"boolean"}}}`),
	})
	if err != nil {
		t.Fatalf("Generate: %v", err)
	}
	if resp.RateLimits.RemainingRequests == nil || *resp.RateLimits.RemainingRequests != 42 {
		t.Fatalf("expected remaining requests header 42, got %+v", resp.RateLimits)
	}

	if _, err := p.Generate(ctx, provider.GenerateRequest{Model: "trigger-429", Prompt: "x"}); !domain.IsKind(err, domain.ErrKindRateLimited) {
		t.Fatalf("expected RateLimited, got %v", err)
	}
	if _, err := p.Generate(ctx, provider.GenerateRequest{Model: "trigger-403", Prompt: "x"}); !domain.IsKind(err, domain.ErrKindRegionRefused) {
		t.Fatalf("expected RegionRefused, got %v", err)
	}
}

func TestDetectPortCollisions(t *testing.T) {
	warnings := provider.DetectPortCollisions(map[string]string{
		"strata":    "http://127.0.0.1:8080/v1",
		"llama-cpp": "http://127.0.0.1:8080/v1",
		"ollama":    "http://127.0.0.1:11434/v1",
	})
	if len(warnings) != 1 || !strings.Contains(warnings[0], "127.0.0.1:8080") {
		t.Fatalf("expected 8080 collision warning, got %+v", warnings)
	}
}

func FuzzDecodeStructuredJSON(f *testing.F) {
	f.Add(`{"ok":true}`)
	f.Add("```json\n{\"ok\":true}\n```")
	f.Add("Here is JSON: {\"ok\":false} hope that helps!")
	f.Add("broken {")
	f.Fuzz(func(_ *testing.T, raw string) {
		_, _ = provider.DecodeStructuredJSON[map[string]any](raw)
	})
}

func TestOpenAICompatLazyAutoModelDiscovery(t *testing.T) {
	var seenModel string
	var listHits int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/models":
			listHits++
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"data":[{"id":"paid-big","pricing":{"prompt":"0.01","completion":"0.02"}},{"id":"vendor/free-fast","pricing":{"prompt":"0","completion":"0"}}]}`))
		case "/v1/chat/completions":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			if m, ok := body["model"].(string); ok {
				seenModel = m
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"model":"vendor/free-fast","choices":[{"message":{"content":"ok"}}],"usage":{"prompt_tokens":3,"completion_tokens":1}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	p := provider.NewOpenAICompat(provider.OpenAICompatConfig{
		Name:     "auto-or",
		BaseURL:  srv.URL + "/v1",
		Dialect:  provider.DialectOpenRouter,
		AutoFree: true,
	})
	resp, err := p.Generate(context.Background(), provider.GenerateRequest{Prompt: "hi"})
	if err != nil {
		t.Fatalf("Generate: %v", err)
	}
	if listHits != 1 {
		t.Fatalf("expected 1 lazy ListModels call, got %d", listHits)
	}
	if seenModel != "vendor/free-fast" {
		t.Fatalf("expected discovered free model vendor/free-fast, got %q", seenModel)
	}
	if resp.Text != "ok" {
		t.Fatalf("unexpected response text: %q", resp.Text)
	}
}

func TestOpenAICompatStreamingAndThinkTags(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body["stream"] != true {
			t.Errorf("expected stream=true")
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: {\"model\":\"reasoner-1\",\"choices\":[{\"delta\":{\"reasoning_content\":\"plan step\"}}]}\n\n"))
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"<thi\"}}]}\n\n"))
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"nk>check</think>{\"}}]}\n\n"))
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"\\\"ok\\\":true}\"}}],\"usage\":{\"prompt_tokens\":12,\"completion_tokens\":8}}\n\n"))
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}))
	defer srv.Close()

	p := provider.NewOpenAICompat(provider.OpenAICompatConfig{
		Name:    "stream-test",
		BaseURL: srv.URL + "/v1",
	})
	var thinkOut, textOut strings.Builder
	resp, err := p.Generate(context.Background(), provider.GenerateRequest{
		Model:  "reasoner-1",
		Prompt: "go",
		OnStream: func(ch provider.StreamChunk) {
			if ch.Kind == "thinking" {
				thinkOut.WriteString(ch.Text)
			} else {
				textOut.WriteString(ch.Text)
			}
		},
	})
	if err != nil {
		t.Fatalf("streaming Generate: %v", err)
	}
	if resp.Text != `{"ok":true}` || textOut.String() != `{"ok":true}` {
		t.Fatalf("unexpected text=%q streamed=%q", resp.Text, textOut.String())
	}
	if !strings.Contains(resp.Thinking, "plan step") || !strings.Contains(resp.Thinking, "check") {
		t.Fatalf("expected combined thinking, got %q", resp.Thinking)
	}
	if resp.TokensIn != 12 || resp.TokensOut != 8 {
		t.Fatalf("unexpected usage: in=%d out=%d", resp.TokensIn, resp.TokensOut)
	}
}

func TestOpenAICompatSchemaFallbackOn400(t *testing.T) {
	attempts := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempts++
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if _, hasSchema := body["response_format"]; hasSchema {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":"response_format not supported"}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"model":"m1","choices":[{"message":{"content":"<think>hmm</think>{\"ok\":true}"}}]}`))
	}))
	defer srv.Close()

	p := provider.NewOpenAICompat(provider.OpenAICompatConfig{
		Name:    "fallback-test",
		BaseURL: srv.URL + "/v1",
	})
	resp, err := p.Generate(context.Background(), provider.GenerateRequest{
		Model:      "m1",
		Prompt:     "test",
		JSONSchema: []byte(`{"type":"object","properties":{"ok":{"type":"boolean"}}}`),
	})
	if err != nil {
		t.Fatalf("Generate fallback failed: %v", err)
	}
	if attempts != 2 {
		t.Fatalf("expected 2 attempts (schema + fallback), got %d", attempts)
	}
	if resp.Text != `{"ok":true}` || resp.Thinking != "hmm" {
		t.Fatalf("unexpected resp: text=%q thinking=%q", resp.Text, resp.Thinking)
	}
}

func TestIsChatModelCloudflareAndHTTP402(t *testing.T) {
	if provider.IsChatModel("whisper-large-v3") || provider.IsChatModel("text-embedding-3-large") || provider.IsChatModel("playai-tts") || provider.IsChatModel("@cf/baai/bge-large-en-v1.5") || provider.IsChatModel("llama-guard-3-8b") {
		t.Fatal("expected non-chat models to be filtered out")
	}
	if !provider.IsChatModel("meta-llama/llama-3.3-70b-instruct:free") || !provider.IsChatModel("openrouter/free") || !provider.IsChatModel("@cf/meta/llama-3.3-70b-instruct-fp8-fast") {
		t.Fatal("expected chat models to pass IsChatModel")
	}

	var cfPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.Contains(r.URL.Path, "/ai/models/search"):
			cfPath = r.URL.Path
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"result":[{"name":"@cf/meta/llama-3.3-70b-instruct-fp8-fast"},{"name":"@cf/baai/bge-large-en-v1.5"},{"name":"@cf/openai/whisper-large-v3-turbo"}]}`))
		case strings.HasSuffix(r.URL.Path, "/chat/completions"):
			w.WriteHeader(http.StatusPaymentRequired)
			_, _ = w.Write([]byte(`{"error":"insufficient credits"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	cf := provider.NewOpenAICompat(provider.OpenAICompatConfig{
		Name:      "cloudflare",
		BaseURL:   srv.URL + "/client/v4/accounts/acct123/ai/v1",
		Dialect:   provider.DialectCloudflare,
		ModelsURL: srv.URL + "/client/v4/accounts/acct123/ai/models/search?task=Text+Generation",
	})
	models, err := cf.ListModels(context.Background())
	if err != nil {
		t.Fatalf("cf ListModels: %v", err)
	}
	if cfPath == "" || len(models) != 1 || models[0].ID != "@cf/meta/llama-3.3-70b-instruct-fp8-fast" || !models[0].IsFree {
		t.Fatalf("unexpected cloudflare models: path=%q models=%+v", cfPath, models)
	}

	if _, err := cf.Generate(context.Background(), provider.GenerateRequest{Model: models[0].ID, Prompt: "hi"}); !domain.IsKind(err, domain.ErrKindRateLimited) || !strings.Contains(err.Error(), "http 402") {
		t.Fatalf("expected http 402 RateLimited error, got %v", err)
	}
}

func TestOpenCodeFreeModelsFreeTierErrorAndSSEHardening(t *testing.T) {
	var sawSchema bool
	var sawReasoningEffort string
	var sawMaxTokens float64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/zen/v1/models":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"data":[{"id":"claude-sonnet-4-5"},{"id":"glm-4.7-free"},{"id":"big-pickle"},{"id":"paid-x","pricing":{"prompt":"0.01","completion":"0.02"}},{"id":"zero-y","pricing":{"prompt":"0","completion":"0"}}]}`))
		case "/zen/v1/chat/completions":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			_, sawSchema = body["response_format"]
			if re, ok := body["reasoning_effort"].(string); ok {
				sawReasoningEffort = re
			}
			if mt, ok := body["max_tokens"].(float64); ok {
				sawMaxTokens = mt
			}
			switch body["model"] {
			case "client-wall":
				w.WriteHeader(http.StatusForbidden)
				_, _ = w.Write([]byte(`{"type":"error","error":{"type":"FreeTierError","message":"OpenCode's free tier can only be used from within OpenCode"}}`))
			case "sse-error":
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = w.Write([]byte("data: {\"error\":{\"type\":\"FreeUsageLimitError\",\"message\":\"Free usage limit reached\"}}\n\n"))
			case "parts-ok":
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = w.Write([]byte("data: {\"model\":\"parts-ok\",\"choices\":[{\"delta\":{\"content\":[{\"type\":\"text\",\"text\":\"hi \"},{\"type\":\"text\",\"text\":\"there\"}]}}]}\n\n"))
				_, _ = w.Write([]byte("data: [DONE]\n\n"))
			case "stall":
				w.Header().Set("Content-Type", "text/event-stream")
				if f, ok := w.(http.Flusher); ok {
					_, _ = w.Write([]byte(": keep-alive\n\n"))
					f.Flush()
				}
				select {
				case <-time.After(2 * time.Second):
				case <-r.Context().Done():
				}
			case "groq-413":
				w.Header().Set("x-ratelimit-remaining-tokens", "0")
				w.Header().Set("x-ratelimit-reset-tokens", "7.5s")
				w.WriteHeader(http.StatusRequestEntityTooLarge)
				_, _ = w.Write([]byte(`{"error":{"message":"Request too large"}}`))
			default:
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"model":"ok","choices":[{"message":{"content":"ok"}}]}`))
			}
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	oc := provider.NewOpenAICompat(provider.OpenAICompatConfig{
		Name:              "opencode",
		BaseURL:           srv.URL + "/zen/v1",
		Dialect:           provider.DialectOpenCode,
		StreamIdleTimeout: 80 * time.Millisecond,
	})
	defer oc.CloseIdleConnections()

	models, err := oc.ListModels(context.Background())
	if err != nil {
		t.Fatalf("opencode ListModels: %v", err)
	}
	freeMap := make(map[string]bool, len(models))
	for _, m := range models {
		freeMap[m.ID] = m.IsFree
	}
	if freeMap["claude-sonnet-4-5"] || freeMap["paid-x"] {
		t.Fatalf("expected paid models marked non-free, got %+v", freeMap)
	}
	if !freeMap["glm-4.7-free"] || !freeMap["big-pickle"] || !freeMap["zero-y"] {
		t.Fatalf("expected free models marked free, got %+v", freeMap)
	}

	if _, err := oc.Generate(context.Background(), provider.GenerateRequest{
		Model:      "parts-ok",
		Prompt:     "hi",
		JSONSchema: []byte(`{"type":"object"}`),
	}); err != nil {
		t.Fatalf("parts-ok failed: %v", err)
	}
	if sawSchema {
		t.Fatal("expected opencode dialect to skip strict response_format")
	}

	if _, err := oc.Generate(context.Background(), provider.GenerateRequest{Model: "client-wall", Prompt: "hi"}); !domain.IsKind(err, domain.ErrKindAuthRequired) {
		t.Fatalf("expected FreeTierError -> AuthRequired, got %v", err)
	}
	if _, err := oc.Generate(context.Background(), provider.GenerateRequest{Model: "sse-error", Prompt: "hi"}); !domain.IsKind(err, domain.ErrKindRateLimited) {
		t.Fatalf("expected mid-stream FreeUsageLimitError -> RateLimited, got %v", err)
	}
	if _, err := oc.Generate(context.Background(), provider.GenerateRequest{Model: "stall", Prompt: "hi"}); !domain.IsKind(err, domain.ErrKindTransport) || !strings.Contains(err.Error(), "idle timeout") {
		t.Fatalf("expected idle timeout transport error, got %v", err)
	}

	groq := provider.NewOpenAICompat(provider.OpenAICompatConfig{
		Name:    "groq",
		BaseURL: srv.URL + "/zen/v1",
	})
	defer groq.CloseIdleConnections()
	if _, err := groq.Generate(context.Background(), provider.GenerateRequest{Model: "openai/gpt-oss-20b", Prompt: "hi", MaxTokens: 500}); err != nil {
		t.Fatalf("groq reasoning payload failed: %v", err)
	}
	if sawReasoningEffort != "low" || sawMaxTokens != 1524 {
		t.Fatalf("expected reasoning_effort=low and max_tokens=1524, got effort=%q max_tokens=%v", sawReasoningEffort, sawMaxTokens)
	}
	_, err = groq.Generate(context.Background(), provider.GenerateRequest{Model: "groq-413", Prompt: "hi"})
	if !domain.IsKind(err, domain.ErrKindRateLimited) || domain.RetryAfter(err) < 7*time.Second {
		t.Fatalf("expected http 413 RateLimited with ~7.5s RetryAfter, got %v (retry=%v)", err, domain.RetryAfter(err))
	}
}
