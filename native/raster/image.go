// Copyright (c) 2026 Neomantra Corp
// SPDX-License-Identifier: MIT

package raster

import (
	"image"
	"image/color"
	"math"

	"nimbleterminal.dev/ntpdf/native/displaylist"
	"nimbleterminal.dev/ntpdf/native/internal/rasterx"
)

func (s *surfaceState) drawImage(dst *image.RGBA, id displaylist.ImageDraw) error {
	img := id.Image
	if img == nil || img.Width <= 0 || img.Height <= 0 {
		return nil
	}
	alphaScale := clamp01(id.Alpha)
	if alphaScale <= 0 {
		return nil
	}

	// Image pixel coordinates (u, v) in [0, W] x [0, H] (top-left origin) map
	// to PDF unit square [0, 1] x [0, 1] (bottom-left origin) via:
	//   x = u / W,  y = 1 - v / H
	fw := float64(img.Width)
	fh := float64(img.Height)
	imgToUser := displaylist.Matrix{1.0 / fw, 0, 0, -1.0 / fh, 0, 1.0}
	unitToDev := s.devMat.Mul(id.CTM)
	imgToDev := unitToDev.Mul(imgToUser)

	invM, ok := invertMatrix(imgToDev)
	if !ok {
		return nil
	}

	// Compute device bounding box of the transformed [0,1]^2 image quad.
	// For axis-aligned (0/90/180/270 deg) images, PDFium snaps destination
	// bounds via GetOuterRect() ([floor(min), ceil(max)]) without anti-aliasing
	// the outer quad edge, mapping [0..W]x[0..H] directly across the snapped
	// integer pixel rectangle.
	axisAligned := (math.Abs(unitToDev[1]) < 1e-6 && math.Abs(unitToDev[2]) < 1e-6) ||
		(math.Abs(unitToDev[0]) < 1e-6 && math.Abs(unitToDev[3]) < 1e-6)

	corners := [4]displaylist.Point{
		unitToDev.Transform(displaylist.Point{X: 0, Y: 0}),
		unitToDev.Transform(displaylist.Point{X: 1, Y: 0}),
		unitToDev.Transform(displaylist.Point{X: 1, Y: 1}),
		unitToDev.Transform(displaylist.Point{X: 0, Y: 1}),
	}
	minX, maxX := corners[0].X, corners[0].X
	minY, maxY := corners[0].Y, corners[0].Y
	for _, c := range corners[1:] {
		minX = min(minX, c.X)
		maxX = max(maxX, c.X)
		minY = min(minY, c.Y)
		maxY = max(maxY, c.Y)
	}

	var x0, y0, x1, y1 int
	var ox0, oy0, ox1, oy1 float64
	var quadBuf *image.RGBA
	if axisAligned {
		ox0 = math.Floor(minX + 1e-4)
		oy0 = math.Floor(minY + 1e-4)
		ox1 = math.Ceil(maxX - 1e-4)
		oy1 = math.Ceil(maxY - 1e-4)
		x0 = max(0, int(ox0))
		y0 = max(0, int(oy0))
		x1 = min(s.w, int(ox1))
		y1 = min(s.h, int(oy1))
		if x1 <= x0 || y1 <= y0 {
			return nil
		}
	} else {
		x0 = max(0, int(math.Floor(minX))-1)
		y0 = max(0, int(math.Floor(minY))-1)
		x1 = min(s.w, int(math.Ceil(maxX))+1)
		y1 = min(s.h, int(math.Ceil(maxY))+1)
		if x1 <= x0 || y1 <= y0 {
			return nil
		}
		// Rasterize analytic edge coverage of the rotated/skewed [0,1]^2 quad
		var err error
		quadBuf, err = s.ensureScratch()
		if err != nil {
			return err
		}
		clearRectRGBA(quadBuf, x0, y0, x1, y1)
		var unitQuad displaylist.Path
		unitQuad.AddRect(0, 0, 1, 1)
		scanner := rasterx.NewScannerGV(s.w, s.h, quadBuf, quadBuf.Bounds())
		filler := rasterx.NewFiller(s.w, s.h, scanner)
		filler.SetWinding(true)
		filler.SetColor(color.RGBA{255, 255, 255, 255})
		feedTransformedPath(filler, unitQuad, unitToDev)
		filler.Draw()
	}

	clip := s.activeClip()

	// Step size of 1 device pixel in image space (for downscale box filtering).
	// PDFium enables bilinear interpolation even when /Interpolate is omitted
	// whenever a continuous-tone image is upscaled by at most 2x (du, dv >= 0.5),
	// while keeping crisp nearest-neighbor cells for tiny swatches/masks (< 0.5).
	du := math.Hypot(invM[0], invM[2])
	dv := math.Hypot(invM[1], invM[3])
	downsample := du > 1.35 || dv > 1.35
	useBilinear := img.Interpolate || downsample || (!img.IsMask && du >= 0.5 && dv >= 0.5)

	maskR := uint32(clamp01(id.MaskFill.Color.R)*255 + 0.5)
	maskG := uint32(clamp01(id.MaskFill.Color.G)*255 + 0.5)
	maskB := uint32(clamp01(id.MaskFill.Color.B)*255 + 0.5)

	sm := id.SoftMask
	var smScaleX, smScaleY float64
	if sm != nil && sm.Width > 0 && sm.Height > 0 {
		smScaleX = float64(sm.Width) / fw
		smScaleY = float64(sm.Height) / fh
	}
	gsSMask, releaseSM, err := s.evalSoftMask(id.GStateSMask)
	if err != nil {
		return err
	}
	defer releaseSM()
	needsBlend := (id.Blend != "" && id.Blend != displaylist.BlendNormal && id.Blend != "Compatible") ||
		s.groupAlpha != nil

	for py := y0; py < y1; py++ {
		for px := x0; px < x1; px++ {
			po := (py*s.w + px) * 4
			edgeCov := uint32(255)
			if quadBuf != nil {
				edgeCov = uint32(quadBuf.Pix[po+3])
				if edgeCov == 0 {
					continue
				}
			}
			if clip != nil {
				ca := uint32(clip.Pix[py*s.w+px])
				if ca == 0 {
					continue
				}
				edgeCov = (edgeCov*ca + 127) / 255
				if edgeCov == 0 {
					continue
				}
			}

			uv := invM.Transform(displaylist.Point{X: float64(px) + 0.5, Y: float64(py) + 0.5})
			if !useBilinear && math.Abs(unitToDev[1]) < 1e-6 && math.Abs(unitToDev[2]) < 1e-6 && ox1 > ox0 && oy1 > oy0 {
				tx := (float64(px) + 0.5 - ox0) / (ox1 - ox0)
				if unitToDev[0] < 0 {
					tx = 1.0 - tx
				}
				ty := (float64(py) + 0.5 - oy0) / (oy1 - oy0)
				if unitToDev[3] > 0 {
					ty = 1.0 - ty
				}
				uv.X = tx * fw
				uv.Y = ty * fh
			}
			u := math.Max(0, math.Min(fw, uv.X))
			v := math.Max(0, math.Min(fh, uv.Y))

			var sr, sg, sb, sa uint32
			if img.IsMask {
				var maskCov uint32
				if useBilinear {
					maskCov = sampleAlphaBilinear(img, u, v)
				} else {
					ix := min(img.Width-1, max(0, int(math.Floor(u))))
					iy := min(img.Height-1, max(0, int(math.Floor(v))))
					maskCov = uint32(img.Pix[iy*img.Stride+ix])
				}
				if maskCov == 0 {
					continue
				}
				sa = maskCov
				sr, sg, sb = maskR, maskG, maskB
			} else {
				if downsample {
					sr, sg, sb, sa = sampleRGBADownsample(img, u, v, du, dv)
				} else if useBilinear {
					// PDFium CStretchEngine aligns upscale sample phase at px * du = u - 0.5*du
					bu := u - 0.5*min(1.0, du) + 0.5
					bv := v - 0.5*min(1.0, dv) + 0.5
					sr, sg, sb, sa = sampleRGBABilinear(img, bu, bv)
				} else {
					ix := min(img.Width-1, max(0, int(math.Floor(u))))
					iy := min(img.Height-1, max(0, int(math.Floor(v))))
					ioff := iy*img.Stride + ix*4
					sr = uint32(img.Pix[ioff+0])
					sg = uint32(img.Pix[ioff+1])
					sb = uint32(img.Pix[ioff+2])
					sa = uint32(img.Pix[ioff+3])
				}
				if sm != nil {
					su := u * smScaleX
					sv := v * smScaleY
					var sma uint32
					if sm.Interpolate || useBilinear {
						sma = sampleAlphaBilinear(sm, su, sv)
					} else {
						sx := min(sm.Width-1, max(0, int(math.Floor(su))))
						sy := min(sm.Height-1, max(0, int(math.Floor(sv))))
						sma = uint32(sm.Pix[sy*sm.Stride+sx])
					}
					sa = (sa*sma + 127) / 255
				}
			}

			// Combine image alpha, graphics-state fillAlpha, soft mask, and quad/clip edge coverage
			totalA := uint32(float64(sa)*float64(alphaScale) + 0.5)
			totalA = (totalA*edgeCov + 127) / 255
			if gsSMask != nil {
				totalA = (totalA*uint32(gsSMask.Pix[py*s.w+px]) + 127) / 255
			}
			if totalA == 0 {
				continue
			}
			if needsBlend {
				pr := (sr*totalA + 127) / 255
				pg := (sg*totalA + 127) / 255
				pb := (sb*totalA + 127) / 255
				compositePremulPixel(dst.Pix, po, pr, pg, pb, totalA, id.Blend, s.groupAlpha, py*s.w+px)
				continue
			}
			if totalA == 255 {
				dst.Pix[po+0] = uint8(sr)
				dst.Pix[po+1] = uint8(sg)
				dst.Pix[po+2] = uint8(sb)
				dst.Pix[po+3] = 255
				continue
			}

			pr := (sr*totalA + 127) / 255
			pg := (sg*totalA + 127) / 255
			pb := (sb*totalA + 127) / 255
			inv := 255 - totalA
			dst.Pix[po+0] = uint8(min(255, pr+(uint32(dst.Pix[po+0])*inv+127)/255))
			dst.Pix[po+1] = uint8(min(255, pg+(uint32(dst.Pix[po+1])*inv+127)/255))
			dst.Pix[po+2] = uint8(min(255, pb+(uint32(dst.Pix[po+2])*inv+127)/255))
			dst.Pix[po+3] = uint8(min(255, totalA+(uint32(dst.Pix[po+3])*inv+127)/255))
		}
	}
	return nil
}

func sampleAlphaBilinear(img *displaylist.SampledImage, u, v float64) uint32 {
	sx := u - 0.5
	sy := v - 0.5
	x0 := max(0, min(img.Width-1, int(math.Floor(sx))))
	y0 := max(0, min(img.Height-1, int(math.Floor(sy))))
	x1 := min(img.Width-1, x0+1)
	y1 := min(img.Height-1, y0+1)
	fx := max(0, min(1, sx-float64(x0)))
	fy := max(0, min(1, sy-float64(y0)))

	a00 := float64(img.Pix[y0*img.Stride+x0])
	a10 := float64(img.Pix[y0*img.Stride+x1])
	a01 := float64(img.Pix[y1*img.Stride+x0])
	a11 := float64(img.Pix[y1*img.Stride+x1])
	top := a00*(1-fx) + a10*fx
	bot := a01*(1-fx) + a11*fx
	return uint32(math.Round(top*(1-fy) + bot*fy))
}

func sampleRGBABilinear(img *displaylist.SampledImage, u, v float64) (r, g, b, a uint32) {
	sx := u - 0.5
	sy := v - 0.5
	x0 := max(0, min(img.Width-1, int(math.Floor(sx))))
	y0 := max(0, min(img.Height-1, int(math.Floor(sy))))
	x1 := min(img.Width-1, x0+1)
	y1 := min(img.Height-1, y0+1)
	fx := max(0, min(1, sx-float64(x0)))
	fy := max(0, min(1, sy-float64(y0)))

	o00 := y0*img.Stride + x0*4
	o10 := y0*img.Stride + x1*4
	o01 := y1*img.Stride + x0*4
	o11 := y1*img.Stride + x1*4

	lerp := func(ch int) uint32 {
		top := float64(img.Pix[o00+ch])*(1-fx) + float64(img.Pix[o10+ch])*fx
		bot := float64(img.Pix[o01+ch])*(1-fx) + float64(img.Pix[o11+ch])*fx
		return uint32(math.Round(top*(1-fy) + bot*fy))
	}
	return lerp(0), lerp(1), lerp(2), lerp(3)
}

func sampleRGBADownsample(img *displaylist.SampledImage, u, v, du, dv float64) (r, g, b, a uint32) {
	// 2x2 rotated-grid / tent box filter over the device pixel's image-space footprint
	tapsX := min(4, max(2, int(math.Ceil(du))))
	tapsY := min(4, max(2, int(math.Ceil(dv))))
	var sumR, sumG, sumB, sumA uint32
	total := uint32(tapsX * tapsY)
	startU := u - 0.5*du
	startV := v - 0.5*dv
	for ty := 0; ty < tapsY; ty++ {
		sv := startV + (float64(ty)+0.5)*dv/float64(tapsY)
		for tx := 0; tx < tapsX; tx++ {
			su := startU + (float64(tx)+0.5)*du/float64(tapsX)
			tr, tg, tb, ta := sampleRGBABilinear(img, su, sv)
			sumR += tr
			sumG += tg
			sumB += tb
			sumA += ta
		}
	}
	return (sumR + total/2) / total, (sumG + total/2) / total, (sumB + total/2) / total, (sumA + total/2) / total
}

func invertMatrix(m displaylist.Matrix) (displaylist.Matrix, bool) {
	det := m[0]*m[3] - m[1]*m[2]
	if math.Abs(det) < 1e-12 || math.IsNaN(det) || math.IsInf(det, 0) {
		return displaylist.Matrix{}, false
	}
	invDet := 1.0 / det
	a := m[3] * invDet
	b := -m[1] * invDet
	c := -m[2] * invDet
	d := m[0] * invDet
	e := (m[2]*m[5] - m[3]*m[4]) * invDet
	f := (m[1]*m[4] - m[0]*m[5]) * invDet
	return displaylist.Matrix{a, b, c, d, e, f}, true
}

func clearRectRGBA(img *image.RGBA, x0, y0, x1, y1 int) {
	rowBytes := (x1 - x0) * 4
	for y := y0; y < y1; y++ {
		off := y*img.Stride + x0*4
		clear(img.Pix[off : off+rowBytes])
	}
}
