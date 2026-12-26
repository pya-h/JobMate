package redact

import (
	"fmt"
	"sort"
	"strings"

	"github.com/pya-h/JobMate/internal/domain"
)

type rule struct {
	value       string
	placeholder string
}

// Redactor deterministically substitutes known identity PII with reversible
// placeholders before outbound cloud LLM requests.
type Redactor struct {
	rules []rule
}

func New(id domain.Identity, extra ...string) *Redactor {
	var raw []rule
	add := func(kind, val string, idx int) {
		v := strings.TrimSpace(val)
		if len(v) < 3 {
			return
		}
		raw = append(raw, rule{
			value:       v,
			placeholder: fmt.Sprintf("<%s_%d>", kind, idx),
		})
	}
	add("PERSON", id.FullName, 1)
	if id.DisplayName != "" && !strings.EqualFold(id.DisplayName, id.FullName) {
		add("PERSON", id.DisplayName, 2)
	}
	add("EMAIL", id.Email, 1)
	add("PHONE", id.Phone, 1)
	for i, ex := range extra {
		add("REDACTED", ex, i+1)
	}
	// Replace longest values first so shorter substrings do not partially mask a full name.
	sort.Slice(raw, func(i, j int) bool {
		return len(raw[i].value) > len(raw[j].value)
	})
	return &Redactor{rules: raw}
}

func (r *Redactor) Redact(text string) (string, map[string]string) {
	if r == nil || len(r.rules) == 0 || text == "" {
		return text, nil
	}
	mapping := make(map[string]string)
	out := text
	for _, rl := range r.rules {
		if strings.Contains(out, rl.value) {
			out = strings.ReplaceAll(out, rl.value, rl.placeholder)
			mapping[rl.placeholder] = rl.value
		}
	}
	return out, mapping
}

func Restore(text string, mapping map[string]string) string {
	if len(mapping) == 0 || text == "" {
		return text
	}
	out := text
	for ph, orig := range mapping {
		out = strings.ReplaceAll(out, ph, orig)
	}
	return out
}
