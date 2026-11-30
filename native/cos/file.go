// Copyright (c) 2026 Neomantra Corp
// SPDX-License-Identifier: MIT

package cos

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"sync"

	"nimbleterminal.dev/ntpdf/native"
	"nimbleterminal.dev/ntpdf/native/crypt"
	"nimbleterminal.dev/ntpdf/native/filter"
)

type xrefKind uint8

const (
	xrefFree xrefKind = iota
	xrefInUse
	xrefCompressed
)

type xrefEntry struct {
	kind   xrefKind
	offset int64 // byte offset for xrefInUse; ObjStm object ID for xrefCompressed
	gen    int   // generation number for xrefInUse; index within ObjStm for xrefCompressed
}

// File is a parsed, lazily-resolved read-only PDF COS file.
type File struct {
	data         []byte
	version      string
	profile      native.Profile
	budget       native.Budget
	tracker      *filter.Tracker
	trailer      Dict
	xref         map[int]xrefEntry
	syntaxFeats  []native.Feature
	cryptFeats   []native.Feature
	cryptHandler *crypt.Handler
	encryptObjID int

	mu          sync.Mutex
	cache       map[int]Value
	objStms     map[int]map[int]Value
	loading     map[int]bool
	decoding    map[int]bool
	decodeDepth int
	repairs     []string
}

// OpenResult carries partial syntax/encryption feature discoveries alongside
// File even when Open returns a DeclinedError (e.g. broken-xref or
// encrypted-password), enabling native/inventory to report accurate features.
type OpenResult struct {
	File        *File
	SyntaxFeats []native.Feature
	CryptFeats  []native.Feature
}

// Open opens and validates the PDF header, cross-reference chain, trailer, and
// Standard Security Handler under profile in strict mode.
func Open(ctx context.Context, data []byte, profile native.Profile) (*File, error) {
	res, err := OpenDetailed(ctx, data, profile)
	return res.File, err
}

// OpenDetailed performs the same strict open as Open while also returning any
// syntax and encryption features observed prior to a DeclinedError.
func OpenDetailed(ctx context.Context, data []byte, profile native.Profile) (OpenResult, error) {
	var out OpenResult
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return out, err
		}
	}
	budget := profile.Budget.Effective()
	if len(data) < 8 {
		return out, errors.New("native/cos: input too short to be a PDF")
	}
	if budget.MaxFileBytes > 0 && int64(len(data)) > budget.MaxFileBytes {
		return out, fmt.Errorf("native/cos: %d bytes exceeds MaxFileBytes=%d", len(data), budget.MaxFileBytes)
	}

	ver, err := parsePDFHeader(data)
	if err != nil {
		return out, err
	}

	f := &File{
		data:    data,
		version: ver,
		profile: profile,
		budget:  budget,
		tracker: filter.NewTracker(budget),
		xref:    make(map[int]xrefEntry),
		cache:    make(map[int]Value),
		objStms:  make(map[int]map[int]Value),
		loading:  make(map[int]bool),
		decoding: make(map[int]bool),
	}

	needXRefRepair := false
	repairCause := ""

	startOff, ok := findStartXRef(data)
	if !ok || startOff <= 0 || startOff >= int64(len(data)) {
		f.syntaxFeats = append(f.syntaxFeats, native.FeatureBrokenXRef)
		needXRefRepair = true
		repairCause = "missing or out-of-range startxref"
	} else if err := f.loadXRefChain(ctx, startOff); err != nil {
		var dec *native.DeclinedError
		if errors.As(err, &dec) && slices.Contains(dec.Features, native.FeatureBrokenXRef) {
			needXRefRepair = true
			repairCause = dec.Detail
		} else {
			out.SyntaxFeats = native.NormalizeFeatures(f.syntaxFeats)
			return out, err
		}
	}

	if !needXRefRepair {
		if !f.trailer.Has("Root") {
			f.syntaxFeats = append(f.syntaxFeats, native.FeatureBrokenXRef)
			needXRefRepair = true
			repairCause = "trailer missing /Root"
		} else if err := f.verifyStrictXRefOffsets(ctx); err != nil {
			f.syntaxFeats = append(f.syntaxFeats, native.FeatureBrokenXRef)
			needXRefRepair = true
			repairCause = err.Error()
		}
	}

	out.SyntaxFeats = native.NormalizeFeatures(f.syntaxFeats)

	if needXRefRepair {
		if !profile.SupportsAndAllows(native.FeatureBrokenXRef) {
			return out, native.Decline(repairCause, native.FeatureBrokenXRef)
		}
		if err := f.rebuildXRefFromBody(ctx, repairCause); err != nil {
			return out, err
		}
	}

	// Check syntax feature gates against profile
	var decSyntax []native.Feature
	for _, sf := range out.SyntaxFeats {
		if !profile.SupportsAndAllows(sf) {
			decSyntax = append(decSyntax, sf)
		}
	}
	if len(decSyntax) > 0 {
		return out, native.Decline("PDF syntax feature unsupported or disallowed", decSyntax...)
	}

	// Initialize Standard Security Handler if /Encrypt is present in trailer
	if encVal, hasEnc := f.trailer.Get("Encrypt"); hasEnc {
		if ref, isRef := encVal.(Ref); isRef {
			f.encryptObjID = ref.Obj
		}
		cparams, cerr := f.extractCryptParams(ctx, encVal)
		if cerr != nil {
			return out, cerr
		}
		cfeats, _ := crypt.InspectParamsFeatures(cparams)
		f.cryptFeats = cfeats
		out.CryptFeats = cfeats

		handler, herr := crypt.NewHandler(cparams, profile)
		if herr != nil {
			return out, herr
		}
		f.cryptHandler = handler
	}

	out.File = f
	return out, nil
}

func parsePDFHeader(data []byte) (string, error) {
	if !bytes.HasPrefix(data, []byte("%PDF-")) {
		return "", errors.New("native/cos: missing %PDF- header at byte 0")
	}
	end := min(len(data), 16)
	line := data[5:end]
	for i, b := range line {
		if b == '\r' || b == '\n' || IsWhite(b) {
			line = line[:i]
			break
		}
	}
	ver := string(line)
	if len(ver) < 3 || ver[1] != '.' || ver[0] < '1' || ver[0] > '2' || ver[2] < '0' || ver[2] > '9' {
		return "", fmt.Errorf("native/cos: invalid PDF version %q", ver)
	}
	return ver, nil
}

func findStartXRef(data []byte) (int64, bool) {
	tailStart := max(0, len(data)-2048)
	tail := data[tailStart:]
	idx := bytes.LastIndex(tail, []byte("startxref"))
	if idx < 0 {
		return 0, false
	}
	lex := NewLexer(tail[idx+len("startxref"):], 256)
	tok, err := lex.Next()
	if err != nil || tok.Kind != TokInt {
		return 0, false
	}
	return tok.Int, true
}

func (f *File) loadXRefChain(ctx context.Context, firstOffset int64) error {
	visited := make(map[int64]bool)
	queue := []int64{firstOffset}
	isPrimary := true
	revisions := 0

	for len(queue) > 0 {
		if ctx != nil {
			if err := ctx.Err(); err != nil {
				return err
			}
		}
		off := queue[0]
		queue = queue[1:]
		if visited[off] {
			return errors.New("native/cos: cycle in /Prev cross-reference chain")
		}
		visited[off] = true
		revisions++
		if revisions > 1024 {
			return errors.New("native/cos: excessive /Prev incremental update chain")
		}
		if off < 0 || off >= int64(len(f.data)) {
			f.syntaxFeats = append(f.syntaxFeats, native.FeatureBrokenXRef)
			return native.Decline("out-of-range xref offset", native.FeatureBrokenXRef)
		}

		lex := NewLexer(f.data, int(f.budget.LimitStreamBytes()))
		lex.SetPos(int(off))
		tok, err := lex.Next()
		if err != nil {
			f.syntaxFeats = append(f.syntaxFeats, native.FeatureBrokenXRef)
			return native.Decline("corrupt token at startxref", native.FeatureBrokenXRef)
		}

		var secTrailer Dict
		if tok.Kind == TokKeyword && tok.Str == "xref" {
			f.syntaxFeats = append(f.syntaxFeats, native.FeatureXRefTable)
			secTrailer, err = f.parseClassicXRef(lex)
			if err != nil {
				return err
			}
		} else if tok.Kind == TokInt {
			f.syntaxFeats = append(f.syntaxFeats, native.FeatureXRefStream)
			secTrailer, err = f.parseXRefStreamAt(ctx, int(off))
			if err != nil {
				return err
			}
		} else {
			f.syntaxFeats = append(f.syntaxFeats, native.FeatureBrokenXRef)
			return native.Decline("startxref does not point to xref table or xref stream", native.FeatureBrokenXRef)
		}

		if isPrimary {
			f.trailer = secTrailer
			isPrimary = false
		} else {
			// Merge missing trailer keys (such as /Root or /Info from base revision)
			for _, e := range secTrailer.Entries {
				if !f.trailer.Has(string(e.Key)) {
					f.trailer.Entries = append(f.trailer.Entries, e)
				}
			}
		}

		// Hybrid-reference /XRefStm (loaded before /Prev so hybrid entries override base table)
		if xstmOff, ok := secTrailer.IntValue("XRefStm"); ok {
			f.syntaxFeats = append(f.syntaxFeats, native.FeatureXRefStream)
			queue = append(queue, xstmOff)
		}
		if prevOff, ok := secTrailer.IntValue("Prev"); ok {
			f.syntaxFeats = append(f.syntaxFeats, native.FeatureIncrementalUpdate)
			queue = append(queue, prevOff)
		}
	}
	return nil
}

func (f *File) parseClassicXRef(lex *Lexer) (Dict, error) {
	for {
		tok, err := lex.Next()
		if err != nil {
			return Dict{}, err
		}
		if tok.Kind == TokKeyword && tok.Str == "trailer" {
			p := newObjParser(lex, f.budget.MaxDepth, f.budget.MaxObjects, nil)
			val, err := p.parseValue(0)
			if err != nil {
				return Dict{}, err
			}
			d, ok := val.(Dict)
			if !ok {
				return Dict{}, errors.New("native/cos: expected dictionary after trailer")
			}
			return d, nil
		}
		if tok.Kind != TokInt || tok.Int < 0 {
			f.syntaxFeats = append(f.syntaxFeats, native.FeatureBrokenXRef)
			return Dict{}, native.Decline("malformed xref subsection header", native.FeatureBrokenXRef)
		}
		firstID := int(tok.Int)
		cntTok, err := lex.Next()
		if err != nil || cntTok.Kind != TokInt || cntTok.Int < 0 {
			f.syntaxFeats = append(f.syntaxFeats, native.FeatureBrokenXRef)
			return Dict{}, native.Decline("malformed xref subsection count", native.FeatureBrokenXRef)
		}
		count := int(cntTok.Int)
		if count > f.budget.MaxObjects || len(f.xref)+count > f.budget.MaxObjects*2 {
			return Dict{}, fmt.Errorf("native/cos: xref subsection count %d exceeds MaxObjects=%d", count, f.budget.MaxObjects)
		}

		for i := 0; i < count; i++ {
			offTok, e1 := lex.Next()
			genTok, e2 := lex.Next()
			flgTok, e3 := lex.Next()
			if e1 != nil || e2 != nil || e3 != nil || offTok.Kind != TokInt || genTok.Kind != TokInt || flgTok.Kind != TokKeyword {
				f.syntaxFeats = append(f.syntaxFeats, native.FeatureBrokenXRef)
				return Dict{}, native.Decline("malformed xref entry", native.FeatureBrokenXRef)
			}
			objID := firstID + i
			if objID == 0 {
				continue
			}
			if _, exists := f.xref[objID]; exists {
				continue
			}
			switch flgTok.Str {
			case "n":
				f.xref[objID] = xrefEntry{kind: xrefInUse, offset: offTok.Int, gen: int(genTok.Int)}
			case "f":
				f.xref[objID] = xrefEntry{kind: xrefFree}
			default:
				f.syntaxFeats = append(f.syntaxFeats, native.FeatureBrokenXRef)
				return Dict{}, native.Decline("invalid xref entry flag", native.FeatureBrokenXRef)
			}
		}
	}
}

func (f *File) parseXRefStreamAt(ctx context.Context, offset int) (Dict, error) {
	val, _, _, err := f.parseIndirectObjectAt(ctx, offset, -1, -1, false)
	if err != nil {
		f.syntaxFeats = append(f.syntaxFeats, native.FeatureBrokenXRef)
		return Dict{}, native.Decline("malformed xref stream object", native.FeatureBrokenXRef)
	}
	st, ok := val.(*Stream)
	if !ok || st.Dict.NameValue("Type") != "XRef" {
		f.syntaxFeats = append(f.syntaxFeats, native.FeatureBrokenXRef)
		return Dict{}, native.Decline("object at startxref is not /Type /XRef stream", native.FeatureBrokenXRef)
	}

	// XRef streams are never encrypted (ISO 32000-2 §7.5.8.2). Record filter
	// features on syntaxFeats and decode using an unrestricted syntax profile if
	// needed after recording features so inventory sees them.
	steps, ffeats, err := f.extractFilterSteps(ctx, st.Dict)
	if err != nil {
		return Dict{}, err
	}
	f.syntaxFeats = append(f.syntaxFeats, ffeats...)

	rawXRef, err := filter.DecodePipeline(ctx, st.Raw, steps, f.profile, f.StreamTracker(ctx))
	if err != nil {
		return Dict{}, err
	}

	wVal, ok := st.Dict.Get("W")
	if !ok {
		return Dict{}, errors.New("native/cos: XRef stream missing /W")
	}
	wArr, ok := wVal.(Array)
	if !ok || len(wArr) != 3 {
		return Dict{}, errors.New("native/cos: XRef stream /W must have 3 integers")
	}
	var w [3]int
	stride := 0
	for i := 0; i < 3; i++ {
		iv, ok := AsInt(wArr[i])
		if !ok || iv < 0 || iv > 8 {
			return Dict{}, errors.New("native/cos: invalid XRef /W width")
		}
		w[i] = int(iv)
		stride += int(iv)
	}
	if stride <= 0 {
		return Dict{}, errors.New("native/cos: zero XRef /W stride")
	}

	size64, ok := st.Dict.IntValue("Size")
	if !ok || size64 < 0 {
		return Dict{}, errors.New("native/cos: XRef stream missing valid /Size")
	}
	indices := [][2]int{{0, int(size64)}}
	if idxVal, hasIdx := st.Dict.Get("Index"); hasIdx {
		idxArr, ok := idxVal.(Array)
		if !ok || len(idxArr)%2 != 0 {
			return Dict{}, errors.New("native/cos: invalid XRef /Index array")
		}
		indices = indices[:0]
		for i := 0; i < len(idxArr); i += 2 {
			first, ok1 := AsInt(idxArr[i])
			cnt, ok2 := AsInt(idxArr[i+1])
			if !ok1 || !ok2 || first < 0 || cnt < 0 {
				return Dict{}, errors.New("native/cos: negative XRef /Index entry")
			}
			indices = append(indices, [2]int{int(first), int(cnt)})
		}
	}

	pos := 0
	readField := func(n int) uint64 {
		var v uint64
		for k := 0; k < n; k++ {
			v = (v << 8) | uint64(rawXRef[pos])
			pos++
		}
		return v
	}

	hasObjStm := false
	for _, sub := range indices {
		firstID, count := sub[0], sub[1]
		if count > f.budget.MaxObjects {
			return Dict{}, fmt.Errorf("native/cos: XRef /Index count %d exceeds MaxObjects=%d", count, f.budget.MaxObjects)
		}
		for i := 0; i < count; i++ {
			if pos+stride > len(rawXRef) {
				return Dict{}, errors.New("native/cos: truncated XRef stream payload")
			}
			typ := uint64(1) // Default type is 1 when W[0] == 0 (ISO 32000-2 Table 18)
			if w[0] > 0 {
				typ = readField(w[0])
			}
			f2 := readField(w[1])
			f3 := readField(w[2])

			objID := firstID + i
			if objID == 0 {
				continue
			}
			if _, exists := f.xref[objID]; exists {
				continue
			}
			switch typ {
			case 0:
				f.xref[objID] = xrefEntry{kind: xrefFree}
			case 1:
				f.xref[objID] = xrefEntry{kind: xrefInUse, offset: int64(f2), gen: int(f3)}
			case 2:
				hasObjStm = true
				f.xref[objID] = xrefEntry{kind: xrefCompressed, offset: int64(f2), gen: int(f3)}
			}
		}
	}
	if hasObjStm {
		f.syntaxFeats = append(f.syntaxFeats, native.FeatureObjStm)
	}
	return st.Dict, nil
}

func (f *File) verifyStrictXRefOffsets(ctx context.Context) error {
	checked := 0
	for objID, ent := range f.xref {
		if ent.kind != xrefInUse {
			continue
		}
		checked++
		if checked&1023 == 0 && ctx != nil {
			if err := ctx.Err(); err != nil {
				return err
			}
		}
		if ent.offset <= 0 || ent.offset >= int64(len(f.data)) {
			return native.Decline(fmt.Sprintf("object %d xref offset %d out of file bounds", objID, ent.offset), native.FeatureBrokenXRef)
		}
		lex := NewLexer(f.data, 64)
		lex.SetPos(int(ent.offset))
		t1, e1 := lex.Next()
		t2, e2 := lex.Next()
		t3, e3 := lex.Next()
		if e1 != nil || e2 != nil || e3 != nil ||
			t1.Kind != TokInt || int(t1.Int) != objID ||
			t2.Kind != TokInt || int(t2.Int) != ent.gen ||
			t3.Kind != TokKeyword || t3.Str != "obj" {
			return native.Decline(fmt.Sprintf("object %d %d xref offset %d does not match indirect object header", objID, ent.gen, ent.offset), native.FeatureBrokenXRef)
		}
	}
	return nil
}

func (f *File) parseIndirectObjectAt(ctx context.Context, offset int, wantObj, wantGen int, allowDecrypt bool) (Value, int, int, error) {
	if offset < 0 || offset >= len(f.data) {
		return nil, 0, 0, fmt.Errorf("native/cos: object offset %d out of range", offset)
	}
	lex := NewLexer(f.data, int(f.budget.LimitStreamBytes()))
	lex.SetPos(offset)

	t1, e1 := lex.Next()
	t2, e2 := lex.Next()
	t3, e3 := lex.Next()
	if e1 != nil || e2 != nil || e3 != nil || t1.Kind != TokInt || t2.Kind != TokInt || t3.Kind != TokKeyword || t3.Str != "obj" {
		return nil, 0, 0, fmt.Errorf("native/cos: expected '<id> <gen> obj' at offset %d", offset)
	}
	objID, gen := int(t1.Int), int(t2.Int)
	if wantObj >= 0 && (objID != wantObj || gen != wantGen) {
		return nil, 0, 0, fmt.Errorf("native/cos: header %d %d obj != expected %d %d obj at offset %d", objID, gen, wantObj, wantGen, offset)
	}

	var decFn func([]byte) ([]byte, error)
	if allowDecrypt && f.cryptHandler != nil && objID != f.encryptObjID {
		decFn = func(raw []byte) ([]byte, error) {
			return f.cryptHandler.DecryptString(objID, gen, raw)
		}
	}
	p := newObjParser(lex, f.budget.MaxDepth, f.budget.MaxObjects, decFn)
	val, err := p.parseValue(0)
	if err != nil {
		return nil, 0, 0, err
	}

	nt, err := p.nextToken()
	if err != nil {
		return nil, 0, 0, err
	}

	if d, isDict := val.(Dict); isDict && nt.Kind == TokKeyword && nt.Str == "stream" {
		// Advance past single EOL after `stream`: `\r\n` or `\n` (ISO 32000-2 §7.3.8.1).
		pos := lex.Pos()
		if pos < len(f.data) && f.data[pos] == ' ' {
			// Tolerate single trailing space before EOL produced by some generators? Wait: strict ISO allows SP? No, check CRLF/LF.
			for pos < len(f.data) && f.data[pos] == ' ' {
				pos++
			}
		}
		if pos < len(f.data) && f.data[pos] == '\r' {
			if pos+1 < len(f.data) && f.data[pos+1] == '\n' {
				pos += 2
			} else {
				return nil, 0, 0, fmt.Errorf("native/cos: stream keyword followed by bare CR in object %d", objID)
			}
		} else if pos < len(f.data) && f.data[pos] == '\n' {
			pos++
		} else {
			return nil, 0, 0, fmt.Errorf("native/cos: stream keyword missing EOL in object %d", objID)
		}

		lenVal, hasLen := d.Get("Length")
		var streamLen int64 = -1
		lenOK := false
		if hasLen {
			if resolvedLen, lerr := f.resolveNoLock(ctx, lenVal, 0); lerr == nil {
				if sv, ok := AsInt(resolvedLen); ok && sv >= 0 && int64(pos)+sv <= int64(len(f.data)) {
					streamLen = sv
					lenOK = true
				}
			}
		}

		var rawSlice []byte
		repairedStream := false
		if lenOK {
			endPos := pos + int(streamLen)
			lex.SetPos(endPos)
			esTok, esErr := lex.Next()
			if esErr == nil && esTok.Kind == TokKeyword && esTok.Str == "endstream" {
				rawSlice = f.data[pos:endPos]
			} else {
				lenOK = false
			}
		}

		if !lenOK {
			f.syntaxFeats = append(f.syntaxFeats, native.FeatureRepair)
			if !f.profile.SupportsAndAllows(native.FeatureRepair) {
				return nil, 0, 0, native.Decline(fmt.Sprintf("stream object %d /Length invalid or misaligned with endstream", objID), native.FeatureRepair)
			}
			scanned, afterES, ok := scanStreamEnd(f.data, pos)
			if !ok {
				return nil, 0, 0, fmt.Errorf("native/cos: stream object %d missing endstream", objID)
			}
			rawSlice = scanned
			lex.SetPos(afterES)
			repairedStream = true
			f.addRepairNoLock(fmt.Sprintf("repaired stream /Length on object %d (%d -> %d bytes)", objID, streamLen, len(rawSlice)))
		}

		eoTok, err := lex.Next()
		if err != nil || eoTok.Kind != TokKeyword || eoTok.Str != "endobj" {
			f.syntaxFeats = append(f.syntaxFeats, native.FeatureRepair)
			if !f.profile.SupportsAndAllows(native.FeatureRepair) {
				return nil, 0, 0, native.Decline(fmt.Sprintf("stream object %d missing endobj", objID), native.FeatureRepair)
			}
			if !repairedStream {
				f.addRepairNoLock(fmt.Sprintf("tolerated missing endobj on stream object %d", objID))
			} else {
				f.addRepairNoLock(fmt.Sprintf("tolerated missing endobj on stream object %d", objID))
			}
		}

		return &Stream{
			ObjID: objID,
			Gen:   gen,
			Dict:  d,
			Raw:   rawSlice,
		}, objID, gen, nil
	}

	if nt.Kind != TokKeyword || nt.Str != "endobj" {
		f.syntaxFeats = append(f.syntaxFeats, native.FeatureRepair)
		if !f.profile.SupportsAndAllows(native.FeatureRepair) {
			return nil, 0, 0, native.Decline(fmt.Sprintf("object %d missing endobj", objID), native.FeatureRepair)
		}
		f.addRepairNoLock(fmt.Sprintf("tolerated missing endobj on object %d", objID))
	}
	return val, objID, gen, nil
}

func (f *File) extractCryptParams(ctx context.Context, encVal Value) (crypt.Params, error) {
	resolved, err := f.Resolve(ctx, encVal)
	if err != nil {
		return crypt.Params{}, err
	}
	d, ok := resolved.(Dict)
	if !ok {
		return crypt.Params{}, errors.New("native/cos: /Encrypt is not a dictionary")
	}
	var p crypt.Params
	p.EncryptObjID = f.encryptObjID
	p.Filter = d.NameValue("Filter")
	p.SubFilter = d.NameValue("SubFilter")
	if v, ok := d.IntValue("V"); ok {
		p.V = int(v)
	}
	if r, ok := d.IntValue("R"); ok {
		p.R = int(r)
	}
	if l, ok := d.IntValue("Length"); ok {
		p.LengthBits = int(l)
	}
	if perm, ok := d.IntValue("P"); ok {
		p.P = int32(perm)
	}
	if em, ok := d.BoolValue("EncryptMetadata"); ok {
		p.EncryptMetadata = em
		p.HasEncryptMeta = true
	}
	p.StmF = d.NameValue("StmF")
	p.StrF = d.NameValue("StrF")

	bytesOf := func(key string) ([]byte, error) {
		v, ok := d.Get(key)
		if !ok {
			return nil, nil
		}
		rv, err := f.Resolve(ctx, v)
		if err != nil {
			return nil, err
		}
		s, ok := rv.(String)
		if !ok {
			return nil, fmt.Errorf("native/cos: /Encrypt /%s is not a string", key)
		}
		return s.Raw, nil
	}
	var berr error
	if p.O, berr = bytesOf("O"); berr != nil {
		return p, berr
	}
	if p.U, berr = bytesOf("U"); berr != nil {
		return p, berr
	}
	if p.OE, berr = bytesOf("OE"); berr != nil {
		return p, berr
	}
	if p.UE, berr = bytesOf("UE"); berr != nil {
		return p, berr
	}
	if p.Perms, berr = bytesOf("Perms"); berr != nil {
		return p, berr
	}

	if cfVal, ok := d.Get("CF"); ok {
		cfResolved, err := f.Resolve(ctx, cfVal)
		if err != nil {
			return p, err
		}
		if cfDict, ok := cfResolved.(Dict); ok {
			p.CF = make(map[string]crypt.CryptFilter, len(cfDict.Entries))
			for _, e := range cfDict.Entries {
				ev, err := f.Resolve(ctx, e.Val)
				if err != nil {
					return p, err
				}
				if sub, ok := ev.(Dict); ok {
					var cf crypt.CryptFilter
					cf.CFM = sub.NameValue("CFM")
					if l, ok := sub.IntValue("Length"); ok {
						cf.Length = int(l)
					}
					p.CF[string(e.Key)] = cf
				}
			}
		}
	}

	if idVal, ok := f.trailer.Get("ID"); ok {
		idResolved, err := f.Resolve(ctx, idVal)
		if err == nil {
			if arr, ok := idResolved.(Array); ok && len(arr) > 0 {
				if s0, ok := arr[0].(String); ok {
					p.ID0 = s0.Raw
				}
			}
		}
	}
	return p, nil
}

// Version returns the PDF header version string (e.g. "1.4", "1.7", "2.0").
func (f *File) Version() string { return f.version }

// Trailer returns the root trailer dictionary.
func (f *File) Trailer() Dict { return f.trailer }

// SyntaxFeatures returns the file-structure features observed when opening f.
func (f *File) SyntaxFeatures() []native.Feature {
	return native.NormalizeFeatures(f.syntaxFeats)
}

// CryptFeatures returns the encryption features observed when opening f.
func (f *File) CryptFeatures() []native.Feature {
	return native.NormalizeFeatures(f.cryptFeats)
}

type streamTrackerKey struct{}

// WithStreamTracker attaches a fresh operation-scoped decompression budget
// tracker initialized from budget to ctx if ctx does not already carry one.
// Nested stream decodes within the same operation share that tracker, while
// subsequent page renders or page checks each receive their own budget.
func WithStreamTracker(ctx context.Context, budget native.Budget) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	if ctx.Value(streamTrackerKey{}) != nil {
		return ctx
	}
	return context.WithValue(ctx, streamTrackerKey{}, filter.NewTracker(budget))
}

// WithExistingStreamTracker attaches tr to ctx if tr is non-nil and ctx does
// not already carry an operation-scoped tracker.
func WithExistingStreamTracker(ctx context.Context, tr *filter.Tracker) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	if tr == nil || ctx.Value(streamTrackerKey{}) != nil {
		return ctx
	}
	return context.WithValue(ctx, streamTrackerKey{}, tr)
}

// Tracker returns the file's open-time decompression budget tracker.
func (f *File) Tracker() *filter.Tracker { return f.tracker }

// StreamTracker returns the operation-scoped decompression tracker attached to
// ctx by WithStreamTracker, or falls back to the file's open-time tracker.
func (f *File) StreamTracker(ctx context.Context) *filter.Tracker {
	if ctx != nil {
		if tr, ok := ctx.Value(streamTrackerKey{}).(*filter.Tracker); ok && tr != nil {
			return tr
		}
	}
	return f.tracker
}

// ObjectIDs returns all in-use object IDs in the cross-reference table/streams.
func (f *File) ObjectIDs() []int {
	ids := make([]int, 0, len(f.xref))
	for id, ent := range f.xref {
		if ent.kind != xrefFree {
			ids = append(ids, id)
		}
	}
	return ids
}

// Resolve dereferences Ref values lazily (returning Null{} for missing/free
// indirect objects per ISO 32000-2 §7.3.10) and returns direct values as-is.
func (f *File) Resolve(ctx context.Context, v Value) (Value, error) {
	if _, isRef := v.(Ref); !isRef {
		return v, nil
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.resolveNoLock(ctx, v, 0)
}

func (f *File) resolveNoLock(ctx context.Context, v Value, depth int) (Value, error) {
	if depth > f.budget.MaxDepth {
		return nil, errors.New("native/cos: indirect reference chain exceeds MaxDepth")
	}
	ref, isRef := v.(Ref)
	if !isRef {
		return v, nil
	}
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
	}
	if cached, ok := f.cache[ref.Obj]; ok {
		return f.resolveNoLock(ctx, cached, depth+1)
	}
	ent, ok := f.xref[ref.Obj]
	if !ok || ent.kind == xrefFree {
		return Null{}, nil
	}
	if f.loading[ref.Obj] {
		return nil, fmt.Errorf("native/cos: cycle detected while loading object %d", ref.Obj)
	}
	f.loading[ref.Obj] = true
	defer delete(f.loading, ref.Obj)

	switch ent.kind {
	case xrefInUse:
		if ent.gen != ref.Gen {
			return Null{}, nil
		}
		parsed, _, _, err := f.parseIndirectObjectAt(ctx, int(ent.offset), ref.Obj, ref.Gen, true)
		if err != nil {
			return nil, err
		}
		f.cache[ref.Obj] = parsed
		return f.resolveNoLock(ctx, parsed, depth+1)

	case xrefCompressed:
		if ref.Gen != 0 {
			return Null{}, nil
		}
		stmID := int(ent.offset)
		objMap, err := f.unpackObjStmNoLock(ctx, stmID)
		if err != nil {
			return nil, err
		}
		val, found := objMap[ref.Obj]
		if !found {
			return Null{}, nil
		}
		f.cache[ref.Obj] = val
		return f.resolveNoLock(ctx, val, depth+1)

	default:
		return Null{}, nil
	}
}

func (f *File) unpackObjStmNoLock(ctx context.Context, stmID int) (map[int]Value, error) {
	if existing, ok := f.objStms[stmID]; ok {
		return existing, nil
	}
	stVal, err := f.resolveNoLock(ctx, Ref{Obj: stmID, Gen: 0}, 0)
	if err != nil {
		return nil, err
	}
	st, ok := stVal.(*Stream)
	if !ok || st.Dict.NameValue("Type") != "ObjStm" {
		return nil, fmt.Errorf("native/cos: object %d is not a /Type /ObjStm stream", stmID)
	}
	n64, ok1 := st.Dict.IntValue("N")
	first64, ok2 := st.Dict.IntValue("First")
	if !ok1 || !ok2 || n64 < 0 || first64 < 0 {
		return nil, fmt.Errorf("native/cos: invalid /N or /First on ObjStm %d", stmID)
	}
	if int(n64) > f.budget.MaxObjects {
		return nil, fmt.Errorf("native/cos: ObjStm %d /N=%d exceeds MaxObjects=%d", stmID, n64, f.budget.MaxObjects)
	}

	decoded, err := f.decodeStreamNoLock(ctx, st)
	if err != nil {
		return nil, err
	}
	first := int(first64)
	if first > len(decoded) {
		return nil, fmt.Errorf("native/cos: ObjStm %d /First=%d out of decoded range %d", stmID, first, len(decoded))
	}

	hdrLex := NewLexer(decoded[:first], int(f.budget.LimitStreamBytes()))
	type pair struct {
		id  int
		off int
	}
	pairs := make([]pair, 0, int(n64))
	for i := 0; i < int(n64); i++ {
		idTok, e1 := hdrLex.Next()
		offTok, e2 := hdrLex.Next()
		if e1 != nil || e2 != nil || idTok.Kind != TokInt || offTok.Kind != TokInt {
			return nil, fmt.Errorf("native/cos: malformed header in ObjStm %d", stmID)
		}
		absOff := first + int(offTok.Int)
		if absOff < first || absOff > len(decoded) {
			return nil, fmt.Errorf("native/cos: out-of-bounds offset in ObjStm %d", stmID)
		}
		pairs = append(pairs, pair{id: int(idTok.Int), off: absOff})
	}

	bodyLex := NewLexer(decoded, int(f.budget.LimitStreamBytes()))
	// Objects inside an ObjStm were already decrypted as part of the ObjStm stream!
	p := newObjParser(bodyLex, f.budget.MaxDepth, f.budget.MaxObjects, nil)
	res := make(map[int]Value, len(pairs))
	for _, pr := range pairs {
		bodyLex.SetPos(pr.off)
		p.peeked = false
		val, err := p.parseValue(0)
		if err != nil {
			return nil, fmt.Errorf("native/cos: parsing object %d in ObjStm %d: %w", pr.id, stmID, err)
		}
		res[pr.id] = val
	}
	f.objStms[stmID] = res
	return res, nil
}

// ExtractFilterSteps inspects an indirect stream dictionary and returns its
// ordered filter.Step pipeline plus all referenced filter and predictor
// features. Inline-image abbreviations (/F, /DP) are intentionally NOT
// recognized on indirect streams because ISO 32000-2 §7.3.8.2 Table 5 defines
// /F on a stream dictionary as an external file specification.
func (f *File) ExtractFilterSteps(ctx context.Context, d Dict) ([]filter.Step, []native.Feature, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.extractFilterStepsMode(ctx, d, false)
}

// ExtractInlineImageFilterSteps inspects an inline image dictionary (BI...ID...EI)
// where ISO 32000-2 §8.9.7 Table 91 permits /F and /DP abbreviations for
// /Filter and /DecodeParms.
func (f *File) ExtractInlineImageFilterSteps(ctx context.Context, d Dict) ([]filter.Step, []native.Feature, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.extractFilterStepsMode(ctx, d, true)
}

func (f *File) extractFilterSteps(ctx context.Context, d Dict) ([]filter.Step, []native.Feature, error) {
	return f.extractFilterStepsMode(ctx, d, false)
}

func (f *File) extractFilterStepsMode(ctx context.Context, d Dict, inline bool) ([]filter.Step, []native.Feature, error) {
	if !inline {
		for _, extKey := range []string{"F", "FFilter", "FDecodeParms"} {
			if extVal, hasExt := d.Get(extKey); hasExt {
				extRes, err := f.resolveNoLock(ctx, extVal, 0)
				if err != nil {
					return nil, nil, err
				}
				if _, isNull := extRes.(Null); !isNull {
					return nil, nil, fmt.Errorf("native/cos: external file stream key /%s is not supported", extKey)
				}
			}
		}
	}
	fVal, hasF := d.Get("Filter")
	if !hasF && inline {
		fVal, hasF = d.Get("F")
	}
	if !hasF {
		return nil, nil, nil
	}
	fResolved, err := f.resolveNoLock(ctx, fVal, 0)
	if err != nil {
		return nil, nil, err
	}

	var names []string
	switch fv := fResolved.(type) {
	case Name:
		names = []string{string(fv)}
	case Array:
		for _, elem := range fv {
			er, err := f.resolveNoLock(ctx, elem, 0)
			if err != nil {
				return nil, nil, err
			}
			nm, ok := er.(Name)
			if !ok {
				return nil, nil, errors.New("native/cos: /Filter array element is not a /Name")
			}
			names = append(names, string(nm))
		}
	default:
		return nil, nil, errors.New("native/cos: /Filter must be /Name or Array")
	}

	var parmsList []Dict
	dpVal, hasDP := d.Get("DecodeParms")
	if !hasDP && inline {
		dpVal, hasDP = d.Get("DP")
	}
	if hasDP {
		dpResolved, err := f.resolveNoLock(ctx, dpVal, 0)
		if err != nil {
			return nil, nil, err
		}
		switch dv := dpResolved.(type) {
		case Dict:
			parmsList = []Dict{dv}
		case Array:
			for _, elem := range dv {
				er, err := f.resolveNoLock(ctx, elem, 0)
				if err != nil {
					return nil, nil, err
				}
				if sub, ok := er.(Dict); ok {
					parmsList = append(parmsList, sub)
				} else {
					parmsList = append(parmsList, Dict{})
				}
			}
		}
	}

	steps := make([]filter.Step, len(names))
	var feats []native.Feature
	for i, nm := range names {
		var pd Dict
		if i < len(parmsList) {
			pd = parmsList[i]
		}
		fp, perr := f.extractSingleFilterParamsNoLock(ctx, pd)
		if perr != nil {
			return nil, nil, perr
		}
		if (nm == "JBIG2Decode") && pd.Has("JBIG2Globals") {
			if gv, ok := pd.Get("JBIG2Globals"); ok {
				gRes, gerr := f.resolveNoLock(ctx, gv, 0)
				if gerr != nil {
					return nil, nil, fmt.Errorf("native/cos: resolving JBIG2Globals: %w", gerr)
				}
				if _, isNull := gRes.(Null); !isNull {
					gst, ok := gRes.(*Stream)
					if !ok {
						return nil, nil, errors.New("native/cos: /JBIG2Globals is not a stream")
					}
					gBytes, derr := f.decodeStreamNoLock(ctx, gst)
					if derr != nil {
						return nil, nil, fmt.Errorf("native/cos: decoding JBIG2Globals: %w", derr)
					}
					fp.JBIG2Globals = gBytes
				}
			}
		}
		steps[i] = filter.Step{Name: nm, Params: fp}
		if feat, ok := filter.FeatureForFilter(nm, fp); ok {
			feats = append(feats, feat)
		}
		if pfeat, ok := filter.FeatureForPredictor(fp); ok {
			feats = append(feats, pfeat)
		}
	}
	return steps, native.NormalizeFeatures(feats), nil
}

// ExtractSingleFilterParams parses a /DecodeParms dictionary into filter.Params.
func ExtractSingleFilterParams(d Dict) filter.Params {
	var p filter.Params
	if v, ok := d.IntValue("Predictor"); ok {
		p.Predictor = int(v)
	}
	if v, ok := d.IntValue("Columns"); ok {
		p.Columns = int(v)
		p.HasColumns = true
	}
	if v, ok := d.IntValue("Colors"); ok {
		p.Colors = int(v)
	}
	if v, ok := d.IntValue("BitsPerComponent"); ok {
		p.BitsPerComponent = int(v)
	}
	if v, ok := d.IntValue("EarlyChange"); ok {
		p.EarlyChange = int(v)
		p.HasEarlyChange = true
	}
	if nm := d.NameValue("Name"); nm != "" {
		p.CryptName = nm
	}
	if v, ok := d.IntValue("K"); ok {
		// A fax decoder selects the coding scheme by sign, even when the
		// PDF integer is wider than the host int.
		p.K = int(max(int64(math.MinInt), min(int64(math.MaxInt), v)))
	}
	if b, ok := d.BoolValue("EndOfLine"); ok {
		p.EndOfLine = b
	}
	if b, ok := d.BoolValue("EncodedByteAlign"); ok {
		p.EncodedByteAlign = b
	}
	if b, ok := d.BoolValue("EndOfBlock"); ok {
		p.EndOfBlock = b
		p.HasEndOfBlock = true
	}
	if b, ok := d.BoolValue("BlackIs1"); ok {
		p.BlackIs1 = b
	}
	if v, ok := d.IntValue("Rows"); ok {
		p.Rows = int(v)
	}
	if v, ok := d.IntValue("DamagedRowsBeforeError"); ok {
		p.DamagedRowsBeforeError = int(v)
	}
	if v, ok := d.IntValue("ColorTransform"); ok {
		p.ColorTransform = int(v)
		p.HasColorTransform = true
	}
	return p
}

func (f *File) extractSingleFilterParamsNoLock(ctx context.Context, d Dict) (filter.Params, error) {
	if len(d.Entries) == 0 {
		return filter.Params{}, nil
	}
	resolved := Dict{Entries: make([]DictEntry, 0, len(d.Entries))}
	for _, e := range d.Entries {
		rv, err := f.resolveNoLock(ctx, e.Val, 0)
		if err != nil {
			return filter.Params{}, err
		}
		resolved.Entries = append(resolved.Entries, DictEntry{Key: e.Key, Val: rv})
	}
	return ExtractSingleFilterParams(resolved), nil
}

func (f *File) resolvedDictInt(ctx context.Context, d Dict, key string) (int64, bool) {
	v, ok := d.Get(key)
	if !ok {
		return 0, false
	}
	rv, err := f.Resolve(ctx, v)
	if err != nil {
		return 0, false
	}
	iv, ok := rv.(Int)
	return int64(iv), ok
}

func (f *File) beginStreamDecodeNoLock(objID int) error {
	if f.budget.MaxDepth > 0 && f.decodeDepth >= f.budget.MaxDepth {
		return fmt.Errorf("native/cos: stream decode nesting depth exceeds MaxDepth=%d", f.budget.MaxDepth)
	}
	if objID > 0 {
		if f.decoding[objID] {
			return fmt.Errorf("native/cos: cycle detected while decoding stream object %d", objID)
		}
		f.decoding[objID] = true
	}
	f.decodeDepth++
	return nil
}

func (f *File) endStreamDecodeNoLock(objID int) {
	f.decodeDepth--
	if objID > 0 {
		delete(f.decoding, objID)
	}
}

// DecodeImageStream decrypts st (when applicable) and runs all stream filters
// except a trailing image-specific codec (DCTDecode, JBIG2Decode, or JPXDecode),
// returning the decoded payload alongside any trailing codec name and params.
func (f *File) DecodeImageStream(ctx context.Context, st *Stream, profile native.Profile) ([]byte, string, filter.Params, error) {
	if st == nil {
		return nil, "", filter.Params{}, nil
	}
	f.mu.Lock()
	if err := f.beginStreamDecodeNoLock(st.ObjID); err != nil {
		f.mu.Unlock()
		return nil, "", filter.Params{}, err
	}
	steps, _, err := f.extractFilterSteps(ctx, st.Dict)
	f.endStreamDecodeNoLock(st.ObjID)
	f.mu.Unlock()
	if err != nil {
		return nil, "", filter.Params{}, err
	}

	// If CCITT omits /Columns or /Rows in /DecodeParms, inherit Image /Width and /Height
	imgW, _ := f.resolvedDictInt(ctx, st.Dict, "Width")
	imgH, _ := f.resolvedDictInt(ctx, st.Dict, "Height")
	for i := range steps {
		if steps[i].Name == "CCITTFaxDecode" || steps[i].Name == "CCF" {
			if !steps[i].Params.HasColumns && imgW > 0 {
				steps[i].Params.Columns = int(imgW)
				steps[i].Params.HasColumns = true
			}
			if steps[i].Params.Rows == 0 && imgH > 0 {
				steps[i].Params.Rows = int(imgH)
			}
		}
	}

	// Check all filter & predictor gates up front
	var declined []native.Feature
	for _, s := range steps {
		if feat, ok := filter.FeatureForFilter(s.Name, s.Params); ok && !profile.SupportsAndAllows(feat) {
			declined = append(declined, feat)
		}
		if pfeat, ok := filter.FeatureForPredictor(s.Params); ok && !profile.SupportsAndAllows(pfeat) {
			declined = append(declined, pfeat)
		}
	}
	if len(declined) > 0 {
		return nil, "", filter.Params{}, native.Decline("unsupported or disallowed image stream filter", declined...)
	}

	hasIdentityCrypt := len(steps) > 0 && steps[0].Name == "Crypt" && steps[0].Params.Effective().CryptName == "Identity"

	raw := st.Raw
	if f.cryptHandler != nil {
		raw, err = f.cryptHandler.DecryptStream(st.ObjID, st.Gen, raw, false, hasIdentityCrypt)
		if err != nil {
			return nil, "", filter.Params{}, err
		}
	}

	var terminal string
	var termParms filter.Params
	pipeSteps := steps
	if len(steps) > 0 {
		last := steps[len(steps)-1]
		switch last.Name {
		case "DCTDecode", "DCT", "JBIG2Decode", "JPXDecode":
			terminal = last.Name
			termParms = last.Params
			pipeSteps = steps[:len(steps)-1]
		}
	}
	data, err := filter.DecodePipeline(ctx, raw, pipeSteps, profile, f.StreamTracker(ctx))
	if err != nil {
		return nil, "", filter.Params{}, err
	}
	return data, terminal, termParms, nil
}

// DecodeStream decrypts (when applicable) and runs the filter pipeline on st.
func (f *File) DecodeStream(ctx context.Context, st *Stream) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.decodeStreamNoLock(ctx, st)
}

func (f *File) decodeStreamNoLock(ctx context.Context, st *Stream) ([]byte, error) {
	if st == nil {
		return nil, nil
	}
	if err := f.beginStreamDecodeNoLock(st.ObjID); err != nil {
		return nil, err
	}
	defer f.endStreamDecodeNoLock(st.ObjID)
	steps, _, err := f.extractFilterSteps(ctx, st.Dict)
	if err != nil {
		return nil, err
	}
	isMeta := st.Dict.NameValue("Type") == "Metadata"
	isXRef := st.Dict.NameValue("Type") == "XRef"
	hasIdentityCrypt := len(steps) > 0 && steps[0].Name == "Crypt" && steps[0].Params.Effective().CryptName == "Identity"

	raw := st.Raw
	if f.cryptHandler != nil && !isXRef {
		raw, err = f.cryptHandler.DecryptStream(st.ObjID, st.Gen, raw, isMeta, hasIdentityCrypt)
		if err != nil {
			return nil, err
		}
	}
	return filter.DecodePipeline(ctx, raw, steps, f.profile, f.StreamTracker(ctx))
}

// FormatVersionHelper normalizes e.g. Catalog /Version override if present.
func NormalizeVersion(headerVer, catalogVer string) string {
	cv := strings.TrimSpace(catalogVer)
	if len(cv) >= 3 && cv[1] == '.' && cv > headerVer {
		return cv
	}
	return headerVer
}
