package compute

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// Pattern describes a single phrase compiled into an Aho-Corasick Automaton.
type Pattern struct {
	ID           string
	Phrase       string
	Kind         string
	Weight       float64
	WordBoundary bool
}

// Match records a single non-overlapping or overlapping hit with byte offsets
// into the original input string.
type Match struct {
	PatternID string
	Phrase    string
	Kind      string
	Weight    float64
	Start     int
	End       int
}

type acNode struct {
	next map[rune]int
	fail int
	out  []int
}

// Automaton performs single-pass case-insensitive multi-pattern matching with
// optional Unicode word-boundary guards on short tokens (e.g., Go, C, R, AI).
type Automaton struct {
	nodes    []acNode
	patterns []Pattern
	patRunes []int
}

// NewAutomaton compiles patterns into an immutable Aho-Corasick trie.
func NewAutomaton(patterns []Pattern) *Automaton {
	a := &Automaton{
		nodes:    []acNode{{next: make(map[rune]int)}},
		patterns: make([]Pattern, 0, len(patterns)),
		patRunes: make([]int, 0, len(patterns)),
	}
	for _, p := range patterns {
		phrase := strings.TrimSpace(p.Phrase)
		if phrase == "" {
			continue
		}
		// Fold per rune to match FindAll identically even on multi-rune Unicode folds.
		rawRunes := []rune(phrase)
		runes := make([]rune, len(rawRunes))
		for i, r := range rawRunes {
			runes[i] = unicode.ToLower(r)
		}
		idx := len(a.patterns)
		a.patterns = append(a.patterns, p)
		a.patRunes = append(a.patRunes, len(runes))

		cur := 0
		for _, r := range runes {
			nxt, ok := a.nodes[cur].next[r]
			if !ok {
				nxt = len(a.nodes)
				a.nodes = append(a.nodes, acNode{next: make(map[rune]int)})
				a.nodes[cur].next[r] = nxt
			}
			cur = nxt
		}
		a.nodes[cur].out = append(a.nodes[cur].out, idx)
	}

	// Build BFS failure links and merge output indices.
	queue := make([]int, 0, len(a.nodes))
	for _, nxt := range a.nodes[0].next {
		a.nodes[nxt].fail = 0
		queue = append(queue, nxt)
	}
	for head := 0; head < len(queue); head++ {
		u := queue[head]
		for r, v := range a.nodes[u].next {
			queue = append(queue, v)
			f := a.nodes[u].fail
			for f != 0 {
				if _, ok := a.nodes[f].next[r]; ok {
					break
				}
				f = a.nodes[f].fail
			}
			if target, ok := a.nodes[f].next[r]; ok {
				a.nodes[v].fail = target
				a.nodes[v].out = append(a.nodes[v].out, a.nodes[target].out...)
			}
		}
	}
	return a
}

// FindAll scans text once and returns all matching patterns with byte offsets
// relative to text.
func (a *Automaton) FindAll(text string) []Match {
	if a == nil || len(a.patterns) == 0 || text == "" {
		return nil
	}
	runeStarts := make([]int, 0, utf8.RuneCountInString(text)+1)
	lowerRunes := make([]rune, 0, utf8.RuneCountInString(text))
	for pos, r := range text {
		runeStarts = append(runeStarts, pos)
		lowerRunes = append(lowerRunes, unicode.ToLower(r))
	}
	runeStarts = append(runeStarts, len(text))

	var matches []Match
	state := 0
	for i, r := range lowerRunes {
		for state != 0 {
			if _, ok := a.nodes[state].next[r]; ok {
				break
			}
			state = a.nodes[state].fail
		}
		if nxt, ok := a.nodes[state].next[r]; ok {
			state = nxt
		}
		for _, pIdx := range a.nodes[state].out {
			pLen := a.patRunes[pIdx]
			startIdx := i - pLen + 1
			if startIdx < 0 {
				continue
			}
			pat := a.patterns[pIdx]
			if pat.WordBoundary && !isBoundaryMatch(lowerRunes, startIdx, i+1) {
				continue
			}
			matches = append(matches, Match{
				PatternID: pat.ID,
				Phrase:    pat.Phrase,
				Kind:      pat.Kind,
				Weight:    pat.Weight,
				Start:     runeStarts[startIdx],
				End:       runeStarts[i+1],
			})
		}
	}
	return matches
}

func isBoundaryMatch(runes []rune, start, end int) bool {
	if start > 0 && isWordRune(runes[start-1]) {
		return false
	}
	if end < len(runes) && isWordRune(runes[end]) {
		return false
	}
	return true
}

func isWordRune(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_'
}
