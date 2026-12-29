package humanize

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"sync"

	"github.com/pya-h/JobMate/internal/compute"
	"github.com/pya-h/JobMate/internal/ports"
)

var (
	humanizeLexOnce   sync.Once
	humanizeLexCached *compute.LexiconBundle
)

func cachedHumanizeLexicon() *compute.LexiconBundle {
	humanizeLexOnce.Do(func() { humanizeLexCached = compute.DefaultLexiconBundle() })
	return humanizeLexCached
}

var (
	diffTokenRE = regexp.MustCompile(`[A-Za-z][A-Za-z'’-]{1,}`)
	stopwords   = map[string]struct{}{
		"the": {}, "and": {}, "for": {}, "that": {}, "this": {}, "with": {}, "from": {},
		"have": {}, "has": {}, "had": {}, "was": {}, "were": {}, "are": {}, "but": {},
		"not": {}, "you": {}, "your": {}, "our": {}, "into": {}, "will": {}, "can": {},
		"also": {}, "been": {}, "more": {}, "very": {}, "about": {}, "which": {},
		"would": {}, "could": {}, "should": {}, "their": {}, "there": {}, "they": {},
		"them": {}, "then": {}, "than": {}, "when": {}, "where": {}, "what": {}, "while": {},
		"after": {}, "before": {}, "under": {}, "over": {}, "through": {}, "between": {},
		"built": {}, "using": {}, "used": {}, "made": {}, "worked": {}, "team": {}, "code": {},
		"system": {}, "systems": {}, "service": {}, "services": {}, "data": {}, "time": {},
		"year": {}, "years": {}, "month": {}, "months": {}, "production": {}, "backend": {},
		"frontend": {}, "engineer": {}, "engineering": {}, "project": {}, "projects": {},
		"connection": {}, "connections": {}, "query": {}, "queries": {}, "request": {}, "requests": {},
	}
	immediateAITellWords = map[string]struct{}{
		"undoubtedly": {}, "effortlessly": {}, "holistic": {},
		"paradigm": {}, "empower": {}, "empowered": {}, "empowering": {},
		"elevate": {}, "elevated": {}, "elevating": {}, "streamline": {},
		"streamlined": {}, "streamlining": {}, "catalyze": {},
		"unleash": {}, "supercharge": {}, "revolutionize": {},
		"groundbreaking": {}, "bespoke": {}, "multifaceted": {}, "nuanced": {},
		"intricate": {}, "unwavering": {}, "harness": {}, "harnessing": {},
		"underscore": {}, "underscores": {}, "cornerstone": {}, "beacon": {},
	}
)

type CandidateTell struct {
	Pattern string
	Kind    string
}

// DiffLearnedTells isolates non-technical phrases removed by the user when
// editing a draft so recurring AI tells promote cleanly into learned_ai_tells.
func DiffLearnedTells(beforeText, afterText string, ignoreTerms ...string) []CandidateTell {
	beforeToks := tokenizeLower(beforeText)
	afterToks := tokenizeLower(afterText)
	if len(beforeToks) == 0 {
		return nil
	}
	ignore := make(map[string]struct{}, len(ignoreTerms))
	for _, t := range ignoreTerms {
		for _, tok := range tokenizeLower(t) {
			ignore[tok] = struct{}{}
		}
	}
	// Protect canonical technical skills so editing out a skill never bans it globally.
	defaultLex := cachedHumanizeLexicon()

	afterSet := make(map[string]struct{}, len(afterToks))
	for _, t := range afterToks {
		afterSet[t] = struct{}{}
	}
	afterBigramSet := make(map[string]struct{})
	for i := 0; i+1 < len(afterToks); i++ {
		afterBigramSet[afterToks[i]+" "+afterToks[i+1]] = struct{}{}
	}

	seen := make(map[string]struct{})
	var out []CandidateTell
	for _, t := range beforeToks {
		if len(t) < 4 {
			continue
		}
		if isTechnicalOrCommonToken(t, ignore, defaultLex) {
			continue
		}
		if _, kept := afterSet[t]; kept {
			continue
		}
		if _, dup := seen[t]; dup {
			continue
		}
		seen[t] = struct{}{}
		out = append(out, CandidateTell{Pattern: t, Kind: "word"})
	}
	for i := 0; i+1 < len(beforeToks); i++ {
		t1, t2 := beforeToks[i], beforeToks[i+1]
		bg := t1 + " " + t2
		if _, kept := afterBigramSet[bg]; kept {
			continue
		}
		if isProtectedBigram(t1, t2, ignore, defaultLex) {
			continue
		}
		if _, dup := seen[bg]; dup {
			continue
		}
		seen[bg] = struct{}{}
		out = append(out, CandidateTell{Pattern: bg, Kind: "phrase"})
	}
	return out
}

func isProtectedBigram(t1, t2 string, ignore map[string]struct{}, lex *compute.LexiconBundle) bool {
	// Never ban a bigram when either word is a technical skill, ignored term, or number.
	if isTechnicalOrIgnoredToken(t1, ignore, lex) || isTechnicalOrIgnoredToken(t2, ignore, lex) {
		return true
	}
	_, s1 := stopwords[t1]
	_, s2 := stopwords[t2]
	return s1 && s2
}

func isTechnicalOrIgnoredToken(tok string, ignore map[string]struct{}, lex *compute.LexiconBundle) bool {
	if _, skip := ignore[tok]; skip {
		return true
	}
	for i := 0; i < len(tok); i++ {
		if tok[i] >= '0' && tok[i] <= '9' {
			return true
		}
	}
	if lex != nil && len(lex.ExtractSkills(tok)) > 0 {
		return true
	}
	return false
}

func isTechnicalOrCommonToken(tok string, ignore map[string]struct{}, lex *compute.LexiconBundle) bool {
	if _, stop := stopwords[tok]; stop {
		return true
	}
	return isTechnicalOrIgnoredToken(tok, ignore, lex)
}

func isImmediateAITellShape(cand CandidateTell) bool {
	low := strings.ToLower(strings.TrimSpace(cand.Pattern))
	if _, ok := immediateAITellWords[low]; ok {
		return true
	}
	for _, part := range strings.Fields(low) {
		if _, ok := immediateAITellWords[part]; ok {
			return true
		}
	}
	return false
}

// RecordEdit persists the edit diff event into humanizer_events and upserts
// extracted candidate tells into learned_ai_tells. Only recognized AI-tell
// shapes activate on the first edit; other removed phrases activate once seen
// across multiple edits (hit_count >= 2).
func RecordEdit(ctx context.Context, st ports.HumanizerStore, userID int64, docKind, model, beforeText, afterText string, ignoreTerms ...string) ([]CandidateTell, error) {
	if st == nil {
		return DiffLearnedTells(beforeText, afterText, ignoreTerms...), nil
	}
	if strings.TrimSpace(beforeText) == "" || beforeText == afterText {
		return nil, nil
	}
	cands := DiffLearnedTells(beforeText, afterText, ignoreTerms...)
	rules := make([]string, 0, len(cands))
	for _, c := range cands {
		rules = append(rules, c.Kind+":"+c.Pattern)
		id := "tell-" + compute.HashBLAKE3Hex([]byte(c.Kind + "\n" + strings.ToLower(c.Pattern)))[:12]
		if err := st.UpsertLearnedAITell(ctx, userID, ports.LearnedAITell{
			ID:          id,
			Pattern:     c.Pattern,
			Kind:        c.Kind,
			SourceModel: model,
			HitCount:    1,
			Active:      isImmediateAITellShape(c),
		}); err != nil {
			return nil, fmt.Errorf("upsert learned ai tell: %w", err)
		}
	}
	evID := "hev-" + compute.HashBLAKE3Hex([]byte(docKind + "\n" + model + "\n" + beforeText + "\n" + afterText))[:12]
	if err := st.InsertHumanizerEvent(ctx, userID, ports.HumanizerEvent{
		ID:         evID,
		DocKind:    docKind,
		Model:      model,
		BeforeText: beforeText,
		AfterText:  afterText,
		RulesHit:   rules,
	}); err != nil {
		return nil, fmt.Errorf("insert humanizer event: %w", err)
	}
	return cands, nil
}

// BuildNegativePromptRules compiles dynamic per-model negative prompt rules
// from historical humanizer_events and active learned_ai_tells.
func BuildNegativePromptRules(ctx context.Context, st ports.HumanizerStore, userID int64, model string, limit int) ([]string, error) {
	if st == nil {
		return nil, nil
	}
	if limit <= 0 {
		limit = 8
	}
	seen := make(map[string]struct{})
	var out []string
	add := func(r string) {
		val := strings.TrimSpace(r)
		if val == "" {
			return
		}
		key := strings.ToLower(val)
		if _, dup := seen[key]; dup || len(out) >= limit {
			return
		}
		seen[key] = struct{}{}
		out = append(out, val)
	}
	top, err := st.TopRulesByModel(ctx, userID, model, limit)
	if err != nil {
		return nil, fmt.Errorf("query top humanizer rules: %w", err)
	}
	for _, rc := range top {
		add(rc.Rule)
	}
	if model != "" && len(out) < limit {
		if globalTop, gErr := st.TopRulesByModel(ctx, userID, "", limit); gErr == nil {
			for _, rc := range globalTop {
				add(rc.Rule)
			}
		}
	}
	tells, err := st.ListActiveLearnedAITells(ctx, userID)
	if err != nil {
		return nil, fmt.Errorf("list learned ai tells: %w", err)
	}
	for _, t := range tells {
		add(t.Pattern)
	}
	return out, nil
}

func tokenizeLower(s string) []string {
	matches := diffTokenRE.FindAllString(strings.ToLower(s), -1)
	out := make([]string, 0, len(matches))
	for _, m := range matches {
		out = append(out, strings.Trim(m, "'’-"))
	}
	return out
}
