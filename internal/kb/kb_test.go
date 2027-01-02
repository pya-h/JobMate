package kb_test

import (
	"archive/zip"
	"bytes"
	"compress/zlib"
	"context"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/pya-h/JobMate/internal/compute"
	"github.com/pya-h/JobMate/internal/domain"
	"github.com/pya-h/JobMate/internal/kb"
	"github.com/pya-h/JobMate/internal/ports"
	"github.com/pya-h/JobMate/internal/testkit"
)

func TestMain(m *testing.M) {
	testkit.VerifyNoLeaks(m)
}

func TestCompileIncrementalWarmAndHeadingInvalidation(t *testing.T) {
	root := t.TempDir()
	kbDir := filepath.Join(root, "kb")
	stateDir := filepath.Join(root, "state")
	if err := os.MkdirAll(filepath.Join(kbDir, "imports"), 0o700); err != nil {
		t.Fatal(err)
	}

	profile := `## Identity
Full Name: Alex Example
Email: alex@example.test
Residence Country: Exampleland
Timezone: UTC+00:00

## Links
GitHub: https://github.com/example/alex
- https://gitlab.com/alex-dev
- https://blog.example.test

## Skills
- Go | production | 5 | 2026
- PostgreSQL | production | 4 | 2026

## Experience
### Senior Backend Engineer @ Acme (2023-01 - 2026-06)
- Reduced p99 latency by 42% using PostgreSQL partial indexes.
- Situation: Burst traffic saturated DB pool.
- Task: Stabilize API availability.
- Action: Added bounded retry workers with jitter.
- Result: Zero 503 alerts across peak load.

## Proud projects
### StreamQueue
- Repo: https://github.com/example/streamqueue
- Summary: Zero-allocation job queue written in Go.
- Stack: Go, PostgreSQL

## Complex problems
### Pool Starvation Fix
- Project: Acme
- Commit: abc1234
- Symptom: HTTP 503 spikes during outages.
- Root cause: Retries held DB connections open.
- Solution: Moved outbound calls outside transactions.
- Impact: Eliminated exhaustion incidents.

## Never claim
- Kubernetes cluster admin | Only used managed containers

## Writing rules
- Voice: Direct and concrete.

## Preferences
- Remote only

## Answer bank
### Why this role?
I build reliable Go and PostgreSQL backend systems.
`
	if err := os.WriteFile(filepath.Join(kbDir, "profile.md"), []byte(profile), 0o600); err != nil {
		t.Fatal(err)
	}
	// Raw imports must stay excluded from compilation.
	if err := os.WriteFile(filepath.Join(kbDir, "imports", "raw.md"), []byte("## Never claim\n- SHOULD NOT LOAD\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	res1, err := kb.Compile(ctx, kbDir, stateDir, compute.NewKBChunkParser())
	if err != nil {
		t.Fatalf("first compile: %v", err)
	}
	if res1.WarmLoad {
		t.Fatalf("expected cold compile on first run")
	}
	if res1.Compiled.Identity.FullName != "Alex Example" || len(res1.Compiled.Skills) != 2 {
		t.Fatalf("unexpected identity/skills: %+v", res1.Compiled)
	}
	if len(res1.Compiled.ProudProjects) != 1 || len(res1.Compiled.SolvedProblems) != 1 {
		t.Fatalf("expected proud project and solved problem")
	}
	if len(res1.Compiled.Experiences) != 1 || res1.Compiled.Experiences[0].StartDate != "2023-01" || res1.Compiled.Experiences[0].EndDate != "2026-06" {
		t.Fatalf("unexpected experience date parsing: %+v", res1.Compiled.Experiences)
	}
	if len(res1.Compiled.Experiences[0].Bullets) != 1 {
		t.Fatalf("expected STAR lines excluded from Experience.Bullets, got %+v", res1.Compiled.Experiences[0].Bullets)
	}
	if len(res1.Compiled.Identity.Links.Custom) != 2 || res1.Compiled.Identity.Links.Custom[0] != "https://gitlab.com/alex-dev" || res1.Compiled.Identity.Links.Custom[1] != "https://blog.example.test" {
		t.Fatalf("expected deterministic bare URL custom links, got %+v", res1.Compiled.Identity.Links.Custom)
	}
	if len(res1.AnswerBank) != 1 || len(res1.Preferences) != 1 || len(res1.Compiled.STARStories) != 1 {
		t.Fatalf("expected answer bank, preference, and STAR story: ab=%d pref=%d star=%d", len(res1.AnswerBank), len(res1.Preferences), len(res1.Compiled.STARStories))
	}
	if len(res1.Compiled.NeverClaims) != 1 {
		t.Fatalf("kb/imports/ leaked into compilation: %+v", res1.Compiled.NeverClaims)
	}
	if res1.Compiled.VoiceProfile.AvgSentenceLen <= 0 {
		t.Fatalf("expected non-zero voice profile metrics")
	}

	// Warm run: 0 changed files, 0 reparsed chunks, AnswerBank & Preferences preserved.
	res2, err := kb.Compile(ctx, kbDir, stateDir, compute.NewKBChunkParser())
	if err != nil {
		t.Fatalf("warm compile: %v", err)
	}
	if !res2.WarmLoad || res2.FilesRehashed != 0 || res2.ChunksReparsed != 0 {
		t.Fatalf("expected warm hit with 0 reparsed chunks, got %+v", res2)
	}
	if len(res2.AnswerBank) != 1 || len(res2.Preferences) != 1 {
		t.Fatalf("expected warm load to preserve AnswerBank & Preferences, got ab=%d pref=%d", len(res2.AnswerBank), len(res2.Preferences))
	}

	// Modify one heading only -> most chunks reused.
	updated := strings.Replace(profile, "Remote only", "Remote worldwide async", 1)
	if err := os.WriteFile(filepath.Join(kbDir, "profile.md"), []byte(updated), 0o600); err != nil {
		t.Fatal(err)
	}
	res3, err := kb.Compile(ctx, kbDir, stateDir, compute.NewKBChunkParser())
	if err != nil {
		t.Fatalf("incremental compile: %v", err)
	}
	if res3.WarmLoad || res3.ChunksReparsed != 1 || res3.ChunksReused == 0 {
		t.Fatalf("expected exactly 1 reparsed chunk and reused rest: %+v", res3)
	}
}

func TestImportCSVAndJSONResume(t *testing.T) {
	root := t.TempDir()
	importsDir := filepath.Join(root, "kb", "imports")
	kbDir := filepath.Join(root, "kb")
	if err := os.MkdirAll(importsDir, 0o700); err != nil {
		t.Fatal(err)
	}
	csvData := "Company Name,Title,Description,Started On,Finished On\nAcme,Engineer,Built APIs,2022,2025\n"
	if err := os.WriteFile(filepath.Join(importsDir, "Positions.csv"), []byte(csvData), 0o600); err != nil {
		t.Fatal(err)
	}
	jr := `{"basics":{"name":"Sam Synthetic","email":"sam@example.test"},"skills":[{"name":"Rust"}]}`
	if err := os.WriteFile(filepath.Join(importsDir, "resume.json"), []byte(jr), 0o600); err != nil {
		t.Fatal(err)
	}

	res, err := kb.ImportFromDir(importsDir, kbDir)
	if err != nil {
		t.Fatalf("ImportFromDir: %v", err)
	}
	if len(res.Converted) != 2 {
		t.Fatalf("expected 2 converted files, got %+v", res)
	}
}

func TestStagingAndHardenedZipUpload(t *testing.T) {
	root := t.TempDir()
	staging := filepath.Join(root, "staging")
	kbDir := filepath.Join(root, "kb")

	rel, err := kb.StageFile(staging, "notes.md", strings.NewReader("## Preferences\n- Async\n"), kb.DefaultUploadLimits())
	if err != nil || rel != "notes.md" {
		t.Fatalf("StageFile: rel=%q err=%v", rel, err)
	}
	txtRel, err := kb.StageFile(staging, "resume.txt", strings.NewReader("## Identity\nFull Name: Alex Example\n"), kb.DefaultUploadLimits())
	if err != nil || txtRel != "resume.txt" {
		t.Fatalf("StageFile .txt: rel=%q err=%v", txtRel, err)
	}
	// Unsupported extensions are silently skipped instead of failing.
	skipped, err := kb.StageFile(staging, "evil.sh", strings.NewReader("echo hi"), kb.DefaultUploadLimits())
	if err != nil || skipped != "" {
		t.Fatalf("expected silent skip for .sh, got rel=%q err=%v", skipped, err)
	}
	if _, err := os.Stat(filepath.Join(staging, "evil.sh")); !os.IsNotExist(err) {
		t.Fatalf("skipped file must not be written to staging: %v", err)
	}
	moved, err := kb.CommitStaged(staging, kbDir)
	if err != nil || len(moved) != 2 {
		t.Fatalf("CommitStaged: moved=%v err=%v", moved, err)
	}
	if _, err := os.Stat(filepath.Join(kbDir, "resume.txt")); err != nil {
		t.Fatalf("committed .txt missing: %v", err)
	}
	// A disallowed file that predates the allowlist is ignored, not committed.
	if err := os.WriteFile(filepath.Join(staging, "legacy.docx"), []byte("PK\x03\x04"), 0o600); err != nil {
		t.Fatal(err)
	}
	moved, err = kb.CommitStaged(staging, kbDir)
	if err != nil || len(moved) != 0 {
		t.Fatalf("CommitStaged with legacy.docx: moved=%v err=%v", moved, err)
	}

	validZip := buildZip(t, []zipSpec{
		{name: "extra.md", body: "## Skills\n- Go | production\n", mode: 0o600},
		{name: "Positions.csv", body: "Company Name,Title\nBeta,Dev\n", mode: 0o600},
		{name: "bio.txt", body: "## Identity\nFull Name: Alex Example\n", mode: 0o600},
		{name: "slide-deck.pptx", body: "PK\x03\x04unsupported", mode: 0o600},
	})
	written, err := kb.ExtractZipBytes(validZip, kbDir, kb.DefaultUploadLimits())
	if err != nil || len(written) != 3 {
		t.Fatalf("ExtractZipBytes valid: written=%v err=%v", written, err)
	}

	// Zip-slip rejected.
	slipZip := buildZip(t, []zipSpec{{name: "../escape.md", body: "bad", mode: 0o600}})
	if _, err := kb.ExtractZipBytes(slipZip, kbDir, kb.DefaultUploadLimits()); !domain.IsKind(err, domain.ErrKindValidationFailed) {
		t.Fatalf("expected zip-slip rejection, got %v", err)
	}

	// Symlink rejected.
	symZip := buildZip(t, []zipSpec{{name: "link.md", body: "/etc/passwd", mode: fs.ModeSymlink | 0o777}})
	if _, err := kb.ExtractZipBytes(symZip, kbDir, kb.DefaultUploadLimits()); !domain.IsKind(err, domain.ErrKindValidationFailed) {
		t.Fatalf("expected symlink rejection, got %v", err)
	}

	// Oversized entry rejected.
	tinyLimits := kb.UploadLimits{MaxFiles: 10, MaxFileBytes: 10, MaxTotalBytes: 100}
	bigZip := buildZip(t, []zipSpec{{name: "big.md", body: strings.Repeat("x", 50), mode: 0o600}})
	if _, err := kb.ExtractZipBytes(bigZip, kbDir, tinyLimits); !domain.IsKind(err, domain.ErrKindValidationFailed) {
		t.Fatalf("expected oversize rejection, got %v", err)
	}

	// Invalid UTF-8 rejected.
	badUTF8 := buildZip(t, []zipSpec{{name: "bad.md", body: string([]byte{0xff, 0xfe}), mode: 0o600}})
	if _, err := kb.ExtractZipBytes(badUTF8, kbDir, kb.DefaultUploadLimits()); !domain.IsKind(err, domain.ErrKindValidationFailed) {
		t.Fatalf("expected invalid UTF-8 rejection, got %v", err)
	}

	// Append-only learned facts.
	if err := kb.AppendLearnedFact(kbDir, "Prefers async teams", false, testkit.FixedUTC); err != nil {
		t.Fatalf("AppendLearnedFact: %v", err)
	}
	if err := kb.AppendLearnedFact(kbDir, "Notice period 2 weeks", true, testkit.FixedUTC.Add(time.Hour)); err != nil {
		t.Fatalf("AppendLearnedFact 2: %v", err)
	}
	raw, _ := os.ReadFile(filepath.Join(kbDir, "learned-facts.md"))
	if !strings.Contains(string(raw), "[UNCONFIRMED] Prefers async teams") || !strings.Contains(string(raw), "Notice period 2 weeks") {
		t.Fatalf("unexpected learned-facts.md: %s", string(raw))
	}
}

type zipSpec struct {
	name string
	body string
	mode fs.FileMode
}

func buildZip(t *testing.T, specs []zipSpec) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, s := range specs {
		hdr := &zip.FileHeader{Name: s.name, Method: zip.Deflate}
		hdr.SetMode(s.mode)
		w, err := zw.CreateHeader(hdr)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(s.body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func FuzzParseKBFiles(f *testing.F) {
	f.Add("profile.md", []byte("## Identity\nFull Name: Test\n"))
	f.Add("resume.html", []byte("<html><body><h2>Skills</h2><ul><li>Go</li></ul></body></html>"))
	parser := compute.NewKBChunkParser()
	f.Fuzz(func(t *testing.T, name string, data []byte) {
		if len(data) > 64*1024 {
			return
		}
		_, _ = parser.ParseKBFiles(context.Background(), []ports.RawKBFile{{RelPath: name, Content: data}})
	})
}

func FuzzExtractZipBytes(f *testing.F) {
	f.Add([]byte("not a zip"))
	f.Add([]byte{0x50, 0x4b, 0x05, 0x06})
	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) > 64*1024 {
			return
		}
		dir := t.TempDir()
		_, _ = kb.ExtractZipBytes(data, dir, kb.UploadLimits{MaxFiles: 8, MaxFileBytes: 4096, MaxTotalBytes: 16384})
	})
}

func TestSplitCSVRespectsDelimitersAndVoiceStripsComments(t *testing.T) {
	root := t.TempDir()
	kbDir := filepath.Join(root, "kb")
	stateDir := filepath.Join(root, "state")
	if err := os.MkdirAll(kbDir, 0o700); err != nil {
		t.Fatal(err)
	}

	proud := `## Proud projects
### Stride
- Repo: https://github.com/example/stride
- Summary: Fast PHP backend framework built with modular routing and clean dependency injection.
- Architecture: Requirements, Quickstart, CLI, What is implemented (1.0, PHP engine)
- Stack: PHP
`
	learned := `# Learned Facts
<!-- Strictly append-only. Unattended entries are tagged [UNCONFIRMED]. -->
`
	if err := os.WriteFile(filepath.Join(kbDir, "proud-projects.md"), []byte(proud), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(kbDir, "learned-facts.md"), []byte(learned), 0o600); err != nil {
		t.Fatal(err)
	}

	res, err := kb.Compile(context.Background(), kbDir, stateDir, compute.NewKBChunkParser())
	if err != nil {
		t.Fatalf("compile: %v", err)
	}
	if len(res.Compiled.ProudProjects) != 1 {
		t.Fatalf("expected 1 proud project, got %d", len(res.Compiled.ProudProjects))
	}
	arch := res.Compiled.ProudProjects[0].ArchitectureHighlights
	wantArch := []string{"Requirements", "Quickstart", "CLI", "What is implemented (1.0, PHP engine)"}
	if len(arch) != len(wantArch) {
		t.Fatalf("architecture highlights = %#v, want %#v", arch, wantArch)
	}
	for i := range wantArch {
		if arch[i] != wantArch[i] {
			t.Fatalf("arch[%d] = %q, want %q", i, arch[i], wantArch[i])
		}
	}
	for _, opener := range res.Compiled.VoiceProfile.CommonOpeners {
		if opener == "--" || strings.Contains(opener, "unattended") || strings.Contains(opener, "strictly") {
			t.Fatalf("HTML comment leaked into voice_profile.common_openers: %#v", res.Compiled.VoiceProfile.CommonOpeners)
		}
	}
}

func TestIdentityParsesSemicolonFactsAndLinks(t *testing.T) {
	root := t.TempDir()
	kbDir := filepath.Join(root, "kb")
	stateDir := filepath.Join(root, "state")
	if err := os.MkdirAll(kbDir, 0o700); err != nil {
		t.Fatal(err)
	}
	profile := `## Identity
Full Name: Sam Synthetic
Email: sam@example.test
Residence Country: Exampleland
Citizenship: Exampleland, Otherland
Timezone: UTC+00:00
Work Authorization: Allowed to work in current residency; Needs visa sponsorship elsewhere, including remote contracts.
Relocation: Open to remote
Notice Period: 2 weeks
Languages: English (Fluent)

## Links
GitHub: https://github.com/example-sam
LinkedIn: https://www.linkedin.com/in/example-sam
`
	if err := os.WriteFile(filepath.Join(kbDir, "profile.md"), []byte(profile), 0o600); err != nil {
		t.Fatal(err)
	}
	res, err := kb.Compile(context.Background(), kbDir, stateDir, compute.NewKBChunkParser())
	if err != nil {
		t.Fatalf("compile: %v", err)
	}
	id := res.Compiled.Identity
	if len(id.CitizenshipCountries) != 2 || id.CitizenshipCountries[0] != "Exampleland" || id.CitizenshipCountries[1] != "Otherland" {
		t.Fatalf("citizenship parse = %#v", id.CitizenshipCountries)
	}
	if len(id.WorkAuthorizationFacts) != 2 ||
		id.WorkAuthorizationFacts[0] != "Allowed to work in current residency" ||
		id.WorkAuthorizationFacts[1] != "Needs visa sponsorship elsewhere, including remote contracts." {
		t.Fatalf("work authorization parse = %#v", id.WorkAuthorizationFacts)
	}
	if id.Links.GitHub != "https://github.com/example-sam" {
		t.Fatalf("github link = %q", id.Links.GitHub)
	}
}

func TestSolvedProblemSourceRefsRoundTripAndMergeGroupedCommits(t *testing.T) {
	kbDir := t.TempDir()
	firstURL := "https://github.com/example/worker/commit/aaaaaaa"
	secondURL := "https://github.com/example/worker/commit/bbbbbbb"
	first := domain.SolvedProblem{
		Title:      "Worker starvation",
		CommitSHA:  "aaaaaaa",
		CommitURL:  firstURL,
		Status:     domain.ItemAutoMined,
		Provenance: domain.Provenance{File: kb.ComplexProblemsFile},
	}
	if _, _, err := kb.UpsertSolvedProblemFile(kbDir, first); err != nil {
		t.Fatalf("upsert first problem: %v", err)
	}
	second := domain.SolvedProblem{
		Title:      "Lost worker wakeup",
		CommitSHA:  "bbbbbbb",
		CommitURL:  secondURL,
		Status:     domain.ItemAutoMined,
		Provenance: domain.Provenance{File: kb.ComplexProblemsFile},
	}
	if _, _, err := kb.UpsertSolvedProblemFile(kbDir, second); err != nil {
		t.Fatalf("upsert second problem: %v", err)
	}
	grouped := domain.SolvedProblem{
		Title:                "Resolved worker starvation and lost wakeups",
		CommitSHA:            "aaaaaaa",
		CommitURL:            firstURL,
		Symptom:              "Workers could stall while work remained queued.",
		SolutionAndTradeoffs: "Synchronized queue notifications with worker state transitions.",
		Status:               domain.ItemAutoMined,
		Provenance: domain.Provenance{
			File:       kb.ComplexProblemsFile,
			SourceRefs: []string{firstURL, secondURL},
		},
	}
	if _, changed, err := kb.UpsertSolvedProblemFile(kbDir, grouped); err != nil || !changed {
		t.Fatalf("upsert grouped problem: changed=%t err=%v", changed, err)
	}

	items, err := kb.ReadSolvedProblemsFile(kbDir)
	if err != nil {
		t.Fatalf("read grouped problems: %v", err)
	}
	if len(items) != 1 || len(items[0].Provenance.SourceRefs) != 2 || items[0].CommitSHA != "aaaaaaa" {
		t.Fatalf("grouped source refs did not round trip or remove duplicate entries: %+v", items)
	}
}

func TestSolvedProblemUpsertKeepsSameTitleAcrossRepositories(t *testing.T) {
	kbDir := t.TempDir()
	first := domain.SolvedProblem{
		Title:      "Prevent queue starvation",
		ProjectRef: "example/worker-a",
		CommitSHA:  "aaaaaaa",
		CommitURL:  "https://github.com/example/worker-a/commit/aaaaaaa",
		Status:     domain.ItemAutoMined,
	}
	second := domain.SolvedProblem{
		Title:      "Prevent queue starvation",
		ProjectRef: "example/worker-b",
		CommitSHA:  "bbbbbbb",
		CommitURL:  "https://github.com/example/worker-b/commit/bbbbbbb",
		Status:     domain.ItemAutoMined,
	}
	if _, _, err := kb.UpsertSolvedProblemFile(kbDir, first); err != nil {
		t.Fatalf("upsert first problem: %v", err)
	}
	if _, _, err := kb.UpsertSolvedProblemFile(kbDir, second); err != nil {
		t.Fatalf("upsert second problem: %v", err)
	}
	items, err := kb.ReadSolvedProblemsFile(kbDir)
	if err != nil {
		t.Fatalf("read problems: %v", err)
	}
	if len(items) != 2 || items[0].ProjectRef != first.ProjectRef || items[1].ProjectRef != second.ProjectRef {
		t.Fatalf("same-title problems from separate repositories were merged: %+v", items)
	}
}

func TestFlexibleParsersAndBaseTemplateExclusion(t *testing.T) {
	root := t.TempDir()
	kbDir := filepath.Join(root, "kb")
	stateDir := filepath.Join(root, "state")
	if err := os.MkdirAll(filepath.Join(kbDir, "templates"), 0o700); err != nil {
		t.Fatal(err)
	}

	profile := `## Skills
- Go (production, 5 years, aliases: Golang)
- PostgreSQL | Databases | production | 4

## Education
- North University | BSc | Computer Science | 2018-09 | 2022-06
- MSc Software Systems @ South Tech (2022-09 - 2024-05)

## Never claim
- Kubernetes | Managed clusters only | warn
- Rust kernel dev | No exposure | hard
`
	if err := os.WriteFile(filepath.Join(kbDir, "profile.md"), []byte(profile), 0o600); err != nil {
		t.Fatal(err)
	}
	// Base template HTML must be cataloged in BaseTemplates and excluded from VoiceProfile.
	tpl := "<!DOCTYPE html><html><body><h1>Template Sentinel Phrase Unlikely Elsewhere</h1></body></html>"
	if err := os.WriteFile(filepath.Join(kbDir, "templates", "modern.html"), []byte(tpl), 0o600); err != nil {
		t.Fatal(err)
	}

	res, err := kb.Compile(context.Background(), kbDir, stateDir, compute.NewKBChunkParser())
	if err != nil {
		t.Fatalf("compile: %v", err)
	}
	if len(res.Compiled.Skills) != 2 {
		t.Fatalf("expected 2 skills, got %+v", res.Compiled.Skills)
	}
	if res.Compiled.Skills[0].CanonicalName != "Go" || res.Compiled.Skills[0].Maturity != domain.SkillProduction {
		t.Fatalf("unexpected parenthetical skill parse: %+v", res.Compiled.Skills[0])
	}
	if len(res.Compiled.Skills[0].Aliases) == 0 || res.Compiled.Skills[0].Aliases[0] != "Golang" {
		t.Fatalf("expected alias Golang, got %+v", res.Compiled.Skills[0])
	}
	if res.Compiled.Skills[1].Category != "Databases" || res.Compiled.Skills[1].CanonicalName != "PostgreSQL" {
		t.Fatalf("unexpected categorized pipe skill parse: %+v", res.Compiled.Skills[1])
	}
	if len(res.Compiled.Education) != 2 {
		t.Fatalf("expected 2 education entries, got %+v", res.Compiled.Education)
	}
	if res.Compiled.Education[0].Institution != "North University" || res.Compiled.Education[0].StartDate != "2018-09" || res.Compiled.Education[0].EndDate != "2022-06" {
		t.Fatalf("unexpected pipe education parse: %+v", res.Compiled.Education[0])
	}
	if res.Compiled.Education[1].StartDate != "2022-09" || res.Compiled.Education[1].EndDate != "2024-05" {
		t.Fatalf("unexpected paren education date parse: %+v", res.Compiled.Education[1])
	}
	if len(res.Compiled.NeverClaims) != 2 {
		t.Fatalf("expected 2 never claims, got %+v", res.Compiled.NeverClaims)
	}
	if res.Compiled.NeverClaims[0].Severity != "warn" || strings.Contains(res.Compiled.NeverClaims[0].Reason, "warn") {
		t.Fatalf("expected warn severity stripped from reason, got %+v", res.Compiled.NeverClaims[0])
	}
	if res.Compiled.NeverClaims[1].Severity != "hard" || strings.Contains(res.Compiled.NeverClaims[1].Reason, "hard") {
		t.Fatalf("expected hard severity stripped from reason, got %+v", res.Compiled.NeverClaims[1])
	}
	if len(res.Compiled.BaseTemplates) != 1 || !strings.Contains(res.Compiled.BaseTemplates[0].HTMLPath, "modern.html") {
		t.Fatalf("expected BaseTemplates to catalog modern.html, got %+v", res.Compiled.BaseTemplates)
	}
	for _, opener := range res.Compiled.VoiceProfile.CommonOpeners {
		if strings.Contains(opener, "template sentinel") {
			t.Fatalf("template HTML leaked into voice profile: %+v", res.Compiled.VoiceProfile.CommonOpeners)
		}
	}
}

func TestSyncProfileIdentityUpdatesCompiledValues(t *testing.T) {
	root := t.TempDir()
	kbDir := filepath.Join(root, "kb")
	stateDir := filepath.Join(root, "state")
	if err := os.MkdirAll(kbDir, 0o700); err != nil {
		t.Fatal(err)
	}
	starter := `## Identity
Full Name: Your Name
Email: you@example.com
Residence Country: Exampleland
Citizenship:
Timezone: UTC+00:00
Work Authorization:
Relocation: Open to remote
Notice Period: 2 weeks
Languages: English (Fluent)

## Links
GitHub:
LinkedIn:
Portfolio:
Website:

## Notes
User prose that must survive the sync.
`
	profilePath := filepath.Join(kbDir, kb.ProfileFile)
	if err := os.WriteFile(profilePath, []byte(starter), 0o600); err != nil {
		t.Fatal(err)
	}
	// A .txt document contributes parsed skills and must be scanned.
	if err := os.WriteFile(filepath.Join(kbDir, "resume.txt"), []byte("## Skills\n- Go | production | 5 | 2026\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	res, err := kb.Compile(context.Background(), kbDir, stateDir, compute.NewKBChunkParser())
	if err != nil {
		t.Fatalf("compile with .txt: %v", err)
	}
	if res.FilesScanned != 2 {
		t.Fatalf("expected .txt to be scanned, got FilesScanned=%d", res.FilesScanned)
	}
	if len(res.Compiled.Skills) != 1 || res.Compiled.Skills[0].CanonicalName != "Go" {
		t.Fatalf("expected .txt skills to parse, got %+v", res.Compiled.Skills)
	}

	compiled := res.Compiled.Identity
	compiled.FullName = "Alex Example"
	compiled.Email = "alex@example.test"
	compiled.Links.GitHub = "https://github.com/example/alex"

	changed, err := kb.SyncProfileIdentity(kbDir, compiled)
	if err != nil || !changed {
		t.Fatalf("SyncProfileIdentity: changed=%t err=%v", changed, err)
	}
	data, err := os.ReadFile(profilePath)
	if err != nil {
		t.Fatal(err)
	}
	got := string(data)
	if !strings.Contains(got, "Full Name: Alex Example") || !strings.Contains(got, "Email: alex@example.test") {
		t.Fatalf("identity fields not synced:\n%s", got)
	}
	if !strings.Contains(got, "GitHub: https://github.com/example/alex") {
		t.Fatalf("links not synced:\n%s", got)
	}
	// Empty compiled values must not clobber user text.
	if !strings.Contains(got, "Residence Country: Exampleland") || !strings.Contains(got, "Relocation: Open to remote") {
		t.Fatalf("user text clobbered by empty compiled values:\n%s", got)
	}
	// Unrelated sections survive untouched.
	if !strings.Contains(got, "User prose that must survive the sync.") {
		t.Fatalf("non-identity section damaged:\n%s", got)
	}
	// Re-syncing the same identity is a no-op.
	changed, err = kb.SyncProfileIdentity(kbDir, compiled)
	if err != nil || changed {
		t.Fatalf("second sync should be no-op: changed=%t err=%v", changed, err)
	}

	// Missing canonical keys are appended when a compiled value exists.
	// compiled still carries the values parsed from the starter profile
	// (residence, timezone, relocation, notice period, languages) plus the
	// overrides above, so they must be re-appended to the stripped profile.
	if err := os.WriteFile(profilePath, []byte("## Identity\nFull Name: Alex Example\n\n## Links\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	compiled.Phone = "+1 555 0100"
	changed, err = kb.SyncProfileIdentity(kbDir, compiled)
	if err != nil || !changed {
		t.Fatalf("append sync: changed=%t err=%v", changed, err)
	}
	data, _ = os.ReadFile(profilePath)
	got = string(data)
	if !strings.Contains(got, "Residence Country: Exampleland") || !strings.Contains(got, "Email: alex@example.test") {
		t.Fatalf("missing identity keys not appended:\n%s", got)
	}
	if !strings.Contains(got, "GitHub: https://github.com/example/alex") {
		t.Fatalf("missing link key not appended:\n%s", got)
	}
	// Keys without a compiled value are never appended.
	if strings.Contains(got, "LinkedIn:") {
		t.Fatalf("empty-value key must not be appended:\n%s", got)
	}
}

func TestIsStarterIdentityValue(t *testing.T) {
	if !kb.IsStarterIdentityValue("full name", "Your Name") {
		t.Error("starter full name placeholder not detected")
	}
	if !kb.IsStarterIdentityValue("Email", "you@example.com") {
		t.Error("key matching must be case-insensitive")
	}
	if !kb.IsStarterIdentityValue("timezone", "  UTC+00:00 ") {
		t.Error("values must be trimmed before comparison")
	}
	if kb.IsStarterIdentityValue("full name", "Paya") {
		t.Error("real user values must not match placeholders")
	}
	if kb.IsStarterIdentityValue("github", "https://github.com/x") {
		t.Error("unknown keys must never match")
	}
	if kb.IsStarterIdentityValue("full name", "") {
		t.Error("empty values must not match")
	}
}

func makeSyntheticPDFForKB(lines []string) []byte {
	var buf bytes.Buffer
	buf.WriteString("%PDF-1.4\n")
	offsets := make([]int, 7)
	writeObj := func(id int, body string) {
		offsets[id] = buf.Len()
		fmt.Fprintf(&buf, "%d 0 obj\n%s\nendobj\n", id, body)
	}
	var stream strings.Builder
	for i, line := range lines {
		var hexBuf strings.Builder
		for _, r := range line {
			fmt.Fprintf(&hexBuf, "%04X", uint16(r))
		}
		fmt.Fprintf(&stream, "BT /F1 11 Tf 40 %d Td <%s> Tj ET\n", 760-i*16, hexBuf.String())
	}
	cmap := "/CIDInit /ProcSet findresource begin\n12 dict begin\nbegincmap\n1 begincodespacerange\n<0000> <FFFF>\nendcodespacerange\n1 beginbfrange\n<0020> <007E> <0020>\nendbfrange\nendcmap\n"
	var zbuf bytes.Buffer
	zw := zlib.NewWriter(&zbuf)
	_, _ = zw.Write([]byte(cmap))
	_ = zw.Close()

	writeObj(1, "<< /Type /Catalog /Pages 2 0 R >>")
	writeObj(2, "<< /Type /Pages /Kids [3 0 R] /Count 1 >>")
	writeObj(3, "<< /Type /Page /Parent 2 0 R /MediaBox [0 0 595 842] /Resources << /Font << /F1 4 0 R >> >> /Contents 5 0 R >>")
	offsets[4] = buf.Len()
	fmt.Fprintf(&buf, "4 0 obj\n<< /Type /Font /Subtype /Type0 /BaseFont /Helvetica /Encoding /Identity-H /ToUnicode 6 0 R >>\nendobj\n")
	s := stream.String()
	writeObj(5, fmt.Sprintf("<< /Length %d >>\nstream\n%s\nendstream", len(s), s))
	offsets[6] = buf.Len()
	fmt.Fprintf(&buf, "6 0 obj\n<< /Filter /FlateDecode /Length %d >>\nstream\n", zbuf.Len())
	buf.Write(zbuf.Bytes())
	buf.WriteString("\nendstream\nendobj\n")

	xref := buf.Len()
	fmt.Fprintf(&buf, "xref\n0 %d\n0000000000 65535 f \n", len(offsets))
	for i := 1; i < len(offsets); i++ {
		fmt.Fprintf(&buf, "%010d 00000 n \n", offsets[i])
	}
	fmt.Fprintf(&buf, "trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", len(offsets), xref)
	return buf.Bytes()
}

func TestPDFStageZipCompileAndWarmCache(t *testing.T) {
	root := t.TempDir()
	stagingDir := filepath.Join(root, "staging")
	kbDir := filepath.Join(root, "kb")
	stateDir := filepath.Join(root, "state")

	pdfBytes := makeSyntheticPDFForKB([]string{
		"## Identity",
		"Full Name: Morgan PDF",
		"Email: morgan@example.test",
		"## Skills",
		"- Go | Languages | production | 4",
	})

	// Reject non-PDF payload disguised with .pdf extension.
	if _, err := kb.StageFile(stagingDir, "fake.pdf", bytes.NewReader([]byte("not a pdf")), kb.DefaultUploadLimits()); err == nil {
		t.Fatal("expected fake PDF to be rejected")
	}

	// Stage valid PDF and commit into kb/.
	rel, err := kb.StageFile(stagingDir, "resume.pdf", bytes.NewReader(pdfBytes), kb.DefaultUploadLimits())
	if err != nil || rel != "resume.pdf" {
		t.Fatalf("StageFile pdf: rel=%q err=%v", rel, err)
	}
	moved, err := kb.CommitStaged(stagingDir, kbDir)
	if err != nil || len(moved) != 1 || moved[0] != "resume.pdf" {
		t.Fatalf("CommitStaged pdf: moved=%v err=%v", moved, err)
	}

	// Cold compile extracts PDF text and populates CompiledKB.
	res1, err := kb.Compile(context.Background(), kbDir, stateDir, compute.NewKBChunkParser())
	if err != nil {
		t.Fatalf("Compile cold pdf: %v", err)
	}
	if res1.WarmLoad || res1.Compiled.Identity.FullName != "Morgan PDF" || len(res1.Compiled.Skills) != 1 {
		t.Fatalf("unexpected PDF compile result: warm=%t id=%+v skills=%+v", res1.WarmLoad, res1.Compiled.Identity, res1.Compiled.Skills)
	}

	// Second compile hits warm cache via raw PDF BLAKE3 hash.
	res2, err := kb.Compile(context.Background(), kbDir, stateDir, compute.NewKBChunkParser())
	if err != nil {
		t.Fatalf("Compile warm pdf: %v", err)
	}
	if !res2.WarmLoad || res2.ChunksReparsed != 0 {
		t.Fatalf("expected warm cache hit on unchanged PDF, got warm=%t reparsed=%d", res2.WarmLoad, res2.ChunksReparsed)
	}

	// Zip upload accepts valid PDF and rejects fake PDF.
	var zbuf bytes.Buffer
	zw := zip.NewWriter(&zbuf)
	fw, err := zw.Create("docs/cv.pdf")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fw.Write(pdfBytes); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	kbZipDir := filepath.Join(root, "kb-zip")
	written, err := kb.ExtractZipBytes(zbuf.Bytes(), kbZipDir, kb.DefaultUploadLimits())
	if err != nil || len(written) != 1 || written[0] != "docs/cv.pdf" {
		t.Fatalf("ExtractZipBytes pdf: written=%v err=%v", written, err)
	}

	var badZip bytes.Buffer
	bzw := zip.NewWriter(&badZip)
	bfw, _ := bzw.Create("evil.pdf")
	_, _ = bfw.Write([]byte("plain text pretending to be pdf"))
	_ = bzw.Close()
	if _, err := kb.ExtractZipBytes(badZip.Bytes(), filepath.Join(root, "kb-bad"), kb.DefaultUploadLimits()); err == nil {
		t.Fatal("expected zip with fake PDF to be rejected")
	}
}

func TestSyncProfileIdentityRoundTripsCommasAndSemicolons(t *testing.T) {
	root := t.TempDir()
	kbDir := filepath.Join(root, "kb")
	stateDir := filepath.Join(root, "state")
	if err := os.MkdirAll(kbDir, 0o700); err != nil {
		t.Fatal(err)
	}
	orig := "## Identity\nFull Name: Jordan Roundtrip\nWork Authorization: Remote B2B contractor, no US visa; EU remote OK\n\n## Links\n"
	if err := os.WriteFile(filepath.Join(kbDir, "profile.md"), []byte(orig), 0o600); err != nil {
		t.Fatal(err)
	}
	res1, err := kb.Compile(context.Background(), kbDir, stateDir, compute.NewKBChunkParser())
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"Remote B2B contractor, no US visa", "EU remote OK"}
	if !reflect.DeepEqual(res1.Compiled.Identity.WorkAuthorizationFacts, want) {
		t.Fatalf("initial WorkAuthorizationFacts = %#v, want %#v", res1.Compiled.Identity.WorkAuthorizationFacts, want)
	}
	res1.Compiled.Identity.Email = "jordan@example.test"
	if _, err := kb.SyncProfileIdentity(kbDir, res1.Compiled.Identity); err != nil {
		t.Fatal(err)
	}
	res2, err := kb.Compile(context.Background(), kbDir, stateDir, compute.NewKBChunkParser())
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(res2.Compiled.Identity.WorkAuthorizationFacts, want) {
		t.Fatalf("round-tripped WorkAuthorizationFacts = %#v, want %#v", res2.Compiled.Identity.WorkAuthorizationFacts, want)
	}
}

func TestFlexibleIdentityHeadingsBoldKVAndMultiGitHub(t *testing.T) {
	root := t.TempDir()
	kbDir := filepath.Join(root, "kb")
	stateDir := filepath.Join(root, "state")
	if err := os.MkdirAll(kbDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(kbDir, "IDENTITY.md"), []byte(`## Candidate profile
- **Full Name:** Ada Lovelace
- **Email:** ada@example.org
- **Mobile:** +44 20 7946 0958
- **Based in:** London, UK
- **Nationality:** British
- **Languages:** English (Native), French

## Online profiles
- [GitHub ada](https://github.com/ada) · [GitHub ada-lab](https://github.com/ada-lab)
- LinkedIn: https://linkedin.com/in/adalovelace
`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(kbDir, kb.ProfileFile), []byte(`## Identity
Full Name: Your Name
Email: you@example.com
Timezone: UTC+00:00
Relocation: Open to remote
Notice Period: 2 weeks
Languages: English (Native)

## Links
GitHub: 
LinkedIn: 
`), 0o600); err != nil {
		t.Fatal(err)
	}

	res, err := kb.Compile(context.Background(), kbDir, stateDir, compute.NewKBChunkParser())
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}
	id := res.Compiled.Identity
	if id.FullName != "Ada Lovelace" {
		t.Fatalf("FullName = %q, want Ada Lovelace", id.FullName)
	}
	if id.Email != "ada@example.org" {
		t.Fatalf("Email = %q, want ada@example.org", id.Email)
	}
	if id.Phone != "+44 20 7946 0958" {
		t.Fatalf("Phone = %q, want +44 20 7946 0958", id.Phone)
	}
	if id.ResidenceCountry != "London, UK" {
		t.Fatalf("ResidenceCountry = %q, want London, UK", id.ResidenceCountry)
	}
	if len(id.Links.GitHubs) != 2 {
		t.Fatalf("GitHubs = %v, want 2 accounts", id.Links.GitHubs)
	}
	if id.Links.LinkedIn != "https://linkedin.com/in/adalovelace" {
		t.Fatalf("LinkedIn = %q", id.Links.LinkedIn)
	}
	if _, err := kb.SyncProfileIdentity(kbDir, id); err != nil {
		t.Fatalf("SyncProfileIdentity: %v", err)
	}
	raw, err := os.ReadFile(filepath.Join(kbDir, kb.ProfileFile))
	if err != nil {
		t.Fatal(err)
	}
	text := string(raw)
	if !strings.Contains(text, "https://github.com/ada, https://github.com/ada-lab") {
		t.Fatalf("expected both GitHub accounts in synced profile.md, got:\n%s", text)
	}
	if !strings.Contains(text, "Ada Lovelace") {
		t.Fatalf("expected Ada Lovelace in synced profile.md, got:\n%s", text)
	}
}

func TestUpsertAutoMinedMergesAdditively(t *testing.T) {
	kbDir := t.TempDir()
	p1 := domain.ProudProject{
		Title:                  "StreamEngine",
		RepoURL:                "https://github.com/alice/stream",
		Summary:                "Low-latency stream ingestion service written in Go with bounded worker pools.",
		Stack:                  []string{"Go", "PostgreSQL"},
		ArchitectureHighlights: []string{"Lock-free ring buffer"},
		ImpactMetrics:          []string{"Cut p99 latency by 40%"},
		Status:                 domain.ItemAutoMined,
	}
	if _, _, err := kb.UpsertProudProjectFile(kbDir, p1); err != nil {
		t.Fatalf("first upsert project: %v", err)
	}
	p2 := domain.ProudProject{
		Title:                  "StreamEngine",
		RepoURL:                "https://github.com/alice/stream",
		Summary:                "Stream service.",
		Stack:                  []string{"go", "Kafka"},
		ArchitectureHighlights: []string{"Backpressure controller"},
		ImpactMetrics:          []string{"Sustained 50k msg/s"},
		Status:                 domain.ItemAutoMined,
	}
	savedProj, changed, err := kb.UpsertProudProjectFile(kbDir, p2)
	if err != nil || !changed {
		t.Fatalf("second upsert project: changed=%t err=%v", changed, err)
	}
	if len(savedProj.Stack) != 3 || len(savedProj.ArchitectureHighlights) != 2 || len(savedProj.ImpactMetrics) != 2 {
		t.Fatalf("expected additive merged slices, got %+v", savedProj)
	}
	if !strings.Contains(savedProj.Summary, "bounded worker pools") {
		t.Fatalf("expected richer prior summary preserved, got %q", savedProj.Summary)
	}

	s1 := domain.SolvedProblem{
		Title:                "Lost Wakeup",
		ProjectRef:           "alice/stream",
		CommitSHA:            "deadbeef1234",
		Symptom:              "Workers hung with queued tasks.",
		RootCause:            "Signal fired outside mutex.",
		SolutionAndTradeoffs: "Moved Broadcast inside critical section.",
		Tags:                 []string{"concurrency"},
		Status:               domain.ItemAutoMined,
	}
	if _, _, err := kb.UpsertSolvedProblemFile(kbDir, s1); err != nil {
		t.Fatalf("first upsert problem: %v", err)
	}
	s2 := domain.SolvedProblem{
		Title:      "Lost Wakeup",
		ProjectRef: "alice/stream",
		CommitSHA:  "deadbeef1234",
		Impact:     "Zero hangs across 30-day soak test.",
		Tags:       []string{"mutex", "CONCURRENCY"},
		Status:     domain.ItemAutoMined,
	}
	savedProb, changed, err := kb.UpsertSolvedProblemFile(kbDir, s2)
	if err != nil || !changed {
		t.Fatalf("second upsert problem: changed=%t err=%v", changed, err)
	}
	if savedProb.Symptom == "" || savedProb.RootCause == "" || savedProb.SolutionAndTradeoffs == "" || savedProb.Impact == "" {
		t.Fatalf("expected prior fields preserved and new impact added, got %+v", savedProb)
	}
	if len(savedProb.Tags) != 2 {
		t.Fatalf("expected deduplicated merged tags [concurrency mutex], got %v", savedProb.Tags)
	}
}

func TestReviewedProjectReplacesDraftAndRejectedIsRemoved(t *testing.T) {
	kbDir := t.TempDir()
	draft := domain.ProudProject{
		Title:                  "Worker",
		RepoURL:                "https://github.com/alice/worker",
		Summary:                "A long README paragraph that was copied verbatim before any review happened at all.",
		Stack:                  []string{"Go"},
		ArchitectureHighlights: []string{"Installation", "Usage"},
		Status:                 domain.ItemAutoMined,
	}
	if _, _, err := kb.UpsertProudProjectFile(kbDir, draft); err != nil {
		t.Fatalf("upsert draft: %v", err)
	}
	reviewed := domain.ProudProject{
		Title:                  "Worker",
		RepoURL:                "https://github.com/alice/worker",
		Summary:                "Queue-backed Go worker service.",
		Stack:                  []string{"PostgreSQL"},
		ArchitectureHighlights: []string{"Sharded job queues"},
		Status:                 domain.ItemAutoMined,
	}
	saved, changed, err := kb.UpsertReviewedProudProjectFile(kbDir, reviewed)
	if err != nil || !changed {
		t.Fatalf("upsert reviewed: changed=%t err=%v", changed, err)
	}
	if saved.Summary != reviewed.Summary || len(saved.ArchitectureHighlights) != 1 || saved.ArchitectureHighlights[0] != "Sharded job queues" {
		t.Fatalf("expected reviewed text to replace the draft, got %+v", saved)
	}
	if len(saved.Stack) != 2 {
		t.Fatalf("expected stack to stay additive, got %v", saved.Stack)
	}

	confirmed := domain.ProudProject{Title: "Keeper", Summary: "User-written.", Status: domain.ItemConfirmed}
	if _, _, err := kb.UpsertProudProjectFile(kbDir, confirmed); err != nil {
		t.Fatalf("upsert confirmed: %v", err)
	}
	if removed, err := kb.RemoveAutoMinedProjectFile(kbDir, domain.ProudProject{Title: "Keeper"}); err != nil || len(removed) != 0 {
		t.Fatalf("confirmed project must not be removed: removed=%v err=%v", removed, err)
	}
	if removed, err := kb.RemoveAutoMinedProjectFile(kbDir, domain.ProudProject{RepoURL: "https://github.com/alice/worker/"}); err != nil || len(removed) != 1 {
		t.Fatalf("expected auto-mined project removal: removed=%v err=%v", removed, err)
	}
	items, err := kb.ReadProudProjectsFile(kbDir)
	if err != nil || len(items) != 1 || items[0].Title != "Keeper" {
		t.Fatalf("expected only the confirmed project to remain, got %+v err=%v", items, err)
	}
}

func TestArchivedPortfolioStatusSurvivesCompileAndMarkdownLinkLabels(t *testing.T) {
	kbDir := t.TempDir()
	stateDir := t.TempDir()
	profile := "# Profile\n\n## Identity\n- Full Name: Your Name\n- Email: alice@example.test\n\n## Links\n- Portfolio: [Alice Site](https://alice.dev)\n"
	if err := os.WriteFile(filepath.Join(kbDir, kb.ProfileFile), []byte(profile), 0o600); err != nil {
		t.Fatalf("write profile: %v", err)
	}
	if _, _, err := kb.UpsertProudProjectFile(kbDir, domain.ProudProject{
		Title: "ArchivedTool", RepoURL: "https://github.com/org1/cli", Summary: "Old", Status: domain.ItemArchived,
	}); err != nil {
		t.Fatalf("upsert archived project: %v", err)
	}
	if _, _, err := kb.UpsertProudProjectFile(kbDir, domain.ProudProject{
		Title: "ArchivedTool", RepoURL: "https://github.com/org2/cli", Summary: "Different repo same title", Status: domain.ItemAutoMined,
	}); err != nil {
		t.Fatalf("upsert distinct repo project: %v", err)
	}
	if _, _, err := kb.UpsertSolvedProblemFile(kbDir, domain.SolvedProblem{
		Title: "OldBug", Symptom: "Slow", RootCause: "N+1", SolutionAndTradeoffs: "Batch", Status: domain.ItemArchived,
	}); err != nil {
		t.Fatalf("upsert archived problem: %v", err)
	}

	res, err := kb.Compile(context.Background(), kbDir, stateDir, nil)
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}
	if res.Compiled.Identity.Links.Portfolio != "https://alice.dev" {
		t.Fatalf("expected Portfolio link parsed from labeled markdown link, got %+v", res.Compiled.Identity.Links)
	}
	if len(res.Compiled.ProudProjects) != 2 {
		t.Fatalf("expected 2 distinct repos with same title, got %+v", res.Compiled.ProudProjects)
	}
	archivedFound := false
	for _, p := range res.Compiled.ProudProjects {
		if p.RepoURL == "https://github.com/org1/cli" && p.Status == domain.ItemArchived {
			archivedFound = true
		}
	}
	if !archivedFound {
		t.Fatalf("expected archived project status preserved across compile, got %+v", res.Compiled.ProudProjects)
	}
	if len(res.Compiled.SolvedProblems) != 1 || res.Compiled.SolvedProblems[0].Status != domain.ItemArchived {
		t.Fatalf("expected archived problem status preserved, got %+v", res.Compiled.SolvedProblems)
	}
	lint := kb.Lint(res.Compiled)
	foundPlaceholderErr := false
	for _, e := range lint.Errors {
		if strings.Contains(e, "starter placeholder") {
			foundPlaceholderErr = true
		}
	}
	if !foundPlaceholderErr {
		t.Fatalf("expected Lint to flag starter 'Your Name' placeholder, got errors=%v", lint.Errors)
	}
}
