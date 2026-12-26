package compute_test

import (
	"testing"

	"github.com/pya-h/JobMate/internal/compute"
)

func TestAutomatonWordBoundariesAndUnicode(t *testing.T) {
	a := compute.NewAutomaton([]compute.Pattern{
		{ID: "go", Phrase: "Go", Kind: "skill", WordBoundary: true},
		{ID: "ai", Phrase: "AI", Kind: "skill", WordBoundary: true},
		{ID: "cliche", Phrase: "in today's fast-paced", Kind: "cliche", WordBoundary: false},
		{ID: "lev", Phrase: "leverage", Kind: "cliche", WordBoundary: true},
	})

	text := "Going forward, paid tools are out; we use Go and AI to leverage speed in today's fast-paced world."
	hits := a.FindAll(text)
	want := []string{"go", "ai", "lev", "cliche"}
	if len(hits) != len(want) {
		t.Fatalf("got %d hits (%+v), want %v", len(hits), hits, want)
	}
	for i, w := range want {
		if hits[i].PatternID != w {
			t.Fatalf("hit[%d] = %q want %q", i, hits[i].PatternID, w)
		}
		slice := text[hits[i].Start:hits[i].End]
		if slice == "" {
			t.Fatalf("empty byte span for %+v", hits[i])
		}
	}
}
