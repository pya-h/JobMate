package qa

import (
	"fmt"
	"strings"

	"golang.org/x/net/html"

	"github.com/pya-h/JobMate/internal/domain"
)

// ProvenanceEntry links a rendered resume/cover-letter line back to its
// originating knowledge-base file and line span.
type ProvenanceEntry struct {
	KBRef      string `json:"kb_ref"`
	Element    string `json:"element"`
	Preview    string `json:"preview"`
	SourceFile string `json:"source_file,omitempty"`
	LineStart  int    `json:"line_start,omitempty"`
	LineEnd    int    `json:"line_end,omitempty"`
	Verified   bool   `json:"verified"`
}

// ExtractProvenance parses data-kb-ref attributes in resume and cover-letter
// HTML, mapping each line back to CompiledKB provenance and flagging unverified
// experience bullets.
func ExtractProvenance(resumeHTML, coverHTML string, kb domain.CompiledKB) ([]ProvenanceEntry, []Issue) {
	refs := make(map[string]domain.Provenance)
	for _, e := range kb.Experiences {
		var p domain.Provenance
		if len(e.Bullets) > 0 {
			p = e.Bullets[0].Provenance
		}
		refs["exp:"+e.ID] = p
		for _, b := range e.Bullets {
			refs["bullet:"+e.ID+":"+b.ID] = b.Provenance
		}
	}
	for _, pr := range kb.Projects {
		var p domain.Provenance
		if len(pr.Bullets) > 0 {
			p = pr.Bullets[0].Provenance
		}
		refs["project:"+pr.ID] = p
	}
	for _, pp := range kb.ProudProjects {
		refs["proud:"+pp.ID] = pp.Provenance
	}

	var entries []ProvenanceEntry
	var issues []Issue

	scan := func(docName, raw string, requireBulletRef bool) {
		if strings.TrimSpace(raw) == "" {
			return
		}
		doc, err := html.Parse(strings.NewReader(raw))
		if err != nil {
			return
		}
		var walk func(*html.Node)
		walk = func(n *html.Node) {
			if n.Type == html.ElementNode {
				ref := getAttr(n, "data-kb-ref")
				if ref != "" && (n.Data == "li" || n.Data == "p" || n.Data == "article") {
					preview := collectText(n)
					if r := []rune(preview); len(r) > 96 {
						preview = string(r[:93]) + "..."
					}
					prov, ok := refs[ref]
					entries = append(entries, ProvenanceEntry{
						KBRef:      ref,
						Element:    n.Data,
						Preview:    preview,
						SourceFile: prov.File,
						LineStart:  prov.LineStart,
						LineEnd:    prov.LineEnd,
						Verified:   ok,
					})
					if !ok {
						issues = append(issues, Issue{
							Code:    "UNKNOWN_KB_REF",
							Doc:     docName,
							KBRef:   ref,
							Snippet: preview,
							Message: fmt.Sprintf("data-kb-ref %q does not match any compiled KB entry", ref),
							Sev:     SeverityWarn,
						})
					}
				} else if requireBulletRef && n.Data == "li" && ref == "" {
					preview := collectText(n)
					if r := []rune(preview); len(r) > 96 {
						preview = string(r[:93]) + "..."
					}
					issues = append(issues, Issue{
						Code:    "MISSING_KB_REF",
						Doc:     docName,
						Snippet: preview,
						Message: "experience bullet lacks data-kb-ref provenance attribute",
						Sev:     SeverityWarn,
					})
				}
			}
			for c := n.FirstChild; c != nil; c = c.NextSibling {
				walk(c)
			}
		}
		walk(doc)
	}

	scan("resume.html", resumeHTML, true)
	scan("cover-letter.html", coverHTML, false)
	return entries, issues
}
