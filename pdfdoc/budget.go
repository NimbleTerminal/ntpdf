package pdfdoc

// This preflight is deliberately stricter than a repairing PDF reader. It
// follows stream lengths and filter arrays, and fails closed on constructs it
// cannot budget. It never asks the PDF library to allocate a decoded stream.
import (
	"bytes"
	"compress/zlib"
	"context"
	"encoding/ascii85"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"image/jpeg"
	"io"
	"math"
	"regexp"
	"strconv"
	"strings"
	"time"

	"nimbleterminal.dev/ntpdf/native/crypt"
	"nimbleterminal.dev/ntpdf/native/filter"
)

var (
	errPDFStreamLimit   = errors.New("PDF decoded streams exceed size limit")
	errPDFStreamTimeout = errors.New("PDF stream decoding timed out")
)

type pdfName string
type pdfString struct {
	raw []byte
	hex bool
}
type pdfRef struct{ id, gen int64 }
type pdfDict map[string]any
type pdfStreamObject struct{}
type pdfObjDef struct {
	offset int64
	val    any
}
type pdfPendingStream struct {
	ref    pdfRef
	offset int64
	hasObj bool
	dict   pdfDict
	raw    []byte
}
type pdfSyntax struct {
	data        []byte
	pos, tokens int
	until       time.Time
}

func pdfSpace(c byte) bool { return c == 0 || c == 9 || c == 10 || c == 12 || c == 13 || c == 32 }
func pdfDelim(c byte) bool { return pdfSpace(c) || strings.ContainsRune("()<>[]{}/%", rune(c)) }
func (p *pdfSyntax) skip() {
	for p.pos < len(p.data) {
		if pdfSpace(p.data[p.pos]) {
			p.pos++
			continue
		}
		if p.data[p.pos] == '%' {
			for p.pos < len(p.data) && p.data[p.pos] != '\n' && p.data[p.pos] != '\r' {
				p.pos++
			}
			continue
		}
		break
	}
}
func (p *pdfSyntax) value(depth int) (any, error) {
	p.skip()
	p.tokens++
	if depth > 64 || p.tokens > 1<<20 || time.Now().After(p.until) {
		return nil, errors.New("PDF syntax work limit exceeded")
	}
	if p.pos == len(p.data) {
		return nil, io.EOF
	}
	start := p.pos
	c := p.data[p.pos]
	p.pos++
	switch c {
	case '(':
		contentStart := p.pos
		level := 1
		for p.pos < len(p.data) && level > 0 {
			c = p.data[p.pos]
			p.pos++
			switch c {
			case '\\':
				if p.pos < len(p.data) {
					p.pos++
				}
			case '(':
				level++
			case ')':
				level--
			}
			if level > 64 {
				return nil, errors.New("PDF string nesting exceeds limit")
			}
		}
		if level != 0 {
			return nil, io.ErrUnexpectedEOF
		}
		return pdfString{raw: p.data[contentStart : p.pos-1]}, nil
	case '<':
		if p.pos < len(p.data) && p.data[p.pos] == '<' {
			p.pos++
			d := pdfDict{}
			for {
				p.skip()
				if bytes.HasPrefix(p.data[p.pos:], []byte(">>")) {
					p.pos += 2
					if err := pdfDictionaryBudget(d); err != nil {
						return nil, err
					}
					return d, nil
				}
				k, err := p.value(depth + 1)
				if err != nil {
					return nil, err
				}
				key, ok := k.(pdfName)
				if !ok {
					return nil, errors.New("invalid PDF dictionary key")
				}
				v, err := p.value(depth + 1)
				if err != nil {
					return nil, err
				}
				if _, duplicate := d[string(key)]; duplicate && isBudgetCriticalDictKey(string(key)) {
					return nil, errors.New("ambiguous duplicate PDF dictionary key")
				}
				d[string(key)] = v
			}
		}
		contentStart := p.pos
		for p.pos < len(p.data) && p.data[p.pos] != '>' {
			p.pos++
		}
		if p.pos == len(p.data) {
			return nil, io.ErrUnexpectedEOF
		}
		p.pos++
		return pdfString{raw: p.data[contentStart : p.pos-1], hex: true}, nil
	case '[':
		var a []any
		for {
			p.skip()
			if p.pos < len(p.data) && p.data[p.pos] == ']' {
				p.pos++
				return a, nil
			}
			v, err := p.value(depth + 1)
			if err != nil {
				return nil, err
			}
			a = append(a, v)
		}
	case '/':
		start = p.pos
		for p.pos < len(p.data) && !pdfDelim(p.data[p.pos]) {
			p.pos++
		}
		raw := p.data[start:p.pos]
		var out strings.Builder
		for i := 0; i < len(raw); i++ {
			if raw[i] == '#' {
				if i+2 >= len(raw) {
					return nil, errors.New("invalid escaped PDF name")
				}
				b, err := hex.DecodeString(string(raw[i+1 : i+3]))
				if err != nil {
					return nil, err
				}
				out.WriteByte(b[0])
				i += 2
			} else {
				out.WriteByte(raw[i])
			}
		}
		return pdfName(out.String()), nil
	}
	for p.pos < len(p.data) && !pdfDelim(p.data[p.pos]) {
		p.pos++
	}
	word := string(p.data[start:p.pos])
	if n, err := strconv.ParseInt(word, 10, 64); err == nil {
		// Look ahead for an indirect reference, without consuming ordinary numbers.
		saved := p.pos
		p.skip()
		s := p.pos
		for p.pos < len(p.data) && !pdfDelim(p.data[p.pos]) {
			p.pos++
		}
		gen, e := strconv.ParseInt(string(p.data[s:p.pos]), 10, 64)
		p.skip()
		if e == nil && p.pos < len(p.data) && p.data[p.pos] == 'R' && (p.pos+1 == len(p.data) || pdfDelim(p.data[p.pos+1])) {
			p.pos++
			return pdfRef{n, gen}, nil
		}
		p.pos = saved
		return n, nil
	}
	return word, nil
}

// Indirect integer lengths are common. Ambiguous definitions are rejected:
// preflight must not select a different value than the downstream xref reader.
var pdfFinalXref = regexp.MustCompile(`startxref[\x00\t\n\f\r ]+[0-9]+[\x00\t\n\f\r ]+%%EOF[\x00\t\n\f\r ]*$`)

func isHorizTabOrSpace(c byte) bool { return c == ' ' || c == '\t' }
func isASCIIDigit(c byte) bool      { return c >= '0' && c <= '9' }

// scanIndirectIntegers locates all `id gen obj n endobj` indirect integer
// definitions in data by jumping directly to "endobj" markers via bytes.Index,
// avoiding regex NFA backtracking across large stream payloads.
func scanIndirectIntegers(data []byte, limit int) ([][3][]byte, error) {
	var out [][3][]byte
	marker := []byte("endobj")
	searchFrom := 0
	for searchFrom < len(data) {
		rel := bytes.Index(data[searchFrom:], marker)
		if rel < 0 {
			break
		}
		endPos := searchFrom + rel
		searchFrom = endPos + len(marker)

		p := endPos
		// [\x00\t\n\f\r ]+ before endobj
		spEnd := p
		for p > 0 && pdfSpace(data[p-1]) {
			p--
		}
		if p == spEnd {
			continue
		}
		// ([0-9]+) integer value
		nEnd := p
		for p > 0 && isASCIIDigit(data[p-1]) {
			p--
		}
		if p == nEnd {
			continue
		}
		nBytes := data[p:nEnd]

		// [\x00\t\n\f\r ]+ after obj
		sp2End := p
		for p > 0 && pdfSpace(data[p-1]) {
			p--
		}
		if p == sp2End {
			continue
		}
		// literal "obj"
		if p < 3 || data[p-3] != 'o' || data[p-2] != 'b' || data[p-1] != 'j' {
			continue
		}
		p -= 3

		// [ \t]+ before obj
		ws1End := p
		for p > 0 && isHorizTabOrSpace(data[p-1]) {
			p--
		}
		if p == ws1End {
			continue
		}
		// ([0-9]+) generation
		genEnd := p
		for p > 0 && isASCIIDigit(data[p-1]) {
			p--
		}
		if p == genEnd {
			continue
		}
		genBytes := data[p:genEnd]

		// [ \t]+ between id and gen
		ws2End := p
		for p > 0 && isHorizTabOrSpace(data[p-1]) {
			p--
		}
		if p == ws2End {
			continue
		}
		// ([0-9]+) object id
		idEnd := p
		for p > 0 && isASCIIDigit(data[p-1]) {
			p--
		}
		if p == idEnd {
			continue
		}
		idBytes := data[p:idEnd]

		// [ \t]* to line start (^ or \r or \n)
		for p > 0 && isHorizTabOrSpace(data[p-1]) {
			p--
		}
		if p > 0 && data[p-1] != '\n' && data[p-1] != '\r' {
			continue
		}

		out = append(out, [3][]byte{idBytes, genBytes, nBytes})
		if len(out) > limit {
			return nil, errors.New("PDF has too many indirect integers")
		}
	}
	return out, nil
}

type pdfStreamBudget struct {
	objects             map[int64]pdfRef
	objectDefsByOffset  map[int64]any
	objectDefs          map[pdfRef][]pdfObjDef
	pendingStreams      []pdfPendingStream
	xrefSections        map[int64]*pdfXrefSection
	activeXref          map[int64]pdfSectionEntry
	mergedTrailer       pdfDict
	xrefBuilt           bool
	objStmValues        map[pdfRef]any
	references          []pdfXrefEntry
	objectStreams       map[int64][]int64
	current             pdfRef
	currentOffset       int64
	xrefOffsets         map[int64]bool
	xrefTargets         []pdfXrefTarget
	lastStartXref       int
	lastStartXrefTarget pdfXrefTarget
	actualIntegers      map[pdfRef]int64
	usedIntegers        map[pdfRef]bool
	cryptHandler        *crypt.Handler
	encryptObjID        int

	total, maxStream, maxTotal, maxPixels int64
	until                                 time.Time
	integers                              map[pdfRef]int64
	hasLZW                                bool
}

func checkPDFStreams(data []byte, limits Limits) error {
	_, err := checkPDFStreamsDetailed(data, limits)
	return err
}

func checkPDFStreamsDetailed(data []byte, limits Limits) (bool, error) {
	return recoverParse("PDF stream preflight", func() (bool, error) { return checkPDFStreamSyntaxDetailed(data, limits) })
}

func checkPDFStreamSyntax(data []byte, limits Limits) error {
	_, err := checkPDFStreamSyntaxDetailed(data, limits)
	return err
}

func checkPDFStreamSyntaxDetailed(data []byte, limits Limits) (bool, error) {
	if !bytes.HasPrefix(data, []byte("%PDF-")) && bytes.Contains(data[:min(len(data), 1024)], []byte("%PDF-")) {
		return false, errors.New("PDF header is not at byte 0")
	}
	b := &pdfStreamBudget{
		maxStream: limits.maxStreamBytes(),
		maxTotal:  limits.maxInflatedBytes(),
		maxPixels: limits.maxImagePixels(),
		until:     limits.deadline(),
		integers:  map[pdfRef]int64{},
	}
	matches, err := scanIndirectIntegers(data, 65536)
	if err != nil {
		return false, err
	}
	for _, m := range matches {
		id, e1 := strconv.ParseInt(string(m[0]), 10, 64)
		gen, e2 := strconv.ParseInt(string(m[1]), 10, 64)
		n, e3 := strconv.ParseInt(string(m[2]), 10, 64)
		if e1 != nil || e2 != nil || e3 != nil {
			return false, errors.New("invalid PDF integer")
		}
		key := pdfRef{id, gen}
		if old, ok := b.integers[key]; ok && old != n {
			return false, errors.New("ambiguous PDF stream length")
		}
		b.integers[key] = n
	}
	if err := b.scan(data, 0); err != nil {
		return false, err
	}
	return b.hasLZW || b.cryptHandler != nil, nil
}

func (b *pdfStreamBudget) finish(data []byte) error {
	if bytes.HasPrefix(data, []byte("%PDF-")) {
		match := pdfFinalXref.FindIndex(data)
		if match == nil || match[0] != b.lastStartXref {
			return errors.New("PDF final cross-reference is not at a validated boundary")
		}
	}
	inflated := make([]bool, len(b.pendingStreams))
	for i, ps := range b.pendingStreams {
		if pdfHasName(ps.dict["Type"], "XRef") {
			if err := b.stream(ps, 0); err != nil {
				return err
			}
			inflated[i] = true
		}
	}
	if err := b.checkXrefTargets(); err != nil {
		return err
	}
	b.buildActiveXref()
	if err := b.initCrypt(); err != nil {
		return err
	}
	for i, ps := range b.pendingStreams {
		if inflated[i] {
			continue
		}
		if tVal, ok := b.resolve(ps.dict["Type"]); ok && pdfHasName(tVal, "ObjStm") {
			if err := b.stream(ps, 0); err != nil {
				return err
			}
			inflated[i] = true
		}
	}
	if err := b.checkReferences(); err != nil {
		return err
	}
	for i, ps := range b.pendingStreams {
		if inflated[i] {
			continue
		}
		if err := b.stream(ps, 0); err != nil {
			return err
		}
	}
	return nil
}

func (b *pdfStreamBudget) integer(v any) (int64, bool) {
	if r, ok := v.(pdfRef); ok {
		n, found := b.integers[r]
		if b.usedIntegers == nil {
			b.usedIntegers = map[pdfRef]bool{}
		}
		b.usedIntegers[r] = true
		return n, found
	}
	n, ok := v.(int64)
	return n, ok
}

func (b *pdfStreamBudget) resolvedInt(v any) (int64, bool) {
	rv, ok := b.resolve(v)
	if !ok {
		return 0, false
	}
	n, isInt := rv.(int64)
	return n, isInt
}

func (b *pdfStreamBudget) resolvedBool(v any) (bool, bool) {
	rv, ok := b.resolve(v)
	if !ok {
		return false, false
	}
	switch rv {
	case "true":
		return true, true
	case "false":
		return false, true
	default:
		return false, false
	}
}

func (b *pdfStreamBudget) scan(data []byte, depth int) error {
	if depth > 8 {
		return errors.New("PDF object streams nest too deeply")
	}
	if b.objects == nil {
		b.objects = map[int64]pdfRef{}
		b.objectDefsByOffset = map[int64]any{}
		b.objectDefs = map[pdfRef][]pdfObjDef{}
		b.xrefSections = map[int64]*pdfXrefSection{}
		b.objStmValues = map[pdfRef]any{}
		b.objectStreams = map[int64][]int64{}
		b.actualIntegers = map[pdfRef]int64{}
		b.xrefOffsets = map[int64]bool{}
		b.lastStartXref = -1
	}
	if b.maxPixels == 0 {
		b.maxPixels = DefaultMaxImagePixels
	}
	p := &pdfSyntax{data: data, until: b.until}
	var previous any
	var currentObjValue any
	var lastClassicSection *pdfXrefSection
	expectValue := false
	activeObject := false
	strict := bytes.HasPrefix(data, []byte("%PDF-"))
	expectTrailer, expectXref := false, false
	var history [2]any
	var offsets [2]int
	for {
		p.skip()
		start := p.pos
		v, err := p.value(0)
		if err == io.EOF {
			if strict && activeObject {
				return errors.New("unterminated PDF object")
			}
			if depth == 0 {
				return b.finish(data)
			}
			return nil
		}
		if err != nil {
			return err
		}
		wasValue := expectValue
		if strict && activeObject && !wasValue && !pdfWord(v, "stream") && !pdfWord(v, "endobj") {
			return errors.New("PDF object has trailing syntax")
		}
		if pdfWord(v, "endobj") {
			if activeObject {
				b.objectDefsByOffset[b.currentOffset] = currentObjValue
				b.objectDefs[b.current] = append(b.objectDefs[b.current], pdfObjDef{
					offset: b.currentOffset,
					val:    currentObjValue,
				})
				currentObjValue = nil
			}
			activeObject = false
		}
		if expectTrailer {
			d, ok := v.(pdfDict)
			if !ok {
				return errors.New("invalid PDF trailer")
			}
			if lastClassicSection != nil {
				lastClassicSection.trailer = d
				lastClassicSection = nil
			}
			if err := b.xrefPointers(d); err != nil {
				return err
			}
			expectTrailer = false
		}
		if expectXref {
			offset, ok := v.(int64)
			if !ok || offset < 0 {
				return fmt.Errorf("invalid PDF startxref at byte %d", b.lastStartXref)
			}
			b.lastStartXrefTarget = pdfXrefTarget{
				source: fmt.Sprintf("startxref %d at byte %d", offset, b.lastStartXref),
				offset: offset,
			}
			expectXref = false
		}
		if keyword, ok := v.(string); ok && keyword == "startxref" {
			b.lastStartXref = start
			expectXref = true
		}
		if expectValue {
			if err := b.recordInteger(b.current, v); err != nil {
				return err
			}
			currentObjValue = v
			expectValue = false
		}
		if keyword, ok := v.(string); ok && keyword == "obj" {
			id, ok1 := history[0].(int64)
			gen, ok2 := history[1].(int64)
			if !ok1 || !ok2 || id < 0 || id > 1<<20 || gen < 0 || gen > 65535 {
				return errors.New("invalid PDF object header")
			}
			activeObject = true
			b.current = pdfRef{id, gen}
			b.currentOffset = int64(offsets[0])
			b.objects[int64(offsets[0])] = b.current
			expectValue = true
		}
		history[0], history[1] = history[1], v
		offsets[0], offsets[1] = offsets[1], start
		if keyword, ok := v.(string); ok && keyword == "xref" {
			b.xrefOffsets[int64(start)] = true
			expectTrailer = true
			sec, err := p.xref(b, int64(start))
			if err != nil {
				return err
			}
			lastClassicSection = sec
			previous = nil
			continue
		}
		if keyword, ok := v.(string); !ok || keyword != "stream" {
			previous = v
			continue
		}
		if strict && !activeObject {
			return errors.New("PDF stream is outside an object")
		}
		d, ok := previous.(pdfDict)
		if !ok {
			return errors.New("PDF stream lacks a dictionary")
		}
		n, ok := b.integer(d["Length"])
		if !ok || n < 0 || n > int64(len(data)) {
			return errors.New("PDF stream length cannot be safely resolved")
		}
		if p.pos < len(data) && data[p.pos] == '\r' {
			p.pos++
			if p.pos < len(data) && data[p.pos] == '\n' {
				p.pos++
			}
		} else if p.pos < len(data) && data[p.pos] == '\n' {
			p.pos++
		} else {
			return errors.New("invalid PDF stream newline")
		}
		if n > int64(len(data)-p.pos) {
			return io.ErrUnexpectedEOF
		}
		raw := data[p.pos : p.pos+int(n)]
		p.pos += int(n)
		end, err := p.value(0)
		if err != nil || end != "endstream" {
			return errors.New("PDF stream length does not match endstream")
		}
		if pdfHasName(d["Type"], "XRef") {
			b.xrefOffsets[b.currentOffset] = true
			if err := b.xrefPointers(d); err != nil {
				return err
			}
		}
		if activeObject {
			currentObjValue = pdfStreamObject{}
		}
		b.pendingStreams = append(b.pendingStreams, pdfPendingStream{
			ref:    b.current,
			offset: b.currentOffset,
			hasObj: activeObject,
			dict:   d,
			raw:    raw,
		})
		previous = nil
	}
}

func (b *pdfStreamBudget) stream(ps pdfPendingStream, _ int) error {
	d := ps.dict
	raw := ps.raw
	for _, extKey := range []string{"F", "FFilter", "FDecodeParms"} {
		extVal, ok := b.resolve(d[extKey])
		if !ok || !pdfNull(extVal) {
			return errors.New("external PDF file streams cannot be safely budgeted")
		}
	}
	fResolved, fok := b.resolve(d["Filter"])
	if !fok {
		return errors.New("indirect PDF filters cannot be safely budgeted")
	}
	var filters []any
	switch f := fResolved.(type) {
	case nil:
	case string:
		if f != "null" {
			return errors.New("invalid PDF filter")
		}
	case pdfName:
		filters = []any{f}
	case []any:
		filters = f
	default:
		return errors.New("indirect PDF filters cannot be safely budgeted")
	}
	if len(filters) > 8 {
		return errors.New("too many PDF stream filters")
	}
	dpResolved, dpok := b.resolve(d["DecodeParms"])
	if !dpok {
		return errors.New("indirect PDF decode parameters cannot be safely budgeted")
	}
	params := []any{dpResolved}
	if a, ok := dpResolved.([]any); ok {
		params = a
	}

	filterNames := make([]pdfName, len(filters))
	paramDicts := make([]pdfDict, len(filters))
	for i, f := range filters {
		fr, ok := b.resolve(f)
		if !ok {
			return errors.New("indirect PDF filters cannot be safely budgeted")
		}
		name, ok := fr.(pdfName)
		if !ok {
			return errors.New("invalid PDF filter")
		}
		filterNames[i] = name
		if i < len(params) {
			pr, pok := b.resolve(params[i])
			if !pok {
				return errors.New("indirect PDF decode parameters cannot be safely budgeted")
			}
			if !pdfNull(pr) {
				pd, isDict := pr.(pdfDict)
				if !isDict {
					return errors.New("indirect PDF decode parameters cannot be safely budgeted")
				}
				paramDicts[i] = pd
			}
		}
	}

	resolvedType, _ := b.resolve(d["Type"])
	isXRef := pdfHasName(d["Type"], "XRef")
	isObjStm := pdfHasName(resolvedType, "ObjStm")
	isMeta := pdfHasName(resolvedType, "Metadata")
	hasIdentityCrypt := false
	if len(filterNames) > 0 && filterNames[0] == "Crypt" {
		cryptName := pdfName("Identity")
		if paramDicts[0] != nil {
			if nv, exists := paramDicts[0]["Name"]; exists {
				nr, nok := b.resolve(nv)
				if !nok {
					return errors.New("invalid PDF Crypt filter Name")
				}
				if !pdfNull(nr) {
					nm, isName := nr.(pdfName)
					if !isName {
						return errors.New("invalid PDF Crypt filter Name")
					}
					cryptName = nm
				}
			}
		}
		if cryptName == "Identity" {
			hasIdentityCrypt = true
		}
	}

	if b.cryptHandler != nil && ps.hasObj && !isXRef && int(ps.ref.id) != b.encryptObjID {
		var derr error
		raw, derr = b.cryptHandler.DecryptStream(int(ps.ref.id), int(ps.ref.gen), raw, isMeta, hasIdentityCrypt)
		if derr != nil {
			return derr
		}
	}

	ctx, cancel := context.WithDeadline(context.Background(), b.until)
	defer cancel()
	var r io.Reader = &pdfDeadlineReader{r: bytes.NewReader(raw), until: b.until}
	var closers []io.Closer
	defer func() {
		for _, c := range closers {
			c.Close()
		}
	}()
	var finalPNGStride int64
	for i, name := range filterNames {
		earlyChange := 1
		var predMode int64 = 1
		columns, colors, bits := int64(1), int64(1), int64(8)
		hasColumns := false
		param := paramDicts[i]
		if param != nil {
			if ec, exists := param["EarlyChange"]; exists {
				n, ok := b.resolvedInt(ec)
				if !ok || (n != 0 && n != 1) {
					return errors.New("invalid PDF LZW EarlyChange")
				}
				earlyChange = int(n)
			}
			if pred, exists := param["Predictor"]; exists {
				n, ok := b.resolvedInt(pred)
				if !ok || !(n == 1 || n == 2 || n >= 10 && n <= 15) {
					return errors.New("unsupported PDF predictor")
				}
				if n != 1 && (i != len(filterNames)-1 || isObjStm) {
					return errors.New("PDF predictor combination cannot be safely budgeted")
				}
				predMode = n
			}
			// Predictors do not expand beyond their row buffer plus the decoded bytes.
			for key, dest := range map[string]*int64{"Columns": &columns, "Colors": &colors, "BitsPerComponent": &bits} {
				if v, exists := param[key]; exists {
					n, ok := b.resolvedInt(v)
					if !ok || n <= 0 || n > b.maxPixels {
						return errors.New("PDF predictor exceeds limits")
					}
					*dest = n
					if key == "Columns" {
						hasColumns = true
					}
				}
			}
			if predMode != 1 {
				switch bits {
				case 1, 2, 4, 8, 16:
				default:
					return errors.New("invalid PDF predictor BitsPerComponent")
				}
				if colors > 32 || columns > 1_000_000 || columns > math.MaxInt64/(colors*bits) {
					return errors.New("PDF predictor exceeds limits")
				}
				rowBytes := (columns*colors*bits-1)/8 + 1
				if rowBytes > b.maxStream {
					return errors.New("PDF predictor exceeds limits")
				}
				if predMode >= 10 {
					finalPNGStride = rowBytes + 1
				}
			}
		}
		if predMode != 1 && !(name == "FlateDecode" || name == "Fl" || name == "LZWDecode" || name == "LZW") {
			return errors.New("PDF predictor combination cannot be safely budgeted")
		}
		switch name {
		case "Crypt":
			if i != 0 || !hasIdentityCrypt {
				return errors.New("PDF Crypt filter cannot be safely budgeted")
			}
		case "FlateDecode", "Fl":
			z, err := zlib.NewReader(r)
			if err != nil {
				return fmt.Errorf("PDF Flate stream: %w", err)
			}
			closers = append(closers, z)
			r = z
		case "LZWDecode", "LZW":
			b.hasLZW = true
			lr, err := filter.NewLZWReaderContext(ctx, r, earlyChange)
			if err != nil {
				return fmt.Errorf("PDF LZW stream: %w", err)
			}
			r = lr
		case "ASCII85Decode", "A85":
			r = ascii85.NewDecoder(&pdfASCII85Reader{r: r})
		case "ASCIIHexDecode", "AHx":
			r = &pdfHexReader{r: r}
		case "RunLengthDecode", "RL":
			r = &pdfRunLengthReader{r: r}
		case "CCITTFaxDecode", "CCF":
			w, wok := b.resolvedInt(d["Width"])
			h, hok := b.resolvedInt(d["Height"])
			if i != len(filterNames)-1 || predMode != 1 || !wok || !hok || w <= 0 || h <= 0 || w > b.maxPixels/h {
				return errors.New("PDF encoded image exceeds pixel limit")
			}
			ccittCols := w
			if hasColumns {
				ccittCols = columns
			}
			ccittRows := h
			fax := filter.Params{HasColumns: true, BoundedStream: true}
			if param != nil {
				if kv, exists := param["K"]; exists {
					k, ok := b.resolvedInt(kv)
					if !ok {
						return errors.New("invalid PDF CCITT K")
					}
					// Only the sign selects the coding scheme.
					if k < 0 {
						fax.K = -1
					} else if k > 0 {
						fax.K = 1
					}
				}
				if rv, exists := param["Rows"]; exists {
					n, ok := b.resolvedInt(rv)
					if !ok || n < 0 || n > 1_000_000 {
						return errors.New("PDF CCITT image exceeds pixel limit")
					}
					if n > 0 {
						ccittRows = n
					}
				}
				for bkey, dest := range map[string]*bool{"EndOfLine": &fax.EndOfLine, "EncodedByteAlign": &fax.EncodedByteAlign, "EndOfBlock": &fax.EndOfBlock, "BlackIs1": &fax.BlackIs1} {
					if bv, exists := param[bkey]; exists {
						value, ok := b.resolvedBool(bv)
						if !ok {
							return fmt.Errorf("invalid PDF CCITT %s", bkey)
						}
						*dest = value
						if bkey == "EndOfBlock" {
							fax.HasEndOfBlock = true
						}
					}
				}
				if dv, exists := param["DamagedRowsBeforeError"]; exists {
					if n, ok := b.resolvedInt(dv); !ok || n < 0 {
						return errors.New("invalid PDF CCITT DamagedRowsBeforeError")
					}
				}
			}
			if ccittCols <= 0 || ccittCols > 65536 || ccittRows <= 0 || ccittRows > 1_000_000 {
				return errors.New("PDF CCITT image exceeds pixel limit")
			}
			fax.Columns, fax.Rows = int(ccittCols), int(ccittRows)
			var decoded pdfByteCount
			if err := filter.DecodeCCITTTo(ctx, &decoded, r, fax, min(b.maxStream, b.maxTotal-b.total), b.maxPixels); err != nil {
				return err
			}
			if int64(decoded)/((ccittCols+7)/8) < h {
				return errors.New("PDF CCITT stream contains fewer rows than the image height")
			}
			// Finish the preceding filter even if the image rows ended early.
			if _, err := io.Copy(io.Discard, r); err != nil {
				return err
			}
			b.total += int64(decoded)
			return nil
		case "DCTDecode", "DCT", "JPXDecode", "JBIG2Decode":
			w, wok := b.resolvedInt(d["Width"])
			h, hok := b.resolvedInt(d["Height"])
			if i != len(filterNames)-1 || !wok || !hok || w <= 0 || h <= 0 || w > b.maxPixels/h {
				return errors.New("PDF encoded image exceeds pixel limit")
			}
			br := &pdfBudgetReader{r: r, b: b}
			switch name {
			case "DCTDecode", "DCT":
				cfg, err := jpeg.DecodeConfig(br)
				if err != nil {
					return err
				}
				if cfg.Width <= 0 || cfg.Height <= 0 || int64(cfg.Width) > b.maxPixels/int64(cfg.Height) {
					return errors.New("PDF JPEG exceeds pixel limit")
				}
			case "JPXDecode":
				jw, jh, err := decodeJPXDimensions(br)
				if err != nil {
					return err
				}
				if jw <= 0 || jh <= 0 || jw > b.maxPixels/jh {
					return errors.New("PDF JPX exceeds pixel limit")
				}
			}
			_, err := io.Copy(io.Discard, br)
			return err
		default:
			return fmt.Errorf("PDF filter %s cannot be safely budgeted", name)
		}
		if i < len(filterNames)-1 {
			// Bound each intermediate stage independently by MaxStreamBytes so
			// acceptance never depends on stream order, while charging b.total
			// only on the final output.
			r = &pdfBudgetReader{
				r:            r,
				b:            b,
				intermediate: true,
				maxAllowed:   b.maxStream,
			}
		}
	}
	limited := &pdfBudgetReader{r: r, b: b, pngStride: finalPNGStride}
	if isObjStm || isXRef {
		decoded, err := io.ReadAll(limited)
		if err != nil {
			return err
		}
		if isXRef {
			return b.xrefStream(ps.offset, d, decoded)
		}
		return b.objectStream(ps.ref, d, decoded)
	}
	_, err := io.Copy(io.Discard, limited)
	return err
}

// pdfByteCount counts decoder output without retaining the scanlines.
type pdfByteCount int64

func (n *pdfByteCount) Write(p []byte) (int, error) {
	*n += pdfByteCount(len(p))
	return len(p), nil
}

type pdfBudgetReader struct {
	r            io.Reader
	b            *pdfStreamBudget
	rawN         int64
	pngStride    int64
	intermediate bool
	maxAllowed   int64
}

func (r *pdfBudgetReader) Read(p []byte) (int, error) {
	if time.Now().After(r.b.until) {
		return 0, errPDFStreamTimeout
	}
	if r.intermediate {
		room := r.maxAllowed - r.rawN
		if room < 0 {
			return 0, errPDFStreamLimit
		}
		if room < int64(len(p))-1 {
			p = p[:room+1]
		}
	} else {
		streamRoom := r.b.maxStream - r.rawN
		totalRoom := r.b.maxTotal - r.b.total
		if streamRoom < 0 || totalRoom < 0 {
			return 0, errPDFStreamLimit
		}
		if streamRoom < int64(len(p))-1 {
			p = p[:streamRoom+1]
		}
		if r.pngStride > 1 {
			if totalRoom < int64(len(p)) {
				rowBytes := r.pngStride - 1
				rawLimit := totalRoom + totalRoom/rowBytes + 2
				if rawLimit < int64(len(p)) {
					p = p[:rawLimit]
				}
			}
		} else if totalRoom < int64(len(p))-1 {
			p = p[:totalRoom+1]
		}
	}
	n, err := r.r.Read(p)
	start := r.rawN
	r.rawN += int64(n)
	if r.intermediate {
		if r.rawN > r.maxAllowed {
			return 0, errPDFStreamLimit
		}
		return n, err
	}
	charged := int64(n)
	if r.pngStride > 1 && n > 0 {
		tagsBefore := func(k int64) int64 {
			if k <= 0 {
				return 0
			}
			return (k + r.pngStride - 1) / r.pngStride
		}
		charged -= tagsBefore(r.rawN) - tagsBefore(start)
	}
	r.b.total += charged
	if r.rawN > r.b.maxStream || r.b.total > r.b.maxTotal {
		return 0, errPDFStreamLimit
	}
	return n, err
}

type pdfDeadlineReader struct {
	r     io.Reader
	until time.Time
}

func (d *pdfDeadlineReader) Read(p []byte) (int, error) {
	if time.Now().After(d.until) {
		return 0, errPDFStreamTimeout
	}
	return d.r.Read(p)
}

// PDF ASCII85 ends with ~>, unlike encoding/ascii85's raw stream API.
type pdfASCII85Reader struct {
	r    io.Reader
	done bool
}

func (r *pdfASCII85Reader) Read(p []byte) (int, error) {
	if r.done {
		return 0, io.EOF
	}
	var one [1]byte
	for i := range p {
		_, err := io.ReadFull(r.r, one[:])
		if err != nil {
			return i, err
		}
		if one[0] == '~' {
			r.done = true
			return i, io.EOF
		}
		p[i] = one[0]
	}
	return len(p), nil
}

type pdfHexReader struct {
	r    io.Reader
	done bool
}

func (r *pdfHexReader) Read(p []byte) (int, error) {
	if r.done {
		return 0, io.EOF
	}
	var one [1]byte
	digits := "0123456789abcdef"
	for i := range p {
		value, count := 0, 0
		for count < 2 {
			_, err := io.ReadFull(r.r, one[:])
			if err != nil {
				return i, err
			}
			c := one[0]
			if c == '>' {
				r.done = true
				if count == 0 {
					return i, io.EOF
				}
				value *= 16
				break
			}
			if pdfSpace(c) {
				continue
			}
			if c >= 'A' && c <= 'F' {
				c += 'a' - 'A'
			}
			v := strings.IndexByte(digits, c)
			if v < 0 {
				return i, errors.New("invalid PDF hex stream")
			}
			value = value*16 + v
			count++
		}
		p[i] = byte(value)
		if r.done {
			return i + 1, io.EOF
		}
	}
	return len(p), nil
}

type pdfRunLengthReader struct {
	r       io.Reader
	pending []byte
	done    bool
}

func (r *pdfRunLengthReader) Read(p []byte) (int, error) {
	if len(r.pending) == 0 {
		if r.done {
			return 0, io.EOF
		}
		var one [1]byte
		if _, err := io.ReadFull(r.r, one[:]); err != nil {
			return 0, err
		}
		n := int(one[0])
		if n == 128 {
			r.done = true
			return 0, io.EOF
		}
		if n < 128 {
			r.pending = make([]byte, n+1)
			if _, err := io.ReadFull(r.r, r.pending); err != nil {
				return 0, err
			}
		} else {
			if _, err := io.ReadFull(r.r, one[:]); err != nil {
				return 0, err
			}
			r.pending = bytes.Repeat(one[:], 257-n)
		}
	}
	n := copy(p, r.pending)
	r.pending = r.pending[n:]
	return n, nil
}

func pdfNull(v any) bool {
	if v == nil {
		return true
	}
	s, ok := v.(string)
	return ok && s == "null"
}

// isBudgetCriticalDictKey reports whether duplicate definitions of key inside a
// single PDF dictionary could make stream framing, filter/predictor/image
// budgeting, cross-reference validation, encryption, or page-tree traversal
// diverge between preflight and downstream readers. Non-structural keys (such
// as duplicate heading anchors emitted by Google Docs / Skia in /Dests) are
// harmless to preflight budgets and are allowed.
func isBudgetCriticalDictKey(key string) bool {
	switch key {
	case "Length", "Filter", "DecodeParms", "F", "FFilter", "FDecodeParms", "DL", "DP",
		"Predictor", "Columns", "Colors", "BitsPerComponent", "BPC",
		"EarlyChange", "K", "Rows", "EndOfLine", "EncodedByteAlign", "EndOfBlock", "BlackIs1",
		"DamagedRowsBeforeError", "JBIG2Globals", "ColorTransform",
		"Width", "Height", "W", "H", "IM", "ImageMask", "SMask", "Mask", "ColorSpace", "CS",
		"Type", "Subtype", "Size", "Index", "Prev", "XRefStm",
		"Root", "Encrypt", "ID", "N", "First", "Extends", "Linearized",
		"Pages", "Kids", "Count", "Parent", "MediaBox", "CropBox", "Rotate",
		"Contents", "Resources", "XObject", "Font":
		return true
	}
	return false
}

func pdfDictionaryBudget(d pdfDict) error {
	for _, key := range []string{"Size", "N"} {
		if v, ok := d[key]; ok {
			if n, isInt := v.(int64); isInt && (n < 0 || n > 1<<20) {
				return errors.New("PDF object count exceeds limit")
			}
		}
	}
	if pdfHasName(d["Type"], "XRef") {
		for _, key := range []string{"Size", "W", "Index"} {
			switch v := d[key].(type) {
			case nil:
			case int64:
				if v < 0 || v > 1<<20 {
					return errors.New("PDF xref exceeds limits")
				}
			case []any:
				for _, item := range v {
					n, ok := item.(int64)
					if !ok || n < 0 || n > 1<<20 || (key == "W" && n > 8) {
						return errors.New("PDF xref exceeds limits")
					}
				}
			default:
				return errors.New("indirect PDF xref parameters are unsupported")
			}
		}
	}
	return nil
}

func (s pdfString) decode() ([]byte, error) {
	if s.hex {
		out := make([]byte, 0, (len(s.raw)+1)/2)
		high := -1
		for i := 0; i < len(s.raw); i++ {
			c := s.raw[i]
			if pdfSpace(c) {
				continue
			}
			var nib int
			switch {
			case c >= '0' && c <= '9':
				nib = int(c - '0')
			case c >= 'A' && c <= 'F':
				nib = int(c - 'A' + 10)
			case c >= 'a' && c <= 'f':
				nib = int(c - 'a' + 10)
			default:
				return nil, errors.New("invalid PDF hex string")
			}
			if high < 0 {
				high = nib
			} else {
				out = append(out, byte((high<<4)|nib))
				high = -1
			}
		}
		if high >= 0 {
			out = append(out, byte(high<<4))
		}
		return out, nil
	}
	out := make([]byte, 0, len(s.raw))
	for i := 0; i < len(s.raw); i++ {
		b := s.raw[i]
		switch b {
		case '\r':
			if i+1 < len(s.raw) && s.raw[i+1] == '\n' {
				i++
			}
			out = append(out, '\n')
		case '\\':
			if i+1 >= len(s.raw) {
				return nil, io.ErrUnexpectedEOF
			}
			i++
			esc := s.raw[i]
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
				if i+1 < len(s.raw) && s.raw[i+1] == '\n' {
					i++
				}
			case '\n':
			default:
				if esc >= '0' && esc <= '7' {
					val := int(esc - '0')
					for k := 0; k < 2 && i+1 < len(s.raw); k++ {
						c := s.raw[i+1]
						if c < '0' || c > '7' {
							break
						}
						val = (val << 3) | int(c-'0')
						i++
					}
					out = append(out, byte(val))
				} else {
					out = append(out, esc)
				}
			}
		default:
			out = append(out, b)
		}
	}
	return out, nil
}

func (p *pdfSyntax) xref(b *pdfStreamBudget, xrefOffset int64) (*pdfXrefSection, error) {
	sec := &pdfXrefSection{}
	for {
		v, err := p.value(0)
		if err != nil {
			return nil, err
		}
		if v == "trailer" {
			b.xrefSections[xrefOffset] = sec
			return sec, nil
		}
		start, ok := v.(int64)
		if !ok || start < 0 || start > 1<<20 {
			return nil, errors.New("invalid PDF xref start")
		}
		v, err = p.value(0)
		if err != nil {
			return nil, err
		}
		count, ok := v.(int64)
		if !ok || count < 0 || count > (1<<20)-start {
			return nil, errors.New("PDF xref exceeds entry limit")
		}
		for i := int64(0); i < count; i++ {
			off, err := p.value(0)
			if err != nil {
				return nil, err
			}
			gen, err := p.value(0)
			if err != nil {
				return nil, err
			}
			state, err := p.value(0)
			if err != nil {
				return nil, err
			}
			offset, ok1 := off.(int64)
			generation, ok2 := gen.(int64)
			if !ok1 || !ok2 || offset < 0 || generation < 0 || generation > 65535 {
				return nil, errors.New("invalid PDF xref entry")
			}
			ent := pdfXrefEntry{ref: pdfRef{start + i, generation}, offset: offset}
			if state == "n" {
				if err := b.addReference(ent); err != nil {
					return nil, err
				}
				sec.entries = append(sec.entries, pdfSectionEntry{entry: ent})
			} else if state == "f" {
				sec.entries = append(sec.entries, pdfSectionEntry{entry: ent, free: true})
			} else {
				return nil, errors.New("invalid PDF xref entry")
			}
		}
	}
}

func pdfHasName(v any, name string) bool { n, ok := v.(pdfName); return ok && n == pdfName(name) }

func pdfWord(v any, w string) bool { s, ok := v.(string); return ok && s == w }

// decodeJPXDimensions parses the image grid dimensions from a JPEG 2000 Part 1
// JP2 box container (`ihdr` box) or raw J2K codestream (`SOC` + `SIZ` marker)
// using bounded header reads.
func decodeJPXDimensions(r io.Reader) (int64, int64, error) {
	var sig2 [2]byte
	if _, err := io.ReadFull(r, sig2[:]); err != nil {
		return 0, 0, fmt.Errorf("PDF JPX header: %w", err)
	}
	// Raw J2K codestream: SOC (0xFF4F) immediately followed by SIZ (0xFF51).
	if sig2[0] == 0xFF && sig2[1] == 0x4F {
		return decodeJ2KSIZ(r)
	}
	// JP2 box signature: 00 00 00 0C 6A 50 20 20 0D 0A 87 0A.
	var sigRest [10]byte
	if _, err := io.ReadFull(r, sigRest[:]); err != nil {
		return 0, 0, fmt.Errorf("PDF JPX signature: %w", err)
	}
	wantRest := [10]byte{0x00, 0x0C, 'j', 'P', ' ', ' ', 0x0D, 0x0A, 0x87, 0x0A}
	if sig2 != [2]byte{0x00, 0x00} || sigRest != wantRest {
		return 0, 0, errors.New("invalid PDF JPX signature")
	}

	for boxIdx := 0; boxIdx < 64; boxIdx++ {
		var hdr [8]byte
		if _, err := io.ReadFull(r, hdr[:]); err != nil {
			return 0, 0, fmt.Errorf("PDF JPX box header: %w", err)
		}
		lbox := uint64(binary.BigEndian.Uint32(hdr[0:4]))
		tbox := string(hdr[4:8])
		hdrLen := uint64(8)
		if lbox == 1 {
			var xl [8]byte
			if _, err := io.ReadFull(r, xl[:]); err != nil {
				return 0, 0, fmt.Errorf("PDF JPX extended box header: %w", err)
			}
			lbox = binary.BigEndian.Uint64(xl[:])
			hdrLen = 16
		}
		if lbox != 0 && lbox < hdrLen {
			return 0, 0, errors.New("invalid PDF JPX box length")
		}

		switch tbox {
		case "jp2h":
			if lbox == 0 || lbox-hdrLen > 1<<20 {
				return 0, 0, errors.New("invalid PDF JP2 header box size")
			}
			buf := make([]byte, int(lbox-hdrLen))
			if _, err := io.ReadFull(r, buf); err != nil {
				return 0, 0, fmt.Errorf("PDF JP2 header box: %w", err)
			}
			return parseJP2HeaderDimensions(buf)
		case "jp2c":
			var soc [2]byte
			if _, err := io.ReadFull(r, soc[:]); err != nil {
				return 0, 0, fmt.Errorf("PDF JPX codestream: %w", err)
			}
			if soc != [2]byte{0xFF, 0x4F} {
				return 0, 0, errors.New("invalid PDF JPX codestream SOC")
			}
			return decodeJ2KSIZ(r)
		default:
			if lbox == 0 {
				return 0, 0, errors.New("PDF JPX missing header before open-ended box")
			}
			if _, err := io.CopyN(io.Discard, r, int64(lbox-hdrLen)); err != nil {
				return 0, 0, fmt.Errorf("PDF JPX box skip: %w", err)
			}
		}
	}
	return 0, 0, errors.New("PDF JPX exceeded box limit without header")
}

func decodeJ2KSIZ(r io.Reader) (int64, int64, error) {
	var buf [22]byte
	if _, err := io.ReadFull(r, buf[:]); err != nil {
		return 0, 0, fmt.Errorf("PDF JPX SIZ marker: %w", err)
	}
	if buf[0] != 0xFF || buf[1] != 0x51 {
		return 0, 0, errors.New("PDF JPX missing SIZ marker after SOC")
	}
	lsiz := binary.BigEndian.Uint16(buf[2:4])
	if lsiz < 41 {
		return 0, 0, errors.New("invalid PDF JPX SIZ marker length")
	}
	xsiz := int64(binary.BigEndian.Uint32(buf[6:10]))
	ysiz := int64(binary.BigEndian.Uint32(buf[10:14]))
	xosiz := int64(binary.BigEndian.Uint32(buf[14:18]))
	yosiz := int64(binary.BigEndian.Uint32(buf[18:22]))
	if xsiz <= xosiz || ysiz <= yosiz {
		return 0, 0, errors.New("invalid PDF JPX SIZ dimensions")
	}
	return xsiz - xosiz, ysiz - yosiz, nil
}

func parseJP2HeaderDimensions(data []byte) (int64, int64, error) {
	pos := 0
	for pos+8 <= len(data) {
		lbox := uint64(binary.BigEndian.Uint32(data[pos : pos+4]))
		tbox := string(data[pos+4 : pos+8])
		hdrLen := uint64(8)
		if lbox == 1 {
			if pos+16 > len(data) {
				return 0, 0, errors.New("truncated PDF JP2 sub-box")
			}
			lbox = binary.BigEndian.Uint64(data[pos+8 : pos+16])
			hdrLen = 16
		} else if lbox == 0 {
			lbox = uint64(len(data) - pos)
		}
		if lbox < hdrLen || uint64(pos)+lbox > uint64(len(data)) {
			return 0, 0, errors.New("invalid PDF JP2 sub-box length")
		}
		payload := data[pos+int(hdrLen) : pos+int(lbox)]
		pos += int(lbox)
		if tbox == "ihdr" {
			if len(payload) < 14 {
				return 0, 0, errors.New("invalid PDF JP2 ihdr length")
			}
			h := int64(binary.BigEndian.Uint32(payload[0:4]))
			w := int64(binary.BigEndian.Uint32(payload[4:8]))
			if w <= 0 || h <= 0 {
				return 0, 0, errors.New("invalid PDF JP2 ihdr dimensions")
			}
			return w, h, nil
		}
	}
	return 0, 0, errors.New("PDF JP2 header missing ihdr box")
}
