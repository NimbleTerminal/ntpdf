// Copyright (c) 2026 Neomantra Corp
// SPDX-License-Identifier: MIT

package filter

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sync"
)

type ccittCodeSpec struct {
	bits string
	run  int16
}

type ccittLookupTable struct {
	maxBits int
	runs    []int16
	lengths []uint8
}

const (
	ccittModePass  int16 = 100
	ccittModeHoriz int16 = 101
)

var (
	errFaxRTC          = errors.New("CCITT return to control")
	errInvalidHuffman  = errors.New("native/filter CCITTFaxDecode: invalid CCITT Huffman code")
	errRunExceedsWidth = errors.New("native/filter CCITTFaxDecode: Group 3 1D run exceeds row width")
	ccittTablesOnce    sync.Once
	ccittWhiteTable    ccittLookupTable
	ccittBlackTable    ccittLookupTable
	ccitt2DTable       ccittLookupTable
)

var ccittWhiteSpecs = []ccittCodeSpec{
	// Terminating codes (0..63)
	{"00110101", 0}, {"000111", 1}, {"0111", 2}, {"1000", 3},
	{"1011", 4}, {"1100", 5}, {"1110", 6}, {"1111", 7},
	{"10011", 8}, {"10100", 9}, {"00111", 10}, {"01000", 11},
	{"001000", 12}, {"000011", 13}, {"110100", 14}, {"110101", 15},
	{"101010", 16}, {"101011", 17}, {"0100111", 18}, {"0001100", 19},
	{"0001000", 20}, {"0010111", 21}, {"0000011", 22}, {"0000100", 23},
	{"0101000", 24}, {"0101011", 25}, {"0010011", 26}, {"0100100", 27},
	{"0011000", 28}, {"00000010", 29}, {"00000011", 30}, {"00011010", 31},
	{"00011011", 32}, {"00010010", 33}, {"00010011", 34}, {"00010100", 35},
	{"00010101", 36}, {"00010110", 37}, {"00010111", 38}, {"00101000", 39},
	{"00101001", 40}, {"00101010", 41}, {"00101011", 42}, {"00101100", 43},
	{"00101101", 44}, {"00000100", 45}, {"00000101", 46}, {"00001010", 47},
	{"00001011", 48}, {"01010010", 49}, {"01010011", 50}, {"01010100", 51},
	{"01010101", 52}, {"00100100", 53}, {"00100101", 54}, {"01011000", 55},
	{"01011001", 56}, {"01011010", 57}, {"01011011", 58}, {"01001010", 59},
	{"01001011", 60}, {"00110010", 61}, {"00110011", 62}, {"00110100", 63},
	// Make-up codes (64..1728)
	{"11011", 64}, {"10010", 128}, {"010111", 192}, {"0110111", 256},
	{"00110110", 320}, {"00110111", 384}, {"01100100", 448}, {"01100101", 512},
	{"01101000", 576}, {"01100111", 640}, {"011001100", 704}, {"011001101", 768},
	{"011010010", 832}, {"011010011", 896}, {"011010100", 960}, {"011010101", 1024},
	{"011010110", 1088}, {"011010111", 1152}, {"011011000", 1216}, {"011011001", 1280},
	{"011011010", 1344}, {"011011011", 1408}, {"010011000", 1472}, {"010011001", 1536},
	{"010011010", 1600}, {"011000", 1664}, {"010011011", 1728},
}

var ccittBlackSpecs = []ccittCodeSpec{
	// Terminating codes (0..63)
	{"0000110111", 0}, {"010", 1}, {"11", 2}, {"10", 3},
	{"011", 4}, {"0011", 5}, {"0010", 6}, {"00011", 7},
	{"000101", 8}, {"000100", 9}, {"0000100", 10}, {"0000101", 11},
	{"0000111", 12}, {"00000100", 13}, {"00000111", 14}, {"000011000", 15},
	{"0000010111", 16}, {"0000011000", 17}, {"0000001000", 18}, {"00001100111", 19},
	{"00001101000", 20}, {"00001101100", 21}, {"00000110111", 22}, {"00000101000", 23},
	{"00000010111", 24}, {"00000011000", 25}, {"000011001010", 26}, {"000011001011", 27},
	{"000011001100", 28}, {"000011001101", 29}, {"000001101000", 30}, {"000001101001", 31},
	{"000001101010", 32}, {"000001101011", 33}, {"000011010010", 34}, {"000011010011", 35},
	{"000011010100", 36}, {"000011010101", 37}, {"000011010110", 38}, {"000011010111", 39},
	{"000001101100", 40}, {"000001101101", 41}, {"000011011010", 42}, {"000011011011", 43},
	{"000001010100", 44}, {"000001010101", 45}, {"000001010110", 46}, {"000001010111", 47},
	{"000001100100", 48}, {"000001100101", 49}, {"000001010010", 50}, {"000001010011", 51},
	{"000000100100", 52}, {"000000110111", 53}, {"000000111000", 54}, {"000000100111", 55},
	{"000000101000", 56}, {"000001011000", 57}, {"000001011001", 58}, {"000000101011", 59},
	{"000000101100", 60}, {"000001011010", 61}, {"000001100110", 62}, {"000001100111", 63},
	// Make-up codes (64..1728)
	{"0000001111", 64}, {"000011001000", 128}, {"000011001001", 192}, {"000001011011", 256},
	{"000000110011", 320}, {"000000110100", 384}, {"000000110101", 448}, {"0000001101100", 512},
	{"0000001101101", 576}, {"0000001001010", 640}, {"0000001001011", 704}, {"0000001001100", 768},
	{"0000001001101", 832}, {"0000001110010", 896}, {"0000001110011", 960}, {"0000001110100", 1024},
	{"0000001110101", 1088}, {"0000001110110", 1152}, {"0000001110111", 1216}, {"0000001010010", 1280},
	{"0000001010011", 1344}, {"0000001010100", 1408}, {"0000001010101", 1472}, {"0000001011010", 1536},
	{"0000001011011", 1600}, {"0000001100100", 1664}, {"0000001100101", 1728},
}

var ccittExtendedSpecs = []ccittCodeSpec{
	{"00000001000", 1792}, {"00000001100", 1856}, {"00000001101", 1920},
	{"000000010010", 1984}, {"000000010011", 2048}, {"000000010100", 2112},
	{"000000010101", 2176}, {"000000010110", 2240}, {"000000010111", 2304},
	{"000000011100", 2368}, {"000000011101", 2432}, {"000000011110", 2496},
	{"000000011111", 2560},
}

// ITU-T Rec. T.4 §4.2.1.3.2 two-dimensional code table (max 7 bits).
// Vertical modes store their signed offset (-3..+3) directly.
var ccitt2DSpecs = []ccittCodeSpec{
	{"0001", ccittModePass},
	{"001", ccittModeHoriz},
	{"1", 0},
	{"011", 1},
	{"000011", 2},
	{"0000011", 3},
	{"010", -1},
	{"000010", -2},
	{"0000010", -3},
}

func buildCCITTLookup(maxBits int, groups ...[]ccittCodeSpec) ccittLookupTable {
	size := 1 << maxBits
	runs := make([]int16, size)
	for i := range runs {
		runs[i] = -1
	}
	lengths := make([]uint8, size)
	for _, grp := range groups {
		for _, sp := range grp {
			code := 0
			for i := 0; i < len(sp.bits); i++ {
				code = (code << 1) | int(sp.bits[i]-'0')
			}
			shift := maxBits - len(sp.bits)
			base := code << shift
			span := 1 << shift
			for idx := base; idx < base+span; idx++ {
				if lengths[idx] != 0 {
					panic(fmt.Sprintf("native/filter: overlapping T.4 Huffman prefix for %s (run=%d)", sp.bits, sp.run))
				}
				runs[idx] = sp.run
				lengths[idx] = uint8(len(sp.bits))
			}
		}
	}
	return ccittLookupTable{maxBits: maxBits, runs: runs, lengths: lengths}
}

func initCCITTTables() {
	ccittTablesOnce.Do(func() {
		ccittWhiteTable = buildCCITTLookup(12, ccittWhiteSpecs, ccittExtendedSpecs)
		ccittBlackTable = buildCCITTLookup(13, ccittBlackSpecs, ccittExtendedSpecs)
		ccitt2DTable = buildCCITTLookup(7, ccitt2DSpecs)
	})
}

// ccittBitReader reads single bytes on demand without buffered read-ahead past
// the bits needed to resolve the next codeword or end-of-block marker. Any
// non-EOF error returned alongside a byte by src.Read is recorded by index on
// pending and surfaced in O(1) once that buffered byte is consumed.
type ccittBitReader struct {
	src           io.Reader
	pending       []byte
	bits          uint32
	n             uint
	stickyErr     error
	pendingErr    error
	pendingErrIdx int
	activeErr     error
}

func (br *ccittBitReader) pullFromSource() (byte, bool, error) {
	if br.stickyErr != nil {
		return 0, false, br.stickyErr
	}
	var one [1]byte
	for {
		n, err := br.src.Read(one[:])
		if n == 1 {
			if err != nil {
				br.stickyErr = io.EOF
			}
			return one[0], true, err
		}
		if err != nil {
			br.stickyErr = err
			return 0, false, err
		}
	}
}

func (br *ccittBitReader) readOneByte() (byte, error) {
	if len(br.pending) > 0 {
		b := br.pending[0]
		br.pending = br.pending[1:]
		if br.pendingErr != nil {
			if br.pendingErrIdx == 0 {
				if br.activeErr == nil {
					br.activeErr = br.pendingErr
				}
				br.pendingErr = nil
			} else {
				br.pendingErrIdx--
			}
		}
		return b, nil
	}
	if br.activeErr != nil {
		return 0, br.activeErr
	}
	b, hasByte, err := br.pullFromSource()
	if hasByte {
		if err != nil && err != io.EOF {
			br.activeErr = err
		}
		return b, nil
	}
	return 0, err
}

func (br *ccittBitReader) readBit() (uint32, error) {
	if br.n == 0 {
		b, err := br.readOneByte()
		if err != nil {
			return 0, err
		}
		br.bits = uint32(b)
		br.n = 8
	}
	br.n--
	return (br.bits >> br.n) & 1, nil
}

func (br *ccittBitReader) atZeroPaddedEOF() (bool, error) {
	if br.n > 0 && (br.bits&((1<<br.n)-1)) != 0 {
		return false, nil
	}
	if len(br.pending) == 0 && br.activeErr != nil {
		return false, br.activeErr
	}
	c := newCCITTPeekCursor(br)
	_, err := c.nextByteMode(false)
	if err == io.EOF {
		if br.pendingErr != nil {
			return false, br.pendingErr
		}
		return true, nil
	}
	if err != nil {
		return false, err
	}
	return false, nil
}

func (br *ccittBitReader) tryConsumeOneEOL() (bool, error) {
	c := newCCITTPeekCursor(br)
	ok, err := c.tryConsumeOneEOL(false)
	if err != nil {
		return false, err
	}
	if ok {
		c.commit()
	}
	return ok, nil
}

func (br *ccittBitReader) consumeEOLs() (int, error) {
	for count := 0; count < 6; count++ {
		ok, err := br.tryConsumeOneEOL()
		if err != nil || !ok {
			return count, err
		}
	}
	return 6, nil
}

// decodeCode consumes one prefix-free Huffman/2D codeword directly from br
// without buffering the scanline in br.pending.
func (br *ccittBitReader) decodeCode(tbl ccittLookupTable) (int, error) {
	maxB := uint(tbl.maxBits)
	for {
		if br.n > 0 {
			var idx uint32
			if br.n >= maxB {
				idx = (br.bits >> (br.n - maxB)) & ((1 << maxB) - 1)
			} else {
				idx = (br.bits & ((1 << br.n) - 1)) << (maxB - br.n)
			}
			length := uint(tbl.lengths[idx])
			if length > 0 && length <= br.n {
				br.n -= length
				return int(tbl.runs[idx]), nil
			}
			if br.n >= maxB {
				return 0, errInvalidHuffman
			}
		}
		b, err := br.readOneByte()
		if err == io.EOF {
			return 0, io.ErrUnexpectedEOF
		}
		if err != nil {
			return 0, err
		}
		br.bits = br.bits<<8 | uint32(b)
		br.n += 8
	}
}

func (br *ccittBitReader) decodeRun1D(ctx context.Context, white bool, maxRun int) (int, error) {
	table := ccittBlackTable
	if white {
		table = ccittWhiteTable
	}
	total := 0
	for steps := 0; ; steps++ {
		if steps > 0 && steps%256 == 0 && ctx != nil {
			if err := ctx.Err(); err != nil {
				return 0, err
			}
		}
		run, err := br.decodeCode(table)
		if err != nil {
			return 0, err
		}
		if run > maxRun-total {
			return 0, errRunExceedsWidth
		}
		total += run
		if run < 64 {
			return total, nil
		}
	}
}

func (br *ccittBitReader) decodeRow1D(ctx context.Context, row []byte, p Params) error {
	clear(row)
	x, white := 0, true
	for runs := 0; x < p.Columns; runs++ {
		if runs%256 == 0 && ctx != nil {
			if err := ctx.Err(); err != nil {
				return err
			}
		}
		run, err := br.decodeRun1D(ctx, white, p.Columns-x)
		if err != nil {
			return err
		}
		if run > 0 && white != p.BlackIs1 {
			setBitSpanMSB(row, x, run)
		}
		x += run
		white = !white
	}
	return nil
}

func (br *ccittBitReader) decodeRow2D(ctx context.Context, row, refRow []byte, p Params) error {
	clear(row)
	cols := p.Columns
	a0 := -1
	white := true
	for steps := 0; a0 < cols; steps++ {
		if steps%256 == 0 && ctx != nil {
			if err := ctx.Err(); err != nil {
				return err
			}
		}
		mode, err := br.decodeCode(ccitt2DTable)
		if err != nil {
			return err
		}
		startX := max(a0, 0)
		switch int16(mode) {
		case ccittModePass:
			_, b2 := findRefChanges(refRow, cols, a0, white, p.BlackIs1)
			if b2 > startX && white != p.BlackIs1 {
				setBitSpanMSB(row, startX, b2-startX)
			}
			a0 = b2

		case ccittModeHoriz:
			m1, err := br.decodeRun1D(ctx, white, cols-startX)
			if err != nil {
				return err
			}
			a1 := startX + m1
			if m1 > 0 && white != p.BlackIs1 {
				setBitSpanMSB(row, startX, m1)
			}
			m2, err := br.decodeRun1D(ctx, !white, cols-a1)
			if err != nil {
				return err
			}
			a2 := a1 + m2
			if a2 <= startX {
				return errors.New("native/filter CCITTFaxDecode: zero-length Horizontal mode run")
			}
			if m2 > 0 && (!white) != p.BlackIs1 {
				setBitSpanMSB(row, a1, m2)
			}
			a0 = a2

		default:
			b1, _ := findRefChanges(refRow, cols, a0, white, p.BlackIs1)
			a1 := b1 + mode
			if a1 <= a0 || a1 > cols {
				return errors.New("native/filter CCITTFaxDecode: Group 3 2D vertical offset out of bounds")
			}
			if a1 > startX && white != p.BlackIs1 {
				setBitSpanMSB(row, startX, a1-startX)
			}
			a0 = a1
			white = !white
		}
	}
	return nil
}

// ccittPeekCursor performs speculative lookahead for EOL, RTC, and EOFB markers
// without mutating br unless commit is called.
type ccittPeekCursor struct {
	br   *ccittBitReader
	idx  int
	bits uint32
	n    uint
}

func newCCITTPeekCursor(br *ccittBitReader) ccittPeekCursor {
	return ccittPeekCursor{
		br:   br,
		bits: br.bits,
		n:    br.n,
	}
}

func (c *ccittPeekCursor) nextByteMode(bufferedOnly bool) (byte, error) {
	if c.idx < len(c.br.pending) {
		b := c.br.pending[c.idx]
		c.idx++
		return b, nil
	}
	if bufferedOnly {
		return 0, io.EOF
	}
	// Cap speculative lookahead (covers max-width striped rows plus 6 filled EOLs).
	if len(c.br.pending) >= 262144 {
		return 0, errors.New("native/filter CCITTFaxDecode: excessive fill zero bits")
	}
	b, hasByte, err := c.br.pullFromSource()
	if !hasByte {
		return 0, err
	}
	idx := len(c.br.pending)
	c.br.pending = append(c.br.pending, b)
	if err != nil && err != io.EOF && c.br.pendingErr == nil {
		c.br.pendingErr = err
		c.br.pendingErrIdx = idx
	}
	c.idx++
	return b, nil
}

func (c *ccittPeekCursor) readBitMode(bufferedOnly bool) (uint32, error) {
	if c.n == 0 {
		b, err := c.nextByteMode(bufferedOnly)
		if err != nil {
			return 0, err
		}
		c.bits = uint32(b)
		c.n = 8
	}
	c.n--
	return (c.bits >> c.n) & 1, nil
}

// tryConsumeOneEOL checks whether upcoming bits start with >= 11 zero bits
// followed by a 1 bit, pulling one byte at a time only while all buffered bits
// remain zero.
func (c *ccittPeekCursor) tryConsumeOneEOL(bufferedOnly bool) (bool, error) {
	zeros := 0
	for {
		if c.n == 0 {
			b, err := c.nextByteMode(bufferedOnly)
			if err == io.EOF {
				if !bufferedOnly && zeros >= 12 {
					return false, io.ErrUnexpectedEOF
				}
				return false, nil
			}
			if err != nil {
				return false, err
			}
			c.bits = uint32(b)
			c.n = 8
		}
		top := (c.bits >> (c.n - 1)) & 1
		if top == 1 {
			if zeros < 11 {
				return false, nil
			}
			c.n--
			return true, nil
		}
		zeros++
		if zeros > 65536 {
			return false, errors.New("native/filter CCITTFaxDecode: excessive fill zero bits")
		}
		c.n--
	}
}

func (c *ccittPeekCursor) decodeCodeMode(tbl ccittLookupTable, bufferedOnly bool) (int, error) {
	maxB := uint(tbl.maxBits)
	for {
		if c.n > 0 {
			var idx uint32
			if c.n >= maxB {
				idx = (c.bits >> (c.n - maxB)) & ((1 << maxB) - 1)
			} else {
				idx = (c.bits & ((1 << c.n) - 1)) << (maxB - c.n)
			}
			length := uint(tbl.lengths[idx])
			if length > 0 && length <= c.n {
				c.n -= length
				return int(tbl.runs[idx]), nil
			}
			if c.n >= maxB {
				return 0, errInvalidHuffman
			}
		}
		b, err := c.nextByteMode(bufferedOnly)
		if err == io.EOF {
			return 0, io.ErrUnexpectedEOF
		}
		if err != nil {
			return 0, err
		}
		c.bits = c.bits<<8 | uint32(b)
		c.n += 8
	}
}

func (c *ccittPeekCursor) commit() {
	if c.idx > 0 {
		if c.br.pendingErr != nil {
			if c.idx > c.br.pendingErrIdx {
				if c.br.activeErr == nil {
					c.br.activeErr = c.br.pendingErr
				}
				c.br.pendingErr = nil
			} else {
				c.br.pendingErrIdx -= c.idx
			}
		}
		c.br.pending = c.br.pending[c.idx:]
	}
	c.br.bits = c.bits
	c.br.n = c.n
}

// matchControlBlock advances c across a complete Group 3 RTC (six EOLs, tagged
// or untagged) or Group 4 EOFB (two EOLs), reading strictly up to the marker's
// final bit.
func (c *ccittPeekCursor) matchControlBlock(k int) (bool, error) {
	first, err := c.tryConsumeOneEOL(false)
	if err != nil {
		if errors.Is(err, io.ErrUnexpectedEOF) {
			return false, nil
		}
		return false, err
	}
	if !first {
		return false, nil
	}

	if k < 0 {
		second, err := c.tryConsumeOneEOL(false)
		if err != nil {
			if errors.Is(err, io.ErrUnexpectedEOF) {
				return false, nil
			}
			return false, err
		}
		return second, nil
	}

	if k == 0 {
		for markers := 1; markers < 6; markers++ {
			next, err := c.tryConsumeOneEOL(false)
			if err != nil {
				if errors.Is(err, io.ErrUnexpectedEOF) {
					return false, nil
				}
				return false, err
			}
			if !next {
				return false, nil
			}
		}
		return true, nil
	}

	sawTag := false
	for markers := 1; markers < 6; markers++ {
		next, err := c.tryConsumeOneEOL(false)
		if err != nil {
			if errors.Is(err, io.ErrUnexpectedEOF) {
				return false, nil
			}
			return false, err
		}
		if next {
			continue
		}
		if _, err := c.readBitMode(false); err != nil {
			if err == io.EOF {
				return false, nil
			}
			return false, err
		}
		sawTag = true
		next, err = c.tryConsumeOneEOL(false)
		if err != nil {
			if errors.Is(err, io.ErrUnexpectedEOF) {
				return false, nil
			}
			return false, err
		}
		if !next {
			return false, nil
		}
	}
	if sawTag {
		if _, err := c.readBitMode(false); err != nil && err != io.EOF {
			return false, err
		}
	}
	return true, nil
}

// countBufferedEOLs counts how many consecutive EOL markers (tagged or untagged
// when k > 0) sit within the already-buffered bytes of br.pending, never
// reading from br.src.
func (c *ccittPeekCursor) countBufferedEOLs(k int) int {
	first, err := c.tryConsumeOneEOL(true)
	if err != nil || !first {
		return 0
	}
	count := 1
	if k == 0 {
		for count < 6 {
			next, err := c.tryConsumeOneEOL(true)
			if err != nil || !next {
				break
			}
			count++
		}
		return count
	}
	for count < 6 {
		next, err := c.tryConsumeOneEOL(true)
		if err == nil && next {
			count++
			continue
		}
		if _, err := c.readBitMode(true); err != nil {
			break
		}
		next, err = c.tryConsumeOneEOL(true)
		if err != nil || !next {
			break
		}
		count++
	}
	return count
}

func (c *ccittPeekCursor) decodeRun1DMode(ctx context.Context, white bool, maxRun int, bufferedOnly bool) (int, error) {
	table := ccittBlackTable
	if white {
		table = ccittWhiteTable
	}
	total := 0
	for steps := 0; ; steps++ {
		if steps > 0 && steps%256 == 0 && ctx != nil {
			if err := ctx.Err(); err != nil {
				return 0, err
			}
		}
		run, err := c.decodeCodeMode(table, bufferedOnly)
		if err != nil {
			return 0, err
		}
		if run > maxRun-total {
			return 0, errRunExceedsWidth
		}
		total += run
		if run < 64 {
			return total, nil
		}
	}
}

func (c *ccittPeekCursor) decodeRow1DMode(ctx context.Context, p Params, bufferedOnly bool) error {
	x, white := 0, true
	for runs := 0; x < p.Columns; runs++ {
		if runs%256 == 0 && ctx != nil {
			if err := ctx.Err(); err != nil {
				return err
			}
		}
		run, err := c.decodeRun1DMode(ctx, white, p.Columns-x, bufferedOnly)
		if err != nil {
			return err
		}
		x += run
		white = !white
	}
	return nil
}

func (c *ccittPeekCursor) decodeRow2DBuffered(ctx context.Context, refRow []byte, p Params) error {
	cols := p.Columns
	a0 := -1
	white := true
	for steps := 0; a0 < cols; steps++ {
		if steps%256 == 0 && ctx != nil {
			if err := ctx.Err(); err != nil {
				return err
			}
		}
		mode, err := c.decodeCodeMode(ccitt2DTable, true)
		if err != nil {
			return err
		}
		startX := max(a0, 0)
		switch int16(mode) {
		case ccittModePass:
			_, b2 := findRefChanges(refRow, cols, a0, white, p.BlackIs1)
			a0 = b2
		case ccittModeHoriz:
			m1, err := c.decodeRun1DMode(ctx, white, cols-startX, true)
			if err != nil {
				return err
			}
			a1 := startX + m1
			m2, err := c.decodeRun1DMode(ctx, !white, cols-a1, true)
			if err != nil {
				return err
			}
			a2 := a1 + m2
			if a2 <= startX {
				return errors.New("native/filter CCITTFaxDecode: zero-length Horizontal mode run")
			}
			a0 = a2
		default:
			b1, _ := findRefChanges(refRow, cols, a0, white, p.BlackIs1)
			a1 := b1 + mode
			if a1 <= a0 || a1 > cols {
				return errors.New("native/filter CCITTFaxDecode: Group 3 2D vertical offset out of bounds")
			}
			a0 = a1
			white = !white
		}
	}
	return nil
}

func refPixelWhite(refRow []byte, x int, blackIs1 bool) bool {
	bit := (refRow[x>>3] >> uint(7-(x&7))) & 1
	if blackIs1 {
		return bit == 0
	}
	return bit == 1
}

// findRefChanges locates b1 (the first changing element on refRow strictly to
// the right of a0 with color !white) and b2 (the next changing element to the
// right of b1), returning cols when no changing element exists (ITU-T T.4 §4.2.1.3.1).
func findRefChanges(refRow []byte, cols, a0 int, white, blackIs1 bool) (int, int) {
	prevW := true
	if a0 >= 0 {
		prevW = refPixelWhite(refRow, a0, blackIs1)
	}
	b1 := cols
	for x := a0 + 1; x < cols; x++ {
		curW := refPixelWhite(refRow, x, blackIs1)
		if curW != prevW && curW != white {
			b1 = x
			prevW = curW
			break
		}
		prevW = curW
	}
	if b1 == cols {
		return cols, cols
	}
	for x := b1 + 1; x < cols; x++ {
		curW := refPixelWhite(refRow, x, blackIs1)
		if curW != prevW {
			return b1, x
		}
	}
	return b1, cols
}

func (c *ccittPeekCursor) decodeAlignedCandidateRow(ctx context.Context, p Params, refRow []byte) error {
	if p.K == 0 {
		return c.decodeRow1DMode(ctx, p, true)
	}
	tag, err := c.readBitMode(true)
	if err != nil {
		return err
	}
	if tag == 1 {
		return c.decodeRow1DMode(ctx, p, true)
	}
	return c.decodeRow2DBuffered(ctx, refRow, p)
}

func (c *ccittPeekCursor) canStartValidRowBuffered(p Params) bool {
	if p.K == 0 {
		_, err := c.decodeCodeMode(ccittWhiteTable, true)
		return err == nil
	}
	tag, err := c.readBitMode(true)
	if err != nil {
		return false
	}
	if tag == 1 {
		_, err = c.decodeCodeMode(ccittWhiteTable, true)
		return err == nil
	}
	_, err = c.decodeCodeMode(ccitt2DTable, true)
	return err == nil
}

// hasAlignedRowBeforeRTC checks whether skipping pad bits to the byte boundary
// yields a complete scanline followed by a 6-EOL RTC or a valid next row
// codeword. On unbounded streams it stays strictly within br.pending; when
// BoundedStream is set it resolves the K > 0, pad == 5 prefix overlap by
// checking for the 6th EOL.
func (d *ccittDecoder) hasAlignedRowBeforeRTC(ctx context.Context, pad uint) (bool, error) {
	probe := newCCITTPeekCursor(&d.br)
	probe.n -= pad
	if err := probe.decodeAlignedCandidateRow(ctx, d.p, d.refRow); err != nil {
		return false, nil
	}
	if pad2 := probe.n % 8; pad2 > 0 {
		probe.n -= pad2
	}
	rtcProbe := probe
	markers := rtcProbe.countBufferedEOLs(d.p.K)
	if markers == 6 {
		return true, nil
	}
	if markers == 5 {
		if d.p.K == 0 || pad != 5 {
			return true, nil
		}
		if !d.bounded {
			return false, nil
		}
		fullRTC := probe
		return fullRTC.matchControlBlock(d.p.K)
	}
	return probe.canStartValidRowBuffered(d.p), nil
}

type ccitt1DRowStepper struct {
	cur   ccittPeekCursor
	x     int
	run   int
	white bool
	steps int
	done  bool
	dead  bool
}

func (s *ccitt1DRowStepper) advanceBuffered(ctx context.Context, cols int) error {
	for !s.done && !s.dead {
		s.steps++
		if s.steps%256 == 0 && ctx != nil {
			if err := ctx.Err(); err != nil {
				return err
			}
		}
		tbl := ccittBlackTable
		if s.white {
			tbl = ccittWhiteTable
		}
		saved := s.cur
		code, err := s.cur.decodeCodeMode(tbl, true)
		if err != nil {
			if errors.Is(err, io.ErrUnexpectedEOF) {
				s.cur = saved
				return nil
			}
			if errors.Is(err, errInvalidHuffman) {
				s.dead = true
				return nil
			}
			return err
		}
		if code > cols-s.x-s.run {
			s.dead = true
			return nil
		}
		s.run += code
		if code < 64 {
			s.x += s.run
			s.run = 0
			s.white = !s.white
			if s.x == cols {
				if (s.cur.bits & ((1 << s.cur.n) - 1)) != 0 {
					s.dead = true
				} else {
					s.done = true
				}
				return nil
			}
		}
	}
	return nil
}

func hasNonZeroBytes(b []byte) bool {
	for _, v := range b {
		if v != 0 {
			return true
		}
	}
	return false
}

type ccittEndState struct {
	cur     ccittPeekCursor
	prevEOL bool
}

type ccittNextRowCandidate struct {
	base               ccittEndState
	unmarked           ccitt1DRowStepper
	eolScanInit        bool
	eolScan            ccittPeekCursor
	eolBeforeCur       ccittPeekCursor
	eolZeros           int
	eolCount           int
	marked             ccitt1DRowStepper
	markedReady        bool
	markedDead         bool
	checkedUnmarkedRTC bool
	checkedMarkedRTC   bool
}

func newCCITTNextRowCandidate(st ccittEndState) ccittNextRowCandidate {
	uCur := st.cur
	uCur.bits = 0
	uCur.n = 0
	return ccittNextRowCandidate{
		base:     st,
		unmarked: ccitt1DRowStepper{cur: uCur, white: true},
	}
}

func (c *ccittNextRowCandidate) advanceBuffered(ctx context.Context, cols int) error {
	if err := c.unmarked.advanceBuffered(ctx, cols); err != nil {
		return err
	}
	if !c.markedReady && !c.markedDead && c.base.cur.idx < len(c.base.cur.br.pending) {
		if !c.eolScanInit {
			firstByte := c.base.cur.br.pending[c.base.cur.idx]
			c.eolScan = c.base.cur
			if !(c.base.prevEOL && c.eolScan.n >= 4 && firstByte == 1) {
				c.eolScan.bits = 0
				c.eolScan.n = 0
			}
			c.eolBeforeCur = c.eolScan
			c.eolScanInit = true
		}
		for c.eolCount < 6 {
			if c.eolScan.n == 0 {
				if c.eolScan.idx >= len(c.eolScan.br.pending) {
					break
				}
				c.eolScan.bits = uint32(c.eolScan.br.pending[c.eolScan.idx])
				c.eolScan.idx++
				c.eolScan.n = 8
			}
			top := (c.eolScan.bits >> (c.eolScan.n - 1)) & 1
			if top == 1 {
				if c.eolZeros < 11 {
					if c.eolCount == 0 {
						c.markedDead = true
					} else {
						c.marked = ccitt1DRowStepper{cur: c.eolBeforeCur, white: true}
						c.markedReady = true
					}
					break
				}
				c.eolScan.n--
				c.eolCount++
				c.eolZeros = 0
				c.eolBeforeCur = c.eolScan
				if c.eolCount == 6 {
					c.markedDead = true
					break
				}
				continue
			}
			c.eolZeros++
			if c.eolZeros > 65536 {
				c.markedDead = true
				break
			}
			c.eolScan.n--
		}
	}
	if c.markedReady {
		if err := c.marked.advanceBuffered(ctx, cols); err != nil {
			return err
		}
	}
	return nil
}

func (c *ccittNextRowCandidate) hasDone() bool {
	return c.unmarked.done || (c.markedReady && c.marked.done)
}

func (c *ccittNextRowCandidate) isDead() bool {
	return c.unmarked.dead && (c.markedDead || (c.markedReady && c.marked.dead))
}

func (c *ccittNextRowCandidate) isSettled() bool {
	uSettled := c.unmarked.done || c.unmarked.dead
	mSettled := c.markedDead || (c.markedReady && (c.marked.done || c.marked.dead))
	return uSettled && mSettled
}

func appendCCITTEndState(dst []ccittEndState, st ccittEndState) []ccittEndState {
	keepPad := st.prevEOL && st.cur.n >= 4
	for _, existing := range dst {
		if existing.cur.idx == st.cur.idx && (existing.prevEOL && existing.cur.n >= 4) == keepPad && (!keepPad || existing.cur.n == st.cur.n) {
			return dst
		}
	}
	if len(dst) >= 4 {
		return dst
	}
	return append(dst, st)
}

func collectCCITTEndStates(cands []ccittNextRowCandidate) []ccittEndState {
	var out []ccittEndState
	for i := range cands {
		c := &cands[i]
		if c.markedReady && c.marked.done {
			out = appendCCITTEndState(out, ccittEndState{cur: c.marked.cur, prevEOL: true})
		}
		if c.unmarked.done {
			out = appendCCITTEndState(out, ccittEndState{cur: c.unmarked.cur, prevEOL: false})
		}
	}
	return out
}

func ccittEndStatesSubset(sub, sup []ccittEndState) bool {
	for _, a := range sub {
		aKeep := a.prevEOL && a.cur.n >= 4
		found := false
		for _, b := range sup {
			bKeep := b.prevEOL && b.cur.n >= 4
			if a.cur.idx == b.cur.idx && aKeep == bKeep && (!aKeep || a.cur.n == b.cur.n) {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}

func minCCITTEndIdx(states []ccittEndState) int {
	m := states[0].cur.idx
	for _, st := range states[1:] {
		if st.cur.idx < m {
			m = st.cur.idx
		}
	}
	return m
}

func maxCCITTEndIdx(states []ccittEndState) int {
	m := 0
	for _, st := range states {
		if st.cur.idx > m {
			m = st.cur.idx
		}
	}
	return m
}

func (d *ccittDecoder) consumesBoundedFrame(idx int) (bool, error) {
	if !d.bounded {
		return false, nil
	}
	probe := ccittPeekCursor{br: &d.br, idx: idx}
	_, err := probe.nextByteMode(false)
	if err == io.EOF {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	return false, nil
}

func (d *ccittDecoder) checkStatesRTC(states []ccittEndState, keepOnMatch bool, maxEOLIdx, maxRowIdx int) (decided, keep bool, err error) {
	for _, st := range states {
		rtc := st.cur
		matched, mErr := rtc.matchControlBlock(0)
		if mErr != nil {
			return false, false, mErr
		}
		if matched {
			return true, keepOnMatch, nil
		}
	}
	return false, false, nil
}

func (d *ccittDecoder) resolve0x01Continuation(ctx context.Context, eolEnd, rowEnd ccittPeekCursor) (bool, error) {
	p := d.p
	eolStates := []ccittEndState{{cur: eolEnd, prevEOL: true}}
	rowStates := []ccittEndState{{cur: rowEnd, prevEOL: false}}

	for rowsAhead := 1; rowsAhead <= 8; rowsAhead++ {
		rowsAfterCurrent := d.rowsDecoded + rowsAhead
		minEOLIdx := minCCITTEndIdx(eolStates)
		minRowIdx := minCCITTEndIdx(rowStates)
		maxEOLIdx := maxCCITTEndIdx(eolStates)
		maxRowIdx := maxCCITTEndIdx(rowStates)

		if p.EndOfBlock || p.Rows == 0 {
			if minRowIdx < minEOLIdx {
				if decided, keep, err := d.checkStatesRTC(rowStates, false, maxEOLIdx, maxRowIdx); err != nil {
					return false, err
				} else if decided {
					return keep, nil
				}
				if decided, keep, err := d.checkStatesRTC(eolStates, true, maxEOLIdx, maxRowIdx); err != nil {
					return false, err
				} else if decided {
					return keep, nil
				}
			} else {
				if decided, keep, err := d.checkStatesRTC(eolStates, true, maxEOLIdx, maxRowIdx); err != nil {
					return false, err
				} else if decided {
					return keep, nil
				}
				if decided, keep, err := d.checkStatesRTC(rowStates, false, maxEOLIdx, maxRowIdx); err != nil {
					return false, err
				} else if decided {
					return keep, nil
				}
			}
		}

		if !p.EndOfBlock && p.Rows > 0 && rowsAfterCurrent >= p.Rows {
			if maxRowIdx > maxEOLIdx {
				if hasNonZeroBytes(d.br.pending[maxEOLIdx:maxRowIdx]) {
					return false, nil
				}
				atEnd, err := d.consumesBoundedFrame(maxRowIdx)
				if err != nil {
					return false, err
				}
				if atEnd {
					return false, nil
				}
			}
			return true, nil
		}

		if !p.EndOfBlock && p.Rows == 0 {
			eofProbe := ccittPeekCursor{br: &d.br, idx: max(maxEOLIdx, maxRowIdx)}
			if _, err := eofProbe.nextByteMode(false); err == io.EOF {
				return maxRowIdx <= maxEOLIdx, nil
			} else if err != nil {
				return false, err
			}
		}

		eolCands := make([]ccittNextRowCandidate, len(eolStates))
		for i, st := range eolStates {
			eolCands[i] = newCCITTNextRowCandidate(st)
		}
		rowCands := make([]ccittNextRowCandidate, len(rowStates))
		for i, st := range rowStates {
			rowCands[i] = newCCITTNextRowCandidate(st)
		}

		canPullPastRow := p.EndOfBlock || p.Rows == 0 || rowsAfterCurrent+1 < p.Rows || d.bounded
		checkEarlyRTC := p.EndOfBlock || p.Rows == 0
		pullCur := ccittPeekCursor{br: &d.br, idx: len(d.br.pending)}

		for {
			eolAnyDone, eolAllDead, eolAllSettled := false, true, true
			for i := range eolCands {
				if err := eolCands[i].advanceBuffered(ctx, p.Columns); err != nil {
					return false, err
				}
				if eolCands[i].hasDone() {
					eolAnyDone = true
				}
				if !eolCands[i].isDead() {
					eolAllDead = false
				}
				if !eolCands[i].isSettled() {
					eolAllSettled = false
				}
			}
			rowAnyDone, rowAllDead, rowAllSettled := false, true, true
			for i := range rowCands {
				if err := rowCands[i].advanceBuffered(ctx, p.Columns); err != nil {
					return false, err
				}
				if rowCands[i].hasDone() {
					rowAnyDone = true
				}
				if !rowCands[i].isDead() {
					rowAllDead = false
				}
				if !rowCands[i].isSettled() {
					rowAllSettled = false
				}
			}

			if rowAllDead {
				return true, nil
			}
			if eolAllDead && rowAnyDone {
				return false, nil
			}
			if eolAllSettled && rowAllSettled {
				break
			}
			if checkEarlyRTC && (eolAnyDone != rowAnyDone) {
				prevLen := len(d.br.pending)
				var rtcErr error
				if eolAnyDone {
					for i := range eolCands {
						c := &eolCands[i]
						if c.markedReady && c.marked.done && !c.checkedMarkedRTC {
							c.checkedMarkedRTC = true
							rtc := c.marked.cur
							if matched, err := rtc.matchControlBlock(0); matched {
								return true, nil
							} else if err != nil && rtcErr == nil {
								rtcErr = err
							}
						}
						if c.unmarked.done && !c.checkedUnmarkedRTC {
							c.checkedUnmarkedRTC = true
							rtc := c.unmarked.cur
							if matched, err := rtc.matchControlBlock(0); matched {
								return true, nil
							} else if err != nil && rtcErr == nil {
								rtcErr = err
							}
						}
					}
				} else {
					for i := range rowCands {
						c := &rowCands[i]
						if c.markedReady && c.marked.done && !c.checkedMarkedRTC {
							c.checkedMarkedRTC = true
							rtc := c.marked.cur
							if matched, err := rtc.matchControlBlock(0); matched {
								return false, nil
							} else if err != nil && rtcErr == nil {
								rtcErr = err
							}
						}
						if c.unmarked.done && !c.checkedUnmarkedRTC {
							c.checkedUnmarkedRTC = true
							rtc := c.unmarked.cur
							if matched, err := rtc.matchControlBlock(0); matched {
								return false, nil
							} else if err != nil && rtcErr == nil {
								rtcErr = err
							}
						}
					}
				}
				if len(d.br.pending) > prevLen {
					pullCur.idx = len(d.br.pending)
					continue
				}
				if rtcErr != nil {
					return eolAnyDone, nil
				}
			}
			if !canPullPastRow {
				if eolAnyDone {
					return true, nil
				}
				if rowAnyDone {
					return false, nil
				}
			}

			_, err := pullCur.nextByteMode(false)
			if err == io.EOF {
				if eolAnyDone && rowAnyDone {
					endEOL := maxCCITTEndIdx(collectCCITTEndStates(eolCands))
					endRow := maxCCITTEndIdx(collectCCITTEndStates(rowCands))
					if endRow > endEOL &&
						(hasNonZeroBytes(d.br.pending[endEOL:endRow]) || endRow == len(d.br.pending)) {
						return false, nil
					}
					return true, nil
				}
				if eolAnyDone {
					return true, nil
				}
				if rowAnyDone {
					return false, nil
				}
				if maxRowIdx > maxEOLIdx &&
					(hasNonZeroBytes(d.br.pending[maxEOLIdx:maxRowIdx]) || maxRowIdx == len(d.br.pending)) {
					return false, nil
				}
				return true, nil
			}
			if err != nil {
				if !p.EndOfBlock && p.Rows > 0 {
					return false, err
				}
				if eolAnyDone {
					return true, nil
				}
				if rowAnyDone {
					return false, nil
				}
				if maxRowIdx > maxEOLIdx &&
					(hasNonZeroBytes(d.br.pending[maxEOLIdx:maxRowIdx]) || maxRowIdx == len(d.br.pending)) {
					return false, nil
				}
				return true, nil
			}
		}

		eolStates = collectCCITTEndStates(eolCands)
		rowStates = collectCCITTEndStates(rowCands)
		if len(rowStates) == 0 {
			return true, nil
		}
		if len(eolStates) == 0 {
			return false, nil
		}
		if ccittEndStatesSubset(rowStates, eolStates) {
			return true, nil
		}
	}
	return true, nil
}

// disambiguateFilledEOL0x01 decides whether pad zero bits plus an aligned 0x01
// byte form a fill-aligned EOL marker (keepMarker = true) or the first byte of
// an unmarked 1D scanline starting with an extended make-up code >= 1792
// (keepMarker = false), without reading past the current frame.
func (d *ccittDecoder) disambiguateFilledEOL0x01(ctx context.Context, peekAfter0x01 ccittPeekCursor) (bool, error) {
	p := d.p
	if p.K != 0 || p.Columns < 1792 {
		return true, nil
	}
	eolCur := peekAfter0x01
	eolCur.bits = 0
	eolCur.n = 0
	eolStep := ccitt1DRowStepper{cur: eolCur, white: true}
	rowCur := peekAfter0x01
	rowCur.bits = 1
	rowCur.n = 8
	rowStep := ccitt1DRowStepper{cur: rowCur, white: true}

	pullCur := peekAfter0x01
	pullCur.idx = len(d.br.pending)
	canPullPastFirstDone := p.EndOfBlock || p.Rows == 0 || d.rowsDecoded+1 < p.Rows || d.bounded
	checkedEOLRTC := false
	checkedRowRTC := false

	for {
		if err := eolStep.advanceBuffered(ctx, p.Columns); err != nil {
			return false, err
		}
		if err := rowStep.advanceBuffered(ctx, p.Columns); err != nil {
			return false, err
		}
		if rowStep.dead {
			return true, nil
		}
		if eolStep.dead && rowStep.done {
			return false, nil
		}
		if eolStep.done {
			if rowStep.done {
				if rowStep.cur.idx == eolStep.cur.idx {
					return true, nil
				}
				if !p.EndOfBlock && p.Rows > 0 && d.rowsDecoded+1 >= p.Rows {
					if rowStep.cur.idx > eolStep.cur.idx {
						if hasNonZeroBytes(d.br.pending[eolStep.cur.idx:rowStep.cur.idx]) {
							return false, nil
						}
						atEnd, err := d.consumesBoundedFrame(rowStep.cur.idx)
						if err != nil {
							return false, err
						}
						if atEnd {
							return false, nil
						}
					}
					return true, nil
				}
				return d.resolve0x01Continuation(ctx, eolStep.cur, rowStep.cur)
			}
			if !checkedEOLRTC && (p.EndOfBlock || p.Rows == 0) {
				checkedEOLRTC = true
				prevLen := len(d.br.pending)
				rtcAtEOL := eolStep.cur
				matchedRTC, err := rtcAtEOL.matchControlBlock(0)
				if matchedRTC {
					return true, nil
				}
				if len(d.br.pending) > prevLen {
					pullCur.idx = len(d.br.pending)
					continue
				}
				if err != nil {
					return true, nil
				}
			}
			if !canPullPastFirstDone {
				return true, nil
			}
		} else if rowStep.done {
			if !checkedRowRTC && (p.EndOfBlock || p.Rows == 0) {
				checkedRowRTC = true
				prevLen := len(d.br.pending)
				rtcAtRow := rowStep.cur
				matchedRTC, err := rtcAtRow.matchControlBlock(0)
				if matchedRTC {
					return false, nil
				}
				if len(d.br.pending) > prevLen {
					pullCur.idx = len(d.br.pending)
					continue
				}
				if err != nil {
					return false, nil
				}
			}
			if !canPullPastFirstDone {
				return false, nil
			}
		}

		_, err := pullCur.nextByteMode(false)
		if err == io.EOF {
			if eolStep.done {
				return true, nil
			}
			return !rowStep.done, nil
		}
		if err != nil {
			if eolStep.done && (p.EndOfBlock || p.Rows == 0 || d.rowsDecoded+1 < p.Rows) {
				return true, nil
			}
			if rowStep.done && (p.EndOfBlock || p.Rows == 0 || d.rowsDecoded+1 < p.Rows) {
				return false, nil
			}
			return false, err
		}
	}
}

type ccittDecoder struct {
	br          ccittBitReader
	p           Params
	refRow      []byte
	previousEOL bool
	rowsDecoded int
	bounded     bool
}

func newCCITTDecoder(src io.Reader, p Params) *ccittDecoder {
	initCCITTTables()
	var ref []byte
	if p.K != 0 {
		ref = make([]byte, (p.Columns+7)/8)
		if !p.BlackIs1 {
			for i := range ref {
				ref[i] = 0xFF
			}
		}
	}
	return &ccittDecoder{
		br:      ccittBitReader{src: src},
		p:       p,
		refRow:  ref,
		bounded: p.BoundedStream,
	}
}

func (d *ccittDecoder) finishErr() error {
	if d.br.activeErr != nil {
		return d.br.activeErr
	}
	if d.bounded {
		return d.br.pendingErr
	}
	return nil
}

func (d *ccittDecoder) eofErr() error {
	if d.br.activeErr != nil {
		return d.br.activeErr
	}
	return d.br.pendingErr
}

func (d *ccittDecoder) readRow(ctx context.Context, row []byte) error {
	br := &d.br
	p := d.p

	if p.EndOfBlock || p.Rows == 0 {
		rtcCur := newCCITTPeekCursor(br)
		matchedEOB, err := rtcCur.matchControlBlock(p.K)
		if err != nil {
			return err
		}
		if matchedEOB {
			if pad := br.n % 8; p.K >= 0 && pad > 0 && p.EncodedByteAlign && !p.EndOfLine {
				preferRow, err := d.hasAlignedRowBeforeRTC(ctx, pad)
				if err != nil {
					return err
				}
				if preferRow {
					matchedEOB = false
				}
			}
			if matchedEOB {
				rtcCur.commit()
				if err := br.activeErr; err != nil {
					return err
				}
				return errFaxRTC
			}
		}
	}

	if p.K < 0 {
		if pad := br.n % 8; p.EncodedByteAlign && pad > 0 {
			br.n -= pad
			if p.EndOfBlock || p.Rows == 0 {
				rtcCur := newCCITTPeekCursor(br)
				if matchedEOB, err := rtcCur.matchControlBlock(p.K); err != nil {
					return err
				} else if matchedEOB {
					rtcCur.commit()
					if err := br.activeErr; err != nil {
						return err
					}
					return errFaxRTC
				}
			}
		}
		if atEOF, err := br.atZeroPaddedEOF(); err != nil {
			return err
		} else if atEOF {
			return io.EOF
		}
		if partialEOL, err := br.tryConsumeOneEOL(); err != nil {
			return err
		} else if partialEOL {
			return io.ErrUnexpectedEOF
		}
		if err := br.decodeRow2D(ctx, row, d.refRow, p); err != nil {
			return err
		}
		copy(d.refRow, row)
		d.rowsDecoded++
		return nil
	}

	// With mandatory EOL, the marker reader also consumes any leading fill.
	// Otherwise discard PDF row padding before inspecting the next codeword.
	if pad := br.n % 8; p.EncodedByteAlign && !p.EndOfLine && pad > 0 {
		// TIFF encoders can align the *end* of each EOL. Skipping pad
		// could leave just the last eight bits (00000001) of that marker.
		// Preserve that prefix when the stream has been using EOLs, unless
		// 0x01 begins a valid unmarked 1D scanline (extended make-up >= 1792).
		keepMarker := false
		if d.previousEOL && pad >= 4 && (br.bits&((1<<pad)-1)) == 0 {
			peekCur := newCCITTPeekCursor(br)
			b, err := peekCur.nextByteMode(false)
			if err != nil && err != io.EOF {
				return err
			}
			if err == nil && b == 1 {
				keepMarker, err = d.disambiguateFilledEOL0x01(ctx, peekCur)
				if err != nil {
					return err
				}
			}
		}
		if !keepMarker {
			br.n -= pad
		}
	}

	if p.K == 0 {
		markers, err := br.consumeEOLs()
		if err != nil {
			return err
		}
		d.previousEOL = markers > 0
		if markers == 6 {
			if err := br.activeErr; err != nil {
				return err
			}
			return errFaxRTC
		}
		if atEOF, err := br.atZeroPaddedEOF(); err != nil {
			return err
		} else if atEOF {
			return io.EOF
		}
		if markers == 0 && p.EndOfLine {
			return errors.New("native/filter CCITTFaxDecode: missing End-of-Line")
		}
		if err := br.decodeRow1D(ctx, row, p); err != nil {
			return err
		}
		d.rowsDecoded++
		return nil
	}

	// Mixed 1D/2D Group 3 (/K > 0, ITU-T Rec. T.4 §4.2).
	gotEOL, err := br.tryConsumeOneEOL()
	if err != nil {
		return err
	}
	d.previousEOL = gotEOL
	var tagBit uint32
	if gotEOL {
		sawTag := false
		for markers := 1; ; markers++ {
			if markers == 6 {
				if sawTag {
					if _, err := br.readBit(); err != nil && err != io.EOF {
						return err
					}
				}
				if err := br.activeErr; err != nil {
					return err
				}
				return errFaxRTC
			}
			next, err := br.tryConsumeOneEOL()
			if err != nil {
				return err
			}
			if next {
				continue
			}
			tagBit, err = br.readBit()
			if err == io.EOF {
				return io.ErrUnexpectedEOF
			}
			if err != nil {
				return err
			}
			sawTag = true
			next, err = br.tryConsumeOneEOL()
			if err != nil {
				return err
			}
			if !next {
				break
			}
		}
	} else {
		if atEOF, err := br.atZeroPaddedEOF(); err != nil {
			return err
		} else if atEOF {
			return io.EOF
		}
		if p.EndOfLine {
			return errors.New("native/filter CCITTFaxDecode: missing End-of-Line")
		}
		tagBit, err = br.readBit()
		if err == io.EOF {
			return io.ErrUnexpectedEOF
		}
		if err != nil {
			return err
		}
	}

	if tagBit == 1 {
		if err := br.decodeRow1D(ctx, row, p); err != nil {
			return err
		}
	} else {
		if err := br.decodeRow2D(ctx, row, d.refRow, p); err != nil {
			return err
		}
	}
	copy(d.refRow, row)
	d.rowsDecoded++
	return nil
}

func setBitSpanMSB(dst []byte, startBit, count int) {
	endBit := startBit + count
	firstByte := startBit >> 3
	lastByte := (endBit - 1) >> 3
	firstMask := byte(0xFF >> uint(startBit&7))
	lastMask := byte(0xFF << uint(7-((endBit-1)&7)))
	if firstByte == lastByte {
		dst[firstByte] |= firstMask & lastMask
		return
	}
	dst[firstByte] |= firstMask
	for b := firstByte + 1; b < lastByte; b++ {
		dst[b] = 0xFF
	}
	dst[lastByte] |= lastMask
}
