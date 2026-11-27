// Copyright (c) 2026 Neomantra Corp
// SPDX-License-Identifier: MIT

package cos

import (
	"bytes"
	"context"
	"fmt"
	"slices"

	"nimbleterminal.dev/ntpdf/native"
)

// Repairs returns a copy of all repair audit messages recorded while opening
// or resolving objects in f under GateRepair.
func (f *File) Repairs() []string {
	if f == nil {
		return nil
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.repairs)
}

func (f *File) addRepairNoLock(msg string) {
	for _, existing := range f.repairs {
		if existing == msg {
			return
		}
	}
	f.repairs = append(f.repairs, msg)
}

// rebuildXRefFromBody scans f.data for `<id> <gen> obj` headers and `trailer`
// dictionaries when startxref or xref offsets are damaged and GateRepair is open.
func (f *File) rebuildXRefFromBody(ctx context.Context, reason string) error {
	n := len(f.data)
	rebuilt := make(map[int]xrefEntry)
	var foundTrailer Dict
	hasTrailer := false

	i := 0
	for i < n {
		if i&65535 == 0 && ctx != nil {
			if err := ctx.Err(); err != nil {
				return err
			}
		}

		// Skip binary payload inside `stream ... endstream` so byte sequences
		// inside compressed streams are never mistaken for `obj` headers.
		if i+6 <= n && (i == 0 || IsWhite(f.data[i-1]) || IsDelim(f.data[i-1])) &&
			bytes.Equal(f.data[i:i+6], []byte("stream")) &&
			(i+6 == n || f.data[i+6] == '\r' || f.data[i+6] == '\n' || f.data[i+6] == ' ') {
			if endIdx := bytes.Index(f.data[i+6:], []byte("endstream")); endIdx >= 0 {
				i += 6 + endIdx + len("endstream")
				continue
			}
		}

		// Check `trailer` keyword
		if i+7 <= n && (i == 0 || IsWhite(f.data[i-1]) || IsDelim(f.data[i-1])) &&
			bytes.Equal(f.data[i:i+7], []byte("trailer")) &&
			(i+7 == n || IsWhite(f.data[i+7]) || IsDelim(f.data[i+7])) {
			lex := NewLexer(f.data, int(f.budget.LimitStreamBytes()))
			lex.SetPos(i + 7)
			p := newObjParser(lex, f.budget.MaxDepth, f.budget.MaxObjects, nil)
			if tv, err := p.parseValue(0); err == nil {
				if td, ok := tv.(Dict); ok {
					// Merge later trailer entries over earlier ones
					if !hasTrailer {
						foundTrailer = td
						hasTrailer = true
					} else {
						merged := slices.Clone(foundTrailer.Entries)
						for _, e := range td.Entries {
							replaced := false
							for k := range merged {
								if merged[k].Key == e.Key {
									merged[k].Val = e.Val
									replaced = true
									break
								}
							}
							if !replaced {
								merged = append(merged, e)
							}
						}
						foundTrailer = Dict{Entries: merged}
					}
				}
			}
			i += 7
			continue
		}

		// Check `<id> <gen> obj` at boundary
		if f.data[i] >= '1' && f.data[i] <= '9' && (i == 0 || IsWhite(f.data[i-1]) || IsDelim(f.data[i-1])) {
			if objID, gen, nextPos, ok := matchObjHeader(f.data, i); ok {
				if len(rebuilt) >= f.budget.MaxObjects {
					return fmt.Errorf("native/cos: repair scan exceeded MaxObjects=%d", f.budget.MaxObjects)
				}
				rebuilt[objID] = xrefEntry{
					kind:   xrefInUse,
					offset: int64(i),
					gen:    gen,
				}
				i = nextPos
				continue
			}
		}
		i++
	}

	if len(rebuilt) == 0 {
		return native.Decline("unable to locate any indirect objects during xref repair", native.FeatureBrokenXRef)
	}
	f.xref = rebuilt

	if hasTrailer {
		f.trailer = foundTrailer
	}

	// If /Root is still missing (e.g. damaged xref-stream file with no classic `trailer`),
	// scan parsed top-level dictionaries for `/Type /Catalog` and `/Type /Info`.
	if !f.trailer.Has("Root") {
		var entries []DictEntry
		entries = append(entries, f.trailer.Entries...)
		for objID, ent := range f.xref {
			val, _, _, err := f.parseIndirectObjectAt(ctx, int(ent.offset), objID, ent.gen, false)
			if err != nil {
				continue
			}
			var d Dict
			switch x := val.(type) {
			case Dict:
				d = x
			case *Stream:
				d = x.Dict
				if d.NameValue("Type") == "XRef" {
					if rVal, ok := d.Get("Root"); ok && !hasDictKey(entries, "Root") {
						entries = append(entries, DictEntry{Key: "Root", Val: rVal})
					}
					if iVal, ok := d.Get("Info"); ok && !hasDictKey(entries, "Info") {
						entries = append(entries, DictEntry{Key: "Info", Val: iVal})
					}
					if eVal, ok := d.Get("Encrypt"); ok && !hasDictKey(entries, "Encrypt") {
						entries = append(entries, DictEntry{Key: "Encrypt", Val: eVal})
					}
					if idVal, ok := d.Get("ID"); ok && !hasDictKey(entries, "ID") {
						entries = append(entries, DictEntry{Key: "ID", Val: idVal})
					}
				}
			}
			if d.NameValue("Type") == "Catalog" && !hasDictKey(entries, "Root") {
				entries = append(entries, DictEntry{Key: "Root", Val: Ref{Obj: objID, Gen: ent.gen}})
			}
		}
		f.trailer = Dict{Entries: entries}
	}

	if !f.trailer.Has("Root") {
		return native.Decline("unable to recover /Root Catalog during xref repair", native.FeatureBrokenXRef)
	}

	f.addRepairNoLock(fmt.Sprintf("reconstructed xref table via full-body scan (%d objects; cause: %s)", len(f.xref), reason))
	return nil
}

func hasDictKey(entries []DictEntry, key Name) bool {
	for _, e := range entries {
		if e.Key == key {
			return true
		}
	}
	return false
}

func matchObjHeader(data []byte, start int) (objID int, gen int, after int, ok bool) {
	n := len(data)
	p := start
	for p < n && data[p] >= '0' && data[p] <= '9' {
		objID = objID*10 + int(data[p]-'0')
		if objID > 10_000_000 {
			return 0, 0, 0, false
		}
		p++
	}
	if p == start || p >= n || !IsWhite(data[p]) {
		return 0, 0, 0, false
	}
	for p < n && IsWhite(data[p]) {
		p++
	}
	genStart := p
	for p < n && data[p] >= '0' && data[p] <= '9' {
		gen = gen*10 + int(data[p]-'0')
		if gen > 65535 {
			return 0, 0, 0, false
		}
		p++
	}
	if p == genStart || p >= n || !IsWhite(data[p]) {
		return 0, 0, 0, false
	}
	for p < n && IsWhite(data[p]) {
		p++
	}
	if p+3 > n || data[p] != 'o' || data[p+1] != 'b' || data[p+2] != 'j' {
		return 0, 0, 0, false
	}
	p += 3
	if p < n && !IsWhite(data[p]) && !IsDelim(data[p]) {
		return 0, 0, 0, false
	}
	return objID, gen, p, true
}

func scanStreamEnd(data []byte, startPos int) (raw []byte, afterEndstream int, ok bool) {
	idx := bytes.Index(data[startPos:], []byte("endstream"))
	if idx < 0 {
		return nil, 0, false
	}
	endPos := startPos + idx
	after := endPos + len("endstream")
	// Strip single preceding EOL before `endstream` (ISO 32000-2 §7.3.8.1)
	if endPos >= startPos+2 && data[endPos-2] == '\r' && data[endPos-1] == '\n' {
		endPos -= 2
	} else if endPos >= startPos+1 && (data[endPos-1] == '\n' || data[endPos-1] == '\r') {
		endPos--
	}
	return data[startPos:endPos], after, true
}
