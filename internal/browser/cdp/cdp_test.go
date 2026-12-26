package cdp_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/pya-h/JobMate/internal/browser/cdp"
	"github.com/pya-h/JobMate/internal/testkit"
)

func TestMain(m *testing.M) {
	testkit.VerifyNoLeaks(m)
}

func TestResolveBrowserBinaryRejectsMissingPath(t *testing.T) {
	tmp := t.TempDir()
	fake := filepath.Join(tmp, "chrome")
	if err := os.WriteFile(fake, []byte("stub"), 0o755); err != nil {
		t.Fatal(err)
	}
	got, ok := cdp.ResolveBrowserBinary(fake)
	if !ok || got != fake {
		t.Fatalf("expected %q, got %q (ok=%v)", fake, got, ok)
	}
	// Broken symlink must not pass os.Stat check.
	broken := filepath.Join(tmp, "broken-chrome")
	if err := os.Symlink(filepath.Join(tmp, "nonexistent"), broken); err != nil {
		t.Fatal(err)
	}
	got2, ok2 := cdp.ResolveBrowserBinary(broken)
	if ok2 && got2 == broken {
		t.Fatal("broken symlink must not be accepted as working browser binary")
	}
}
