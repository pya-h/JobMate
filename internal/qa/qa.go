// Package qa runs deterministic verification across generated resumes, cover
// letters, application answers, outbound links, and CDP-rendered PDFs.
package qa

import (
	"context"
	"regexp"
	"strings"

	"golang.org/x/net/html"

	"github.com/pya-h/JobMate/internal/config"
	"github.com/pya-h/JobMate/internal/deliver/humanize"
	"github.com/pya-h/JobMate/internal/domain"
)

type Severity string

const (
	SeverityError Severity = "error"
	SeverityWarn  Severity = "warn"
)

type Issue struct {
	Code    string   `json:"code"`
	Doc     string   `json:"doc"`
	KBRef   string   `json:"kb_ref,omitempty"`
	Snippet string   `json:"snippet,omitempty"`
	Message string   `json:"message"`
	Sev     Severity `json:"severity"`
}

type BundleInput struct {
	KB              domain.CompiledKB
	Job             domain.NormalizedJob
	Form            *domain.CapturedFormSchema
	Config          config.Config
	ResumeHTML      string
	ResumePDF       []byte
	CoverLetterHTML string
	CoverLetterText string
	AnswersMD       string
	MatchedKeywords []string
	OtherCompanies  []string
	OfflineLinks    bool
	HumanizerOpts   humanize.Options
}

type Result struct {
	Passed          bool              `json:"passed"`
	Issues          []Issue           `json:"issues,omitempty"`
	PDF             PDFVerification   `json:"pdf"`
	ATSScore        ATSScorecard      `json:"ats_score"`
	HumanizerReport humanize.Report   `json:"humanizer"`
	Links           []LinkStatus      `json:"links,omitempty"`
	Provenance      []ProvenanceEntry `json:"provenance,omitempty"`
	MetricCount     int               `json:"metric_count"`
}

var (
	salaryCVRE     = regexp.MustCompile(`(?i)\b(?:expected salary|salary expectation|compensation expectation|target ask)\b`)
	presentTokenRE = regexp.MustCompile(`(?i)(?:\b\d{4}\b|\b(?:jan|feb|mar|apr|may|jun|jul|aug|sep|sept|oct|nov|dec)[a-z]*\s+\d{4})\s*[-–—]\s*\bpresent\b`)
)

// VerifyBundle executes every deterministic honesty, hygiene, humanizer, link,
// PDF reading-order, and ATS scorecard check on a rendered role bundle.
func VerifyBundle(ctx context.Context, in BundleInput) Result {
	var issues []Issue

	resumeText := extractVisibleText(in.ResumeHTML)
	answersText := extractCandidateAnswersText(in.AnswersMD)
	combinedText := resumeText
	if in.CoverLetterText != "" {
		combinedText += "\n" + in.CoverLetterText
	} else if in.CoverLetterHTML != "" {
		combinedText += "\n" + extractVisibleText(in.CoverLetterHTML)
	}
	if answersText != "" {
		combinedText += "\n" + answersText
	}

	// 1. Never-claims check across resume, cover letter, and candidate answers only.
	issues = append(issues, VerifyNeverClaims(resumeText, in.KB.NeverClaims, "resume.html")...)
	if in.CoverLetterText != "" {
		issues = append(issues, VerifyNeverClaims(in.CoverLetterText, in.KB.NeverClaims, "cover-letter.txt")...)
	} else if in.CoverLetterHTML != "" {
		issues = append(issues, VerifyNeverClaims(extractVisibleText(in.CoverLetterHTML), in.KB.NeverClaims, "cover-letter.html")...)
	}
	if answersText != "" {
		issues = append(issues, VerifyNeverClaims(answersText, in.KB.NeverClaims, "application-answers.md")...)
	}

	// 2. Role/project metric provenance & line-by-line data-kb-ref audit.
	metricIssues, metricCount := VerifyMetricProvenance(in.ResumeHTML, in.KB)
	issues = append(issues, metricIssues...)
	provenance, provIssues := ExtractProvenance(in.ResumeHTML, in.CoverLetterHTML, in.KB)
	issues = append(issues, provIssues...)

	// 3. Cross-company leak guard.
	issues = append(issues, VerifyNoCompanyLeaks(combinedText, in.Job.Company, in.KB, in.OtherCompanies)...)

	// 4. Resume hygiene: never "Present", never salary on CV, single-column layout.
	if presentTokenRE.MatchString(resumeText) {
		issues = append(issues, Issue{
			Code:    "RESUME_PRESENT_DATE",
			Doc:     "resume.html",
			Snippet: "Present",
			Message: "ongoing roles must end at the current month, never Present",
			Sev:     SeverityError,
		})
	}
	if !in.Config.Compensation.IncludeOnCV && salaryCVRE.MatchString(resumeText) {
		issues = append(issues, Issue{
			Code:    "SALARY_ON_CV",
			Doc:     "resume.html",
			Message: "salary expectations must not appear on the resume",
			Sev:     SeverityError,
		})
	}
	if hasLayoutTable(in.ResumeHTML) {
		issues = append(issues, Issue{
			Code:    "ATS_LAYOUT_TABLE",
			Doc:     "resume.html",
			Message: "resume HTML must not use layout tables",
			Sev:     SeverityError,
		})
	}

	// 5. Read-only humanizer Layer 1 + Layer 2 check.
	hOpts := in.HumanizerOpts
	hOpts.BannedPhrases = append(append([]string(nil), hOpts.BannedPhrases...), in.KB.WritingRules.BannedPhrases...)
	hOpts.NeverClaims = in.KB.NeverClaims
	hOpts.VoiceProfile = in.KB.VoiceProfile
	hRep := humanize.Inspect(combinedText, hOpts)
	for _, f := range hRep.Findings {
		sev := SeverityWarn
		if f.Sev == humanize.SeverityError {
			sev = SeverityError
		}
		issues = append(issues, Issue{
			Code:    "HUMANIZER_" + strings.ToUpper(f.RuleID),
			Doc:     "bundle",
			Snippet: f.Snippet,
			Message: f.Message,
			Sev:     sev,
		})
	}

	// 6. Character/word limit checks on captured form fields if present.
	if in.Form != nil {
		issues = append(issues, CheckFormLimits(in.Form, in.AnswersMD)...)
	}

	// 7. Async link validation across resume and cover letter.
	var linkStatuses []LinkStatus
	urls := ExtractURLsFromHTML(in.ResumeHTML)
	if in.CoverLetterHTML != "" {
		seenURL := make(map[string]bool, len(urls))
		for _, u := range urls {
			seenURL[u] = true
		}
		for _, u := range ExtractURLsFromHTML(in.CoverLetterHTML) {
			if !seenURL[u] {
				seenURL[u] = true
				urls = append(urls, u)
			}
		}
	}
	if !in.OfflineLinks && len(urls) > 0 {
		linkStatuses = CheckLinksAsync(ctx, urls, nil)
		for _, ls := range linkStatuses {
			if ls.Status == LinkBroken {
				issues = append(issues, Issue{
					Code:    "BROKEN_LINK",
					Doc:     "resume.html",
					Snippet: ls.URL,
					Message: ls.Detail,
					Sev:     SeverityWarn,
				})
			}
		}
	}

	// 8. PDF page-count & raw text-layer reading-order verification (pdfcpu).
	var pdfVer PDFVerification
	if len(in.ResumePDF) > 0 {
		maxPages := in.Config.Resume.MaxPages
		if maxPages <= 0 {
			maxPages = 1
		}
		pdfVer = VerifyPDF(ctx, in.ResumePDF, maxPages, in.KB.Identity.FullName)
		issues = append(issues, pdfVer.Issues...)
	}

	// 9. Deterministic 0-100 ATS Parse & Keyword Scorecard.
	scorecard := ComputeATSScorecard(ScorecardInput{
		ResumeHTML:      in.ResumeHTML,
		ResumeText:      resumeText,
		Job:             in.Job,
		MatchedKeywords: in.MatchedKeywords,
		PDF:             pdfVer,
		Issues:          issues,
		Links:           linkStatuses,
		HasPDF:          len(in.ResumePDF) > 0,
	})

	passed := true
	for _, iss := range issues {
		if iss.Sev == SeverityError {
			passed = false
			break
		}
	}

	return Result{
		Passed:          passed,
		Issues:          issues,
		PDF:             pdfVer,
		ATSScore:        scorecard,
		HumanizerReport: hRep,
		Links:           linkStatuses,
		Provenance:      provenance,
		MetricCount:     metricCount,
	}
}

// extractCandidateAnswersText strips employer question headings, template
// banners, and metadata lines so QA and humanizer checks evaluate only
// candidate-authored answer prose.
func extractCandidateAnswersText(answersMD string) string {
	if strings.TrimSpace(answersMD) == "" {
		return ""
	}
	var kept []string
	for _, rawLine := range strings.Split(answersMD, "\n") {
		t := strings.TrimSpace(rawLine)
		if t == "" {
			continue
		}
		if strings.HasPrefix(t, "#") || strings.HasPrefix(t, ">") ||
			strings.HasPrefix(t, "**Tag:**") || strings.HasPrefix(t, "**Source:**") ||
			(strings.HasPrefix(t, "_Length:") && strings.HasSuffix(t, "_")) ||
			t == "[NEEDS USER INPUT]" ||
			strings.HasPrefix(t, "No custom application questions detected") {
			continue
		}
		kept = append(kept, t)
	}
	return strings.Join(kept, "\n")
}

// SurgicalFixResumeHTML clears injected Layer 1/2 tells, never-claim bullets,
// and cross-attributed/ungrounded metric bullets by reverting only the affected
// data-kb-ref line back to its verified KB text (or stripping unfixable lines).
func SurgicalFixResumeHTML(ctx context.Context, resumeHTML string, kb domain.CompiledKB, hOpts humanize.Options) (string, int) {
	doc, err := html.Parse(strings.NewReader(resumeHTML))
	if err != nil {
		return resumeHTML, 0
	}
	bulletLookup := make(map[string]string)
	for _, e := range kb.Experiences {
		for _, b := range e.Bullets {
			bulletLookup["bullet:"+e.ID+":"+b.ID] = b.Text
		}
	}
	projectLookup := make(map[string]string)
	for _, p := range kb.Projects {
		if len(p.Bullets) > 0 {
			projectLookup["project:"+p.ID] = p.Bullets[0].Text
		}
	}
	for _, pp := range kb.ProudProjects {
		projectLookup["proud:"+pp.ID] = pp.Summary
	}

	hOpts.SanitizeUnicode = true
	hOpts.BannedPhrases = append(append([]string(nil), hOpts.BannedPhrases...), kb.WritingRules.BannedPhrases...)
	hOpts.VoiceProfile = kb.VoiceProfile

	fixes := 0
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.ElementNode && n.Data == "li" {
			ref := getAttr(n, "data-kb-ref")
			text := collectText(n)
			needsFix := false

			if len(VerifyNeverClaims(text, kb.NeverClaims, "resume.html")) > 0 {
				needsFix = true
			}
			if !needsFix && ref != "" {
				if errIssues := checkElementMetrics(ref, text, kb); len(errIssues) > 0 {
					needsFix = true
				}
			}
			if !needsFix {
				rep := humanize.Run(ctx, text, hOpts)
				if rep.CleanedText != text && rep.Fixes > 0 {
					replaceNodeText(n, rep.CleanedText)
					fixes += rep.Fixes
					return
				}
			}
			if needsFix {
				if orig, ok := bulletLookup[ref]; ok {
					rep := humanize.Run(ctx, orig, hOpts)
					replaceNodeText(n, rep.CleanedText)
					fixes++
					return
				}
				if n.Parent != nil {
					n.Parent.RemoveChild(n)
					fixes++
					return
				}
			}
		}
		if n.Type == html.ElementNode && n.Data == "article" {
			ref := getAttr(n, "data-kb-ref")
			if orig, ok := projectLookup[ref]; ok {
				for c := n.FirstChild; c != nil; c = c.NextSibling {
					if c.Type == html.ElementNode && c.Data == "p" {
						text := collectText(c)
						if len(VerifyNeverClaims(text, kb.NeverClaims, "resume.html")) > 0 || len(checkElementMetrics(ref, text, kb)) > 0 {
							rep := humanize.Run(ctx, orig, hOpts)
							replaceNodeText(c, rep.CleanedText)
							fixes++
						}
					}
				}
			}
		}
		for c := n.FirstChild; c != nil; {
			next := c.NextSibling
			walk(c)
			c = next
		}
	}
	walk(doc)

	// Run deterministic Layer 1/2 pass on remaining body text nodes (header/summary/skills)
	// without dispatching LLM calls per individual text node.
	textNodeOpts := hOpts
	textNodeOpts.Router = nil
	var fixText func(*html.Node)
	fixText = func(n *html.Node) {
		if n.Type == html.ElementNode && (n.Data == "style" || n.Data == "script") {
			return
		}
		if n.Type == html.TextNode {
			rep := humanize.Run(ctx, n.Data, textNodeOpts)
			if rep.Fixes > 0 && rep.CleanedText != strings.TrimSpace(n.Data) {
				leading := ""
				if strings.HasPrefix(n.Data, " ") {
					leading = " "
				}
				trailing := ""
				if strings.HasSuffix(n.Data, " ") {
					trailing = " "
				}
				n.Data = leading + rep.CleanedText + trailing
				fixes += rep.Fixes
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			fixText(c)
		}
	}
	fixText(doc)

	var out strings.Builder
	if err := html.Render(&out, doc); err != nil {
		return resumeHTML, 0
	}
	return out.String(), fixes
}

func replaceNodeText(n *html.Node, text string) {
	for c := n.FirstChild; c != nil; {
		next := c.NextSibling
		n.RemoveChild(c)
		c = next
	}
	n.AppendChild(&html.Node{Type: html.TextNode, Data: text})
}

func extractVisibleText(rawHTML string) string {
	doc, err := html.Parse(strings.NewReader(rawHTML))
	if err != nil {
		return rawHTML
	}
	var b strings.Builder
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.ElementNode && (n.Data == "style" || n.Data == "script" || n.Data == "head") {
			return
		}
		if n.Type == html.ElementNode {
			switch n.Data {
			case "p", "li", "h1", "h2", "h3", "div", "section", "article", "br":
				b.WriteByte('\n')
			}
		}
		if n.Type == html.TextNode {
			b.WriteString(n.Data)
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
		if n.Type == html.ElementNode {
			switch n.Data {
			case "p", "li", "h1", "h2", "h3":
				b.WriteByte('\n')
			}
		}
	}
	walk(doc)
	return strings.TrimSpace(b.String())
}

func hasLayoutTable(rawHTML string) bool {
	return strings.Contains(strings.ToLower(rawHTML), "<table")
}

func getAttr(n *html.Node, key string) string {
	for _, a := range n.Attr {
		if strings.EqualFold(a.Key, key) {
			return a.Val
		}
	}
	return ""
}

func collectText(n *html.Node) string {
	var b strings.Builder
	var walk func(*html.Node)
	walk = func(x *html.Node) {
		if x.Type == html.TextNode {
			b.WriteString(x.Data)
		}
		for c := x.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(n)
	return strings.TrimSpace(b.String())
}
