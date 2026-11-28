// Copyright 2026 The rasterx Authors. All rights reserved.
package rasterx

import (
	"image"
	"image/draw"
	"math"
	"sort"

	"golang.org/x/image/math/fixed"
)

// parityEdge is a non-horizontal, implicitly closed device-space edge.
type parityEdge struct{ x, y0, y1, slope float64 }

// drawEvenOdd uses scanline parity over the filler's flattened edges. Horizontal
// coverage is analytic; 16 vertical samples preserve subpixel antialiasing.
// An active-edge list avoids visiting the whole path on every scanline. Only a
// single row mask is allocated, so memory is O(path edges + viewport width).
// Nonzero fills and strokes retain their existing vector rasterizer unchanged.
func (s *ScannerGV) drawEvenOdd() {
	if s.width <= 0 || s.height <= 0 || len(s.edges) == 0 {
		return
	}
	var edges []parityEdge
	add := func(a, b fixed.Point26_6) {
		if a.Y == b.Y {
			return
		}
		if a.Y > b.Y {
			a, b = b, a
		}
		x, y0, y1 := float64(a.X)/64, float64(a.Y)/64, float64(b.Y)/64
		edges = append(edges, parityEdge{x, y0, y1, (float64(b.X) - float64(a.X)) / 64 / (y1 - y0)})
	}
	var first, prev fixed.Point26_6
	started := false
	for _, e := range s.edges {
		if e.start {
			if started {
				add(prev, first)
			}
			first = e.point
			started = true
		} else if started {
			add(prev, e.point)
		}
		prev = e.point
	}
	if started {
		add(prev, first)
	}
	if len(edges) == 0 {
		return
	}
	sort.Slice(edges, func(i, j int) bool { return edges[i].y0 < edges[j].y0 })
	top, bottom := int(math.Floor(float64(s.minY)/64)), int(math.Ceil(float64(s.maxY)/64))
	if top < 0 {
		top = 0
	}
	if bottom > s.height {
		bottom = s.height
	}
	if bottom <= top {
		return
	}
	row := image.NewAlpha(image.Rect(0, 0, s.width, 1))
	coverage := make([]float64, s.width)
	active := make([]parityEdge, 0, len(edges))
	xs := make([]float64, 0, len(edges))
	next := 0
	const samples = 16
	for y := top; y < bottom; y++ {
		for x := range coverage {
			coverage[x] = 0
		}
		for sample := 0; sample < samples; sample++ {
			sy := float64(y) + (float64(sample)+.5)/samples
			for next < len(edges) && edges[next].y0 <= sy {
				if edges[next].y1 > sy {
					active = append(active, edges[next])
				}
				next++
			}
			alive := active[:0]
			xs = xs[:0]
			for _, e := range active {
				if e.y1 > sy {
					alive = append(alive, e)
					xs = append(xs, e.x+(sy-e.y0)*e.slope)
				}
			}
			active = alive
			sort.Float64s(xs)
			for i := 0; i+1 < len(xs); i += 2 {
				left, right := math.Max(0, xs[i]), math.Min(float64(s.width), xs[i+1])
				if right <= left {
					continue
				}
				for x := int(math.Floor(left)); x < int(math.Ceil(right)); x++ {
					coverage[x] += (math.Min(right, float64(x+1)) - math.Max(left, float64(x))) / samples
				}
			}
		}
		for x, c := range coverage {
			row.Pix[x] = uint8(math.Min(255, math.Max(0, math.Round(c*255))))
		}
		dest := image.Rect(s.Dest.Bounds().Min.X, s.Dest.Bounds().Min.Y+y, s.Dest.Bounds().Min.X+s.width, s.Dest.Bounds().Min.Y+y+1)
		// Hide promoted Uniform.RGBA64At: ColorFuncImage overrides At only.
		draw.DrawMask(s.Dest, dest, struct{ image.Image }{s.Source}, s.Offset.Add(image.Pt(0, y)), row, image.Point{}, draw.Over)
	}
}
