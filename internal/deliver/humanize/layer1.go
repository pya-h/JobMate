package humanize

import (
	"fmt"
	"regexp"
	"strings"
	"unicode"
)

var (
	// Preserve bounded en-dash date ranges (e.g. Jan 2024 – Dec 2026), CLI flags (--flag),
	// and POSIX '--' separators; target prose double-hyphen breaks surrounded by words.
	proseDoubleDashRE = regexp.MustCompile(`([A-Za-z0-9.,!?])([ \t]+)--([ \t]+)([A-Za-z0-9])`)
	inlineCodeSpanRE  = regexp.MustCompile("`[^`]+`")
	urlSpanRE         = regexp.MustCompile(`https?://\S+`)
	multiSpaceRE      = regexp.MustCompile(`[ \t]{2,}`)
)

func isInvisibleAIChar(r rune) bool {
	if r >= 0xE0001 && r <= 0xE007F {
		// Plane-14 tag characters are invisible watermark carriers even where unicode.Cf omits unassigned slots.
		return true
	}
	switch r {
	case 0x200B, // zero-width space
		0x200C,                                 // zero-width non-joiner
		0x200D,                                 // zero-width joiner
		0x200E,                                 // left-to-right mark
		0x200F,                                 // right-to-left mark
		0x2060,                                 // word joiner
		0x00AD,                                 // soft hyphen
		0xFEFF,                                 // BOM / ZWNBSP
		0x202A, 0x202B, 0x202C, 0x202D, 0x202E, // bidi overrides
		0x2066, 0x2067, 0x2068, 0x2069: // bidi isolates
		return true
	default:
		return false
	}
}

// SanitizeLayer1 strips invisible Unicode/AI characters and normalizes
// em-dashes, prose double-hyphens, ellipsis glyphs, smart quotes, and NBSPs
// while preserving code spans, URLs, and bounded en-dash date ranges.
func SanitizeLayer1(text string) (string, []Finding) {
	if text == "" {
		return "", nil
	}

	var findings []Finding
	var protected []string
	// Pick a sentinel absent from input so literal text can never collide with stashed spans.
	sentinel := "\x00JMPROT_"
	for strings.Contains(text, sentinel) {
		sentinel += "X"
	}
	stash := func(s string) string {
		idx := len(protected)
		protected = append(protected, s)
		return fmt.Sprintf("%s%d_\x00", sentinel, idx)
	}

	// Only stash short safe spans when the text contains markers to avoid unnecessary allocations.
	working := text
	hasProtection := strings.Contains(text, "`") || strings.Contains(text, "http://") || strings.Contains(text, "https://")
	if hasProtection {
		working = inlineCodeSpanRE.ReplaceAllStringFunc(working, func(m string) string {
			if len(protected) >= 512 {
				return m
			}
			return stash(m)
		})
		working = urlSpanRE.ReplaceAllStringFunc(working, func(m string) string {
			if len(protected) >= 512 {
				return m
			}
			return stash(m)
		})
	}

	var b strings.Builder
	b.Grow(len(working))
	nbspCount := 0
	for _, r := range working {
		switch {
		case isInvisibleAIChar(r):
			findings = append(findings, Finding{
				Layer:   1,
				RuleID:  "invisible_unicode",
				Snippet: unicodeLabel(r),
				Message: "removed invisible AI/zero-width character",
				Sev:     SeverityError,
			})
		case r == 0x00A0 || r == 0x202F:
			nbspCount++
			if nbspCount == 3 {
				findings = append(findings, Finding{
					Layer:   1,
					RuleID:  "nbsp_char",
					Snippet: unicodeLabel(r),
					Message: "normalized excessive non-breaking spaces to ASCII space",
					Sev:     SeverityWarn,
				})
			}
			b.WriteByte(' ')
		case r == 0x2014: // em-dash —
			findings = append(findings, Finding{
				Layer:   1,
				RuleID:  "em_dash",
				Snippet: "—",
				Message: "replaced em-dash with plain punctuation",
				Sev:     SeverityError,
			})
			b.WriteString(", ")
		case r == 0x2026: // ellipsis …
			findings = append(findings, Finding{
				Layer:   1,
				RuleID:  "ellipsis_glyph",
				Snippet: "…",
				Message: "normalized ellipsis glyph",
				Sev:     SeverityError,
			})
			b.WriteByte('.')
		case r == 0x201C || r == 0x201D || r == 0x00AB || r == 0x00BB:
			findings = append(findings, Finding{
				Layer:   1,
				RuleID:  "smart_quote",
				Snippet: string(r),
				Message: "normalized curly double quote to ASCII quote",
				Sev:     SeverityWarn,
			})
			b.WriteByte('"')
		case r == 0x2018 || r == 0x2019:
			findings = append(findings, Finding{
				Layer:   1,
				RuleID:  "smart_quote",
				Snippet: string(r),
				Message: "normalized curly single quote to ASCII apostrophe",
				Sev:     SeverityWarn,
			})
			b.WriteByte('\'')
		case r == '\r':
			continue
		default:
			if unicode.Is(unicode.Cf, r) && r != 0x200C && r != 0x200D {
				findings = append(findings, Finding{
					Layer:   1,
					RuleID:  "format_char",
					Snippet: unicodeLabel(r),
					Message: "removed Unicode format character",
					Sev:     SeverityError,
				})
				continue
			}
			b.WriteRune(r)
		}
	}

	out := b.String()
	if proseDoubleDashRE.MatchString(out) {
		findings = append(findings, Finding{
			Layer:   1,
			RuleID:  "double_hyphen_break",
			Snippet: "--",
			Message: "replaced prose double-hyphen break",
			Sev:     SeverityError,
		})
		out = proseDoubleDashRE.ReplaceAllString(out, "$1, $4")
	}
	out = strings.ReplaceAll(out, " , ", ", ")
	out = strings.ReplaceAll(out, ", ,", ",")
	lines := strings.Split(out, "\n")
	for i, line := range lines {
		lines[i] = strings.TrimRight(multiSpaceRE.ReplaceAllString(line, " "), " \t")
	}
	out = strings.Join(lines, "\n")

	for i, orig := range protected {
		out = strings.ReplaceAll(out, fmt.Sprintf("%s%d_\x00", sentinel, i), orig)
	}
	return out, findings
}

func unicodeLabel(r rune) string {
	return fmt.Sprintf("U+%04X", r)
}
