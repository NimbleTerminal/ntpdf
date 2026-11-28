// Copyright (c) 2026 Neomantra Corp
// SPDX-License-Identifier: MIT

// Package raster rasterizes resolution-independent displaylist.Page data into
// *image.RGBA bitmaps using native/internal/rasterx.
package raster

import (
	"context"
	"errors"
	"image"
	"image/color"
	"image/draw"
	"math"

	"golang.org/x/image/math/fixed"

	"nimbleterminal.dev/ntpdf/native"
	"nimbleterminal.dev/ntpdf/native/displaylist"
	"nimbleterminal.dev/ntpdf/native/internal/rasterx"
)

// RenderPage rasterizes dl at dpi onto background bg, respecting budget limits.
func RenderPage(ctx context.Context, dl displaylist.Page, dpi int, bg color.RGBA, budget native.Budget) (*image.RGBA, error) {
	if dpi <= 0 {
		dpi = 150
	} else if dpi > 10_000 {
		dpi = 10_000
	}
	wPt, hPt := dl.RotatedSizePoints()
	if wPt <= 0 || hPt <= 0 || wPt > 1e7 || hPt > 1e7 || math.IsNaN(wPt) || math.IsNaN(hPt) || math.IsInf(wPt, 0) || math.IsInf(hPt, 0) {
		return nil, errors.New("native/raster: invalid PDF page dimensions")
	}

	effBudget := budget.Effective()
	maxPixels := effBudget.MaxImagePixels
	if budget.MaxImagePixels > 0 {
		maxPixels = budget.MaxImagePixels
	}
	if maxPixels <= 0 || maxPixels > 400_000_000 {
		maxPixels = 400_000_000
	}

	scale := float64(dpi) / 72.0
	rawW := math.Ceil(float64(float32(wPt)) * scale)
	rawH := math.Ceil(float64(float32(hPt)) * scale)
	if rawW*rawH > float64(maxPixels) {
		maxScale := math.Sqrt(float64(maxPixels) / (wPt * hPt))
		rawW = math.Max(1, math.Floor(wPt*maxScale))
		rawH = math.Max(1, math.Floor(hPt*maxScale))
	}
	wPx := max(1, int(rawW))
	hPx := max(1, int(rawH))
	if int64(wPx) > maxPixels/int64(hPx) {
		return nil, errors.New("native/raster: page dimensions exceed MaxImagePixels")
	}
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
	}

	dst := image.NewRGBA(image.Rect(0, 0, wPx, hPx))
	draw.Draw(dst, dst.Bounds(), image.NewUniform(bg), image.Point{}, draw.Src)
	if len(dl.Items) == 0 {
		return dst, nil
	}

	devMat := dl.DeviceMatrix(wPx, hPx)
	maxOps := effBudget.MaxOperators
	if budget.MaxOperators != 0 {
		maxOps = budget.MaxOperators
	}
	mem := newRasterMemTracker(maxPixels, budget.MaxImagePixels, maxOps)
	st := &surfaceState{
		ctx:    ctx,
		w:      wPx,
		h:      hPx,
		devMat: devMat,
		mem:    mem,
	}
	defer st.releaseScratch()

	pageLayer, releasePageLayer, err := st.allocRGBABuf(wPx, hPx)
	if err != nil {
		return nil, err
	}
	defer releasePageLayer()

	if err := st.drawItems(pageLayer, dl.Items); err != nil {
		return nil, err
	}
	for i := 0; i < len(dst.Pix); i += 4 {
		sa := uint32(pageLayer.Pix[i+3])
		if sa == 0 {
			continue
		}
		if sa == 255 {
			dst.Pix[i+0] = pageLayer.Pix[i+0]
			dst.Pix[i+1] = pageLayer.Pix[i+1]
			dst.Pix[i+2] = pageLayer.Pix[i+2]
			dst.Pix[i+3] = 255
			continue
		}
		inv := 255 - sa
		dst.Pix[i+0] = uint8(min(255, uint32(pageLayer.Pix[i+0])+(uint32(dst.Pix[i+0])*inv+127)/255))
		dst.Pix[i+1] = uint8(min(255, uint32(pageLayer.Pix[i+1])+(uint32(dst.Pix[i+1])*inv+127)/255))
		dst.Pix[i+2] = uint8(min(255, uint32(pageLayer.Pix[i+2])+(uint32(dst.Pix[i+2])*inv+127)/255))
		dst.Pix[i+3] = uint8(min(255, sa+(uint32(dst.Pix[i+3])*inv+127)/255))
	}
	return dst, nil
}

// rasterMemTracker bounds total simultaneously live raster surface, soft-mask,
// scratch, and clip-mask memory as well as cumulative draw operations across
// the root surface and all nested groups.
type rasterMemTracker struct {
	liveMaskPixels int64
	maxMaskPixels  int64
	liveBytes      int64
	maxBytes       int64
	ops            int64
	maxOps         int64
}

func newRasterMemTracker(maxPixels, explicitMaxPixels int64, maxOperators int) *rasterMemTracker {
	maxBytes := satMulMaskPixels(maxPixels, 32)
	const defaultLiveByteCap = 512 << 20 // 512 MiB cap for default/smaller pixel budgets
	if explicitMaxPixels <= 64_000_000 && maxBytes > defaultLiveByteCap {
		maxBytes = defaultLiveByteCap
	} else if explicitMaxPixels > 64_000_000 {
		raisedCap := max(int64(defaultLiveByteCap), satMulMaskPixels(maxPixels, 8))
		if maxBytes > raisedCap {
			maxBytes = raisedCap
		}
	}
	var maxOps int64
	if maxOperators > 0 {
		maxOps = min(8_000_000, satMulMaskPixels(int64(maxOperators), 4))
	}
	return &rasterMemTracker{
		maxMaskPixels: satMulMaskPixels(maxPixels, 8),
		maxBytes:      maxBytes,
		maxOps:        maxOps,
	}
}

func (m *rasterMemTracker) chargeOp() error {
	if m == nil || m.maxOps <= 0 {
		return nil
	}
	if m.ops >= m.maxOps {
		return errors.New("native/raster: raster operation count exceeds budget")
	}
	m.ops++
	return nil
}

func satMulMaskPixels(a, b int64) int64 {
	if a <= 0 || b <= 0 {
		return 0
	}
	if a > math.MaxInt64/b {
		return math.MaxInt64
	}
	return a * b
}

func (m *rasterMemTracker) allocBytes(n int64) error {
	if m == nil || n <= 0 {
		return nil
	}
	if m.maxBytes > 0 && (n > m.maxBytes || m.liveBytes > m.maxBytes-n) {
		return errors.New("native/raster: live surface memory exceeds budget")
	}
	m.liveBytes += n
	return nil
}

func (m *rasterMemTracker) freeBytes(n int64) {
	if m == nil || n <= 0 {
		return
	}
	if n >= m.liveBytes {
		m.liveBytes = 0
	} else {
		m.liveBytes -= n
	}
}

func (m *rasterMemTracker) allocMask(pixels int64) error {
	if m == nil || pixels <= 0 {
		return nil
	}
	if m.maxMaskPixels > 0 && (pixels > m.maxMaskPixels || m.liveMaskPixels > m.maxMaskPixels-pixels) {
		return errors.New("native/raster: live clip-mask memory exceeds budget")
	}
	if err := m.allocBytes(pixels); err != nil {
		return err
	}
	m.liveMaskPixels += pixels
	return nil
}

func (m *rasterMemTracker) freeMask(pixels int64) {
	if m == nil || pixels <= 0 {
		return
	}
	if pixels >= m.liveMaskPixels {
		m.liveMaskPixels = 0
	} else {
		m.liveMaskPixels -= pixels
	}
	m.freeBytes(pixels)
}

type surfaceState struct {
	ctx        context.Context
	w, h       int
	devMat     displaylist.Matrix
	clipStack  []*image.Alpha
	scratch    *image.RGBA
	groupAlpha []uint8
	shapeAlpha []uint8
	mem        *rasterMemTracker
}

func (s *surfaceState) allocRGBABuf(w, h int) (*image.RGBA, func(), error) {
	n := satMulMaskPixels(satMulMaskPixels(int64(w), int64(h)), 4)
	if err := s.mem.allocBytes(n); err != nil {
		return nil, func() {}, err
	}
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	released := false
	return img, func() {
		if !released {
			released = true
			s.mem.freeBytes(n)
		}
	}, nil
}

func (s *surfaceState) allocAlphaBuf(w, h int) (*image.Alpha, func(), error) {
	n := satMulMaskPixels(int64(w), int64(h))
	if err := s.mem.allocBytes(n); err != nil {
		return nil, func() {}, err
	}
	img := image.NewAlpha(image.Rect(0, 0, w, h))
	released := false
	return img, func() {
		if !released {
			released = true
			s.mem.freeBytes(n)
		}
	}, nil
}

func (s *surfaceState) allocByteSlice(n int) ([]uint8, func(), error) {
	if err := s.mem.allocBytes(int64(n)); err != nil {
		return nil, func() {}, err
	}
	buf := make([]uint8, n)
	released := false
	return buf, func() {
		if !released {
			released = true
			s.mem.freeBytes(int64(n))
		}
	}, nil
}

func (s *surfaceState) activeClip() *image.Alpha {
	if len(s.clipStack) == 0 {
		return nil
	}
	return s.clipStack[len(s.clipStack)-1]
}

func (s *surfaceState) popOneClip(minLen int) {
	if len(s.clipStack) > minLen {
		s.clipStack = s.clipStack[:len(s.clipStack)-1]
		s.mem.freeMask(int64(s.w) * int64(s.h))
	}
}

func (s *surfaceState) popClipsTo(minLen int) {
	for len(s.clipStack) > minLen {
		s.popOneClip(minLen)
	}
}

func (s *surfaceState) ensureScratch() (*image.RGBA, error) {
	if s.scratch == nil {
		n := satMulMaskPixels(satMulMaskPixels(int64(s.w), int64(s.h)), 4)
		if err := s.mem.allocBytes(n); err != nil {
			return nil, err
		}
		s.scratch = image.NewRGBA(image.Rect(0, 0, s.w, s.h))
	}
	return s.scratch, nil
}

func (s *surfaceState) releaseScratch() {
	if s.scratch != nil {
		s.scratch = nil
		s.mem.freeBytes(satMulMaskPixels(satMulMaskPixels(int64(s.w), int64(s.h)), 4))
	}
}

func (s *surfaceState) drawItems(dst *image.RGBA, items []displaylist.Item) error {
	baseClipLen := len(s.clipStack)
	defer s.popClipsTo(baseClipLen)

	var leafShapeBuf *image.RGBA
	var releaseLeafShape func()
	defer func() {
		if releaseLeafShape != nil {
			releaseLeafShape()
		}
	}()

	var childGroupShape []uint8
	var releaseChildShape func()
	defer func() {
		if releaseChildShape != nil {
			releaseChildShape()
		}
	}()

	recordLeafShape := func(it displaylist.Item) error {
		if s.shapeAlpha == nil {
			return nil
		}
		if leafShapeBuf == nil {
			var err error
			leafShapeBuf, releaseLeafShape, err = s.allocRGBABuf(s.w, s.h)
			if err != nil {
				return err
			}
		} else {
			clear(leafShapeBuf.Pix)
		}
		shapeItem := itemForKnockoutShape(it)
		shapeState := &surfaceState{
			ctx:       s.ctx,
			w:         s.w,
			h:         s.h,
			devMat:    s.devMat,
			clipStack: s.clipStack,
			mem:       s.mem,
		}
		err := shapeState.drawItems(leafShapeBuf, []displaylist.Item{shapeItem})
		shapeState.releaseScratch()
		if err != nil {
			return err
		}
		for idx := range s.shapeAlpha {
			fj := uint32(leafShapeBuf.Pix[idx*4+3])
			if fj == 0 {
				continue
			}
			prev := uint32(s.shapeAlpha[idx])
			s.shapeAlpha[idx] = uint8(min(255, prev+fj-(prev*fj+127)/255))
		}
		return nil
	}

	for _, it := range items {
		if s.ctx != nil {
			if err := s.ctx.Err(); err != nil {
				return err
			}
		}
		if err := s.mem.chargeOp(); err != nil {
			return err
		}
		switch it.Kind {
		case displaylist.ItemPushClip:
			if it.Clip != nil {
				if err := s.pushClip(*it.Clip, baseClipLen); err != nil {
					return err
				}
			}
		case displaylist.ItemPopClip:
			s.popOneClip(baseClipLen)
		case displaylist.ItemFillPath:
			if it.Fill != nil {
				if err := s.drawFill(dst, *it.Fill, true); err != nil {
					return err
				}
				if err := recordLeafShape(it); err != nil {
					return err
				}
			}
		case displaylist.ItemStrokePath:
			if it.Stroke != nil {
				if err := s.drawStroke(dst, *it.Stroke); err != nil {
					return err
				}
				if err := recordLeafShape(it); err != nil {
					return err
				}
			}
		case displaylist.ItemGlyphRun:
			if it.Glyphs != nil {
				if err := s.drawGlyphRun(dst, *it.Glyphs); err != nil {
					return err
				}
				if err := recordLeafShape(it); err != nil {
					return err
				}
			}
		case displaylist.ItemImage:
			if it.Image != nil {
				if err := s.drawImage(dst, *it.Image); err != nil {
					return err
				}
				if err := recordLeafShape(it); err != nil {
					return err
				}
			}
		case displaylist.ItemShading:
			if it.Shade != nil {
				if err := s.drawShadingOp(dst, *it.Shade); err != nil {
					return err
				}
				if err := recordLeafShape(it); err != nil {
					return err
				}
			}
		case displaylist.ItemGroup:
			if it.Group != nil {
				if s.shapeAlpha != nil {
					if childGroupShape == nil {
						var err error
						childGroupShape, releaseChildShape, err = s.allocByteSlice(s.w * s.h)
						if err != nil {
							return err
						}
					} else {
						clear(childGroupShape)
					}
					if err := s.drawGroupWithShape(dst, *it.Group, childGroupShape); err != nil {
						return err
					}
					unionAlphaSlice(s.shapeAlpha, childGroupShape)
				} else {
					if err := s.drawGroup(dst, *it.Group); err != nil {
						return err
					}
				}
			}
		default:
			return native.Decline("display-list item not yet enabled in rasterizer", native.FeatureImageRaw)
		}
	}
	return nil
}

func isAxisAlignedRectFloat(p displaylist.Path, m displaylist.Matrix) (float64, float64, float64, float64, bool) {
	if len(p.Verbs) != 5 || len(p.Points) < 4 {
		return 0, 0, 0, 0, false
	}
	if p.Verbs[0] != displaylist.VerbMoveTo ||
		p.Verbs[1] != displaylist.VerbLineTo ||
		p.Verbs[2] != displaylist.VerbLineTo ||
		p.Verbs[3] != displaylist.VerbLineTo ||
		p.Verbs[4] != displaylist.VerbClose {
		return 0, 0, 0, 0, false
	}
	var tp [4]displaylist.Point
	for i := 0; i < 4; i++ {
		tp[i] = m.Transform(p.Points[i])
	}
	const eps = 1e-4
	rectAligned := (math.Abs(tp[0].Y-tp[1].Y) < eps && math.Abs(tp[1].X-tp[2].X) < eps &&
		math.Abs(tp[2].Y-tp[3].Y) < eps && math.Abs(tp[3].X-tp[0].X) < eps) ||
		(math.Abs(tp[0].X-tp[1].X) < eps && math.Abs(tp[1].Y-tp[2].Y) < eps &&
			math.Abs(tp[2].X-tp[3].X) < eps && math.Abs(tp[3].Y-tp[0].Y) < eps)
	if !rectAligned {
		return 0, 0, 0, 0, false
	}
	minX, maxX := tp[0].X, tp[0].X
	minY, maxY := tp[0].Y, tp[0].Y
	for i := 1; i < 4; i++ {
		minX = min(minX, tp[i].X)
		maxX = max(maxX, tp[i].X)
		minY = min(minY, tp[i].Y)
		maxY = max(maxY, tp[i].Y)
	}
	if maxX <= minX || maxY <= minY {
		return 0, 0, 0, 0, false
	}
	return minX, minY, maxX, maxY, true
}

func isAxisAlignedRectPath(p displaylist.Path, m displaylist.Matrix) (int, int, int, int, bool) {
	const eps = 1e-4
	minX, minY, maxX, maxY, ok := isAxisAlignedRectFloat(p, m)
	if !ok {
		return 0, 0, 0, 0, false
	}
	return int(math.Floor(minX + eps)), int(math.Floor(minY + eps)),
		int(math.Ceil(maxX - eps)), int(math.Ceil(maxY - eps)), true
}

func (s *surfaceState) pushClip(cs displaylist.ClipScope, minOwnLen int) error {
	totalMat := s.devMat.Mul(cs.CTM)
	inPlace := cs.InPlace && len(s.clipStack) > minOwnLen
	if x0, y0, x1, y1, ok := isAxisAlignedRectPath(cs.Path, totalMat); ok {
		x0 = max(0, min(s.w, x0))
		y0 = max(0, min(s.h, y0))
		x1 = max(0, min(s.w, x1))
		y1 = max(0, min(s.h, y1))
		if inPlace {
			mask := s.clipStack[len(s.clipStack)-1]
			clear(mask.Pix[:y0*s.w])
			for y := y0; y < y1; y++ {
				row := y * s.w
				clear(mask.Pix[row : row+x0])
				clear(mask.Pix[row+x1 : row+s.w])
			}
			clear(mask.Pix[y1*s.w:])
			return nil
		}
		if err := s.mem.allocMask(int64(s.w) * int64(s.h)); err != nil {
			return err
		}
		mask := image.NewAlpha(image.Rect(0, 0, s.w, s.h))
		parent := s.activeClip()
		for y := y0; y < y1; y++ {
			row := y * s.w
			if parent == nil {
				for x := x0; x < x1; x++ {
					mask.Pix[row+x] = 255
				}
			} else {
				for x := x0; x < x1; x++ {
					mask.Pix[row+x] = parent.Pix[row+x]
				}
			}
		}
		s.clipStack = append(s.clipStack, mask)
		return nil
	}
	tmp, err := s.ensureScratch()
	if err != nil {
		return err
	}
	clear(tmp.Pix)

	scanner := rasterx.NewScannerGV(s.w, s.h, tmp, tmp.Bounds())
	filler := rasterx.NewFiller(s.w, s.h, scanner)
	filler.SetWinding(cs.Rule == displaylist.FillNonZero)
	filler.SetColor(color.RGBA{255, 255, 255, 255})
	feedTransformedPath(filler, cs.Path, totalMat)
	filler.Draw()

	if inPlace {
		mask := s.clipStack[len(s.clipStack)-1]
		for i := 0; i < len(mask.Pix); i++ {
			pa := uint32(mask.Pix[i])
			if pa != 0 {
				a := uint32(tmp.Pix[i*4+3])
				mask.Pix[i] = uint8((a*pa + 127) / 255)
			}
		}
		return nil
	}
	if err := s.mem.allocMask(int64(s.w) * int64(s.h)); err != nil {
		return err
	}
	mask := image.NewAlpha(image.Rect(0, 0, s.w, s.h))
	parent := s.activeClip()
	if parent == nil {
		for i := 0; i < len(mask.Pix); i++ {
			mask.Pix[i] = tmp.Pix[i*4+3]
		}
	} else {
		for i := 0; i < len(mask.Pix); i++ {
			a := uint32(tmp.Pix[i*4+3])
			pa := uint32(parent.Pix[i])
			mask.Pix[i] = uint8((a*pa + 127) / 255)
		}
	}
	s.clipStack = append(s.clipStack, mask)
	return nil
}

func (s *surfaceState) drawFill(dst *image.RGBA, fp displaylist.FillPath, snapRect bool) error {
	totalMat := s.devMat.Mul(fp.CTM)
	if fp.Paint.Kind != displaylist.PaintSolid {
		tmp, releaseTmp, err := s.allocRGBABuf(s.w, s.h)
		if err != nil {
			return err
		}
		defer releaseTmp()
		scanner := rasterx.NewScannerGV(s.w, s.h, tmp, tmp.Bounds())
		filler := rasterx.NewFiller(s.w, s.h, scanner)
		filler.SetWinding(fp.Rule == displaylist.FillNonZero)
		filler.SetColor(color.RGBA{255, 255, 255, 255})
		feedTransformedPath(filler, fp.Path, totalMat)
		filler.Draw()
		shapeMask, releaseShape, err := s.allocAlphaBuf(s.w, s.h)
		if err != nil {
			return err
		}
		defer releaseShape()
		for i := 0; i < len(shapeMask.Pix); i++ {
			shapeMask.Pix[i] = tmp.Pix[i*4+3]
		}
		releaseTmp()
		return s.paintComplexPaint(dst, fp.Paint, fp.Blend, fp.SoftMask, shapeMask)
	}

	col := paintPremulRGBA(fp.Paint)
	if col.A == 0 {
		return nil
	}
	clip := s.activeClip()
	needsGeneral := (fp.Blend != "" && fp.Blend != displaylist.BlendNormal && fp.Blend != "Compatible") ||
		fp.SoftMask != nil || s.groupAlpha != nil

	// Match PDFium default fill_options.rect_aa = false on standalone rectangular
	// path fills (preventing subpixel conflation seams between abutting swatches).
	if snapRect && !needsGeneral {
		if minX, minY, maxX, maxY, ok := isAxisAlignedRectFloat(fp.Path, totalMat); ok {
			x0 := max(0, min(s.w, int(math.Ceil(minX-0.5))))
			y0 := max(0, min(s.h, int(math.Ceil(minY-0.5))))
			x1 := max(0, min(s.w, int(math.Ceil(maxX-0.5))))
			y1 := max(0, min(s.h, int(math.Ceil(maxY-0.5))))
			if x1 > x0 && y1 > y0 {
				fillClippedPremulRect(dst, x0, y0, x1, y1, col, clip)
				return nil
			}
		}
	}

	bx0, by0, bx1, by1, ok := pathDeviceBounds(fp.Path, totalMat, 2.0, s.w, s.h)
	if !ok {
		return nil
	}
	subW, subH := bx1-bx0, by1-by0

	var smAlpha *image.Alpha
	if needsGeneral && fp.SoftMask != nil {
		var releaseSM func()
		var err error
		smAlpha, releaseSM, err = s.evalSoftMask(fp.SoftMask)
		if err != nil {
			return err
		}
		defer releaseSM()
	}

	target := dst
	if clip != nil || needsGeneral {
		var err error
		target, err = s.ensureScratch()
		if err != nil {
			return err
		}
		clearRectRGBA(target, bx0, by0, bx1, by1)
	}
	subTarget := subRGBA(target, bx0, by0, bx1, by1)

	scanner := rasterx.NewScannerGV(subW, subH, subTarget, subTarget.Bounds())
	filler := rasterx.NewFiller(subW, subH, scanner)
	filler.SetWinding(fp.Rule == displaylist.FillNonZero)
	filler.SetColor(col)
	feedTransformedPathOffset(filler, fp.Path, totalMat, bx0, by0)
	filler.Draw()

	if needsGeneral {
		compositePremulLayerBlend(dst, target, 1.0, fp.Blend, clip, smAlpha, bx0, by0, bx1, by1, s.groupAlpha)
		return nil
	}
	if clip != nil {
		compositeMaskedOverRect(dst, target, clip, bx0, by0, bx1, by1)
	}
	return nil
}

func fillClippedPremulRect(dst *image.RGBA, x0, y0, x1, y1 int, col color.RGBA, clip *image.Alpha) {
	sa := uint32(col.A)
	if sa == 0 || x1 <= x0 || y1 <= y0 {
		return
	}
	for y := y0; y < y1; y++ {
		row := y * dst.Stride
		crow := y * (dst.Bounds().Dx())
		for x := x0; x < x1; x++ {
			ca := uint32(255)
			if clip != nil {
				ca = uint32(clip.Pix[crow+x])
				if ca == 0 {
					continue
				}
			}
			di := row + x*4
			if sa == 255 && ca == 255 {
				dst.Pix[di+0] = col.R
				dst.Pix[di+1] = col.G
				dst.Pix[di+2] = col.B
				dst.Pix[di+3] = 255
			} else {
				sr := (uint32(col.R)*ca + 127) / 255
				sg := (uint32(col.G)*ca + 127) / 255
				sb := (uint32(col.B)*ca + 127) / 255
				effA := (sa*ca + 127) / 255
				inv := 255 - effA
				dst.Pix[di+0] = uint8(min(255, sr+(uint32(dst.Pix[di+0])*inv+127)/255))
				dst.Pix[di+1] = uint8(min(255, sg+(uint32(dst.Pix[di+1])*inv+127)/255))
				dst.Pix[di+2] = uint8(min(255, sb+(uint32(dst.Pix[di+2])*inv+127)/255))
				dst.Pix[di+3] = uint8(min(255, effA+(uint32(dst.Pix[di+3])*inv+127)/255))
			}
		}
	}
}

func (s *surfaceState) drawStroke(dst *image.RGBA, sp displaylist.StrokePath) error {
	isComplex := sp.Paint.Kind != displaylist.PaintSolid
	col := color.RGBA{255, 255, 255, 255}
	if !isComplex {
		col = paintPremulRGBA(sp.Paint)
		if col.A == 0 {
			return nil
		}
	}
	totalMat := s.devMat.Mul(sp.CTM)
	sx := math.Hypot(totalMat[0], totalMat[1])
	sy := math.Hypot(totalMat[2], totalMat[3])
	preScale := max(sx, sy, 1.0)
	if math.IsNaN(preScale) || math.IsInf(preScale, 0) {
		return nil
	}

	// Pre-scale user coordinates by isotropic scalar preScale > 0 so Dasher
	// operates in right-handed coordinates at full 26.6 fixed-point resolution,
	// then map emitted stroke contours through totalMat * (1/preScale) into pixels.
	invPre := 1.0 / preScale
	postMat := displaylist.Matrix{
		totalMat[0] * invPre,
		totalMat[1] * invPre,
		totalMat[2] * invPre,
		totalMat[3] * invPre,
		totalMat[4],
		totalMat[5],
	}

	// Enforce minimum 1-device-pixel stroke width (ISO 32000-2 §8.4.3.2 hairline &
	// §10.6.3 stroke adjustment, matching PDFium RasterizeStroke std::max(width, unit)).
	avgDev := max(0.5*(sx+sy), 1e-6)
	minWidthScaled := (1.0 / avgDev) * preScale
	widthScaled := max(sp.Stroke.Width*preScale, minWidthScaled)

	miter := max(1.0, sp.Stroke.MiterLimit)
	var capFn rasterx.CapFunc
	switch sp.Stroke.Cap {
	case displaylist.CapRound:
		capFn = rasterx.RoundCap
	case displaylist.CapSquare:
		capFn = rasterx.SquareCap
	default:
		capFn = rasterx.ButtCap
	}

	jm := rasterx.Miter
	gp := rasterx.FlatGap
	switch sp.Stroke.Join {
	case displaylist.JoinRound:
		jm = rasterx.Round
		gp = rasterx.RoundGap
	case displaylist.JoinBevel:
		jm = rasterx.Bevel
		gp = rasterx.FlatGap
	}

	var dashes []float64
	dashPhase := 0.0
	if len(sp.Stroke.DashArray) > 0 {
		sum := 0.0
		dashes = make([]float64, len(sp.Stroke.DashArray))
		for i, d := range sp.Stroke.DashArray {
			sd := max(0, d*preScale)
			dashes[i] = sd
			sum += sd
		}
		if sum > 0 {
			period := sum
			if len(dashes)%2 == 1 {
				period = 2 * sum
			}
			dashPhase = math.Mod(sp.Stroke.DashPhase*preScale, period)
			if dashPhase < 0 {
				dashPhase += period
			}
		} else {
			dashes = nil
		}
	}

	clip := s.activeClip()
	needsGeneral := (sp.Blend != "" && sp.Blend != displaylist.BlendNormal && sp.Blend != "Compatible") ||
		sp.SoftMask != nil || s.groupAlpha != nil

	devHalfW := 0.5 * (widthScaled * invPre) * max(sx, sy, 1.0)
	strokePad := devHalfW*min(miter, 16.0) + 4.0
	bx0, by0, bx1, by1, ok := pathDeviceBounds(sp.Path, totalMat, strokePad, s.w, s.h)
	if !ok {
		return nil
	}
	subW, subH := bx1-bx0, by1-by0

	var smAlpha *image.Alpha
	if !isComplex && needsGeneral && sp.SoftMask != nil {
		var releaseSM func()
		var err error
		smAlpha, releaseSM, err = s.evalSoftMask(sp.SoftMask)
		if err != nil {
			return err
		}
		defer releaseSM()
	}

	target := dst
	var releaseComplexTarget func()
	if isComplex {
		var err error
		target, releaseComplexTarget, err = s.allocRGBABuf(s.w, s.h)
		if err != nil {
			return err
		}
		defer releaseComplexTarget()
	} else if clip != nil || needsGeneral {
		var err error
		target, err = s.ensureScratch()
		if err != nil {
			return err
		}
		clearRectRGBA(target, bx0, by0, bx1, by1)
	}
	subTarget := subRGBA(target, bx0, by0, bx1, by1)

	baseScanner := rasterx.NewScannerGV(subW, subH, subTarget, subTarget.Bounds())
	tScanner := &transformScanner{Scanner: baseScanner, m: postMat, ox: bx0, oy: by0}
	dasher := rasterx.NewDasher(s.w, s.h, tScanner)
	dasher.SetColor(col)
	dasher.SetStroke(
		floatToFixed(widthScaled),
		floatToFixed(miter),
		capFn,
		capFn,
		gp,
		jm,
		dashes,
		dashPhase,
	)

	scaleMat := displaylist.Matrix{preScale, 0, 0, preScale, 0, 0}
	feedPathForStroke(dasher, sp.Path, scaleMat)
	dasher.Draw()

	if isComplex {
		shapeMask, releaseShape, err := s.allocAlphaBuf(s.w, s.h)
		if err != nil {
			return err
		}
		defer releaseShape()
		for y := by0; y < by1; y++ {
			for x := bx0; x < bx1; x++ {
				i := y*s.w + x
				shapeMask.Pix[i] = target.Pix[i*4+3]
			}
		}
		releaseComplexTarget()
		return s.paintComplexPaint(dst, sp.Paint, sp.Blend, sp.SoftMask, shapeMask)
	}
	if needsGeneral {
		compositePremulLayerBlend(dst, target, 1.0, sp.Blend, clip, smAlpha, bx0, by0, bx1, by1, s.groupAlpha)
		return nil
	}
	if clip != nil {
		compositeMaskedOverRect(dst, target, clip, bx0, by0, bx1, by1)
	}
	return nil
}

func (s *surfaceState) drawGlyphRun(dst *image.RGBA, gr displaylist.GlyphRun) error {
	doFill := gr.RenderMode == displaylist.TextFill ||
		gr.RenderMode == displaylist.TextFillStroke ||
		gr.RenderMode == displaylist.TextFillClip ||
		gr.RenderMode == displaylist.TextFillStrokeClip
	doStroke := gr.RenderMode == displaylist.TextStroke ||
		gr.RenderMode == displaylist.TextFillStroke ||
		gr.RenderMode == displaylist.TextStrokeClip ||
		gr.RenderMode == displaylist.TextFillStrokeClip

	// Execute Type 3 glyph sub-display-lists when present
	for _, g := range gr.Glyphs {
		if len(g.Type3Ops) > 0 && gr.RenderMode != displaylist.TextInvisible && gr.RenderMode != displaylist.TextClipOnly {
			if err := s.drawItems(dst, g.Type3Ops); err != nil {
				return err
			}
		}
	}

	if !doFill && !doStroke {
		return nil
	}

	var combined displaylist.Path
	for _, g := range gr.Glyphs {
		if g.Outline == nil || len(g.Outline.Verbs) == 0 {
			continue
		}
		combined.Verbs = append(combined.Verbs, g.Outline.Verbs...)
		combined.Points = append(combined.Points, g.Outline.Points...)
	}
	if len(combined.Verbs) == 0 {
		return nil
	}

	if doFill {
		if err := s.drawFill(dst, displaylist.FillPath{
			Path:     combined,
			Rule:     displaylist.FillNonZero,
			CTM:      displaylist.Identity(),
			Paint:    gr.Fill,
			Blend:    gr.Blend,
			AIS:      gr.AIS,
			SoftMask: gr.SoftMask,
		}, false); err != nil {
			return err
		}
	}
	if doStroke {
		strokeStyle := gr.StrokeStyle
		// Scale user-space stroke width & dashes into page space to match page-space glyph outlines
		ctmScale := 0.5 * (math.Hypot(gr.CTM[0], gr.CTM[1]) + math.Hypot(gr.CTM[2], gr.CTM[3]))
		if ctmScale > 0 {
			strokeStyle.Width *= ctmScale
			if len(strokeStyle.DashArray) > 0 {
				da := make([]float64, len(strokeStyle.DashArray))
				for i, v := range strokeStyle.DashArray {
					da[i] = v * ctmScale
				}
				strokeStyle.DashArray = da
				strokeStyle.DashPhase *= ctmScale
			}
		}
		if err := s.drawStroke(dst, displaylist.StrokePath{
			Path:     combined,
			Stroke:   strokeStyle,
			CTM:      displaylist.Identity(),
			Paint:    gr.Stroke,
			Blend:    gr.Blend,
			AIS:      gr.AIS,
			SoftMask: gr.SoftMask,
		}); err != nil {
			return err
		}
	}
	return nil
}

// transformScanner transforms contour vertices from Dasher's pre-scaled
// right-handed user space into final device pixel coordinates on ScannerGV.
type transformScanner struct {
	rasterx.Scanner
	m      displaylist.Matrix
	ox, oy int
}

func (ts *transformScanner) mapPt(p fixed.Point26_6) fixed.Point26_6 {
	x := float64(p.X) / 64.0
	y := float64(p.Y) / 64.0
	dx := ts.m[0]*x + ts.m[2]*y + ts.m[4]
	dy := ts.m[1]*x + ts.m[3]*y + ts.m[5]
	return fixed.Point26_6{
		X: floatToFixed(dx) - fixed.Int26_6(ts.ox)<<6,
		Y: floatToFixed(dy) - fixed.Int26_6(ts.oy)<<6,
	}
}

func (ts *transformScanner) Start(a fixed.Point26_6) {
	ts.Scanner.Start(ts.mapPt(a))
}

func (ts *transformScanner) Line(b fixed.Point26_6) {
	ts.Scanner.Line(ts.mapPt(b))
}

func feedTransformedPath(adder rasterx.Adder, p displaylist.Path, m displaylist.Matrix) {
	feedTransformedPathOffset(adder, p, m, 0, 0)
}

func feedTransformedPathOffset(adder rasterx.Adder, p displaylist.Path, m displaylist.Matrix, ox, oy int) {
	fx := fixed.Int26_6(ox) << 6
	fy := fixed.Int26_6(oy) << 6
	toFix := func(pt displaylist.Point) fixed.Point26_6 {
		return fixed.Point26_6{
			X: floatToFixed(pt.X) - fx,
			Y: floatToFixed(pt.Y) - fy,
		}
	}
	pi := 0
	inSub := false
	for _, v := range p.Verbs {
		switch v {
		case displaylist.VerbMoveTo:
			if inSub {
				adder.Stop(false)
			}
			pt := m.Transform(p.Points[pi])
			pi++
			adder.Start(toFix(pt))
			inSub = true
		case displaylist.VerbLineTo:
			pt := m.Transform(p.Points[pi])
			pi++
			if !inSub {
				adder.Start(toFix(pt))
				inSub = true
			} else {
				adder.Line(toFix(pt))
			}
		case displaylist.VerbQuadTo:
			c := m.Transform(p.Points[pi])
			e := m.Transform(p.Points[pi+1])
			pi += 2
			if inSub {
				adder.QuadBezier(toFix(c), toFix(e))
			}
		case displaylist.VerbCubicTo:
			c1 := m.Transform(p.Points[pi])
			c2 := m.Transform(p.Points[pi+1])
			e := m.Transform(p.Points[pi+2])
			pi += 3
			if inSub {
				adder.CubeBezier(toFix(c1), toFix(c2), toFix(e))
			}
		case displaylist.VerbClose:
			if inSub {
				adder.Stop(true)
				inSub = false
			}
		}
	}
	if inSub {
		adder.Stop(false)
	}
}

func pathDeviceBounds(p displaylist.Path, m displaylist.Matrix, pad float64, maxW, maxH int) (int, int, int, int, bool) {
	if len(p.Points) == 0 || maxW <= 0 || maxH <= 0 {
		return 0, 0, 0, 0, false
	}
	pt0 := m.Transform(p.Points[0])
	minX, maxX := pt0.X, pt0.X
	minY, maxY := pt0.Y, pt0.Y
	for i := 1; i < len(p.Points); i++ {
		pt := m.Transform(p.Points[i])
		if pt.X < minX {
			minX = pt.X
		}
		if pt.X > maxX {
			maxX = pt.X
		}
		if pt.Y < minY {
			minY = pt.Y
		}
		if pt.Y > maxY {
			maxY = pt.Y
		}
	}
	if math.IsNaN(minX) || math.IsNaN(minY) || math.IsNaN(maxX) || math.IsNaN(maxY) {
		return 0, 0, 0, 0, false
	}
	x0 := max(0, min(maxW, int(math.Floor(minX-pad))))
	y0 := max(0, min(maxH, int(math.Floor(minY-pad))))
	x1 := max(0, min(maxW, int(math.Ceil(maxX+pad))))
	y1 := max(0, min(maxH, int(math.Ceil(maxY+pad))))
	if x1 <= x0 || y1 <= y0 {
		return 0, 0, 0, 0, false
	}
	return x0, y0, x1, y1, true
}

func subRGBA(img *image.RGBA, x0, y0, x1, y1 int) *image.RGBA {
	return &image.RGBA{
		Pix:    img.Pix[y0*img.Stride+x0*4:],
		Stride: img.Stride,
		Rect:   image.Rect(0, 0, x1-x0, y1-y0),
	}
}

func compositeMaskedOverRect(dst, src *image.RGBA, mask *image.Alpha, x0, y0, x1, y1 int) {
	w := mask.Bounds().Dx()
	for y := y0; y < y1; y++ {
		mRow := y * w
		pRow := y * dst.Stride
		for x := x0; x < x1; x++ {
			ma := uint32(mask.Pix[mRow+x])
			if ma == 0 {
				continue
			}
			po := pRow + x*4
			sa := (uint32(src.Pix[po+3]) * ma) / 255
			if sa == 0 {
				continue
			}
			sr := (uint32(src.Pix[po+0])*ma + 127) / 255
			sg := (uint32(src.Pix[po+1])*ma + 127) / 255
			sb := (uint32(src.Pix[po+2])*ma + 127) / 255

			inv := 255 - sa
			dst.Pix[po+0] = uint8(min(255, sr+(uint32(dst.Pix[po+0])*inv+127)/255))
			dst.Pix[po+1] = uint8(min(255, sg+(uint32(dst.Pix[po+1])*inv+127)/255))
			dst.Pix[po+2] = uint8(min(255, sb+(uint32(dst.Pix[po+2])*inv+127)/255))
			dst.Pix[po+3] = uint8(min(255, sa+(uint32(dst.Pix[po+3])*inv+127)/255))
		}
	}
}

func feedPathForStroke(dasher *rasterx.Dasher, p displaylist.Path, m displaylist.Matrix) {
	feedTransformedPath(dasher, p, m)
}

func compositeMaskedOver(dst, src *image.RGBA, mask *image.Alpha) {
	n := len(mask.Pix)
	for i := 0; i < n; i++ {
		ma := uint32(mask.Pix[i])
		if ma == 0 {
			continue
		}
		po := i * 4
		sa := (uint32(src.Pix[po+3]) * ma) / 255
		if sa == 0 {
			continue
		}
		sr := (uint32(src.Pix[po+0])*ma + 127) / 255
		sg := (uint32(src.Pix[po+1])*ma + 127) / 255
		sb := (uint32(src.Pix[po+2])*ma + 127) / 255

		inv := 255 - sa
		dst.Pix[po+0] = uint8(min(255, sr+(uint32(dst.Pix[po+0])*inv+127)/255))
		dst.Pix[po+1] = uint8(min(255, sg+(uint32(dst.Pix[po+1])*inv+127)/255))
		dst.Pix[po+2] = uint8(min(255, sb+(uint32(dst.Pix[po+2])*inv+127)/255))
		dst.Pix[po+3] = uint8(min(255, sa+(uint32(dst.Pix[po+3])*inv+127)/255))
	}
}

func paintPremulRGBA(p displaylist.Paint) color.RGBA {
	a := clamp01(p.Alpha)
	r := clamp01(p.Color.R) * a
	g := clamp01(p.Color.G) * a
	b := clamp01(p.Color.B) * a
	return color.RGBA{
		R: uint8(r*255 + 0.5),
		G: uint8(g*255 + 0.5),
		B: uint8(b*255 + 0.5),
		A: uint8(a*255 + 0.5),
	}
}

func clamp01(v float32) float32 {
	if v <= 0 {
		return 0
	}
	if v >= 1 {
		return 1
	}
	return v
}

func ptToFixed(pt displaylist.Point) fixed.Point26_6 {
	return fixed.Point26_6{
		X: floatToFixed(pt.X),
		Y: floatToFixed(pt.Y),
	}
}

func floatToFixed(v float64) fixed.Int26_6 {
	const limit = float64(1 << 24)
	if v > limit {
		v = limit
	} else if v < -limit {
		v = -limit
	}
	return fixed.Int26_6(math.Round(v * 64.0))
}
