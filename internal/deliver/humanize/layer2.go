package humanize

import (
	"math"
	"regexp"
	"strings"
	"sync"

	"github.com/pya-h/JobMate/internal/compute"
)

const (
	minBurstinessSentences = 4
	minBurstinessStdDev    = 4.0
)

var defaultBannedPatterns = []string{
	"delve",
	"leverage",
	"leveraging",
	"leveraged",
	"robust",
	"seamless",
	"seamlessly",
	"passionate",
	"thrive",
	"foster",
	"landscape",
	"pivotal",
	"furthermore",
	"moreover",
	"utilize",
	"utilizing",
	"spearheaded",
	"tapestry",
	"synergy",
	"meticulous",
	"hardworking",
	"i'm excited to",
	"i am excited to",
	"i am writing to apply",
	"in today's fast-paced",
	"i believe i would be a great fit",
	"perfect fit",
	"game-changer",
	"cutting-edge",
	"transformative",
	"testament to",
}

var (
	aiFramePatterns = []struct {
		id  string
		msg string
		re  *regexp.Regexp
	}{
		{"frame_not_x_but_y", "avoid staged 'not X, it is Y' AI framing", regexp.MustCompile(`(?i)\bit(?:'s| is) not (?:just )?[^.,;]{2,40},\s*it(?:'s| is) `)},
		{"frame_not_only", "avoid 'not only X, but also Y' AI framing", regexp.MustCompile(`(?i)\bnot only\b[^.]{2,50}\bbut also\b`)},
		{"frame_staged_reveal", "avoid rhetorical staged reveal question", regexp.MustCompile(`(?i)(?:^|[.!?]\s+)(?:the result|the outcome|the takeaway|the catch)\?`)},
		{"frame_rule_of_three", "avoid repetitive three-adjective puffery", regexp.MustCompile(`(?i)\b(?:fast|scalable|reliable|modern|innovative|dynamic|clean|efficient|robust|seamless),\s+(?:fast|scalable|reliable|modern|innovative|dynamic|clean|efficient|robust|seamless),\s+and\s+(?:fast|scalable|reliable|modern|innovative|dynamic|clean|efficient|robust|seamless)\b`)},
	}
	sentenceSplitRE = regexp.MustCompile(`[.!?]+(?:\s+|$)|\n+`)
	gerundOpenerRE  = regexp.MustCompile(`^[-*•]?\s*([A-Za-z]+ing)\b`)
	concreteCueRE   = regexp.MustCompile(`(?i)\b(?:sql|postgres|postgresql|redis|kafka|grpc|http|api|go|rust|python|docker|ci/cd|cache|queue|index|pool|lock|mutex|timeout|retry|latency|memory|cpu|thread|goroutine)\b|\d+\s*(?:%|ms|s|x|gb|mb|kb|req/s|rps)?`)
)

var (
	defaultAutomatonOnce sync.Once
	defaultAutomaton     *compute.Automaton
)

func getDefaultAutomaton() *compute.Automaton {
	defaultAutomatonOnce.Do(func() {
		patterns := make([]compute.Pattern, 0, len(defaultBannedPatterns))
		seen := make(map[string]struct{}, len(defaultBannedPatterns))
		for _, p := range defaultBannedPatterns {
			key := strings.ToLower(strings.TrimSpace(p))
			if key == "" {
				continue
			}
			if _, dup := seen[key]; dup {
				continue
			}
			seen[key] = struct{}{}
			patterns = append(patterns, compute.Pattern{
				ID:           "ai_cliche:" + key,
				Phrase:       p,
				Kind:         "cliche",
				Weight:       1.0,
				WordBoundary: true,
			})
		}
		defaultAutomaton = compute.NewAutomaton(patterns)
	})
	return defaultAutomaton
}

func buildAutomaton(opts Options) *compute.Automaton {
	hasActiveLearned := false
	for _, t := range opts.LearnedTells {
		if t.Active {
			hasActiveLearned = true
			break
		}
	}
	if len(opts.BannedPhrases) == 0 && len(opts.VoiceProfile.AvoidedWords) == 0 && !hasActiveLearned {
		return getDefaultAutomaton()
	}
	patterns := make([]compute.Pattern, 0, len(defaultBannedPatterns)+len(opts.BannedPhrases)+len(opts.VoiceProfile.AvoidedWords)+len(opts.LearnedTells))
	seen := make(map[string]struct{})
	add := func(idPrefix, phrase, kind string) {
		p := strings.TrimSpace(phrase)
		if p == "" {
			return
		}
		key := strings.ToLower(p)
		if _, dup := seen[key]; dup {
			return
		}
		seen[key] = struct{}{}
		patterns = append(patterns, compute.Pattern{
			ID:           idPrefix + ":" + key,
			Phrase:       p,
			Kind:         kind,
			Weight:       1.0,
			WordBoundary: true,
		})
	}
	for _, p := range defaultBannedPatterns {
		add("ai_cliche", p, "cliche")
	}
	for _, p := range opts.BannedPhrases {
		add("user_banned", p, "cliche")
	}
	for _, p := range opts.VoiceProfile.AvoidedWords {
		add("voice_avoid", p, "cliche")
	}
	for _, t := range opts.LearnedTells {
		if t.Active {
			add("learned_tell", t.Pattern, "learned")
		}
	}
	return compute.NewAutomaton(patterns)
}

// AnalyzeLayer2 runs Aho-Corasick cliché/learned-tell detection alongside
// multi-word AI framing, burstiness, parallel-gerund, and concreteness checks.
func AnalyzeLayer2(text string, opts Options) ([]Finding, float64) {
	if strings.TrimSpace(text) == "" {
		return nil, 0
	}
	var findings []Finding

	auto := buildAutomaton(opts)
	for _, m := range auto.FindAll(text) {
		findings = append(findings, Finding{
			Layer:   2,
			RuleID:  m.PatternID,
			Snippet: text[m.Start:m.End],
			Message: "banned AI cliché or learned tell",
			Sev:     SeverityError,
		})
	}

	for _, fr := range aiFramePatterns {
		for _, loc := range fr.re.FindAllString(text, -1) {
			if loc == "" {
				continue
			}
			findings = append(findings, Finding{
				Layer:   2,
				RuleID:  fr.id,
				Snippet: strings.TrimSpace(loc),
				Message: fr.msg,
				Sev:     SeverityError,
			})
		}
	}

	// Parallel gerund monotony (>= 3 consecutive lines starting with -ing verbs).
	consecGerund := 0
	for _, line := range strings.Split(text, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		if gerundOpenerRE.MatchString(trimmed) {
			consecGerund++
			if consecGerund == 3 {
				findings = append(findings, Finding{
					Layer:   2,
					RuleID:  "parallel_gerund_monotony",
					Snippet: trimmed,
					Message: "three or more consecutive lines start with -ing gerunds",
					Sev:     SeverityWarn,
				})
			}
		} else {
			consecGerund = 0
		}
	}

	// Sentence-length burstiness check.
	sentences := splitSentences(text)
	burst := sentenceBurstiness(sentences)
	if opts.EnforceBurstiness && len(sentences) >= minBurstinessSentences && burst < minBurstinessStdDev {
		findings = append(findings, Finding{
			Layer:   2,
			RuleID:  "low_burstiness",
			Snippet: "",
			Message: "sentence lengths are overly uniform",
			Sev:     SeverityWarn,
		})
	}

	// Concrete mechanism ratio on longer prose blocks (>= 3 sentences).
	if len(sentences) >= 3 {
		concrete := 0
		for _, s := range sentences {
			if concreteCueRE.MatchString(s) {
				concrete++
			}
		}
		if concrete == 0 {
			findings = append(findings, Finding{
				Layer:   2,
				RuleID:  "low_concreteness",
				Snippet: "",
				Message: "prose lacks concrete technical mechanisms or numbers",
				Sev:     SeverityWarn,
			})
		}
	}

	return findings, burst
}

func splitSentences(text string) []string {
	parts := sentenceSplitRE.Split(text, -1)
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		words := strings.Fields(p)
		if len(words) >= 3 {
			out = append(out, strings.TrimSpace(p))
		}
	}
	return out
}

func sentenceBurstiness(sentences []string) float64 {
	if len(sentences) < 2 {
		return 0
	}
	lengths := make([]float64, len(sentences))
	sum := 0.0
	for i, s := range sentences {
		l := float64(len(strings.Fields(s)))
		lengths[i] = l
		sum += l
	}
	mean := sum / float64(len(lengths))
	variance := 0.0
	for _, l := range lengths {
		d := l - mean
		variance += d * d
	}
	return math.Sqrt(variance / float64(len(lengths)))
}
