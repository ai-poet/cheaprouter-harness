// Package pdf provides bounded, pure-Go text extraction from PDF documents.
package pdf

import (
	"bytes"
	"compress/flate"
	"compress/zlib"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"io"
	"math"
	"slices"
	"strconv"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

const (
	// MaxPDFBytes is the maximum PDF file size accepted for text extraction.
	MaxPDFBytes = 32 << 20
	// MaxExtractedBytes is the default upper bound on extracted UTF-8 text.
	MaxExtractedBytes = 2 << 20

	maxStreamDecompressed = 16 << 20
	maxTotalDecompressed  = 32 << 20
	maxPageTreeDepth      = 32
	maxXObjectDepth       = 8
	maxBFRangeEntries     = 65536
)

var (
	// ErrNotPDF reports input that does not carry a PDF header.
	ErrNotPDF = errors.New("not a PDF document")
	// ErrEncrypted reports an encrypted PDF whose content streams cannot be read.
	ErrEncrypted = errors.New("encrypted PDF is not supported")
	// ErrPDFTooLarge reports a PDF larger than MaxPDFBytes.
	ErrPDFTooLarge = errors.New("PDF exceeds the size limit")
)

// IsPDF reports whether data has a "%PDF-" header within its first 1024 bytes.
func IsPDF(data []byte) bool {
	head := data
	if len(head) > 1024 {
		head = head[:1024]
	}
	return bytes.Contains(head, []byte("%PDF-"))
}

// ExtractText extracts readable UTF-8 text from a PDF document, bounded to
// maxBytes (clamped to MaxExtractedBytes when <= 0 or larger).
func ExtractText(data []byte, maxBytes int) (text string, truncated bool, err error) {
	if !IsPDF(data) {
		return "", false, ErrNotPDF
	}
	if len(data) > MaxPDFBytes {
		return "", false, ErrPDFTooLarge
	}
	if maxBytes <= 0 || maxBytes > MaxExtractedBytes {
		maxBytes = MaxExtractedBytes
	}

	doc := &document{
		raw:        data,
		objects:    map[int]pdfValue{},
		objOffsets: map[int]int{},
		fonts:      map[int]*pdfFont{},
	}
	doc.scanObjects()
	if doc.encrypted {
		return "", false, ErrEncrypted
	}
	doc.unpackObjectStreams()

	pages := doc.collectPages()
	var out textCollector
	out.limit = maxBytes

	if len(pages) > 0 {
		for _, page := range pages {
			if out.truncated {
				break
			}
			remaining := maxBytes - out.buf.Len()
			if out.buf.Len() > 0 {
				remaining -= 2 // reserve room for page separator
			}
			if remaining <= 0 {
				out.truncated = true
				break
			}
			pageText, pageTruncated := doc.extractPage(page, remaining)
			if pageText != "" {
				if out.buf.Len() > 0 {
					out.writeString("\n\n")
				}
				out.writeString(pageText)
			}
			if pageTruncated {
				out.truncated = true
			}
		}
	} else {
		// Fallback for minimal or malformed PDFs without a valid page tree:
		// extract text from content-like streams in object number order.
		nums := make([]int, 0, len(doc.objects))
		for num := range doc.objects {
			nums = append(nums, num)
		}
		slices.Sort(nums)
		for _, num := range nums {
			if out.truncated {
				break
			}
			stream, ok := doc.objects[num].(pdfStream)
			if !ok {
				continue
			}
			if typ := nameOf(stream.dict["Type"]); typ == "ObjStm" || typ == "XRef" || typ == "Metadata" {
				continue
			}
			if subtype := nameOf(stream.dict["Subtype"]); subtype == "Image" || subtype == "Type1C" || subtype == "CIDFontType0C" || subtype == "OpenType" {
				continue
			}
			decoded, decErr := doc.decodeStream(stream)
			if decErr != nil || !bytes.Contains(decoded, []byte("BT")) {
				continue
			}
			var sub textCollector
			sub.limit = maxBytes - out.buf.Len()
			doc.runContentStream(decoded, nil, &sub, 0, map[int]bool{})
			cleaned := normalizeText(sub.buf.String())
			if cleaned != "" {
				if out.buf.Len() > 0 {
					out.writeString("\n\n")
				}
				out.writeString(cleaned)
			}
			if sub.truncated {
				out.truncated = true
			}
		}
	}

	result := normalizeText(out.buf.String())
	if len(result) > maxBytes {
		result = trimUTF8(result, maxBytes)
		out.truncated = true
	}
	return result, out.truncated, nil
}

// --- PDF value types ---

type pdfValue any

type pdfName string
type pdfString []byte
type pdfNumber float64
type pdfBool bool
type pdfNull struct{}
type pdfRef struct {
	num int
	gen int
}
type pdfArray []pdfValue
type pdfDict map[string]pdfValue
type pdfStream struct {
	dict pdfDict
	data []byte
}

func nameOf(v pdfValue) string {
	if n, ok := v.(pdfName); ok {
		return string(n)
	}
	return ""
}

func intOf(v pdfValue) (int, bool) {
	if n, ok := v.(pdfNumber); ok {
		return int(n), true
	}
	return 0, false
}

// --- Document & object scanning ---

type document struct {
	raw          []byte
	objects      map[int]pdfValue
	objOffsets   map[int]int
	root         pdfValue
	encrypted    bool
	decompressed int
	fonts        map[int]*pdfFont
}

func (d *document) resolve(v pdfValue) pdfValue {
	seen := 0
	for {
		ref, ok := v.(pdfRef)
		if !ok || seen >= 16 {
			return v
		}
		seen++
		target, exists := d.objects[ref.num]
		if !exists {
			return nil
		}
		v = target
	}
}

func (d *document) resolveDict(v pdfValue) pdfDict {
	switch val := d.resolve(v).(type) {
	case pdfDict:
		return val
	case pdfStream:
		return val.dict
	}
	return nil
}

func (d *document) scanObjects() {
	data := d.raw
	pos := 0
	for pos < len(data) {
		pos = skipWSAndComments(data, pos)
		if pos >= len(data) {
			break
		}
		if hasKeywordAt(data, pos, "trailer") {
			p := parser{data: data, pos: pos + len("trailer")}
			if val, ok := p.parseValue(); ok {
				if dict, ok := val.(pdfDict); ok {
					if root, exists := dict["Root"]; exists && root != nil {
						d.root = root
					}
					if enc, exists := dict["Encrypt"]; exists && enc != nil {
						if _, isNull := enc.(pdfNull); !isNull {
							d.encrypted = true
						}
					}
				}
				pos = p.pos
				continue
			}
			pos += len("trailer")
			continue
		}
		if isDigit(data[pos]) {
			if objNum, afterHeader, ok := matchObjHeader(data, pos); ok {
				p := parser{data: data, pos: afterHeader}
				val, parsed := p.parseValue()
				if parsed {
					next := skipWSAndComments(data, p.pos)
					if dict, isDict := val.(pdfDict); isDict && hasKeywordAt(data, next, "stream") {
						streamStart := afterStreamKeyword(data, next+len("stream"))
						streamBytes, afterStream := extractStreamBytes(data, streamStart, dict, d)
						val = pdfStream{dict: dict, data: streamBytes}
						p.pos = afterStream
						if nameOf(dict["Type"]) == "XRef" {
							if root, exists := dict["Root"]; exists && root != nil {
								d.root = root
							}
							if enc, exists := dict["Encrypt"]; exists && enc != nil {
								if _, isNull := enc.(pdfNull); !isNull {
									d.encrypted = true
								}
							}
						}
					}
					// Later occurrences win (incremental PDF updates).
					d.objects[objNum] = val
					d.objOffsets[objNum] = pos
					if end := skipWSAndComments(data, p.pos); hasKeywordAt(data, end, "endobj") {
						pos = end + len("endobj")
					} else if p.pos > pos {
						pos = p.pos
					} else {
						pos = advanceToken(data, pos)
					}
					continue
				}
			}
		}
		// Advance to next token/line boundary to keep scanning linear.
		pos = advanceToken(data, pos)
	}
}

func matchObjHeader(data []byte, pos int) (objNum int, next int, ok bool) {
	if pos > 0 && !isPDFDelimiterOrWS(data[pos-1]) {
		return 0, pos, false
	}
	i := pos
	for i < len(data) && isDigit(data[i]) {
		i++
	}
	if i == pos || i-pos > 9 {
		return 0, pos, false
	}
	num, err := strconv.Atoi(string(data[pos:i]))
	if err != nil || num <= 0 {
		return 0, pos, false
	}
	j := skipWS(data, i)
	if j == i || j >= len(data) || !isDigit(data[j]) {
		return 0, pos, false
	}
	k := j
	for k < len(data) && isDigit(data[k]) {
		k++
	}
	if k-j > 6 {
		return 0, pos, false
	}
	m := skipWS(data, k)
	if m == k || !hasKeywordAt(data, m, "obj") {
		return 0, pos, false
	}
	return num, m + 3, true
}

func afterStreamKeyword(data []byte, pos int) int {
	if pos < len(data) && data[pos] == '\r' {
		pos++
		if pos < len(data) && data[pos] == '\n' {
			pos++
		}
		return pos
	}
	if pos < len(data) && data[pos] == '\n' {
		return pos + 1
	}
	return pos
}

func extractStreamBytes(data []byte, start int, dict pdfDict, doc *document) ([]byte, int) {
	if start >= len(data) {
		return nil, len(data)
	}
	// Honor direct numeric /Length when it points right at endstream.
	if length, ok := intOf(dict["Length"]); ok && length >= 0 && start+length <= len(data) {
		check := start + length
		// Allow optional EOL before endstream.
		trimmed := check
		for trimmed < len(data) && (data[trimmed] == '\r' || data[trimmed] == '\n' || data[trimmed] == ' ' || data[trimmed] == '\t') {
			trimmed++
		}
		if hasKeywordAt(data, trimmed, "endstream") {
			return data[start:check], trimmed + len("endstream")
		}
	}
	// Fallback: scan for endstream marker.
	idx := bytes.Index(data[start:], []byte("endstream"))
	if idx < 0 {
		return data[start:], len(data)
	}
	end := start + idx
	// Strip single trailing EOL preceding endstream.
	if end > start && data[end-1] == '\n' {
		end--
		if end > start && data[end-1] == '\r' {
			end--
		}
	} else if end > start && data[end-1] == '\r' {
		end--
	}
	return data[start:end], start + idx + len("endstream")
}

func (d *document) unpackObjectStreams() {
	type stmEntry struct {
		offset int
		stream pdfStream
	}
	var streams []stmEntry
	for num, val := range d.objects {
		stm, ok := val.(pdfStream)
		if !ok || nameOf(stm.dict["Type"]) != "ObjStm" {
			continue
		}
		streams = append(streams, stmEntry{offset: d.objOffsets[num], stream: stm})
	}
	// Process in file order so newer incremental object streams win.
	slices.SortFunc(streams, func(a, b stmEntry) int { return a.offset - b.offset })
	for _, entry := range streams {
		n, okN := intOf(d.resolve(entry.stream.dict["N"]))
		first, okF := intOf(d.resolve(entry.stream.dict["First"]))
		if !okN || !okF || n <= 0 || n > 100000 || first < 0 {
			continue
		}
		decoded, err := d.decodeStream(entry.stream)
		if err != nil || first > len(decoded) {
			continue
		}
		p := parser{data: decoded[:first], pos: 0}
		type headerPair struct {
			num int
			off int
		}
		pairs := make([]headerPair, 0, min(n, 4096))
		for range n {
			numVal, ok1 := p.parseValue()
			offVal, ok2 := p.parseValue()
			if !ok1 || !ok2 {
				break
			}
			objNum, okA := intOf(numVal)
			relOff, okB := intOf(offVal)
			if !okA || !okB || objNum <= 0 || relOff < 0 {
				continue
			}
			pairs = append(pairs, headerPair{num: objNum, off: relOff})
		}
		for _, pair := range pairs {
			absOff := first + pair.off
			if absOff >= len(decoded) {
				continue
			}
			// Keep an existing indirect object if it appeared later in the file.
			if existingOff, exists := d.objOffsets[pair.num]; exists && existingOff > entry.offset {
				continue
			}
			op := parser{data: decoded, pos: absOff}
			if val, ok := op.parseValue(); ok {
				d.objects[pair.num] = val
				d.objOffsets[pair.num] = entry.offset
			}
		}
	}
}

// --- Stream filters & predictors ---

func (d *document) decodeStream(s pdfStream) ([]byte, error) {
	raw := s.data
	filterVal := d.resolve(s.dict["Filter"])
	if filterVal == nil {
		return raw, nil
	}
	var filters []string
	switch f := filterVal.(type) {
	case pdfName:
		filters = []string{string(f)}
	case pdfArray:
		for _, item := range f {
			if name := nameOf(d.resolve(item)); name != "" {
				filters = append(filters, name)
			}
		}
	default:
		return raw, nil
	}

	parmsVal := d.resolve(s.dict["DecodeParms"])
	var parmsList []pdfDict
	switch p := parmsVal.(type) {
	case pdfDict:
		parmsList = []pdfDict{p}
	case pdfArray:
		for _, item := range p {
			parmsList = append(parmsList, d.resolveDict(item))
		}
	}

	cur := raw
	for i, filter := range filters {
		var parms pdfDict
		if i < len(parmsList) {
			parms = parmsList[i]
		}
		var err error
		switch filter {
		case "FlateDecode", "Fl":
			cur, err = d.flateDecode(cur, parms)
		case "ASCIIHexDecode", "AHx":
			cur, err = asciiHexDecode(cur)
		case "ASCII85Decode", "A85":
			cur, err = ascii85Decode(cur)
		case "RunLengthDecode", "RL":
			cur, err = d.runLengthDecode(cur)
		default:
			return nil, errors.New("unsupported PDF stream filter: " + filter)
		}
		if err != nil {
			return nil, err
		}
	}
	return cur, nil
}

func (d *document) flateDecode(data []byte, parms pdfDict) ([]byte, error) {
	remaining := maxTotalDecompressed - d.decompressed
	if remaining <= 0 {
		return nil, errors.New("PDF decompressed size limit exceeded")
	}
	limit := min(maxStreamDecompressed, remaining)

	readAllLimited := func(r io.Reader) ([]byte, error) {
		out, err := io.ReadAll(io.LimitReader(r, int64(limit)+1))
		if len(out) > limit {
			return nil, errors.New("PDF stream exceeds decompressed size limit")
		}
		return out, err
	}

	var decoded []byte
	zr, err := zlib.NewReader(bytes.NewReader(data))
	if err == nil {
		decoded, err = readAllLimited(zr)
		_ = zr.Close()
		// Accept truncated/bad-checksum trailing bytes if some valid data emerged.
		if err != nil && len(decoded) > 0 && (errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, zlib.ErrChecksum)) {
			err = nil
		}
	}
	if err != nil {
		// Some PDF generators emit raw deflate streams without a zlib header.
		fr := flate.NewReader(bytes.NewReader(data))
		rawOut, rawErr := readAllLimited(fr)
		_ = fr.Close()
		if rawErr == nil || (len(rawOut) > 0 && errors.Is(rawErr, io.ErrUnexpectedEOF)) {
			decoded, err = rawOut, nil
		}
	}
	if err != nil {
		return nil, err
	}
	d.decompressed += len(decoded)

	if parms != nil {
		predictor, _ := intOf(d.resolve(parms["Predictor"]))
		if predictor >= 2 {
			columns, _ := intOf(d.resolve(parms["Columns"]))
			if columns <= 0 {
				columns = 1
			}
			colors, _ := intOf(d.resolve(parms["Colors"]))
			if colors <= 0 {
				colors = 1
			}
			bpc, _ := intOf(d.resolve(parms["BitsPerComponent"]))
			if bpc <= 0 {
				bpc = 8
			}
			decoded, err = undoPredictor(decoded, predictor, columns, colors, bpc)
			if err != nil {
				return nil, err
			}
		}
	}
	return decoded, nil
}

func undoPredictor(data []byte, predictor, columns, colors, bpc int) ([]byte, error) {
	bpp := max(1, (colors*bpc+7)/8)
	rowBytes := (columns*colors*bpc + 7) / 8
	if rowBytes <= 0 {
		return data, nil
	}
	if predictor == 2 {
		if bpc != 8 {
			return data, nil
		}
		out := append([]byte(nil), data...)
		for rowStart := 0; rowStart < len(out); rowStart += rowBytes {
			end := min(rowStart+rowBytes, len(out))
			for i := rowStart + bpp; i < end; i++ {
				out[i] += out[i-bpp]
			}
		}
		return out, nil
	}
	if predictor < 10 || predictor > 15 {
		return data, nil
	}
	stride := rowBytes + 1
	rows := len(data) / stride
	out := make([]byte, 0, rows*rowBytes)
	prev := make([]byte, rowBytes)
	cur := make([]byte, rowBytes)
	for r := range rows {
		src := data[r*stride : (r+1)*stride]
		filter := src[0]
		row := src[1:]
		switch filter {
		case 0: // None
			copy(cur, row)
		case 1: // Sub
			for i := range rowBytes {
				var left byte
				if i >= bpp {
					left = cur[i-bpp]
				}
				cur[i] = row[i] + left
			}
		case 2: // Up
			for i := range rowBytes {
				cur[i] = row[i] + prev[i]
			}
		case 3: // Average
			for i := range rowBytes {
				var left int
				if i >= bpp {
					left = int(cur[i-bpp])
				}
				cur[i] = byte(int(row[i]) + (left+int(prev[i]))/2)
			}
		case 4: // Paeth
			for i := range rowBytes {
				var a, c byte
				if i >= bpp {
					a = cur[i-bpp]
					c = prev[i-bpp]
				}
				b := prev[i]
				cur[i] = row[i] + paeth(a, b, c)
			}
		default:
			copy(cur, row)
		}
		out = append(out, cur...)
		copy(prev, cur)
	}
	return out, nil
}

func paeth(a, b, c byte) byte {
	ia, ib, ic := int(a), int(b), int(c)
	p := ia + ib - ic
	pa := absInt(p - ia)
	pb := absInt(p - ib)
	pc := absInt(p - ic)
	if pa <= pb && pa <= pc {
		return a
	}
	if pb <= pc {
		return b
	}
	return c
}

func absInt(x int) int {
	if x < 0 {
		return -x
	}
	return x
}

func asciiHexDecode(data []byte) ([]byte, error) {
	hexBuf := make([]byte, 0, len(data))
	for _, b := range data {
		if b == '>' {
			break
		}
		if isWS(b) {
			continue
		}
		hexBuf = append(hexBuf, b)
	}
	if len(hexBuf)%2 == 1 {
		hexBuf = append(hexBuf, '0')
	}
	out := make([]byte, hex.DecodedLen(len(hexBuf)))
	if _, err := hex.Decode(out, hexBuf); err != nil {
		return nil, err
	}
	return out, nil
}

func ascii85Decode(data []byte) ([]byte, error) {
	var out []byte
	var group [5]uint32
	count := 0
	for i := 0; i < len(data); i++ {
		b := data[i]
		if isWS(b) {
			continue
		}
		if b == '~' {
			break
		}
		if b == 'z' && count == 0 {
			out = append(out, 0, 0, 0, 0)
			continue
		}
		if b < '!' || b > 'u' {
			return nil, errors.New("invalid ASCII85 character")
		}
		group[count] = uint32(b - '!')
		count++
		if count == 5 {
			val := (((group[0]*85+group[1])*85+group[2])*85+group[3])*85 + group[4]
			out = append(out, byte(val>>24), byte(val>>16), byte(val>>8), byte(val))
			count = 0
		}
	}
	if count > 1 {
		for i := count; i < 5; i++ {
			group[i] = 84
		}
		val := (((group[0]*85+group[1])*85+group[2])*85+group[3])*85 + group[4]
		var buf [4]byte
		binary.BigEndian.PutUint32(buf[:], val)
		out = append(out, buf[:count-1]...)
	}
	return out, nil
}

func (d *document) runLengthDecode(data []byte) ([]byte, error) {
	remaining := maxTotalDecompressed - d.decompressed
	if remaining <= 0 {
		return nil, errors.New("PDF decompressed size limit exceeded")
	}
	limit := min(maxStreamDecompressed, remaining)
	var out []byte
	for i := 0; i < len(data); {
		b := data[i]
		i++
		if b == 128 {
			break
		}
		if b < 128 {
			n := int(b) + 1
			if i+n > len(data) {
				n = len(data) - i
			}
			if len(out)+n > limit {
				return nil, errors.New("PDF stream exceeds decompressed size limit")
			}
			out = append(out, data[i:i+n]...)
			i += n
		} else {
			if i >= len(data) {
				break
			}
			n := 257 - int(b)
			if len(out)+n > limit {
				return nil, errors.New("PDF stream exceeds decompressed size limit")
			}
			rep := data[i]
			i++
			for range n {
				out = append(out, rep)
			}
		}
	}
	d.decompressed += len(out)
	return out, nil
}

// --- Page tree traversal ---

type pdfPage struct {
	dict      pdfDict
	resources pdfDict
}

func (d *document) collectPages() []pdfPage {
	catalog := d.resolveDict(d.root)
	if catalog == nil {
		// Fallback: locate /Type /Catalog in the object table.
		for _, val := range d.objects {
			if dict, ok := val.(pdfDict); ok && nameOf(dict["Type"]) == "Catalog" {
				catalog = dict
				break
			}
		}
	}
	if catalog == nil {
		return nil
	}
	pagesRef := catalog["Pages"]
	var pages []pdfPage
	visited := map[int]bool{}
	d.walkPageNode(pagesRef, nil, 0, visited, &pages)
	return pages
}

func (d *document) walkPageNode(node pdfValue, inheritedRes pdfDict, depth int, visited map[int]bool, out *[]pdfPage) {
	if depth > maxPageTreeDepth || node == nil {
		return
	}
	if ref, ok := node.(pdfRef); ok {
		if visited[ref.num] {
			return
		}
		visited[ref.num] = true
	}
	dict := d.resolveDict(node)
	if dict == nil {
		return
	}
	res := d.mergeResources(inheritedRes, d.resolveDict(dict["Resources"]))
	typ := nameOf(dict["Type"])
	if typ == "Page" || (typ == "" && dict["Kids"] == nil && dict["Contents"] != nil) {
		*out = append(*out, pdfPage{dict: dict, resources: res})
		return
	}
	kids, ok := d.resolve(dict["Kids"]).(pdfArray)
	if !ok {
		return
	}
	for _, kid := range kids {
		d.walkPageNode(kid, res, depth+1, visited, out)
	}
}

func (d *document) mergeResources(parent, child pdfDict) pdfDict {
	if parent == nil {
		return child
	}
	if child == nil {
		return parent
	}
	merged := make(pdfDict, len(parent)+len(child))
	for k, v := range parent {
		merged[k] = v
	}
	for k, v := range child {
		if k == "Font" || k == "XObject" {
			pSub := d.resolveDict(parent[k])
			cSub := d.resolveDict(v)
			if pSub != nil && cSub != nil {
				sub := make(pdfDict, len(pSub)+len(cSub))
				for sk, sv := range pSub {
					sub[sk] = sv
				}
				for sk, sv := range cSub {
					sub[sk] = sv
				}
				merged[k] = sub
				continue
			}
		}
		merged[k] = v
	}
	return merged
}

func (d *document) extractPage(page pdfPage, limit int) (string, bool) {
	if limit <= 0 {
		return "", true
	}
	contents := d.resolve(page.dict["Contents"])
	if contents == nil {
		return "", false
	}
	var combined bytes.Buffer
	appendStream := func(val pdfValue) {
		stm, ok := d.resolve(val).(pdfStream)
		if !ok {
			return
		}
		decoded, err := d.decodeStream(stm)
		if err != nil {
			return
		}
		if combined.Len() > 0 {
			combined.WriteByte('\n')
		}
		combined.Write(decoded)
	}
	switch c := contents.(type) {
	case pdfStream:
		appendStream(c)
	case pdfArray:
		for _, item := range c {
			appendStream(item)
		}
	}
	if combined.Len() == 0 {
		return "", false
	}
	var col textCollector
	col.limit = limit
	d.runContentStream(combined.Bytes(), page.resources, &col, 0, map[int]bool{})
	return normalizeText(col.buf.String()), col.truncated
}

// --- Fonts & ToUnicode CMaps ---

type pdfFont struct {
	toUnicode  *toUnicodeCMap
	encoding   [256]rune
	hasEnc     bool
	isTwoByte  bool
	isIdentity bool
}

type codespaceRange struct {
	length int
	lo     uint32
	hi     uint32
}

type toUnicodeCMap struct {
	spaces  []codespaceRange
	lengths []int
	chars   map[codeKey]string
}

type codeKey struct {
	length int
	code   uint32
}

func (d *document) loadFont(refVal pdfValue) *pdfFont {
	objNum := -1
	if ref, ok := refVal.(pdfRef); ok {
		if cached, exists := d.fonts[ref.num]; exists {
			return cached
		}
		objNum = ref.num
	}
	dict := d.resolveDict(refVal)
	if dict == nil {
		return nil
	}
	font := &pdfFont{}
	if objNum > 0 {
		d.fonts[objNum] = font
	}

	subtype := nameOf(d.resolve(dict["Subtype"]))
	if subtype == "Type0" {
		font.isTwoByte = true
	}

	if tuRef, ok := dict["ToUnicode"]; ok && tuRef != nil {
		if stm, ok := d.resolve(tuRef).(pdfStream); ok {
			if decoded, err := d.decodeStream(stm); err == nil {
				font.toUnicode = parseToUnicodeCMap(decoded)
			}
		}
	}

	encVal := d.resolve(dict["Encoding"])
	switch enc := encVal.(type) {
	case pdfName:
		name := string(enc)
		if name == "Identity-H" || name == "Identity-V" {
			font.isTwoByte = true
			font.isIdentity = true
		} else if table, ok := namedEncoding(name); ok {
			font.encoding = table
			font.hasEnc = true
		}
	case pdfDict:
		baseName := nameOf(d.resolve(enc["BaseEncoding"]))
		if table, ok := namedEncoding(baseName); ok {
			font.encoding = table
			font.hasEnc = true
		} else {
			font.encoding = winAnsiTable
			font.hasEnc = true
		}
		if diffs, ok := d.resolve(enc["Differences"]).(pdfArray); ok {
			code := 0
			for _, item := range diffs {
				switch v := item.(type) {
				case pdfNumber:
					code = int(v)
				case pdfName:
					if code >= 0 && code < 256 {
						if r := glyphNameToRune(string(v)); r != 0 {
							font.encoding[code] = r
						}
					}
					code++
				}
			}
		}
	}
	return font
}

func (f *pdfFont) decode(raw []byte) string {
	if len(raw) == 0 {
		return ""
	}
	// UTF-16BE BOM takes precedence when present.
	if len(raw) >= 2 && raw[0] == 0xFE && raw[1] == 0xFF {
		return decodeUTF16BE(raw[2:])
	}
	if f != nil && f.toUnicode != nil && len(f.toUnicode.chars) > 0 {
		return f.toUnicode.decode(raw)
	}
	if f != nil && f.isTwoByte && len(raw)%2 == 0 {
		if f.isIdentity {
			// Identity-H without ToUnicode: decode only if bytes form printable BMP text.
			s := decodeUTF16BE(raw)
			if isMostlyPrintable(s) {
				return s
			}
		}
	}
	var sb strings.Builder
	sb.Grow(len(raw))
	for _, b := range raw {
		if f != nil && f.hasEnc {
			if r := f.encoding[b]; r != 0 {
				sb.WriteRune(r)
				continue
			}
		}
		if r := winAnsiTable[b]; r != 0 {
			sb.WriteRune(r)
		} else if b >= 0x20 && b < 0x7F {
			sb.WriteByte(b)
		} else if b == '\t' || b == '\n' || b == '\r' {
			sb.WriteByte(' ')
		}
	}
	return sb.String()
}

func parseToUnicodeCMap(data []byte) *toUnicodeCMap {
	cm := &toUnicodeCMap{chars: map[codeKey]string{}}
	tokens := tokenizeCMap(data)
	for i := 0; i < len(tokens); i++ {
		switch tokens[i] {
		case "begincodespacerange":
			for i++; i < len(tokens) && tokens[i] != "endcodespacerange"; {
				if i+1 >= len(tokens) {
					break
				}
				loBytes, ok1 := parseHexToken(tokens[i])
				hiBytes, ok2 := parseHexToken(tokens[i+1])
				if !ok1 || !ok2 {
					i++
					continue
				}
				if len(loBytes) > 0 && len(loBytes) == len(hiBytes) && len(loBytes) <= 4 {
					cm.spaces = append(cm.spaces, codespaceRange{
						length: len(loBytes),
						lo:     bytesToUint32(loBytes),
						hi:     bytesToUint32(hiBytes),
					})
				}
				i += 2
			}
		case "beginbfchar":
			for i++; i < len(tokens) && tokens[i] != "endbfchar"; {
				if i+1 >= len(tokens) {
					break
				}
				src, ok1 := parseHexToken(tokens[i])
				dst, ok2 := parseHexToken(tokens[i+1])
				if !ok1 || !ok2 {
					i++
					continue
				}
				if len(src) > 0 && len(src) <= 4 {
					cm.chars[codeKey{length: len(src), code: bytesToUint32(src)}] = decodeUTF16BE(dst)
				}
				i += 2
			}
		case "beginbfrange":
			for i++; i < len(tokens) && tokens[i] != "endbfrange"; {
				if i+2 >= len(tokens) {
					break
				}
				loBytes, ok1 := parseHexToken(tokens[i])
				hiBytes, ok2 := parseHexToken(tokens[i+1])
				if !ok1 || !ok2 || len(loBytes) == 0 || len(loBytes) != len(hiBytes) || len(loBytes) > 4 {
					i++
					continue
				}
				lo := bytesToUint32(loBytes)
				hi := bytesToUint32(hiBytes)
				codeLen := len(loBytes)
				if tokens[i+2] == "[" {
					i += 3
					code := lo
					for i < len(tokens) && tokens[i] != "]" {
						if dst, ok := parseHexToken(tokens[i]); ok && code <= hi {
							cm.chars[codeKey{length: codeLen, code: code}] = decodeUTF16BE(dst)
							code++
						}
						i++
					}
					if i < len(tokens) && tokens[i] == "]" {
						i++
					}
				} else {
					dstStart, ok3 := parseHexToken(tokens[i+2])
					i += 3
					if !ok3 || len(dstStart) == 0 || hi < lo {
						continue
					}
					count := hi - lo + 1
					if count > maxBFRangeEntries {
						count = maxBFRangeEntries
					}
					dst := append([]byte(nil), dstStart...)
					for step := uint32(0); step < count; step++ {
						cm.chars[codeKey{length: codeLen, code: lo + step}] = decodeUTF16BE(dst)
						incrementBigEndian(dst)
					}
				}
			}
		}
	}
	seenLen := map[int]bool{}
	for _, s := range cm.spaces {
		if !seenLen[s.length] {
			seenLen[s.length] = true
			cm.lengths = append(cm.lengths, s.length)
		}
	}
	for k := range cm.chars {
		if !seenLen[k.length] {
			seenLen[k.length] = true
			cm.lengths = append(cm.lengths, k.length)
		}
	}
	// Try longer code widths first when matching against known entries.
	slices.SortFunc(cm.lengths, func(a, b int) int { return b - a })
	return cm
}

func (cm *toUnicodeCMap) decode(raw []byte) string {
	var sb strings.Builder
	for i := 0; i < len(raw); {
		matched := false
		// First prefer an exact codespace match whose code is mapped.
		if len(cm.spaces) > 0 {
			for _, sp := range cm.spaces {
				if i+sp.length > len(raw) {
					continue
				}
				code := bytesToUint32(raw[i : i+sp.length])
				if code < sp.lo || code > sp.hi {
					continue
				}
				if s, ok := cm.chars[codeKey{length: sp.length, code: code}]; ok {
					sb.WriteString(s)
					i += sp.length
					matched = true
					break
				}
			}
		}
		if matched {
			continue
		}
		for _, length := range cm.lengths {
			if i+length > len(raw) {
				continue
			}
			code := bytesToUint32(raw[i : i+length])
			if s, ok := cm.chars[codeKey{length: length, code: code}]; ok {
				sb.WriteString(s)
				i += length
				matched = true
				break
			}
		}
		if matched {
			continue
		}
		// Advance by codespace width if within codespace, else 1 byte.
		step := 1
		for _, sp := range cm.spaces {
			if i+sp.length <= len(raw) {
				code := bytesToUint32(raw[i : i+sp.length])
				if code >= sp.lo && code <= sp.hi {
					step = sp.length
					break
				}
			}
		}
		if step == 1 && raw[i] >= 0x20 && raw[i] < 0x7F {
			sb.WriteByte(raw[i])
		}
		i += step
	}
	return sb.String()
}

func tokenizeCMap(data []byte) []string {
	var tokens []string
	for i := 0; i < len(data); {
		i = skipWSAndComments(data, i)
		if i >= len(data) {
			break
		}
		switch data[i] {
		case '<':
			if i+1 < len(data) && data[i+1] == '<' {
				tokens = append(tokens, "<<")
				i += 2
				continue
			}
			end := bytes.IndexByte(data[i+1:], '>')
			if end < 0 {
				return tokens
			}
			tokens = append(tokens, string(data[i:i+end+2]))
			i += end + 2
		case '>':
			if i+1 < len(data) && data[i+1] == '>' {
				tokens = append(tokens, ">>")
				i += 2
			} else {
				i++
			}
		case '[', ']':
			tokens = append(tokens, string(data[i]))
			i++
		case '/':
			start := i
			i++
			for i < len(data) && !isPDFDelimiterOrWS(data[i]) {
				i++
			}
			tokens = append(tokens, string(data[start:i]))
		case '(':
			p := parser{data: data, pos: i}
			_, _ = p.parseLiteralString()
			i = p.pos
		default:
			start := i
			for i < len(data) && !isPDFDelimiterOrWS(data[i]) {
				i++
			}
			if i == start {
				i++
				continue
			}
			tokens = append(tokens, string(data[start:i]))
		}
	}
	return tokens
}

func parseHexToken(tok string) ([]byte, bool) {
	if len(tok) < 2 || tok[0] != '<' || tok[len(tok)-1] != '>' {
		return nil, false
	}
	inner := tok[1 : len(tok)-1]
	clean := make([]byte, 0, len(inner))
	for i := 0; i < len(inner); i++ {
		if !isWS(inner[i]) {
			clean = append(clean, inner[i])
		}
	}
	if len(clean)%2 == 1 {
		clean = append(clean, '0')
	}
	out := make([]byte, hex.DecodedLen(len(clean)))
	if _, err := hex.Decode(out, clean); err != nil {
		return nil, false
	}
	return out, true
}

func bytesToUint32(b []byte) uint32 {
	var v uint32
	for _, x := range b {
		v = (v << 8) | uint32(x)
	}
	return v
}

func incrementBigEndian(b []byte) {
	for i := len(b) - 1; i >= 0; i-- {
		b[i]++
		if b[i] != 0 {
			return
		}
	}
}

func decodeUTF16BE(data []byte) string {
	if len(data) == 0 {
		return ""
	}
	if len(data) == 1 {
		if data[0] == 0 {
			return ""
		}
		return string(rune(data[0]))
	}
	n := len(data) / 2
	u16 := make([]uint16, n)
	for i := range n {
		u16[i] = binary.BigEndian.Uint16(data[i*2 : i*2+2])
	}
	runes := utf16.Decode(u16)
	var sb strings.Builder
	sb.Grow(len(runes))
	for _, r := range runes {
		if r != 0 {
			sb.WriteRune(r)
		}
	}
	return sb.String()
}

func isMostlyPrintable(s string) bool {
	if s == "" {
		return false
	}
	total, printable := 0, 0
	for _, r := range s {
		total++
		if r == '\n' || r == '\r' || r == '\t' || (r >= 0x20 && r != utf8.RuneError) {
			printable++
		}
	}
	return total > 0 && printable*4 >= total*3
}

// --- Content stream interpreter ---

type textCollector struct {
	buf       strings.Builder
	limit     int
	truncated bool
}

func (c *textCollector) writeString(s string) {
	if c.truncated || s == "" {
		return
	}
	for _, r := range s {
		if r == 0 || r == utf8.RuneError {
			continue
		}
		n := utf8.RuneLen(r)
		if c.limit > 0 && c.buf.Len()+n > c.limit {
			c.truncated = true
			return
		}
		c.buf.WriteRune(r)
	}
}

func (c *textCollector) endsWithSpaceOrNewline() bool {
	s := c.buf.String()
	if s == "" {
		return true
	}
	last := s[len(s)-1]
	return last == ' ' || last == '\n' || last == '\t'
}

func (c *textCollector) ensureNewline() {
	s := c.buf.String()
	if s == "" || s[len(s)-1] == '\n' {
		return
	}
	c.writeString("\n")
}

func (c *textCollector) ensureSpace() {
	if !c.endsWithSpaceOrNewline() {
		c.writeString(" ")
	}
}

func (d *document) runContentStream(stream []byte, resources pdfDict, out *textCollector, depth int, visited map[int]bool) {
	if out.truncated || depth > maxXObjectDepth {
		return
	}
	fontDict := pdfDict(nil)
	xobjDict := pdfDict(nil)
	if resources != nil {
		fontDict = d.resolveDict(resources["Font"])
		xobjDict = d.resolveDict(resources["XObject"])
	}

	p := parser{data: stream, pos: 0}
	var operands []pdfValue

	var currentFont *pdfFont
	fontSize := 12.0
	leading := 0.0
	inText := false
	hasTextPos := false
	var tx, ty, prevY float64
	emittedInBlock := false

	appendDecoded := func(raw []byte) {
		text := currentFont.decode(raw)
		if text != "" {
			out.writeString(text)
			emittedInBlock = true
		}
	}

	for !out.truncated {
		p.pos = skipWSAndComments(p.data, p.pos)
		if p.pos >= len(p.data) {
			break
		}
		tok, isOp, ok := p.parseContentToken()
		if !ok {
			break
		}
		if !isOp {
			operands = append(operands, tok)
			if len(operands) > 256 {
				operands = operands[len(operands)-64:]
			}
			continue
		}
		op := string(tok.(pdfName))
		switch op {
		case "BT":
			inText = true
			tx, ty = 0, 0
			emittedInBlock = false
		case "ET":
			if emittedInBlock {
				out.ensureNewline()
			}
			inText = false
			hasTextPos = false
			emittedInBlock = false
		case "Tf":
			if len(operands) >= 2 {
				fontName := nameOf(operands[len(operands)-2])
				if sz, ok := operands[len(operands)-1].(pdfNumber); ok && sz != 0 {
					fontSize = math.Abs(float64(sz))
				}
				if fontDict != nil {
					currentFont = d.loadFont(fontDict[fontName])
				} else {
					currentFont = nil
				}
			}
		case "TL":
			if len(operands) >= 1 {
				if l, ok := operands[len(operands)-1].(pdfNumber); ok {
					leading = float64(l)
				}
			}
		case "Td", "TD":
			if inText && len(operands) >= 2 {
				dx, ok1 := operands[len(operands)-2].(pdfNumber)
				dy, ok2 := operands[len(operands)-1].(pdfNumber)
				if ok1 && ok2 {
					if op == "TD" {
						leading = -float64(dy)
					}
					tx += float64(dx)
					ty += float64(dy)
					if hasTextPos && emittedInBlock {
						lineThresh := max(1.0, fontSize*0.35)
						if math.Abs(float64(dy)) > lineThresh {
							out.ensureNewline()
						} else if float64(dx) > max(1.5, fontSize*0.25) {
							out.ensureSpace()
						}
					}
					prevY = ty
					hasTextPos = true
				}
			}
		case "Tm":
			if inText && len(operands) >= 6 {
				a, _ := operands[len(operands)-6].(pdfNumber)
				e, okE := operands[len(operands)-2].(pdfNumber)
				f, okF := operands[len(operands)-1].(pdfNumber)
				if okE && okF {
					newX, newY := float64(e), float64(f)
					scale := math.Abs(float64(a))
					if scale == 0 {
						scale = 1
					}
					if hasTextPos && emittedInBlock {
						lineThresh := max(1.0, fontSize*scale*0.35)
						if math.Abs(newY-prevY) > lineThresh {
							out.ensureNewline()
						} else if newX-tx > max(1.5, fontSize*scale*0.25) {
							out.ensureSpace()
						}
					}
					tx, ty, prevY = newX, newY, newY
					hasTextPos = true
				}
			}
		case "T*":
			if inText {
				ty -= leading
				prevY = ty
				if emittedInBlock {
					out.ensureNewline()
				}
				hasTextPos = true
			}
		case "Tj":
			if len(operands) >= 1 {
				if raw, ok := operands[len(operands)-1].(pdfString); ok {
					appendDecoded(raw)
				}
			}
		case "'":
			if emittedInBlock {
				out.ensureNewline()
			}
			if len(operands) >= 1 {
				if raw, ok := operands[len(operands)-1].(pdfString); ok {
					appendDecoded(raw)
				}
			}
		case "\"":
			if emittedInBlock {
				out.ensureNewline()
			}
			if len(operands) >= 3 {
				if raw, ok := operands[len(operands)-1].(pdfString); ok {
					appendDecoded(raw)
				}
			}
		case "TJ":
			if len(operands) >= 1 {
				if arr, ok := operands[len(operands)-1].(pdfArray); ok {
					for _, elem := range arr {
						switch v := elem.(type) {
						case pdfString:
							appendDecoded(v)
						case pdfNumber:
							if float64(v) < -120 {
								out.ensureSpace()
							}
						}
					}
				}
			}
		case "Do":
			if len(operands) >= 1 && xobjDict != nil {
				name := nameOf(operands[len(operands)-1])
				if refVal, exists := xobjDict[name]; exists {
					objNum := -1
					if ref, ok := refVal.(pdfRef); ok {
						if visited[ref.num] {
							operands = operands[:0]
							continue
						}
						objNum = ref.num
					}
					if stm, ok := d.resolve(refVal).(pdfStream); ok && nameOf(d.resolve(stm.dict["Subtype"])) == "Form" {
						if objNum > 0 {
							visited[objNum] = true
						}
						if decoded, err := d.decodeStream(stm); err == nil {
							formRes := d.mergeResources(resources, d.resolveDict(stm.dict["Resources"]))
							d.runContentStream(decoded, formRes, out, depth+1, visited)
						}
						if objNum > 0 {
							delete(visited, objNum)
						}
					}
				}
			}
		case "BI":
			// Skip inline image data until EI operator.
			p.skipInlineImage()
		}
		operands = operands[:0]
	}
}

// --- Low-level PDF parser ---

type parser struct {
	data []byte
	pos  int
}

func (p *parser) parseValue() (pdfValue, bool) {
	p.pos = skipWSAndComments(p.data, p.pos)
	if p.pos >= len(p.data) {
		return nil, false
	}
	b := p.data[p.pos]
	switch {
	case b == '/':
		return p.parseName(), true
	case b == '(':
		return p.parseLiteralString()
	case b == '<':
		if p.pos+1 < len(p.data) && p.data[p.pos+1] == '<' {
			return p.parseDict()
		}
		return p.parseHexString()
	case b == '[':
		return p.parseArray()
	case b == '+' || b == '-' || b == '.' || isDigit(b):
		return p.parseNumberOrRef()
	default:
		start := p.pos
		for p.pos < len(p.data) && !isPDFDelimiterOrWS(p.data[p.pos]) {
			p.pos++
		}
		word := string(p.data[start:p.pos])
		switch word {
		case "true":
			return pdfBool(true), true
		case "false":
			return pdfBool(false), true
		case "null":
			return pdfNull{}, true
		case "":
			return nil, false
		default:
			return pdfName(word), true
		}
	}
}

func (p *parser) parseContentToken() (val pdfValue, isOp bool, ok bool) {
	p.pos = skipWSAndComments(p.data, p.pos)
	if p.pos >= len(p.data) {
		return nil, false, false
	}
	b := p.data[p.pos]
	switch {
	case b == '/':
		return p.parseName(), false, true
	case b == '(':
		v, parsed := p.parseLiteralString()
		return v, false, parsed
	case b == '<':
		if p.pos+1 < len(p.data) && p.data[p.pos+1] == '<' {
			v, parsed := p.parseDict()
			return v, false, parsed
		}
		v, parsed := p.parseHexString()
		return v, false, parsed
	case b == '[':
		v, parsed := p.parseArray()
		return v, false, parsed
	case b == '+' || b == '-' || b == '.' || isDigit(b):
		v, parsed := p.parseNumberOnly()
		if parsed {
			return v, false, true
		}
		// Malformed numeric token; skip byte to avoid spinning.
		p.pos++
		return nil, false, true
	default:
		start := p.pos
		for p.pos < len(p.data) && !isPDFDelimiterOrWS(p.data[p.pos]) {
			p.pos++
		}
		if p.pos == start {
			p.pos++
			return nil, false, true
		}
		word := string(p.data[start:p.pos])
		switch word {
		case "true":
			return pdfBool(true), false, true
		case "false":
			return pdfBool(false), false, true
		case "null":
			return pdfNull{}, false, true
		default:
			return pdfName(word), true, true
		}
	}
}

func (p *parser) parseName() pdfName {
	p.pos++ // skip '/'
	var out []byte
	for p.pos < len(p.data) && !isPDFDelimiterOrWS(p.data[p.pos]) {
		if p.data[p.pos] == '#' && p.pos+2 < len(p.data) {
			if hi, ok1 := hexNibble(p.data[p.pos+1]); ok1 {
				if lo, ok2 := hexNibble(p.data[p.pos+2]); ok2 {
					out = append(out, hi<<4|lo)
					p.pos += 3
					continue
				}
			}
		}
		out = append(out, p.data[p.pos])
		p.pos++
	}
	return pdfName(out)
}

func (p *parser) parseLiteralString() (pdfString, bool) {
	p.pos++ // skip '('
	var out []byte
	depth := 1
	for p.pos < len(p.data) && depth > 0 {
		b := p.data[p.pos]
		p.pos++
		switch b {
		case '(':
			depth++
			out = append(out, b)
		case ')':
			depth--
			if depth > 0 {
				out = append(out, b)
			}
		case '\\':
			if p.pos >= len(p.data) {
				break
			}
			esc := p.data[p.pos]
			p.pos++
			switch esc {
			case 'n':
				out = append(out, '\n')
			case 'r':
				out = append(out, '\r')
			case 't':
				out = append(out, '\t')
			case 'b':
				out = append(out, '\b')
			case 'f':
				out = append(out, '\f')
			case '(', ')', '\\':
				out = append(out, esc)
			case '\r':
				if p.pos < len(p.data) && p.data[p.pos] == '\n' {
					p.pos++
				}
			case '\n':
				// Line continuation.
			default:
				if esc >= '0' && esc <= '7' {
					val := int(esc - '0')
					for range 2 {
						if p.pos < len(p.data) && p.data[p.pos] >= '0' && p.data[p.pos] <= '7' {
							val = val*8 + int(p.data[p.pos]-'0')
							p.pos++
						} else {
							break
						}
					}
					out = append(out, byte(val&0xFF))
				} else {
					out = append(out, esc)
				}
			}
		case '\r':
			// Normalize unescaped CR / CRLF in literal strings to LF per spec.
			if p.pos < len(p.data) && p.data[p.pos] == '\n' {
				p.pos++
			}
			out = append(out, '\n')
		default:
			out = append(out, b)
		}
	}
	return pdfString(out), true
}

func (p *parser) parseHexString() (pdfString, bool) {
	p.pos++ // skip '<'
	var nibbles []byte
	for p.pos < len(p.data) {
		b := p.data[p.pos]
		p.pos++
		if b == '>' {
			break
		}
		if isWS(b) {
			continue
		}
		nibbles = append(nibbles, b)
	}
	if len(nibbles)%2 == 1 {
		nibbles = append(nibbles, '0')
	}
	out := make([]byte, hex.DecodedLen(len(nibbles)))
	if _, err := hex.Decode(out, nibbles); err != nil {
		return pdfString(nil), true
	}
	return pdfString(out), true
}

func (p *parser) parseArray() (pdfArray, bool) {
	p.pos++ // skip '['
	var items pdfArray
	for {
		p.pos = skipWSAndComments(p.data, p.pos)
		if p.pos >= len(p.data) {
			return items, true
		}
		if p.data[p.pos] == ']' {
			p.pos++
			return items, true
		}
		val, ok := p.parseValue()
		if !ok {
			return items, true
		}
		items = append(items, val)
	}
}

func (p *parser) parseDict() (pdfDict, bool) {
	p.pos += 2 // skip "<<"
	dict := pdfDict{}
	for {
		p.pos = skipWSAndComments(p.data, p.pos)
		if p.pos >= len(p.data) {
			return dict, true
		}
		if p.data[p.pos] == '>' && p.pos+1 < len(p.data) && p.data[p.pos+1] == '>' {
			p.pos += 2
			return dict, true
		}
		if p.data[p.pos] != '/' {
			// Skip unexpected token to avoid infinite loop.
			p.pos = advanceToken(p.data, p.pos)
			continue
		}
		key := string(p.parseName())
		val, ok := p.parseValue()
		if !ok {
			return dict, true
		}
		dict[key] = val
	}
}

func (p *parser) parseNumberOnly() (pdfNumber, bool) {
	start := p.pos
	for p.pos < len(p.data) && !isPDFDelimiterOrWS(p.data[p.pos]) {
		p.pos++
	}
	f, err := strconv.ParseFloat(string(p.data[start:p.pos]), 64)
	if err != nil {
		p.pos = start
		return 0, false
	}
	return pdfNumber(f), true
}

func (p *parser) parseNumberOrRef() (pdfValue, bool) {
	start := p.pos
	num, ok := p.parseNumberOnly()
	if !ok {
		p.pos = advanceToken(p.data, start)
		return nil, false
	}
	// Look ahead for "<int> <int> R" indirect reference.
	if float64(int(num)) == float64(num) && int(num) > 0 {
		saved := p.pos
		p.pos = skipWSAndComments(p.data, p.pos)
		if p.pos < len(p.data) && isDigit(p.data[p.pos]) {
			if gen, okGen := p.parseNumberOnly(); okGen && float64(int(gen)) == float64(gen) && int(gen) >= 0 {
				p.pos = skipWSAndComments(p.data, p.pos)
				if hasKeywordAt(p.data, p.pos, "R") {
					p.pos++
					return pdfRef{num: int(num), gen: int(gen)}, true
				}
			}
		}
		p.pos = saved
	}
	return num, true
}

func (p *parser) skipInlineImage() {
	// Skip from BI through ID ... EI.
	for p.pos < len(p.data) {
		p.pos = skipWSAndComments(p.data, p.pos)
		if hasKeywordAt(p.data, p.pos, "ID") {
			p.pos += 2
			break
		}
		p.pos = advanceToken(p.data, p.pos)
	}
	for p.pos+2 <= len(p.data) {
		if isWS(p.data[p.pos]) && p.pos+3 <= len(p.data) && p.data[p.pos+1] == 'E' && p.data[p.pos+2] == 'I' &&
			(p.pos+3 == len(p.data) || isPDFDelimiterOrWS(p.data[p.pos+3])) {
			p.pos += 3
			return
		}
		p.pos++
	}
	p.pos = len(p.data)
}

// --- Lexing & text helpers ---

func isDigit(b byte) bool { return b >= '0' && b <= '9' }

func isWS(b byte) bool {
	return b == 0 || b == '\t' || b == '\n' || b == '\f' || b == '\r' || b == ' '
}

func isPDFDelimiterOrWS(b byte) bool {
	if isWS(b) {
		return true
	}
	switch b {
	case '(', ')', '<', '>', '[', ']', '{', '}', '/', '%':
		return true
	}
	return false
}

func skipWS(data []byte, pos int) int {
	for pos < len(data) && isWS(data[pos]) {
		pos++
	}
	return pos
}

func skipWSAndComments(data []byte, pos int) int {
	for pos < len(data) {
		if isWS(data[pos]) {
			pos++
			continue
		}
		if data[pos] == '%' {
			for pos < len(data) && data[pos] != '\n' && data[pos] != '\r' {
				pos++
			}
			continue
		}
		break
	}
	return pos
}

func hasKeywordAt(data []byte, pos int, kw string) bool {
	if pos < 0 || pos+len(kw) > len(data) {
		return false
	}
	if string(data[pos:pos+len(kw)]) != kw {
		return false
	}
	if pos+len(kw) < len(data) && !isPDFDelimiterOrWS(data[pos+len(kw)]) {
		return false
	}
	return true
}

func advanceToken(data []byte, pos int) int {
	if pos >= len(data) {
		return pos
	}
	if isPDFDelimiterOrWS(data[pos]) {
		return pos + 1
	}
	for pos < len(data) && !isPDFDelimiterOrWS(data[pos]) {
		pos++
	}
	return pos
}

func hexNibble(b byte) (byte, bool) {
	switch {
	case b >= '0' && b <= '9':
		return b - '0', true
	case b >= 'a' && b <= 'f':
		return b - 'a' + 10, true
	case b >= 'A' && b <= 'F':
		return b - 'A' + 10, true
	}
	return 0, false
}

func normalizeText(s string) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	lines := strings.Split(s, "\n")
	var out []string
	blankRun := 0
	for _, line := range lines {
		trimmed := strings.TrimRight(line, " \t")
		if trimmed == "" {
			if len(out) > 0 && blankRun < 1 {
				out = append(out, "")
				blankRun++
			}
			continue
		}
		blankRun = 0
		out = append(out, trimmed)
	}
	for len(out) > 0 && out[len(out)-1] == "" {
		out = out[:len(out)-1]
	}
	return strings.Join(out, "\n")
}

func trimUTF8(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	cut := maxBytes
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}

// --- Single-byte encodings & common Adobe glyph names ---

var winAnsiTable = func() [256]rune {
	var t [256]rune
	for i := 0x20; i <= 0xFF; i++ {
		t[i] = rune(i)
	}
	cp1252 := map[byte]rune{
		0x80: '€', 0x82: '‚', 0x83: 'ƒ', 0x84: '„', 0x85: '…', 0x86: '†', 0x87: '‡',
		0x88: 'ˆ', 0x89: '‰', 0x8A: 'Š', 0x8B: '‹', 0x8C: 'Œ', 0x8E: 'Ž',
		0x91: '‘', 0x92: '’', 0x93: '“', 0x94: '”', 0x95: '•', 0x96: '–', 0x97: '—',
		0x98: '˜', 0x99: '™', 0x9A: 'š', 0x9B: '›', 0x9C: 'œ', 0x9E: 'ž', 0x9F: 'Ÿ',
	}
	for b, r := range cp1252 {
		t[b] = r
	}
	return t
}()

var macRomanTable = func() [256]rune {
	var t [256]rune
	for i := 0x20; i <= 0x7E; i++ {
		t[i] = rune(i)
	}
	high := []rune{
		'Ä', 'Å', 'Ç', 'É', 'Ñ', 'Ö', 'Ü', 'á', 'à', 'â', 'ä', 'ã', 'å', 'ç', 'é', 'è',
		'ê', 'ë', 'í', 'ì', 'î', 'ï', 'ñ', 'ó', 'ò', 'ô', 'ö', 'õ', 'ú', 'ù', 'û', 'ü',
		'†', '°', '¢', '£', '§', '•', '¶', 'ß', '®', '©', '™', '´', '¨', '≠', 'Æ', 'Ø',
		'∞', '±', '≤', '≥', '¥', 'µ', '∂', '∑', '∏', 'π', '∫', 'ª', 'º', 'Ω', 'æ', 'ø',
		'¿', '¡', '¬', '√', 'ƒ', '≈', '∆', '«', '»', '…', ' ', 'À', 'Ã', 'Õ', 'Œ', 'œ',
		'–', '—', '“', '”', '‘', '’', '÷', '◊', 'ÿ', 'Ÿ', '⁄', '€', '‹', '›', 'ﬁ', 'ﬂ',
		'‡', '·', '‚', '„', '‰', 'Â', 'Ê', 'Á', 'Ë', 'È', 'Í', 'Î', 'Ï', 'Ì', 'Ó', 'Ô',
		0, 'Ò', 'Ú', 'Û', 'Ù', 'ı', 'ˆ', '˜', '¯', '˘', '˙', '˚', '¸', '˝', '˛', 'ˇ',
	}
	for i, r := range high {
		t[0x80+i] = r
	}
	return t
}()

func namedEncoding(name string) ([256]rune, bool) {
	switch name {
	case "WinAnsiEncoding", "PDFDocEncoding", "StandardEncoding":
		return winAnsiTable, true
	case "MacRomanEncoding":
		return macRomanTable, true
	}
	return [256]rune{}, false
}

var commonGlyphs = map[string]rune{
	"space": ' ', "exclam": '!', "quotedbl": '"', "numbersign": '#', "dollar": '$',
	"percent": '%', "ampersand": '&', "quotesingle": '\'', "parenleft": '(', "parenright": ')',
	"asterisk": '*', "plus": '+', "comma": ',', "hyphen": '-', "minus": '-', "period": '.',
	"slash": '/', "zero": '0', "one": '1', "two": '2', "three": '3', "four": '4',
	"five": '5', "six": '6', "seven": '7', "eight": '8', "nine": '9', "colon": ':',
	"semicolon": ';', "less": '<', "equal": '=', "greater": '>', "question": '?', "at": '@',
	"bracketleft": '[', "backslash": '\\', "bracketright": ']', "asciicircum": '^',
	"underscore": '_', "grave": '`', "braceleft": '{', "bar": '|', "braceright": '}',
	"asciitilde": '~', "bullet": '•', "endash": '–', "emdash": '—', "ellipsis": '…',
	"quoteleft": '‘', "quoteright": '’', "quotedblleft": '“', "quotedblright": '”',
	"Euro": '€', "copyright": '©', "registered": '®', "trademark": '™',
	"degree": '°', "plusminus": '±', "multiply": '×', "divide": '÷', "section": '§',
	"fi": 'ﬁ', "fl": 'ﬂ', "nbspace": ' ', "nonbreakingspace": ' ',
}

func glyphNameToRune(name string) rune {
	if len(name) == 1 && name[0] >= 0x20 && name[0] < 0x7F {
		return rune(name[0])
	}
	if r, ok := commonGlyphs[name]; ok {
		return r
	}
	if strings.HasPrefix(name, "uni") && len(name) == 7 {
		if v, err := strconv.ParseUint(name[3:], 16, 32); err == nil {
			return rune(v)
		}
	}
	if strings.HasPrefix(name, "u") && len(name) >= 5 && len(name) <= 7 {
		if v, err := strconv.ParseUint(name[1:], 16, 32); err == nil {
			return rune(v)
		}
	}
	return 0
}
