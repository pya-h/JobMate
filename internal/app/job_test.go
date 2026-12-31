package app_test

import (
	"bytes"
	"compress/zlib"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pya-h/JobMate/internal/app"
	"github.com/pya-h/JobMate/internal/compute"
	"github.com/pya-h/JobMate/internal/fetch"
	"github.com/pya-h/JobMate/internal/netguard"
)

func testHTTPClient() *http.Client {
	return netguard.NewHTTPClient(10*time.Second, netguard.Options{
		AllowLoopback: true,
		AllowPrivate:  true,
	})
}

type fakeEngine struct{}

func (fakeEngine) MeasurePrintHeight(_ context.Context, _ string, _ float64) (float64, float64, error) {
	return 950, 1122, nil
}
func (fakeEngine) RenderPDF(_ context.Context, _ string, _ float64) ([]byte, error) {
	return simpleResumePDF(), nil
}
func (fakeEngine) Close() error { return nil }

func simpleResumePDF() []byte {
	var buf bytes.Buffer
	buf.WriteString("%PDF-1.4\n")
	offsets := make([]int, 6)
	writeObj := func(id int, body string) {
		offsets[id] = buf.Len()
		fmt.Fprintf(&buf, "%d 0 obj\n%s\nendobj\n", id, body)
	}
	text := "Alex Doe Summary Skills Experience Selected Projects Education"
	var hexBuf strings.Builder
	for _, r := range text {
		fmt.Fprintf(&hexBuf, "%04X", uint16(r))
	}
	stream := fmt.Sprintf("BT /F1 11 Tf 40 760 Td <%s> Tj ET", hexBuf.String())
	cmap := "/CIDInit /ProcSet findresource begin\n12 dict begin\nbegincmap\n1 begincodespacerange\n<0000> <FFFF>\nendcodespacerange\n1 beginbfrange\n<0020> <007E> <0020>\nendbfrange\nendcmap\n"
	var zbuf bytes.Buffer
	zw := zlib.NewWriter(&zbuf)
	_, _ = zw.Write([]byte(cmap))
	_ = zw.Close()

	writeObj(1, "<< /Type /Catalog /Pages 2 0 R >>")
	writeObj(2, "<< /Type /Pages /Kids [3 0 R] /Count 1 >>")
	writeObj(3, "<< /Type /Page /Parent 2 0 R /MediaBox [0 0 595 842] /Resources << /Font << /F1 4 0 R >> >> /Contents 5 0 R >>")
	offsets[4] = buf.Len()
	fmt.Fprintf(&buf, "4 0 obj\n<< /Type /Font /Subtype /Type0 /BaseFont /Helvetica /Encoding /Identity-H /ToUnicode 6 0 R >>\nendobj\n")
	writeObj(5, fmt.Sprintf("<< /Length %d >>\nstream\n%s\nendstream", len(stream), stream))
	offsets = append(offsets, buf.Len())
	fmt.Fprintf(&buf, "6 0 obj\n<< /Filter /FlateDecode /Length %d >>\nstream\n", zbuf.Len())
	buf.Write(zbuf.Bytes())
	buf.WriteString("\nendstream\nendobj\n")

	xref := buf.Len()
	fmt.Fprintf(&buf, "xref\n0 %d\n0000000000 65535 f \n", len(offsets))
	for i := 1; i < len(offsets); i++ {
		fmt.Fprintf(&buf, "%010d 00000 n \n", offsets[i])
	}
	fmt.Fprintf(&buf, "trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", len(offsets), xref)
	return buf.Bytes()
}

func TestProcessJobURLAndAuditEndToEnd(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"id": 1001,
			"title": "Senior Go Engineer",
			"company_name": "Acme Cloud",
			"location": {"name": "Remote"},
			"content": "&lt;h2&gt;Requirements&lt;/h2&gt;&lt;ul&gt;&lt;li&gt;Production Go and PostgreSQL&lt;/li&gt;&lt;/ul&gt;"
		}`))
	}))
	defer srv.Close()

	root := t.TempDir()
	svc := app.NewService(app.Options{
		WorkspacesRoot:     root,
		Seams:              app.ComputeSeams{KBChunkParser: compute.NewKBChunkParser()},
		Getenv:             func(string) string { return "" },
		DisableAIProviders: true,
		DisableWebSearch:   true,
	})
	defer svc.Close()
	if _, err := svc.InitWorkspace(context.Background(), "dev"); err != nil {
		t.Fatalf("InitWorkspace: %v", err)
	}
	kbDir := filepath.Join(root, "dev", "kb")
	profile := `## Identity
- Full name: Alex Doe
- Email: alex@example.test
- Residence country: Remote
- Notice period: 2 weeks

## Skills
- Go | Languages | production | 4
- PostgreSQL | Data | production | 4

## Experience
### Senior Backend Engineer @ Beta Labs (2024-01 - Present)
- Built high-throughput Go APIs with PostgreSQL pooling cutting p99 latency by 42%.
- Automated integration testing in CI/CD pipelines.

## Education
- State University | BSc | Computer Science | 2018-09 | 2022-06

## Never claim
- Kubernetes | no production Kubernetes | hard
`
	if err := os.WriteFile(filepath.Join(kbDir, "profile.md"), []byte(profile), 0o600); err != nil {
		t.Fatal(err)
	}

	res, err := svc.ProcessJobURL(context.Background(), "dev", srv.URL, app.JobOptions{
		OfflineLinks:      true,
		DeterministicOnly: true,
		Fetcher:           fetch.NewFetcher(fetch.Options{Now: func() time.Time { return time.Date(2026, 12, 27, 0, 0, 0, 0, time.UTC) }, HTTPClient: testHTTPClient()}),
		FormHTTPClient:    testHTTPClient(),
		PrintEngine:       fakeEngine{},
		Now:               func() time.Time { return time.Date(2026, 12, 27, 0, 0, 0, 0, time.UTC) },
	})
	if err != nil {
		t.Fatalf("ProcessJobURL: %v", err)
	}
	if !res.QAPassed || !res.PDFRendered || res.PDFPages != 1 || !res.PDFReadingOrder {
		t.Fatalf("unexpected job result: %+v", res)
	}
	for _, fn := range []string{"resume.html", "resume.pdf", "cover-letter.html", "cover-letter.txt", "cover-letter.pdf", "application-answers.md", "notes.md", "handoff.json"} {
		if _, err := os.Stat(filepath.Join(res.BundleDir, fn)); err != nil {
			t.Fatalf("missing bundle file %s: %v", fn, err)
		}
	}

	aud, err := svc.AuditDeliverable(context.Background(), "dev", res.Slug, app.AuditOptions{OfflineLinks: true})
	if err != nil {
		t.Fatalf("AuditDeliverable: %v", err)
	}
	if !aud.Passed || aud.ATSScore.Total < 80 {
		t.Fatalf("unexpected audit result: %+v", aud)
	}

	// Inject AI tell and verify audit catches it.
	rhPath := filepath.Join(res.BundleDir, "resume.html")
	orig, _ := os.ReadFile(rhPath)
	mutated := strings.Replace(string(orig), "Automated integration testing", "Used Kubernetes\u200B — leverage integration testing", 1)
	if err := os.WriteFile(rhPath, []byte(mutated), 0o600); err != nil {
		t.Fatal(err)
	}
	audBad, err := svc.AuditDeliverable(context.Background(), "dev", res.Slug, app.AuditOptions{OfflineLinks: true})
	if err != nil {
		t.Fatalf("AuditDeliverable mutated: %v", err)
	}
	if audBad.Passed {
		t.Fatal("expected mutated bundle to fail audit")
	}
}

func TestProcessJobURLSnowballsATSCapturesFormAndReturnsProvenance(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/job":
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte(`<html><head><script type="application/ld+json">{
				"@type":"JobPosting",
				"title":"Backend Go Engineer",
				"hiringOrganization":{"name":"Snowball Inc"},
				"description":"Build Go APIs. Also check https://boards.greenhouse.io/snowball/jobs/12345"
			}</script></head><body><form><label for="why">Why do you want to join?</label><textarea id="why" name="why" required></textarea><label for="email">Email</label><input id="email" name="email" type="email" required></form></body></html>`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	root := t.TempDir()
	svc := app.NewService(app.Options{
		WorkspacesRoot:     root,
		Seams:              app.ComputeSeams{KBChunkParser: compute.NewKBChunkParser()},
		Getenv:             func(string) string { return "" },
		DisableAIProviders: true,
		DisableWebSearch:   true,
	})
	defer svc.Close()
	if _, err := svc.InitWorkspace(context.Background(), "snow"); err != nil {
		t.Fatalf("InitWorkspace: %v", err)
	}
	kbDir := filepath.Join(root, "snow", "kb")
	profile := `## Identity
- Full name: Alex Doe
- Email: alex@example.test

## Skills
- Go | Languages | production | 4

## Experience
### Senior Backend Engineer @ Beta Labs (2024-01 - Present)
- Built Go APIs serving 10k rps.

## Answer bank
### Why do you want to join?
I build dependable Go backends.
`
	if err := os.WriteFile(filepath.Join(kbDir, "profile.md"), []byte(profile), 0o600); err != nil {
		t.Fatal(err)
	}

	res, err := svc.ProcessJobURL(context.Background(), "snow", srv.URL+"/job", app.JobOptions{
		OfflineLinks:      true,
		DeterministicOnly: true,
		Fetcher:           fetch.NewFetcher(fetch.Options{Now: func() time.Time { return time.Date(2026, 12, 27, 0, 0, 0, 0, time.UTC) }, HTTPClient: testHTTPClient()}),
		FormHTTPClient:    testHTTPClient(),
		Now:               func() time.Time { return time.Date(2026, 12, 27, 0, 0, 0, 0, time.UTC) },
	})
	if err != nil {
		t.Fatalf("ProcessJobURL: %v", err)
	}
	if res.SnowballAdded == 0 {
		t.Fatalf("expected ATS board snowballed from JD, got %+v", res)
	}
	if res.FormFieldsCount < 2 {
		t.Fatalf("expected captured form fields >= 2, got %d", res.FormFieldsCount)
	}

	aud, err := svc.AuditDeliverable(context.Background(), "snow", res.Slug, app.AuditOptions{OfflineLinks: true})
	if err != nil {
		t.Fatalf("AuditDeliverable: %v", err)
	}
	if len(aud.Provenance) == 0 {
		t.Fatalf("expected AuditDeliverable to include line-level provenance, got %+v", aud)
	}
}
