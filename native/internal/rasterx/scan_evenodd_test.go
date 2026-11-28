// Copyright 2026 The rasterx Authors. All rights reserved.
package rasterx

import (
	"golang.org/x/image/math/fixed"
	"image"
	"image/color"
	"testing"
)

func parityRect(s *ScannerGV, x0, y0, x1, y1 float64) {
	p := func(x, y float64) fixed.Point26_6 {
		return fixed.Point26_6{X: fixed.Int26_6(x * 64), Y: fixed.Int26_6(y * 64)}
	}
	s.Start(p(x0, y0))
	s.Line(p(x1, y0))
	s.Line(p(x1, y1))
	s.Line(p(x0, y1))
}
func TestEvenOddNestedOverlapAndReset(t *testing.T) {
	im := image.NewRGBA(image.Rect(0, 0, 40, 40))
	s := NewScannerGV(40, 40, im, im.Bounds())
	s.SetWinding(false)
	parityRect(s, 0, 0, 40, 40)
	parityRect(s, 10, 10, 30, 30)
	parityRect(s, 15, 15, 25, 25)
	s.Draw()
	for _, p := range []struct {
		x, y int
		a    uint8
	}{{5, 5, 255}, {12, 12, 0}, {20, 20, 255}} {
		if a := im.RGBAAt(p.x, p.y).A; a != p.a {
			t.Fatalf("pixel %d,%d alpha %d want %d", p.x, p.y, a, p.a)
		}
	}
	s.Clear()
	s.SetWinding(true)
	s.SetColor(color.Black)
	parityRect(s, 0, 0, 40, 40)
	parityRect(s, 10, 10, 30, 30)
	s.Line(fixed.P(10, 10))
	s.Draw()
	if im.RGBAAt(12, 12).A != 255 {
		t.Fatal("nonzero did not resume")
	}
}
func TestEvenOddOverlapCancels(t *testing.T) {
	im := image.NewRGBA(image.Rect(0, 0, 40, 20))
	s := NewScannerGV(40, 20, im, im.Bounds())
	s.SetWinding(false)
	parityRect(s, 0, 0, 30, 20)
	parityRect(s, 10, 0, 40, 20)
	s.Draw()
	if im.RGBAAt(5, 10).A != 255 || im.RGBAAt(20, 10).A != 0 || im.RGBAAt(35, 10).A != 255 {
		t.Fatal("overlapping contours were not XOR-filled")
	}
}
func TestEvenOddClipGradientAndAntialias(t *testing.T) {
	im := image.NewRGBA(image.Rect(3, 5, 23, 25))
	s := NewScannerGV(20, 20, im, im.Bounds())
	s.SetWinding(false)
	s.SetColor(ColorFunc(func(x, y int) color.Color { return color.RGBA{uint8(x), uint8(y), 0, 255} }))
	s.Offset = image.Pt(30, 40)
	s.SetClip(image.Rect(32, 42, 45, 55))
	parityRect(s, 0.25, 0.25, 18, 18)
	s.Draw()
	if c := im.RGBAAt(8, 10); c.R != 35 || c.G != 45 || c.A != 255 {
		t.Fatalf("translated gradient: %v", c)
	}
	if im.RGBAAt(3, 5).A != 0 {
		t.Fatal("clip ignored")
	}
	aa := image.NewRGBA(image.Rect(0, 0, 4, 4))
	q := NewScannerGV(4, 4, aa, aa.Bounds())
	q.SetWinding(false)
	parityRect(q, 0.25, 0.25, 3, 3)
	q.Draw()
	if a := aa.RGBAAt(0, 0).A; a < 140 || a > 146 {
		t.Fatalf("subpixel coverage %d want ~143", a)
	}
}
func TestEvenOddOffCanvasAndSelfIntersection(t *testing.T) {
	im := image.NewAlpha(image.Rect(0, 0, 20, 20))
	s := NewScannerGV(20, 20, im, im.Bounds())
	s.SetWinding(false)
	s.Start(fixed.P(-10, -10))
	s.Line(fixed.P(30, 30))
	s.Line(fixed.P(-10, 30))
	s.Line(fixed.P(30, -10))
	s.Draw()
	if im.AlphaAt(10, 2).A != 255 || im.AlphaAt(1, 10).A != 0 {
		t.Fatal("self-intersecting off-canvas fill incorrect")
	}
}
