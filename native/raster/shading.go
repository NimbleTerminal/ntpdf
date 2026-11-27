// Copyright (c) 2026 Neomantra Corp
// SPDX-License-Identifier: MIT

package raster

import (
	"image"
	"image/color"
	"math"

	"github.com/srwiley/rasterx"

	"nimbleterminal.dev/ntpdf/native/displaylist"
)

func (s *surfaceState) drawShadingOp(dst *image.RGBA, sd displaylist.ShadingDraw) error {
	if sd.Shading == nil {
		return nil
	}
	return s.paintShadingInto(dst, sd.Shading, sd.CTM, sd.Alpha, s.activeClip())
}

// paintComplexPaint renders a PaintPattern or PaintShading clipped to shapeMask
// (intersected with the active clip stack) onto dst.
func (s *surfaceState) paintComplexPaint(dst *image.RGBA, paint displaylist.Paint, shapeMask *image.Alpha) error {
	combinedMask := shapeMask
	if parentClip := s.activeClip(); parentClip != nil {
		inter := image.NewAlpha(image.Rect(0, 0, s.w, s.h))
		for i := 0; i < len(inter.Pix); i++ {
			inter.Pix[i] = uint8((uint32(shapeMask.Pix[i])*uint32(parentClip.Pix[i]) + 127) / 255)
		}
		combinedMask = inter
	}

	switch paint.Kind {
	case displaylist.PaintShading:
		if paint.Shading == nil {
			return nil
		}
		ctm := displaylist.Identity()
		if paint.Shading.UsePatternM {
			ctm = paint.Shading.Matrix
		}
		return s.paintShadingInto(dst, paint.Shading, ctm, paint.Alpha, combinedMask)

	case displaylist.PaintPattern:
		if paint.Pattern == nil {
			return nil
		}
		return s.paintTilingPatternInto(dst, paint.Pattern, paint.Alpha, combinedMask)
	}
	return nil
}

func (s *surfaceState) paintTilingPatternInto(
	dst *image.RGBA,
	pat *displaylist.TilingPattern,
	alpha float32,
	mask *image.Alpha,
) error {
	if pat == nil || pat.XStep <= 0 || pat.YStep <= 0 || len(pat.CellItems) == 0 {
		return nil
	}
	aScale := clamp01(alpha)
	if aScale <= 0 {
		return nil
	}

	// Find active pixel bounds of mask so we only tile across the visible region
	mx0, my0, mx1, my1 := s.w, s.h, 0, 0
	if mask != nil {
		for y := 0; y < s.h; y++ {
			row := y * s.w
			for x := 0; x < s.w; x++ {
				if mask.Pix[row+x] > 0 {
					if x < mx0 {
						mx0 = x
					}
					if x+1 > mx1 {
						mx1 = x + 1
					}
					if y < my0 {
						my0 = y
					}
					if y+1 > my1 {
						my1 = y + 1
					}
				}
			}
		}
		if mx1 <= mx0 || my1 <= my0 {
			return nil
		}
	} else {
		mx0, my0, mx1, my1 = 0, 0, s.w, s.h
	}

	patToDev := s.devMat.Mul(pat.Matrix)
	bb := pat.BBox.Normalize()

	// Axis-aligned non-overlapping cell bitmap path matching PDFium's
	// CPDF_TilingPattern GetOuterRect constant-spacing tile cache
	// (stepW = ceil(|XStep*sx|), stepH = ceil(|YStep*sy|) anchored at (bb.X0, bb.Y0)).
	if math.Abs(patToDev[1]) < 1e-6 && math.Abs(patToDev[2]) < 1e-6 &&
		bb.Width() > 0 && bb.Height() > 0 &&
		bb.Width() <= pat.XStep+1e-4 && bb.Height() <= pat.YStep+1e-4 {
		stepW := max(1, min(2048, int(math.Ceil(math.Abs(pat.XStep*patToDev[0])-1e-5))))
		stepH := max(1, min(2048, int(math.Ceil(math.Abs(pat.YStep*patToDev[3])-1e-5))))
		sx := float64(stepW) / pat.XStep
		sy := -float64(stepH) / pat.YStep
		if patToDev[0] < 0 {
			sx = -sx
		}
		if patToDev[3] > 0 {
			sy = -sy
		}
		var tx, ty float64
		if sx > 0 {
			tx = -bb.X0 * sx
		} else {
			tx = -(bb.X0 + pat.XStep) * sx
		}
		if sy < 0 {
			ty = -(bb.Y0 + pat.YStep) * sy
		} else {
			ty = -bb.Y0 * sy
		}

		cellTile := image.NewRGBA(image.Rect(0, 0, stepW, stepH))
		cellState := &surfaceState{
			ctx:    s.ctx,
			w:      stepW,
			h:      stepH,
			devMat: displaylist.Matrix{sx, 0, 0, sy, tx, ty},
		}
		if bb.Width() < pat.XStep-1e-4 || bb.Height() < pat.YStep-1e-4 {
			var cellClip displaylist.Path
			cellClip.AddRect(bb.X0, bb.Y0, bb.Width(), bb.Height())
			cellState.pushClip(displaylist.ClipScope{
				Path: cellClip,
				Rule: displaylist.FillNonZero,
				CTM:  displaylist.Identity(),
			})
		}
		if err := cellState.drawItems(cellTile, pat.CellItems); err != nil {
			return err
		}

		origDev := patToDev.Transform(displaylist.Point{X: bb.X0, Y: bb.Y0})
		ox := int(math.Round(origDev.X))
		oy := int(math.Round(origDev.Y))

		layer := image.NewRGBA(image.Rect(0, 0, s.w, s.h))
		for py := my0; py < my1; py++ {
			tyIdx := ((py - oy) % stepH + stepH) % stepH
			for px := mx0; px < mx1; px++ {
				if mask != nil && mask.Pix[py*s.w+px] == 0 {
					continue
				}
				txIdx := ((px - ox) % stepW + stepW) % stepW
				si := (tyIdx*stepW + txIdx) * 4
				di := (py*s.w + px) * 4
				layer.Pix[di+0] = cellTile.Pix[si+0]
				layer.Pix[di+1] = cellTile.Pix[si+1]
				layer.Pix[di+2] = cellTile.Pix[si+2]
				layer.Pix[di+3] = cellTile.Pix[si+3]
			}
		}
		compositeLayerAlphaMask(dst, layer, aScale, mask, mx0, my0, mx1, my1)
		return nil
	}

	devToPat, ok := invertMatrix(patToDev)
	if !ok {
		return nil
	}

	// Map the 4 corners of the visible device box back into pattern space
	dc := [4]displaylist.Point{
		devToPat.Transform(displaylist.Point{X: float64(mx0), Y: float64(my0)}),
		devToPat.Transform(displaylist.Point{X: float64(mx1), Y: float64(my0)}),
		devToPat.Transform(displaylist.Point{X: float64(mx1), Y: float64(my1)}),
		devToPat.Transform(displaylist.Point{X: float64(mx0), Y: float64(my1)}),
	}
	pMinX, pMaxX := dc[0].X, dc[0].X
	pMinY, pMaxY := dc[0].Y, dc[0].Y
	for _, pt := range dc[1:] {
		pMinX = min(pMinX, pt.X)
		pMaxX = max(pMaxX, pt.X)
		pMinY = min(pMinY, pt.Y)
		pMaxY = max(pMaxY, pt.Y)
	}

	ix0 := int(math.Floor((pMinX - bb.X1) / pat.XStep))
	ix1 := int(math.Ceil((pMaxX - bb.X0) / pat.XStep))
	iy0 := int(math.Floor((pMinY - bb.Y1) / pat.YStep))
	iy1 := int(math.Ceil((pMaxY - bb.Y0) / pat.YStep))

	// Cap total tile replications to guard hostile tiny XStep/YStep bombs
	if (ix1-ix0+1)*(iy1-iy0+1) > 16384 {
		span := 128
		ix1 = min(ix1, ix0+span)
		iy1 = min(iy1, iy0+span)
	}

	layer := image.NewRGBA(image.Rect(0, 0, s.w, s.h))
	var cellClipPath displaylist.Path
	cellClipPath.AddRect(bb.X0, bb.Y0, bb.Width(), bb.Height())

	for iy := iy0; iy <= iy1; iy++ {
		for ix := ix0; ix <= ix1; ix++ {
			tx := float64(ix) * pat.XStep
			ty := float64(iy) * pat.YStep
			tileDevMat := patToDev.Mul(displaylist.Matrix{1, 0, 0, 1, tx, ty})
			tileState := &surfaceState{
				ctx:    s.ctx,
				w:      s.w,
				h:      s.h,
				devMat: tileDevMat,
			}
			tileState.pushClip(displaylist.ClipScope{
				Path: cellClipPath,
				Rule: displaylist.FillNonZero,
				CTM:  displaylist.Identity(),
			})
			if err := tileState.drawItems(layer, pat.CellItems); err != nil {
				return err
			}
		}
	}

	compositeLayerAlphaMask(dst, layer, aScale, mask, mx0, my0, mx1, my1)
	return nil
}

func (s *surfaceState) paintShadingInto(
	dst *image.RGBA,
	sh *displaylist.Shading,
	ctm displaylist.Matrix,
	alpha float32,
	mask *image.Alpha,
) error {
	aScale := clamp01(alpha)
	if aScale <= 0 {
		return nil
	}

	// Intersect optional shading /BBox with mask
	effectiveMask := mask
	if sh.BBox != nil && !sh.BBox.Empty() {
		bb := sh.BBox.Normalize()
		var bbPath displaylist.Path
		bbPath.AddRect(bb.X0, bb.Y0, bb.Width(), bb.Height())
		tmp := image.NewRGBA(image.Rect(0, 0, s.w, s.h))
		scanner := rasterx.NewScannerGV(s.w, s.h, tmp, tmp.Bounds())
		filler := rasterx.NewFiller(s.w, s.h, scanner)
		filler.SetWinding(true)
		filler.SetColor(color.RGBA{255, 255, 255, 255})
		feedTransformedPath(filler, bbPath, s.devMat.Mul(ctm))
		filler.Draw()
		bbMask := image.NewAlpha(image.Rect(0, 0, s.w, s.h))
		for i := 0; i < len(bbMask.Pix); i++ {
			a := uint32(tmp.Pix[i*4+3])
			if effectiveMask != nil {
				a = (a*uint32(effectiveMask.Pix[i]) + 127) / 255
			}
			bbMask.Pix[i] = uint8(a)
		}
		effectiveMask = bbMask
	}

	layer := image.NewRGBA(image.Rect(0, 0, s.w, s.h))
	if sh.Background != nil {
		bgR := uint8(clamp01(sh.Background.R)*255 + 0.5)
		bgG := uint8(clamp01(sh.Background.G)*255 + 0.5)
		bgB := uint8(clamp01(sh.Background.B)*255 + 0.5)
		for i := 0; i < len(layer.Pix); i += 4 {
			layer.Pix[i+0] = bgR
			layer.Pix[i+1] = bgG
			layer.Pix[i+2] = bgB
			layer.Pix[i+3] = 255
		}
	}

	shadeToDev := s.devMat.Mul(ctm)

	switch sh.ShadingType {
	case 1:
		domainToDev := shadeToDev.Mul(sh.Matrix)
		devToDomain, ok := invertMatrix(domainToDev)
		if !ok || sh.GridW < 2 || sh.GridH < 2 {
			break
		}
		xMin, xMax := sh.Domain[0], sh.Domain[1]
		yMin, yMax := sh.Domain[2], sh.Domain[3]
		if xMax == xMin || yMax == yMin {
			break
		}
		loX, hiX := min(xMin, xMax), max(xMin, xMax)
		loY, hiY := min(yMin, yMax), max(yMin, yMax)
		for py := 0; py < s.h; py++ {
			for px := 0; px < s.w; px++ {
				if effectiveMask != nil && effectiveMask.Pix[py*s.w+px] == 0 {
					continue
				}
				pt := devToDomain.Transform(displaylist.Point{X: float64(px), Y: float64(py)})
				if pt.X < loX-1e-6 || pt.X > hiX+1e-6 || pt.Y < loY-1e-6 || pt.Y > hiY+1e-6 {
					continue
				}
				u := max(0.0, min(1.0, (pt.X-xMin)/(xMax-xMin)))
				v := max(0.0, min(1.0, (pt.Y-yMin)/(yMax-yMin)))
				col := sampleColorGrid(sh.GridColors, sh.GridW, sh.GridH, u, v)
				writeRGBA(layer, (py*s.w+px)*4, col)
			}
		}

	case 2: // Axial gradient
		devToShade, ok := invertMatrix(shadeToDev)
		if !ok || len(sh.Coords) < 4 || len(sh.Stops) == 0 {
			break
		}
		x0, y0, x1, y1 := sh.Coords[0], sh.Coords[1], sh.Coords[2], sh.Coords[3]
		dx, dy := x1-x0, y1-y0
		denom := dx*dx + dy*dy
		if denom <= 1e-12 {
			break
		}
		for py := 0; py < s.h; py++ {
			for px := 0; px < s.w; px++ {
				if effectiveMask != nil && effectiveMask.Pix[py*s.w+px] == 0 {
					continue
				}
				pt := devToShade.Transform(displaylist.Point{X: float64(px) + 0.5, Y: float64(py) + 0.5})
				sParam := ((pt.X-x0)*dx + (pt.Y-y0)*dy) / denom
				if sParam < 0 {
					if !sh.Extend[0] {
						continue
					}
					sParam = 0
				} else if sParam > 1 {
					if !sh.Extend[1] {
						continue
					}
					sParam = 1
				}
				col := sampleStops(sh.Stops, sParam)
				writeRGBA(layer, (py*s.w+px)*4, col)
			}
		}

	case 3: // Radial gradient (ISO 32000-2 §8.7.4.5.4)
		devToShade, ok := invertMatrix(shadeToDev)
		if !ok || len(sh.Coords) < 6 || len(sh.Stops) == 0 {
			break
		}
		x0, y0, r0 := sh.Coords[0], sh.Coords[1], sh.Coords[2]
		x1, y1, r1 := sh.Coords[3], sh.Coords[4], sh.Coords[5]
		dx, dy, dr := x1-x0, y1-y0, r1-r0
		qa := dx*dx + dy*dy - dr*dr

		for py := 0; py < s.h; py++ {
			for px := 0; px < s.w; px++ {
				if effectiveMask != nil && effectiveMask.Pix[py*s.w+px] == 0 {
					continue
				}
				pt := devToShade.Transform(displaylist.Point{X: float64(px) + 0.5, Y: float64(py) + 0.5})
				px0, py0 := pt.X-x0, pt.Y-y0
				qb := px0*dx + py0*dy + r0*dr
				qc := px0*px0 + py0*py0 - r0*r0

				var roots [2]float64
				nRoots := 0
				if math.Abs(qa) < 1e-12 {
					if math.Abs(qb) > 1e-12 {
						roots[0] = qc / (2 * qb)
						nRoots = 1
					}
				} else {
					disc := qb*qb - qa*qc
					if disc >= 0 {
						sq := math.Sqrt(disc)
						roots[0] = (qb + sq) / qa
						roots[1] = (qb - sq) / qa
						nRoots = 2
					}
				}

				bestS := math.Inf(-1)
				for i := 0; i < nRoots; i++ {
					cand := roots[i]
					if r0+cand*dr < -1e-9 {
						continue
					}
					if cand < 0 && !sh.Extend[0] {
						continue
					}
					if cand > 1 && !sh.Extend[1] {
						continue
					}
					if cand > bestS {
						bestS = cand
					}
				}
				if math.IsInf(bestS, -1) {
					continue
				}
				sClamped := max(0.0, min(1.0, bestS))
				col := sampleStops(sh.Stops, sClamped)
				writeRGBA(layer, (py*s.w+px)*4, col)
			}
		}

	case 4, 5, 6, 7: // Gouraud & patch mesh triangles
		outerSnap := sh.ShadingType == 6 || sh.ShadingType == 7
		for _, tri := range sh.Triangles {
			rasterizeGouraudTriangle(layer, s.w, s.h, tri, shadeToDev, effectiveMask, outerSnap)
		}
	}

	compositeLayerAlphaMask(dst, layer, aScale, effectiveMask, 0, 0, s.w, s.h)
	return nil
}

func rasterizeGouraudTriangle(
	layer *image.RGBA,
	w, h int,
	tri displaylist.ShadingTriangle,
	m displaylist.Matrix,
	mask *image.Alpha,
	outerSnap bool,
) {
	p0 := m.Transform(tri.Pts[0])
	p1 := m.Transform(tri.Pts[1])
	p2 := m.Transform(tri.Pts[2])

	minX := max(0, int(math.Floor(min(p0.X, min(p1.X, p2.X)))))
	maxX := min(w, int(math.Ceil(max(p0.X, max(p1.X, p2.X)))))
	minY := max(0, int(math.Floor(min(p0.Y, min(p1.Y, p2.Y)))))
	maxY := min(h, int(math.Ceil(max(p0.Y, max(p1.Y, p2.Y)))))
	if maxX <= minX || maxY <= minY {
		return
	}

	denom := (p1.Y-p2.Y)*(p0.X-p2.X) + (p2.X-p1.X)*(p0.Y-p2.Y)
	if math.Abs(denom) < 1e-9 {
		return
	}
	invDenom := 1.0 / denom
	c0, c1, c2 := tri.Colors[0], tri.Colors[1], tri.Colors[2]

	// Edge outward tolerance in barycentric units: for Coons/Tensor patches
	// (Types 6 & 7), PDFium's DrawCoonPatchMeshes snaps sub-patch bounds with
	// GetOuterRect() ([floor(min), ceil(max)]), covering pixels whose [px,px+1]x[py,py+1]
	// cell overlaps the patch boundary.
	baryPoint := func(fx, fy float64) (float64, float64, float64) {
		w0 := ((p1.Y-p2.Y)*(fx-p2.X) + (p2.X-p1.X)*(fy-p2.Y)) * invDenom
		w1 := ((p2.Y-p0.Y)*(fx-p2.X) + (p0.X-p2.X)*(fy-p2.Y)) * invDenom
		return w0, w1, 1.0 - w0 - w1
	}

	for py := minY; py < maxY; py++ {
		fy := float64(py) + 0.5
		for px := minX; px < maxX; px++ {
			if mask != nil && mask.Pix[py*w+px] == 0 {
				continue
			}
			fx := float64(px) + 0.5
			w0, w1, w2 := baryPoint(fx, fy)
			inside := w0 >= -1e-4 && w1 >= -1e-4 && w2 >= -1e-4
			if !inside && outerSnap {
				// Check if any corner of pixel cell [px+0.01..px+0.99]x[py+0.01..py+0.99] lies inside
				for _, off := range [4][2]float64{{-0.49, -0.49}, {0.49, -0.49}, {-0.49, 0.49}, {0.49, 0.49}} {
					cw0, cw1, cw2 := baryPoint(fx+off[0], fy+off[1])
					if cw0 >= -1e-4 && cw1 >= -1e-4 && cw2 >= -1e-4 {
						inside = true
						break
					}
				}
			}
			if !inside {
				continue
			}
			cw0 := float32(max(0.0, w0))
			cw1 := float32(max(0.0, w1))
			cw2 := float32(max(0.0, w2))
			if sum := cw0 + cw1 + cw2; sum > 0 {
				cw0 /= sum
				cw1 /= sum
				cw2 /= sum
			}
			r := cw0*c0.R + cw1*c1.R + cw2*c2.R
			g := cw0*c0.G + cw1*c1.G + cw2*c2.G
			b := cw0*c0.B + cw1*c1.B + cw2*c2.B
			writeRGBA(layer, (py*w+px)*4, displaylist.Color{R: r, G: g, B: b})
		}
	}
}

func sampleStops(stops []displaylist.Color, s float64) displaylist.Color {
	n := len(stops)
	if n == 1 {
		return stops[0]
	}
	pos := max(0.0, min(1.0, s)) * float64(n-1)
	i0 := int(math.Floor(pos))
	i1 := min(n-1, i0+1)
	f := float32(pos - float64(i0))
	c0, c1 := stops[i0], stops[i1]
	return displaylist.Color{
		R: c0.R*(1-f) + c1.R*f,
		G: c0.G*(1-f) + c1.G*f,
		B: c0.B*(1-f) + c1.B*f,
	}
}

func sampleColorGrid(grid []displaylist.Color, gw, gh int, u, v float64) displaylist.Color {
	fx := max(0.0, min(1.0, u)) * float64(gw-1)
	fy := max(0.0, min(1.0, v)) * float64(gh-1)
	x0 := int(math.Floor(fx))
	y0 := int(math.Floor(fy))
	x1 := min(gw-1, x0+1)
	y1 := min(gh-1, y0+1)
	tx := float32(fx - float64(x0))
	ty := float32(fy - float64(y0))

	c00 := grid[y0*gw+x0]
	c10 := grid[y0*gw+x1]
	c01 := grid[y1*gw+x0]
	c11 := grid[y1*gw+x1]

	lerp := func(a, b, c, d float32) float32 {
		top := a*(1-tx) + b*tx
		bot := c*(1-tx) + d*tx
		return top*(1-ty) + bot*ty
	}
	return displaylist.Color{
		R: lerp(c00.R, c10.R, c01.R, c11.R),
		G: lerp(c00.G, c10.G, c01.G, c11.G),
		B: lerp(c00.B, c10.B, c01.B, c11.B),
	}
}

func writeRGBA(layer *image.RGBA, off int, col displaylist.Color) {
	layer.Pix[off+0] = uint8(clamp01(col.R)*255 + 0.5)
	layer.Pix[off+1] = uint8(clamp01(col.G)*255 + 0.5)
	layer.Pix[off+2] = uint8(clamp01(col.B)*255 + 0.5)
	layer.Pix[off+3] = 255
}

func compositeLayerAlphaMask(dst, layer *image.RGBA, alpha float32, mask *image.Alpha, x0, y0, x1, y1 int) {
	a255 := uint32(clamp01(alpha)*255 + 0.5)
	if a255 == 0 {
		return
	}
	w := dst.Bounds().Dx()
	for y := y0; y < y1; y++ {
		for x := x0; x < x1; x++ {
			idx := y*w + x
			po := idx * 4
			la := uint32(layer.Pix[po+3])
			if la == 0 {
				continue
			}
			ma := uint32(255)
			if mask != nil {
				ma = uint32(mask.Pix[idx])
				if ma == 0 {
					continue
				}
			}
			sa := (((la * a255) / 255) * ma) / 255
			if sa == 0 {
				continue
			}
			if sa == 255 {
				dst.Pix[po+0] = layer.Pix[po+0]
				dst.Pix[po+1] = layer.Pix[po+1]
				dst.Pix[po+2] = layer.Pix[po+2]
				dst.Pix[po+3] = 255
				continue
			}
			// Note: layer.Pix stores premultiplied RGB when rendered by rasterx, or full RGB when A==255!
			// Unpremultiply when la < 255 so we scale cleanly by sa:
			var sr, sg, sb uint32
			if la == 255 {
				sr = (uint32(layer.Pix[po+0])*sa + 127) / 255
				sg = (uint32(layer.Pix[po+1])*sa + 127) / 255
				sb = (uint32(layer.Pix[po+2])*sa + 127) / 255
			} else {
				scale := (a255 * ma) / 255
				sr = (uint32(layer.Pix[po+0])*scale + 127) / 255
				sg = (uint32(layer.Pix[po+1])*scale + 127) / 255
				sb = (uint32(layer.Pix[po+2])*scale + 127) / 255
			}
			inv := 255 - sa
			dst.Pix[po+0] = uint8(min(255, sr+(uint32(dst.Pix[po+0])*inv+127)/255))
			dst.Pix[po+1] = uint8(min(255, sg+(uint32(dst.Pix[po+1])*inv+127)/255))
			dst.Pix[po+2] = uint8(min(255, sb+(uint32(dst.Pix[po+2])*inv+127)/255))
			dst.Pix[po+3] = uint8(min(255, sa+(uint32(dst.Pix[po+3])*inv+127)/255))
		}
	}
}
