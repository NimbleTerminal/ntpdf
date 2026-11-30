package pdfdoc

import (
	"errors"
	"fmt"
	"io"

	"nimbleterminal.dev/ntpdf/native"
	"nimbleterminal.dev/ntpdf/native/crypt"
)

// A cross-reference must point at an object the lexical preflight visited.
// Otherwise a reader could follow an offset into a string/comment/stream and
// decode a hidden stream whose bytes the preflight deliberately skipped.
type pdfXrefEntry struct {
	ref        pdfRef
	offset     int64
	compressed bool
	index      int64
}

type pdfSectionEntry struct {
	entry pdfXrefEntry
	free  bool
}

type pdfXrefSection struct {
	entries []pdfSectionEntry
	trailer pdfDict
}

type pdfXrefTarget struct {
	source string
	offset int64
}

func (b *pdfStreamBudget) checkXrefTargets() error {
	targets := b.xrefTargets
	if b.lastStartXref >= 0 {
		targets = append(targets, b.lastStartXrefTarget)
	}
	for _, target := range targets {
		if !b.xrefOffsets[target.offset] {
			return fmt.Errorf("PDF cross-reference pointer is outside validated boundaries (%s)", target.source)
		}
	}
	return nil
}

func (b *pdfStreamBudget) buildActiveXref() {
	b.activeXref = map[int64]pdfSectionEntry{}
	if b.lastStartXref < 0 {
		return
	}
	b.mergedTrailer = pdfDict{}
	queue := []int64{b.lastStartXrefTarget.offset}
	visited := map[int64]bool{}
	for len(queue) > 0 {
		off := queue[0]
		queue = queue[1:]
		if visited[off] {
			continue
		}
		visited[off] = true
		sec := b.xrefSections[off]
		if sec == nil {
			continue
		}
		for _, se := range sec.entries {
			id := se.entry.ref.id
			if id == 0 {
				continue
			}
			if _, exists := b.activeXref[id]; !exists {
				b.activeXref[id] = se
			}
		}
		for k, v := range sec.trailer {
			if _, exists := b.mergedTrailer[k]; !exists {
				b.mergedTrailer[k] = v
			}
		}
		if xstm, ok := sec.trailer["XRefStm"].(int64); ok && xstm >= 0 {
			queue = append(queue, xstm)
		}
		if prev, ok := sec.trailer["Prev"].(int64); ok && prev >= 0 {
			queue = append(queue, prev)
		}
	}
	b.xrefBuilt = true
}

func (b *pdfStreamBudget) resolve(v any) (any, bool) {
	return b.resolveDepth(v, 0)
}

func (b *pdfStreamBudget) resolveDepth(v any, depth int) (any, bool) {
	if depth > 16 {
		return nil, false
	}
	ref, isRef := v.(pdfRef)
	if !isRef {
		return v, true
	}
	if !b.xrefBuilt {
		defs := b.objectDefs[ref]
		if len(defs) != 1 {
			return nil, false
		}
		if _, isStream := defs[0].val.(pdfStreamObject); isStream {
			return defs[0].val, true
		}
		return b.resolveDepth(defs[0].val, depth+1)
	}
	se, exists := b.activeXref[ref.id]
	if !exists || se.free {
		return "null", true
	}
	if se.entry.compressed {
		if ref.gen != 0 {
			return "null", true
		}
		val, ok := b.objStmValues[pdfRef{ref.id, 0}]
		if !ok {
			return nil, false
		}
		return b.resolveDepth(val, depth+1)
	}
	if se.entry.offset == 0 || se.entry.ref.gen != ref.gen {
		return "null", true
	}
	val, ok := b.objectDefsByOffset[se.entry.offset]
	if !ok {
		return nil, false
	}
	if _, isStream := val.(pdfStreamObject); isStream {
		return val, true
	}
	return b.resolveDepth(val, depth+1)
}

func (b *pdfStreamBudget) initCrypt() error {
	if b.mergedTrailer == nil {
		return nil
	}
	encVal, hasEnc := b.mergedTrailer["Encrypt"]
	if !hasEnc {
		return nil
	}
	if ref, isRef := encVal.(pdfRef); isRef {
		b.encryptObjID = int(ref.id)
	}
	encResolved, ok := b.resolve(encVal)
	if !ok {
		return errors.New("PDF /Encrypt dictionary cannot be safely resolved")
	}
	if pdfNull(encResolved) {
		return nil
	}
	encDict, ok := encResolved.(pdfDict)
	if !ok {
		return errors.New("invalid PDF /Encrypt dictionary")
	}

	var p crypt.Params
	p.EncryptObjID = b.encryptObjID

	nameOf := func(d pdfDict, key string) (string, error) {
		v, exists := d[key]
		if !exists {
			return "", nil
		}
		rv, ok := b.resolve(v)
		if !ok {
			return "", fmt.Errorf("invalid PDF /Encrypt /%s", key)
		}
		if pdfNull(rv) {
			return "", nil
		}
		nm, ok := rv.(pdfName)
		if !ok {
			return "", fmt.Errorf("invalid PDF /Encrypt /%s", key)
		}
		return string(nm), nil
	}
	intOf := func(d pdfDict, key string) (int64, bool, error) {
		v, exists := d[key]
		if !exists {
			return 0, false, nil
		}
		rv, ok := b.resolve(v)
		if !ok {
			return 0, false, fmt.Errorf("invalid PDF /Encrypt /%s", key)
		}
		if pdfNull(rv) {
			return 0, false, nil
		}
		n, ok := rv.(int64)
		if !ok {
			return 0, false, fmt.Errorf("invalid PDF /Encrypt /%s", key)
		}
		return n, true, nil
	}
	bytesOf := func(d pdfDict, key string) ([]byte, error) {
		v, exists := d[key]
		if !exists {
			return nil, nil
		}
		rv, ok := b.resolve(v)
		if !ok {
			return nil, fmt.Errorf("invalid PDF /Encrypt /%s", key)
		}
		if pdfNull(rv) {
			return nil, nil
		}
		s, ok := rv.(pdfString)
		if !ok {
			return nil, fmt.Errorf("invalid PDF /Encrypt /%s", key)
		}
		return s.decode()
	}

	var err error
	if p.Filter, err = nameOf(encDict, "Filter"); err != nil {
		return err
	}
	if p.SubFilter, err = nameOf(encDict, "SubFilter"); err != nil {
		return err
	}
	if v, has, err := intOf(encDict, "V"); err != nil {
		return err
	} else if has {
		p.V = int(v)
	}
	if r, has, err := intOf(encDict, "R"); err != nil {
		return err
	} else if has {
		p.R = int(r)
	}
	if l, has, err := intOf(encDict, "Length"); err != nil {
		return err
	} else if has {
		p.LengthBits = int(l)
	}
	if perm, has, err := intOf(encDict, "P"); err != nil {
		return err
	} else if has {
		p.P = int32(perm)
	}
	if emVal, exists := encDict["EncryptMetadata"]; exists {
		emResolved, ok := b.resolve(emVal)
		if !ok {
			return errors.New("invalid PDF /Encrypt /EncryptMetadata")
		}
		if !pdfNull(emResolved) {
			switch emResolved {
			case "true":
				p.EncryptMetadata = true
				p.HasEncryptMeta = true
			case "false":
				p.EncryptMetadata = false
				p.HasEncryptMeta = true
			default:
				return errors.New("invalid PDF /Encrypt /EncryptMetadata")
			}
		}
	}
	if p.StmF, err = nameOf(encDict, "StmF"); err != nil {
		return err
	}
	if p.StrF, err = nameOf(encDict, "StrF"); err != nil {
		return err
	}
	if p.O, err = bytesOf(encDict, "O"); err != nil {
		return err
	}
	if p.U, err = bytesOf(encDict, "U"); err != nil {
		return err
	}
	if p.OE, err = bytesOf(encDict, "OE"); err != nil {
		return err
	}
	if p.UE, err = bytesOf(encDict, "UE"); err != nil {
		return err
	}
	if p.Perms, err = bytesOf(encDict, "Perms"); err != nil {
		return err
	}
	if cfVal, exists := encDict["CF"]; exists {
		cfResolved, ok := b.resolve(cfVal)
		if !ok {
			return errors.New("invalid PDF /Encrypt /CF")
		}
		if cfDict, ok := cfResolved.(pdfDict); ok {
			p.CF = make(map[string]crypt.CryptFilter, len(cfDict))
			for cfKey, subVal := range cfDict {
				subResolved, ok := b.resolve(subVal)
				if !ok {
					return errors.New("invalid PDF /Encrypt /CF entry")
				}
				if subDict, ok := subResolved.(pdfDict); ok {
					var cf crypt.CryptFilter
					if cf.CFM, err = nameOf(subDict, "CFM"); err != nil {
						return err
					}
					if l, has, err := intOf(subDict, "Length"); err != nil {
						return err
					} else if has {
						cf.Length = int(l)
					}
					p.CF[cfKey] = cf
				}
			}
		}
	}
	if idVal, exists := b.mergedTrailer["ID"]; exists {
		if idResolved, ok := b.resolve(idVal); ok {
			if arr, ok := idResolved.([]any); ok && len(arr) > 0 {
				if elem0, ok := b.resolve(arr[0]); ok {
					if s0, ok := elem0.(pdfString); ok {
						if b0, err := s0.decode(); err == nil {
							p.ID0 = b0
						}
					}
				}
			}
		}
	}

	h, err := crypt.NewHandler(p, native.DefaultProfile())
	if err != nil {
		return err
	}
	b.cryptHandler = h
	return nil
}

func (b *pdfStreamBudget) checkReferences() error {
	if err := b.checkXrefTargets(); err != nil {
		return err
	}
	for ref := range b.usedIntegers {
		n, ok := b.actualIntegers[ref]
		if !ok || n != b.integers[ref] {
			return fmt.Errorf("PDF indirect integer does not match validated object (object %d)", ref.id)
		}
	}
	var inUse map[pdfRef]bool
	if b.lastStartXref >= 0 && len(b.usedIntegers) > 0 {
		inUse = make(map[pdfRef]bool, len(b.references))
	}
	for _, x := range b.references {
		if x.compressed {
			ids := b.objectStreams[x.offset]
			if x.index < 0 || x.index >= int64(len(ids)) || ids[x.index] != x.ref.id {
				return fmt.Errorf("PDF xref points outside validated object stream (object %d in stream %d at index %d)", x.ref.id, x.offset, x.index)
			}
			if inUse != nil {
				inUse[x.ref] = true
			}
		} else if x.offset == 0 {
			if b.usedIntegers[x.ref] {
				return fmt.Errorf("PDF indirect integer resolves to free xref entry at offset 0 (object %d)", x.ref.id)
			}
		} else if ref, ok := b.objects[x.offset]; !ok || ref != x.ref {
			return fmt.Errorf("PDF xref points outside validated object boundaries (object %d at offset %d)", x.ref.id, x.offset)
		} else if inUse != nil {
			inUse[x.ref] = true
		}
	}
	if inUse != nil {
		for ref := range b.usedIntegers {
			if !inUse[ref] {
				return fmt.Errorf("PDF indirect integer is not in cross-reference table (object %d)", ref.id)
			}
		}
	}
	return nil
}

func (b *pdfStreamBudget) objectStream(ref pdfRef, d pdfDict, data []byte) error {
	n, ok1 := b.resolvedInt(d["N"])
	first, ok2 := b.resolvedInt(d["First"])
	if !ok1 || !ok2 || n < 0 || n > 65536 || first < 0 || first > int64(len(data)) {
		return errors.New("PDF object stream header exceeds limits")
	}
	p := &pdfSyntax{data: data[:first], until: b.until}
	ids := make([]int64, n)
	offsets := make([]int64, n+1)
	for i := range n {
		id, err := p.value(0)
		if err != nil {
			return err
		}
		offset, err := p.value(0)
		if err != nil {
			return err
		}
		var ok1, ok2 bool
		ids[i], ok1 = id.(int64)
		offsets[i], ok2 = offset.(int64)
		if !ok1 || !ok2 || ids[i] < 0 || ids[i] > 1<<20 || offsets[i] < 0 || offsets[i] > int64(len(data))-first || (i > 0 && offsets[i] <= offsets[i-1]) {
			return errors.New("invalid PDF object stream index")
		}
	}
	offsets[n] = int64(len(data)) - first
	for i := range n {
		q := &pdfSyntax{data: data[first+offsets[i] : first+offsets[i+1]], until: b.until}
		value, err := q.value(0)
		if err != nil {
			return err
		}
		objRef := pdfRef{ids[i], 0}
		if err := b.recordInteger(objRef, value); err != nil {
			return err
		}
		if _, err := q.value(0); err != io.EOF {
			return errors.New("PDF object stream contains trailing syntax")
		}
		// Incremental revisions can store different values for the same
		// object ID. Only the container and index selected by the active
		// cross-reference entry supply the value used for decoding.
		active := b.activeXref[objRef.id]
		if !active.free && active.entry.compressed && active.entry.offset == ref.id && active.entry.index == int64(i) {
			b.objStmValues[objRef] = value
		}
	}
	if _, exists := b.objectStreams[ref.id]; exists {
		return errors.New("ambiguous PDF object stream")
	}
	b.objectStreams[ref.id] = ids
	return nil
}

func (b *pdfStreamBudget) xrefStream(xrefOffset int64, d pdfDict, data []byte) error {
	widths, ok := d["W"].([]any)
	if !ok || len(widths) != 3 {
		return errors.New("invalid PDF xref widths")
	}
	var w [3]int
	row := 0
	for i, v := range widths {
		n, ok := v.(int64)
		if !ok || n < 0 || n > 8 {
			return errors.New("invalid PDF xref width")
		}
		w[i] = int(n)
		row += int(n)
	}
	if row == 0 {
		return errors.New("empty PDF xref row")
	}
	var err error
	data, err = b.xrefPredictor(d, data, row)
	if err != nil {
		return err
	}
	size, ok := d["Size"].(int64)
	if !ok || size < 0 || size > 1<<20 {
		return errors.New("invalid PDF xref size")
	}
	index := []any{int64(0), size}
	if value, exists := d["Index"]; exists {
		index, ok = value.([]any)
		if !ok {
			return errors.New("invalid PDF xref index")
		}
	}
	if len(index)%2 != 0 {
		return errors.New("invalid PDF xref index")
	}
	sec := &pdfXrefSection{trailer: d}
	for i := 0; i < len(index); i += 2 {
		start, ok1 := index[i].(int64)
		count, ok2 := index[i+1].(int64)
		if !ok1 || !ok2 || start < 0 || count < 0 || start > size || count > size-start || count > int64(len(data)/row) {
			return errors.New("PDF xref index exceeds bounds")
		}
		for j := int64(0); j < count; j++ {
			var fields [3]int64
			for k, n := range w {
				var value uint64
				for _, c := range data[:n] {
					value = value<<8 | uint64(c)
				}
				data = data[n:]
				if value > 1<<63-1 {
					return errors.New("PDF xref integer overflow")
				}
				fields[k] = int64(value)
			}
			if w[0] == 0 {
				fields[0] = 1
			}
			switch fields[0] {
			case 0:
				sec.entries = append(sec.entries, pdfSectionEntry{
					entry: pdfXrefEntry{ref: pdfRef{start + j, fields[2]}},
					free:  true,
				})
			case 1:
				ent := pdfXrefEntry{ref: pdfRef{start + j, fields[2]}, offset: fields[1]}
				if err := b.addReference(ent); err != nil {
					return err
				}
				sec.entries = append(sec.entries, pdfSectionEntry{entry: ent})
			case 2:
				ent := pdfXrefEntry{ref: pdfRef{start + j, 0}, offset: fields[1], index: fields[2], compressed: true}
				if err := b.addReference(ent); err != nil {
					return err
				}
				sec.entries = append(sec.entries, pdfSectionEntry{entry: ent})
			default:
				return errors.New("invalid PDF xref entry type")
			}
		}
	}
	if len(data) != 0 {
		return errors.New("PDF xref has trailing bytes")
	}
	b.xrefSections[xrefOffset] = sec
	return nil
}

func (b *pdfStreamBudget) xrefPredictor(d pdfDict, data []byte, row int) ([]byte, error) {
	nFilters := 0
	fResolved, fok := b.resolve(d["Filter"])
	if !fok {
		return nil, errors.New("indirect PDF filters cannot be safely budgeted")
	}
	switch f := fResolved.(type) {
	case pdfName:
		nFilters = 1
	case []any:
		nFilters = len(f)
	}
	if nFilters == 0 {
		return data, nil
	}
	params, ok := b.resolve(d["DecodeParms"])
	if !ok {
		return nil, errors.New("indirect PDF decode parameters cannot be safely budgeted")
	}
	if list, ok := params.([]any); ok {
		if len(list) < nFilters {
			return data, nil
		}
		params, ok = b.resolve(list[nFilters-1])
		if !ok {
			return nil, errors.New("indirect PDF decode parameters cannot be safely budgeted")
		}
	}
	if pdfNull(params) {
		return data, nil
	}
	p, ok := params.(pdfDict)
	if !ok {
		return nil, errors.New("indirect PDF decode parameters cannot be safely budgeted")
	}
	var pred int64 = 1
	if pv, exists := p["Predictor"]; exists {
		var pok bool
		pred, pok = b.integer(pv)
		if !pok {
			return nil, errors.New("unsupported PDF xref predictor")
		}
	}
	if pred == 1 {
		return data, nil
	}
	var columns int64 = 1
	if cv, exists := p["Columns"]; exists {
		var cok bool
		columns, cok = b.integer(cv)
		if !cok {
			return nil, errors.New("unsupported PDF xref predictor")
		}
	}
	colors, hasColors := int64(1), false
	if clv, exists := p["Colors"]; exists {
		var clok bool
		colors, clok = b.integer(clv)
		if !clok {
			return nil, errors.New("unsupported PDF xref predictor")
		}
		hasColors = true
	}
	bits, hasBits := int64(8), false
	if bv, exists := p["BitsPerComponent"]; exists {
		var bok bool
		bits, bok = b.integer(bv)
		if !bok {
			return nil, errors.New("unsupported PDF xref predictor")
		}
		hasBits = true
	}
	if pred < 10 || pred > 15 || columns != int64(row) || (hasColors && colors != 1) || (hasBits && bits != 8) || len(data)%(row+1) != 0 {
		return nil, errors.New("unsupported PDF xref predictor")
	}
	out := make([]byte, 0, len(data))
	prev := make([]byte, row)
	for len(data) > 0 {
		filter := data[0]
		data = data[1:]
		current := data[:row]
		data = data[row:]
		for i := range current {
			left, above, upperLeft := byte(0), prev[i], byte(0)
			if i > 0 {
				left = current[i-1]
				upperLeft = prev[i-1]
			}
			switch filter {
			case 0:
			case 1:
				current[i] += left
			case 2:
				current[i] += above
			case 3:
				current[i] += byte((int(left) + int(above)) / 2)
			case 4:
				current[i] += pdfPaeth(left, above, upperLeft)
			default:
				return nil, errors.New("invalid PDF xref PNG filter")
			}
		}
		out = append(out, current...)
		copy(prev, current)
	}
	return out, nil
}

func pdfPaeth(a, b, c byte) byte {
	p := int(a) + int(b) - int(c)
	abs := func(n int) int {
		if n < 0 {
			return -n
		}
		return n
	}
	pa, pb, pc := abs(p-int(a)), abs(p-int(b)), abs(p-int(c))
	if pa <= pb && pa <= pc {
		return a
	}
	if pb <= pc {
		return b
	}
	return c
}

func (b *pdfStreamBudget) recordInteger(ref pdfRef, value any) error {
	n, ok := value.(int64)
	if expected, exists := b.integers[ref]; exists && (!ok || n != expected) {
		return errors.New("ambiguous PDF indirect integer")
	}
	if ok {
		b.actualIntegers[ref] = n
	}
	return nil
}

func (b *pdfStreamBudget) addReference(x pdfXrefEntry) error {
	if len(b.references) >= 1<<20 {
		return errors.New("PDF has too many cross references")
	}
	b.references = append(b.references, x)
	return nil
}

func (b *pdfStreamBudget) xrefPointers(d pdfDict) error {
	for _, key := range []string{"Prev", "XRefStm"} {
		if v, exists := d[key]; exists {
			offset, ok := v.(int64)
			if !ok || offset < 0 {
				return fmt.Errorf("invalid PDF cross-reference pointer (/%s)", key)
			}
			b.xrefTargets = append(b.xrefTargets, pdfXrefTarget{
				source: fmt.Sprintf("/%s %d", key, offset),
				offset: offset,
			})
		}
	}
	return nil
}
