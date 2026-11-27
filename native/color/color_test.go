// Copyright (c) 2026 Neomantra Corp
// SPDX-License-Identifier: MIT

package color

import (
	"math"
	"testing"
)

func TestType4CalculatorAndLab(t *testing.T) {
	fn, err := ParseType4Function(
		[]byte("{ dup 0.5 gt { 2 mul 1 sub } { 2 mul } ifelse 90 sin mul }"),
		[][2]float64{{0, 1}},
		[][2]float64{{0, 1}},
	)
	if err != nil {
		t.Fatalf("ParseType4Function: %v", err)
	}
	var out [1]float64
	fn.Eval([]float64{0.25}, out[:])
	if math.Abs(out[0]-0.5) > 1e-6 {
		t.Fatalf("Eval(0.25) = %v, want 0.5", out[0])
	}
	fn.Eval([]float64{0.75}, out[:])
	if math.Abs(out[0]-0.5) > 1e-6 {
		t.Fatalf("Eval(0.75) = %v, want 0.5", out[0])
	}

	lab := &labSpace{
		wp:  d65White,
		rng: [4]float64{-100, 100, -100, 100},
	}
	white := lab.ToSRGB([]float32{100, 0, 0})
	if white.R < 0.99 || white.G < 0.99 || white.B < 0.99 {
		t.Fatalf("Lab(100,0,0) = %+v, want white", white)
	}
}

func FuzzType4Calculator(f *testing.F) {
	f.Add([]byte("{ dup add 2 div }"))
	f.Add([]byte("{ exch 2 copy gt { pop } { exch pop } ifelse }"))
	f.Fuzz(func(t *testing.T, raw []byte) {
		fn, err := ParseType4Function(raw, [][2]float64{{0, 1}, {0, 1}}, [][2]float64{{0, 1}})
		if err != nil || fn == nil {
			return
		}
		var out [1]float64
		fn.Eval([]float64{0.3, 0.7}, out[:])
	})
}

func FuzzICCProfile(f *testing.F) {
	f.Add(make([]byte, 140))
	f.Fuzz(func(t *testing.T, raw []byte) {
		sp := &iccSpace{n: 3, fallback: DeviceRGB()}
		ParseICCProfileData(raw, sp)
		_ = sp.ToSRGB([]float32{0.2, 0.5, 0.8})
	})
}
