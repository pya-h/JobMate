package compute

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/pya-h/JobMate/internal/domain"
	"github.com/pya-h/JobMate/internal/ports"
)

func TestHTMLCleanerRemovesBoilerplateAndSplitsSections(t *testing.T) {
	raw := `<html><head><title>Ignored Title</title><style>.x{}</style></head><body>
<nav>Skip Nav</nav>
<h1>Senior Go Engineer</h1>
<p>Build reliable APIs.</p>
<h2>Requirements</h2>
<ul><li>Go and PostgreSQL</li><li>Docker</li></ul>
<h2>Nice to have</h2>
<ul><li>Kubernetes</li></ul>
<footer>Copyright</footer>
</body></html>`
	cleaner := NewHTMLCleaner()
	out, err := cleaner.CleanBatch(context.Background(), []ports.RawHTML{{ID: "1", Body: []byte(raw)}})
	if err != nil {
		t.Fatalf("CleanBatch: %v", err)
	}
	if len(out) != 1 {
		t.Fatalf("expected 1 doc, got %d", len(out))
	}
	if out[0].Title != "Senior Go Engineer" {
		t.Fatalf("expected h1 title, got %q", out[0].Title)
	}
	if len(out[0].Sections["must_have"]) == 0 || len(out[0].Sections["nice_to_have"]) == 0 {
		t.Fatalf("expected must_have and nice_to_have sections, got %#v", out[0].Sections)
	}
}

func TestLexiconShortTokenGuards(t *testing.T) {
	lex := DefaultLexiconBundle()

	noisy := "We plan to go to market fast, go live in Q3, collaborate with C-level executives and R&D teams, and obtain TS/SCI context."
	skills := lex.ExtractSkills(noisy)
	for _, s := range skills {
		if s == "Go" || s == "C" || s == "R" || s == "TypeScript" {
			t.Fatalf("unexpected false-positive short token %q in %q (all=%v)", s, noisy, skills)
		}
	}

	real := "Requirements: 5+ years with Go, Golang, PostgreSQL, psql, Kubernetes (k8s), gRPC, and Rust."
	got := lex.ExtractSkills(real)
	want := map[string]bool{"Go": false, "PostgreSQL": false, "Kubernetes": false, "gRPC": false, "Rust": false}
	for _, s := range got {
		if _, ok := want[s]; ok {
			want[s] = true
		}
	}
	for k, seen := range want {
		if !seen {
			t.Fatalf("expected skill %q extracted from %q, got %v", k, real, got)
		}
	}
}

func TestSkillDAGPropagationAndGaps(t *testing.T) {
	dag := NewSkillDAG()
	user := map[string]float64{
		"tokio":      MaturityWeight(domain.SkillProduction),
		"postgresql": MaturityWeight(domain.SkillProduction),
		"docker":     MaturityWeight(domain.SkillProject),
	}
	cov := dag.ScoreCoverage(user, []string{"Rust", "MySQL", "Kubernetes", "GraphQL"}, nil)
	if cov.Matched["Rust"] != 1.0 {
		t.Fatalf("expected Tokio->Async Rust->Rust=1.0, got %v", cov.Matched["Rust"])
	}
	if cov.Matched["MySQL"] < 0.69 {
		t.Fatalf("expected PostgreSQL->MySQL=0.7, got %v", cov.Matched["MySQL"])
	}
	if cov.Matched["Kubernetes"] < 0.3 {
		t.Fatalf("expected Docker->Kubernetes propagation, got %v", cov.Matched["Kubernetes"])
	}
	if len(cov.GapFlags) != 1 || cov.GapFlags[0] != "GraphQL" {
		t.Fatalf("expected GraphQL gap flag, got %v", cov.GapFlags)
	}
}

func TestLanguageDetector(t *testing.T) {
	det := NewLanguageDetector()
	en := det.Detect("We are looking for a senior backend engineer to build distributed services in Go and PostgreSQL.")
	if en.Language != "en" {
		t.Fatalf("expected en, got %+v", en)
	}
	de := det.Detect("Wir suchen einen erfahrenen Softwareentwickler fuer die Entwicklung verteilter Systeme in Go und PostgreSQL.")
	if de.Language != "de" {
		t.Fatalf("expected de, got %+v", de)
	}
}

func makeBenchCandidates(n int) []ports.CandidateDoc {
	docs := make([]ports.CandidateDoc, n)
	for i := 0; i < n; i++ {
		docs[i] = ports.CandidateDoc{
			ID:             fmt.Sprintf("job-%d", i),
			Title:          []byte("Senior Go Backend Engineer"),
			MustHave:       []byte("Go PostgreSQL gRPC Kubernetes distributed systems Docker Linux"),
			NiceToHave:     []byte("Rust Terraform Prometheus OpenTelemetry"),
			Body:           []byte("Build scalable backend APIs and event-driven microservices remotely with a global team."),
			Skills:         []string{"Go", "PostgreSQL", "gRPC", "Kubernetes", "Docker"},
			SeniorityFit:   0.95,
			TimezoneFit:    0.85,
			CompFit:        0.8,
			FreshnessHours: float64(i % 120),
			RepostCount:    uint32(i % 3),
		}
	}
	return docs
}

func TestScore250JobsUnder50ms(t *testing.T) {
	ranker := NewRanker(NewSkillDAG())
	docs := makeBenchCandidates(250)
	profile := ports.RankProfile{
		TargetTerms:    []string{"senior", "go", "backend", "engineer", "postgresql", "kubernetes"},
		SkillWeights:   map[string]float64{"go": 1.0, "postgresql": 1.0, "docker": 0.7, "grpc": 1.0},
		FreshnessHalfL: 168,
	}
	start := time.Now()
	cards, err := ranker.ScoreBatch(context.Background(), docs, profile)
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("ScoreBatch: %v", err)
	}
	if len(cards) != 250 {
		t.Fatalf("expected 250 scorecards, got %d", len(cards))
	}
	if elapsed >= 50*time.Millisecond {
		t.Fatalf("scoring 250 jobs took %v (target <50ms)", elapsed)
	}
}

func TestHTMLCleanerPreservesShortYouHaveBullet(t *testing.T) {
	raw := `<div><h2>Requirements</h2><ul><li>You have 5+ years of Go experience</li><li>PostgreSQL</li></ul></div>`
	cleaner := NewHTMLCleaner()
	out, err := cleaner.CleanBatch(context.Background(), []ports.RawHTML{{ID: "1", Body: []byte(raw)}})
	if err != nil {
		t.Fatalf("CleanBatch: %v", err)
	}
	must := string(out[0].Sections["must_have"])
	if !containsSubstr(must, "5+ years of Go experience") {
		t.Fatalf("expected short requirement bullet preserved, got %q", must)
	}
}

func TestLexiconUnicodeAndShortTokenCollisions(t *testing.T) {
	lex := DefaultLexiconBundle()

	// Kelvin sign (\u212a) expands UTF-8 bytes when lowercased and must not panic.
	tricky := "KKKKK we can go fast and deliver C++20, C#, product(R), and trademark (R) safely."
	skills := lex.ExtractSkills(tricky)
	hasCPP := false
	for _, s := range skills {
		if s == "C++" {
			hasCPP = true
		}
		if s == "C" || s == "R" || s == "Go" {
			t.Fatalf("unexpected false-positive short token %q in %q (all=%v)", s, tricky, skills)
		}
	}
	if !hasCPP {
		t.Fatalf("expected C++20 extracted as C++, got %v", skills)
	}
}

func TestSkillDAGMixedCaseDirectSkillNotPropagated(t *testing.T) {
	dag := NewSkillDAG()
	cov := dag.ScoreCoverage(map[string]float64{"PostgreSQL": 1.0}, []string{"PostgreSQL", "SQL"}, nil)
	if len(cov.Propagated) != 1 || cov.Propagated[0] != "SQL" {
		t.Fatalf("expected only SQL propagated (not PostgreSQL), got %v", cov.Propagated)
	}
}

func FuzzHTMLCleanerAndLexicon(f *testing.F) {
	f.Add("<h1>Go Engineer</h1><h2>Requirements</h2><p>Go, C++20, Kelvin</p>")
	f.Add("You have 3 years of Rust and PostgreSQL.")
	cleaner := NewHTMLCleaner()
	lex := DefaultLexiconBundle()
	f.Fuzz(func(t *testing.T, raw string) {
		_, err := cleaner.CleanBatch(context.Background(), []ports.RawHTML{{ID: "f", Body: []byte(raw)}})
		if err != nil {
			t.Fatalf("CleanBatch err: %v", err)
		}
		_ = lex.ExtractSkills(raw)
	})
}

func FuzzRankerTokenize(f *testing.F) {
	f.Add("C++20 / Go / C# / UTC+3:30 K")
	f.Add("")
	f.Fuzz(func(_ *testing.T, raw string) {
		_ = tokenizeBM25(raw)
	})
}

func containsSubstr(s, sub string) bool {
	return len(s) >= len(sub) && (s == sub || indexSubstr(s, sub) >= 0)
}

func indexSubstr(s, sub string) int {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return i
		}
	}
	return -1
}

func BenchmarkScore250Jobs(b *testing.B) {
	ranker := NewRanker(NewSkillDAG())
	docs := makeBenchCandidates(250)
	profile := ports.RankProfile{
		TargetTerms:    []string{"senior", "go", "backend", "engineer", "postgresql", "kubernetes"},
		SkillWeights:   map[string]float64{"go": 1.0, "postgresql": 1.0, "docker": 0.7, "grpc": 1.0},
		FreshnessHalfL: 168,
	}
	ctx := context.Background()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := ranker.ScoreBatch(ctx, docs, profile); err != nil {
			b.Fatal(err)
		}
	}
}
