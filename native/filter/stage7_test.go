// Copyright (c) 2026 Neomantra Corp
// SPDX-License-Identifier: MIT

package filter

import (
	"context"
	"testing"
)

func TestMQRoundTrip(t *testing.T) {
	const n = 4096
	enc := NewMQEncoder(4)
	enc.SetContextState(3, 46, 0) // UNIFORM
	wantBits := make([]int, n)
	wantCtx := make([]int, n)
	seed := uint32(0x12345678)
	for i := 0; i < n; i++ {
		seed = seed*1664525 + 1013904223
		cx := int((seed >> 24) & 3)
		bit := int((seed >> 19) & 1)
		if cx == 0 && (seed&7) != 0 {
			bit = 0 // skewed probability context
		}
		wantCtx[i] = cx
		wantBits[i] = bit
		enc.EncodeBit(cx, bit)
	}
	raw := enc.Flush()

	dec := newMQDecoder(raw)
	ctxs := make([]mqContext, 4)
	ctxs[3] = mqContext{index: 46, mps: 0}
	for i := 0; i < n; i++ {
		got := dec.decodeBit(&ctxs[wantCtx[i]])
		if got != wantBits[i] {
			t.Fatalf("MQ mismatch at %d (ctx=%d): got %d, want %d", i, wantCtx[i], got, wantBits[i])
		}
	}
}

func FuzzJBIG2Decode(f *testing.F) {
	f.Add([]byte{
		0, 0, 0, 0, 48, 0, 1, 0, 0, 0, 19,
		0, 0, 0, 8, 0, 0, 0, 8, 0, 0, 0, 72, 0, 0, 0, 72, 0, 0, 0,
	})
	f.Fuzz(func(t *testing.T, raw []byte) {
		_, _ = DecodeJBIG2(context.Background(), nil, raw, 32, 32, 1024*1024, nil)
	})
}

func FuzzJPXDecode(f *testing.F) {
	f.Add([]byte{0xFF, 0x4F, 0xFF, 0x51, 0x00, 0x29})
	f.Fuzz(func(t *testing.T, raw []byte) {
		_, _ = DecodeJPX(context.Background(), raw, 1024*1024, nil)
	})
}
