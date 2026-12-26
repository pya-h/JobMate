package humanize

import (
	"context"
	"fmt"
	"regexp"
	"strings"

	"github.com/pya-h/JobMate/internal/compute"
	"github.com/pya-h/JobMate/internal/ports"
)

var (
	diffTokenRE = regexp.MustCompile(`[A-Za-z][A-Za-z'’-]{1,}`)
	stopwords   = map[string]struct{}{
		"the": {}, "and": {}, "for": {}, "that": {}, "this": {}, "with": {}, "from": {},
		"have": {}, "has": {}, "had": {}, "was": {}, "were": {}, "are": {}, "but": {},
		"not": {}, "you": {}, "your": {}, "our": {}, "into": {}, "will": {}, "can": {},
		"also": {}, "been": {}, "more": {}, "very": {}, "about": {}, "which": {},
	}
)

type CandidateTell struct {
	Pattern string
	Kind    string
}

// DiffLearnedTells isolates phrases removed by the user when editing a draft
// so recurring AI tells promote automatically into learned_ai_tells.
func DiffLearnedTells(beforeText, afterText string) []CandidateTell {
	beforeToks := tokenizeLower(beforeText)
	afterToks := tokenizeLower(afterText)
	if len(beforeToks) == 0 {
		return nil
	}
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
		if _, stop := stopwords[t]; stop {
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
		bg := beforeToks[i] + " " + beforeToks[i+1]
		if _, kept := afterBigramSet[bg]; kept {
			continue
		}
		_, s1 := stopwords[beforeToks[i]]
		_, s2 := stopwords[beforeToks[i+1]]
		if s1 && s2 {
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

// RecordEdit persists the edit diff event into humanizer_events and upserts
// extracted candidate tells into learned_ai_tells.
func RecordEdit(ctx context.Context, st ports.HumanizerStore, userID int64, docKind, model, beforeText, afterText string) ([]CandidateTell, error) {
	if st == nil {
		return DiffLearnedTells(beforeText, afterText), nil
	}
	if strings.TrimSpace(beforeText) == "" || beforeText == afterText {
		return nil, nil
	}
	cands := DiffLearnedTells(beforeText, afterText)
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
			Active:      true,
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
