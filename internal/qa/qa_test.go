package qa_test

import (
	"bytes"
	"compress/zlib"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/pya-h/JobMate/internal/config"
	"github.com/pya-h/JobMate/internal/deliver/humanize"
	"github.com/pya-h/JobMate/internal/domain"
	"github.com/pya-h/JobMate/internal/qa"
	"github.com/pya-h/JobMate/internal/testkit"
)

func TestMain(m *testing.M) {
	testkit.VerifyNoLeaks(m)
}

func qaKB() domain.CompiledKB {
	return domain.CompiledKB{
		Identity: domain.Identity{FullName: "Alex Doe", Email: "alex@example.test"},
		Experiences: []domain.Experience{
			{
				ID:        "exp-a",
				RoleTitle: "Backend Engineer",
				Company:   "Alpha Corp",
				Bullets: []domain.BulletFact{
					{ID: "a1", Text: "Cut API latency by 42% using PostgreSQL connection pooling."},
				},
			},
			{
				ID:        "exp-b",
				RoleTitle: "Junior Developer",
				Company:   "Beta LLC",
				Bullets: []domain.BulletFact{
					{ID: "b1", Text: "Maintained cron workers and integration tests."},
				},
			},
		},
		VerifiedMetrics: []domain.VerifiedMetric{
			{ID: "m1", EntityID: "exp-a", Value: "42", Unit: "%"},
		},
		NeverClaims: []domain.NeverClaim{
			{ID: "nc-k8s", PatternOrConcept: "Kubernetes", Reason: "no production K8s", Severity: "hard"},
		},
	}
}

func TestVerifyBundleCatchesAllFiveAndSurgicalFixClears(t *testing.T) {
	kb := qaKB()
	dirtyHTML := `<!DOCTYPE html><html><body><main>
	<h1>Alex Doe</h1>
	<h2>Summary</h2><p>Go and PostgreSQL engineer.</p>
	<h2>Skills</h2><p>Go (Golang), PostgreSQL (Postgres)</p>
	<h2>Experience</h2>
	<article data-kb-ref="exp:exp-a"><ul>
	  <li data-kb-ref="bullet:exp-a:a1">Cut API latency by 42% using PostgreSQL pooling.</li>
	</ul></article>
	<article data-kb-ref="exp:exp-b"><ul>
	  <li data-kb-ref="bullet:exp-b:b1">Used Kubernetes` + "\u200B" + ` — leverage 42% speedups on cron workers.</li>
	</ul></article>
	<h2>Education</h2><p>BSc CS</p>
	</main></body></html>`

	job := domain.NormalizedJob{
		Title:          "Backend Engineer",
		Company:        "Gamma Inc",
		RequiredSkills: []string{"Go", "PostgreSQL"},
	}

	res := qa.VerifyBundle(context.Background(), qa.BundleInput{
		KB:              kb,
		Job:             job,
		Config:          config.Default(),
		ResumeHTML:      dirtyHTML,
		MatchedKeywords: []string{"Go (Golang)", "PostgreSQL (Postgres)"},
		OtherCompanies:  []string{"ZetaCorp"},
		OfflineLinks:    true,
		HumanizerOpts:   humanize.Options{SanitizeUnicode: true},
	})
	if res.Passed {
		t.Fatal("expected dirty resume to fail QA")
	}

	codes := make(map[string]bool)
	for _, iss := range res.Issues {
		codes[iss.Code] = true
	}
	for _, want := range []string{"NEVER_CLAIM", "WRONG_ROLE_METRIC", "HUMANIZER_INVISIBLE_UNICODE", "HUMANIZER_EM_DASH"} {
		if !codes[want] {
			t.Fatalf("expected QA code %s, got issues: %+v", want, res.Issues)
		}
	}

	fixedHTML, fixes := qa.SurgicalFixResumeHTML(context.Background(), dirtyHTML, kb, humanize.Options{SanitizeUnicode: true})
	if fixes == 0 {
		t.Fatal("expected surgical fix to modify dirty line")
	}
	res2 := qa.VerifyBundle(context.Background(), qa.BundleInput{
		KB:              kb,
		Job:             job,
		Config:          config.Default(),
		ResumeHTML:      fixedHTML,
		MatchedKeywords: []string{"Go (Golang)", "PostgreSQL (Postgres)"},
		OfflineLinks:    true,
		HumanizerOpts:   humanize.Options{SanitizeUnicode: true},
	})
	if !res2.Passed {
		t.Fatalf("expected surgical fix to clear all errors, remaining: %+v", res2.Issues)
	}
	if res2.ATSScore.Total < 80 {
		t.Fatalf("expected strong ATS score after fix, got %+v", res2.ATSScore)
	}
}

func TestCompanyLeakAndGraphemeLimits(t *testing.T) {
	kb := qaKB()
	leaks := qa.VerifyNoCompanyLeaks("Excited to join ZetaCorp for backend work.", "Gamma Inc", kb, []string{"ZetaCorp", "Alpha Corp"})
	if len(leaks) != 1 || leaks[0].Snippet != "ZetaCorp" {
		t.Fatalf("expected ZetaCorp leak only (Alpha Corp is user employer), got %+v", leaks)
	}
	// Multi-codepoint family emoji counts as 1 grapheme cluster.
	lim := qa.CheckLimits("answers.md", "bio", "👨‍👩‍👧‍👦 ok", 4, 2)
	if len(lim) != 0 {
		t.Fatalf("expected grapheme count 4 to pass limit 4, got %+v", lim)
	}
	lim2 := qa.CheckLimits("answers.md", "bio", "👨‍👩‍👧‍👦 ok!", 4, 2)
	if len(lim2) != 1 || lim2[0].Code != "MAX_CHARS_EXCEEDED" {
		t.Fatalf("expected MAX_CHARS_EXCEEDED, got %+v", lim2)
	}
}

func TestCheckLinksAsyncAndAuthHostSkip(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/ok" {
			w.WriteHeader(http.StatusOK)
			return
		}
		if r.URL.Path == "/nohead" && r.Method == http.MethodHead {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		if r.URL.Path == "/nohead" && r.Method == http.MethodGet {
			w.WriteHeader(http.StatusPartialContent)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	statuses := qa.CheckLinksAsync(context.Background(), []string{
		srv.URL + "/ok",
		srv.URL + "/nohead",
		srv.URL + "/missing",
		"https://www.linkedin.com/in/example",
	}, srv.Client())

	if statuses[0].Status != qa.LinkOK || statuses[1].Status != qa.LinkOK {
		t.Fatalf("expected ok and nohead fallback to pass: %+v", statuses)
	}
	if statuses[2].Status != qa.LinkBroken {
		t.Fatalf("expected missing link broken: %+v", statuses[2])
	}
	if statuses[3].Status != qa.LinkSkippedAuthHost {
		t.Fatalf("expected linkedin skipped: %+v", statuses[3])
	}
}

// buildMinimalPDF creates a valid 1- or 2-page PDF with either standard literal
// strings or a Flate-compressed CIDFont /ToUnicode CMap stream.
func buildMinimalPDF(pages []string, useCMap bool) []byte {
	var buf bytes.Buffer
	buf.WriteString("%PDF-1.4\n")
	offsets := make([]int, 1)
	addObj := func(id int, body string) {
		for len(offsets) <= id {
			offsets = append(offsets, 0)
		}
		offsets[id] = buf.Len()
		fmt.Fprintf(&buf, "%d 0 obj\n%s\nendobj\n", id, body)
	}

	addObj(1, "<< /Type /Catalog /Pages 2 0 R >>")

	// Allocate IDs: 2=Pages, 3=Font, (optional 4=ToUnicode), then pairs of (Page, Content).
	fontObj := 3
	cmapObj := 0
	nextID := 4
	if useCMap {
		cmapObj = 4
		nextID = 5
	}
	pageIDs := make([]int, 0, len(pages))
	for _, txt := range pages {
		pageID := nextID
		contentID := nextID + 1
		nextID += 2
		pageIDs = append(pageIDs, pageID)

		var stream string
		if useCMap {
			var hexBuf strings.Builder
			for _, r := range txt {
				fmt.Fprintf(&hexBuf, "%04X", uint16(r))
			}
			stream = fmt.Sprintf("BT /F1 12 Tf 40 760 Td <%s> Tj ET", hexBuf.String())
		} else {
			stream = fmt.Sprintf("BT /F1 12 Tf 40 760 Td (%s) Tj ET", txt)
		}
		addObj(contentID, fmt.Sprintf("<< /Length %d >>\nstream\n%s\nendstream", len(stream), stream))
		addObj(pageID, fmt.Sprintf("<< /Type /Page /Parent 2 0 R /MediaBox [0 0 595 842] /Resources << /Font << /F1 %d 0 R >> >> /Contents %d 0 R >>", fontObj, contentID))
	}

	var kids strings.Builder
	for _, pid := range pageIDs {
		fmt.Fprintf(&kids, "%d 0 R ", pid)
	}
	addObj(2, fmt.Sprintf("<< /Type /Pages /Kids [%s] /Count %d >>", strings.TrimSpace(kids.String()), len(pageIDs)))

	if useCMap {
		var cmap strings.Builder
		cmap.WriteString("/CIDInit /ProcSet findresource begin\n12 dict begin\nbegincmap\n1 begincodespacerange\n<0000> <FFFF>\nendcodespacerange\n1 beginbfrange\n<0020> <007E> <0020>\nendbfrange\nendcmap\n")
		var zbuf bytes.Buffer
		zw := zlib.NewWriter(&zbuf)
		_, _ = zw.Write([]byte(cmap.String()))
		_ = zw.Close()
		offsets = append(offsets, 0)
		offsets[cmapObj] = buf.Len()
		fmt.Fprintf(&buf, "%d 0 obj\n<< /Filter /FlateDecode /Length %d >>\nstream\n", cmapObj, zbuf.Len())
		buf.Write(zbuf.Bytes())
		buf.WriteString("\nendstream\nendobj\n")
		addObj(fontObj, fmt.Sprintf("<< /Type /Font /Subtype /Type0 /BaseFont /Helvetica /Encoding /Identity-H /ToUnicode %d 0 R >>", cmapObj))
	} else {
		addObj(fontObj, "<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>")
	}

	xrefPos := buf.Len()
	fmt.Fprintf(&buf, "xref\n0 %d\n", len(offsets))
	buf.WriteString("0000000000 65535 f \n")
	for i := 1; i < len(offsets); i++ {
		fmt.Fprintf(&buf, "%010d 00000 n \n", offsets[i])
	}
	fmt.Fprintf(&buf, "trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", len(offsets), xrefPos)
	return buf.Bytes()
}

func TestVerifyPDFReadingOrderAndToUnicodeCMap(t *testing.T) {
	good := buildMinimalPDF([]string{"Alex Doe Summary Skills Experience Selected Projects Education"}, true)
	ver := qa.VerifyPDF(context.Background(), good, 1, "Alex Doe")
	if !ver.Valid || ver.PageCount != 1 || !ver.HasTextLayer || !ver.ReadingOrderOK {
		t.Fatalf("expected valid 1-page CMap PDF, got %+v", ver)
	}

	outOfOrder := buildMinimalPDF([]string{"Alex Doe Education Experience Skills Summary"}, false)
	verBad := qa.VerifyPDF(context.Background(), outOfOrder, 1, "Alex Doe")
	if verBad.ReadingOrderOK {
		t.Fatalf("expected out-of-order headings failure, got %+v", verBad)
	}

	twoPage := buildMinimalPDF([]string{"Alex Doe Summary Skills Experience", "Education details here"}, false)
	verOverflow := qa.VerifyPDF(context.Background(), twoPage, 1, "Alex Doe")
	if verOverflow.PageCount != 2 || len(verOverflow.Issues) == 0 {
		t.Fatalf("expected 2-page overflow issue, got %+v", verOverflow)
	}
}

func TestVerifyPDFHandlesCMapArrayRangeAndTJKerning(t *testing.T) {
	// Build a single-page PDF using codespace <0000><FFFF>, bfchar, array bfrange,
	// and negative TJ kerning adjustments instead of explicit space glyphs.
	var buf bytes.Buffer
	buf.WriteString("%PDF-1.4\n")
	offsets := make([]int, 7)
	addObj := func(id int, body string) {
		offsets[id] = buf.Len()
		fmt.Fprintf(&buf, "%d 0 obj\n%s\nendobj\n", id, body)
	}
	cmap := "/CIDInit /ProcSet findresource begin\n12 dict begin\nbegincmap\n" +
		"1 begincodespacerange\n<0000> <FFFF>\nendcodespacerange\n" +
		"2 beginbfchar\n<0001> <0041>\n<0002> <006C>\nendbfchar\n" +
		"1 beginbfrange\n<0003> <0004> [<0065> <0078>]\nendbfrange\n" +
		"1 beginbfrange\n<0020> <007E> <0020>\nendbfrange\n" +
		"endcmap\n"
	var zbuf bytes.Buffer
	zw := zlib.NewWriter(&zbuf)
	_, _ = zw.Write([]byte(cmap))
	_ = zw.Close()

	stream := "BT /F1 11 Tf 40 760 Td [<0001000200030004> -220 <0044006F0065> -220 <00530075006D006D006100720079> -220 <0053006B0069006C006C0073> -220 <0045007800700065007200690065006E00630065> -220 <0045006400750063006100740069006F006E>] TJ ET"
	addObj(1, "<< /Type /Catalog /Pages 2 0 R >>")
	addObj(2, "<< /Type /Pages /Kids [3 0 R] /Count 1 >>")
	addObj(3, "<< /Type /Page /Parent 2 0 R /MediaBox [0 0 595 842] /Resources << /Font << /F1 4 0 R >> >> /Contents 5 0 R >>")
	addObj(4, "<< /Type /Font /Subtype /Type0 /BaseFont /Helvetica /Encoding /Identity-H /ToUnicode 6 0 R >>")
	addObj(5, fmt.Sprintf("<< /Length %d >>\nstream\n%s\nendstream", len(stream), stream))
	offsets[6] = buf.Len()
	fmt.Fprintf(&buf, "6 0 obj\n<< /Filter /FlateDecode /Length %d >>\nstream\n", zbuf.Len())
	buf.Write(zbuf.Bytes())
	buf.WriteString("\nendstream\nendobj\n")

	xref := buf.Len()
	fmt.Fprintf(&buf, "xref\n0 %d\n0000000000 65535 f \n", len(offsets))
	for i := 1; i < len(offsets); i++ {
		fmt.Fprintf(&buf, "%010d 00000 n \n", offsets[i])
	}
	fmt.Fprintf(&buf, "trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", len(offsets), xref)

	ver := qa.VerifyPDF(context.Background(), buf.Bytes(), 1, "Alex Doe")
	if !ver.Valid || !ver.HasTextLayer || !ver.ReadingOrderOK {
		t.Fatalf("expected valid CMap+TJ PDF, got %+v (text=%q)", ver, ver.ExtractedText)
	}
	if !strings.Contains(ver.ExtractedText, "Alex Doe Summary Skills Experience Education") {
		t.Fatalf("expected TJ kerning spaces between words, got %q", ver.ExtractedText)
	}
}

type fakePrintEngine struct {
	measureFn func(scale float64) (float64, float64)
	renderFn  func(scale float64) []byte
}

func (f *fakePrintEngine) MeasurePrintHeight(_ context.Context, _ string, scale float64) (float64, float64, error) {
	c, p := f.measureFn(scale)
	return c, p, nil
}
func (f *fakePrintEngine) RenderPDF(_ context.Context, _ string, scale float64) ([]byte, error) {
	return f.renderFn(scale), nil
}
func (f *fakePrintEngine) Close() error { return nil }

func TestBalanceAndRenderPDFBinarySearch(t *testing.T) {
	eng := &fakePrintEngine{
		measureFn: func(scale float64) (float64, float64) {
			return 1180 * scale, 1122
		},
		renderFn: func(scale float64) []byte {
			return buildMinimalPDF([]string{"Alex Doe Summary Skills Experience Education"}, false)
		},
	}
	res, err := qa.BalanceAndRenderPDF(
		context.Background(),
		eng,
		config.Default().Resume,
		"Alex Doe",
		func(scale float64) (string, error) {
			return fmt.Sprintf("<main style='--scale:%.3f'></main>", scale), nil
		},
		nil,
	)
	if err != nil {
		t.Fatalf("BalanceAndRenderPDF: %v", err)
	}
	if res.Passes < 2 || res.ScaleUsed >= 1.0 {
		t.Fatalf("expected binary search downscale, got passes=%d scale=%.3f", res.Passes, res.ScaleUsed)
	}
	if res.VerifyInfo.PageCount != 1 {
		t.Fatalf("expected 1-page PDF, got %+v", res.VerifyInfo)
	}
}

func FuzzVerifyResumeHTML(f *testing.F) {
	f.Add(`<html><body><li data-kb-ref="bullet:exp-a:a1">Improved latency by 42%.</li></body></html>`)
	f.Add(`<table/>`)
	f.Add("")
	f.Fuzz(func(t *testing.T, s string) {
		if len(s) > 16*1024 {
			t.Skip()
		}
		_, _ = qa.VerifyMetricProvenance(s, qaKB())
		_ = qa.VerifyNeverClaims(s, qaKB().NeverClaims, "resume.html")
	})
}

func TestAnswersEmployerQuestionIgnoredAndProvenanceMapping(t *testing.T) {
	kb := qaKB()
	kb.Experiences[0].Bullets[0].Provenance = domain.Provenance{File: "profile.md", LineStart: 12, LineEnd: 12}

	cleanResume := `<!DOCTYPE html><html><body><main>
	<h1>Alex Doe</h1>
	<h2>Summary</h2><p>Go backend engineer.</p>
	<h2>Skills</h2><p>Go (Golang)</p>
	<h2>Experience</h2>
	<article data-kb-ref="exp:exp-a"><ul>
	  <li data-kb-ref="bullet:exp-a:a1">Cut API latency by 42% using PostgreSQL pooling.</li>
	</ul></article>
	<h2>Education</h2><p>BSc CS</p>
	</main></body></html>`

	answersCleanBody := `# Application Answers — Gamma Inc

## Why are you passionate about ZetaCorp — and our mission?
- **Recommended Answer:**
  I build reliable Go backend APIs and want to contribute to Gamma Inc.
`
	res := qa.VerifyBundle(context.Background(), qa.BundleInput{
		KB:              kb,
		Job:             domain.NormalizedJob{Title: "Go Engineer", Company: "Gamma Inc", RequiredSkills: []string{"Go"}},
		Config:          config.Default(),
		ResumeHTML:      cleanResume,
		AnswersMD:       answersCleanBody,
		MatchedKeywords: []string{"Go (Golang)"},
		OtherCompanies:  []string{"ZetaCorp"},
		OfflineLinks:    true,
		HumanizerOpts:   humanize.Options{SanitizeUnicode: true},
	})
	if !res.Passed {
		t.Fatalf("employer question heading must not trigger false QA failures, got issues: %+v", res.Issues)
	}
	foundProv := false
	for _, pe := range res.Provenance {
		if pe.KBRef == "bullet:exp-a:a1" && pe.Verified && pe.SourceFile == "profile.md" && pe.LineStart == 12 {
			foundProv = true
		}
	}
	if !foundProv {
		t.Fatalf("expected verified bullet provenance entry, got %+v", res.Provenance)
	}

	// Candidate answer body containing a leak MUST still fail QA.
	answersLeakyBody := `# Application Answers — Gamma Inc

## Why do you want this role?
- **Recommended Answer:**
  I am excited to join ZetaCorp for backend engineering.
`
	resBad := qa.VerifyBundle(context.Background(), qa.BundleInput{
		KB:             kb,
		Job:            domain.NormalizedJob{Title: "Go Engineer", Company: "Gamma Inc"},
		Config:         config.Default(),
		ResumeHTML:     cleanResume,
		AnswersMD:      answersLeakyBody,
		OtherCompanies: []string{"ZetaCorp"},
		OfflineLinks:   true,
		HumanizerOpts:  humanize.Options{SanitizeUnicode: true},
	})
	if resBad.Passed {
		t.Fatal("expected leak in candidate answer body to fail QA")
	}
}
