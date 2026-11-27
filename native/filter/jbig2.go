// Copyright (c) 2026 Neomantra Corp
// SPDX-License-Identifier: MIT

package filter

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math/bits"

	"golang.org/x/image/ccitt"

	"nimbleterminal.dev/ntpdf/native"
)

// jbig2Bitmap stores a 1-bit bi-level plane where bit 1 = black (JBIG2 foreground)
// and bit 0 = white (JBIG2 background).
type jbig2Bitmap struct {
	w, h   int
	stride int
	pix    []byte
}

func newJBIG2Bitmap(w, h int, defaultPixel int, maxPixels int64) (*jbig2Bitmap, error) {
	if w <= 0 || h <= 0 || w > 1<<24 || h > 1<<24 {
		return nil, errors.New("native/filter: invalid JBIG2 bitmap dimensions")
	}
	if maxPixels > 0 && int64(w) > maxPixels/int64(h) {
		return nil, fmt.Errorf("native/filter: JBIG2 %dx%d exceeds MaxImagePixels=%d", w, h, maxPixels)
	}
	stride := (w + 7) >> 3
	pix := make([]byte, stride*h)
	if defaultPixel != 0 {
		for i := range pix {
			pix[i] = 0xFF
		}
		// Mask unused trailing bits on each row so out-of-bounds reads stay clean
		if rem := w & 7; rem != 0 {
			mask := byte(0xFF << (8 - rem))
			for y := 0; y < h; y++ {
				pix[(y+1)*stride-1] &= mask
			}
		}
	}
	return &jbig2Bitmap{w: w, h: h, stride: stride, pix: pix}, nil
}

func (b *jbig2Bitmap) get(x, y int) int {
	if x < 0 || x >= b.w || y < 0 || y >= b.h {
		return 0
	}
	return int((b.pix[y*b.stride+(x>>3)] >> (7 - (x & 7))) & 1)
}

func (b *jbig2Bitmap) set(x, y, v int) {
	if x < 0 || x >= b.w || y < 0 || y >= b.h {
		return
	}
	off := y*b.stride + (x >> 3)
	bit := byte(1 << (7 - (x & 7)))
	if v != 0 {
		b.pix[off] |= bit
	} else {
		b.pix[off] &^= bit
	}
}

// combine composites src at (dx, dy) onto b using JBIG2 combination operator op:
// 0=OR, 1=AND, 2=XOR, 3=XNOR, 4=REPLACE (ITU-T T.88 §6.1).
func (b *jbig2Bitmap) combine(src *jbig2Bitmap, dx, dy int, op int) {
	if src == nil {
		return
	}
	for sy := 0; sy < src.h; sy++ {
		ty := dy + sy
		if ty < 0 || ty >= b.h {
			continue
		}
		for sx := 0; sx < src.w; sx++ {
			tx := dx + sx
			if tx < 0 || tx >= b.w {
				continue
			}
			sv := src.get(sx, sy)
			dv := b.get(tx, ty)
			var rv int
			switch op {
			case 0: // OR
				rv = dv | sv
			case 1: // AND
				rv = dv & sv
			case 2: // XOR
				rv = dv ^ sv
			case 3: // XNOR
				rv = (dv ^ sv) ^ 1
			default: // 4 = REPLACE
				rv = sv
			}
			b.set(tx, ty, rv)
		}
	}
}

// jbig2IntDecoder implements ITU-T T.88 Annex A.2 arithmetic integer decoding.
type jbig2IntDecoder struct {
	ctxs [512]mqContext
}

// decodeInt returns (value, oob). When oob is true, the out-of-band symbol was decoded.
func (id *jbig2IntDecoder) decodeInt(mq *mqDecoder) (int, bool) {
	prev := 1
	readBit := func() int {
		b := mq.decodeBit(&id.ctxs[prev&511])
		if prev < 256 {
			prev = (prev << 1) | b
		} else {
			prev = (((prev << 1) | b) & 511) | 256
		}
		return b
	}
	readNBits := func(n int) int {
		v := 0
		for i := 0; i < n; i++ {
			v = (v << 1) | readBit()
		}
		return v
	}

	s := readBit()
	var v int
	if readBit() == 0 {
		v = readNBits(2)
	} else if readBit() == 0 {
		v = readNBits(4) + 4
	} else if readBit() == 0 {
		v = readNBits(6) + 20
	} else if readBit() == 0 {
		v = readNBits(8) + 84
	} else if readBit() == 0 {
		v = readNBits(12) + 340
	} else {
		v = readNBits(32) + 4436
	}

	if s == 1 {
		if v == 0 {
			return 0, true // OOB
		}
		return -v, false
	}
	return v, false
}

// EncodeJBIG2Int encodes an integer (or OOB when isOOB is true) into enc using
// ctxBase..ctxBase+511 per ITU-T T.88 Annex A.2 (used by fixture generator & tests).
func EncodeJBIG2Int(enc *MQEncoder, ctxBase int, val int, isOOB bool) {
	prev := 1
	writeBit := func(b int) {
		bit := b & 1
		enc.EncodeBit(ctxBase+(prev&511), bit)
		if prev < 256 {
			prev = (prev << 1) | bit
		} else {
			prev = (((prev << 1) | bit) & 511) | 256
		}
	}
	writeNBits := func(u uint32, n int) {
		for i := n - 1; i >= 0; i-- {
			writeBit(int((u >> i) & 1))
		}
	}

	if isOOB {
		writeBit(1) // S = 1
		writeBit(0) // 2-bit range
		writeNBits(0, 2)
		return
	}

	s := 0
	v := val
	if val < 0 {
		s = 1
		v = -val
	}
	writeBit(s)
	switch {
	case v < 4:
		writeBit(0)
		writeNBits(uint32(v), 2)
	case v < 20:
		writeBit(1)
		writeBit(0)
		writeNBits(uint32(v-4), 4)
	case v < 84:
		writeBit(1)
		writeBit(1)
		writeBit(0)
		writeNBits(uint32(v-20), 6)
	case v < 340:
		writeBit(1)
		writeBit(1)
		writeBit(1)
		writeBit(0)
		writeNBits(uint32(v-84), 8)
	case v < 4436:
		writeBit(1)
		writeBit(1)
		writeBit(1)
		writeBit(1)
		writeBit(0)
		writeNBits(uint32(v-340), 12)
	default:
		writeBit(1)
		writeBit(1)
		writeBit(1)
		writeBit(1)
		writeBit(1)
		writeNBits(uint32(v-4436), 32)
	}
}

type jbig2IAIDDecoder struct {
	codeLen int
	ctxs    []mqContext
}

func newJBIG2IAIDDecoder(codeLen int) *jbig2IAIDDecoder {
	if codeLen < 1 {
		codeLen = 1
	}
	if codeLen > 20 {
		codeLen = 20
	}
	return &jbig2IAIDDecoder{
		codeLen: codeLen,
		ctxs:    make([]mqContext, 1<<codeLen),
	}
}

func (id *jbig2IAIDDecoder) decode(mq *mqDecoder) int {
	prev := 1
	mask := (1 << id.codeLen) - 1
	for i := 0; i < id.codeLen; i++ {
		b := mq.decodeBit(&id.ctxs[prev&mask])
		prev = (prev << 1) | b
	}
	return prev - (1 << id.codeLen)
}

type jbig2SegResult struct {
	segType int
	symbols []*jbig2Bitmap
	patterns []*jbig2Bitmap
	bitmap  *jbig2Bitmap
}

// DecodeJBIG2 decodes an embedded PDF JBIG2 bitstream (plus optional /JBIG2Globals
// segments) into packed 1-bit rows where bit 0 = black and bit 1 = white per
// ISO 32000-2 §7.4.7. Unsupported JBIG2 extensions (such as custom Huffman code
// tables) return a clean DeclinedError(FeatureJBIG2).
func DecodeJBIG2(
	ctx context.Context,
	globals []byte,
	src []byte,
	fallbackW, fallbackH int,
	maxPixels int64,
	tracker *Tracker,
) ([]byte, error) {
	if maxPixels <= 0 {
		maxPixels = native.DefaultMaxImagePixels
	}
	segs := make(map[uint32]*jbig2SegResult)
	var pageBM *jbig2Bitmap
	pageCombOp := 0

	processStream := func(buf []byte) error {
		pos := 0
		// Skip optional 9+ byte standalone JBIG2 file header if present
		if len(buf) >= 9 && bytes.Equal(buf[:8], []byte{0x97, 0x4A, 0x42, 0x32, 0x0D, 0x0A, 0x1A, 0x0A}) {
			hdrFlags := buf[8]
			pos = 9
			if (hdrFlags & 0x02) == 0 { // Known number of pages (4 bytes)
				if pos+4 > len(buf) {
					return native.Decline("truncated JBIG2 file header", native.FeatureJBIG2)
				}
				pos += 4
			}
		}

		segCount := 0
		for pos < len(buf) {
			if segCount&63 == 0 && ctx != nil {
				if err := ctx.Err(); err != nil {
					return err
				}
			}
			segCount++
			if segCount > 65536 {
				return native.Decline("excessive JBIG2 segment count", native.FeatureJBIG2)
			}
			if pos+6 > len(buf) {
				break
			}
			segNum := binary.BigEndian.Uint32(buf[pos : pos+4])
			flags := buf[pos+4]
			segType := int(flags & 0x3F)
			pageAssocLarge := (flags & 0x40) != 0
			pos += 5

			if segType == 51 { // End of file
				break
			}

			rtByte := buf[pos]
			pos++
			refCount := int(rtByte >> 5)
			if refCount == 7 {
				if pos+3 > len(buf) {
					return native.Decline("truncated JBIG2 long ref count", native.FeatureJBIG2)
				}
				refCount = int(rtByte&0x1F)<<24 | int(buf[pos])<<16 | int(buf[pos+1])<<8 | int(buf[pos+2])
				pos += 3
				if refCount < 0 || refCount > 65536 {
					return native.Decline("invalid JBIG2 referred-to count", native.FeatureJBIG2)
				}
				retainBytes := (refCount + 1 + 7) >> 3
				if pos+retainBytes > len(buf) {
					return native.Decline("truncated JBIG2 retain flags", native.FeatureJBIG2)
				}
				pos += retainBytes
			} else if refCount > 4 {
				return native.Decline("invalid JBIG2 referred-to count", native.FeatureJBIG2)
			}

			refStep := 1
			if segNum > 65536 {
				refStep = 4
			} else if segNum > 256 {
				refStep = 2
			}
			if pos+refCount*refStep > len(buf) {
				return native.Decline("truncated JBIG2 referred-to list", native.FeatureJBIG2)
			}
			refs := make([]uint32, refCount)
			for i := 0; i < refCount; i++ {
				switch refStep {
				case 1:
					refs[i] = uint32(buf[pos])
				case 2:
					refs[i] = uint32(binary.BigEndian.Uint16(buf[pos : pos+2]))
				case 4:
					refs[i] = binary.BigEndian.Uint32(buf[pos : pos+4])
				}
				pos += refStep
			}

			paSize := 1
			if pageAssocLarge {
				paSize = 4
			}
			if pos+paSize+4 > len(buf) {
				return native.Decline("truncated JBIG2 page association / length", native.FeatureJBIG2)
			}
			pos += paSize

			dataLen := binary.BigEndian.Uint32(buf[pos : pos+4])
			pos += 4

			var segData []byte
			if dataLen == 0xFFFFFFFF {
				// Unknown length allowed only for immediate generic regions (38/39); scan for 0xFF 0xAC + 4B row count
				if segType != 38 && segType != 39 {
					return native.Decline("indeterminate length on non-generic JBIG2 segment", native.FeatureJBIG2)
				}
				endMarker := bytes.Index(buf[pos:], []byte{0x00, 0x00, 0x01})
				mqMarker := bytes.Index(buf[pos:], []byte{0xFF, 0xAC})
				switch {
				case mqMarker >= 0 && pos+mqMarker+6 <= len(buf):
					segData = buf[pos : pos+mqMarker+6]
					pos += mqMarker + 6
				case endMarker >= 0 && pos+endMarker+7 <= len(buf):
					segData = buf[pos : pos+endMarker+7]
					pos += endMarker + 7
				default:
					segData = buf[pos:]
					pos = len(buf)
				}
			} else {
				if int64(pos)+int64(dataLen) > int64(len(buf)) {
					return native.Decline("JBIG2 segment length exceeds stream bounds", native.FeatureJBIG2)
				}
				segData = buf[pos : pos+int(dataLen)]
				pos += int(dataLen)
			}

			switch segType {
			case 48: // Page Information (§7.4.8)
				if len(segData) < 19 {
					return native.Decline("short JBIG2 Page Information segment", native.FeatureJBIG2)
				}
				pw := int(binary.BigEndian.Uint32(segData[0:4]))
				ph := int(binary.BigEndian.Uint32(segData[4:8]))
				if ph == -1 || uint32(ph) == 0xFFFFFFFF {
					ph = fallbackH
				}
				if pw <= 0 {
					pw = fallbackW
				}
				pFlags := segData[16]
				defPix := int((pFlags >> 2) & 1)
				pageCombOp = int((pFlags >> 3) & 3)
				bm, err := newJBIG2Bitmap(pw, ph, defPix, maxPixels)
				if err != nil {
					return err
				}
				pageBM = bm

			case 0: // Symbol Dictionary (§7.4.2)
				var inSyms []*jbig2Bitmap
				for _, r := range refs {
					if rs := segs[r]; rs != nil && len(rs.symbols) > 0 {
						inSyms = append(inSyms, rs.symbols...)
					}
				}
				syms, err := decodeJBIG2SymbolDict(segData, inSyms, maxPixels)
				if err != nil {
					return err
				}
				segs[segNum] = &jbig2SegResult{segType: segType, symbols: syms}

			case 4, 6, 7: // Text Region (§7.4.3)
				var syms []*jbig2Bitmap
				for _, r := range refs {
					if rs := segs[r]; rs != nil && len(rs.symbols) > 0 {
						syms = append(syms, rs.symbols...)
					}
				}
				bm, xOff, yOff, combOp, err := decodeJBIG2TextRegion(segData, syms, maxPixels)
				if err != nil {
					return err
				}
				if segType == 4 {
					segs[segNum] = &jbig2SegResult{segType: segType, bitmap: bm}
				} else {
					if pageBM == nil {
						pageBM, err = newJBIG2Bitmap(max(fallbackW, xOff+bm.w), max(fallbackH, yOff+bm.h), 0, maxPixels)
						if err != nil {
							return err
						}
					}
					op := combOp
					if op > 4 {
						op = pageCombOp
					}
					pageBM.combine(bm, xOff, yOff, op)
				}

			case 16: // Pattern Dictionary (§7.4.4)
				pats, err := decodeJBIG2PatternDict(segData, maxPixels)
				if err != nil {
					return err
				}
				segs[segNum] = &jbig2SegResult{segType: segType, patterns: pats}

			case 20, 22, 23: // Halftone Region (§7.4.5)
				var pats []*jbig2Bitmap
				for _, r := range refs {
					if rs := segs[r]; rs != nil && len(rs.patterns) > 0 {
						pats = append(pats, rs.patterns...)
					}
				}
				bm, xOff, yOff, combOp, err := decodeJBIG2HalftoneRegion(segData, pats, maxPixels)
				if err != nil {
					return err
				}
				if segType == 20 {
					segs[segNum] = &jbig2SegResult{segType: segType, bitmap: bm}
				} else {
					if pageBM == nil {
						pageBM, err = newJBIG2Bitmap(max(fallbackW, xOff+bm.w), max(fallbackH, yOff+bm.h), 0, maxPixels)
						if err != nil {
							return err
						}
					}
					pageBM.combine(bm, xOff, yOff, combOp)
				}

			case 36, 38, 39: // Generic Region (§7.4.6)
				bm, xOff, yOff, combOp, err := decodeJBIG2GenericRegionSegment(segData, maxPixels)
				if err != nil {
					return err
				}
				if segType == 36 {
					segs[segNum] = &jbig2SegResult{segType: segType, bitmap: bm}
				} else {
					if pageBM == nil {
						pageBM, err = newJBIG2Bitmap(max(fallbackW, xOff+bm.w), max(fallbackH, yOff+bm.h), 0, maxPixels)
						if err != nil {
							return err
						}
					}
					pageBM.combine(bm, xOff, yOff, combOp)
				}

			case 40, 42, 43: // Generic Refinement Region (§7.4.7)
				var refBM *jbig2Bitmap
				for _, r := range refs {
					if rs := segs[r]; rs != nil && rs.bitmap != nil {
						refBM = rs.bitmap
						break
					}
				}
				if refBM == nil {
					refBM = pageBM
				}
				bm, xOff, yOff, combOp, err := decodeJBIG2RefinementSegment(segData, refBM, maxPixels)
				if err != nil {
					return err
				}
				if segType == 40 {
					segs[segNum] = &jbig2SegResult{segType: segType, bitmap: bm}
				} else if pageBM != nil {
					pageBM.combine(bm, xOff, yOff, combOp)
				}

			case 49, 50, 52, 62:
				// End of Page (49), End of Stripe (50), Profiles (52), Comment/Extension (62)
			default:
				return native.Decline(fmt.Sprintf("unsupported JBIG2 segment type %d", segType), native.FeatureJBIG2)
			}
		}
		return nil
	}

	if len(globals) > 0 {
		if err := processStream(globals); err != nil {
			return nil, err
		}
	}
	if err := processStream(src); err != nil {
		return nil, err
	}
	if pageBM == nil {
		return nil, native.Decline("JBIG2 stream produced no page bitmap", native.FeatureJBIG2)
	}

	out := make([]byte, len(pageBM.pix))
	if err := tracker.charge(int64(len(out))); err != nil {
		return nil, err
	}
	// ISO 32000-2 §7.4.7: invert JBIG2 polarity (1=black -> 0=black, 0=white -> 1=white)
	for i, b := range pageBM.pix {
		out[i] = ^b
	}
	return out, nil
}

func parseRegionSegmentInfo(d []byte) (w, h, x, y, combOp int, ok bool) {
	if len(d) < 17 {
		return 0, 0, 0, 0, 0, false
	}
	w = int(binary.BigEndian.Uint32(d[0:4]))
	h = int(binary.BigEndian.Uint32(d[4:8]))
	x = int(binary.BigEndian.Uint32(d[8:12]))
	y = int(binary.BigEndian.Uint32(d[12:16]))
	combOp = int(d[16] & 0x07)
	valid := w > 0 && h > 0 && w <= 1<<24 && h <= 1<<24 && x >= 0 && y >= 0 && x <= 1<<24 && y <= 1<<24
	return w, h, x, y, combOp, valid
}

func decodeJBIG2GenericRegionSegment(d []byte, maxPixels int64) (*jbig2Bitmap, int, int, int, error) {
	w, h, xOff, yOff, combOp, ok := parseRegionSegmentInfo(d)
	if !ok || len(d) < 18 {
		return nil, 0, 0, 0, native.Decline("invalid JBIG2 Generic Region header", native.FeatureJBIG2)
	}
	grFlags := d[17]
	mmr := (grFlags & 1) != 0
	gbTemplate := int((grFlags >> 1) & 3)
	tpgdon := ((grFlags >> 3) & 1) != 0
	extTemplate := ((grFlags >> 4) & 1) != 0
	if extTemplate {
		return nil, 0, 0, 0, native.Decline("JBIG2 EXTEN template unsupported", native.FeatureJBIG2)
	}
	pos := 18

	if mmr {
		bm, err := decodeJBIG2MMRBitmap(d[pos:], w, h, maxPixels)
		if err != nil {
			return nil, 0, 0, 0, err
		}
		return bm, xOff, yOff, combOp, nil
	}

	atLen := 8
	if gbTemplate != 0 {
		atLen = 2
	}
	if pos+atLen > len(d) {
		return nil, 0, 0, 0, native.Decline("truncated JBIG2 Generic AT bytes", native.FeatureJBIG2)
	}
	var atX, atY [4]int
	for i := 0; i < atLen/2; i++ {
		atX[i] = int(int8(d[pos+2*i]))
		atY[i] = int(int8(d[pos+2*i+1]))
	}
	pos += atLen

	mq := newMQDecoder(d[pos:])
	var ctxs [65536]mqContext
	bm, err := decodeJBIG2GenericMQ(mq, ctxs[:], w, h, gbTemplate, tpgdon, atX, atY, maxPixels)
	if err != nil {
		return nil, 0, 0, 0, err
	}
	return bm, xOff, yOff, combOp, nil
}

func decodeJBIG2MMRBitmap(raw []byte, w, h int, maxPixels int64) (*jbig2Bitmap, error) {
	bm, err := newJBIG2Bitmap(w, h, 0, maxPixels)
	if err != nil {
		return nil, err
	}
	// Ensure trailing Group 4 EOFB exists so golang.org/x/image/ccitt terminates cleanly
	padded := make([]byte, len(raw)+8)
	copy(padded, raw)
	copy(padded[len(raw):], []byte{0x00, 0x10, 0x01, 0x00, 0x00, 0x00, 0x00, 0x00})

	cr := ccitt.NewReader(bytes.NewReader(padded), ccitt.MSB, ccitt.Group4, w, h, &ccitt.Options{Invert: false, Align: false})
	n, rerr := io.ReadFull(cr, bm.pix)
	if rerr != nil && !errors.Is(rerr, io.EOF) && !errors.Is(rerr, io.ErrUnexpectedEOF) && n < len(bm.pix) {
		return nil, native.Decline(fmt.Sprintf("JBIG2 MMR decode: %v", rerr), native.FeatureJBIG2)
	}
	// ccitt.Reader outputs 0=black, 1=white by default; invert to JBIG2 internal 1=black, 0=white
	for i := range bm.pix {
		bm.pix[i] = ^bm.pix[i]
	}
	if rem := w & 7; rem != 0 {
		mask := byte(0xFF << (8 - rem))
		for y := 0; y < h; y++ {
			bm.pix[(y+1)*bm.stride-1] &= mask
		}
	}
	return bm, nil
}

func decodeJBIG2GenericMQ(
	mq *mqDecoder,
	ctxs []mqContext,
	w, h int,
	gbTemplate int,
	tpgdon bool,
	atX, atY [4]int,
	maxPixels int64,
) (*jbig2Bitmap, error) {
	bm, err := newJBIG2Bitmap(w, h, 0, maxPixels)
	if err != nil {
		return nil, err
	}

	var sltpCtx int
	switch gbTemplate {
	case 0:
		sltpCtx = 0x9B25
	case 1:
		sltpCtx = 0x0795
	case 2:
		sltpCtx = 0x00E5
	default:
		sltpCtx = 0x0195
	}

	ltp := 0
	for y := 0; y < h; y++ {
		if tpgdon {
			sltp := mq.decodeBit(&ctxs[sltpCtx])
			ltp ^= sltp
			if ltp != 0 {
				if y > 0 {
					copy(bm.pix[y*bm.stride:(y+1)*bm.stride], bm.pix[(y-1)*bm.stride:y*bm.stride])
				}
				continue
			}
		}
		for x := 0; x < w; x++ {
			var cx int
			switch gbTemplate {
			case 0:
				cx = (bm.get(x-1, y-2) << 15) |
					(bm.get(x, y-2) << 14) |
					(bm.get(x+1, y-2) << 13) |
					(bm.get(x+atX[3], y+atY[3]) << 12) |
					(bm.get(x+atX[1], y+atY[1]) << 11) |
					(bm.get(x-2, y-1) << 10) |
					(bm.get(x-1, y-1) << 9) |
					(bm.get(x, y-1) << 8) |
					(bm.get(x+1, y-1) << 7) |
					(bm.get(x+2, y-1) << 6) |
					(bm.get(x+atX[2], y+atY[2]) << 5) |
					(bm.get(x+atX[0], y+atY[0]) << 4) |
					(bm.get(x-4, y) << 3) |
					(bm.get(x-3, y) << 2) |
					(bm.get(x-2, y) << 1) |
					bm.get(x-1, y)
			case 1:
				cx = (bm.get(x-1, y-2) << 12) |
					(bm.get(x, y-2) << 11) |
					(bm.get(x+1, y-2) << 10) |
					(bm.get(x+2, y-2) << 9) |
					(bm.get(x-2, y-1) << 8) |
					(bm.get(x-1, y-1) << 7) |
					(bm.get(x, y-1) << 6) |
					(bm.get(x+1, y-1) << 5) |
					(bm.get(x+2, y-1) << 4) |
					(bm.get(x+atX[0], y+atY[0]) << 3) |
					(bm.get(x-3, y) << 2) |
					(bm.get(x-2, y) << 1) |
					bm.get(x-1, y)
			case 2:
				cx = (bm.get(x-1, y-2) << 9) |
					(bm.get(x, y-2) << 8) |
					(bm.get(x+1, y-2) << 7) |
					(bm.get(x-2, y-1) << 6) |
					(bm.get(x-1, y-1) << 5) |
					(bm.get(x, y-1) << 4) |
					(bm.get(x+1, y-1) << 3) |
					(bm.get(x+atX[0], y+atY[0]) << 2) |
					(bm.get(x-2, y) << 1) |
					bm.get(x-1, y)
			default: // 3
				cx = (bm.get(x-3, y-1) << 9) |
					(bm.get(x-2, y-1) << 8) |
					(bm.get(x-1, y-1) << 7) |
					(bm.get(x, y-1) << 6) |
					(bm.get(x+1, y-1) << 5) |
					(bm.get(x+atX[0], y+atY[0]) << 4) |
					(bm.get(x-4, y) << 3) |
					(bm.get(x-3, y) << 2) |
					(bm.get(x-2, y) << 1) |
					bm.get(x-1, y)
			}
			pix := mq.decodeBit(&ctxs[cx])
			if pix != 0 {
				bm.set(x, y, 1)
			}
		}
	}
	return bm, nil
}

func decodeJBIG2RefinementSegment(d []byte, ref *jbig2Bitmap, maxPixels int64) (*jbig2Bitmap, int, int, int, error) {
	if ref == nil {
		return nil, 0, 0, 0, native.Decline("missing reference bitmap for JBIG2 Refinement", native.FeatureJBIG2)
	}
	w, h, xOff, yOff, combOp, ok := parseRegionSegmentInfo(d)
	if !ok || len(d) < 18 {
		return nil, 0, 0, 0, native.Decline("invalid JBIG2 Refinement header", native.FeatureJBIG2)
	}
	flags := d[17]
	grTemplate := int(flags & 1)
	tpgron := ((flags >> 1) & 1) != 0
	pos := 18
	var atX, atY [2]int
	if grTemplate == 0 {
		if pos+4 > len(d) {
			return nil, 0, 0, 0, native.Decline("truncated JBIG2 Refinement AT bytes", native.FeatureJBIG2)
		}
		atX[0], atY[0] = int(int8(d[pos])), int(int8(d[pos+1]))
		atX[1], atY[1] = int(int8(d[pos+2])), int(int8(d[pos+3]))
		pos += 4
	}
	mq := newMQDecoder(d[pos:])
	var grCtxs [8192]mqContext
	bm, err := decodeJBIG2RefinementMQ(mq, grCtxs[:], w, h, ref, 0, 0, grTemplate, tpgron, atX, atY, maxPixels)
	if err != nil {
		return nil, 0, 0, 0, err
	}
	return bm, xOff, yOff, combOp, nil
}

func decodeJBIG2RefinementMQ(
	mq *mqDecoder,
	ctxs []mqContext,
	w, h int,
	ref *jbig2Bitmap,
	rdx, rdy int,
	grTemplate int,
	tpgron bool,
	atX, atY [2]int,
	maxPixels int64,
) (*jbig2Bitmap, error) {
	bm, err := newJBIG2Bitmap(w, h, 0, maxPixels)
	if err != nil {
		return nil, err
	}
	ltp := 0
	sltpCtx := 0x0008
	if grTemplate == 0 {
		sltpCtx = 0x0010
	}
	for y := 0; y < h; y++ {
		if tpgron {
			ltp ^= mq.decodeBit(&ctxs[sltpCtx])
		}
		for x := 0; x < w; x++ {
			rx, ry := x-rdx, y-rdy
			if tpgron && ltp != 0 {
				rc := ref.get(rx, ry)
				same := true
				for dy := -1; dy <= 1 && same; dy++ {
					for dx := -1; dx <= 1; dx++ {
						if ref.get(rx+dx, ry+dy) != rc {
							same = false
							break
						}
					}
				}
				if same {
					bm.set(x, y, rc)
					continue
				}
			}
			var cx int
			if grTemplate == 0 {
				cx = (bm.get(x+atX[0], y+atY[0]) << 12) |
					(bm.get(x, y-1) << 11) |
					(bm.get(x+1, y-1) << 10) |
					(bm.get(x-1, y) << 9) |
					(ref.get(rx+atX[1], ry+atY[1]) << 8) |
					(ref.get(rx, ry-1) << 7) |
					(ref.get(rx+1, ry-1) << 6) |
					(ref.get(rx-1, ry) << 5) |
					(ref.get(rx, ry) << 4) |
					(ref.get(rx+1, ry) << 3) |
					(ref.get(rx-1, ry+1) << 2) |
					(ref.get(rx, ry+1) << 1) |
					ref.get(rx+1, ry+1)
			} else {
				cx = (bm.get(x-1, y-1) << 9) |
					(bm.get(x, y-1) << 8) |
					(bm.get(x+1, y-1) << 7) |
					(bm.get(x-1, y) << 6) |
					(ref.get(rx, ry-1) << 5) |
					(ref.get(rx-1, ry) << 4) |
					(ref.get(rx, ry) << 3) |
					(ref.get(rx+1, ry) << 2) |
					(ref.get(rx, ry+1) << 1) |
					ref.get(rx+1, ry+1)
			}
			if mq.decodeBit(&ctxs[cx]) != 0 {
				bm.set(x, y, 1)
			}
		}
	}
	return bm, nil
}

func decodeJBIG2SymbolDict(d []byte, inSyms []*jbig2Bitmap, maxPixels int64) ([]*jbig2Bitmap, error) {
	if len(d) < 10 {
		return nil, native.Decline("short JBIG2 Symbol Dictionary header", native.FeatureJBIG2)
	}
	flags := binary.BigEndian.Uint16(d[0:2])
	sdHuff := (flags & 1) != 0
	sdRefAgg := ((flags >> 1) & 1) != 0
	sdTemplate := int((flags >> 10) & 3)
	if sdHuff || sdRefAgg {
		return nil, native.Decline("JBIG2 Huffman/RefAgg Symbol Dictionary unsupported", native.FeatureJBIG2)
	}
	pos := 2
	atLen := 8
	if sdTemplate != 0 {
		atLen = 2
	}
	if pos+atLen+8 > len(d) {
		return nil, native.Decline("truncated JBIG2 Symbol Dictionary header", native.FeatureJBIG2)
	}
	var atX, atY [4]int
	for i := 0; i < atLen/2; i++ {
		atX[i] = int(int8(d[pos+2*i]))
		atY[i] = int(int8(d[pos+2*i+1]))
	}
	pos += atLen

	sdNumExSyms := int(binary.BigEndian.Uint32(d[pos : pos+4]))
	sdNumNewSyms := int(binary.BigEndian.Uint32(d[pos+4 : pos+8]))
	pos += 8
	if sdNumNewSyms < 0 || sdNumNewSyms > 65536 || sdNumExSyms < 0 || sdNumExSyms > 65536 {
		return nil, native.Decline("excessive JBIG2 symbol count", native.FeatureJBIG2)
	}

	mq := newMQDecoder(d[pos:])
	var iadh, iadw, iaex jbig2IntDecoder
	gbCtxs := make([]mqContext, 65536)

	newSyms := make([]*jbig2Bitmap, 0, sdNumNewSyms)
	hcHeight := 0
	for len(newSyms) < sdNumNewSyms {
		dh, oob := iadh.decodeInt(mq)
		if oob {
			break
		}
		hcHeight += dh
		if hcHeight <= 0 || hcHeight > 16384 {
			return nil, native.Decline("invalid JBIG2 symbol height class", native.FeatureJBIG2)
		}
		symWidth := 0
		for len(newSyms) < sdNumNewSyms {
			dw, dwOOB := iadw.decodeInt(mq)
			if dwOOB {
				break
			}
			symWidth += dw
			if symWidth <= 0 || symWidth > 16384 {
				return nil, native.Decline("invalid JBIG2 symbol width", native.FeatureJBIG2)
			}
			symBM, err := decodeJBIG2GenericMQ(mq, gbCtxs, symWidth, hcHeight, sdTemplate, false, atX, atY, maxPixels)
			if err != nil {
				return nil, err
			}
			newSyms = append(newSyms, symBM)
		}
	}

	all := make([]*jbig2Bitmap, 0, len(inSyms)+len(newSyms))
	all = append(all, inSyms...)
	all = append(all, newSyms...)
	if len(all) == 0 || sdNumExSyms == 0 {
		return nil, nil
	}

	// Export flags run-length coded via IAEX (ITU-T T.88 §6.5.10)
	var exported []*jbig2Bitmap
	curEx := false
	idx := 0
	for idx < len(all) {
		runLen, oob := iaex.decodeInt(mq)
		if oob || runLen < 0 {
			break
		}
		end := min(len(all), idx+runLen)
		if curEx {
			exported = append(exported, all[idx:end]...)
		}
		idx = end
		curEx = !curEx
	}
	if len(exported) == 0 && sdNumExSyms == len(all) {
		return all, nil
	}
	return exported, nil
}

func decodeJBIG2TextRegion(d []byte, syms []*jbig2Bitmap, maxPixels int64) (*jbig2Bitmap, int, int, int, error) {
	w, h, xOff, yOff, combOp, ok := parseRegionSegmentInfo(d)
	if !ok || len(d) < 19 {
		return nil, 0, 0, 0, native.Decline("invalid JBIG2 Text Region header", native.FeatureJBIG2)
	}
	sbFlags := binary.BigEndian.Uint16(d[17:19])
	sbHuff := (sbFlags & 1) != 0
	sbRefine := ((sbFlags >> 1) & 1) != 0
	logSBStrips := int((sbFlags >> 2) & 3)
	sbStrips := 1 << logSBStrips
	refCorner := int((sbFlags >> 4) & 3)
	transposed := ((sbFlags >> 6) & 1) != 0
	sbCombOp := int((sbFlags >> 7) & 3)
	sbDefPixel := int((sbFlags >> 9) & 1)
	sbDSOffset := int(int8((sbFlags>>10)&0x1F) << 3 >> 3)
	sbrTemplate := int((sbFlags >> 15) & 1)
	if sbHuff {
		return nil, 0, 0, 0, native.Decline("JBIG2 Huffman Text Region unsupported", native.FeatureJBIG2)
	}
	pos := 19
	var rAtX, rAtY [2]int
	if sbRefine && sbrTemplate == 0 {
		if pos+4 > len(d) {
			return nil, 0, 0, 0, native.Decline("truncated JBIG2 Text Region RAT bytes", native.FeatureJBIG2)
		}
		rAtX[0], rAtY[0] = int(int8(d[pos])), int(int8(d[pos+1]))
		rAtX[1], rAtY[1] = int(int8(d[pos+2])), int(int8(d[pos+3]))
		pos += 4
	}
	if pos+4 > len(d) {
		return nil, 0, 0, 0, native.Decline("truncated JBIG2 SBNUMINSTANCES", native.FeatureJBIG2)
	}
	numInstances := int(binary.BigEndian.Uint32(d[pos : pos+4]))
	pos += 4
	if numInstances < 0 || numInstances > 200_000 || len(syms) == 0 {
		return nil, 0, 0, 0, native.Decline("invalid JBIG2 Text Region instances/symbols", native.FeatureJBIG2)
	}

	bm, err := newJBIG2Bitmap(w, h, sbDefPixel, maxPixels)
	if err != nil {
		return nil, 0, 0, 0, err
	}

	symCodeLen := bits.Len(uint(len(syms) - 1))
	mq := newMQDecoder(d[pos:])
	var iadt, iafs, iads, iait, iari, iardw, iardh, iardx, iardy jbig2IntDecoder
	var iaid *jbig2IAIDDecoder
	if symCodeLen > 0 {
		iaid = newJBIG2IAIDDecoder(symCodeLen)
	}
	var grCtxs [8192]mqContext

	dt0, _ := iadt.decodeInt(mq)
	stripT := -dt0 * sbStrips
	firstS := 0
	nDecoded := 0

	for nDecoded < numInstances {
		dt, _ := iadt.decodeInt(mq)
		stripT += dt * sbStrips

		firstSym := true
		curS := 0
		for nDecoded < numInstances {
			if firstSym {
				dfs, _ := iafs.decodeInt(mq)
				firstS += dfs
				curS = firstS
				firstSym = false
			} else {
				ids, oob := iads.decodeInt(mq)
				if oob {
					break
				}
				curS += ids + sbDSOffset
			}

			curT := 0
			if sbStrips > 1 {
				curT, _ = iait.decodeInt(mq)
			}
			tPos := stripT + curT

			id := 0
			if iaid != nil {
				id = iaid.decode(mq)
			}
			if id < 0 || id >= len(syms) {
				return nil, 0, 0, 0, native.Decline("JBIG2 symbol ID out of range", native.FeatureJBIG2)
			}
			ib := syms[id]
			if sbRefine {
				ri, _ := iari.decodeInt(mq)
				if ri != 0 {
					rdw, _ := iardw.decodeInt(mq)
					rdh, _ := iardh.decodeInt(mq)
					rdx, _ := iardx.decodeInt(mq)
					rdy, _ := iardy.decodeInt(mq)
					ib, err = decodeJBIG2RefinementMQ(mq, grCtxs[:], ib.w+rdw, ib.h+rdh, ib, (rdw>>1)+rdx, (rdh>>1)+rdy, sbrTemplate, false, rAtX, rAtY, maxPixels)
					if err != nil {
						return nil, 0, 0, 0, err
					}
				}
			}

			if !transposed && (refCorner == 2 || refCorner == 3) {
				curS += ib.w - 1
			} else if transposed && (refCorner == 0 || refCorner == 2) {
				curS += ib.h - 1
			}

			sCoord := curS
			var x, y int
			if !transposed {
				switch refCorner {
				case 0: // BOTTOMLEFT
					x, y = sCoord, tPos-ib.h+1
				case 1: // TOPLEFT
					x, y = sCoord, tPos
				case 2: // BOTTOMRIGHT
					x, y = sCoord-ib.w+1, tPos-ib.h+1
				case 3: // TOPRIGHT
					x, y = sCoord-ib.w+1, tPos
				}
			} else {
				switch refCorner {
				case 0:
					x, y = tPos, sCoord-ib.h+1
				case 1:
					x, y = tPos-ib.w+1, sCoord-ib.h+1
				case 2:
					x, y = tPos, sCoord
				case 3:
					x, y = tPos-ib.w+1, sCoord
				}
			}

			bm.combine(ib, x, y, sbCombOp)

			if !transposed && (refCorner == 0 || refCorner == 1) {
				curS += ib.w - 1
			} else if transposed && (refCorner == 1 || refCorner == 3) {
				curS += ib.h - 1
			}
			nDecoded++
		}
	}

	return bm, xOff, yOff, combOp, nil
}

func decodeJBIG2PatternDict(d []byte, maxPixels int64) ([]*jbig2Bitmap, error) {
	if len(d) < 7 {
		return nil, native.Decline("short JBIG2 Pattern Dictionary", native.FeatureJBIG2)
	}
	flags := d[0]
	hdMMR := (flags & 1) != 0
	hdTemplate := int((flags >> 1) & 3)
	hdpw := int(d[1])
	hdph := int(d[2])
	grayMax := int(binary.BigEndian.Uint32(d[3:7]))
	if hdpw <= 0 || hdph <= 0 || grayMax < 0 || grayMax > 4096 {
		return nil, native.Decline("invalid JBIG2 Pattern Dictionary dims", native.FeatureJBIG2)
	}
	totalW := (grayMax + 1) * hdpw
	var coll *jbig2Bitmap
	var err error
	if hdMMR {
		coll, err = decodeJBIG2MMRBitmap(d[7:], totalW, hdph, maxPixels)
	} else {
		atX := [4]int{-hdpw, -3, 2, -2}
		atY := [4]int{0, -1, -2, -2}
		if hdTemplate != 0 {
			atX[0], atY[0] = -hdpw, 0
		}
		mq := newMQDecoder(d[7:])
		ctxs := make([]mqContext, 65536)
		coll, err = decodeJBIG2GenericMQ(mq, ctxs, totalW, hdph, hdTemplate, false, atX, atY, maxPixels)
	}
	if err != nil {
		return nil, err
	}
	pats := make([]*jbig2Bitmap, grayMax+1)
	for i := 0; i <= grayMax; i++ {
		pb, err := newJBIG2Bitmap(hdpw, hdph, 0, maxPixels)
		if err != nil {
			return nil, err
		}
		for y := 0; y < hdph; y++ {
			for x := 0; x < hdpw; x++ {
				pb.set(x, y, coll.get(i*hdpw+x, y))
			}
		}
		pats[i] = pb
	}
	return pats, nil
}

func decodeJBIG2HalftoneRegion(d []byte, pats []*jbig2Bitmap, maxPixels int64) (*jbig2Bitmap, int, int, int, error) {
	w, h, xOff, yOff, combOp, ok := parseRegionSegmentInfo(d)
	if !ok || len(d) < 39 || len(pats) == 0 {
		return nil, 0, 0, 0, native.Decline("invalid JBIG2 Halftone Region", native.FeatureJBIG2)
	}
	flags := d[17]
	hMMR := (flags & 1) != 0
	hTemplate := int((flags >> 1) & 3)
	hEnableSkip := ((flags >> 3) & 1) != 0
	if hEnableSkip {
		return nil, 0, 0, 0, native.Decline("JBIG2 Halftone HSKIP unsupported", native.FeatureJBIG2)
	}
	hCombOp := int((flags >> 4) & 7)
	hDefPix := int((flags >> 7) & 1)
	hgw := int(binary.BigEndian.Uint32(d[18:22]))
	hgh := int(binary.BigEndian.Uint32(d[22:26]))
	hgx := int(int32(binary.BigEndian.Uint32(d[26:30])))
	hgy := int(int32(binary.BigEndian.Uint32(d[30:34])))
	hrx := int(uint16(binary.BigEndian.Uint16(d[34:36])))
	hry := int(uint16(binary.BigEndian.Uint16(d[36:38])))
	if hgw <= 0 || hgh <= 0 || hgw > 1<<20 || hgh > 1<<20 || (maxPixels > 0 && int64(hgw) > maxPixels/int64(hgh)) {
		return nil, 0, 0, 0, native.Decline("invalid JBIG2 Halftone grid dims", native.FeatureJBIG2)
	}

	gsbpp := max(1, bits.Len(uint(len(pats)-1)))
	planes := make([]*jbig2Bitmap, gsbpp)
	pos := 38
	if hMMR {
		return nil, 0, 0, 0, native.Decline("JBIG2 MMR Halftone grid unsupported", native.FeatureJBIG2)
	}
	atX := [4]int{3, -3, 2, -2}
	atY := [4]int{-1, -1, -2, -2}
	if hTemplate >= 2 {
		atX[0] = 2
	}
	mq := newMQDecoder(d[pos:])
	ctxs := make([]mqContext, 65536)
	for j := gsbpp - 1; j >= 0; j-- {
		pl, err := decodeJBIG2GenericMQ(mq, ctxs, hgw, hgh, hTemplate, false, atX, atY, maxPixels)
		if err != nil {
			return nil, 0, 0, 0, err
		}
		if j < gsbpp-1 {
			for gy := 0; gy < hgh; gy++ {
				for gx := 0; gx < hgw; gx++ {
					pl.set(gx, gy, pl.get(gx, gy)^planes[j+1].get(gx, gy))
				}
			}
		}
		planes[j] = pl
	}

	bm, err := newJBIG2Bitmap(w, h, hDefPix, maxPixels)
	if err != nil {
		return nil, 0, 0, 0, err
	}
	for mg := 0; mg < hgh; mg++ {
		for ng := 0; ng < hgw; ng++ {
			gi := 0
			for j := 0; j < gsbpp; j++ {
				gi |= planes[j].get(ng, mg) << j
			}
			if gi >= len(pats) {
				gi = len(pats) - 1
			}
			px := (hgx + mg*hry + ng*hrx) >> 8
			py := (hgy + mg*hrx - ng*hry) >> 8
			bm.combine(pats[gi], px, py, hCombOp)
		}
	}
	return bm, xOff, yOff, combOp, nil
}
