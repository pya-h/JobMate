package app

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pya-h/JobMate/internal/ai/provider"
	"github.com/pya-h/JobMate/internal/domain"
	"github.com/pya-h/JobMate/internal/ports"
	"github.com/pya-h/JobMate/internal/workspace"
)

func TestMergeKBAIIdentityReplacesStarterPlaceholders(t *testing.T) {
	base := domain.Identity{
		FullName:              "Your Name",
		Email:                 "you@example.com",
		Timezone:              "UTC+00:00",
		RelocationWillingness: "Open to remote",
		NoticePeriod:          "2 weeks",
		Languages:             []domain.LanguageSkill{{Name: "English", Level: "Fluent"}},
	}
	add := &kbAIIdentity{
		FullName:     "Paya",
		Email:        "paya@example.dev",
		Timezone:     "Europe/Berlin",
		Relocation:   "Open to relocation within the EU",
		NoticePeriod: "2 months",
		Languages:    []kbAILanguage{{Name: "German", Level: "Native"}},
		Links:        kbAILinks{GitHub: "https://github.com/payadev", Portfolio: "https://paya.dev"},
	}

	got := mergeKBAIIdentity(base, add)

	if got.FullName != "Paya" {
		t.Errorf("full name = %q, want collected value to replace starter placeholder", got.FullName)
	}
	if got.Email != "paya@example.dev" {
		t.Errorf("email = %q, want collected value to replace starter placeholder", got.Email)
	}
	if got.Timezone != "Europe/Berlin" {
		t.Errorf("timezone = %q, want collected value to replace starter placeholder", got.Timezone)
	}
	if got.RelocationWillingness != "Open to relocation within the EU" {
		t.Errorf("relocation = %q, want collected value to replace starter placeholder", got.RelocationWillingness)
	}
	if got.NoticePeriod != "2 months" {
		t.Errorf("notice period = %q, want collected value to replace starter placeholder", got.NoticePeriod)
	}
	if got.Links.GitHub != "https://github.com/payadev" {
		t.Errorf("github link = %q, want collected link", got.Links.GitHub)
	}
	if got.Links.Portfolio != "https://paya.dev" {
		t.Errorf("portfolio link = %q, want collected link", got.Links.Portfolio)
	}
	if len(got.Languages) != 2 {
		t.Fatalf("languages = %+v, want starter English plus collected German", got.Languages)
	}
	if got.Languages[1].Name != "German" || got.Languages[1].Level != "Native" {
		t.Errorf("appended language = %+v, want German/Native", got.Languages[1])
	}

	// The compiled input must never be mutated.
	if base.FullName != "Your Name" || base.Email != "you@example.com" || base.Timezone != "UTC+00:00" {
		t.Errorf("base identity was mutated: %+v", base)
	}
	if len(base.Languages) != 1 {
		t.Errorf("base languages mutated: %+v", base.Languages)
	}
}

func TestMergeKBAIIdentityKeepsRealValues(t *testing.T) {
	base := domain.Identity{
		FullName: "Real User",
		Email:    "real@user.dev",
		Timezone: "America/New_York",
		Links:    domain.IdentityLinks{GitHub: "https://github.com/realuser"},
	}
	add := &kbAIIdentity{
		FullName: "AI Guess",
		Email:    "ai@ai.dev",
		Timezone: "Europe/Berlin",
		Links:    kbAILinks{GitHub: "https://github.com/other"},
	}

	got := mergeKBAIIdentity(base, add)

	// Gap-fill semantics: values the user actually wrote are never overwritten.
	if got.FullName != "Real User" {
		t.Errorf("full name = %q, want user value preserved", got.FullName)
	}
	if got.Email != "real@user.dev" {
		t.Errorf("email = %q, want user value preserved", got.Email)
	}
	if got.Timezone != "America/New_York" {
		t.Errorf("timezone = %q, want user value preserved", got.Timezone)
	}
	if got.Links.GitHub != "https://github.com/realuser" {
		t.Errorf("github link = %q, want user value preserved", got.Links.GitHub)
	}
}

func TestMergeKBAIIdentityRejectsInvalidEmail(t *testing.T) {
	base := domain.Identity{}
	add := &kbAIIdentity{Email: "not-an-email", FullName: "Paya"}

	got := mergeKBAIIdentity(base, add)

	if got.Email != "" {
		t.Errorf("email = %q, want invalid email rejected", got.Email)
	}
	if got.FullName != "Paya" {
		t.Errorf("full name = %q, want valid fill", got.FullName)
	}
}

func TestRepairTruncatedJSONSalvagesCompleteMembers(t *testing.T) {
	// Model hit max_tokens mid-way through the last string value; the
	// identity and the first two questions were fully generated.
	truncated := `{"identity":{"full_name":"Paya","email":"paya@example.dev"},"projects":[],"questions":["q1","q2","tr`
	got := repairTruncatedJSON(truncated)
	if got == "" {
		t.Fatal("truncated JSON with complete members must be salvageable")
	}
	var review kbAIReview
	if err := json.Unmarshal([]byte(got), &review); err != nil {
		t.Fatalf("salvaged JSON must decode: %v (got %q)", err, got)
	}
	if review.Identity == nil || review.Identity.FullName != "Paya" {
		t.Errorf("identity lost in salvage: %+v", review.Identity)
	}
	if len(review.Questions) != 2 || review.Questions[0] != "q1" {
		t.Errorf("questions = %v, want the two complete ones", review.Questions)
	}
}

func TestRepairTruncatedJSONInsideNestedArray(t *testing.T) {
	truncated := `{"projects":[{"title":"JobMate","stack":["Go","Pos`
	got := repairTruncatedJSON(truncated)
	if got == "" {
		t.Fatal("nested-array truncation must be salvageable")
	}
	var review kbAIReview
	if err := json.Unmarshal([]byte(got), &review); err != nil {
		t.Fatalf("salvaged JSON must decode: %v (got %q)", err, got)
	}
	if len(review.Projects) != 1 || review.Projects[0].Title != "JobMate" {
		t.Errorf("projects = %+v, want the one complete project", review.Projects)
	}
	if len(review.Projects) > 0 && len(review.Projects[0].Stack) != 1 {
		t.Errorf("stack = %v, want only the complete Go entry", review.Projects[0].Stack)
	}
}

func TestRepairTruncatedJSONUnsalvageable(t *testing.T) {
	for _, in := range []string{
		"",
		"{",
		`{"a":`,
		`{"a":"x\`,           // ends mid escape sequence
		`{"a":"unterminated`, // ends inside a string
	} {
		if got := repairTruncatedJSON(in); got != "" {
			t.Errorf("repairTruncatedJSON(%q) = %q, want empty", in, got)
		}
	}
}

func TestRepairTruncatedJSONKeepsCompleteDocument(t *testing.T) {
	full := `{"identity":{"full_name":"Paya"},"questions":[]}`
	got := repairTruncatedJSON(full)
	if got == "" {
		t.Fatal("complete JSON must not be reported as unsalvageable")
	}
	if !json.Valid([]byte(got)) {
		t.Fatalf("salvaged complete JSON must stay valid: %q", got)
	}
}

func TestStripCodeFence(t *testing.T) {
	cases := []struct{ in, want string }{
		{"```json\n{\"a\":1}\n```", `{"a":1}`},
		{"```json\n{\"a\":1", `{"a":1`}, // truncated: no closing fence
		{"{\"a\":1}", `{"a":1}`},        // no fence at all
		{"```", "```"},                  // bare opener only: guard keeps the content intact
	}
	for _, c := range cases {
		if got := stripCodeFence(c.in); got != c.want {
			t.Errorf("stripCodeFence(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

// kbFinalizeStubRouter records every AI call and replies with canned
// responses in order, so tests can assert call order and payloads.
type kbFinalizeStubRouter struct {
	requests  []provider.GenerateRequest
	responses []string
}

func (st *kbFinalizeStubRouter) Generate(_ context.Context, req provider.GenerateRequest) (provider.GenerateResponse, error) {
	st.requests = append(st.requests, req)
	if len(st.requests) > len(st.responses) {
		return provider.GenerateResponse{}, fmt.Errorf("unexpected extra AI call #%d", len(st.requests))
	}
	return provider.GenerateResponse{Text: st.responses[len(st.requests)-1]}, nil
}

// TestRunKBFinalizeReviewsFilesBeforeParsedData pins the dependency order of
// the finalize passes: the raw-file review runs first, and the finalize pass
// receives the identity recovered from the files so it only asks about gaps
// that genuinely remain.
func TestRunKBFinalizeReviewsFilesBeforeParsedData(t *testing.T) {
	root := t.TempDir()
	svc := NewService(Options{WorkspacesRoot: root, Getenv: func(string) string { return "" }, DisableAIProviders: true, DisableWebSearch: true})
	defer svc.Close()
	ws, err := workspace.Resolve(root, "default")
	if err != nil {
		t.Fatalf("resolve workspace: %v", err)
	}
	if err := os.MkdirAll(ws.KBDir, 0o755); err != nil {
		t.Fatalf("mkdir kb: %v", err)
	}
	if err := os.MkdirAll(ws.StateDir, 0o755); err != nil {
		t.Fatalf("mkdir state: %v", err)
	}
	starterProfile := "## Identity\nFull Name: Your Name\nEmail: you@example.com\n\n## Links\nGitHub: \nLinkedIn: \n"
	if err := os.WriteFile(filepath.Join(ws.KBDir, "profile.md"), []byte(starterProfile), 0o644); err != nil {
		t.Fatalf("write profile: %v", err)
	}
	if err := os.WriteFile(filepath.Join(ws.KBDir, "identity-notes.txt"), []byte("Name: Paya\nEmail: paya@example.dev\n"), 0o644); err != nil {
		t.Fatalf("write notes: %v", err)
	}

	compiled := domain.CompiledKB{Identity: domain.Identity{FullName: "Your Name", Email: "you@example.com"}}
	stub := &kbFinalizeStubRouter{responses: []string{
		`{"identity":{"full_name":"Paya","email":"paya@example.dev"},"questions":["What is your notice period?"]}`,
		`{"questions":["Which seniority level should the profile show?"]}`,
	}}

	applied, err := svc.runKBFinalize(context.Background(), ws, compiled, stub)
	if err != nil {
		t.Fatalf("runKBFinalize: %v", err)
	}
	if len(stub.requests) != 2 {
		t.Fatalf("AI calls = %d, want 2", len(stub.requests))
	}
	if stub.requests[0].System != kbFileReviewSystemPrompt {
		t.Error("first AI call should be the raw-file review pass")
	}
	if stub.requests[1].System != kbFinalizeSystemPrompt {
		t.Error("second AI call should be the finalize pass")
	}
	if !strings.Contains(stub.requests[1].Prompt, "Paya") {
		t.Errorf("finalize payload should carry the identity recovered from files, got: %s", stub.requests[1].Prompt)
	}
	if !applied {
		t.Error("expected profile write from merged identity")
	}

	data, rErr := os.ReadFile(filepath.Join(ws.KBDir, "profile.md"))
	if rErr != nil {
		t.Fatalf("read profile: %v", rErr)
	}
	if !strings.Contains(string(data), "paya@example.dev") {
		t.Errorf("profile.md not synced with reviewed identity: %s", data)
	}

	questions, qErr := readPendingQuestionsJSON(ws.StateDir, false)
	if qErr != nil {
		t.Fatalf("read questions: %v", qErr)
	}
	if len(questions) != 2 {
		t.Fatalf("questions = %d, want 2", len(questions))
	}
}

func TestUpsertPendingQuestionJSONReplacesByID(t *testing.T) {
	dir := t.TempDir()
	createdAt := time.Now().UTC().Add(-time.Hour)
	first := ports.PendingQuestion{ID: "kbai-1", Question: "old?", CreatedAt: createdAt, Status: "pending"}
	if err := upsertPendingQuestionJSON(dir, first); err != nil {
		t.Fatalf("seed: %v", err)
	}
	rephrased := ports.PendingQuestion{ID: "kbai-1", Question: "rephrased?", Status: "pending"}
	if err := upsertPendingQuestionJSON(dir, rephrased); err != nil {
		t.Fatalf("upsert: %v", err)
	}
	qs, err := readPendingQuestionsJSON(dir, false)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if len(qs) != 1 {
		t.Fatalf("entries = %d, want 1", len(qs))
	}
	if qs[0].Question != "rephrased?" {
		t.Errorf("question = %q, want the rephrased text", qs[0].Question)
	}
	if !qs[0].CreatedAt.Equal(createdAt) {
		t.Errorf("creation time = %v, want the original %v preserved", qs[0].CreatedAt, createdAt)
	}
}

func TestUpsertPendingQuestionJSONKeepsAnsweredState(t *testing.T) {
	dir := t.TempDir()
	answeredAt := time.Now().UTC()
	answered := ports.PendingQuestion{ID: "kbai-2", Question: "q?", Status: "answered", Answer: "a", AnsweredAt: &answeredAt, CreatedAt: answeredAt.Add(-time.Hour)}
	if err := upsertPendingQuestionJSON(dir, answered); err != nil {
		t.Fatalf("seed: %v", err)
	}
	again := ports.PendingQuestion{ID: "kbai-2", Question: "rephrased?", Status: "pending"}
	if err := upsertPendingQuestionJSON(dir, again); err != nil {
		t.Fatalf("upsert: %v", err)
	}
	qs, err := readPendingQuestionsJSON(dir, false)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if len(qs) != 1 {
		t.Fatalf("entries = %d, want 1", len(qs))
	}
	if qs[0].Status != "answered" || qs[0].Answer != "a" {
		t.Errorf("answered state lost on re-upsert: %+v", qs[0])
	}
}

func TestUpsertPendingQuestionJSONAppendsDistinct(t *testing.T) {
	dir := t.TempDir()
	for _, id := range []string{"kbai-a", "kbai-b", ""} {
		q := ports.PendingQuestion{ID: id, Question: "q " + id, Status: "pending"}
		if err := upsertPendingQuestionJSON(dir, q); err != nil {
			t.Fatalf("upsert %q: %v", id, err)
		}
	}
	qs, err := readPendingQuestionsJSON(dir, false)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if len(qs) != 3 {
		t.Fatalf("entries = %d, want 3", len(qs))
	}
}

func TestKBClipIsUTF8SafeAndUsesASCIIEllipsis(t *testing.T) {
	// Multi-byte runes must never be split mid-sequence, and ellipsis must stay ASCII.
	src := "αβγδεζηθικλμνξοπ"
	got := kbClip(src, 5)
	if got != "αβγδε..." {
		t.Fatalf("kbClip(%q, 5) = %q, want %q", src, got, "αβγδε...")
	}
	if strings.Contains(got, "…") {
		t.Fatalf("kbClip must not emit U+2026 ellipsis: %q", got)
	}
}

func TestRunKBFinalizeIncrementalSkipsUnchangedFiles(t *testing.T) {
	root := t.TempDir()
	svc := NewService(Options{WorkspacesRoot: root, Getenv: func(string) string { return "" }, DisableAIProviders: true, DisableWebSearch: true})
	defer svc.Close()
	ws, err := workspace.Resolve(root, "inc")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(ws.KBDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(ws.StateDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws.KBDir, "profile.md"), []byte("## Identity\nFull Name: Jordan Inc\nEmail: j@example.test\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws.KBDir, "learned-facts.md"), []byte("- auto fact\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	compiled := domain.CompiledKB{Identity: domain.Identity{FullName: "Jordan Inc", Email: "j@example.test"}}
	stub := &kbFinalizeStubRouter{responses: []string{
		`{}`,
		`{}`,
		`{}`,
	}}
	st := loadKBFinalizeState(ws.StateDir)
	if _, err := svc.runKBFinalizeIncremental(context.Background(), ws, compiled, stub, &st, true); err != nil {
		t.Fatalf("first incremental run: %v", err)
	}
	// Pass 1 reviews profile.md (skipping generated learned-facts.md), Pass 2 reviews compiled JSON.
	if len(stub.requests) != 2 {
		t.Fatalf("first run calls = %d, want 2", len(stub.requests))
	}
	if strings.Contains(stub.requests[0].Prompt, "learned-facts.md") {
		t.Fatalf("generated file learned-facts.md should be skipped in raw file review")
	}

	// Second run with unchanged files must skip Pass 1 completely (only 1 call if invoked directly).
	st2 := loadKBFinalizeState(ws.StateDir)
	if _, err := svc.runKBFinalizeIncremental(context.Background(), ws, compiled, stub, &st2, true); err != nil {
		t.Fatalf("second incremental run: %v", err)
	}
	if len(stub.requests) != 3 {
		t.Fatalf("second run calls = %d, want 3 (only compiled pass, 0 raw-file batches)", len(stub.requests))
	}
}
