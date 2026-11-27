// Copyright (c) 2026 Neomantra Corp
// SPDX-License-Identifier: MIT

package filter

import (
	"context"
	"errors"
	"fmt"
	"io"
)

const (
	lzwClearCode = 256
	lzwEODCode   = 257
	lzwFirstCode = 258
	lzwMaxCode   = 4096
)

// decodeLZW decodes a PDF MSB-first LZW stream (ISO 32000-2 §7.4.5), supporting
// both EarlyChange=1 (PDF default) and EarlyChange=0.
func decodeLZW(ctx context.Context, src []byte, earlyChange int, maxStream int64, tracker *Tracker) ([]byte, error) {
	if earlyChange != 0 && earlyChange != 1 {
		return nil, fmt.Errorf("native/filter LZWDecode: invalid EarlyChange=%d", earlyChange)
	}

	// Prefix + suffix table avoids slice-per-code heap allocations.
	var prefix [lzwMaxCode]uint16
	var suffix [lzwMaxCode]byte
	var length [lzwMaxCode]uint16
	for i := 0; i < 256; i++ {
		suffix[i] = byte(i)
		length[i] = 1
	}

	codeWidth := 9
	nextCode := lzwFirstCode
	prevCode := -1

	resetTable := func() {
		codeWidth = 9
		nextCode = lzwFirstCode
		prevCode = -1
	}

	var stack [lzwMaxCode]byte
	decodeSeq := func(code int) ([]byte, byte, error) {
		if code < 0 || code >= nextCode || (code >= 256 && code < lzwFirstCode) {
			return nil, 0, fmt.Errorf("native/filter LZWDecode: out-of-range code %d (next=%d)", code, nextCode)
		}
		n := int(length[code])
		if n <= 0 || n > lzwMaxCode {
			return nil, 0, errors.New("native/filter LZWDecode: corrupt dictionary chain")
		}
		pos := n - 1
		cur := code
		for cur >= lzwFirstCode {
			if pos <= 0 {
				return nil, 0, errors.New("native/filter LZWDecode: dictionary cycle")
			}
			stack[pos] = suffix[cur]
			pos--
			cur = int(prefix[cur])
		}
		stack[0] = suffix[cur]
		return stack[:n], stack[0], nil
	}

	br := msbBitReader{src: src}
	out := make([]byte, 0, len(src)*2)
	var step int

	for {
		step++
		if step&4095 == 0 && ctx != nil {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
		}
		code, ok := br.readBits(codeWidth)
		if !ok {
			return nil, io.ErrUnexpectedEOF
		}
		if code == lzwEODCode {
			return out, nil
		}
		if code == lzwClearCode {
			resetTable()
			continue
		}

		var emitted []byte
		var firstByte byte

		if code < nextCode {
			seq, fb, err := decodeSeq(code)
			if err != nil {
				return nil, err
			}
			emitted = seq
			firstByte = fb
		} else if code == nextCode && prevCode >= 0 {
			// KwKwK special case
			prevSeq, fb, err := decodeSeq(prevCode)
			if err != nil {
				return nil, err
			}
			if len(prevSeq)+1 > lzwMaxCode {
				return nil, errors.New("native/filter LZWDecode: sequence exceeds table depth")
			}
			emitted = append(prevSeq, fb)
			firstByte = fb
		} else {
			return nil, fmt.Errorf("native/filter LZWDecode: invalid code %d (nextCode=%d)", code, nextCode)
		}

		n := int64(len(emitted))
		if int64(len(out))+n > maxStream {
			return nil, fmt.Errorf("%w: LZWDecode exceeded MaxStreamBytes=%d", ErrBudgetExceeded, maxStream)
		}
		if err := tracker.charge(n); err != nil {
			return nil, err
		}
		out = append(out, emitted...)

		if prevCode >= 0 && nextCode < lzwMaxCode {
			prefix[nextCode] = uint16(prevCode)
			suffix[nextCode] = firstByte
			length[nextCode] = length[prevCode] + 1
			nextCode++

			limit := (1 << codeWidth) - earlyChange
			if nextCode >= limit && codeWidth < 12 {
				codeWidth++
			}
		}
		prevCode = code
	}
}

type msbBitReader struct {
	src   []byte
	pos   int
	accum uint32
	bits  int
}

func (r *msbBitReader) readBits(width int) (int, bool) {
	for r.bits < width {
		if r.pos >= len(r.src) {
			return 0, false
		}
		r.accum = (r.accum << 8) | uint32(r.src[r.pos])
		r.pos++
		r.bits += 8
	}
	r.bits -= width
	mask := uint32((1 << width) - 1)
	return int((r.accum >> r.bits) & mask), true
}
