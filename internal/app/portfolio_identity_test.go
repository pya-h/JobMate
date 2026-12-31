package app

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/pya-h/JobMate/internal/domain"
	"github.com/pya-h/JobMate/internal/workspace"
)

func TestLoadCompiledIdentityRecompilesStaleCache(t *testing.T) {
	root := t.TempDir()
	ws := workspace.Paths{
		KBDir:    filepath.Join(root, "kb"),
		StateDir: filepath.Join(root, "state"),
	}
	if err := os.MkdirAll(ws.KBDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(ws.StateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws.KBDir, "profile.md"), []byte("## Identity\nFull Name: Fresh Name\nEmail: fresh@example.test\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	stale, err := json.Marshal(domain.CompiledKB{SchemaVersion: 2, Identity: domain.Identity{FullName: "Stale Name"}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws.StateDir, "compiled_kb.json"), stale, 0o600); err != nil {
		t.Fatal(err)
	}

	s := NewService(Options{Getenv: func(string) string { return "" }, DisableAIProviders: true, DisableWebSearch: true})
	defer s.Close()
	identity := s.loadCompiledIdentity(context.Background(), ws)
	if identity.FullName != "Fresh Name" {
		t.Fatalf("expected profile.md identity to supersede stale cache, got %q", identity.FullName)
	}
}
