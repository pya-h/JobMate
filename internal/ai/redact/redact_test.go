package redact_test

import (
	"strings"
	"testing"

	"github.com/pya-h/JobMate/internal/ai/redact"
	"github.com/pya-h/JobMate/internal/domain"
	"github.com/pya-h/JobMate/internal/testkit"
)

func TestMain(m *testing.M) {
	testkit.VerifyNoLeaks(m)
}

func TestRedactAndRestore(t *testing.T) {
	r := redact.New(domain.Identity{
		FullName:    "Alex Example",
		DisplayName: "Alex",
		Email:       "alex@example.test",
		Phone:       "+1-555-0100",
	})

	input := "Contact Alex Example (alex@example.test or +1-555-0100). Hi Alex."
	out, mapping := r.Redact(input)
	for _, leak := range []string{"Alex Example", "alex@example.test", "+1-555-0100", "Alex"} {
		if strings.Contains(out, leak) {
			t.Fatalf("PII leaked in redacted output: %q (out=%q)", leak, out)
		}
	}
	restored := redact.Restore(out, mapping)
	if restored != input {
		t.Fatalf("restored mismatch:\n got: %q\nwant: %q", restored, input)
	}
}
