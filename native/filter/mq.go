// Copyright (c) 2026 Neomantra Corp
// SPDX-License-Identifier: MIT

package filter

// mqStateEntry is one row of the 47-state probability estimation table shared
// by ITU-T T.88 (JBIG2, Annex E) and ISO/IEC 15444-1 (JPEG 2000, Annex C).
type mqStateEntry struct {
	qe     uint32
	nmps   uint8
	nlps   uint8
	swFlag uint8
}

var mqTable = [47]mqStateEntry{
	{0x5601, 1, 1, 1},
	{0x3401, 2, 6, 0},
	{0x1801, 3, 9, 0},
	{0x0AC1, 4, 12, 0},
	{0x0521, 5, 29, 0},
	{0x0221, 38, 33, 0},
	{0x5601, 7, 6, 1},
	{0x5401, 8, 14, 0},
	{0x4801, 9, 14, 0},
	{0x3801, 10, 14, 0},
	{0x3001, 11, 17, 0},
	{0x2401, 12, 18, 0},
	{0x1C01, 13, 20, 0},
	{0x1601, 29, 21, 0},
	{0x5601, 15, 14, 1},
	{0x5401, 16, 14, 0},
	{0x5101, 17, 15, 0},
	{0x4801, 18, 16, 0},
	{0x3801, 19, 17, 0},
	{0x3401, 20, 18, 0},
	{0x3001, 21, 19, 0},
	{0x2801, 22, 19, 0},
	{0x2401, 23, 20, 0},
	{0x2201, 24, 21, 0},
	{0x1C01, 25, 22, 0},
	{0x1801, 26, 23, 0},
	{0x1601, 27, 24, 0},
	{0x1401, 28, 25, 0},
	{0x1201, 29, 26, 0},
	{0x1101, 30, 27, 0},
	{0x0AC1, 31, 28, 0},
	{0x09C1, 32, 29, 0},
	{0x08A1, 33, 30, 0},
	{0x0521, 34, 31, 0},
	{0x0441, 35, 32, 0},
	{0x02A1, 36, 33, 0},
	{0x0221, 37, 34, 0},
	{0x0141, 38, 35, 0},
	{0x0111, 39, 36, 0},
	{0x0085, 40, 37, 0},
	{0x0049, 41, 38, 0},
	{0x0025, 42, 39, 0},
	{0x0015, 43, 40, 0},
	{0x0009, 44, 41, 0},
	{0x0005, 45, 42, 0},
	{0x0001, 45, 43, 0},
	{0x5601, 46, 46, 0}, // 46: UNIFORM context state
}

// mqContext holds a single adaptive context state (index 0..46 + MPS bit 0/1).
type mqContext struct {
	index uint8
	mps   uint8
}

// mqDecoder implements the ISO/IEC 15444-1 Annex C / ITU-T T.88 Annex E
// arithmetic decoder (`INITDEC`, `DECODE`, `BYTEIN`).
type mqDecoder struct {
	data []byte
	bp   int
	a    uint32
	c    uint32
	ct   uint32
}

func newMQDecoder(src []byte) *mqDecoder {
	d := &mqDecoder{
		data: src,
		a:    0x8000,
	}
	b0 := d.getByte(0)
	d.c = uint32(b0) << 16
	d.byteIn()
	d.c <<= 7
	d.ct -= 7
	return d
}

func (d *mqDecoder) getByte(idx int) byte {
	if idx < 0 || idx >= len(d.data) {
		return 0xFF
	}
	return d.data[idx]
}

func (d *mqDecoder) byteIn() {
	b := d.getByte(d.bp)
	if b == 0xFF {
		b1 := d.getByte(d.bp + 1)
		if b1 > 0x8F {
			d.c += 0xFF00
			d.ct = 8
		} else {
			d.bp++
			d.c += uint32(b1) << 9
			d.ct = 7
		}
	} else {
		d.bp++
		bNext := d.getByte(d.bp)
		d.c += uint32(bNext) << 8
		d.ct = 8
	}
}

func (d *mqDecoder) decodeBit(cx *mqContext) int {
	st := mqTable[cx.index]
	d.a -= st.qe
	chigh := d.c >> 16
	if chigh >= st.qe {
		d.c -= st.qe << 16
		if (d.a & 0x8000) != 0 {
			return int(cx.mps)
		}
		var bit uint8
		if d.a < st.qe {
			bit = 1 - cx.mps
			if st.swFlag != 0 {
				cx.mps = 1 - cx.mps
			}
			cx.index = st.nlps
		} else {
			bit = cx.mps
			cx.index = st.nmps
		}
		d.renorm()
		return int(bit)
	}

	var bit uint8
	if d.a < st.qe {
		bit = cx.mps
		cx.index = st.nmps
	} else {
		bit = 1 - cx.mps
		if st.swFlag != 0 {
			cx.mps = 1 - cx.mps
		}
		cx.index = st.nlps
	}
	d.a = st.qe
	d.renorm()
	return int(bit)
}

func (d *mqDecoder) renorm() {
	for (d.a & 0x8000) == 0 {
		if d.ct == 0 {
			d.byteIn()
		}
		d.a <<= 1
		d.c <<= 1
		d.ct--
	}
}

// MQEncoder implements the matching ISO/IEC 15444-1 Annex C / ITU-T T.88 Annex E
// arithmetic encoder (used by deterministic conformance fixture generation and
// round-trip unit tests).
type MQEncoder struct {
	buf   []byte
	bp    int
	a     uint32
	c     uint32
	ct    uint32
	ctxs  []mqContext
}

// NewMQEncoder constructs an MQ arithmetic encoder with numContexts contexts.
func NewMQEncoder(numContexts int) *MQEncoder {
	if numContexts < 1 {
		numContexts = 1
	}
	return &MQEncoder{
		buf:  []byte{0}, // Sentinel byte at index 0 for carry propagation
		bp:   0,
		a:    0x8000,
		c:    0,
		ct:   12,
		ctxs: make([]mqContext, numContexts),
	}
}

// SetContextState initializes context cx to table state idx and mps (0 or 1).
func (e *MQEncoder) SetContextState(cx int, idx uint8, mps uint8) {
	if cx >= 0 && cx < len(e.ctxs) {
		e.ctxs[cx] = mqContext{index: idx, mps: mps & 1}
	}
}

// EncodeBit encodes symbol bit (0 or 1) under context index cx.
func (e *MQEncoder) EncodeBit(cx int, bit int) {
	c := &e.ctxs[cx]
	st := mqTable[c.index]
	b := uint8(bit & 1)
	e.a -= st.qe
	if b == c.mps {
		if (e.a & 0x8000) == 0 {
			if e.a < st.qe {
				e.a = st.qe
			} else {
				e.c += st.qe
			}
			c.index = st.nmps
			e.renorm()
		} else {
			e.c += st.qe
		}
	} else {
		if e.a < st.qe {
			e.c += st.qe
		} else {
			e.a = st.qe
		}
		if st.swFlag != 0 {
			c.mps = 1 - c.mps
		}
		c.index = st.nlps
		e.renorm()
	}
}

func (e *MQEncoder) renorm() {
	for (e.a & 0x8000) == 0 {
		e.a <<= 1
		e.c <<= 1
		e.ct--
		if e.ct == 0 {
			e.byteOut()
		}
	}
}

func (e *MQEncoder) byteOut() {
	if e.buf[e.bp] == 0xFF {
		e.buf = append(e.buf, byte(e.c>>20))
		e.bp++
		e.c &= 0xFFFFF
		e.ct = 7
		return
	}
	if (e.c & 0x8000000) == 0 {
		e.buf = append(e.buf, byte(e.c>>19))
		e.bp++
		e.c &= 0x7FFFF
		e.ct = 8
		return
	}
	e.buf[e.bp]++
	if e.buf[e.bp] == 0xFF {
		e.c &= 0x7FFFFFF
		e.buf = append(e.buf, byte(e.c>>20))
		e.bp++
		e.c &= 0xFFFFF
		e.ct = 7
	} else {
		e.buf = append(e.buf, byte(e.c>>19))
		e.bp++
		e.c &= 0x7FFFF
		e.ct = 8
	}
}

// Flush terminates the MQ arithmetic bitstream per ISO/IEC 15444-1 Figure C.10.
func (e *MQEncoder) Flush() []byte {
	tempC := e.c + e.a
	e.c |= 0xFFFF
	if e.c >= tempC {
		e.c -= 0x8000
	}
	e.c <<= e.ct
	e.byteOut()
	e.c <<= e.ct
	e.byteOut()
	end := e.bp + 1
	if e.buf[e.bp] == 0xFF {
		end = e.bp
	}
	if end <= 1 {
		return []byte{0x00}
	}
	out := make([]byte, end-1)
	copy(out, e.buf[1:end])
	return out
}
