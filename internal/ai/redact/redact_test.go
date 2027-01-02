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

func TestRedactManyNoCollisionAndFencedJSONRestore(t *testing.T) {
	r := redact.New(domain.Identity{FullName: `Alex "Ace" Example`})
	outs, mapping := r.RedactMany(
		"System email sys@example.org phone +1-555-010-2000",
		"Prompt email user@example.org phone +1-555-010-3000 for Alex \"Ace\" Example",
	)
	if len(outs) != 2 {
		t.Fatalf("expected 2 redacted outputs, got %d", len(outs))
	}
	if strings.Contains(outs[0], "sys@example.org") || strings.Contains(outs[1], "user@example.org") {
		t.Fatalf("emails leaked: %+v", outs)
	}
	restoredSys := redact.Restore(outs[0], mapping)
	restoredPrompt := redact.Restore(outs[1], mapping)
	if !strings.Contains(restoredSys, "sys@example.org") || !strings.Contains(restoredPrompt, "user@example.org") {
		t.Fatalf("placeholder collision corrupted restore: sys=%q prompt=%q", restoredSys, restoredPrompt)
	}
	// Markdown-fenced JSON must escape restored quotes.
	fenced := "```json\n{\"name\":\"<PERSON_1>\"}\n```"
	restoredJSON := redact.Restore(fenced, mapping)
	if !strings.Contains(restoredJSON, `Alex \"Ace\" Example`) {
		t.Fatalf("expected quotes escaped inside fenced JSON, got %q", restoredJSON)
	}
}
