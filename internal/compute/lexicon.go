package compute

import (
	"context"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/pya-h/JobMate/internal/ports"
)

const (
	LexiconSkills       = "skills"
	LexiconDisqualifier = "disqualifiers"
	LexiconRemoteEOR    = "remote_eor"
	LexiconGeoAssess    = "geo_assessment"
	LexiconAll          = "all"
)

// negativeContexts suppresses false-positive hits on short ambiguous tokens
// like "Go", "C", "R", "AI", "UI", "TS", or "JS".
var negativeContexts = map[string][]string{
	"go": {
		"go to market", "go-to-market", "go live", "go-live", "go ahead",
		"go beyond", "go above", "go through", "go from", "go deep",
		"go well", "go further", "to go ", "will go ", "we go ", "they go ",
		"let's go", "lets go", "go-to ", "go to ", "as we go", "where we go",
		"can go", "would go", "should go", "must go", "may go", "let go",
		"go into", "go fast", "go far", "go on ", "go out", "go back",
		"go up", "go down",
	},
	"c": {
		"c-level", "c level", "c-suite", "c suite", "option c", "appendix c",
		"section c", "series c", "c&b", "(c)",
	},
	"r": {
		"r&d", "r & d", "h&r", "p&r", "a/r", "r.i.p", "(r)",
	},
	"ts": {
		"ts/sci",
	},
}

// LexiconBundle holds four compiled single-pass Aho-Corasick automatons.
type LexiconBundle struct {
	Skills        *Automaton
	Disqualifiers *Automaton
	RemoteEOR     *Automaton
	GeoAssessment *Automaton
	All           *Automaton
}

// DefaultLexiconBundle compiles the built-in skill, disqualifier, remote/EOR,
// and geopolitical/assessment automatons once for reuse across batches.
func DefaultLexiconBundle(extraSkills ...string) *LexiconBundle {
	return DefaultLexiconBundleWithExtras(extraSkills, nil, nil)
}

// DefaultLexiconBundleWithExtras compiles the built-in automatons merged with
// data-pack skills, EOR providers, and disqualifier terms.
func DefaultLexiconBundleWithExtras(extraSkills, extraEOR, extraDisqualifiers []string) *LexiconBundle {
	skillPats := defaultSkillPatterns()
	for _, s := range extraSkills {
		canon := strings.TrimSpace(s)
		if canon == "" {
			continue
		}
		skillPats = append(skillPats, Pattern{
			ID:           canon,
			Phrase:       canon,
			Kind:         "skill",
			Weight:       1.0,
			WordBoundary: true,
		})
	}
	disqPats := defaultDisqualifierPatterns()
	for _, d := range extraDisqualifiers {
		phrase := strings.TrimSpace(d)
		if phrase == "" {
			continue
		}
		disqPats = append(disqPats, Pattern{
			ID:           "pack:" + strings.ToLower(strings.ReplaceAll(phrase, " ", "_")),
			Phrase:       phrase,
			Kind:         "disqualifier",
			Weight:       1.0,
			WordBoundary: !strings.Contains(phrase, " "),
		})
	}
	remPats := defaultRemoteEORPatterns()
	for _, e := range extraEOR {
		phrase := strings.TrimSpace(e)
		if phrase == "" {
			continue
		}
		remPats = append(remPats, Pattern{
			ID:           "eor:" + strings.ToLower(strings.ReplaceAll(phrase, " ", "_")),
			Phrase:       phrase,
			Kind:         "eor",
			Weight:       1.0,
			WordBoundary: !strings.Contains(phrase, " "),
		})
	}
	geoPats := defaultGeoAssessmentPatterns()

	all := make([]Pattern, 0, len(skillPats)+len(disqPats)+len(remPats)+len(geoPats))
	all = append(all, skillPats...)
	all = append(all, disqPats...)
	all = append(all, remPats...)
	all = append(all, geoPats...)

	return &LexiconBundle{
		Skills:        NewAutomaton(skillPats),
		Disqualifiers: NewAutomaton(disqPats),
		RemoteEOR:     NewAutomaton(remPats),
		GeoAssessment: NewAutomaton(geoPats),
		All:           NewAutomaton(all),
	}
}

// MatchBatch implements ports.LexiconMatcher with short-token boundary and
// negative-context guards.
func (b *LexiconBundle) MatchBatch(ctx context.Context, inputs []ports.TextSlice, lexiconID string) ([]ports.MatchSet, error) {
	var auto *Automaton
	switch strings.ToLower(strings.TrimSpace(lexiconID)) {
	case LexiconSkills:
		auto = b.Skills
	case LexiconDisqualifier:
		auto = b.Disqualifiers
	case LexiconRemoteEOR:
		auto = b.RemoteEOR
	case LexiconGeoAssess:
		auto = b.GeoAssessment
	default:
		auto = b.All
	}
	out := make([]ports.MatchSet, 0, len(inputs))
	for _, in := range inputs {
		if err := ctx.Err(); err != nil {
			return nil, fmt.Errorf("lexicon match context: %w", err)
		}
		raw := auto.FindAll(string(in.Body))
		filtered := filterLexiconMatches(string(in.Body), raw)
		out = append(out, ports.MatchSet{ID: in.ID, Matches: filtered})
	}
	return out, nil
}

// ExtractSkills returns unique canonical skill IDs found in text.
func (b *LexiconBundle) ExtractSkills(text string) []string {
	if b == nil || b.Skills == nil || text == "" {
		return nil
	}
	raw := b.Skills.FindAll(text)
	filtered := filterLexiconMatches(text, raw)
	seen := make(map[string]struct{}, len(filtered))
	out := make([]string, 0, len(filtered))
	for _, m := range filtered {
		if _, ok := seen[m.Term]; ok {
			continue
		}
		seen[m.Term] = struct{}{}
		out = append(out, m.Term)
	}
	return out
}

// MatchSignals runs a single automaton safely with context guards.
func (b *LexiconBundle) MatchSignals(text, lexiconID string) []ports.LexiconMatch {
	var auto *Automaton
	switch lexiconID {
	case LexiconDisqualifier:
		auto = b.Disqualifiers
	case LexiconRemoteEOR:
		auto = b.RemoteEOR
	case LexiconGeoAssess:
		auto = b.GeoAssessment
	case LexiconSkills:
		auto = b.Skills
	default:
		auto = b.All
	}
	if auto == nil || text == "" {
		return nil
	}
	return filterLexiconMatches(text, auto.FindAll(text))
}

func filterLexiconMatches(text string, raw []Match) []ports.LexiconMatch {
	if len(raw) == 0 {
		return nil
	}
	out := make([]ports.LexiconMatch, 0, len(raw))
	for _, m := range raw {
		if m.Kind == "skill" && isNegativeContext(text, m) {
			continue
		}
		out = append(out, ports.LexiconMatch{
			Term:   m.PatternID,
			Start:  m.Start,
			End:    m.End,
			Kind:   m.Kind,
			Weight: m.Weight,
		})
	}
	return out
}

func isNegativeContext(text string, m Match) bool {
	phrase := strings.ToLower(m.Phrase)
	start, end := m.Start, m.End
	if start < 0 || end > len(text) || start > end {
		return false
	}

	// Reject "C" when it is actually the prefix of "C++" / "C#" or "(c)" copyright.
	if phrase == "c" {
		if end < len(text) && (text[end] == '+' || text[end] == '#') {
			return true
		}
		if start > 0 && end < len(text) && text[start-1] == '(' && text[end] == ')' {
			return true
		}
	}
	// Reject "(R)" trademark symbol or "r&d" style abbreviations.
	if phrase == "r" {
		if start > 0 && end < len(text) && text[start-1] == '(' && text[end] == ')' {
			return true
		}
	}

	// Slice on valid UTF-8 rune boundaries of the original text before lowercasing
	// so multi-byte case-folding runes (e.g., Kelvin sign) never cause byte drift.
	winStart := start - 16
	if winStart < 0 {
		winStart = 0
	}
	for winStart > 0 && !utf8.RuneStart(text[winStart]) {
		winStart--
	}
	winEnd := end + 16
	if winEnd > len(text) {
		winEnd = len(text)
	}
	for winEnd < len(text) && !utf8.RuneStart(text[winEnd]) {
		winEnd++
	}
	if winStart > winEnd {
		winStart = winEnd
	}
	window := strings.ToLower(text[winStart:winEnd])

	if ctxs, ok := negativeContexts[phrase]; ok {
		for _, bad := range ctxs {
			if strings.Contains(window, bad) {
				return true
			}
		}
	}

	// Suppress lowercase prose verb "go" when surrounded purely by lowercase words
	// with no list/code punctuation adjacent.
	if phrase == "go" && text[start:end] == "go" {
		hasListPunct := false
		for _, ch := range []byte{',', '/', '(', ')', ':', ';', '"', '\''} {
			if start > 0 && text[start-1] == ch {
				hasListPunct = true
			}
			if end < len(text) && text[end] == ch {
				hasListPunct = true
			}
		}
		if !hasListPunct {
			var prevRune, nextRune rune
			if start > 0 {
				prevIdx := start - 1
				for prevIdx > 0 && text[prevIdx] == ' ' {
					prevIdx--
				}
				prevRune, _ = utf8.DecodeLastRuneInString(text[:prevIdx+1])
			}
			if end < len(text) {
				nextIdx := end
				for nextIdx < len(text) && text[nextIdx] == ' ' {
					nextIdx++
				}
				if nextIdx < len(text) {
					nextRune, _ = utf8.DecodeRuneInString(text[nextIdx:])
				}
			}
			if unicode.IsLower(prevRune) && unicode.IsLower(nextRune) {
				return true
			}
		}
	}
	return false
}

func defaultSkillPatterns() []Pattern {
	entries := []struct {
		canon   string
		aliases []string
	}{
		{"Go", []string{"go", "golang"}},
		{"Rust", []string{"rust", "rustlang"}},
		{"Async Rust", []string{"async rust"}},
		{"Tokio", []string{"tokio"}},
		{"Axum", []string{"axum"}},
		{"Tonic", []string{"tonic"}},
		{"Actix", []string{"actix", "actix-web"}},
		{"Python", []string{"python", "python3"}},
		{"FastAPI", []string{"fastapi"}},
		{"Django", []string{"django"}},
		{"Flask", []string{"flask"}},
		{"TypeScript", []string{"typescript", "ts"}},
		{"JavaScript", []string{"javascript", "js", "ecmascript"}},
		{"Node.js", []string{"node.js", "nodejs"}},
		{"React", []string{"react", "reactjs", "react.js"}},
		{"Next.js", []string{"next.js", "nextjs"}},
		{"Vue", []string{"vue", "vue.js", "vuejs"}},
		{"Svelte", []string{"svelte", "sveltekit"}},
		{"Java", []string{"java"}},
		{"Kotlin", []string{"kotlin"}},
		{"Scala", []string{"scala"}},
		{"C", []string{"c"}},
		{"C++", []string{"c++", "cpp", "c++11", "c++14", "c++17", "c++20", "c++23"}},
		{"C#", []string{"c#", "csharp", ".net", "dotnet"}},
		{"R", []string{"r"}},
		{"Ruby", []string{"ruby", "rails", "ruby on rails"}},
		{"PHP", []string{"php", "laravel"}},
		{"Elixir", []string{"elixir", "phoenix"}},
		{"Swift", []string{"swift"}},
		{"PostgreSQL", []string{"postgresql", "postgres", "psql", "pgx"}},
		{"MySQL", []string{"mysql", "mariadb"}},
		{"SQLite", []string{"sqlite"}},
		{"SQL", []string{"sql"}},
		{"Redis", []string{"redis", "valkey"}},
		{"MongoDB", []string{"mongodb", "mongo"}},
		{"Elasticsearch", []string{"elasticsearch", "opensearch"}},
		{"ClickHouse", []string{"clickhouse"}},
		{"Kafka", []string{"kafka", "apache kafka", "redpanda"}},
		{"RabbitMQ", []string{"rabbitmq"}},
		{"NATS", []string{"nats"}},
		{"gRPC", []string{"grpc", "protobuf", "protocol buffers"}},
		{"GraphQL", []string{"graphql"}},
		{"REST", []string{"rest api", "restful", "openapi", "swagger"}},
		{"Docker", []string{"docker", "containers", "containerization"}},
		{"Kubernetes", []string{"kubernetes", "k8s", "helm", "eks", "gke", "aks"}},
		{"Terraform", []string{"terraform", "opentofu", "iac"}},
		{"Ansible", []string{"ansible"}},
		{"AWS", []string{"aws", "amazon web services", "ec2", "s3", "lambda"}},
		{"GCP", []string{"gcp", "google cloud"}},
		{"Azure", []string{"azure"}},
		{"Linux", []string{"linux", "unix"}},
		{"CI/CD", []string{"ci/cd", "github actions", "gitlab ci", "jenkins"}},
		{"Prometheus", []string{"prometheus"}},
		{"Grafana", []string{"grafana"}},
		{"OpenTelemetry", []string{"opentelemetry", "otel"}},
		{"Git", []string{"git", "github", "gitlab"}},
		{"Distributed Systems", []string{"distributed systems", "microservices", "event-driven"}},
		{"AI", []string{"ai", "artificial intelligence", "llm", "llms"}},
		{"Machine Learning", []string{"machine learning", "ml", "pytorch", "tensorflow"}},
		{"UI", []string{"ui", "ui/ux", "design system"}},
		{"WebAssembly", []string{"webassembly", "wasm"}},
	}
	var pats []Pattern
	for _, e := range entries {
		for _, a := range e.aliases {
			pats = append(pats, Pattern{
				ID:           e.canon,
				Phrase:       a,
				Kind:         "skill",
				Weight:       1.0,
				WordBoundary: true,
			})
		}
	}
	return pats
}

func defaultDisqualifierPatterns() []Pattern {
	phrases := []struct {
		id     string
		phrase string
	}{
		{"us_citizens_only", "us citizens only"},
		{"us_citizens_only", "u.s. citizens only"},
		{"us_citizens_only", "us citizen only"},
		{"us_citizens_only", "must be a us citizen"},
		{"eu_citizens_only", "eu citizens only"},
		{"clearance_required", "active secret clearance"},
		{"clearance_required", "top secret clearance"},
		{"clearance_required", "ts/sci"},
		{"clearance_required", "security clearance required"},
		{"must_reside_us", "must reside in the us"},
		{"must_reside_us", "must reside in the united states"},
		{"must_reside_us", "must be located in the us"},
		{"no_contractors", "no contractors"},
		{"no_contractors", "no b2b"},
		{"no_contractors", "no c2c"},
		{"no_contractors", "w2 only"},
		{"onsite_required", "onsite 5 days"},
		{"onsite_required", "5 days a week in office"},
		{"onsite_required", "100% onsite"},
		{"restricted_jurisdiction", "no restricted jurisdictions"},
		{"restricted_jurisdiction", "cannot hire in sanctioned countries"},
		{"restricted_jurisdiction", "not eligible in embargoed countries"},
	}
	pats := make([]Pattern, 0, len(phrases))
	for _, p := range phrases {
		pats = append(pats, Pattern{ID: p.id, Phrase: p.phrase, Kind: "disqualifier", Weight: 1.0, WordBoundary: true})
	}
	return pats
}

func defaultRemoteEORPatterns() []Pattern {
	phrases := []struct {
		id     string
		phrase string
	}{
		{"worldwide", "work from anywhere"},
		{"worldwide", "hire anywhere"},
		{"worldwide", "worldwide remote"},
		{"worldwide", "global remote"},
		{"worldwide", "no location restriction"},
		{"eor", "deel"},
		{"eor", "remote.com"},
		{"eor", "multiplier"},
		{"eor", "oyster"},
		{"eor", "eor"},
		{"eor", "employer of record"},
		{"contractor", "b2b contract"},
		{"contractor", "independent contractor"},
		{"contractor", "contractor welcome"},
		{"async", "async-first"},
		{"async", "asynchronous culture"},
	}
	pats := make([]Pattern, 0, len(phrases))
	for _, p := range phrases {
		pats = append(pats, Pattern{ID: p.id, Phrase: p.phrase, Kind: "remote_eor", Weight: 1.0, WordBoundary: true})
	}
	return pats
}

func defaultGeoAssessmentPatterns() []Pattern {
	phrases := []struct {
		id     string
		phrase string
	}{
		{"ofac", "ofac"},
		{"embargo", "embargo"},
		{"sanctions", "sanctions"},
		{"restricted_countries", "restricted countries"},
		{"export_control", "export control"},
		{"itar", "itar"},
		{"assessment_hackerrank", "hackerrank"},
		{"assessment_codility", "codility"},
		{"assessment_codesignal", "codesignal"},
		{"assessment_takehome", "take-home"},
		{"assessment_takehome", "take home assignment"},
		{"assessment_pair", "pair programming"},
		{"assessment_sysdesign", "system design"},
	}
	pats := make([]Pattern, 0, len(phrases))
	for _, p := range phrases {
		pats = append(pats, Pattern{ID: p.id, Phrase: p.phrase, Kind: "geo_assessment", Weight: 1.0, WordBoundary: true})
	}
	return pats
}

var _ ports.LexiconMatcher = (*LexiconBundle)(nil)
