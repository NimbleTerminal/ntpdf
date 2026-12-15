// Copyright (c) 2026 Neomantra Corp
// SPDX-License-Identifier: MIT

package font

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"sort"
)

type sfntCharMap struct {
	hasUnicode bool
	hasMac10   bool
	mac10      [256]uint32
	hasSym30   bool
	sym30      map[uint16]uint32
}

func (m *sfntCharMap) lookupMac10(c byte) (uint32, bool) {
	if m == nil || !m.hasMac10 {
		return 0, false
	}
	g := m.mac10[c]
	return g, g != 0
}

func (m *sfntCharMap) lookupSym30(code uint16) (uint32, bool) {
	if m == nil || !m.hasSym30 {
		return 0, false
	}
	g := m.sym30[code]
	return g, g != 0
}

// prepareEmbeddedSFNT validates and repairs PDF-embedded /FontFile2 and
// OpenType /FontFile3 SFNT streams before passing them to go-text/typesetting:
//  1. Verifies SFNT magic, directory bounds, and critical table invariants
//     (head/bhed, maxp, hhea/hmtx, loca/glyf, cmap, and CFF 1.0) using
//     overflow-safe uint64 checks before any downstream buffer allocation.
//  2. Strips non-PDF/unused layout, color, bitmap, and CFF2 tables so
//     untrusted auxiliary tables cannot trigger downstream parser faults.
//  3. Injects a minimal 36-byte empty Format-4 `cmap` table when `cmap` is
//     omitted (permitted by ISO 32000-2 §9.6.5 & §9.7.4.2).
//  4. Zero-pads truncated `hmtx` tables when a PDF font subsetter writes only
//     `numOfLongHorMetrics * 4` bytes and omits trailing `leftSideBearing`
//     entries for unused glyph slots `numOfLongHorMetrics .. numGlyphs-1`.
func prepareEmbeddedSFNT(raw []byte) ([]byte, *cffProgramGuard, error) {
	if len(raw) < 12 {
		return nil, nil, errors.New("truncated SFNT header")
	}
	tag := string(raw[0:4])
	if tag != "\x00\x01\x00\x00" && tag != "true" && tag != "OTTO" && tag != "typ1" {
		return nil, nil, errors.New("unsupported SFNT header tag")
	}
	numTables := int(binary.BigEndian.Uint16(raw[4:6]))
	if numTables <= 0 || numTables > 128 || len(raw) < 12+numTables*16 {
		return nil, nil, errors.New("invalid SFNT table directory")
	}

	type tbl struct {
		tag  string
		cs   uint32
		data []byte
	}
	tables := make([]tbl, 0, numTables+1)
	byTag := make(map[string]int, numTables)
	seenRawTag := make(map[string]bool, numTables)
	droppedTables := false
	for i := 0; i < numTables; i++ {
		p := 12 + i*16
		t := string(raw[p : p+4])
		cs := binary.BigEndian.Uint32(raw[p+4 : p+8])
		off := uint64(binary.BigEndian.Uint32(raw[p+8 : p+12]))
		ln := uint64(binary.BigEndian.Uint32(raw[p+12 : p+16]))
		if off+ln > uint64(len(raw)) {
			return nil, nil, fmt.Errorf("SFNT table %q exceeds stream bounds", t)
		}
		if seenRawTag[t] {
			droppedTables = true
			continue
		}
		seenRawTag[t] = true
		if !isAllowedEmbeddedSFNTTable(t) {
			droppedTables = true
			continue
		}
		byTag[t] = len(tables)
		tables = append(tables, tbl{tag: t, cs: cs, data: raw[int(off):int(off+ln)]})
	}

	headIdx, hasHead := byTag["bhed"]
	if !hasHead {
		headIdx, hasHead = byTag["head"]
	}
	if !hasHead || len(tables[headIdx].data) < 54 {
		return nil, nil, errors.New("missing or short SFNT head table")
	}
	headData := tables[headIdx].data

	mxIdx, hasMaxp := byTag["maxp"]
	if !hasMaxp || len(tables[mxIdx].data) < 6 {
		return nil, nil, errors.New("missing or short SFNT maxp table")
	}
	numGlyphs := int(binary.BigEndian.Uint16(tables[mxIdx].data[4:6]))
	if numGlyphs <= 0 {
		return nil, nil, errors.New("empty SFNT maxp numGlyphs")
	}

	if hhIdx, ok := byTag["hhea"]; ok {
		hhea := tables[hhIdx].data
		if len(hhea) >= 36 {
			nhm := int(binary.BigEndian.Uint16(hhea[34:36]))
			if nhm <= 0 || nhm > numGlyphs {
				return nil, nil, errors.New("invalid SFNT hhea numberOfHMetrics")
			}
		}
	}

	if locaIdx, ok := byTag["loca"]; ok {
		var glyfData []byte
		if gIdx, hasGlyf := byTag["glyf"]; hasGlyf {
			glyfData = tables[gIdx].data
		}
		isLongLoca := int16(binary.BigEndian.Uint16(headData[50:52])) == 1
		if err := validateSFNTLocaAndGlyf(tables[locaIdx].data, glyfData, numGlyphs, isLongLoca); err != nil {
			return nil, nil, err
		}
	}

	var cffGuard *cffProgramGuard
	if cffIdx, ok := byTag["CFF "]; ok {
		guard, err := parseAndValidateCFF1(tables[cffIdx].data)
		if err != nil {
			return nil, nil, err
		}
		if len(guard.charstrings) == numGlyphs {
			cffGuard = guard
		}
	}

	cmapIdx, hasCmap := byTag["cmap"]
	if hasCmap {
		if err := validateSFNTCmap(tables[cmapIdx].data); err != nil {
			return nil, nil, err
		}
	}

	needHmtxPad := false
	wantHmtxLen := 0
	if hmIdx, ok1 := byTag["hmtx"]; ok1 {
		if hhIdx, ok2 := byTag["hhea"]; ok2 {
			hhea := tables[hhIdx].data
			hmtx := tables[hmIdx].data
			if len(hhea) >= 36 {
				nhm := int(binary.BigEndian.Uint16(hhea[34:36]))
				if nhm > 0 && numGlyphs > nhm && numGlyphs <= 65535 && len(hmtx) >= nhm*4 {
					wantHmtxLen = nhm*4 + (numGlyphs-nhm)*2
					if len(hmtx) < wantHmtxLen {
						needHmtxPad = true
					}
				}
			}
		}
	}

	if hasCmap && !needHmtxPad && !droppedTables {
		return raw, cffGuard, nil
	}

	if needHmtxPad {
		hmIdx := byTag["hmtx"]
		padded := make([]byte, wantHmtxLen)
		copy(padded, tables[hmIdx].data)
		tables[hmIdx].data = padded
	}

	if !hasCmap {
		// Minimal 36-byte `cmap` table with one empty Format-4 (3, 1) subtable.
		var cmapTable [36]byte
		binary.BigEndian.PutUint16(cmapTable[0:2], 0)        // version
		binary.BigEndian.PutUint16(cmapTable[2:4], 1)        // numTables = 1
		binary.BigEndian.PutUint16(cmapTable[4:6], 3)        // platformID = 3 (Windows)
		binary.BigEndian.PutUint16(cmapTable[6:8], 1)        // encodingID = 1 (Unicode BMP)
		binary.BigEndian.PutUint32(cmapTable[8:12], 12)      // subtable offset = 12
		binary.BigEndian.PutUint16(cmapTable[12:14], 4)      // format = 4
		binary.BigEndian.PutUint16(cmapTable[14:16], 24)     // length = 24
		binary.BigEndian.PutUint16(cmapTable[16:18], 0)      // language = 0
		binary.BigEndian.PutUint16(cmapTable[18:20], 2)      // segCountX2 = 2
		binary.BigEndian.PutUint16(cmapTable[20:22], 2)      // searchRange = 2
		binary.BigEndian.PutUint16(cmapTable[22:24], 0)      // entrySelector = 0
		binary.BigEndian.PutUint16(cmapTable[24:26], 0)      // rangeShift = 0
		binary.BigEndian.PutUint16(cmapTable[26:28], 0xFFFF) // endCode[0]
		binary.BigEndian.PutUint16(cmapTable[28:30], 0)      // reservedPad
		binary.BigEndian.PutUint16(cmapTable[30:32], 0xFFFF) // startCode[0]
		binary.BigEndian.PutUint16(cmapTable[32:34], 1)      // idDelta[0] = 1
		binary.BigEndian.PutUint16(cmapTable[34:36], 0)      // idRangeOffset[0] = 0
		tables = append(tables, tbl{tag: "cmap", cs: 0, data: cmapTable[:]})
	}

	sort.Slice(tables, func(i, j int) bool { return tables[i].tag < tables[j].tag })

	newN := len(tables)
	totalLen := 12 + newN*16
	for _, t := range tables {
		aligned := (len(t.data) + 3) &^ 3
		if totalLen > (64<<20)-aligned {
			return nil, nil, errors.New("SFNT table directory exceeds 64 MiB")
		}
		totalLen += aligned
	}

	entrySel := 0
	for (1 << (entrySel + 1)) <= newN {
		entrySel++
	}
	searchRange := (1 << entrySel) * 16
	rangeShift := newN*16 - searchRange

	out := make([]byte, totalLen)
	copy(out[0:4], raw[0:4])
	binary.BigEndian.PutUint16(out[4:6], uint16(newN))
	binary.BigEndian.PutUint16(out[6:8], uint16(searchRange))
	binary.BigEndian.PutUint16(out[8:10], uint16(entrySel))
	binary.BigEndian.PutUint16(out[10:12], uint16(rangeShift))

	curOff := 12 + newN*16
	for i, t := range tables {
		p := 12 + i*16
		copy(out[p:p+4], t.tag)
		binary.BigEndian.PutUint32(out[p+4:p+8], t.cs)
		binary.BigEndian.PutUint32(out[p+8:p+12], uint32(curOff))
		binary.BigEndian.PutUint32(out[p+12:p+16], uint32(len(t.data)))
		copy(out[curOff:], t.data)
		curOff += (len(t.data) + 3) &^ 3
	}
	return out, cffGuard, nil
}

func isAllowedEmbeddedSFNTTable(tag string) bool {
	switch tag {
	case "head", "bhed", "maxp", "cmap", "OS/2", "hhea", "hmtx", "loca", "glyf", "CFF ":
		return true
	default:
		return false
	}
}

func validateSFNTLocaAndGlyf(loca, glyf []byte, numGlyphs int, isLong bool) error {
	want := (numGlyphs + 1) * 2
	if isLong {
		want = (numGlyphs + 1) * 4
	}
	if len(loca) < want {
		// ParseLoca will return EOF and NewFont will leave glyf empty.
		return nil
	}
	readOff := func(i int) uint64 {
		if isLong {
			return uint64(binary.BigEndian.Uint32(loca[4*i : 4*i+4]))
		}
		return 2 * uint64(binary.BigEndian.Uint16(loca[2*i:2*i+2]))
	}
	glyfLen := uint64(len(glyf))
	prev := readOff(0)
	if prev > glyfLen {
		return errors.New("SFNT loca[0] exceeds glyf length")
	}
	for i := 0; i < numGlyphs; i++ {
		next := readOff(i + 1)
		if next < prev || next > glyfLen {
			return errors.New("SFNT loca offsets out of bounds")
		}
		if next-prev >= 10 {
			g := glyf[int(prev):int(next)]
			nContours := int(int16(binary.BigEndian.Uint16(g[0:2])))
			if nContours > 0 && len(g) >= 10+nContours*2 {
				lastPt := binary.BigEndian.Uint16(g[10+(nContours-1)*2 : 10+nContours*2])
				for c := 0; c < nContours-1; c++ {
					pt := binary.BigEndian.Uint16(g[10+c*2 : 10+(c+1)*2])
					if pt > lastPt {
						return errors.New("SFNT simple glyph contour endpoints out of order")
					}
				}
			}
		}
		prev = next
	}
	return nil
}

func validateSFNTCmap(cmap []byte) error {
	if len(cmap) < 4 {
		return errors.New("short SFNT cmap header")
	}
	numTables := int(binary.BigEndian.Uint16(cmap[2:4]))
	if uint64(len(cmap)) < 4+uint64(numTables)*8 {
		return errors.New("truncated SFNT cmap directory")
	}
	for i := 0; i < numTables; i++ {
		off := uint64(binary.BigEndian.Uint32(cmap[4+i*8+4 : 4+i*8+8]))
		if off == 0 {
			continue
		}
		if off+2 > uint64(len(cmap)) {
			return errors.New("SFNT cmap subtable offset out of bounds")
		}
		sub := cmap[int(off):]
		format := binary.BigEndian.Uint16(sub[0:2])
		switch format {
		case 10:
			if len(sub) < 20 {
				return errors.New("short SFNT cmap format 10")
			}
			cnt := uint64(binary.BigEndian.Uint32(sub[16:20]))
			if 20+cnt*2 > uint64(len(sub)) {
				return errors.New("SFNT cmap format 10 array exceeds subtable")
			}
		case 12, 13:
			if len(sub) < 16 {
				return errors.New("short SFNT cmap format 12/13")
			}
			cnt := uint64(binary.BigEndian.Uint32(sub[12:16]))
			if 16+cnt*12 > uint64(len(sub)) {
				return errors.New("SFNT cmap format 12/13 groups exceed subtable")
			}
		case 14:
			if len(sub) < 10 {
				return errors.New("short SFNT cmap format 14")
			}
			nvs := uint64(binary.BigEndian.Uint32(sub[6:10]))
			if 10+nvs*11 > uint64(len(sub)) {
				return errors.New("SFNT cmap format 14 records exceed subtable")
			}
			for j := uint64(0); j < nvs; j++ {
				rec := sub[int(10+j*11):]
				defOff := uint64(binary.BigEndian.Uint32(rec[3:7]))
				if defOff != 0 {
					if defOff+4 > uint64(len(sub)) {
						return errors.New("SFNT cmap DefaultUVS offset out of bounds")
					}
					rc := uint64(binary.BigEndian.Uint32(sub[int(defOff):]))
					if defOff+4+rc*4 > uint64(len(sub)) {
						return errors.New("SFNT cmap DefaultUVS ranges exceed subtable")
					}
				}
				nonDefOff := uint64(binary.BigEndian.Uint32(rec[7:11]))
				if nonDefOff != 0 {
					if nonDefOff+4 > uint64(len(sub)) {
						return errors.New("SFNT cmap NonDefaultUVS offset out of bounds")
					}
					rc := uint64(binary.BigEndian.Uint32(sub[int(nonDefOff):]))
					if nonDefOff+4+rc*5 > uint64(len(sub)) {
						return errors.New("SFNT cmap NonDefaultUVS ranges exceed subtable")
					}
				}
			}
		}
	}
	return nil
}

// parseSFNTCharMap extracts Macintosh (1, 0) and Microsoft Symbol (3, 0) byte
// mappings plus Unicode subtable presence directly from raw SFNT bytes per
// ISO 32000-2 §9.6.5.4.
func parseSFNTCharMap(raw []byte) *sfntCharMap {
	if len(raw) < 12 {
		return nil
	}
	numTables := int(binary.BigEndian.Uint16(raw[4:6]))
	if numTables <= 0 || numTables > 128 || len(raw) < 12+numTables*16 {
		return nil
	}
	var cmapData []byte
	for i := 0; i < numTables; i++ {
		p := 12 + i*16
		if string(raw[p:p+4]) == "cmap" {
			off := uint64(binary.BigEndian.Uint32(raw[p+8 : p+12]))
			ln := uint64(binary.BigEndian.Uint32(raw[p+12 : p+16]))
			if ln >= 4 && off+ln <= uint64(len(raw)) {
				cmapData = raw[int(off):int(off+ln)]
			}
			break
		}
	}
	if len(cmapData) < 4 {
		return nil
	}

	nsub := int(binary.BigEndian.Uint16(cmapData[2:4]))
	if uint64(len(cmapData)) < 4+uint64(nsub)*8 {
		return nil
	}
	out := &sfntCharMap{sym30: make(map[uint16]uint32)}
	for i := 0; i < nsub; i++ {
		p := 4 + i*8
		pid := binary.BigEndian.Uint16(cmapData[p : p+2])
		eid := binary.BigEndian.Uint16(cmapData[p+2 : p+4])
		soff := uint64(binary.BigEndian.Uint32(cmapData[p+4 : p+8]))
		if soff+6 > uint64(len(cmapData)) {
			continue
		}
		if pid == 0 || (pid == 3 && (eid == 1 || eid == 10)) {
			out.hasUnicode = true
		}
		sub := cmapData[int(soff):]
		if pid == 1 && eid == 0 && !out.hasMac10 {
			for c := 0; c < 256; c++ {
				out.mac10[c] = lookupCmapSubtable(sub, uint16(c))
			}
			out.hasMac10 = true
		} else if pid == 3 && eid == 0 && !out.hasSym30 {
			for c := 0; c < 256; c++ {
				if g := lookupCmapSubtable(sub, uint16(c)); g != 0 {
					out.sym30[uint16(c)] = g
				}
				if g := lookupCmapSubtable(sub, 0xF000+uint16(c)); g != 0 {
					out.sym30[0xF000+uint16(c)] = g
				}
			}
			out.hasSym30 = len(out.sym30) > 0
		}
	}
	return out
}

func lookupCmapSubtable(sub []byte, code uint16) uint32 {
	if len(sub) < 6 {
		return 0
	}
	format := binary.BigEndian.Uint16(sub[0:2])
	switch format {
	case 0:
		if code < 256 && len(sub) >= 6+256 {
			return uint32(sub[6+int(code)])
		}
	case 6:
		if len(sub) < 10 {
			return 0
		}
		first := binary.BigEndian.Uint16(sub[6:8])
		cnt := binary.BigEndian.Uint16(sub[8:10])
		if code >= first && code-first < cnt {
			pos := 10 + int(code-first)*2
			if pos+2 <= len(sub) {
				return uint32(binary.BigEndian.Uint16(sub[pos : pos+2]))
			}
		}
	case 4:
		if len(sub) < 14 {
			return 0
		}
		segCount := int(binary.BigEndian.Uint16(sub[6:8])) / 2
		endBase := 14
		startBase := endBase + segCount*2 + 2
		deltaBase := startBase + segCount*2
		rangeBase := deltaBase + segCount*2
		if rangeBase+segCount*2 > len(sub) {
			return 0
		}
		for s := 0; s < segCount; s++ {
			endC := binary.BigEndian.Uint16(sub[endBase+s*2 : endBase+s*2+2])
			if code > endC {
				continue
			}
			startC := binary.BigEndian.Uint16(sub[startBase+s*2 : startBase+s*2+2])
			if code < startC {
				return 0
			}
			idDelta := int16(binary.BigEndian.Uint16(sub[deltaBase+s*2 : deltaBase+s*2+2]))
			idRangeOff := int(binary.BigEndian.Uint16(sub[rangeBase+s*2 : rangeBase+s*2+2]))
			if idRangeOff == 0 {
				return uint32(uint16(int32(code) + int32(idDelta)))
			}
			gOff := rangeBase + s*2 + idRangeOff + int(code-startC)*2
			if gOff+2 > len(sub) {
				return 0
			}
			g := binary.BigEndian.Uint16(sub[gOff : gOff+2])
			if g == 0 {
				return 0
			}
			return uint32(uint16(int32(g) + int32(idDelta)))
		}
	}
	return 0
}

// parseCFFCIDInfo parses CFF 1.0 Top DICT `ROS`, `charset` (Formats 0, 1, 2),
// and `FontMatrix` so bare CIDFontType0C streams map CID -> GID accurately.
func parseCFFCIDInfo(raw []byte, numGlyphs int) (map[uint32]uint32, float64) {
	upem := 1000.0
	if len(raw) < 8 || raw[0] != 1 || int(raw[2]) >= len(raw) {
		return nil, upem
	}
	pos := int(raw[2]) // hdrSize

	// Skip Name INDEX
	_, afterName, ok := readCFFIndexFirst(raw, pos)
	if !ok {
		return nil, upem
	}
	topDict, _, ok := readCFFIndexFirst(raw, afterName)
	if !ok {
		return nil, upem
	}

	isCID := false
	charsetOff := 0
	var stack []float64
	i := 0
	for i < len(topDict) {
		b0 := topDict[i]
		if b0 <= 21 {
			op := int(b0)
			i++
			if op == 12 {
				if i >= len(topDict) {
					break
				}
				op = 1200 + int(topDict[i])
				i++
			}
			switch op {
			case 1230: // ROS
				isCID = true
			case 15: // charset
				if len(stack) >= 1 {
					charsetOff = int(stack[len(stack)-1])
				}
			case 1207: // FontMatrix
				if len(stack) >= 6 && math.Abs(stack[0]) > 1e-9 {
					upem = math.Round(1.0 / math.Abs(stack[0]))
				}
			}
			stack = stack[:0]
			continue
		}
		val, next, ok := readCFFDictNumber(topDict, i)
		if !ok {
			break
		}
		stack = append(stack, val)
		i = next
	}

	if !isCID || charsetOff <= 0 || charsetOff >= len(raw) || numGlyphs <= 1 {
		return nil, upem
	}

	cidToGID := make(map[uint32]uint32, numGlyphs)
	cidToGID[0] = 0
	cs := raw[charsetOff:]
	if len(cs) < 1 {
		return cidToGID, upem
	}
	format := cs[0]
	p := 1
	gid := uint32(1)
	switch format {
	case 0:
		for gid < uint32(numGlyphs) && p+2 <= len(cs) {
			cid := uint32(binary.BigEndian.Uint16(cs[p : p+2]))
			if _, exists := cidToGID[cid]; !exists {
				cidToGID[cid] = gid
			}
			gid++
			p += 2
		}
	case 1:
		for gid < uint32(numGlyphs) && p+3 <= len(cs) {
			first := uint32(binary.BigEndian.Uint16(cs[p : p+2]))
			nLeft := uint32(cs[p+2])
			p += 3
			for k := uint32(0); k <= nLeft && gid < uint32(numGlyphs); k++ {
				cid := first + k
				if _, exists := cidToGID[cid]; !exists {
					cidToGID[cid] = gid
				}
				gid++
			}
		}
	case 2:
		for gid < uint32(numGlyphs) && p+4 <= len(cs) {
			first := uint32(binary.BigEndian.Uint16(cs[p : p+2]))
			nLeft := uint32(binary.BigEndian.Uint16(cs[p+2 : p+4]))
			p += 4
			for k := uint32(0); k <= nLeft && gid < uint32(numGlyphs); k++ {
				cid := first + k
				if _, exists := cidToGID[cid]; !exists {
					cidToGID[cid] = gid
				}
				gid++
			}
		}
	}
	return cidToGID, upem
}

func readCFFIndexFirst(data []byte, pos int) (first []byte, after int, ok bool) {
	items, next, err := scanCFFIndex(data, pos)
	if err != nil {
		return nil, 0, false
	}
	if len(items) == 0 {
		return nil, next, true
	}
	return items[0], next, true
}

func scanCFFIndex(data []byte, pos int) ([][]byte, int, error) {
	if pos < 0 || pos+2 > len(data) {
		return nil, 0, errors.New("truncated CFF INDEX count")
	}
	count := int(binary.BigEndian.Uint16(data[pos : pos+2]))
	if count == 0 {
		return nil, pos + 2, nil
	}
	if pos+3 > len(data) {
		return nil, 0, errors.New("truncated CFF INDEX offSize")
	}
	offSize := int(data[pos+2])
	if offSize < 1 || offSize > 4 {
		return nil, 0, errors.New("invalid CFF INDEX offSize")
	}
	offArrStart := pos + 3
	offArrBytes := (uint64(count) + 1) * uint64(offSize)
	if uint64(len(data)-offArrStart) < offArrBytes {
		return nil, 0, errors.New("truncated CFF INDEX offset array")
	}
	dataStart := offArrStart + int(offArrBytes)
	dataRem := uint64(len(data) - dataStart)
	readOff := func(idx int) uint64 {
		o := offArrStart + idx*offSize
		var v uint64
		for b := 0; b < offSize; b++ {
			v = (v << 8) | uint64(data[o+b])
		}
		return v
	}
	prev := uint64(0)
	if off0 := readOff(0); off0 != 1 {
		// 5176.CFF.pdf §5: offsets are 1-based; go-text/typesetting requires loc >= 1 and monotonic.
		if off0 == 0 || off0-1 > dataRem {
			return nil, 0, errors.New("invalid initial CFF INDEX offset")
		}
	}
	out := make([][]byte, count)
	for i := 0; i < count; i++ {
		loc0 := readOff(i)
		loc1 := readOff(i + 1)
		if loc0 == 0 || loc1 == 0 {
			return nil, 0, errors.New("zero CFF INDEX offset")
		}
		s := loc0 - 1
		e := loc1 - 1
		if i > 0 && s != prev {
			return nil, 0, errors.New("discontiguous CFF INDEX offset")
		}
		if e < s || e > dataRem {
			return nil, 0, errors.New("out-of-bounds CFF INDEX offset")
		}
		out[i] = data[dataStart+int(s) : dataStart+int(e)]
		prev = e
	}
	return out, dataStart + int(prev), nil
}

type cffTopDictMeta struct {
	charsetOff     int32
	charStringsOff int32
	privLen        int32
	privOff        int32
	fdArrayOff     int32
	fdSelectOff    int32
	isCID          bool
}

func parseCFFTopDictMeta(buf []byte) (cffTopDictMeta, error) {
	var (
		meta  cffTopDictMeta
		stack [513]float64
		top   int
	)
	popN := func(n int) bool {
		if n < 0 {
			top = 0
			return true
		}
		if top < n {
			return false
		}
		top -= n
		return true
	}
	i := 0
	for i < len(buf) {
		b0 := buf[i]
		if b0 == 28 || b0 == 29 || b0 == 30 || b0 >= 32 {
			val, next, ok := readCFFDictNumber(buf, i)
			if !ok || top >= len(stack) {
				return meta, errors.New("invalid CFF Top DICT operand")
			}
			stack[top] = val
			top++
			i = next
			continue
		}
		i++
		if b0 == 12 {
			if i >= len(buf) {
				return meta, errors.New("truncated escaped CFF Top DICT operator")
			}
			op2 := buf[i]
			i++
			switch op2 {
			case 0, 1, 2, 3, 4, 5, 8, 20, 21, 22, 31, 32, 33, 34, 35, 38:
				if !popN(1) {
					return meta, errors.New("CFF Top DICT stack underflow")
				}
			case 6: // CharstringType
				if top < 1 || int(stack[top-1]) != 2 {
					return meta, errors.New("unsupported CFF CharstringType")
				}
				top--
			case 7, 23: // FontMatrix, BaseFontBlend
				top = 0
			case 30: // ROS
				if !popN(3) {
					return meta, errors.New("CFF ROS stack underflow")
				}
				meta.isCID = true
			case 36: // FDArray
				if top < 1 {
					return meta, errors.New("CFF FDArray stack underflow")
				}
				meta.fdArrayOff = int32(stack[top-1])
				top--
			case 37: // FDSelect
				if top < 1 {
					return meta, errors.New("CFF FDSelect stack underflow")
				}
				meta.fdSelectOff = int32(stack[top-1])
				top--
			default:
				return meta, errors.New("invalid escaped CFF Top DICT operator")
			}
			continue
		}
		switch b0 {
		case 0, 1, 2, 3, 4, 13, 16:
			if !popN(1) {
				return meta, errors.New("CFF Top DICT stack underflow")
			}
		case 5, 14: // FontBBox, XUID
			top = 0
		case 15: // charset
			if top < 1 {
				return meta, errors.New("CFF charset stack underflow")
			}
			meta.charsetOff = int32(stack[top-1])
			top--
		case 17: // CharStrings
			if top < 1 {
				return meta, errors.New("CFF CharStrings stack underflow")
			}
			meta.charStringsOff = int32(stack[top-1])
			top--
		case 18: // Private
			if top < 2 {
				return meta, errors.New("CFF Private stack underflow")
			}
			meta.privLen = int32(stack[top-2])
			meta.privOff = int32(stack[top-1])
			top -= 2
		default:
			return meta, errors.New("invalid CFF Top DICT operator")
		}
	}
	return meta, nil
}

func parseCFFPrivateSubrs(raw []byte, privOff, privLen int32) ([][]byte, error) {
	if privLen == 0 {
		return nil, nil
	}
	if privLen < 0 || privOff < 0 || uint64(privOff)+uint64(privLen) > uint64(len(raw)) {
		return nil, errors.New("CFF Private DICT out of bounds")
	}
	buf := raw[int(privOff) : int(privOff)+int(privLen)]
	var (
		stack    [513]float64
		top      int
		subrsOff int32
	)
	i := 0
	for i < len(buf) {
		b0 := buf[i]
		if b0 == 28 || b0 == 29 || b0 == 30 || b0 >= 32 {
			val, next, ok := readCFFDictNumber(buf, i)
			if !ok || top >= len(stack) {
				return nil, errors.New("invalid CFF Private DICT operand")
			}
			stack[top] = val
			top++
			i = next
			continue
		}
		i++
		if b0 == 12 {
			if i >= len(buf) {
				return nil, errors.New("truncated escaped CFF Private DICT operator")
			}
			op2 := buf[i]
			i++
			switch op2 {
			case 9, 10, 11, 14, 17, 18, 19:
				if top < 1 {
					return nil, errors.New("CFF Private DICT stack underflow")
				}
				top--
			case 12, 13:
				top = 0
			default:
				return nil, errors.New("invalid escaped CFF Private DICT operator")
			}
			continue
		}
		switch b0 {
		case 6, 7, 8, 9:
			top = 0
		case 10, 11, 20, 21:
			if top < 1 {
				return nil, errors.New("CFF Private DICT stack underflow")
			}
			top--
		case 19: // Subrs
			if top < 1 {
				return nil, errors.New("CFF Subrs stack underflow")
			}
			subrsOff = int32(stack[top-1])
			top--
		default:
			return nil, errors.New("invalid CFF Private DICT operator")
		}
	}
	if subrsOff == 0 {
		return nil, nil
	}
	absOff := int64(privOff) + int64(subrsOff)
	if absOff < 0 || absOff > int64(len(raw)) {
		return nil, errors.New("CFF Local Subrs offset out of bounds")
	}
	subrs, _, err := scanCFFIndex(raw, int(absOff))
	return subrs, err
}

type cffProgramGuard struct {
	charstrings [][]byte
	globalSubrs [][]byte
	localSubrs  [][][]byte
	fdSelectFn  func(gid uint32) (int, bool)
}

func parseAndValidateCFF1(raw []byte) (*cffProgramGuard, error) {
	if len(raw) < 8 {
		return nil, errors.New("truncated CFF 1.0 stream")
	}
	if raw[0] != 1 || raw[1] != 0 || raw[2] != 4 {
		return nil, errors.New("unsupported CFF version/header")
	}
	names, pos, err := scanCFFIndex(raw, 4)
	if err != nil {
		return nil, err
	}
	if len(names) != 1 {
		return nil, fmt.Errorf("CFF Name INDEX must contain 1 font, got %d", len(names))
	}
	topDicts, pos, err := scanCFFIndex(raw, pos)
	if err != nil {
		return nil, err
	}
	if len(topDicts) != 1 {
		return nil, fmt.Errorf("CFF Top DICT INDEX count %d != 1", len(topDicts))
	}
	if _, pos, err = scanCFFIndex(raw, pos); err != nil {
		return nil, err
	}
	globalSubrs, _, err := scanCFFIndex(raw, pos)
	if err != nil {
		return nil, err
	}

	topMeta, err := parseCFFTopDictMeta(topDicts[0])
	if err != nil {
		return nil, err
	}
	if topMeta.charStringsOff < 0 || int(topMeta.charStringsOff) > len(raw) {
		return nil, errors.New("CFF CharStrings offset out of bounds")
	}
	charstrings, _, err := scanCFFIndex(raw, int(topMeta.charStringsOff))
	if err != nil {
		return nil, err
	}
	if len(charstrings) == 0 {
		return nil, errors.New("empty CFF CharStrings INDEX")
	}
	if topMeta.charsetOff < 0 || (topMeta.charsetOff > 2 && int(topMeta.charsetOff) >= len(raw)) {
		return nil, errors.New("CFF charset offset out of bounds")
	}

	guard := &cffProgramGuard{
		charstrings: charstrings,
		globalSubrs: globalSubrs,
	}

	if !topMeta.isCID {
		lsub, err := parseCFFPrivateSubrs(raw, topMeta.privOff, topMeta.privLen)
		if err != nil {
			return nil, err
		}
		guard.localSubrs = [][][]byte{lsub}
		return guard, nil
	}

	if topMeta.fdSelectOff < 0 || int(topMeta.fdSelectOff) >= len(raw) {
		return nil, errors.New("CFF FDSelect offset out of bounds")
	}
	fdSelFn, fdExtent, err := validateCFFFDSelect(raw[int(topMeta.fdSelectOff):], len(charstrings))
	if err != nil {
		return nil, err
	}
	if topMeta.fdArrayOff < 0 || int(topMeta.fdArrayOff) > len(raw) {
		return nil, errors.New("CFF FDArray offset out of bounds")
	}
	fdDicts, _, err := scanCFFIndex(raw, int(topMeta.fdArrayOff))
	if err != nil {
		return nil, err
	}
	if len(fdDicts) == 0 || len(fdDicts) < fdExtent {
		return nil, errors.New("CFF FDArray smaller than FDSelect extent")
	}
	multiSubrs := make([][][]byte, len(fdDicts))
	for i, fdBuf := range fdDicts {
		fdMeta, err := parseCFFTopDictMeta(fdBuf)
		if err != nil {
			return nil, err
		}
		lsub, err := parseCFFPrivateSubrs(raw, fdMeta.privOff, fdMeta.privLen)
		if err != nil {
			return nil, err
		}
		multiSubrs[i] = lsub
	}
	guard.localSubrs = multiSubrs
	guard.fdSelectFn = fdSelFn
	return guard, nil
}

func validateCFFFDSelect(src []byte, numGlyphs int) (func(uint32) (int, bool), int, error) {
	if len(src) < 1 {
		return nil, 0, errors.New("empty CFF FDSelect")
	}
	switch src[0] {
	case 0:
		if uint64(len(src)) < 1+uint64(numGlyphs) {
			return nil, 0, errors.New("truncated CFF FDSelect format 0")
		}
		fds := src[1 : 1+numGlyphs]
		maxFD := -1
		for _, b := range fds {
			if int(b) > maxFD {
				maxFD = int(b)
			}
		}
		return func(gid uint32) (int, bool) {
			if int(gid) >= len(fds) {
				return 0, false
			}
			return int(fds[gid]), true
		}, maxFD + 1, nil

	case 3:
		if len(src) < 5 {
			return nil, 0, errors.New("truncated CFF FDSelect format 3")
		}
		nRanges := int(binary.BigEndian.Uint16(src[1:3]))
		if uint64(len(src)) < 5+uint64(nRanges)*3 {
			return nil, 0, errors.New("truncated CFF FDSelect format 3 ranges")
		}
		type r3 struct {
			first uint16
			fd    uint8
		}
		ranges := make([]r3, nRanges)
		maxFD := -1
		for i := 0; i < nRanges; i++ {
			first := binary.BigEndian.Uint16(src[3+i*3 : 5+i*3])
			fd := src[5+i*3]
			ranges[i] = r3{first: first, fd: fd}
			if int(fd) > maxFD {
				maxFD = int(fd)
			}
		}
		sentinel := binary.BigEndian.Uint16(src[3+nRanges*3 : 5+nRanges*3])
		return func(gid uint32) (int, bool) {
			if gid > 0xFFFF {
				return 0, false
			}
			x := uint16(gid)
			lo, hi := 0, len(ranges)
			for lo < hi {
				mid := (lo + hi) / 2
				xlo := ranges[mid].first
				if x < xlo {
					hi = mid
					continue
				}
				xhi := sentinel
				if mid < len(ranges)-1 {
					xhi = ranges[mid+1].first
				}
				if xhi <= x {
					lo = mid + 1
					continue
				}
				return int(ranges[mid].fd), true
			}
			return 0, false
		}, maxFD + 1, nil

	case 4:
		if len(src) < 9 {
			return nil, 0, errors.New("truncated CFF FDSelect format 4")
		}
		nRanges64 := uint64(binary.BigEndian.Uint32(src[1:5]))
		if 9+nRanges64*6 > uint64(len(src)) {
			return nil, 0, errors.New("truncated CFF FDSelect format 4 ranges")
		}
		nRanges := int(nRanges64)
		type r4 struct {
			first uint32
			fd    uint16
		}
		ranges := make([]r4, nRanges)
		maxFD := -1
		for i := 0; i < nRanges; i++ {
			first := binary.BigEndian.Uint32(src[5+i*6 : 9+i*6])
			fd := binary.BigEndian.Uint16(src[9+i*6 : 11+i*6])
			ranges[i] = r4{first: first, fd: fd}
			if int(fd) > maxFD {
				maxFD = int(fd)
			}
		}
		sentinel := binary.BigEndian.Uint32(src[5+nRanges*6 : 9+nRanges*6])
		return func(gid uint32) (int, bool) {
			lo, hi := 0, len(ranges)
			for lo < hi {
				mid := (lo + hi) / 2
				xlo := ranges[mid].first
				if gid < xlo {
					hi = mid
					continue
				}
				xhi := sentinel
				if mid < len(ranges)-1 {
					xhi = ranges[mid+1].first
				}
				if xhi <= gid {
					lo = mid + 1
					continue
				}
				return int(byte(ranges[mid].fd)), true
			}
			return 0, false
		}, maxFD + 1, nil

	default:
		return nil, 0, fmt.Errorf("unsupported CFF FDSelect format %d", src[0])
	}
}

func cffSubrBias(n int) int32 {
	if n < 1240 {
		return 107
	}
	if n < 33900 {
		return 1131
	}
	return 32768
}

// validateGlyph bounds Type 2 charstring execution cost and stem-hint counts
// before delegating to go-text/typesetting's CFF interpreter, preventing
// exponential subroutine expansion and int32 hintmaskSize overflow.
func (g *cffProgramGuard) validateGlyph(gid uint32) bool {
	if g == nil || int(gid) >= len(g.charstrings) {
		return false
	}
	fdIdx := 0
	if g.fdSelectFn != nil {
		idx, ok := g.fdSelectFn(gid)
		if !ok || idx < 0 || idx >= len(g.localSubrs) {
			return false
		}
		fdIdx = idx
	} else if len(g.localSubrs) == 0 {
		return false
	}
	localSubrs := g.localSubrs[fdIdx]
	globalSubrs := g.globalSubrs

	const (
		maxOps       = 32768
		maxCallDepth = 10
		maxArgStack  = 513
		maxStems     = 4096
	)

	var (
		argStack     [maxArgStack]float64
		argTop       int
		callStack    [maxCallDepth][]byte
		callTop      int
		stems        int
		hintmaskSize int
		seenHintmask bool
		ops          int
	)

	ins := g.charstrings[gid]
	for len(ins) > 0 {
		ops++
		if ops > maxOps {
			return false
		}
		b := ins[0]
		switch {
		case b == 28:
			if len(ins) < 3 || argTop >= maxArgStack {
				return false
			}
			argStack[argTop] = float64(int16(binary.BigEndian.Uint16(ins[1:3])))
			argTop++
			ins = ins[3:]
			continue
		case b >= 32 && b < 247:
			if argTop >= maxArgStack {
				return false
			}
			argStack[argTop] = float64(b) - 139
			argTop++
			ins = ins[1:]
			continue
		case b >= 247 && b < 251:
			if len(ins) < 2 || argTop >= maxArgStack {
				return false
			}
			argStack[argTop] = float64(int32(b-247)*256 + int32(ins[1]) + 108)
			argTop++
			ins = ins[2:]
			continue
		case b >= 251 && b < 255:
			if len(ins) < 2 || argTop >= maxArgStack {
				return false
			}
			argStack[argTop] = float64(-int32(b-251)*256 - int32(ins[1]) - 108)
			argTop++
			ins = ins[2:]
			continue
		case b == 255:
			if len(ins) < 5 || argTop >= maxArgStack {
				return false
			}
			argStack[argTop] = float64(int32(binary.BigEndian.Uint32(ins[1:5]))) / (1 << 16)
			argTop++
			ins = ins[5:]
			continue
		}

		ins = ins[1:]
		if b == 12 {
			if len(ins) == 0 {
				return false
			}
			op2 := ins[0]
			ins = ins[1:]
			switch op2 {
			case 34, 35, 36, 37:
				argTop = 0
			default:
				return false
			}
			continue
		}

		switch b {
		case 14: // endchar
			return true
		case 11: // return
			if callTop <= 0 {
				return false
			}
			callTop--
			ins = callStack[callTop]
		case 10: // callsubr
			if argTop < 1 || callTop >= maxCallDepth {
				return false
			}
			argTop--
			idx := int32(argStack[argTop]) + cffSubrBias(len(localSubrs))
			if idx < 0 || int(idx) >= len(localSubrs) {
				return false
			}
			callStack[callTop] = ins
			callTop++
			ins = localSubrs[idx]
		case 29: // callgsubr
			if argTop < 1 || callTop >= maxCallDepth {
				return false
			}
			argTop--
			idx := int32(argStack[argTop]) + cffSubrBias(len(globalSubrs))
			if idx < 0 || int(idx) >= len(globalSubrs) {
				return false
			}
			callStack[callTop] = ins
			callTop++
			ins = globalSubrs[idx]
		case 1, 3, 18, 23: // hstem, vstem, hstemhm, vstemhm
			stems += argTop / 2
			if stems > maxStems {
				return false
			}
			argTop = 0
		case 19, 20: // hintmask, cntrmask
			if !seenHintmask {
				stems += argTop / 2
				if stems > maxStems {
					return false
				}
				hintmaskSize = (stems + 7) >> 3
				seenHintmask = true
			}
			if hintmaskSize > len(ins) {
				return false
			}
			if hintmaskSize < len(ins) {
				ins = ins[hintmaskSize:]
				argTop = 0
			} else {
				// Matches SkipBytes when hintmaskSize == len(ins); terminate if no bytes follow.
				return false
			}
		case 4, 5, 6, 7, 8, 21, 22, 24, 25, 26, 27, 30, 31:
			argTop = 0
		default:
			return false
		}
	}
	return true
}

func readCFFDictNumber(d []byte, pos int) (float64, int, bool) {
	b0 := d[pos]
	switch {
	case b0 >= 32 && b0 <= 246:
		return float64(int(b0) - 139), pos + 1, true
	case b0 >= 247 && b0 <= 250:
		if pos+2 > len(d) {
			return 0, 0, false
		}
		return float64((int(b0)-247)*256 + int(d[pos+1]) + 108), pos + 2, true
	case b0 >= 251 && b0 <= 254:
		if pos+2 > len(d) {
			return 0, 0, false
		}
		return float64(-(int(b0)-251)*256 - int(d[pos+1]) - 108), pos + 2, true
	case b0 == 28:
		if pos+3 > len(d) {
			return 0, 0, false
		}
		return float64(int16(binary.BigEndian.Uint16(d[pos+1 : pos+3]))), pos + 3, true
	case b0 == 29:
		if pos+5 > len(d) {
			return 0, 0, false
		}
		return float64(int32(binary.BigEndian.Uint32(d[pos+1 : pos+5]))), pos + 5, true
	case b0 == 30:
		// BCD real operand
		p := pos + 1
		var buf []byte
		nibStr := func(nib byte) string {
			switch nib {
			case 0, 1, 2, 3, 4, 5, 6, 7, 8, 9:
				return string('0' + nib)
			case 0xA:
				return "."
			case 0xB:
				return "E"
			case 0xC:
				return "E-"
			case 0xE:
				return "-"
			}
			return ""
		}
		terminated := false
		for p < len(d) {
			hi := d[p] >> 4
			lo := d[p] & 0x0F
			p++
			if hi == 0xD {
				return 0, 0, false
			}
			if hi == 0xF {
				terminated = true
				break
			}
			buf = append(buf, nibStr(hi)...)
			if lo == 0xD {
				return 0, 0, false
			}
			if lo == 0xF {
				terminated = true
				break
			}
			buf = append(buf, nibStr(lo)...)
			if len(buf) > 64 {
				return 0, 0, false
			}
		}
		if !terminated {
			return 0, 0, false
		}
		var v float64
		_, _ = parseFloatASCII(string(buf), &v)
		return v, p, true
	}
	return 0, 0, false
}

func parseFloatASCII(s string, dst *float64) (bool, error) {
	if s == "" {
		return false, nil
	}
	neg := false
	i := 0
	if s[i] == '-' {
		neg = true
		i++
	}
	var mant float64
	var frac float64 = 1
	inFrac := false
	for i < len(s) && s[i] != 'E' {
		if s[i] == '.' {
			inFrac = true
		} else if s[i] >= '0' && s[i] <= '9' {
			if inFrac {
				frac *= 0.1
				mant += float64(s[i]-'0') * frac
			} else {
				mant = mant*10 + float64(s[i]-'0')
			}
		}
		i++
	}
	if neg {
		mant = -mant
	}
	if i < len(s) && s[i] == 'E' {
		i++
		eneg := false
		if i < len(s) && s[i] == '-' {
			eneg = true
			i++
		}
		exp := 0
		for i < len(s) && s[i] >= '0' && s[i] <= '9' {
			exp = exp*10 + int(s[i]-'0')
			i++
		}
		if eneg {
			exp = -exp
		}
		mant *= math.Pow10(exp)
	}
	*dst = mant
	return true, nil
}
