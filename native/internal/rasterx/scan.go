// Package rasterx implements a rasterizer in go.
// By default rasterx uses ScannerGV to render images
// which uses the rasterizer in the golang.org/x/image/vector package.
// The freetype rasterizer under the GNU license can also be used, by
// downloading the scanFT package.
//
// Copyright 2018 All rights reserved.
// Created: 5/12/2018 by S.R.Wiley
package rasterx

import (
	"image"
	"math"

	"image/color"
	"image/draw"

	"golang.org/x/image/math/fixed"
	"golang.org/x/image/vector"
)

// At returns the color at the point x,y
func (c *ColorFuncImage) At(x, y int) color.Color {
	return c.colorFunc(x, y)
}

type (
	// ColorFuncImage implements and image
	// using the provided colorFunc
	ColorFuncImage struct {
		image.Uniform
		colorFunc ColorFunc
	}

	// ScannerGV uses the google vector rasterizer
	ScannerGV struct {
		r             vector.Rasterizer
		width, height int
		evenOdd       bool
		edges         []scanEdge
		contourStart  fixed.Point26_6
		openContour   bool
		//a, first fixed.Point26_6
		Dest                   draw.Image
		Targ                   image.Rectangle
		clipImage              *ClipImage
		Source                 image.Image
		Offset                 image.Point
		minX, minY, maxX, maxY fixed.Int26_6 // keep track of bounds
	}
)

// ClipImage is a clipable ColorFuncImage
type ClipImage struct {
	ColorFuncImage
	clip image.Rectangle
}

var noApha = color.RGBA{0, 0, 0, 0}

// GetPathExtent returns the extent of the path
func (s *ScannerGV) GetPathExtent() fixed.Rectangle26_6 {
	return fixed.Rectangle26_6{Min: fixed.Point26_6{X: s.minX, Y: s.minY}, Max: fixed.Point26_6{X: s.maxX, Y: s.maxY}}
}

// At returns the color of the ClipImage at the point x,y
func (c *ClipImage) At(x, y int) color.Color {
	p := image.Point{x, y}
	if p.In(c.clip) {
		return c.ColorFuncImage.At(x, y)
	}
	return noApha
}

// SetWinding set the winding rule for the scanner
func (s *ScannerGV) SetWinding(useNonZeroWinding bool) {
	s.evenOdd = !useNonZeroWinding
}

// SetColor set the color type for the scanner
func (s *ScannerGV) SetColor(clr interface{}) {
	switch c := clr.(type) {
	case color.Color:
		s.clipImage.ColorFuncImage.Uniform.C = c
		if s.clipImage.clip == image.ZR {
			s.Source = &s.clipImage.ColorFuncImage.Uniform
		} else {
			s.clipImage.ColorFuncImage.colorFunc = func(x, y int) color.Color {
				return c
			}
			s.Source = s.clipImage
		}
	case ColorFunc:
		s.clipImage.ColorFuncImage.colorFunc = c
		if s.clipImage.clip == image.ZR {
			s.Source = &s.clipImage.ColorFuncImage
		} else {
			s.Source = s.clipImage
		}
	}
}

// SetClip sets an optional clipping rectangle to restrict rendering only to
// that region -- if size is 0 then ignored (set to image.ZR to clear)
func (s *ScannerGV) SetClip(rect image.Rectangle) {
	s.clipImage.clip = rect
	if s.Source == &s.clipImage.ColorFuncImage.Uniform {
		s.SetColor(s.clipImage.ColorFuncImage.Uniform.C)
	} else {
		s.SetColor(s.clipImage.ColorFuncImage.colorFunc)
	}
}

func (s *ScannerGV) set(a fixed.Point26_6) {
	if s.maxX < a.X {
		s.maxX = a.X
	}
	if s.maxY < a.Y {
		s.maxY = a.Y
	}
	if s.minX > a.X {
		s.minX = a.X
	}
	if s.minY > a.Y {
		s.minY = a.Y
	}
}

// scanEdge retains device-space lines until Draw knows the path's vertical
// extent. Curves have already been flattened by the rasterx filler/stroker.
type scanEdge struct {
	point fixed.Point26_6
	start bool
}

// Start starts a new path at the given point.
func (s *ScannerGV) Start(a fixed.Point26_6) {
	if len(s.edges) != 0 && s.edges[len(s.edges)-1].point != s.contourStart {
		s.openContour = true
	}
	s.contourStart = a
	s.set(a)
	s.edges = append(s.edges, scanEdge{point: a, start: true})
}

// Line adds a linear segment to the current curve.
func (s *ScannerGV) Line(b fixed.Point26_6) {
	s.set(b)
	s.edges = append(s.edges, scanEdge{point: b})
}

// Draw rasterizes only the scanline band touched by the path. Keeping the
// original X coordinates preserves antialiasing. Closed, in-bounds paths trim
// empty columns to their right; open/off-canvas paths retain the original width
// to preserve vector's clipping and overflow behavior.
// Y is translated by an integer number of pixels; source coordinates follow
// that translation so gradients, patterns and SetClip retain their origin.
func (s *ScannerGV) Draw() {
	if s.evenOdd {
		s.drawEvenOdd()
		return
	}
	if s.width <= 0 || s.height <= 0 {
		return
	}
	// A stroke may assemble a closed boundary from separate contour pieces.
	closed := !s.openContour && len(s.edges) > 0 && s.edges[len(s.edges)-1].point == s.contourStart
	if !closed {
		closed = closedContourPieces(s.edges)
	}
	top := int(s.minY>>6) - 1
	bottom := int((int64(s.maxY)+63)>>6) + 1
	if top < 0 {
		top = 0
	}
	// Align top to a 4-row multiple so (top * s.width) % 4 == 0 for every canvas
	// width, preserving x/image/vector's 4-lane amd64 SSE accumulation phase.
	top &^= 3
	if bottom > s.height {
		bottom = s.height
	}
	// Generic destinations such as NRGBA round-trip premultiplied colors
	// even at zero mask coverage. Preserve their existing full-image writes;
	// skipping untouched rows can otherwise change rounding of prior pixels.
	_, rgba := s.Dest.(*image.RGBA)
	_, alpha := s.Dest.(*image.Alpha)
	if !rgba && !alpha {
		top, bottom = 0, s.height
	} else if len(s.edges) == 0 {
		return
	}
	if bottom <= top {
		return
	}
	right := int((int64(s.maxX)+63)>>6) + 1
	if right > s.width {
		right = s.width
	}
	// Preserve upstream clipping/overflow behavior for off-canvas paths.
	if !closed || (!rgba && !alpha) || s.minX < 0 || s.minY < 0 || int64(s.maxX) > int64(s.width)*64 || int64(s.maxY) > int64(s.height)*64 {
		right = s.width
	}
	if right <= 0 {
		return
	}
	bandWidth := right
	rasterWidth := bandWidth
	if s.width > 512 && rasterWidth <= 512 {
		rasterWidth = 513
	}
	// Match s.width mod 4 (never exceeding s.width) so row starts land on the
	// same 4-float SSE lanes as full-canvas floatingAccumulateMaskSIMD on amd64.
	rasterWidth += (s.width - rasterWidth) & 3
	bandHeight := bottom - top
	rasterHeight := bandHeight
	// vector selects floating point arithmetic above 512 pixels on either
	// axis. Preserve the original mode for tall, narrow images as well as
	// wide ones, otherwise cropping could change antialiased edge coverage.
	if s.width <= 512 && s.height > 512 && rasterHeight <= 512 {
		rasterHeight = 513
	}
	s.r.Reset(rasterWidth, rasterHeight)
	for _, edge := range s.edges {
		x := float32(edge.point.X) / 64
		y := float32(int64(edge.point.Y)-int64(top)*64) / 64
		if edge.start {
			s.r.MoveTo(x, y)
		} else {
			s.r.LineTo(x, y)
		}
	}
	rect := s.Dest.Bounds()
	rect.Max.X = rect.Min.X + bandWidth
	rect.Min.Y += top
	rect.Max.Y = rect.Min.Y + bandHeight
	rect = rect.Intersect(s.Dest.Bounds())
	if rect.Empty() {
		return
	}
	s.r.Draw(s.Dest, rect, s.Source, s.Offset.Add(image.Pt(0, top)))
}

// Clear cancels any previous path while retaining storage for the next one.
func (s *ScannerGV) Clear() {
	s.edges = s.edges[:0]
	s.openContour = false
	s.contourStart = fixed.Point26_6{}
	const mxfi = fixed.Int26_6(math.MaxInt32)
	s.minX, s.minY, s.maxX, s.maxY = mxfi, mxfi, -mxfi, -mxfi
}

// SetBounds sets the maximum width and height and clears the current path.
func (s *ScannerGV) SetBounds(width, height int) {
	s.width, s.height = width, height
	s.Clear()
}

// NewScannerGV creates a new Scanner with the given bounds.
func NewScannerGV(width, height int, dest draw.Image,
	targ image.Rectangle) *ScannerGV {
	s := new(ScannerGV)
	s.SetBounds(width, height)
	s.Dest = dest
	s.Targ = targ
	s.clipImage = &ClipImage{}
	s.clipImage.ColorFuncImage.Uniform.C = &color.RGBA{255, 0, 0, 255}
	s.Source = &s.clipImage.ColorFuncImage.Uniform
	s.Offset = image.Point{0, 0}
	return s
}

// closedContourPieces recognizes directed, closed boundaries split across MoveTo
// operations (as produced by the stroker). Exact endpoint balances suffice: each
// incoming edge must have a matching outgoing edge. Do not reorder the edges;
// vector must accumulate coverage in the original order to preserve pixels.
// A bounded stack table avoids allocations and pathological endpoint growth.
// If more than 16 distinct unmatched endpoints are needed at once, decline the
// optimization and retain the original raster width.
func closedContourPieces(edges []scanEdge) bool {
	if len(edges) == 0 || !edges[0].start {
		return false
	}
	var endpoints [16]struct {
		point   fixed.Point26_6
		balance int
	}
	add := func(point fixed.Point26_6, delta int) bool {
		free := -1
		for i := range endpoints {
			entry := &endpoints[i]
			if entry.balance == 0 {
				if free < 0 {
					free = i
				}
				continue
			}
			if entry.point == point {
				entry.balance += delta
				return true
			}
		}
		if free < 0 {
			return false
		}
		endpoints[free].point, endpoints[free].balance = point, delta
		return true
	}
	first, last := edges[0].point, edges[0].point
	for _, edge := range edges[1:] {
		if edge.start {
			if first != last && (!add(first, 1) || !add(last, -1)) {
				return false
			}
			first = edge.point
		}
		last = edge.point
	}
	if first != last && (!add(first, 1) || !add(last, -1)) {
		return false
	}
	for _, entry := range endpoints {
		if entry.balance != 0 {
			return false
		}
	}
	return true
}
