// Copyright (c) 2026 Neomantra Corp
// SPDX-License-Identifier: MIT

package raster

import (
	"context"
	"image/color"
	"math"
	"strings"
	"testing"

	"nimbleterminal.dev/ntpdf/native"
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

func TestInPlaceClipReuseAndMaskMemoryCap(t *testing.T) {
	ctx := context.Background()
	budget := native.Budget{MaxImagePixels: 10_000} // 100x100 page => maxMaskPixels = 80_000 (8 full masks)
	white := color.RGBA{255, 255, 255, 255}

	var rectOuter, rectInner, fullPage displaylist.Path
	rectOuter.AddRect(10, 10, 80, 80)
	rectInner.AddRect(30, 30, 40, 40)
	fullPage.AddRect(0, 0, 100, 100)

	// 1. 200 sequential InPlace clips reuse a single mask and intersect accurately.
	var seqItems []displaylist.Item
	seqItems = append(seqItems, displaylist.Item{
		Kind: displaylist.ItemPushClip,
		Clip: &displaylist.ClipScope{Path: rectOuter, Rule: displaylist.FillNonZero, CTM: displaylist.Identity()},
	})
	for i := 0; i < 200; i++ {
		seqItems = append(seqItems, displaylist.Item{
			Kind: displaylist.ItemPushClip,
			Clip: &displaylist.ClipScope{Path: rectInner, Rule: displaylist.FillNonZero, CTM: displaylist.Identity(), InPlace: true},
		})
	}
	seqItems = append(seqItems,
		displaylist.Item{
			Kind: displaylist.ItemFillPath,
			Fill: &displaylist.FillPath{
				Path:  fullPage,
				Rule:  displaylist.FillNonZero,
				CTM:   displaylist.Identity(),
				Paint: displaylist.Paint{Kind: displaylist.PaintSolid, Color: displaylist.Color{R: 1, G: 0, B: 0}, Alpha: 1},
			},
		},
		displaylist.Item{Kind: displaylist.ItemPopClip},
	)

	dlSeq := displaylist.Page{
		PageNum:  1,
		MediaBox: displaylist.Rect{X0: 0, Y0: 0, X1: 100, Y1: 100},
		Items:    seqItems,
	}
	img, err := RenderPage(ctx, dlSeq, 72, white, budget)
	if err != nil {
		t.Fatalf("RenderPage(200 InPlace clips): %v", err)
	}
	if got := img.RGBAAt(50, 50); got != (color.RGBA{255, 0, 0, 255}) {
		t.Fatalf("inside intersected clip (50,50) = %v, want red", got)
	}
	if got := img.RGBAAt(20, 20); got != white {
		t.Fatalf("outside inner clip (20,20) = %v, want white", got)
	}

	// 2. Deeply nested non-in-place clip masks exceeding aggregate live mask memory fail closed.
	var deepItems []displaylist.Item
	for i := 0; i < 12; i++ {
		deepItems = append(deepItems, displaylist.Item{
			Kind: displaylist.ItemPushClip,
			Clip: &displaylist.ClipScope{Path: rectOuter, Rule: displaylist.FillNonZero, CTM: displaylist.Identity()},
		})
	}
	dlDeep := displaylist.Page{
		PageNum:  1,
		MediaBox: displaylist.Rect{X0: 0, Y0: 0, X1: 100, Y1: 100},
		Items:    deepItems,
	}
	if _, err := RenderPage(ctx, dlDeep, 72, white, budget); err == nil || !strings.Contains(err.Error(), "clip-mask memory exceeds budget") {
		t.Fatalf("expected live clip-mask budget error on 12 nested full-page masks, got %v", err)
	}
}
