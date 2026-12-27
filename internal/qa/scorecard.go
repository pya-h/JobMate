package qa

import (
	"fmt"
	"strings"

	"github.com/pya-h/JobMate/internal/compute"
	"github.com/pya-h/JobMate/internal/domain"
)

type ATSScorecard struct {
	Total            int      `json:"total"`
	SelectableText   int      `json:"selectable_text"`   // out of 20
	ReadingOrder     int      `json:"reading_order"`     // out of 20
	HeadingsHygiene  int      `json:"headings_hygiene"`  // out of 15
	KeywordCoverage  int      `json:"keyword_coverage"`  // out of 30
	ProvenanceSafety int      `json:"provenance_safety"` // out of 15
	Details          []string `json:"details,omitempty"`
}

type ScorecardInput struct {
	ResumeHTML      string
	ResumeText      string
	Job             domain.NormalizedJob
	MatchedKeywords []string
	PDF             PDFVerification
	Issues          []Issue
	Links           []LinkStatus
	HasPDF          bool
}

// ComputeATSScorecard scores resume parseability, heading hygiene, honest JD
// keyword coverage, and claim/humanizer safety on a deterministic 0-100 scale.
func ComputeATSScorecard(in ScorecardInput) ATSScorecard {
	var sc ATSScorecard
	lowerText := strings.ToLower(in.ResumeText)

	// 1. Selectable text & encoding (20)
	if in.HasPDF {
		if in.PDF.HasTextLayer && !in.PDF.HasGarbledText {
			sc.SelectableText = 20
			sc.Details = append(sc.Details, "Selectable text & encoding: 20/20 (clean UTF-8 text layer)")
		} else if in.PDF.HasTextLayer {
			sc.SelectableText = 10
			sc.Details = append(sc.Details, "Selectable text & encoding: 10/20 (garbled characters detected)")
		} else {
			sc.Details = append(sc.Details, "Selectable text & encoding: 0/20 (no selectable text layer)")
		}
	} else {
		if len(strings.Fields(in.ResumeText)) >= 30 {
			sc.SelectableText = 18
			sc.Details = append(sc.Details, "Selectable text & encoding: 18/20 (HTML verified; PDF not rendered)")
		}
	}

	// 2. Reading order & single-column layout (20)
	singleCol := !hasLayoutTable(in.ResumeHTML)
	switch {
	case in.HasPDF && in.PDF.ReadingOrderOK && singleCol:
		sc.ReadingOrder = 20
		sc.Details = append(sc.Details, "Reading order & layout: 20/20 (single-column, monotonic PDF heading order)")
	case !in.HasPDF && singleCol:
		sc.ReadingOrder = 16
		sc.Details = append(sc.Details, "Reading order & layout: 16/20 (single-column HTML; PDF not rendered)")
	case singleCol:
		sc.ReadingOrder = 8
		sc.Details = append(sc.Details, "Reading order & layout: 8/20 (PDF heading order warning)")
	default:
		sc.Details = append(sc.Details, "Reading order & layout: 0/20 (layout table detected)")
	}

	// 3. Standard headings & date/CV hygiene (15)
	headingHits := 0
	lowerHTML := strings.ToLower(in.ResumeHTML)
	for _, h := range []string{"summary", "skills", "experience", "education"} {
		if strings.Contains(lowerHTML, ">"+h+"<") || hasStandaloneHeadingLine(lowerText, h) {
			headingHits++
		}
	}
	sc.HeadingsHygiene = headingHits * 3
	if !presentTokenRE.MatchString(in.ResumeText) && !salaryCVRE.MatchString(in.ResumeText) {
		sc.HeadingsHygiene += 3
	}
	if sc.HeadingsHygiene > 15 {
		sc.HeadingsHygiene = 15
	}
	sc.Details = append(sc.Details, fmt.Sprintf("Headings & CV hygiene: %d/15 (%d/4 core sections)", sc.HeadingsHygiene, headingHits))

	// 4. Honest JD keyword & dual-form coverage (30) using word-boundary lexicon matching.
	if len(in.Job.RequiredSkills) == 0 {
		if len(in.MatchedKeywords) > 0 {
			sc.KeywordCoverage = 26
		} else {
			sc.KeywordCoverage = 20
		}
		sc.Details = append(sc.Details, fmt.Sprintf("JD keyword coverage: %d/30 (no explicit required_skills list; %d dual-form matches)", sc.KeywordCoverage, len(in.MatchedKeywords)))
	} else {
		lex := compute.DefaultLexiconBundle(in.Job.RequiredSkills...)
		foundSkills := make(map[string]bool)
		for _, sk := range lex.ExtractSkills(in.ResumeText) {
			foundSkills[strings.ToLower(sk)] = true
		}
		hits := 0
		for _, req := range in.Job.RequiredSkills {
			r := strings.ToLower(strings.TrimSpace(req))
			if r != "" && foundSkills[r] {
				hits++
			}
		}
		ratio := float64(hits) / float64(len(in.Job.RequiredSkills))
		sc.KeywordCoverage = int(ratio * 30.0)
		if sc.KeywordCoverage > 30 {
			sc.KeywordCoverage = 30
		}
		sc.Details = append(sc.Details, fmt.Sprintf("JD keyword coverage: %d/30 (%d/%d honest required-skill matches)", sc.KeywordCoverage, hits, len(in.Job.RequiredSkills)))
	}

	// 5. Provenance, honesty, humanizer & links (15)
	safety := 15
	for _, iss := range in.Issues {
		switch iss.Code {
		case "NEVER_CLAIM", "WRONG_ROLE_METRIC", "UNGROUNDED_METRIC", "CROSS_COMPANY_LEAK":
			safety -= 5
		case "BROKEN_LINK":
			safety -= 2
		default:
			if strings.HasPrefix(iss.Code, "HUMANIZER_") && iss.Sev == SeverityError {
				safety -= 2
			}
		}
	}
	if safety < 0 {
		safety = 0
	}
	sc.ProvenanceSafety = safety
	sc.Details = append(sc.Details, fmt.Sprintf("Provenance, humanizer & links: %d/15", sc.ProvenanceSafety))

	sc.Total = sc.SelectableText + sc.ReadingOrder + sc.HeadingsHygiene + sc.KeywordCoverage + sc.ProvenanceSafety
	if sc.Total > 100 {
		sc.Total = 100
	}
	return sc
}

func hasStandaloneHeadingLine(lowerText, heading string) bool {
	for _, ln := range strings.Split(lowerText, "\n") {
		if strings.TrimSpace(ln) == heading {
			return true
		}
	}
	return false
}
