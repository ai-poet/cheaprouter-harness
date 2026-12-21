package core

import (
	"bytes"
	"compress/zlib"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
)

func fixtureFlatePDF(t *testing.T, stream string) []byte {
	t.Helper()
	var compressed bytes.Buffer
	zw := zlib.NewWriter(&compressed)
	if _, err := zw.Write([]byte(stream)); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	raw := compressed.Bytes()
	var buf bytes.Buffer
	buf.WriteString("%PDF-1.4\n")
	objs := []string{
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		"<< /Type /Page /Parent 2 0 R /Contents 4 0 R >>",
		fmt.Sprintf("<< /Length %d /Filter /FlateDecode >>\nstream\n%s\nendstream", len(raw), string(raw)),
	}
	offsets := make([]int, len(objs)+1)
	for i, body := range objs {
		offsets[i+1] = buf.Len()
		fmt.Fprintf(&buf, "%d 0 obj\n%s\nendobj\n", i+1, body)
	}
	xref := buf.Len()
	fmt.Fprintf(&buf, "xref\n0 %d\n0000000000 65535 f \n", len(objs)+1)
	for i := 1; i <= len(objs); i++ {
		fmt.Fprintf(&buf, "%010d 00000 n \n", offsets[i])
	}
	fmt.Fprintf(&buf, "trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", len(objs)+1, xref)
	return buf.Bytes()
}

func TestReadPDFContentAndLines(t *testing.T) {
	t.Parallel()
	files, dir := testFiles(t)
	pdfBytes := fixtureFlatePDF(t, "BT /F1 12 Tf 72 720 Td (Hello PDF) Tj 0 -16 Td (Line Two) Tj 0 -16 Td (Line Three) Tj ET")
	if err := os.WriteFile(filepath.Join(dir, "report.pdf"), pdfBytes, 0o600); err != nil {
		t.Fatal(err)
	}

	content, err := files.ReadContent(context.Background(), "report.pdf")
	if err != nil {
		t.Fatalf("ReadContent(report.pdf) failed: %v", err)
	}
	if content.Text != "Hello PDF\nLine Two\nLine Three" {
		t.Fatalf("ReadContent text = %q", content.Text)
	}
	if content.Revision != nil {
		t.Fatalf("PDF ReadContent should be read-only (Revision == nil), got %q", *content.Revision)
	}
	if content.Size != uint64(len(pdfBytes)) {
		t.Fatalf("Size = %d, want %d", content.Size, len(pdfBytes))
	}

	// ReadLineRanges supports pagination and revision verification (used by agent read_file).
	page1, err := files.ReadLines(context.Background(), "report.pdf", 0, 2, nil)
	if err != nil {
		t.Fatalf("ReadLines page1 failed: %v", err)
	}
	if len(page1.Lines) != 2 || page1.Lines[0].Text != "Hello PDF\n" || page1.Lines[1].Text != "Line Two\n" || page1.NextOffset == nil || *page1.NextOffset != 2 {
		t.Fatalf("unexpected page1: %+v", page1)
	}
	page2, err := files.ReadLines(context.Background(), "report.pdf", *page1.NextOffset, 2, &page1.Revision)
	if err != nil {
		t.Fatalf("ReadLines page2 failed: %v", err)
	}
	if len(page2.Lines) != 1 || page2.Lines[0].Number != 3 || page2.Lines[0].Text != "Line Three" || page2.NextOffset != nil {
		t.Fatalf("unexpected page2: %+v", page2)
	}

	// CompleteText still rejects binary PDF so edit_file cannot corrupt it.
	if _, err := files.CompleteText(context.Background(), "report.pdf"); !isFileFault(err, protocol.ErrorCodeInvalidRequest) {
		t.Fatalf("CompleteText(report.pdf) = %v, want invalid_request", err)
	}

	// Image-only PDF returns a clear invalid_request fault rather than silent empty text.
	emptyPDF := fixtureFlatePDF(t, "q 100 0 0 100 0 0 cm /Im1 Do Q")
	if err := os.WriteFile(filepath.Join(dir, "scan.pdf"), emptyPDF, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := files.ReadLines(context.Background(), "scan.pdf", 0, 10, nil); !isFileFault(err, protocol.ErrorCodeInvalidRequest) || !strings.Contains(err.Error(), "no extractable text") {
		t.Fatalf("ReadLines(scan.pdf) = %v, want no extractable text fault", err)
	}
}
