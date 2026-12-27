package compute

import (
	"bytes"
	"context"
	"fmt"
	stdhtml "html"
	"regexp"
	"strings"

	"golang.org/x/net/html"

	"github.com/pya-h/JobMate/internal/ports"
)

var (
	mustHeadingRE = regexp.MustCompile(`(?i)^(?:requirements|qualifications|what you(?:'ll| will) bring|what we(?:'re| are) looking for|must[- ]have(?:s)?|you have|skills|technical skills|required skills)\s*:?\s*$`)
	niceHeadingRE = regexp.MustCompile(`(?i)^(?:nice[- ]to[- ]have(?:s)?|bonus(?: points)?|preferred(?: qualifications)?|plus(?:es)?|good to have|extra credit)\s*:?\s*$`)
	beneHeadingRE = regexp.MustCompile(`(?i)^(?:benefits|perks|what we offer|compensation(?: & benefits)?)\s*:?\s*$`)
	abtHeadingRE  = regexp.MustCompile(`(?i)^(?:about(?: us| the role| the company)?|overview|the role|who we are|mission|responsibilities)\s*:?\s*$`)
)

// HTMLCleaner strips HTML boilerplate and splits cleaned postings into weighted
// sections for BM25F scoring and lexicon extraction.
type HTMLCleaner struct{}

// NewHTMLCleaner constructs a pure-Go batch HTMLCleaner.
func NewHTMLCleaner() *HTMLCleaner {
	return &HTMLCleaner{}
}

// CleanBatch strips scripts, styles, SVGs, and chrome from raw HTML documents.
func (c *HTMLCleaner) CleanBatch(ctx context.Context, docs []ports.RawHTML) ([]ports.CleanedDoc, error) {
	out := make([]ports.CleanedDoc, 0, len(docs))
	for _, d := range docs {
		if err := ctx.Err(); err != nil {
			return nil, fmt.Errorf("html cleaner context: %w", err)
		}
		title, text, sections := cleanSingleHTML(d.Body)
		out = append(out, ports.CleanedDoc{
			ID:       d.ID,
			Title:    title,
			Text:     []byte(text),
			Sections: sections,
		})
	}
	return out, nil
}

func cleanSingleHTML(raw []byte) (title, text string, sections map[string][]byte) {
	s := strings.TrimSpace(string(raw))
	if s == "" {
		return "", "", nil
	}
	if strings.Contains(s, "&lt;") && strings.Contains(s, "&gt;") {
		s = stdhtml.UnescapeString(s)
	}
	if !strings.Contains(s, "<") {
		clean := normalizeMultilinePlain(stdhtml.UnescapeString(s))
		return "", clean, splitCleanedSections(clean)
	}
	doc, err := html.Parse(bytes.NewReader([]byte(s)))
	if err != nil {
		clean := normalizeMultilinePlain(stdhtml.UnescapeString(s))
		return "", clean, splitCleanedSections(clean)
	}
	var b strings.Builder
	var docTitle, h1Title string
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.ElementNode {
			switch n.Data {
			case "script", "style", "svg", "noscript", "nav", "footer", "aside":
				return
			case "title":
				if docTitle == "" {
					docTitle = strings.Join(strings.Fields(collectText(n)), " ")
				}
				return
			case "h1":
				if h1Title == "" {
					h1Title = strings.Join(strings.Fields(collectText(n)), " ")
				}
				b.WriteByte('\n')
			case "h2", "h3", "h4", "p", "div", "li", "br", "tr":
				b.WriteByte('\n')
			}
		}
		if n.Type == html.TextNode {
			b.WriteString(n.Data)
			b.WriteByte(' ')
		}
		for ch := n.FirstChild; ch != nil; ch = ch.NextSibling {
			walk(ch)
		}
	}
	walk(doc)

	title = h1Title
	if title == "" {
		title = docTitle
	}
	lines := strings.Split(b.String(), "\n")
	normLines := make([]string, 0, len(lines))
	for _, ln := range lines {
		cl := strings.Join(strings.Fields(ln), " ")
		if cl != "" {
			normLines = append(normLines, cl)
		}
	}
	full := strings.Join(normLines, "\n")
	return title, full, splitCleanedSections(full)
}

func normalizeMultilinePlain(s string) string {
	lines := strings.Split(strings.ReplaceAll(s, "\r\n", "\n"), "\n")
	out := make([]string, 0, len(lines))
	for _, ln := range lines {
		cl := strings.Join(strings.Fields(ln), " ")
		if cl != "" {
			out = append(out, cl)
		}
	}
	return strings.Join(out, "\n")
}

func collectText(n *html.Node) string {
	var b strings.Builder
	var walk func(*html.Node)
	walk = func(cur *html.Node) {
		if cur.Type == html.TextNode {
			b.WriteString(cur.Data)
			b.WriteByte(' ')
		}
		for c := cur.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(n)
	return b.String()
}

func splitCleanedSections(text string) map[string][]byte {
	sec := map[string]*strings.Builder{
		"about":        {},
		"must_have":    {},
		"nice_to_have": {},
		"benefits":     {},
	}
	cur := "about"
	for _, line := range strings.Split(text, "\n") {
		trim := strings.TrimSpace(line)
		if trim == "" {
			continue
		}
		if len(trim) <= 64 {
			switch {
			case mustHeadingRE.MatchString(trim):
				cur = "must_have"
				continue
			case niceHeadingRE.MatchString(trim):
				cur = "nice_to_have"
				continue
			case beneHeadingRE.MatchString(trim):
				cur = "benefits"
				continue
			case abtHeadingRE.MatchString(trim):
				cur = "about"
				continue
			}
		}
		sec[cur].WriteString(trim)
		sec[cur].WriteByte(' ')
	}
	out := make(map[string][]byte, 4)
	for k, sb := range sec {
		v := strings.TrimSpace(sb.String())
		if v != "" {
			out[k] = []byte(v)
		}
	}
	return out
}

var _ ports.HTMLCleaner = (*HTMLCleaner)(nil)
