// Copyright (c) 2026 Neomantra Corp
// SPDX-License-Identifier: MIT

package filter

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"math/bits"

	"nimbleterminal.dev/ntpdf/native"
)

// JPXImage holds a decoded JPEG 2000 Part 1 (JP2 / J2K) image.
type JPXImage struct {
	Width      int
	Height     int
	Channels   int    // Colour channels: 1 (Gray), 3 (RGB / sYCC), or 4 (CMYK)
	ColorSpace string // "DeviceGray", "DeviceRGB", "DeviceCMYK"
	Pix        []byte // Packed 8-bit samples: Width * Height * Channels
	Alpha      []byte // Optional 8-bit opacity channel: Width * Height
}

type jp2BoxInfo struct {
	codestream []byte
	enumCS     uint32 // 16 = sRGB, 17 = Grayscale, 18 = sYCC, 12 = CMYK
	hasEnumCS  bool
	palette    [][]uint8 // [entry][col]
	cmapComp   []int
	cmapMtyp   []byte
	cmapPcol   []byte
	alphaIdx   int // component index marked as opacity (cdef typ=1), or -1
}

// DecodeJPX decodes a JP2 container or raw J2K codestream into 8-bit samples
// per ISO/IEC 15444-1 and ISO 32000-2 §7.4.9. Unsupported Part-2 or non-baseline
// codestream modes return DeclinedError(FeatureJPX).
func DecodeJPX(ctx context.Context, src []byte, maxPixels int64, tracker *Tracker) (*JPXImage, error) {
	if len(src) < 8 {
		return nil, native.Decline("truncated JPX stream", native.FeatureJPX)
	}
	if maxPixels <= 0 {
		maxPixels = native.DefaultMaxImagePixels
	}

	boxInfo := jp2BoxInfo{alphaIdx: -1}
	if src[0] == 0xFF && src[1] == 0x4F {
		boxInfo.codestream = src
	} else {
		if err := parseJP2Boxes(src, &boxInfo, 0); err != nil {
			return nil, err
		}
		if len(boxInfo.codestream) == 0 {
			return nil, native.Decline("JP2 stream missing jp2c codestream box", native.FeatureJPX)
		}
	}

	img, err := decodeJ2KCodestream(ctx, boxInfo, maxPixels, tracker)
	if err != nil {
		return nil, err
	}
	return img, nil
}

func parseJP2Boxes(data []byte, info *jp2BoxInfo, depth int) error {
	if depth > 8 {
		return nil
	}
	pos := 0
	for pos+8 <= len(data) {
		lbox := uint64(binary.BigEndian.Uint32(data[pos : pos+4]))
		tbox := string(data[pos+4 : pos+8])
		hdrLen := 8
		if lbox == 1 {
			if pos+16 > len(data) {
				break
			}
			lbox = binary.BigEndian.Uint64(data[pos+8 : pos+16])
			hdrLen = 16
		} else if lbox == 0 {
			lbox = uint64(len(data) - pos)
		}
		if lbox < uint64(hdrLen) || uint64(pos)+lbox > uint64(len(data)) {
			break
		}
		payload := data[pos+hdrLen : pos+int(lbox)]
		pos += int(lbox)

		switch tbox {
		case "jp2h":
			if err := parseJP2Boxes(payload, info, depth+1); err != nil {
				return err
			}
		case "colr":
			if len(payload) >= 7 && payload[0] == 1 {
				info.enumCS = binary.BigEndian.Uint32(payload[3:7])
				info.hasEnumCS = true
			}
		case "pclr":
			if len(payload) >= 3 {
				ne := int(binary.BigEndian.Uint16(payload[0:2]))
				npc := int(payload[2])
				if ne > 0 && ne <= 1024 && npc > 0 && npc <= 4 && len(payload) >= 3+npc {
					bpc := make([]int, npc)
					pOff := 3 + npc
					for c := 0; c < npc; c++ {
						bpc[c] = int(payload[3+c]&0x7F) + 1
					}
					pal := make([][]uint8, ne)
					for e := 0; e < ne; e++ {
						row := make([]uint8, npc)
						for c := 0; c < npc; c++ {
							nBytes := (bpc[c] + 7) >> 3
							if pOff+nBytes > len(payload) {
								break
							}
							var v uint32
							for b := 0; b < nBytes; b++ {
								v = (v << 8) | uint32(payload[pOff+b])
							}
							pOff += nBytes
							if bpc[c] > 8 {
								v >>= (bpc[c] - 8)
							} else if bpc[c] < 8 {
								v = (v * 255) / ((1 << bpc[c]) - 1)
							}
							row[c] = uint8(min(255, v))
						}
						pal[e] = row
					}
					info.palette = pal
				}
			}
		case "cmap":
			for off := 0; off+4 <= len(payload); off += 4 {
				info.cmapComp = append(info.cmapComp, int(binary.BigEndian.Uint16(payload[off:off+2])))
				info.cmapMtyp = append(info.cmapMtyp, payload[off+2])
				info.cmapPcol = append(info.cmapPcol, payload[off+3])
			}
		case "cdef":
			if len(payload) >= 2 {
				n := int(binary.BigEndian.Uint16(payload[0:2]))
				off := 2
				for i := 0; i < n && off+6 <= len(payload); i++ {
					cn := int(binary.BigEndian.Uint16(payload[off : off+2]))
					typ := binary.BigEndian.Uint16(payload[off+2 : off+4])
					if typ == 1 || typ == 2 { // Opacity or premultiplied opacity
						info.alphaIdx = cn
					}
					off += 6
				}
			}
		case "jp2c":
			if len(info.codestream) == 0 {
				info.codestream = payload
			}
		}
	}
	return nil
}

type j2kCompParam struct {
	bitDepth int
	signed   bool
	xrsiz    int
	yrsiz    int
}

type j2kCodingStyle struct {
	scod         byte
	progOrder    byte
	numLayers    int
	mct          int
	numDecomp    int
	cbWExp       int
	cbHExp       int
	cbStyle      byte
	reversible   bool // true = 5/3 reversible, false = 9/7 irreversible
	precinctExps [][2]int
}

type j2kQuantStyle struct {
	qStyle    byte
	guardBits int
	exps      []int
	mantissas []int
}

func decodeJ2KCodestream(ctx context.Context, box jp2BoxInfo, maxPixels int64, tracker *Tracker) (*JPXImage, error) {
	cs := box.codestream
	if len(cs) < 4 || cs[0] != 0xFF || cs[1] != 0x4F {
		return nil, native.Decline("missing J2K SOC marker", native.FeatureJPX)
	}
	pos := 2

	var (
		hasSIZ, hasCOD, hasQCD       bool
		xsiz, ysiz, xosiz, yosiz     int
		xtsiz, ytsiz, xtosiz, ytosiz int
		comps                        []j2kCompParam
		cod                          j2kCodingStyle
		qcd                          j2kQuantStyle
		qcc                          = make(map[int]j2kQuantStyle)
		tileData                     = make(map[int][]byte)
	)

	for pos+2 <= len(cs) {
		if cs[pos] != 0xFF {
			return nil, native.Decline("misaligned J2K marker", native.FeatureJPX)
		}
		marker := binary.BigEndian.Uint16(cs[pos : pos+2])
		pos += 2

		if marker == 0xFFD9 { // EOC
			break
		}
		if marker >= 0xFF30 && marker <= 0xFF3F {
			continue
		}
		if pos+2 > len(cs) {
			return nil, native.Decline("truncated J2K marker segment", native.FeatureJPX)
		}
		segLen := int(binary.BigEndian.Uint16(cs[pos : pos+2]))
		if segLen < 2 || pos+segLen > len(cs) {
			return nil, native.Decline("invalid J2K marker length", native.FeatureJPX)
		}
		seg := cs[pos+2 : pos+segLen]
		pos += segLen

		switch marker {
		case 0xFF51: // SIZ
			if len(seg) < 36 {
				return nil, native.Decline("short SIZ marker", native.FeatureJPX)
			}
			rsiz := binary.BigEndian.Uint16(seg[0:2])
			if rsiz&0x8000 != 0 {
				return nil, native.Decline("JPEG 2000 Part-2 capabilities unsupported", native.FeatureJPX)
			}
			xsiz = int(binary.BigEndian.Uint32(seg[2:6]))
			ysiz = int(binary.BigEndian.Uint32(seg[6:10]))
			xosiz = int(binary.BigEndian.Uint32(seg[10:14]))
			yosiz = int(binary.BigEndian.Uint32(seg[14:18]))
			xtsiz = int(binary.BigEndian.Uint32(seg[18:22]))
			ytsiz = int(binary.BigEndian.Uint32(seg[22:26]))
			xtosiz = int(binary.BigEndian.Uint32(seg[26:30]))
			ytosiz = int(binary.BigEndian.Uint32(seg[30:34]))
			csiz := int(binary.BigEndian.Uint16(seg[34:36]))
			if csiz < 1 || csiz > 5 || len(seg) < 36+3*csiz {
				return nil, native.Decline("unsupported J2K component count", native.FeatureJPX)
			}
			comps = make([]j2kCompParam, csiz)
			for c := 0; c < csiz; c++ {
				ssiz := seg[36+3*c]
				xr := int(seg[36+3*c+1])
				yr := int(seg[36+3*c+2])
				if xr <= 0 || yr <= 0 || (ssiz&0x7F)+1 > 16 {
					return nil, native.Decline("unsupported J2K component bit depth/subsampling", native.FeatureJPX)
				}
				comps[c] = j2kCompParam{
					bitDepth: int(ssiz&0x7F) + 1,
					signed:   (ssiz & 0x80) != 0,
					xrsiz:    xr,
					yrsiz:    yr,
				}
			}
			hasSIZ = true

		case 0xFF52: // COD
			if len(seg) < 10 {
				return nil, native.Decline("short COD marker", native.FeatureJPX)
			}
			cod.scod = seg[0]
			if cod.scod&(0x02|0x04) != 0 {
				return nil, native.Decline("J2K SOP/EPH markers unsupported", native.FeatureJPX)
			}
			cod.progOrder = seg[1]
			if cod.progOrder > 1 {
				return nil, native.Decline("J2K RPCL/PCRL/CPRL progression unsupported", native.FeatureJPX)
			}
			cod.numLayers = int(binary.BigEndian.Uint16(seg[2:4]))
			cod.mct = int(seg[4])
			cod.numDecomp = int(seg[5])
			if cod.numLayers < 1 || cod.numLayers > 32 || cod.numDecomp < 0 || cod.numDecomp > 10 {
				return nil, native.Decline("unsupported J2K layers/decomposition levels", native.FeatureJPX)
			}
			cod.cbWExp = int(seg[6]&0x0F) + 2
			cod.cbHExp = int(seg[7]&0x0F) + 2
			cod.cbStyle = seg[8]
			if cod.cbStyle != 0 && cod.cbStyle != 0x08 && cod.cbStyle != 0x20 {
				return nil, native.Decline("unsupported J2K code-block style flags", native.FeatureJPX)
			}
			cod.reversible = seg[9] == 1
			cod.precinctExps = make([][2]int, cod.numDecomp+1)
			for r := 0; r <= cod.numDecomp; r++ {
				if (cod.scod&0x01) != 0 && 10+r < len(seg) {
					px := int(seg[10+r] & 0x0F)
					py := int((seg[10+r] >> 4) & 0x0F)
					cod.precinctExps[r] = [2]int{px, py}
				} else {
					cod.precinctExps[r] = [2]int{15, 15}
				}
			}
			hasCOD = true

		case 0xFF5C: // QCD
			parsedQCD, err := parseJ2KQuantBody(seg)
			if err != nil {
				return nil, err
			}
			qcd = parsedQCD
			hasQCD = true

		case 0xFF5D: // QCC (Quantization Component)
			compIdxWidth := 1
			if len(comps) > 256 {
				compIdxWidth = 2
			}
			if len(seg) < compIdxWidth+1 {
				return nil, native.Decline("short QCC marker", native.FeatureJPX)
			}
			cIdx := int(seg[0])
			if compIdxWidth == 2 {
				cIdx = int(binary.BigEndian.Uint16(seg[0:2]))
			}
			parsedQCC, err := parseJ2KQuantBody(seg[compIdxWidth:])
			if err != nil {
				return nil, err
			}
			qcc[cIdx] = parsedQCC

		case 0xFF53, 0xFF5E: // COC / RGN
			return nil, native.Decline("J2K per-component COC/RGN unsupported", native.FeatureJPX)

		case 0xFF90: // SOT (Start of Tile-part)
			if len(seg) < 8 {
				return nil, native.Decline("short SOT marker", native.FeatureJPX)
			}
			isot := int(binary.BigEndian.Uint16(seg[0:2]))
			psot := uint64(binary.BigEndian.Uint32(seg[2:6]))
			// Seek to SOD (0xFF93) inside this tile-part header
			tpStart := pos - segLen - 2
			foundSOD := false
			for pos+2 <= len(cs) {
				if cs[pos] != 0xFF {
					return nil, native.Decline("misaligned J2K tile-part marker", native.FeatureJPX)
				}
				m := binary.BigEndian.Uint16(cs[pos : pos+2])
				pos += 2
				if m == 0xFF93 { // SOD
					foundSOD = true
					break
				}
				if m == 0xFFD9 { // EOC
					return nil, native.Decline("unexpected EOC in J2K tile-part header", native.FeatureJPX)
				}
				if m >= 0xFF30 && m <= 0xFF3F {
					continue
				}
				if pos+2 > len(cs) {
					return nil, native.Decline("truncated J2K tile-part header", native.FeatureJPX)
				}
				ml := int(binary.BigEndian.Uint16(cs[pos : pos+2]))
				if ml < 2 || ml > len(cs)-pos {
					return nil, native.Decline("invalid J2K tile-part marker length", native.FeatureJPX)
				}
				if m == 0xFF52 || m == 0xFF53 || m == 0xFF5E {
					return nil, native.Decline("J2K tile-part COD/COC/RGN override unsupported", native.FeatureJPX)
				}
				pos += ml
			}
			if !foundSOD {
				return nil, native.Decline("missing J2K SOD marker", native.FeatureJPX)
			}
			var dataEnd int
			if psot == 0 {
				// Runs until EOC (0xFFD9) or end of codestream
				dataEnd = len(cs)
				if dataEnd-pos >= 2 && cs[dataEnd-2] == 0xFF && cs[dataEnd-1] == 0xD9 {
					dataEnd -= 2
				}
			} else {
				if psot > uint64(len(cs)-tpStart) {
					return nil, native.Decline("J2K PSOT exceeds codestream", native.FeatureJPX)
				}
				dataEnd = tpStart + int(psot)
			}
			if dataEnd < pos || dataEnd > len(cs) {
				return nil, native.Decline("J2K PSOT precedes tile body", native.FeatureJPX)
			}
			tileData[isot] = append(tileData[isot], cs[pos:dataEnd]...)
			pos = dataEnd
		}
	}

	if !hasSIZ || !hasCOD || !hasQCD {
		return nil, native.Decline("J2K missing SIZ/COD/QCD header", native.FeatureJPX)
	}
	if xsiz <= 0 || ysiz <= 0 || xsiz > 1<<24 || ysiz > 1<<24 || xosiz < 0 || yosiz < 0 || xosiz >= xsiz || yosiz >= ysiz {
		return nil, native.Decline("invalid J2K SIZ canvas dimensions", native.FeatureJPX)
	}
	if xtosiz < 0 || ytosiz < 0 || xtosiz > xosiz || ytosiz > yosiz || xtsiz <= 0 || ytsiz <= 0 {
		return nil, native.Decline("invalid J2K tile origin/dimensions", native.FeatureJPX)
	}
	imgW := xsiz - xosiz
	imgH := ysiz - yosiz
	if maxPixels > 0 && int64(imgW) > maxPixels/int64(imgH) {
		return nil, fmt.Errorf("native/filter: JPX %dx%d exceeds MaxImagePixels=%d", imgW, imgH, maxPixels)
	}

	numTilesX := (xsiz - xtosiz + xtsiz - 1) / xtsiz
	numTilesY := (ysiz - ytosiz + ytsiz - 1) / ytsiz
	if numTilesX <= 0 || numTilesY <= 0 || int64(numTilesX)*int64(numTilesY) > 4096 {
		return nil, native.Decline("invalid J2K tile grid", native.FeatureJPX)
	}

	nComps := len(comps)
	fullPlanes := make([][]int32, nComps)
	for c := 0; c < nComps; c++ {
		cw := ceilDiv(xsiz, comps[c].xrsiz) - ceilDiv(xosiz, comps[c].xrsiz)
		ch := ceilDiv(ysiz, comps[c].yrsiz) - ceilDiv(yosiz, comps[c].yrsiz)
		if cw <= 0 || ch <= 0 {
			return nil, native.Decline("empty J2K subsampled component plane", native.FeatureJPX)
		}
		if err := tracker.charge(int64(cw) * int64(ch) * 4); err != nil {
			return nil, err
		}
		fullPlanes[c] = make([]int32, cw*ch)
	}

	for ty := 0; ty < numTilesY; ty++ {
		for tx := 0; tx < numTilesX; tx++ {
			if ctx != nil {
				if err := ctx.Err(); err != nil {
					return nil, err
				}
			}
			tIdx := ty*numTilesX + tx
			rawTile := tileData[tIdx]
			tx0 := max(xtosiz+tx*xtsiz, xosiz)
			ty0 := max(ytosiz+ty*ytsiz, yosiz)
			tx1 := min(xtosiz+(tx+1)*xtsiz, xsiz)
			ty1 := min(ytosiz+(ty+1)*ytsiz, ysiz)
			if tx1 <= tx0 || ty1 <= ty0 {
				continue
			}

			tilePlanes, err := decodeJ2KTile(rawTile, tx0, ty0, tx1, ty1, comps, cod, qcd, qcc)
			if err != nil {
				return nil, err
			}

			for c := 0; c < nComps; c++ {
				cx0 := ceilDiv(tx0, comps[c].xrsiz) - ceilDiv(xosiz, comps[c].xrsiz)
				cy0 := ceilDiv(ty0, comps[c].yrsiz) - ceilDiv(yosiz, comps[c].yrsiz)
				tcw := ceilDiv(tx1, comps[c].xrsiz) - ceilDiv(tx0, comps[c].xrsiz)
				tch := ceilDiv(ty1, comps[c].yrsiz) - ceilDiv(ty0, comps[c].yrsiz)
				if tcw <= 0 || tch <= 0 {
					continue
				}
				fullW := ceilDiv(xsiz, comps[c].xrsiz) - ceilDiv(xosiz, comps[c].xrsiz)
				for y := 0; y < tch; y++ {
					copy(fullPlanes[c][(cy0+y)*fullW+cx0:(cy0+y)*fullW+cx0+tcw], tilePlanes[c][y*tcw:(y+1)*tcw])
				}
			}
		}
	}

	return assembleJPXImage(imgW, imgH, xsiz, ysiz, xosiz, yosiz, comps, fullPlanes, box)
}

type j2kCodeBlock struct {
	x0, y0, w, h  int
	included      bool
	zeroBitPlanes int
	lblock        int
	totalPasses   int
	data          []byte
}

type j2kSubband struct {
	bandType int // 0=LL, 1=HL, 2=LH, 3=HH
	x0, y0   int
	w, h     int
	numCBX   int
	numCBY   int
	inclTT   *j2kTagTree
	zbpTT    *j2kTagTree
	cbs      []j2kCodeBlock
	qExp     int
	qMant    int
}

type j2kResLevel struct {
	r      int
	x0, y0 int
	w, h   int
	bands  []*j2kSubband
}

func parseJ2KQuantBody(seg []byte) (j2kQuantStyle, error) {
	var q j2kQuantStyle
	if len(seg) < 1 {
		return q, native.Decline("short QCD/QCC marker", native.FeatureJPX)
	}
	q.qStyle = seg[0] & 0x1F
	q.guardBits = int(seg[0] >> 5)
	switch q.qStyle {
	case 0: // No quantization (reversible)
		for i := 1; i < len(seg); i++ {
			q.exps = append(q.exps, int(seg[i]>>3))
			q.mantissas = append(q.mantissas, 0)
		}
	case 1: // Scalar derived
		if len(seg) >= 3 {
			v := binary.BigEndian.Uint16(seg[1:3])
			q.exps = append(q.exps, int(v>>11))
			q.mantissas = append(q.mantissas, int(v&0x7FF))
		}
	case 2: // Scalar expounded
		for i := 1; i+2 <= len(seg); i += 2 {
			v := binary.BigEndian.Uint16(seg[i : i+2])
			q.exps = append(q.exps, int(v>>11))
			q.mantissas = append(q.mantissas, int(v&0x7FF))
		}
	default:
		return q, native.Decline("unsupported J2K quantization style", native.FeatureJPX)
	}
	return q, nil
}

func decodeJ2KTile(
	raw []byte,
	tx0, ty0, tx1, ty1 int,
	comps []j2kCompParam,
	cod j2kCodingStyle,
	qcd j2kQuantStyle,
	qcc map[int]j2kQuantStyle,
) ([][]int32, error) {
	nComps := len(comps)
	nl := cod.numDecomp
	cbW := 1 << cod.cbWExp
	cbH := 1 << cod.cbHExp

	compQuant := func(c int) j2kQuantStyle {
		if cq, ok := qcc[c]; ok {
			return cq
		}
		return qcd
	}

	compLevels := make([][]*j2kResLevel, nComps)
	for c := 0; c < nComps; c++ {
		cq := compQuant(c)
		tcx0 := ceilDiv(tx0, comps[c].xrsiz)
		tcy0 := ceilDiv(ty0, comps[c].yrsiz)
		tcx1 := ceilDiv(tx1, comps[c].xrsiz)
		tcy1 := ceilDiv(ty1, comps[c].yrsiz)

		levels := make([]*j2kResLevel, nl+1)
		bandSeq := 0
		for r := 0; r <= nl; r++ {
			scale := 1 << (nl - r)
			rx0, ry0 := ceilDiv(tcx0, scale), ceilDiv(tcy0, scale)
			rx1, ry1 := ceilDiv(tcx1, scale), ceilDiv(tcy1, scale)
			rl := &j2kResLevel{r: r, x0: rx0, y0: ry0, w: max(0, rx1-rx0), h: max(0, ry1-ry0)}

			if r == 0 {
				sb := buildSubband(0, rx0, ry0, rx1, ry1, cbW, cbH, bandSeq, r, nl, comps[c].bitDepth, cq)
				bandSeq++
				rl.bands = []*j2kSubband{sb}
			} else {
				pScale := 1 << (nl - r)
				// HL: [ceil(tcx0/(2*pScale))..], LH, HH per Annex B.5
				hx0, hy0 := ceilDiv(tcx0-pScale, 2*pScale), ceilDiv(tcy0, 2*pScale)
				hx1, hy1 := ceilDiv(tcx1-pScale, 2*pScale), ceilDiv(tcy1, 2*pScale)
				lx0, ly0 := ceilDiv(tcx0, 2*pScale), ceilDiv(tcy0-pScale, 2*pScale)
				lx1, ly1 := ceilDiv(tcx1, 2*pScale), ceilDiv(tcy1-pScale, 2*pScale)
				dx0, dy0 := ceilDiv(tcx0-pScale, 2*pScale), ceilDiv(tcy0-pScale, 2*pScale)
				dx1, dy1 := ceilDiv(tcx1-pScale, 2*pScale), ceilDiv(tcy1-pScale, 2*pScale)

				sbHL := buildSubband(1, hx0, hy0, hx1, hy1, cbW, cbH, bandSeq, r, nl, comps[c].bitDepth, cq)
				sbLH := buildSubband(2, lx0, ly0, lx1, ly1, cbW, cbH, bandSeq+1, r, nl, comps[c].bitDepth, cq)
				sbHH := buildSubband(3, dx0, dy0, dx1, dy1, cbW, cbH, bandSeq+2, r, nl, comps[c].bitDepth, cq)
				bandSeq += 3
				rl.bands = []*j2kSubband{sbHL, sbLH, sbHH}
			}
			levels[r] = rl
		}
		compLevels[c] = levels
	}

	// Verify default single-precinct per resolution level; decline cleanly if multi-precinct
	for _, pe := range cod.precinctExps {
		if pe[0] < 15 && (1<<pe[0]) < (tx1-tx0) {
			return nil, native.Decline("J2K sub-tile precinct partitioning unsupported", native.FeatureJPX)
		}
		if pe[1] < 15 && (1<<pe[1]) < (ty1-ty0) {
			return nil, native.Decline("J2K sub-tile precinct partitioning unsupported", native.FeatureJPX)
		}
	}

	pos := 0
	parsePacket := func(layer int, rl *j2kResLevel) error {
		if rl.w == 0 || rl.h == 0 || pos >= len(raw) {
			return nil
		}
		pr := &j2kPktBitReader{data: raw, bytePos: pos}
		nonZero, ok := pr.readBit()
		if !ok {
			return nil
		}
		if nonZero == 0 {
			pos = pr.finishHeader()
			return nil
		}

		type cbPending struct {
			sb      *j2kSubband
			cbIdx   int
			nPasses int
			dataLen int
		}
		var pending []cbPending

		for _, sb := range rl.bands {
			for idx := range sb.cbs {
				cb := &sb.cbs[idx]
				if cb.w <= 0 || cb.h <= 0 {
					continue
				}
				cx := idx % sb.numCBX
				cy := idx / sb.numCBX
				if !cb.included {
					incVal, ok := sb.inclTT.decode(pr, cx, cy, layer+1)
					if !ok {
						return native.Decline("truncated J2K inclusion tag-tree", native.FeatureJPX)
					}
					if incVal > layer {
						continue
					}
					cb.included = true
					zbp, ok := sb.zbpTT.decode(pr, cx, cy, 255)
					if !ok {
						return native.Decline("truncated J2K zero-bitplane tag-tree", native.FeatureJPX)
					}
					cb.zeroBitPlanes = zbp
				} else {
					incBit, ok := pr.readBit()
					if !ok {
						return native.Decline("truncated J2K packet inclusion bit", native.FeatureJPX)
					}
					if incBit == 0 {
						continue
					}
				}

				nPasses, ok := readJ2KNumCodingPasses(pr)
				if !ok {
					return native.Decline("invalid J2K coding passes count", native.FeatureJPX)
				}
				for {
					b, ok := pr.readBit()
					if !ok {
						return native.Decline("truncated J2K Lblock increment", native.FeatureJPX)
					}
					if b == 0 {
						break
					}
					cb.lblock++
					if cb.lblock > 24 {
						return native.Decline("excessive J2K Lblock length indicator", native.FeatureJPX)
					}
				}
				lenBits := cb.lblock + bits.Len(uint(nPasses)) - 1
				dLen, ok := pr.readBits(lenBits)
				if !ok || dLen < 0 {
					return native.Decline("truncated J2K code-block length", native.FeatureJPX)
				}
				pending = append(pending, cbPending{sb: sb, cbIdx: idx, nPasses: nPasses, dataLen: dLen})
			}
		}

		pos = pr.finishHeader()
		for _, p := range pending {
			if p.dataLen < 0 || p.dataLen > len(raw)-pos {
				return native.Decline("J2K packet code-block body exceeds tile data", native.FeatureJPX)
			}
			cb := &p.sb.cbs[p.cbIdx]
			cb.data = append(cb.data, raw[pos:pos+p.dataLen]...)
			cb.totalPasses += p.nPasses
			pos += p.dataLen
		}
		return nil
	}

	if cod.progOrder == 0 { // LRCP
		for l := 0; l < cod.numLayers; l++ {
			for r := 0; r <= nl; r++ {
				for c := 0; c < nComps; c++ {
					if err := parsePacket(l, compLevels[c][r]); err != nil {
						return nil, err
					}
				}
			}
		}
	} else { // RLCP
		for r := 0; r <= nl; r++ {
			for l := 0; l < cod.numLayers; l++ {
				for c := 0; c < nComps; c++ {
					if err := parsePacket(l, compLevels[c][r]); err != nil {
						return nil, err
					}
				}
			}
		}
	}

	// Reconstruct each component via Tier-1 EBCOT + dequantization + 2D IDWT
	floatPlanes := make([][]float64, nComps)
	intPlanes := make([][]int32, nComps)

	for c := 0; c < nComps; c++ {
		cq := compQuant(c)
		levels := compLevels[c]
		tcw := levels[nl].w
		tch := levels[nl].h
		if cod.reversible {
			curLL := decodeSubbandReversible(levels[0].bands[0], cq.guardBits, cod.cbStyle)
			for r := 1; r <= nl; r++ {
				rl := levels[r]
				hl := decodeSubbandReversible(rl.bands[0], cq.guardBits, cod.cbStyle)
				lh := decodeSubbandReversible(rl.bands[1], cq.guardBits, cod.cbStyle)
				hh := decodeSubbandReversible(rl.bands[2], cq.guardBits, cod.cbStyle)
				curLL = idwt2D53(curLL, levels[r-1].w, levels[r-1].h,
					hl, rl.bands[0].w, rl.bands[0].h,
					lh, rl.bands[1].w, rl.bands[1].h,
					hh, rl.bands[2].w, rl.bands[2].h,
					rl.w, rl.h, rl.x0, rl.y0)
			}
			intPlanes[c] = curLL
		} else {
			curLL := decodeSubbandIrreversible(levels[0].bands[0], cq.guardBits, comps[c].bitDepth, cod.cbStyle)
			for r := 1; r <= nl; r++ {
				rl := levels[r]
				hl := decodeSubbandIrreversible(rl.bands[0], cq.guardBits, comps[c].bitDepth, cod.cbStyle)
				lh := decodeSubbandIrreversible(rl.bands[1], cq.guardBits, comps[c].bitDepth, cod.cbStyle)
				hh := decodeSubbandIrreversible(rl.bands[2], cq.guardBits, comps[c].bitDepth, cod.cbStyle)
				curLL = idwt2D97(curLL, levels[r-1].w, levels[r-1].h,
					hl, rl.bands[0].w, rl.bands[0].h,
					lh, rl.bands[1].w, rl.bands[1].h,
					hh, rl.bands[2].w, rl.bands[2].h,
					rl.w, rl.h, rl.x0, rl.y0)
			}
			floatPlanes[c] = curLL
			intPlanes[c] = make([]int32, tcw*tch)
		}
	}

	// Apply Multi-Component Transform (RCT or ICT) on components 0, 1, 2 when MCT == 1
	if cod.mct == 1 && nComps >= 3 && len(intPlanes[0]) == len(intPlanes[1]) && len(intPlanes[0]) == len(intPlanes[2]) {
		if cod.reversible {
			for i := range intPlanes[0] {
				y0, y1, y2 := intPlanes[0][i], intPlanes[1][i], intPlanes[2][i]
				g := y0 - ((y2 + y1) >> 2)
				r := y2 + g
				b := y1 + g
				intPlanes[0][i], intPlanes[1][i], intPlanes[2][i] = r, g, b
			}
		} else {
			for i := range floatPlanes[0] {
				y, cb, cr := floatPlanes[0][i], floatPlanes[1][i], floatPlanes[2][i]
				r := y + 1.402*cr
				g := y - 0.34413*cb - 0.71414*cr
				b := y + 1.772*cb
				floatPlanes[0][i], floatPlanes[1][i], floatPlanes[2][i] = r, g, b
			}
		}
	}

	if !cod.reversible {
		for c := 0; c < nComps; c++ {
			for i, fv := range floatPlanes[c] {
				intPlanes[c][i] = int32(math.Round(fv))
			}
		}
	}

	// DC level shift (+2^(B-1) for unsigned components) and clamp
	for c := 0; c < nComps; c++ {
		if !comps[c].signed {
			shift := int32(1 << (comps[c].bitDepth - 1))
			maxVal := int32((1 << comps[c].bitDepth) - 1)
			for i, v := range intPlanes[c] {
				intPlanes[c][i] = max(0, min(maxVal, v+shift))
			}
		}
	}
	return intPlanes, nil
}

func buildSubband(
	bandType, x0, y0, x1, y1, cbW, cbH, seqIdx, r, nl, bitDepth int,
	qcd j2kQuantStyle,
) *j2kSubband {
	w := max(0, x1-x0)
	h := max(0, y1-y0)
	sb := &j2kSubband{bandType: bandType, x0: x0, y0: y0, w: w, h: h}
	if qcd.qStyle == 1 && len(qcd.exps) > 0 {
		nlb := nl - r
		if r > 0 {
			nlb = nl - r + 1
		}
		sb.qExp = max(0, qcd.exps[0]-nl+nlb)
		sb.qMant = qcd.mantissas[0]
	} else if seqIdx < len(qcd.exps) {
		sb.qExp = qcd.exps[seqIdx]
		sb.qMant = qcd.mantissas[seqIdx]
	} else {
		gain := 0
		if bandType == 1 || bandType == 2 {
			gain = 1
		} else if bandType == 3 {
			gain = 2
		}
		sb.qExp = bitDepth + gain
	}
	if w == 0 || h == 0 {
		return sb
	}
	gx0 := floorDiv(x0, cbW)
	gy0 := floorDiv(y0, cbH)
	gx1 := ceilDiv(x1, cbW)
	gy1 := ceilDiv(y1, cbH)
	sb.numCBX = max(1, gx1-gx0)
	sb.numCBY = max(1, gy1-gy0)
	sb.inclTT = newJ2KTagTree(sb.numCBX, sb.numCBY)
	sb.zbpTT = newJ2KTagTree(sb.numCBX, sb.numCBY)
	sb.cbs = make([]j2kCodeBlock, sb.numCBX*sb.numCBY)
	for cy := 0; cy < sb.numCBY; cy++ {
		for cx := 0; cx < sb.numCBX; cx++ {
			bx0 := max(x0, (gx0+cx)*cbW)
			by0 := max(y0, (gy0+cy)*cbH)
			bx1 := min(x1, (gx0+cx+1)*cbW)
			by1 := min(y1, (gy0+cy+1)*cbH)
			sb.cbs[cy*sb.numCBX+cx] = j2kCodeBlock{
				x0:     bx0 - x0,
				y0:     by0 - y0,
				w:      max(0, bx1-bx0),
				h:      max(0, by1-by0),
				lblock: 3,
			}
		}
	}
	return sb
}

// --- Tier-2 Packet Header Bit Reader & Tag Tree ---

type j2kPktBitReader struct {
	data     []byte
	bytePos  int
	curByte  byte
	bitsLeft int
	nextMax7 bool
}

func (r *j2kPktBitReader) readBit() (int, bool) {
	if r.bitsLeft == 0 {
		if r.bytePos >= len(r.data) {
			return 0, false
		}
		r.curByte = r.data[r.bytePos]
		r.bytePos++
		if r.nextMax7 {
			r.bitsLeft = 7
			r.nextMax7 = false
		} else {
			r.bitsLeft = 8
		}
		if r.curByte == 0xFF {
			r.nextMax7 = true
		}
	}
	r.bitsLeft--
	return int((r.curByte >> r.bitsLeft) & 1), true
}

func (r *j2kPktBitReader) readBits(n int) (int, bool) {
	v := 0
	for i := 0; i < n; i++ {
		b, ok := r.readBit()
		if !ok {
			return 0, false
		}
		v = (v << 1) | b
	}
	return v, true
}

func (r *j2kPktBitReader) finishHeader() int {
	if r.nextMax7 && r.bytePos < len(r.data) {
		r.bytePos++
		r.nextMax7 = false
	}
	r.bitsLeft = 0
	return r.bytePos
}

func readJ2KNumCodingPasses(r *j2kPktBitReader) (int, bool) {
	b0, ok := r.readBit()
	if !ok {
		return 0, false
	}
	if b0 == 0 {
		return 1, true
	}
	b1, ok := r.readBit()
	if !ok {
		return 0, false
	}
	if b1 == 0 {
		return 2, true
	}
	v2, ok := r.readBits(2)
	if !ok {
		return 0, false
	}
	if v2 != 3 {
		return 3 + v2, true
	}
	v5, ok := r.readBits(5)
	if !ok {
		return 0, false
	}
	if v5 != 31 {
		return 6 + v5, true
	}
	v7, ok := r.readBits(7)
	if !ok {
		return 0, false
	}
	return 37 + v7, true
}

type j2kTagNode struct {
	val   int
	known bool
}

type j2kTagTree struct {
	levels [][]j2kTagNode
	widths []int
}

func newJ2KTagTree(w, h int) *j2kTagTree {
	tt := &j2kTagTree{}
	cw, ch := w, h
	for {
		tt.levels = append(tt.levels, make([]j2kTagNode, cw*ch))
		tt.widths = append(tt.widths, cw)
		if cw <= 1 && ch <= 1 {
			break
		}
		cw = (cw + 1) >> 1
		ch = (ch + 1) >> 1
	}
	return tt
}

func (tt *j2kTagTree) decode(r *j2kPktBitReader, x, y, threshold int) (int, bool) {
	curVal := 0
	for lvl := len(tt.levels) - 1; lvl >= 0; lvl-- {
		lx := x >> lvl
		ly := y >> lvl
		node := &tt.levels[lvl][ly*tt.widths[lvl]+lx]
		if node.val < curVal {
			node.val = curVal
		}
		for !node.known && node.val < threshold {
			b, ok := r.readBit()
			if !ok {
				return 0, false
			}
			if b == 1 {
				node.known = true
			} else {
				node.val++
			}
		}
		curVal = node.val
	}
	return curVal, true
}

// --- Tier-1 EBCOT 19-Context Bitplane Decoder (ISO/IEC 15444-1 Annex D) ---

func decodeEBCOTCodeBlock(cb j2kCodeBlock, bandType int, Mb int, cbStyle byte) ([]int32, []int) {
	w, h := cb.w, cb.h
	out := make([]int32, w*h)
	nDecodedPlanes := make([]int, w*h)
	if !cb.included || cb.totalPasses <= 0 || len(cb.data) == 0 || Mb <= cb.zeroBitPlanes {
		return out, nDecodedPlanes
	}

	var ctxs [19]mqContext
	ctxs[0] = mqContext{index: 4, mps: 0}
	ctxs[17] = mqContext{index: 3, mps: 0}
	ctxs[18] = mqContext{index: 46, mps: 0}
	mq := newMQDecoder(cb.data)

	vsc := (cbStyle & 0x08) != 0
	segSym := (cbStyle & 0x20) != 0
	stripeEndY := h

	sig := make([]bool, w*h)
	sign := make([]int32, w*h)
	mag := make([]int32, w*h)
	refined := make([]bool, w*h)
	codedInSPP := make([]bool, w*h)

	isSig := func(x, y int) int {
		if x < 0 || x >= w || y < 0 || y >= stripeEndY {
			return 0
		}
		if sig[y*w+x] {
			return 1
		}
		return 0
	}
	getSign := func(x, y int) int {
		if x < 0 || x >= w || y < 0 || y >= stripeEndY || !sig[y*w+x] {
			return 0
		}
		if sign[y*w+x] != 0 {
			return -1
		}
		return 1
	}

	zcContext := func(x, y int) int {
		hSum := isSig(x-1, y) + isSig(x+1, y)
		vSum := isSig(x, y-1) + isSig(x, y+1)
		dSum := isSig(x-1, y-1) + isSig(x+1, y-1) + isSig(x-1, y+1) + isSig(x+1, y+1)
		if bandType == 1 { // HL swaps H and V per Table D.1
			hSum, vSum = vSum, hSum
		}
		if bandType == 3 { // HH uses hvSum and dSum per Table D.2
			hv := hSum + vSum
			switch {
			case dSum >= 3:
				return 8
			case dSum == 2:
				if hv >= 1 {
					return 7
				}
				return 6
			case dSum == 1:
				if hv >= 2 {
					return 5
				}
				if hv == 1 {
					return 4
				}
				return 3
			default:
				if hv >= 2 {
					return 2
				}
				if hv == 1 {
					return 1
				}
				return 0
			}
		}
		// LL, LH, HL (Table D.1)
		if hSum == 2 {
			return 8
		}
		if hSum == 1 {
			if vSum >= 1 {
				return 7
			}
			if dSum >= 1 {
				return 6
			}
			return 5
		}
		if vSum == 2 {
			return 4
		}
		if vSum == 1 {
			return 3
		}
		if dSum >= 2 {
			return 2
		}
		if dSum == 1 {
			return 1
		}
		return 0
	}

	decodeSign := func(x, y int) int32 {
		hc := min(1, max(-1, getSign(x-1, y)+getSign(x+1, y)))
		vc := min(1, max(-1, getSign(x, y-1)+getSign(x, y+1)))
		var cx int
		var xorBit int
		if hc < 0 {
			hc, vc = -hc, -vc
			xorBit = 1
		} else if hc == 0 && vc < 0 {
			vc = -vc
			xorBit = 1
		}
		switch {
		case hc == 1 && vc == 1:
			cx = 13
		case hc == 1 && vc == 0:
			cx = 12
		case hc == 1 && vc == -1:
			cx = 11
		case hc == 0 && vc == 1:
			cx = 10
		default:
			cx = 9
		}
		b := mq.decodeBit(&ctxs[cx]) ^ xorBit
		return int32(b)
	}

	mrContext := func(idx, x, y int) int {
		if refined[idx] {
			return 16
		}
		hasSigNeighbor := (isSig(x-1, y) + isSig(x+1, y) + isSig(x, y-1) + isSig(x, y+1) +
			isSig(x-1, y-1) + isSig(x+1, y-1) + isSig(x-1, y+1) + isSig(x+1, y+1)) > 0
		if hasSigNeighbor {
			return 15
		}
		return 14
	}

	passType := 2 // First pass is ALWAYS Cleanup Pass (CUP = 2)
	bitPlane := Mb - 1 - cb.zeroBitPlanes

	for p := 0; p < cb.totalPasses && bitPlane >= 0; p++ {
		bpBit := int32(1 << bitPlane)
		switch passType {
		case 0: // Significance Propagation Pass (SPP)
			clear(codedInSPP)
			for sy := 0; sy < h; sy += 4 {
				sh := min(4, h-sy)
				if vsc {
					stripeEndY = sy + sh
				}
				for x := 0; x < w; x++ {
					for dy := 0; dy < sh; dy++ {
						y := sy + dy
						idx := y*w + x
						if sig[idx] {
							continue
						}
						zc := zcContext(x, y)
						if zc != 0 {
							codedInSPP[idx] = true
							nDecodedPlanes[idx] = Mb - bitPlane
							if mq.decodeBit(&ctxs[zc]) != 0 {
								sig[idx] = true
								mag[idx] |= bpBit
								sign[idx] = decodeSign(x, y)
							}
						}
					}
				}
			}

		case 1: // Magnitude Refinement Pass (MRP)
			for sy := 0; sy < h; sy += 4 {
				sh := min(4, h-sy)
				if vsc {
					stripeEndY = sy + sh
				}
				for x := 0; x < w; x++ {
					for dy := 0; dy < sh; dy++ {
						y := sy + dy
						idx := y*w + x
						if !sig[idx] || codedInSPP[idx] {
							continue
						}
						nDecodedPlanes[idx] = Mb - bitPlane
						cx := mrContext(idx, x, y)
						if mq.decodeBit(&ctxs[cx]) != 0 {
							mag[idx] |= bpBit
						}
						refined[idx] = true
					}
				}
			}

		case 2: // Cleanup Pass (CUP)
			for sy := 0; sy < h; sy += 4 {
				sh := min(4, h-sy)
				if vsc {
					stripeEndY = sy + sh
				}
				for x := 0; x < w; x++ {
					canRLC := sh == 4
					for dy := 0; dy < sh && canRLC; dy++ {
						y := sy + dy
						idx := y*w + x
						if sig[idx] || codedInSPP[idx] || zcContext(x, y) != 0 {
							canRLC = false
						}
					}
					startDY := 0
					if canRLC {
						for dy := 0; dy < 4; dy++ {
							nDecodedPlanes[(sy+dy)*w+x] = Mb - bitPlane
						}
						if mq.decodeBit(&ctxs[17]) == 0 {
							continue
						}
						firstSig := (mq.decodeBit(&ctxs[18]) << 1) | mq.decodeBit(&ctxs[18])
						y := sy + firstSig
						idx := y*w + x
						sig[idx] = true
						mag[idx] |= bpBit
						sign[idx] = decodeSign(x, y)
						startDY = firstSig + 1
					}
					for dy := startDY; dy < sh; dy++ {
						y := sy + dy
						idx := y*w + x
						nDecodedPlanes[idx] = Mb - bitPlane
						if sig[idx] || codedInSPP[idx] {
							continue
						}
						if mq.decodeBit(&ctxs[zcContext(x, y)]) != 0 {
							sig[idx] = true
							mag[idx] |= bpBit
							sign[idx] = decodeSign(x, y)
						}
					}
				}
			}
			if segSym {
				for i := 0; i < 4; i++ {
					_ = mq.decodeBit(&ctxs[18])
				}
			}
		}

		passType = (passType + 1) % 3
		if passType == 0 {
			bitPlane--
			clear(codedInSPP)
		}
	}

	for i, m := range mag {
		if sign[i] != 0 {
			out[i] = -m
		} else {
			out[i] = m
		}
	}
	return out, nDecodedPlanes
}

func decodeSubbandReversible(sb *j2kSubband, guardBits int, cbStyle byte) []int32 {
	out := make([]int32, sb.w*sb.h)
	mb := guardBits + sb.qExp - 1
	for _, cb := range sb.cbs {
		vals, nb := decodeEBCOTCodeBlock(cb, sb.bandType, mb, cbStyle)
		for y := 0; y < cb.h; y++ {
			for x := 0; x < cb.w; x++ {
				v := vals[y*cb.w+x]
				if v != 0 {
					rem := mb - nb[y*cb.w+x]
					if rem > 0 {
						half := int32(1) << (rem - 1)
						if v > 0 {
							v |= half
						} else {
							v = -((-v) | half)
						}
					}
				}
				out[(cb.y0+y)*sb.w+(cb.x0+x)] = v
			}
		}
	}
	return out
}

func decodeSubbandIrreversible(sb *j2kSubband, guardBits, rb int, cbStyle byte) []float64 {
	out := make([]float64, sb.w*sb.h)
	mb := guardBits + sb.qExp - 1
	gain := 0
	if sb.bandType == 1 || sb.bandType == 2 {
		gain = 1
	} else if sb.bandType == 3 {
		gain = 2
	}
	rbBand := rb + gain
	step := math.Ldexp(1.0+float64(sb.qMant)/2048.0, rbBand-sb.qExp)

	for _, cb := range sb.cbs {
		vals, nb := decodeEBCOTCodeBlock(cb, sb.bandType, mb, cbStyle)
		for y := 0; y < cb.h; y++ {
			for x := 0; x < cb.w; x++ {
				v := vals[y*cb.w+x]
				if v == 0 {
					continue
				}
				// Mid-point reconstruction (+0.5 at least-significant decoded bitplane)
				lsbShift := max(0, mb-nb[y*cb.w+x])
				half := 0.5 * float64(int32(1)<<lsbShift)
				var fv float64
				if v > 0 {
					fv = (float64(v) + half) * step
				} else {
					fv = (float64(v) - half) * step
				}
				out[(cb.y0+y)*sb.w+(cb.x0+x)] = fv
			}
		}
	}
	return out
}

// --- 2D Inverse Discrete Wavelet Transforms (Annex F: 5/3 Reversible & 9/7 Irreversible) ---

func idwt1D53(low, high []int32, x0, n int) []int32 {
	out := make([]int32, n)
	if n == 0 {
		return out
	}
	if n == 1 {
		if x0%2 == 0 && len(low) > 0 {
			out[0] = low[0]
		} else if len(high) > 0 {
			out[0] = high[0] >> 1
		}
		return out
	}
	// Interleave low at even indices (k + x0 even) and high at odd indices (k + x0 odd)
	li, hi := 0, 0
	for k := 0; k < n; k++ {
		if (x0+k)&1 == 0 {
			if li < len(low) {
				out[k] = low[li]
				li++
			}
		} else {
			if hi < len(high) {
				out[k] = high[hi]
				hi++
			}
		}
	}
	symIdx := func(i int) int {
		if i < 0 {
			i = -i
		}
		if i >= n {
			i = 2*(n-1) - i
			if i < 0 {
				i = 0
			}
		}
		return i
	}
	// Step 1: update even coordinates X[2n] -= floor((Y[2n-1] + Y[2n+1] + 2) / 4)
	for k := 0; k < n; k++ {
		if (x0+k)&1 == 0 {
			out[k] -= (out[symIdx(k-1)] + out[symIdx(k+1)] + 2) >> 2
		}
	}
	// Step 2: predict odd coordinates X[2n+1] += floor((X[2n] + X[2n+2]) / 2)
	for k := 0; k < n; k++ {
		if (x0+k)&1 == 1 {
			out[k] += (out[symIdx(k-1)] + out[symIdx(k+1)]) >> 1
		}
	}
	return out
}

func idwt2D53(
	ll []int32, llW, llH int,
	hl []int32, hlW, hlH int,
	lh []int32, lhW, lhH int,
	hh []int32, hhW, hhH int,
	outW, outH, x0, y0 int,
) []int32 {
	if outW == 0 || outH == 0 {
		return nil
	}
	horiz := make([]int32, outW*outH)
	li, hi := 0, 0
	for y := 0; y < outH; y++ {
		var row []int32
		if (y0+y)&1 == 0 {
			var lRow, hRow []int32
			if li < llH {
				lRow = ll[li*llW : (li+1)*llW]
			}
			if li < hlH {
				hRow = hl[li*hlW : (li+1)*hlW]
			}
			li++
			row = idwt1D53(lRow, hRow, x0, outW)
		} else {
			var lRow, hRow []int32
			if hi < lhH {
				lRow = lh[hi*lhW : (hi+1)*lhW]
			}
			if hi < hhH {
				hRow = hh[hi*hhW : (hi+1)*hhW]
			}
			hi++
			row = idwt1D53(lRow, hRow, x0, outW)
		}
		copy(horiz[y*outW:(y+1)*outW], row)
	}

	out := make([]int32, outW*outH)
	lowCol := make([]int32, llH+lhH)
	highCol := make([]int32, llH+lhH)
	for x := 0; x < outW; x++ {
		lowCol = lowCol[:0]
		highCol = highCol[:0]
		for y := 0; y < outH; y++ {
			if (y0+y)&1 == 0 {
				lowCol = append(lowCol, horiz[y*outW+x])
			} else {
				highCol = append(highCol, horiz[y*outW+x])
			}
		}
		col := idwt1D53(lowCol, highCol, y0, outH)
		for y := 0; y < outH; y++ {
			out[y*outW+x] = col[y]
		}
	}
	return out
}

func idwt1D97(low, high []float64, x0, n int) []float64 {
	out := make([]float64, n)
	if n == 0 {
		return out
	}
	const (
		alpha = -1.586134342059924
		beta  = -0.052980118572961
		gamma = 0.882911075530934
		delta = 0.443506852043971
		kGain = 1.230174104914001
	)
	if n == 1 {
		if x0%2 == 0 && len(low) > 0 {
			out[0] = low[0]
		} else if len(high) > 0 {
			out[0] = high[0] * 0.5
		}
		return out
	}
	li, hi := 0, 0
	invK := 1.0 / kGain
	for k := 0; k < n; k++ {
		if (x0+k)&1 == 0 {
			if li < len(low) {
				out[k] = low[li] * kGain
				li++
			}
		} else {
			if hi < len(high) {
				out[k] = high[hi] * invK
				hi++
			}
		}
	}
	symIdx := func(i int) int {
		if i < 0 {
			i = -i
		}
		if i >= n {
			i = 2*(n-1) - i
			if i < 0 {
				i = 0
			}
		}
		return i
	}
	for k := 0; k < n; k++ {
		if (x0+k)&1 == 0 {
			out[k] -= delta * (out[symIdx(k-1)] + out[symIdx(k+1)])
		}
	}
	for k := 0; k < n; k++ {
		if (x0+k)&1 == 1 {
			out[k] -= gamma * (out[symIdx(k-1)] + out[symIdx(k+1)])
		}
	}
	for k := 0; k < n; k++ {
		if (x0+k)&1 == 0 {
			out[k] -= beta * (out[symIdx(k-1)] + out[symIdx(k+1)])
		}
	}
	for k := 0; k < n; k++ {
		if (x0+k)&1 == 1 {
			out[k] -= alpha * (out[symIdx(k-1)] + out[symIdx(k+1)])
		}
	}
	return out
}

func idwt2D97(
	ll []float64, llW, llH int,
	hl []float64, hlW, hlH int,
	lh []float64, lhW, lhH int,
	hh []float64, hhW, hhH int,
	outW, outH, x0, y0 int,
) []float64 {
	if outW == 0 || outH == 0 {
		return nil
	}
	horiz := make([]float64, outW*outH)
	li, hi := 0, 0
	for y := 0; y < outH; y++ {
		var row []float64
		if (y0+y)&1 == 0 {
			var lRow, hRow []float64
			if li < llH {
				lRow = ll[li*llW : (li+1)*llW]
			}
			if li < hlH {
				hRow = hl[li*hlW : (li+1)*hlW]
			}
			li++
			row = idwt1D97(lRow, hRow, x0, outW)
		} else {
			var lRow, hRow []float64
			if hi < lhH {
				lRow = lh[hi*lhW : (hi+1)*lhW]
			}
			if hi < hhH {
				hRow = hh[hi*hhW : (hi+1)*hhW]
			}
			hi++
			row = idwt1D97(lRow, hRow, x0, outW)
		}
		copy(horiz[y*outW:(y+1)*outW], row)
	}

	out := make([]float64, outW*outH)
	lowCol := make([]float64, llH+lhH)
	highCol := make([]float64, llH+lhH)
	for x := 0; x < outW; x++ {
		lowCol = lowCol[:0]
		highCol = highCol[:0]
		for y := 0; y < outH; y++ {
			if (y0+y)&1 == 0 {
				lowCol = append(lowCol, horiz[y*outW+x])
			} else {
				highCol = append(highCol, horiz[y*outW+x])
			}
		}
		col := idwt1D97(lowCol, highCol, y0, outH)
		for y := 0; y < outH; y++ {
			out[y*outW+x] = col[y]
		}
	}
	return out
}

func assembleJPXImage(
	imgW, imgH, xsiz, ysiz, xosiz, yosiz int,
	comps []j2kCompParam,
	planes [][]int32,
	box jp2BoxInfo,
) (*JPXImage, error) {
	nComps := len(comps)
	// Normalize each component to 8-bit full-resolution grid
	norm := make([][]uint8, nComps)
	for c := 0; c < nComps; c++ {
		cw := ceilDiv(xsiz, comps[c].xrsiz) - ceilDiv(xosiz, comps[c].xrsiz)
		ch := ceilDiv(ysiz, comps[c].yrsiz) - ceilDiv(yosiz, comps[c].yrsiz)
		bd := comps[c].bitDepth
		maxV := int32((1 << bd) - 1)
		buf := make([]uint8, imgW*imgH)
		for y := 0; y < imgH; y++ {
			sy := min(ch-1, y/comps[c].yrsiz)
			for x := 0; x < imgW; x++ {
				sx := min(cw-1, x/comps[c].xrsiz)
				v := max(0, min(maxV, planes[c][sy*cw+sx]))
				if bd == 8 {
					buf[y*imgW+x] = uint8(v)
				} else if bd > 8 {
					buf[y*imgW+x] = uint8(v >> (bd - 8))
				} else {
					buf[y*imgW+x] = uint8((v*255 + maxV/2) / maxV)
				}
			}
		}
		norm[c] = buf
	}

	// Expand palette (pclr + cmap) if present
	if len(box.palette) > 0 && len(box.cmapComp) > 0 {
		if len(box.cmapComp) > 5 {
			return nil, native.Decline(fmt.Sprintf("unsupported JP2 cmap channel count %d", len(box.cmapComp)), native.FeatureJPX)
		}
		mapped := make([][]uint8, len(box.cmapComp))
		for m := range box.cmapComp {
			srcC := box.cmapComp[m]
			if srcC < 0 || srcC >= len(norm) {
				return nil, native.Decline("JP2 cmap component out of range", native.FeatureJPX)
			}
			dst := make([]uint8, imgW*imgH)
			if box.cmapMtyp[m] == 1 {
				pcol := int(box.cmapPcol[m])
				for i, idx := range norm[srcC] {
					if int(idx) < len(box.palette) && pcol < len(box.palette[idx]) {
						dst[i] = box.palette[idx][pcol]
					}
				}
			} else {
				copy(dst, norm[srcC])
			}
			mapped[m] = dst
		}
		norm = mapped
		nComps = len(norm)
	}

	var alpha []byte
	alphaIdx := box.alphaIdx
	if alphaIdx < 0 && (nComps == 2 || (nComps == 4 && (!box.hasEnumCS || box.enumCS != 12))) {
		if box.hasEnumCS && (box.enumCS == 16 || box.enumCS == 17 || box.enumCS == 18) {
			alphaIdx = nComps - 1
		}
	}
	var colorPlanes [][]uint8
	for i := 0; i < nComps; i++ {
		if i == alphaIdx {
			alpha = norm[i]
		} else {
			colorPlanes = append(colorPlanes, norm[i])
		}
	}

	outCh := len(colorPlanes)
	if outCh != 1 && outCh != 3 && outCh != 4 {
		return nil, native.Decline(fmt.Sprintf("unsupported JPX output channel count %d", outCh), native.FeatureJPX)
	}

	// Convert sYCC (enumCS == 18) to sRGB
	if box.hasEnumCS && box.enumCS == 18 && outCh == 3 {
		for i := 0; i < imgW*imgH; i++ {
			y := float64(colorPlanes[0][i])
			cb := float64(colorPlanes[1][i]) - 128.0
			cr := float64(colorPlanes[2][i]) - 128.0
			colorPlanes[0][i] = uint8(max(0.0, min(255.0, math.Round(y+1.402*cr))))
			colorPlanes[1][i] = uint8(max(0.0, min(255.0, math.Round(y-0.344136*cb-0.714136*cr))))
			colorPlanes[2][i] = uint8(max(0.0, min(255.0, math.Round(y+1.772*cb))))
		}
	}

	csName := "DeviceRGB"
	switch outCh {
	case 1:
		csName = "DeviceGray"
	case 3:
		csName = "DeviceRGB"
	case 4:
		csName = "DeviceCMYK"
	}

	pix := make([]byte, imgW*imgH*outCh)
	for i := 0; i < imgW*imgH; i++ {
		off := i * outCh
		for c := 0; c < outCh; c++ {
			pix[off+c] = colorPlanes[c][i]
		}
	}

	return &JPXImage{
		Width:      imgW,
		Height:     imgH,
		Channels:   outCh,
		ColorSpace: csName,
		Pix:        pix,
		Alpha:      alpha,
	}, nil
}

func ceilDiv(a, b int) int {
	if a >= 0 {
		return (a + b - 1) / b
	}
	return a / b
}

func floorDiv(a, b int) int {
	if a >= 0 {
		return a / b
	}
	return (a - b + 1) / b
}

var _ = errors.New
