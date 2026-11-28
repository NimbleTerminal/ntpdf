// Copyright (c) 2026 Neomantra Corp
// SPDX-License-Identifier: MIT

// Package text implements PDF character maps (CMaps), /ToUnicode tables, and
// display-list reading-order Unicode text extraction (ISO 32000-2 §9.7.5, §9.10).
package text

import (
	"unicode/utf16"

	"nimbleterminal.dev/ntpdf/native/cos"
)

// CodeSpaceRange defines one valid byte-sequence range in a CMap.
type CodeSpaceRange struct {
	ByteLen int
	Low     uint32
	High    uint32
}

type cidRange struct {
	byteLen int
	lo, hi  uint32
	baseCID uint32
}

type bfRange struct {
	byteLen int
	lo, hi  uint32
	baseStr []byte   // Incremented last UTF-16BE code unit when non-nil
	list    []string // Explicit array of mapped strings when non-nil
}

// CMap represents a parsed PDF CMap (either a character-code-to-CID CMap or a
// /ToUnicode CMap).
type CMap struct {
	Name       string
	WMode      int // 0 = horizontal, 1 = vertical
	IsIdentity bool
	CodeSpaces []CodeSpaceRange

	base         *CMap
	sortedRanges bool
	cidChars     map[uint64]uint32 // key = (uint64(byteLen)<<32) | uint64(code)
	cidRanges    []cidRange

	bfChars  map[uint64]string
	bfRanges []bfRange
}

func cmapKey(n int, code uint32) uint64 {
	return (uint64(n) << 32) | uint64(code)
}

// PredefinedCMap returns a built-in PDF CMap if name is a supported predefined
// CMap (e.g. Identity-H, Identity-V, Uni*-UTF16-H/V, Uni*-UCS2-H/V).
func PredefinedCMap(name string) (*CMap, bool) {
	switch name {
	case "Identity-H":
		return &CMap{
			Name:       name,
			WMode:      0,
			IsIdentity: true,
			CodeSpaces: []CodeSpaceRange{{ByteLen: 2, Low: 0x0000, High: 0xFFFF}},
		}, true
	case "Identity-V":
		return &CMap{
			Name:       name,
			WMode:      1,
			IsIdentity: true,
			CodeSpaces: []CodeSpaceRange{{ByteLen: 2, Low: 0x0000, High: 0xFFFF}},
		}, true
	}
	return lookupPredefinedCJKCMap(name)
}

// ParseCMap parses an embedded PostScript CMap or /ToUnicode stream.
func ParseCMap(src []byte) (*CMap, error) {
	cm := &CMap{
		cidChars: make(map[uint64]uint32),
		bfChars:  make(map[uint64]string),
	}
	lex := cos.NewLexer(src, max(64<<10, len(src)+16))
	var prev []cos.Token

	for {
		tok, err := lex.Next()
		if err != nil {
			// Tolerate trailing PostScript boilerplate syntax errors after endcmap
			break
		}
		if tok.Kind == cos.TokEOF {
			break
		}
		if tok.Kind != cos.TokKeyword {
			if len(prev) >= 8 {
				prev = prev[1:]
			}
			prev = append(prev, tok)
			continue
		}

		switch tok.Str {
		case "endcmap":
			return cm, nil

		case "def":
			if len(prev) >= 2 && prev[len(prev)-2].Kind == cos.TokName {
				key := prev[len(prev)-2].Str
				val := prev[len(prev)-1]
				if key == "CMapName" && val.Kind == cos.TokName {
					cm.Name = val.Str
				} else if key == "WMode" && val.Kind == cos.TokInt {
					cm.WMode = int(val.Int)
				}
			}

		case "usecmap":
			if len(prev) >= 1 && prev[len(prev)-1].Kind == cos.TokName {
				if base, ok := PredefinedCMap(prev[len(prev)-1].Str); ok {
					cm.base = base
					cm.WMode = base.WMode
					cm.IsIdentity = base.IsIdentity
					if len(cm.CodeSpaces) == 0 {
						cm.CodeSpaces = append(cm.CodeSpaces, base.CodeSpaces...)
					}
				}
			}

		case "begincodespacerange":
			parseCodeSpaceSection(lex, cm)

		case "begincidchar":
			parseCIDCharSection(lex, cm)

		case "begincidrange":
			parseCIDRangeSection(lex, cm)

		case "beginbfchar":
			parseBFCharSection(lex, cm)

		case "beginbfrange":
			parseBFRangeSection(lex, cm)
		}
		prev = prev[:0]
	}
	return cm, nil
}

func parseCodeSpaceSection(lex *cos.Lexer, cm *CMap) {
	for len(cm.CodeSpaces) < 1024 {
		t1, err := lex.Next()
		if err != nil || t1.Kind == cos.TokEOF || (t1.Kind == cos.TokKeyword && t1.Str == "endcodespacerange") {
			return
		}
		t2, err := lex.Next()
		if err != nil || t2.Kind == cos.TokEOF || (t2.Kind == cos.TokKeyword && t2.Str == "endcodespacerange") {
			return
		}
		b1, ok1 := tokenBytes(t1)
		b2, ok2 := tokenBytes(t2)
		if ok1 && ok2 && len(b1) >= 1 && len(b1) <= 4 && len(b1) == len(b2) {
			cm.CodeSpaces = append(cm.CodeSpaces, CodeSpaceRange{
				ByteLen: len(b1),
				Low:     bytesToUint32(b1),
				High:    bytesToUint32(b2),
			})
		}
	}
}

func parseCIDCharSection(lex *cos.Lexer, cm *CMap) {
	for len(cm.cidChars) < 131072 {
		t1, err := lex.Next()
		if err != nil || t1.Kind == cos.TokEOF || (t1.Kind == cos.TokKeyword && t1.Str == "endcidchar") {
			return
		}
		t2, err := lex.Next()
		if err != nil || t2.Kind == cos.TokEOF {
			return
		}
		b1, ok1 := tokenBytes(t1)
		if ok1 && len(b1) >= 1 && len(b1) <= 4 && t2.Kind == cos.TokInt && t2.Int >= 0 {
			cm.cidChars[cmapKey(len(b1), bytesToUint32(b1))] = uint32(t2.Int)
		}
	}
}

func parseCIDRangeSection(lex *cos.Lexer, cm *CMap) {
	for len(cm.cidRanges) < 65536 {
		t1, err := lex.Next()
		if err != nil || t1.Kind == cos.TokEOF || (t1.Kind == cos.TokKeyword && t1.Str == "endcidrange") {
			return
		}
		t2, err2 := lex.Next()
		t3, err3 := lex.Next()
		if err2 != nil || err3 != nil {
			return
		}
		b1, ok1 := tokenBytes(t1)
		b2, ok2 := tokenBytes(t2)
		if ok1 && ok2 && len(b1) >= 1 && len(b1) <= 4 && len(b1) == len(b2) && t3.Kind == cos.TokInt && t3.Int >= 0 {
			cm.cidRanges = append(cm.cidRanges, cidRange{
				byteLen: len(b1),
				lo:      bytesToUint32(b1),
				hi:      bytesToUint32(b2),
				baseCID: uint32(t3.Int),
			})
		}
	}
}

func parseBFCharSection(lex *cos.Lexer, cm *CMap) {
	for len(cm.bfChars) < 131072 {
		t1, err := lex.Next()
		if err != nil || t1.Kind == cos.TokEOF || (t1.Kind == cos.TokKeyword && t1.Str == "endbfchar") {
			return
		}
		t2, err := lex.Next()
		if err != nil || t2.Kind == cos.TokEOF {
			return
		}
		b1, ok1 := tokenBytes(t1)
		if !ok1 || len(b1) < 1 || len(b1) > 4 {
			continue
		}
		if dstBytes, ok2 := tokenBytes(t2); ok2 {
			cm.bfChars[cmapKey(len(b1), bytesToUint32(b1))] = decodeUTF16BEBytes(dstBytes)
		} else if t2.Kind == cos.TokName {
			cm.bfChars[cmapKey(len(b1), bytesToUint32(b1))] = t2.Str
		}
	}
}

func parseBFRangeSection(lex *cos.Lexer, cm *CMap) {
	for len(cm.bfRanges) < 65536 {
		t1, err := lex.Next()
		if err != nil || t1.Kind == cos.TokEOF || (t1.Kind == cos.TokKeyword && t1.Str == "endbfrange") {
			return
		}
		t2, err2 := lex.Next()
		t3, err3 := lex.Next()
		if err2 != nil || err3 != nil {
			return
		}
		b1, ok1 := tokenBytes(t1)
		b2, ok2 := tokenBytes(t2)
		if !ok1 || !ok2 || len(b1) < 1 || len(b1) > 4 || len(b1) != len(b2) {
			continue
		}
		lo := bytesToUint32(b1)
		hi := bytesToUint32(b2)
		if t3.Kind == cos.TokArrayStart {
			var list []string
			for len(list) <= int(hi-lo)+1 && len(list) < 4096 {
				at, aerr := lex.Next()
				if aerr != nil || at.Kind == cos.TokEOF || at.Kind == cos.TokArrayEnd {
					break
				}
				if db, ok := tokenBytes(at); ok {
					list = append(list, decodeUTF16BEBytes(db))
				} else if at.Kind == cos.TokName {
					list = append(list, at.Str)
				}
			}
			cm.bfRanges = append(cm.bfRanges, bfRange{
				byteLen: len(b1),
				lo:      lo,
				hi:      hi,
				list:    list,
			})
		} else if db, ok := tokenBytes(t3); ok {
			cp := make([]byte, len(db))
			copy(cp, db)
			cm.bfRanges = append(cm.bfRanges, bfRange{
				byteLen: len(b1),
				lo:      lo,
				hi:      hi,
				baseStr: cp,
			})
		}
	}
}

// CodeUnit represents one decoded character code from a raw PDF byte string.
type CodeUnit struct {
	Code    uint32
	ByteLen int
}

// NextCodeUnit decodes the leading character code from raw according to cm's
// codespaceranges (defaulting to defaultWidth: 1 for simple fonts, 2 for CID)
// and returns the decoded CodeUnit along with the number of bytes consumed.
func (cm *CMap) NextCodeUnit(raw []byte, defaultWidth int) (CodeUnit, int) {
	if len(raw) == 0 {
		return CodeUnit{}, 0
	}
	if defaultWidth <= 0 {
		defaultWidth = 1
	}
	if cm != nil && len(cm.CodeSpaces) > 0 {
		for width := 1; width <= 4 && width <= len(raw); width++ {
			val := bytesToUint32(raw[:width])
			if cm.inCodeSpace(width, val) {
				return CodeUnit{Code: val, ByteLen: width}, width
			}
		}
	}
	w := min(defaultWidth, len(raw))
	return CodeUnit{Code: bytesToUint32(raw[:w]), ByteLen: w}, w
}

// DecodeCodeUnits splits raw string bytes into character codes according to
// cm's codespaceranges (defaulting to defaultWidth: 1 for simple fonts, 2 for CID).
func (cm *CMap) DecodeCodeUnits(raw []byte, defaultWidth int) []CodeUnit {
	if defaultWidth <= 0 {
		defaultWidth = 1
	}
	var out []CodeUnit
	for i := 0; i < len(raw); {
		cu, n := cm.NextCodeUnit(raw[i:], defaultWidth)
		if n <= 0 {
			break
		}
		out = append(out, cu)
		i += n
	}
	return out
}

func (cm *CMap) inCodeSpace(byteLen int, code uint32) bool {
	for _, r := range cm.CodeSpaces {
		if r.ByteLen == byteLen && code >= r.Low && code <= r.High {
			return true
		}
	}
	return false
}

// LookupCID maps a character code to a CID.
func (cm *CMap) LookupCID(cu CodeUnit) (uint32, bool) {
	if cm == nil {
		return cu.Code, true
	}
	if cm.IsIdentity {
		return cu.Code, true
	}
	if cm.cidChars != nil {
		if cid, ok := cm.cidChars[cmapKey(cu.ByteLen, cu.Code)]; ok {
			return cid, true
		}
	}
	if cm.sortedRanges {
		lo, hi := 0, len(cm.cidRanges)-1
		for lo <= hi {
			mid := int(uint(lo+hi) >> 1)
			r := cm.cidRanges[mid]
			if cu.ByteLen < r.byteLen || (cu.ByteLen == r.byteLen && cu.Code < r.lo) {
				hi = mid - 1
			} else if cu.ByteLen > r.byteLen || cu.Code > r.hi {
				lo = mid + 1
			} else {
				return r.baseCID + (cu.Code - r.lo), true
			}
		}
	} else {
		for _, r := range cm.cidRanges {
			if r.byteLen == cu.ByteLen && cu.Code >= r.lo && cu.Code <= r.hi {
				return r.baseCID + (cu.Code - r.lo), true
			}
		}
	}
	if cm.base != nil {
		return cm.base.LookupCID(cu)
	}
	return 0, false
}

// LookupUnicode maps a character code (or CID) to a Unicode string using a
// /ToUnicode CMap.
func (cm *CMap) LookupUnicode(cu CodeUnit) (string, bool) {
	if cm == nil {
		return "", false
	}
	if s, ok := cm.bfChars[cmapKey(cu.ByteLen, cu.Code)]; ok {
		return s, true
	}
	// Also try 2-byte / 1-byte fallback if ToUnicode omitted codespace width match
	for altLen := 1; altLen <= 2; altLen++ {
		if altLen != cu.ByteLen {
			if s, ok := cm.bfChars[cmapKey(altLen, cu.Code)]; ok {
				return s, true
			}
		}
	}
	for _, r := range cm.bfRanges {
		if cu.Code >= r.lo && cu.Code <= r.hi && (r.byteLen == cu.ByteLen || len(cm.CodeSpaces) == 0) {
			offset := int(cu.Code - r.lo)
			if r.list != nil {
				if offset < len(r.list) {
					return r.list[offset], true
				}
				continue
			}
			if len(r.baseStr) > 0 {
				buf := make([]byte, len(r.baseStr))
				copy(buf, r.baseStr)
				addOffsetToBytes(buf, uint32(offset))
				return decodeUTF16BEBytes(buf), true
			}
		}
	}
	return "", false
}

func addOffsetToBytes(b []byte, delta uint32) {
	carry := delta
	for i := len(b) - 1; i >= 0 && carry > 0; i-- {
		sum := uint32(b[i]) + (carry & 0xFF)
		b[i] = byte(sum)
		carry = (carry >> 8) + (sum >> 8)
	}
}

func decodeUTF16BEBytes(b []byte) string {
	if len(b) == 0 {
		return ""
	}
	if len(b) == 1 {
		return string(rune(b[0]))
	}
	if len(b)%2 == 1 {
		b = append([]byte{0}, b...)
	}
	u16 := make([]uint16, len(b)/2)
	for i := 0; i < len(u16); i++ {
		u16[i] = (uint16(b[2*i]) << 8) | uint16(b[2*i+1])
	}
	return string(utf16.Decode(u16))
}

func tokenBytes(t cos.Token) ([]byte, bool) {
	if t.Kind == cos.TokHexString || t.Kind == cos.TokLiteralString {
		return t.Bytes, true
	}
	return nil, false
}

func bytesToUint32(b []byte) uint32 {
	var v uint32
	for _, c := range b {
		v = (v << 8) | uint32(c)
	}
	return v
}
