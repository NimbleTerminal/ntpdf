// Copyright (c) 2026 Neomantra Corp
// SPDX-License-Identifier: MIT

package filter

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"time"
)

const (
	lzwClearCode = 256
	lzwEODCode   = 257
	lzwFirstCode = 258
	lzwMaxCode   = 4096
)

// NewLZWReader returns a streaming PDF MSB-first LZW decoder (ISO 32000-2 §7.4.5)
// supporting both EarlyChange=1 (PDF default) and EarlyChange=0 in fixed working
// memory without per-code heap allocations.
func NewLZWReader(r io.Reader, earlyChange int) (io.Reader, error) {
	return NewLZWReaderContext(context.Background(), r, earlyChange)
}

// NewLZWReaderContext returns a streaming PDF MSB-first LZW decoder like
// NewLZWReader that also polls ctx periodically as compressed codes are consumed.
func NewLZWReaderContext(ctx context.Context, r io.Reader, earlyChange int) (io.Reader, error) {
	if earlyChange != 0 && earlyChange != 1 {
		return nil, fmt.Errorf("native/filter LZWDecode: invalid EarlyChange=%d", earlyChange)
	}
	lr := &lzwReader{
		ctx:         ctx,
		r:           r,
		earlyChange: earlyChange,
		codeWidth:   9,
		nextCode:    lzwFirstCode,
		prevCode:    -1,
	}
	for i := 0; i < 256; i++ {
		lr.suffix[i] = byte(i)
		lr.length[i] = 1
	}
	return lr, nil
}

// decodeLZW decodes a PDF MSB-first LZW stream (ISO 32000-2 §7.4.5), supporting
// both EarlyChange=1 (PDF default) and EarlyChange=0.
func decodeLZW(ctx context.Context, src []byte, earlyChange int, maxStream int64, tracker *Tracker) ([]byte, error) {
	lr, err := NewLZWReaderContext(ctx, bytes.NewReader(src), earlyChange)
	if err != nil {
		return nil, err
	}
	return readBounded(ctx, lr, maxStream, tracker, "LZWDecode")
}

type lzwReader struct {
	ctx         context.Context
	r           io.Reader
	earlyChange int
	prefix      [lzwMaxCode]uint16
	suffix      [lzwMaxCode]byte
	length      [lzwMaxCode]uint16
	stack       [lzwMaxCode + 1]byte
	pending     []byte
	codeWidth   int
	nextCode    int
	prevCode    int
	accum       uint32
	bits        int
	steps       uint64
	buf         [4096]byte
	bufPos      int
	bufEnd      int
	readErr     error
	done        bool
	err         error
}

func (lr *lzwReader) decodeSeq(code int) ([]byte, byte, error) {
	if code < 0 || code >= lr.nextCode || (code >= 256 && code < lzwFirstCode) {
		return nil, 0, fmt.Errorf("native/filter LZWDecode: out-of-range code %d (next=%d)", code, lr.nextCode)
	}
	n := int(lr.length[code])
	if n <= 0 || n > lzwMaxCode {
		return nil, 0, errors.New("native/filter LZWDecode: corrupt dictionary chain")
	}
	pos := n - 1
	cur := code
	for cur >= lzwFirstCode {
		if pos <= 0 {
			return nil, 0, errors.New("native/filter LZWDecode: dictionary cycle")
		}
		lr.stack[pos] = lr.suffix[cur]
		pos--
		cur = int(lr.prefix[cur])
	}
	lr.stack[0] = lr.suffix[cur]
	return lr.stack[:n], lr.stack[0], nil
}

func lzwContextErr(ctx context.Context) error {
	if ctx == nil {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if dl, ok := ctx.Deadline(); ok && !time.Now().Before(dl) {
		return context.DeadlineExceeded
	}
	return nil
}

func (lr *lzwReader) readBits(width int) (int, error) {
	for lr.bits < width {
		if lr.bufPos >= lr.bufEnd {
			if lr.readErr != nil {
				err := lr.readErr
				lr.readErr = nil
				if err == io.EOF {
					return 0, io.ErrUnexpectedEOF
				}
				return 0, err
			}
			if err := lzwContextErr(lr.ctx); err != nil {
				return 0, err
			}
			n, err := lr.r.Read(lr.buf[:])
			if n > 0 {
				lr.bufPos = 0
				lr.bufEnd = n
				if err != nil {
					lr.readErr = err
				}
			} else {
				if err == io.EOF {
					return 0, io.ErrUnexpectedEOF
				}
				if err != nil {
					return 0, err
				}
				return 0, io.ErrUnexpectedEOF
			}
		}
		lr.accum = (lr.accum << 8) | uint32(lr.buf[lr.bufPos])
		lr.bufPos++
		lr.bits += 8
	}
	shift := lr.bits - width
	code := int((lr.accum >> shift) & ((1 << width) - 1))
	lr.bits = shift
	lr.accum &= (1 << shift) - 1
	return code, nil
}

func (lr *lzwReader) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	total := 0
	for total < len(p) {
		if len(lr.pending) > 0 {
			n := copy(p[total:], lr.pending)
			lr.pending = lr.pending[n:]
			total += n
			continue
		}
		if lr.err != nil {
			return total, lr.err
		}
		if lr.done {
			return total, io.EOF
		}

		lr.steps++
		if lr.steps&1023 == 0 {
			if err := lzwContextErr(lr.ctx); err != nil {
				lr.err = err
				return total, err
			}
		}

		code, err := lr.readBits(lr.codeWidth)
		if err != nil {
			lr.err = err
			return total, err
		}
		if code == lzwEODCode {
			if lr.readErr != nil && lr.readErr != io.EOF {
				lr.err = lr.readErr
				lr.readErr = nil
				return total, lr.err
			}
			lr.done = true
			if total > 0 {
				return total, nil
			}
			return 0, io.EOF
		}
		if code == lzwClearCode {
			lr.codeWidth = 9
			lr.nextCode = lzwFirstCode
			lr.prevCode = -1
			continue
		}

		var emitted []byte
		var firstByte byte
		if code < lr.nextCode {
			seq, fb, err := lr.decodeSeq(code)
			if err != nil {
				lr.err = err
				return total, err
			}
			emitted = seq
			firstByte = fb
		} else if code == lr.nextCode && lr.prevCode >= 0 {
			prevSeq, fb, err := lr.decodeSeq(lr.prevCode)
			if err != nil {
				lr.err = err
				return total, err
			}
			if len(prevSeq)+1 > lzwMaxCode {
				lr.err = errors.New("native/filter LZWDecode: sequence exceeds table depth")
				return total, lr.err
			}
			lr.stack[len(prevSeq)] = fb
			emitted = lr.stack[:len(prevSeq)+1]
			firstByte = fb
		} else {
			lr.err = fmt.Errorf("native/filter LZWDecode: invalid code %d (nextCode=%d)", code, lr.nextCode)
			return total, lr.err
		}

		if lr.prevCode >= 0 && lr.nextCode < lzwMaxCode {
			lr.prefix[lr.nextCode] = uint16(lr.prevCode)
			lr.suffix[lr.nextCode] = firstByte
			lr.length[lr.nextCode] = lr.length[lr.prevCode] + 1
			lr.nextCode++

			limit := (1 << lr.codeWidth) - lr.earlyChange
			if lr.nextCode >= limit && lr.codeWidth < 12 {
				lr.codeWidth++
			}
		}
		lr.prevCode = code

		n := copy(p[total:], emitted)
		total += n
		if n < len(emitted) {
			lr.pending = emitted[n:]
		}
	}
	return total, nil
}
