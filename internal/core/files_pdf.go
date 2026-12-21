package core

import (
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/ai-poet/cheaprouter-harness/internal/pdf"
	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
)

func isPDFPath(relative string) bool {
	return strings.EqualFold(filepath.Ext(relative), ".pdf")
}

// readPDFBytes checks whether an opened .pdf file starts with a PDF header and,
// if so, reads and verifies the full document up to pdf.MaxPDFBytes.
// When handled is false, the caller should rewind f and continue as plain text.
func readPDFBytes(f *os.File, before fs.FileInfo, control fileControl) (handled bool, raw []byte, err error) {
	head, err := readFileBytes(f, 1024, control)
	if err != nil {
		return true, nil, err
	}
	if !pdf.IsPDF(head) {
		if _, err := f.Seek(0, io.SeekStart); err != nil {
			return true, nil, fileIOFault(err)
		}
		return false, nil, nil
	}
	if before.Size() > pdf.MaxPDFBytes {
		return true, nil, fileFault(protocol.ErrorCodeInvalidRequest, "PDF file exceeds the inspection limit")
	}
	rest, err := readFileBytes(f, pdf.MaxPDFBytes+1-len(head), control)
	if err != nil {
		return true, nil, err
	}
	raw = append(head, rest...)
	if len(raw) > pdf.MaxPDFBytes {
		return true, nil, fileFault(protocol.ErrorCodeInvalidRequest, "PDF file exceeds the inspection limit")
	}
	after, err := f.Stat()
	if err != nil {
		return true, nil, fileIOFault(err)
	}
	if !fileMetadataUnchanged(before, after, int64(len(raw))) {
		return true, nil, fileFault(protocol.ErrorCodeRevisionConflict, "file changed during inspection")
	}
	return true, raw, nil
}

func readPDFContent(f *os.File, before fs.FileInfo, relative string, control fileControl) (bool, protocol.FileContent, error) {
	out := protocol.DefaultFileContent()
	out.Path = relative
	handled, raw, err := readPDFBytes(f, before, control)
	if !handled || err != nil {
		return handled, out, err
	}
	text, truncated, err := pdf.ExtractText(raw, protocol.MAX_FILE_BYTES)
	if err != nil {
		return true, out, fileFault(protocol.ErrorCodeInvalidRequest, err.Error())
	}
	if strings.TrimSpace(text) == "" {
		return true, out, fileFault(protocol.ErrorCodeInvalidRequest, "PDF contains no extractable text")
	}
	out.Size = uint64(len(raw))
	out.Text = text
	out.Truncated = truncated
	// Extracted text is a read-only projection of a binary PDF, so Revision
	// remains nil to prevent editors from overwriting the PDF with plain text.
	out.Revision = nil
	return true, out, control.check()
}

func readPDFLines(f *os.File, before fs.FileInfo, relative string, offset, limit uint64, expected *string, ranges []protocol.FileLineRange, control fileControl) (bool, protocol.FileLines, error) {
	handled, raw, err := readPDFBytes(f, before, control)
	if !handled || err != nil {
		return handled, protocol.FileLines{}, err
	}
	revision := contentRevision(raw)
	if expected != nil && *expected != revision {
		return true, protocol.FileLines{}, fileFault(protocol.ErrorCodeRevisionConflict, "file changed before reading its indexed range")
	}
	text, _, err := pdf.ExtractText(raw, pdf.MaxExtractedBytes)
	if err != nil {
		return true, protocol.FileLines{}, fileFault(protocol.ErrorCodeInvalidRequest, err.Error())
	}
	if strings.TrimSpace(text) == "" {
		return true, protocol.FileLines{}, fileFault(protocol.ErrorCodeInvalidRequest, "PDF contains no extractable text")
	}
	page := protocol.FileLines{
		Path:     relative,
		Offset:   offset,
		Size:     uint64(len(raw)),
		Revision: revision,
		Lines:    []protocol.FileLine{},
	}
	selectedRanges := len(ranges) > 0
	var index uint64
	retained := 0
	collecting, skippingLine := true, false
	line := ""
	for fragment := range strings.SplitAfterSeq(text, "\n") {
		if fragment == "" {
			continue
		}
		for len(ranges) > 0 && index >= ranges[0].End {
			ranges = ranges[1:]
		}
		if selectedRanges && len(ranges) == 0 {
			collecting = false
			break
		}
		if index < offset || len(ranges) > 0 && index < ranges[0].Start {
			if strings.HasSuffix(fragment, "\n") {
				index++
			}
			continue
		}
		if !collecting {
			if !page.Truncated || page.NextOffset != nil {
				break
			}
			if skippingLine {
				if strings.HasSuffix(fragment, "\n") {
					index++
					skippingLine = false
				}
			} else {
				next := index
				page.NextOffset = &next
			}
			continue
		}
		if uint64(len(page.Lines)) == min(limit, uint64(protocol.MAX_FILE_LINES)) {
			next := index
			page.NextOffset = &next
			collecting = false
			continue
		}
		if retained+len(line)+len(fragment) > protocol.MAX_FILE_BYTES {
			if len(page.Lines) == 0 {
				keep := protocol.MAX_FILE_BYTES - len(line)
				for keep > 0 && keep < len(fragment) && !utf8.RuneStart(fragment[keep]) {
					keep--
				}
				line += fragment[:keep]
				page.Lines = append(page.Lines, protocol.FileLine{Number: index + 1, Text: line})
				line = ""
				page.Truncated = true
				skippingLine = !strings.HasSuffix(fragment, "\n")
				if !skippingLine {
					index++
				}
			} else {
				next := index
				page.NextOffset = &next
				line = ""
			}
			collecting = false
			continue
		}
		line += fragment
		if strings.HasSuffix(fragment, "\n") {
			retained += len(line)
			page.Lines = append(page.Lines, protocol.FileLine{Number: index + 1, Text: line})
			line = ""
			index++
		}
	}
	if collecting && line != "" {
		page.Lines = append(page.Lines, protocol.FileLine{Number: index + 1, Text: line})
	}
	return true, page, control.check()
}
