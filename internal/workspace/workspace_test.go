package workspace_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/pya-h/JobMate/internal/domain"
	"github.com/pya-h/JobMate/internal/testkit"
	"github.com/pya-h/JobMate/internal/workspace"
)

func TestMain(m *testing.M) {
	testkit.VerifyNoLeaks(m)
}

func TestResolveAndConfine(t *testing.T) {
	root := t.TempDir()
	ws, err := workspace.Resolve(root, "")
	if err != nil {
		t.Fatalf("Resolve default: %v", err)
	}
	if ws.UserSlug != workspace.DefaultUserSlug {
		t.Fatalf("got slug %q, want %q", ws.UserSlug, workspace.DefaultUserSlug)
	}
	if err := ws.EnsureDirs(); err != nil {
		t.Fatalf("EnsureDirs: %v", err)
	}

	okPath, err := workspace.Confine(ws.KBDir, "notes/profile.md")
	if err != nil {
		t.Fatalf("Confine valid path: %v", err)
	}
	want := filepath.Join(ws.KBDir, "notes", "profile.md")
	if okPath != want {
		t.Fatalf("got %q, want %q", okPath, want)
	}

	badPaths := []string{"", "../config/config.toml", "/etc/passwd", "a/../../secret"}
	for _, rel := range badPaths {
		if _, err := workspace.Confine(ws.KBDir, rel); !domain.IsKind(err, domain.ErrKindValidationFailed) {
			t.Errorf("Confine(%q) err = %v, want ValidationFailed", rel, err)
		}
	}

	outside := t.TempDir()
	escapeLink := filepath.Join(ws.KBDir, "escape")
	if err := os.Symlink(outside, escapeLink); err != nil {
		t.Fatalf("create symlink: %v", err)
	}
	if _, err := workspace.Confine(ws.KBDir, "escape/secret.md"); !domain.IsKind(err, domain.ErrKindValidationFailed) {
		t.Fatalf("symlink escape err = %v, want ValidationFailed", err)
	}
}

func TestValidateUserSlugRejectsTraversal(t *testing.T) {
	for _, bad := range []string{"../evil", "a/b", "Alice!", "-leading", "a\\b"} {
		if _, err := workspace.ValidateUserSlug(bad); !domain.IsKind(err, domain.ErrKindValidationFailed) {
			t.Errorf("ValidateUserSlug(%q) err = %v, want ValidationFailed", bad, err)
		}
	}
}
