// Copyright (c) 2026 Neomantra Corp
// SPDX-License-Identifier: MIT

package raster

import (
	"math"
	"testing"

	"nimbleterminal.dev/ntpdf/native/displaylist"
)

func TestAll16BlendModesInRange(t *testing.T) {
	modes := []displaylist.BlendMode{
		displaylist.BlendNormal,
		displaylist.BlendMultiply,
		displaylist.BlendScreen,
		displaylist.BlendOverlay,
		displaylist.BlendDarken,
		displaylist.BlendLighten,
		displaylist.BlendColorDodge,
		displaylist.BlendColorBurn,
		displaylist.BlendHardLight,
		displaylist.BlendSoftLight,
		displaylist.BlendDifference,
		displaylist.BlendExclusion,
		displaylist.BlendHue,
		displaylist.BlendSaturation,
		displaylist.BlendColor,
		displaylist.BlendLuminosity,
	}
	samples := [][3]float64{
		{0, 0, 0},
		{1, 1, 1},
		{0.2, 0.5, 0.9},
		{0.9, 0.25, 0.35},
		{0.15, 0.85, 0.45},
	}
	for _, m := range modes {
		for _, b := range samples {
			for _, s := range samples {
				r, g, bl := evalBlendRGB(m, b[0], b[1], b[2], s[0], s[1], s[2])
				if math.IsNaN(r) || math.IsNaN(g) || math.IsNaN(bl) ||
					r < -1e-6 || r > 1+1e-6 || g < -1e-6 || g > 1+1e-6 || bl < -1e-6 || bl > 1+1e-6 {
					t.Fatalf("mode %s on b=%v s=%v out of [0,1]: (%v,%v,%v)", m, b, s, r, g, bl)
				}
			}
		}
	}

	// Spot check Luminosity & Difference
	r, g, b := evalBlendRGB(displaylist.BlendDifference, 0.8, 0.3, 0.5, 0.2, 0.7, 0.5)
	if math.Abs(r-0.6) > 1e-6 || math.Abs(g-0.4) > 1e-6 || math.Abs(b-0.0) > 1e-6 {
		t.Fatalf("Difference = (%v,%v,%v), want (0.6,0.4,0.0)", r, g, b)
	}
	lr, lg, lb := evalBlendRGB(displaylist.BlendLuminosity, 0.2, 0.5, 0.8, 0.5, 0.5, 0.5)
	if math.Abs(lumRGB(lr, lg, lb)-0.5) > 1e-2 {
		t.Fatalf("Luminosity lum = %v, want ~0.5", lumRGB(lr, lg, lb))
	}
}
