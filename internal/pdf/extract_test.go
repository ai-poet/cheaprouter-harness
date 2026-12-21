package pdf

import (
	"bytes"
	"compress/zlib"
	"errors"
	"fmt"
	"strings"
	"testing"
)

// buildTestPDF assembles a valid PDF byte slice from numbered object bodies
// (each body is the content between "<num> 0 obj" and "endobj") and a trailer
// dictionary body (e.g. "/Root 1 0 R").
func buildTestPDF(objects map[int]string, trailer string) []byte {
	var buf bytes.Buffer
	buf.WriteString("%PDF-1.4\n")
	maxNum := 0
	for num := range objects {
		if num > maxNum {
			maxNum = num
		}
	}
	offsets := make([]int, maxNum+1)
	for num := 1; num <= maxNum; num++ {
		body, ok := objects[num]
		if !ok {
			continue
		}
		offsets[num] = buf.Len()
		fmt.Fprintf(&buf, "%d 0 obj\n%s\nendobj\n", num, body)
	}
	xrefPos := buf.Len()
	fmt.Fprintf(&buf, "xref\n0 %d\n0000000000 65535 f \n", maxNum+1)
	for num := 1; num <= maxNum; num++ {
		if _, ok := objects[num]; ok {
			fmt.Fprintf(&buf, "%010d 00000 n \n", offsets[num])
		} else {
			buf.WriteString("0000000000 65535 f \n")
		}
	}
	fmt.Fprintf(&buf, "trailer\n<< /Size %d %s >>\nstartxref\n%d\n%%%%EOF\n", maxNum+1, trailer, xrefPos)
	return buf.Bytes()
}

func zlibCompress(t *testing.T, data []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zlib.NewWriter(&buf)
	if _, err := zw.Write(data); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func streamObj(dictExtra string, raw []byte) string {
	return fmt.Sprintf("<< /Length %d %s >>\nstream\n%s\nendstream", len(raw), dictExtra, string(raw))
}

func TestExtractTextPlainAndEscapes(t *testing.T) {
	t.Parallel()
	content := "BT /F1 12 Tf 72 720 Td (Hello \\(PDF\\) \\101) Tj 0 -16 Td [(Second) -200 (Line)] TJ ET"
	pdf := buildTestPDF(map[int]string{
		1: "<< /Type /Catalog /Pages 2 0 R >>",
		2: "<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		3: "<< /Type /Page /Parent 2 0 R /Contents 4 0 R >>",
		4: streamObj("", []byte(content)),
	}, "/Root 1 0 R")

	if !IsPDF(pdf) {
		t.Fatal("IsPDF returned false for valid PDF")
	}
	text, truncated, err := ExtractText(pdf, 0)
	if err != nil {
		t.Fatalf("ExtractText failed: %v", err)
	}
	if truncated {
		t.Fatal("unexpected truncation")
	}
	want := "Hello (PDF) A\nSecond Line"
	if text != want {
		t.Fatalf("text = %q, want %q", text, want)
	}
}

func TestExtractTextFlateMultiPageAndToUnicodeCJK(t *testing.T) {
	t.Parallel()
	// CMap maps 2-byte codes:
	// <0001> -> 你 (4F60), <0002> -> 好 (597D)
	// range <0010>..<0011> -> 世 (4E16), 界 (754C) via array form
	// range <0020>..<0022> -> A (0041), B (0042), C (0043) via increment form
	cmap := strings.Join([]string{
		"/CIDInit /ProcSet findresource begin",
		"1 begincodespacerange",
		"<0000> <FFFF>",
		"endcodespacerange",
		"2 beginbfchar",
		"<0001> <4F60>",
		"<0002> <597D>",
		"endbfchar",
		"2 beginbfrange",
		"<0010> <0011> [<4E16> <754C>]",
		"<0020> <0022> <0041>",
		"endbfrange",
		"endcmap",
	}, "\n")
	page1 := zlibCompress(t, []byte("BT /F1 12 Tf 50 700 Td <00010002> Tj 0 -18 Td [<0010> -5 <0011> -250 <002000210022>] TJ ET"))
	page2 := zlibCompress(t, []byte("BT /F2 12 Tf 50 700 Td (Page Two) Tj ET"))

	pdf := buildTestPDF(map[int]string{
		1: "<< /Type /Catalog /Pages 2 0 R >>",
		2: "<< /Type /Pages /Kids [3 0 R 4 0 R] /Count 2 /Resources << /Font << /F1 7 0 R >> >> >>",
		3: "<< /Type /Page /Parent 2 0 R /Contents 5 0 R >>",
		4: "<< /Type /Page /Parent 2 0 R /Contents 6 0 R /Resources << /Font << /F2 9 0 R >> >> >>",
		5: streamObj("/Filter /FlateDecode", page1),
		6: streamObj("/Filter [/FlateDecode]", page2),
		7: "<< /Type /Font /Subtype /Type0 /Encoding /Identity-H /ToUnicode 8 0 R >>",
		8: streamObj("/Filter /FlateDecode", zlibCompress(t, []byte(cmap))),
		9: "<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica /Encoding /WinAnsiEncoding >>",
	}, "/Root 1 0 R")

	text, truncated, err := ExtractText(pdf, 0)
	if err != nil {
		t.Fatalf("ExtractText failed: %v", err)
	}
	if truncated {
		t.Fatal("unexpected truncation")
	}
	want := "你好\n世界 ABC\n\nPage Two"
	if text != want {
		t.Fatalf("text = %q, want %q", text, want)
	}
}

func TestExtractTextObjectStreamAndFormXObject(t *testing.T) {
	t.Parallel()
	// Pack objects 3 (Page) and 4 (Resources) into an ObjStm (object 10).
	obj3 := "<< /Type /Page /Parent 2 0 R /Resources 4 0 R /Contents 5 0 R >>"
	obj4 := "<< /XObject << /Fm1 6 0 R >> >>"
	header := fmt.Sprintf("3 0 4 %d ", len(obj3)+1)
	objStmBody := zlibCompress(t, []byte(header+obj3+"\n"+obj4))

	formStream := zlibCompress(t, []byte("BT /F1 10 Tf (From Form XObject) Tj ET"))
	pageStream := []byte("BT (Before Form) Tj ET /Fm1 Do")

	pdf := buildTestPDF(map[int]string{
		1:  "<< /Type /Catalog /Pages 2 0 R >>",
		2:  "<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		5:  streamObj("", pageStream),
		6:  streamObj("/Type /XObject /Subtype /Form /Filter /FlateDecode", formStream),
		10: streamObj(fmt.Sprintf("/Type /ObjStm /N 2 /First %d /Filter /FlateDecode", len(header)), objStmBody),
	}, "/Root 1 0 R")

	text, _, err := ExtractText(pdf, 0)
	if err != nil {
		t.Fatalf("ExtractText failed: %v", err)
	}
	if !strings.Contains(text, "Before Form") || !strings.Contains(text, "From Form XObject") {
		t.Fatalf("missing expected text from ObjStm / Form XObject: %q", text)
	}
}

func TestExtractTextErrorsAndBounds(t *testing.T) {
	t.Parallel()
	if _, _, err := ExtractText([]byte("plain text not a pdf"), 0); !errors.Is(err, ErrNotPDF) {
		t.Fatalf("non-PDF err = %v, want ErrNotPDF", err)
	}

	encrypted := buildTestPDF(map[int]string{
		1: "<< /Type /Catalog /Pages 2 0 R >>",
		2: "<< /Type /Pages /Kids [] /Count 0 >>",
		3: "<< /Filter /Standard /V 2 >>",
	}, "/Root 1 0 R /Encrypt 3 0 R")
	if _, _, err := ExtractText(encrypted, 0); !errors.Is(err, ErrEncrypted) {
		t.Fatalf("encrypted PDF err = %v, want ErrEncrypted", err)
	}

	// Truncation respects UTF-8 boundaries and reports truncated=true.
	longContent := "BT (abcdefghij0123456789) Tj ET"
	longPDF := buildTestPDF(map[int]string{
		1: "<< /Type /Catalog /Pages 2 0 R >>",
		2: "<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		3: "<< /Type /Page /Parent 2 0 R /Contents 4 0 R >>",
		4: streamObj("", []byte(longContent)),
	}, "/Root 1 0 R")
	text, truncated, err := ExtractText(longPDF, 10)
	if err != nil || !truncated || text != "abcdefghij" {
		t.Fatalf("bounded extract = (%q, %v, %v), want (\"abcdefghij\", true, nil)", text, truncated, err)
	}

	// Scanned/image-only PDF yields empty string and nil error.
	emptyPDF := buildTestPDF(map[int]string{
		1: "<< /Type /Catalog /Pages 2 0 R >>",
		2: "<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		3: "<< /Type /Page /Parent 2 0 R /Contents 4 0 R >>",
		4: streamObj("", []byte("q 100 0 0 100 0 0 cm /Im1 Do Q")),
	}, "/Root 1 0 R")
	text, truncated, err = ExtractText(emptyPDF, 0)
	if err != nil || truncated || text != "" {
		t.Fatalf("image-only PDF = (%q, %v, %v), want empty nil", text, truncated, err)
	}
}

func TestExtractTextMalformedAndCyclesDoNotSpin(t *testing.T) {
	t.Parallel()
	// Cyclic page tree and cyclic Form XObject must terminate cleanly.
	cyclic := buildTestPDF(map[int]string{
		1: "<< /Type /Catalog /Pages 2 0 R >>",
		2: "<< /Type /Pages /Kids [2 0 R 3 0 R] /Count 1 >>",
		3: "<< /Type /Page /Parent 2 0 R /Resources << /XObject << /F1 5 0 R >> >> /Contents 4 0 R >>",
		4: streamObj("", []byte("BT (Safe) Tj ET /F1 Do")),
		5: streamObj("/Type /XObject /Subtype /Form /Resources << /XObject << /F1 5 0 R >> >>", []byte("BT (Once) Tj ET /F1 Do")),
	}, "/Root 1 0 R")
	text, _, err := ExtractText(cyclic, 0)
	if err != nil || !strings.Contains(text, "Safe") || !strings.Contains(text, "Once") {
		t.Fatalf("cyclic PDF = (%q, %v), want Safe and Once", text, err)
	}

	// Minimal synthetic PDF without page tree or xref falls back to content stream scan.
	minimal := []byte("%PDF-1.4\n1 0 obj\n<< /Length 26 >>\nstream\nBT /F1 12 Tf (Hello PDF) Tj ET\nendstream\nendobj\n%%EOF\n")
	text, _, err = ExtractText(minimal, 0)
	if err != nil || text != "Hello PDF" {
		t.Fatalf("minimal PDF = (%q, %v), want Hello PDF", text, err)
	}

	// Malformed CMap / dict / streams must not panic or hang.
	garbage := []byte("%PDF-1.7\n1 0 obj << /Broken ] ) } /ToUnicode 2 0 R >> endobj\n2 0 obj << /Length 20 >>\nstream\n/CIDInit } ] beginbfrange <00> <FF> [ <0041>\nendstream\nendobj\n")
	if _, _, err := ExtractText(garbage, 0); err != nil {
		t.Fatalf("malformed PDF returned unexpected error: %v", err)
	}
}
