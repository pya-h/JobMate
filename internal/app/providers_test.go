package app

import (
	"strings"
	"testing"

	"github.com/pya-h/JobMate/internal/ai/cli_agent"
	"github.com/pya-h/JobMate/internal/ai/provider"
	"github.com/pya-h/JobMate/internal/config"
)

func TestBuildProvidersOpenCodeModeFromEnv(t *testing.T) {
	makeCfg := func(enabled bool, mode string) config.Config {
		cfg := config.Default()
		oc := cfg.AI.Providers["opencode"]
		oc.Enabled = enabled
		oc.Mode = mode
		cfg.AI.Providers = map[string]config.ProviderConfig{"opencode": oc}
		return cfg
	}
	envFn := func(vals map[string]string) func(string) string {
		return func(k string) string { return vals[k] }
	}

	t.Run("env zen_http overrides config serve", func(t *testing.T) {
		svc := NewService(Options{Getenv: envFn(map[string]string{
			"OPENCODE_API_KEY": "test-key",
			"OPENCODE_MODE":    "zen_http",
		}), DisableWebSearch: true})
		defer svc.Close()
		provs, infos, _ := svc.BuildProviders(makeCfg(true, "serve"))
		if len(provs) != 1 || len(infos) != 1 || !infos[0].Active {
			t.Fatalf("expected 1 active opencode provider, got provs=%d infos=%+v", len(provs), infos)
		}
		oc, ok := provs[0].(*provider.OpenAICompat)
		if !ok || oc.BaseURL() != "https://opencode.ai/zen/v1" {
			t.Fatalf("expected OpenAICompat zen_http adapter, got %T", provs[0])
		}
	})

	t.Run("env serve enables cli adapter without key", func(t *testing.T) {
		svc := NewService(Options{Getenv: envFn(map[string]string{
			"OPENCODE_MODE": "serve",
		}), DisableWebSearch: true})
		defer svc.Close()
		provs, infos, _ := svc.BuildProviders(makeCfg(false, "serve"))
		if len(provs) != 1 || !infos[0].Active {
			t.Fatalf("expected active opencode serve provider, got provs=%d infos=%+v", len(provs), infos)
		}
		if _, ok := provs[0].(*cli_agent.Adapter); !ok {
			t.Fatalf("expected cli_agent.Adapter for serve mode, got %T", provs[0])
		}
	})

	t.Run("env run_cli overrides key auto-zen", func(t *testing.T) {
		svc := NewService(Options{Getenv: envFn(map[string]string{
			"OPENCODE_API_KEY": "test-key",
			"OPENCODE_MODE":    "run_cli",
		}), DisableWebSearch: true})
		defer svc.Close()
		provs, _, _ := svc.BuildProviders(makeCfg(false, "serve"))
		if len(provs) != 1 {
			t.Fatalf("expected 1 opencode provider, got %d", len(provs))
		}
		if _, ok := provs[0].(*cli_agent.Adapter); !ok {
			t.Fatalf("expected cli_agent.Adapter for run_cli mode, got %T", provs[0])
		}
	})

	t.Run("invalid env mode reports skipped reason", func(t *testing.T) {
		svc := NewService(Options{Getenv: envFn(map[string]string{
			"OPENCODE_API_KEY": "test-key",
			"OPENCODE_MODE":    "bogus",
		}), DisableWebSearch: true})
		defer svc.Close()
		provs, infos, _ := svc.BuildProviders(makeCfg(false, "serve"))
		if len(provs) != 0 || len(infos) != 1 || infos[0].Active || !strings.Contains(infos[0].SkippedReason, "OPENCODE_MODE") {
			t.Fatalf("expected skipped provider with invalid OPENCODE_MODE reason, got provs=%d infos=%+v", len(provs), infos)
		}
	})

	t.Run("explicitly disabled cloud provider stays disabled even when API key is set", func(t *testing.T) {
		cfg := config.Default()
		gr := cfg.AI.Providers["groq"]
		gr.Enabled = false
		gr.Disabled = true
		cfg.AI.Providers = map[string]config.ProviderConfig{"groq": gr}
		svc := NewService(Options{Getenv: envFn(map[string]string{
			"GROQ_API_KEY": "gsk_test_key",
		}), DisableWebSearch: true})
		defer svc.Close()
		provs, infos, _ := svc.BuildProviders(cfg)
		if len(provs) != 0 || len(infos) != 1 || infos[0].Active {
			t.Fatalf("expected disabled groq provider to stay inactive even with key, got provs=%d infos=%+v", len(provs), infos)
		}
	})
}
