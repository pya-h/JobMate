package redact

import (
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strings"

	"github.com/pya-h/JobMate/internal/domain"
)

type rule struct {
	re          *regexp.Regexp
	value       string
	placeholder string
}

var (
	genericEmailRE  = regexp.MustCompile(`[A-Za-z0-9._%+\-]+@[A-Za-z0-9.\-]+\.[A-Za-z]{2,}`)
	genericPhoneRE  = regexp.MustCompile(`(?:^|[\s,(;])(\+?\d[\d\s().\-]{7,18}\d)(?:$|[\s,.;:)])`)
	placeholderRE   = regexp.MustCompile(`<(?:PERSON|EMAIL|PHONE|LINK|REDACTED)_\d+>`)
	escapedPHPrefix = "<JM_ESC_"
)

// Redactor deterministically substitutes known identity PII (plus detected
// emails/phones) with reversible placeholders before outbound cloud LLM requests.
type Redactor struct {
	rules []rule
}

func New(id domain.Identity, extra ...string) *Redactor {
	var raw []rule
	add := func(kind, val string, idx int, wordBound bool) {
		v := strings.TrimSpace(val)
		if len(v) < 3 {
			return
		}
		pat := "(?i)" + regexp.QuoteMeta(v)
		if wordBound {
			pat = `(?i)\b` + regexp.QuoteMeta(v) + `\b`
		}
		re, err := regexp.Compile(pat)
		if err != nil {
			return
		}
		raw = append(raw, rule{
			re:          re,
			value:       v,
			placeholder: fmt.Sprintf("<%s_%d>", kind, idx),
		})
	}
	add("PERSON", id.FullName, 1, true)
	if id.DisplayName != "" && !strings.EqualFold(id.DisplayName, id.FullName) {
		add("PERSON", id.DisplayName, 2, true)
	}
	add("EMAIL", id.Email, 1, false)
	add("PHONE", id.Phone, 1, false)

	linkIdx := 1
	addLink := func(u string) {
		v := strings.TrimSpace(u)
		if len(v) < 4 {
			return
		}
		add("LINK", v, linkIdx, false)
		linkIdx++
	}
	addLink(id.Links.GitHub)
	addLink(id.Links.LinkedIn)
	addLink(id.Links.Portfolio)
	addLink(id.Links.Website)
	addLink(id.Links.X)
	for _, c := range id.Links.Custom {
		addLink(c)
	}
	for i, ex := range extra {
		add("REDACTED", ex, i+1, false)
	}
	// Replace longest values first so shorter substrings do not partially mask a full name or URL.
	sort.Slice(raw, func(i, j int) bool {
		return len(raw[i].value) > len(raw[j].value)
	})
	return &Redactor{rules: raw}
}

func (r *Redactor) Redact(text string) (string, map[string]string) {
	outs, mapping := r.RedactMany(text)
	if len(outs) == 0 {
		return text, nil
	}
	return outs[0], mapping
}

// RedactMany redacts multiple strings (e.g. System + Prompt) using one shared
// placeholder table and monotonic counters so placeholders never collide.
func (r *Redactor) RedactMany(texts ...string) ([]string, map[string]string) {
	if r == nil || len(texts) == 0 {
		return texts, nil
	}
	mapping := make(map[string]string)
	escIdx := 0
	emailSeq := 100
	phoneSeq := 100
	out := make([]string, len(texts))

	for i, text := range texts {
		if text == "" {
			out[i] = ""
			continue
		}
		cur := text
		// Escape any pre-existing placeholder-shaped tokens so Restore cannot turn
		// literal prompt text into leaked PII.
		cur = placeholderRE.ReplaceAllStringFunc(cur, func(m string) string {
			escIdx++
			esc := fmt.Sprintf("%s%d>", escapedPHPrefix, escIdx)
			mapping[esc] = m
			return esc
		})

		for _, rl := range r.rules {
			cur = rl.re.ReplaceAllStringFunc(cur, func(match string) string {
				if _, exists := mapping[rl.placeholder]; !exists {
					mapping[rl.placeholder] = match
				}
				return rl.placeholder
			})
		}

		// Catch arbitrary emails and phone numbers not explicitly listed in Identity.
		cur = genericEmailRE.ReplaceAllStringFunc(cur, func(m string) string {
			emailSeq++
			ph := fmt.Sprintf("<EMAIL_%d>", emailSeq)
			mapping[ph] = m
			return ph
		})
		cur = genericPhoneRE.ReplaceAllStringFunc(cur, func(m string) string {
			sub := genericPhoneRE.FindStringSubmatchIndex(m)
			if len(sub) < 4 {
				return m
			}
			orig := m[sub[2]:sub[3]]
			// Skip date-like tokens (e.g., 2024-01-15) that are too short to be phone numbers.
			digits := 0
			for _, ch := range orig {
				if ch >= '0' && ch <= '9' {
					digits++
				}
			}
			if digits < 9 {
				return m
			}
			phoneSeq++
			ph := fmt.Sprintf("<PHONE_%d>", phoneSeq)
			mapping[ph] = orig
			return m[:sub[2]] + ph + m[sub[3]:]
		})
		out[i] = cur
	}

	if len(mapping) == 0 {
		return texts, nil
	}
	return out, mapping
}

func looksLikeJSONResponse(text string) bool {
	trimmed := strings.TrimSpace(text)
	if json.Valid([]byte(trimmed)) {
		return true
	}
	if strings.HasPrefix(trimmed, "```") {
		if nl := strings.IndexByte(trimmed, '\n'); nl >= 0 {
			inner := strings.TrimSpace(trimmed[nl+1:])
			if idx := strings.LastIndex(inner, "```"); idx >= 0 {
				inner = strings.TrimSpace(inner[:idx])
			}
			if json.Valid([]byte(inner)) {
				return true
			}
		}
	}
	return false
}

// Restore reverses placeholders deterministically; when text is valid JSON
// (including Markdown-fenced JSON), restored values are JSON-escaped so
// quotes/newlines cannot corrupt syntax.
func Restore(text string, mapping map[string]string) string {
	if len(mapping) == 0 || text == "" {
		return text
	}
	keys := make([]string, 0, len(mapping))
	for ph := range mapping {
		keys = append(keys, ph)
	}
	// Restore non-escape placeholders first, then unescape literal tokens.
	sort.Slice(keys, func(i, j int) bool {
		ei := strings.HasPrefix(keys[i], escapedPHPrefix)
		ej := strings.HasPrefix(keys[j], escapedPHPrefix)
		if ei != ej {
			return !ei
		}
		return keys[i] < keys[j]
	})

	isJSON := looksLikeJSONResponse(text)
	out := text
	for _, ph := range keys {
		orig := mapping[ph]
		if isJSON && !strings.HasPrefix(ph, escapedPHPrefix) {
			if quoted, err := json.Marshal(orig); err == nil && len(quoted) >= 2 {
				orig = string(quoted[1 : len(quoted)-1])
			}
		}
		out = strings.ReplaceAll(out, ph, orig)
	}
	return out
}
