// Copyright (c) 2026 Neomantra Corp
// SPDX-License-Identifier: MIT

package font

import (
	"encoding/binary"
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

// ensureSFNTCmap repairs PDF-subsetted /FontFile2 SFNT streams for
// go-text/typesetting:
//  1. Injects a minimal 36-byte empty Format-4 `cmap` table when `cmap` is
//     omitted (permitted by ISO 32000-2 §9.6.5 & §9.7.4.2).
//  2. Zero-pads truncated `hmtx` tables when a PDF font subsetter writes only
//     `numOfLongHorMetrics * 4` bytes and omits trailing `leftSideBearing`
//     entries for unused glyph slots `numOfLongHorMetrics .. numGlyphs-1` (so
//     `ParseHmtx` preserves exact horizontal advances and left side bearings).
func ensureSFNTCmap(raw []byte) []byte {
	if len(raw) < 12 {
		return raw
	}
	tag := string(raw[0:4])
	if tag != "\x00\x01\x00\x00" && tag != "true" && tag != "OTTO" && tag != "typ1" {
		return raw
	}
	numTables := int(binary.BigEndian.Uint16(raw[4:6]))
	if numTables <= 0 || numTables > 128 || len(raw) < 12+numTables*16 {
		return raw
	}

	type tbl struct {
		tag  string
		cs   uint32
		data []byte
	}
	tables := make([]tbl, 0, numTables+1)
	byTag := make(map[string]int, numTables)
	for i := 0; i < numTables; i++ {
		p := 12 + i*16
		t := string(raw[p : p+4])
		cs := binary.BigEndian.Uint32(raw[p+4 : p+8])
		off := int(binary.BigEndian.Uint32(raw[p+8 : p+12]))
		ln := int(binary.BigEndian.Uint32(raw[p+12 : p+16]))
		if off < 0 || ln < 0 || off > len(raw)-ln {
			return raw
		}
		byTag[t] = len(tables)
		tables = append(tables, tbl{tag: t, cs: cs, data: raw[off : off+ln]})
	}

	_, hasCmap := byTag["cmap"]
	needHmtxPad := false
	wantHmtxLen := 0
	if hmIdx, ok1 := byTag["hmtx"]; ok1 {
		if hhIdx, ok2 := byTag["hhea"]; ok2 {
			if mxIdx, ok3 := byTag["maxp"]; ok3 {
				hhea := tables[hhIdx].data
				maxp := tables[mxIdx].data
				hmtx := tables[hmIdx].data
				if len(hhea) >= 36 && len(maxp) >= 6 {
					nhm := int(binary.BigEndian.Uint16(hhea[34:36]))
					ng := int(binary.BigEndian.Uint16(maxp[4:6]))
					if nhm > 0 && ng > nhm && ng <= 65535 && len(hmtx) >= nhm*4 {
						wantHmtxLen = nhm*4 + (ng-nhm)*2
						if len(hmtx) < wantHmtxLen {
							needHmtxPad = true
						}
					}
				}
			}
		}
	}

	if hasCmap && !needHmtxPad {
		return raw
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
			return raw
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
	return out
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
			off := int(binary.BigEndian.Uint32(raw[p+8 : p+12]))
			ln := int(binary.BigEndian.Uint32(raw[p+12 : p+16]))
			if off >= 0 && ln >= 4 && off <= len(raw)-ln {
				cmapData = raw[off : off+ln]
			}
			break
		}
	}
	if len(cmapData) < 4 {
		return nil
	}

	nsub := int(binary.BigEndian.Uint16(cmapData[2:4]))
	if len(cmapData) < 4+nsub*8 {
		return nil
	}
	out := &sfntCharMap{sym30: make(map[uint16]uint32)}
	for i := 0; i < nsub; i++ {
		p := 4 + i*8
		pid := binary.BigEndian.Uint16(cmapData[p : p+2])
		eid := binary.BigEndian.Uint16(cmapData[p+2 : p+4])
		soff := int(binary.BigEndian.Uint32(cmapData[p+4 : p+8]))
		if soff < 0 || soff+6 > len(cmapData) {
			continue
		}
		if pid == 0 || (pid == 3 && (eid == 1 || eid == 10)) {
			out.hasUnicode = true
		}
		sub := cmapData[soff:]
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
	if pos+2 > len(data) {
		return nil, 0, false
	}
	count := int(binary.BigEndian.Uint16(data[pos : pos+2]))
	if count == 0 {
		return nil, pos + 2, true
	}
	if pos+3 > len(data) {
		return nil, 0, false
	}
	offSize := int(data[pos+2])
	if offSize < 1 || offSize > 4 {
		return nil, 0, false
	}
	offArrStart := pos + 3
	offArrEnd := offArrStart + (count+1)*offSize
	if offArrEnd > len(data) {
		return nil, 0, false
	}
	readOff := func(idx int) int {
		o := offArrStart + idx*offSize
		v := 0
		for b := 0; b < offSize; b++ {
			v = (v << 8) | int(data[o+b])
		}
		return v
	}
	o0 := readOff(0)
	o1 := readOff(1)
	oLast := readOff(count)
	dataBase := offArrEnd - 1
	if o0 < 1 || o1 < o0 || oLast < o1 || dataBase+oLast > len(data) {
		return nil, 0, false
	}
	return data[dataBase+o0 : dataBase+o1], dataBase + oLast, true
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
		for p < len(d) {
			hi := d[p] >> 4
			lo := d[p] & 0x0F
			p++
			if hi == 0xF {
				break
			}
			buf = append(buf, nibStr(hi)...)
			if lo == 0xF {
				break
			}
			buf = append(buf, nibStr(lo)...)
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
