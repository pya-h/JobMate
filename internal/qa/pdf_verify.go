package qa

import (
	"context"
	"fmt"
	"strings"

	"github.com/pya-h/JobMate/internal/pdfextract"
)

var canonicalOrder = []string{"summary", "skills", "experience", "selected projects", "education"}

type PDFVerification struct {
	Valid          bool     `json:"valid"`
	PageCount      int      `json:"page_count"`
	ExtractedText  string   `json:"-"`
	HasTextLayer   bool     `json:"has_text_layer"`
	HasGarbledText bool     `json:"has_garbled_text"`
	ReadingOrderOK bool     `json:"reading_order_ok"`
	HeadingsFound  []string `json:"headings_found,omitempty"`
	Issues         []Issue  `json:"issues,omitempty"`
}

// VerifyPDF inspects a rendered PDF natively using pdfextract (pure-Go pdfcpu,
// no poppler/pdfinfo binary required) to verify page count, reading order, and ATS hygiene.
func VerifyPDF(ctx context.Context, pdfBytes []byte, maxPages int, fullName string) PDFVerification {
	var res PDFVerification
	if len(pdfBytes) == 0 {
		res.Issues = append(res.Issues, Issue{
			Code:    "PDF_EMPTY",
			Doc:     "resume.pdf",
			Message: "PDF payload is empty",
			Sev:     SeverityError,
		})
		return res
	}
	if maxPages <= 0 {
		maxPages = 1
	}

	ext, err := pdfextract.Extract(ctx, pdfBytes)
	if err != nil {
		res.Issues = append(res.Issues, Issue{
			Code:    "PDF_INVALID",
			Doc:     "resume.pdf",
			Message: err.Error(),
			Sev:     SeverityError,
		})
		return res
	}

	res.Valid = ext.Valid
	res.PageCount = ext.PageCount
	res.ExtractedText = ext.Text
	res.HasGarbledText = ext.HasGarbledText

	if res.PageCount > maxPages {
		res.Issues = append(res.Issues, Issue{
			Code:    "PDF_PAGE_OVERFLOW",
			Doc:     "resume.pdf",
			Message: fmt.Sprintf("resume PDF has %d pages (max allowed: %d)", res.PageCount, maxPages),
			Sev:     SeverityError,
		})
	}

	nonSpaceRunes := len([]rune(strings.ReplaceAll(strings.ReplaceAll(res.ExtractedText, " ", ""), "\n", "")))
	res.HasTextLayer = nonSpaceRunes >= 20
	if !res.HasTextLayer {
		res.Issues = append(res.Issues, Issue{
			Code:    "PDF_NO_TEXT_LAYER",
			Doc:     "resume.pdf",
			Message: "PDF contains little or no selectable text",
			Sev:     SeverityError,
		})
	}

	if res.HasGarbledText {
		res.Issues = append(res.Issues, Issue{
			Code:    "PDF_GARBLED_TEXT",
			Doc:     "resume.pdf",
			Message: "PDF text layer contains replacement or private-use characters",
			Sev:     SeverityError,
		})
	}

	res.ReadingOrderOK, res.HeadingsFound = checkHeadingOrder(res.ExtractedText, fullName)
	if res.HasTextLayer && !res.ReadingOrderOK {
		res.Issues = append(res.Issues, Issue{
			Code:    "PDF_READING_ORDER",
			Doc:     "resume.pdf",
			Message: "canonical resume headings are missing or out of top-to-bottom order in PDF text layer",
			Sev:     SeverityError,
		})
	}

	if presentTokenRE.MatchString(res.ExtractedText) {
		res.Issues = append(res.Issues, Issue{
			Code:    "PDF_PRESENT_DATE",
			Doc:     "resume.pdf",
			Snippet: "Present",
			Message: "PDF text layer contains Present instead of bounded current month",
			Sev:     SeverityError,
		})
	}
	if salaryCVRE.MatchString(res.ExtractedText) {
		res.Issues = append(res.Issues, Issue{
			Code:    "PDF_SALARY_ON_CV",
			Doc:     "resume.pdf",
			Message: "PDF text layer contains salary expectation wording",
			Sev:     SeverityError,
		})
	}
	return res
}

func collapseWhitespace(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range strings.ToLower(s) {
		if r == ' ' || r == '\t' || r == '\n' || r == '\r' || r == '\u00A0' {
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

func checkHeadingOrder(extractedText, fullName string) (bool, []string) {
	// Prefer line-anchored heading matches so words like "education" inside the
	// summary paragraph do not produce false out-of-order errors.
	lines := strings.Split(extractedText, "\n")
	compactLines := make([]string, len(lines))
	for i, ln := range lines {
		compactLines[i] = collapseWhitespace(ln)
	}
	findHeadingLine := func(needle string) int {
		for idx, cl := range compactLines {
			if cl == needle {
				return idx
			}
		}
		return -1
	}

	compact := collapseWhitespace(extractedText)
	lastLine := -1
	usedLines := true
	var found []string
	for _, h := range canonicalOrder {
		idx := findHeadingLine(collapseWhitespace(h))
		if idx >= 0 {
			if idx < lastLine {
				found = append(found, h+"(out-of-order)")
				return false, found
			}
			lastLine = idx
			found = append(found, h)
		}
	}
	if len(found) >= 2 && usedLines {
		if name := collapseWhitespace(fullName); name != "" {
			found = append([]string{"name"}, found...)
		}
		return true, found
	}

	// Fallback when pdfcpu collapsed line breaks into one stream.
	found = nil
	lastPos := -1
	if name := collapseWhitespace(fullName); name != "" {
		if pos := strings.Index(compact, name); pos >= 0 {
			lastPos = pos
			found = append(found, "name")
		}
	}
	requiredSeen := 0
	for _, h := range canonicalOrder {
		needle := collapseWhitespace(h)
		pos := strings.Index(compact, needle)
		if pos < 0 {
			continue
		}
		if pos < lastPos {
			found = append(found, h+"(out-of-order)")
			return false, found
		}
		lastPos = pos
		found = append(found, h)
		requiredSeen++
	}
	return requiredSeen >= 2, found
}
