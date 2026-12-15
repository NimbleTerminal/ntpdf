// Copyright (c) 2026 Neomantra Corp
// SPDX-License-Identifier: MIT

package filter

import (
	"context"
	"errors"
	"math"
	"testing"

	"nimbleterminal.dev/ntpdf/native"
)

func TestIDWT97PreservesDCAndNyquistGain(t *testing.T) {
	// 1. Constant DC signal (+100.0) across 5 levels of 2D 9-7 IDWT must preserve amplitude 100.0.
	cur := []float64{100, 100, 100, 100}
	w, h := 2, 2
	for lvl := 0; lvl < 5; lvl++ {
		zeros := make([]float64, w*h)
		cur = idwt2D97(cur, w, h, zeros, w, h, zeros, w, h, zeros, w, h, w*2, h*2, 0, 0)
		w *= 2
		h *= 2
	}
	for i, v := range cur {
		if math.Abs(v-100.0) > 1e-6 {
			t.Fatalf("5-level 2D 9-7 IDWT DC drift at %d: got %.6f, want 100.0", i, v)
		}
	}

	// 2. 1D Nyquist alternating signal (H = -100, L = 0 -> +50, -50, +50, -50).
	nyq := idwt1D97([]float64{0, 0, 0, 0}, []float64{-100, -100, -100, -100}, 0, 8)
	for i, v := range nyq {
		want := 50.0
		if i%2 == 1 {
			want = -50.0
		}
		if math.Abs(v-want) > 1e-6 {
			t.Fatalf("1D 9-7 IDWT Nyquist[%d] = %.6f, want %.6f", i, v, want)
		}
	}
}

func TestDecodeJPXRejectsMalformedTilePartHeaders(t *testing.T) {
	cases := []struct {
		name string
		raw  []byte
	}{
		{
			name: "sot_missing_sod_trailing_eoc",
			raw:  []byte("\xff\x4f\xff\x90\x00\x0f\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\xff\xd9"),
		},
		{
			name: "sot_eoc_before_sod",
			raw:  []byte("\xff\x4f\xff\x90\x00\x0a\x00\x00\x00\x00\x00\x00\x00\x01\xff\xd9"),
		},
		{
			name: "sot_misaligned_marker_before_sod",
			raw:  []byte("\xff\x4f\xff\x90\x00\x0a\x00\x00\x00\x00\x00\x00\x00\x01\x00\x93"),
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := DecodeJPX(context.Background(), tc.raw, 1024*1024, nil)
			var decErr *native.DeclinedError
			if !errors.As(err, &decErr) {
				t.Fatalf("DecodeJPX(%s) err = %v, want *native.DeclinedError", tc.name, err)
			}
		})
	}
}
