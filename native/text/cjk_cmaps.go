// Copyright (c) 2026 Neomantra Corp
// SPDX-License-Identifier: MIT

package text

import (
	"bytes"
	"compress/gzip"
	_ "embed"
	"encoding/binary"
	"io"
	"sync"
	"unicode/utf16"
)

// Embedded CJK predefined CMap tables compiled by scripts/gen_cjk_cmaps.go from
// Adobe's BSD-3-Clause cmap-resources (https://github.com/adobe-type-tools/cmap-resources).
//
//go:embed cjk_cmaps.bin.gz
var cjkCMapsGZ []byte

var (
	cjkOnce  sync.Once
	cjkCMaps map[string]*CMap

	cidUniMu   sync.Mutex
	cidUniMaps map[string]map[uint32]string
)

func loadEmbeddedCJKCMaps() {
	cjkOnce.Do(func() {
		cjkCMaps = make(map[string]*CMap, 96)
		gr, err := gzip.NewReader(bytes.NewReader(cjkCMapsGZ))
		if err != nil {
			return
		}
		raw, err := io.ReadAll(gr)
		_ = gr.Close()
		if err != nil || len(raw) < 6 || string(raw[:4]) != "NTCJ" {
			return
		}
		count := int(binary.BigEndian.Uint16(raw[4:6]))
		pos := 6

		type pendingBase struct {
			cm   *CMap
			base string
		}
		var pend []pendingBase

		for i := 0; i < count && pos+3 <= len(raw); i++ {
			nameLen := int(raw[pos])
			baseLen := int(raw[pos+1])
			wmode := int(raw[pos+2])
			pos += 3
			if pos+nameLen+baseLen+2 > len(raw) {
				break
			}
			name := string(raw[pos : pos+nameLen])
			pos += nameLen
			base := string(raw[pos : pos+baseLen])
			pos += baseLen

			csCount := int(binary.BigEndian.Uint16(raw[pos : pos+2]))
			pos += 2
			if pos+csCount*9+4 > len(raw) {
				break
			}
			var cs []CodeSpaceRange
			if csCount > 0 {
				cs = make([]CodeSpaceRange, csCount)
				for k := 0; k < csCount; k++ {
					bl := int(raw[pos])
					lo := binary.BigEndian.Uint32(raw[pos+1 : pos+5])
					hi := binary.BigEndian.Uint32(raw[pos+5 : pos+9])
					pos += 9
					cs[k] = CodeSpaceRange{ByteLen: bl, Low: lo, High: hi}
				}
			}

			rngCount := int(binary.BigEndian.Uint32(raw[pos : pos+4]))
			pos += 4
			var rngs []cidRange
			if rngCount > 0 {
				rngs = make([]cidRange, 0, rngCount)
				var prevLo, prevCID int64
				ok := true
				for k := 0; k < rngCount; k++ {
					if pos >= len(raw) {
						ok = false
						break
					}
					bl := int(raw[pos])
					pos++
					dLo, n1 := binary.Varint(raw[pos:])
					if n1 <= 0 {
						ok = false
						break
					}
					pos += n1
					span, n2 := binary.Uvarint(raw[pos:])
					if n2 <= 0 {
						ok = false
						break
					}
					pos += n2
					dCID, n3 := binary.Varint(raw[pos:])
					if n3 <= 0 {
						ok = false
						break
					}
					pos += n3
					lo := uint32(prevLo + dLo)
					hi := lo + uint32(span)
					cid := uint32(prevCID + dCID)
					prevLo = int64(lo)
					prevCID = int64(cid)
					rngs = append(rngs, cidRange{
						byteLen: bl,
						lo:      lo,
						hi:      hi,
						baseCID: cid,
					})
				}
				if !ok {
					break
				}
			}

			cm := &CMap{
				Name:         name,
				WMode:        wmode,
				CodeSpaces:   cs,
				cidRanges:    rngs,
				sortedRanges: true,
			}
			cjkCMaps[name] = cm
			if base != "" {
				pend = append(pend, pendingBase{cm: cm, base: base})
			}
		}

		for _, p := range pend {
			if baseCM, ok := cjkCMaps[p.base]; ok {
				p.cm.base = baseCM
				if len(p.cm.CodeSpaces) == 0 {
					p.cm.CodeSpaces = baseCM.CodeSpaces
				}
			}
		}
	})
}

func lookupPredefinedCJKCMap(name string) (*CMap, bool) {
	loadEmbeddedCJKCMaps()
	cm, ok := cjkCMaps[name]
	return cm, ok
}

// LookupAdobeCIDUnicode maps an Adobe character collection CID ("Japan1", "GB1",
// "CNS1", or "Korea1") to its canonical Unicode string by inverting the
// corresponding embedded UTF-16 CMap. This enables accurate text extraction on
// CJK Type 0 fonts that omit an explicit /ToUnicode stream.
func LookupAdobeCIDUnicode(ordering string, cid uint32) (string, bool) {
	var utf16CMapName string
	switch ordering {
	case "Japan1":
		utf16CMapName = "UniJIS-UTF16-H"
	case "GB1":
		utf16CMapName = "UniGB-UTF16-H"
	case "CNS1":
		utf16CMapName = "UniCNS-UTF16-H"
	case "Korea1", "KR":
		utf16CMapName = "UniKS-UTF16-H"
	default:
		return "", false
	}

	cidUniMu.Lock()
	defer cidUniMu.Unlock()
	if cidUniMaps == nil {
		cidUniMaps = make(map[string]map[uint32]string, 4)
	}
	m, ok := cidUniMaps[utf16CMapName]
	if !ok {
		m = buildCIDToUnicodeFromUTF16CMap(utf16CMapName)
		cidUniMaps[utf16CMapName] = m
	}
	s, found := m[cid]
	return s, found
}

func buildCIDToUnicodeFromUTF16CMap(name string) map[uint32]string {
	cm, ok := lookupPredefinedCJKCMap(name)
	if !ok || cm == nil {
		return nil
	}
	out := make(map[uint32]string, 24000)
	addFrom := func(src *CMap) {
		for _, r := range src.cidRanges {
			for code := r.lo; code <= r.hi; code++ {
				targetCID := r.baseCID + (code - r.lo)
				var ch rune
				switch r.byteLen {
				case 2:
					if code >= 0xD800 && code <= 0xDFFF {
						continue
					}
					ch = rune(code)
				case 4:
					hi16 := rune(code >> 16)
					lo16 := rune(code & 0xFFFF)
					ch = utf16.DecodeRune(hi16, lo16)
				default:
					continue
				}
				if ch <= 0 || ch == 0xFFFD {
					continue
				}
				if existing, exists := out[targetCID]; exists {
					// Prefer canonical BMP codepoints over CJK Compatibility Ideographs (U+F900..FAFF)
					// or Halfwidth/Fullwidth forms when multiple codepoints map to one CID.
					var exRune rune
					for _, er := range existing {
						exRune = er
						break
					}
					if !isCompatibilityCodepoint(exRune) || isCompatibilityCodepoint(ch) {
						continue
					}
				}
				out[targetCID] = string(ch)
				if code == r.hi {
					break
				}
			}
		}
	}
	if cm.base != nil {
		addFrom(cm.base)
	}
	addFrom(cm)
	// Also populate halfwidth ASCII/Katakana CIDs from *-HW-H when present, plus
	// Adobe CJK CID 1..95 -> ASCII U+0020..U+007E fallback when unmapped.
	if name == "UniJIS-UTF16-H" {
		if hw, ok := lookupPredefinedCJKCMap("UniJIS-UCS2-HW-H"); ok && hw != nil {
			if hw.base != nil {
				addFrom(hw.base)
			}
			addFrom(hw)
		}
	}
	for cid := uint32(1); cid <= 95; cid++ {
		if _, exists := out[cid]; !exists {
			out[cid] = string(rune(0x1F + cid))
		}
	}
	return out
}

func isCompatibilityCodepoint(r rune) bool {
	return (r >= 0xF900 && r <= 0xFAFF) || (r >= 0xFE30 && r <= 0xFE4F) || (r >= 0x2F800 && r <= 0x2FA1F)
}
