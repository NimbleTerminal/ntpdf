// Copyright (c) 2026 Neomantra Corp
// SPDX-License-Identifier: MIT

package filter

import (
	"math"
	"testing"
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
