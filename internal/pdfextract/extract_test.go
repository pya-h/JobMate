package pdfextract

import (
	"bytes"
	"compress/zlib"
	"context"
	"fmt"
	"strings"
	"testing"
)

func buildTestPDF(lines []string) []byte {
	var buf bytes.Buffer
	buf.WriteString("%PDF-1.4\n")
	offsets := make([]int, 7)
	writeObj := func(id int, body string) {
		offsets[id] = buf.Len()
		fmt.Fprintf(&buf, "%d 0 obj\n%s\nendobj\n", id, body)
	}
	var stream strings.Builder
	for i, line := range lines {
		var hexBuf strings.Builder
		for _, r := range line {
			fmt.Fprintf(&hexBuf, "%04X", uint16(r))
		}
		fmt.Fprintf(&stream, "BT /F1 11 Tf 40 %d Td <%s> Tj ET\n", 760-i*16, hexBuf.String())
	}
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
	s := stream.String()
	writeObj(5, fmt.Sprintf("<< /Length %d >>\nstream\n%s\nendstream", len(s), s))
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
	return buf.Bytes()
}

func TestExtractCMapAndHeaderCheck(t *testing.T) {
	if IsPDFHeader([]byte("not a pdf")) {
		t.Fatal("expected non-PDF header rejection")
	}
	data := buildTestPDF([]string{"## Identity", "Full Name: Jordan Test", "Email: jordan@example.test"})
	if !IsPDFHeader(data) {
		t.Fatal("expected valid PDF header")
	}
	res, err := Extract(context.Background(), data)
	if err != nil {
		t.Fatalf("Extract failed: %v", err)
	}
	if !res.Valid || res.PageCount != 1 || res.HasGarbledText {
		t.Fatalf("unexpected result metadata: %+v", res)
	}
	for _, want := range []string{"## Identity", "Jordan Test", "jordan@example.test"} {
		if !strings.Contains(res.Text, want) {
			t.Fatalf("expected %q in extracted text, got %q", want, res.Text)
		}
	}
}
