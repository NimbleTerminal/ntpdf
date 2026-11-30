// Copyright (c) 2026 Neomantra Corp
// SPDX-License-Identifier: MIT

package filter

import (
	"bufio"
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

var (
	ccittTablesOnce sync.Once
	ccittWhiteTable ccittLookupTable
	ccittBlackTable ccittLookupTable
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
	})
}

// bits holds the unread low n bits. Lookahead needs at most 13 bits,
// including on the final row when only a partial byte remains.
type ccittBitReader struct {
	src  *bufio.Reader
	bits uint32
	n    uint
}

func (br *ccittBitReader) peek(width uint) (uint32, error) {
	for br.n < width {
		b, err := br.src.ReadByte()
		if err != nil {
			if err != io.EOF {
				return 0, err
			}
			return (br.bits & ((1 << br.n) - 1)) << (width - br.n), io.EOF
		}
		br.bits = br.bits<<8 | uint32(b)
		br.n += 8
	}
	return (br.bits >> (br.n - width)) & ((1 << width) - 1), nil
}

// At a row boundary, eleven or more zeros and a one denote a fill-padded
// EOL. Every valid Huffman run starts with fewer than eleven zeros.
func (br *ccittBitReader) consumeEOLs() (int, error) {
	for count := 0; count < 6; count++ {
		code, err := br.peek(12)
		if err != nil && err != io.EOF {
			return count, err
		}
		if br.n < 12 || code > 1 {
			return count, nil
		}
		for fill := 0; code == 0; fill++ {
			if fill >= 65536 {
				return count, errors.New("native/filter CCITTFaxDecode: excessive fill zero bits")
			}
			br.n--
			code, err = br.peek(12)
			if err == io.EOF {
				return count, io.ErrUnexpectedEOF
			}
			if err != nil {
				return count, err
			}
		}
		br.n -= 12
	}
	return 6, nil
}

func (br *ccittBitReader) decodeCode(tbl ccittLookupTable) (int, error) {
	code, err := br.peek(uint(tbl.maxBits))
	if err != nil && err != io.EOF {
		return 0, err
	}
	length := uint(tbl.lengths[code])
	if length > br.n || (length == 0 && err == io.EOF) {
		return 0, io.ErrUnexpectedEOF
	}
	if length == 0 {
		return 0, errors.New("native/filter CCITTFaxDecode: invalid Group 3 1D Huffman code")
	}
	br.n -= length
	return int(tbl.runs[code]), nil
}

func (br *ccittBitReader) readRow(ctx context.Context, row []byte, p Params) error {
	if p.EncodedByteAlign {
		br.n -= br.n % 8
	}
	markers, err := br.consumeEOLs()
	if err != nil {
		return err
	}
	if markers == 6 {
		return io.EOF
	}
	// With unspecified height, the final byte can end in up to seven fill bits.
	bits, err := br.peek(8)
	if err == io.EOF && bits == 0 {
		return io.EOF
	}
	if err != nil && err != io.EOF {
		return err
	}

	clear(row)
	x, white := 0, true
	for codes := 0; x < p.Columns; codes++ {
		if codes%256 == 0 && ctx != nil {
			if err := ctx.Err(); err != nil {
				return err
			}
		}
		table := ccittBlackTable
		if white {
			table = ccittWhiteTable
		}
		run, err := br.decodeCode(table)
		if err != nil {
			return err
		}
		if run > p.Columns-x {
			return errors.New("native/filter CCITTFaxDecode: Group 3 1D run exceeds row width")
		}
		if run > 0 && white != p.BlackIs1 {
			setBitSpanMSB(row, x, run)
		}
		x += run
		if run < 64 {
			white = !white
		} else if x == p.Columns {
			// Make-up codes always require a terminating code, including an
			// explicit zero when the make-up run exactly fills the row.
			term, err := br.decodeCode(table)
			if err != nil {
				return err
			}
			if term != 0 {
				return errors.New("native/filter CCITTFaxDecode: missing terminating zero run")
			}
		}
	}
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
