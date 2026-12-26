package prep

import (
	"os"
	"strings"
	"testing"
	"time"
)

func TestGenerateSelfContainedOfflinePrep(t *testing.T) {
	dir := t.TempDir()
	res, err := Generate(dir, Input{
		Slug:        "acme-go-backend",
		Company:     "Acme",
		Role:        "Go Backend Engineer",
		Skills:      []string{"Go", "PostgreSQL"},
		Assessments: []string{"HackerRank"},
		GeneratedAt: time.Date(2026, 12, 27, 0, 0, 0, 0, time.UTC),
	})
	if err != nil {
		t.Fatalf("Generate failed: %v", err)
	}
	if res.Questions < 5 {
		t.Fatalf("expected >= 5 tailored questions, got %d", res.Questions)
	}
	htmlBytes, err := os.ReadFile(res.AppHTML)
	if err != nil {
		t.Fatal(err)
	}
	htmlStr := string(htmlBytes)
	if strings.Contains(htmlStr, "http://") || strings.Contains(htmlStr, "https://") {
		t.Fatalf("offline prep app must contain zero external asset URLs")
	}
	if !strings.Contains(htmlStr, "Go Concurrency") || !strings.Contains(htmlStr, "PostgreSQL") {
		t.Fatalf("expected skill-specific practice questions in HTML")
	}
	guideBytes, err := os.ReadFile(res.StudyGuide)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(guideBytes), "practice-only") {
		t.Fatalf("expected practice-only disclaimer in study-guide.md")
	}
}

func TestGenerateEscapesScriptBreakoutAndMatchesStack(t *testing.T) {
	dir := t.TempDir()
	res, err := Generate(dir, Input{
		Slug:        "xss-check",
		Company:     "Acme",
		Role:        "</script>Engineer",
		Skills:      []string{"Python", "Kubernetes", "C++"},
		Assessments: []string{"take-home"},
	})
	if err != nil {
		t.Fatalf("Generate failed: %v", err)
	}
	raw, err := os.ReadFile(res.AppHTML)
	if err != nil {
		t.Fatal(err)
	}
	s := string(raw)
	if strings.Contains(s, "</script>Engineer") {
		t.Fatal("unescaped closing script tag leaked into HTML")
	}
	if !strings.Contains(s, "Python Runtime") || !strings.Contains(s, "Modern C++") || !strings.Contains(s, "Take-Home Review") {
		t.Fatalf("expected stack and assessment specific questions")
	}
}
