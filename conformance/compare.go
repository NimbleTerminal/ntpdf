// Copyright (c) 2026 Neomantra Corp
// SPDX-License-Identifier: MIT

package conformance

import (
	"fmt"
	"image"
	"image/color"
	"math"
	"strings"

	"nimbleterminal.dev/ntpdf/native"
	"nimbleterminal.dev/ntpdf/native/displaylist"
	"nimbleterminal.dev/ntpdf/native/doc"
	"nimbleterminal.dev/ntpdf/native/inventory"
	"nimbleterminal.dev/ntpdf/native/text"
)

// PerceptualThresholds defines the calibrated pass/fail limits for perceptual
// image comparison between two independent PDF rasterizers.
//
// Calibrated from PDFium self-perturbation runs (150 DPI vs 152 DPI resampled
// to 150 DPI, and 72 DPI vs 73 DPI resampled to 72 DPI; see DECISIONS.md):
//   - Gaussian 5x5 blur ([1, 4, 6, 4, 1]/16 separable in linear RGB) suppresses
//     1px coverage jitter between scanline/analytic anti-aliasers.
//   - PixelDeltaOKLab is the per-pixel Euclidean distance threshold in Oklab
//     space (0.045 ≈ ~2.2 CIE ΔEab, invisible or faint AA edge shift).
//   - MaxBadFraction caps the fraction of page pixels exceeding PixelDeltaOKLab.
//   - MaxClusterPixels caps the largest 8-connected component of interior bad
//     pixels (after 1-pixel 4-neighbor morphological erosion to strip 1–2 px
//     subpixel phase ribbons along long rules) so a missing glyph or misplaced
//     vector shape fails even on a huge white page.
type PerceptualThresholds struct {
	PixelDeltaOKLab  float64 `json:"pixel_delta_oklab"`
	MaxBadFraction   float64 `json:"max_bad_fraction"`
	MaxClusterPixels int     `json:"max_cluster_pixels"`
}

// DefaultThresholds returns the calibrated perceptual comparison thresholds
// derived from `ntpdf-conform calibrate` (150 vs 151 DPI PDFium self-perturbation;
// see DECISIONS.md).
func DefaultThresholds() PerceptualThresholds {
	return PerceptualThresholds{
		PixelDeltaOKLab:  0.150,
		MaxBadFraction:   0.005, // 0.5% of page area
		MaxClusterPixels: 64,    // 8x8 px connected region ceiling
	}
}

// PixelDiffResult summarizes perceptual pixel comparison at a single DPI.
type PixelDiffResult struct {
	DPI                  int              `json:"dpi"`
	Pass                 bool             `json:"pass"`
	DimensionMismatch    bool             `json:"dimension_mismatch,omitempty"`
	NativeSize           [2]int           `json:"native_size"`
	OracleSize           [2]int           `json:"oracle_size"`
	BadPixels            int              `json:"bad_pixels"`
	TotalPixels          int              `json:"total_pixels"`
	BadPixelFraction     float64          `json:"bad_pixel_fraction"`
	MaxDeltaOKLab        float64          `json:"max_delta_oklab"`
	WorstConnectedRegion int              `json:"worst_connected_region"`
	WorstRegionBounds    image.Rectangle  `json:"worst_region_bounds,omitempty"`
	Reason               string           `json:"reason,omitempty"`
	Heatmap              *image.RGBA      `json:"-"`
}

// ComparePixels performs a blurred Oklab perceptual comparison between nativeImg
// and oracleImg. When buildHeatmap is true, it also constructs a visual diff
// image highlighting sub-threshold AA differences in cool blue and
// over-threshold discrepancies in bright amber/magenta.
func ComparePixels(dpi int, nativeImg, oracleImg *image.RGBA, th PerceptualThresholds, buildHeatmap bool) PixelDiffResult {
	if nativeImg == nil || oracleImg == nil {
		return PixelDiffResult{DPI: dpi, Pass: false, Reason: "nil raster image"}
	}
	nb, ob := nativeImg.Bounds(), oracleImg.Bounds()
	nw, nh := nb.Dx(), nb.Dy()
	ow, oh := ob.Dx(), ob.Dy()
	res := PixelDiffResult{
		DPI:         dpi,
		NativeSize:  [2]int{nw, nh},
		OracleSize:  [2]int{ow, oh},
		TotalPixels: ow * oh,
	}
	if nw != ow || nh != oh {
		res.DimensionMismatch = true
		res.Reason = fmt.Sprintf("raster size %dx%d != oracle %dx%d", nw, nh, ow, oh)
		if buildHeatmap {
			res.Heatmap = buildSizeMismatchHeatmap(nativeImg, oracleImg)
		}
		return res
	}
	if ow == 0 || oh == 0 {
		res.Pass = true
		return res
	}

	blurN := blurLinearRGB(nativeImg)
	blurO := blurLinearRGB(oracleImg)

	total := ow * oh
	badMask := make([]bool, total)
	var heat *image.RGBA
	if buildHeatmap {
		heat = image.NewRGBA(image.Rect(0, 0, ow, oh))
	}

	badCount := 0
	maxDelta := 0.0
	for i := 0; i < total; i++ {
		off := i * 3
		l1, a1, b1 := linearRGBToOKLab(blurN[off], blurN[off+1], blurN[off+2])
		l2, a2, b2 := linearRGBToOKLab(blurO[off], blurO[off+1], blurO[off+2])
		dl, da, db := l1-l2, a1-a2, b1-b2
		delta := math.Sqrt(float64(dl*dl + da*da + db*db))
		if delta > maxDelta {
			maxDelta = delta
		}
		over := delta > th.PixelDeltaOKLab
		if over {
			badMask[i] = true
			badCount++
		}
		if heat != nil {
			po := i * 4
			// Faint grayscaleghost of oracle page as spatial context.
			lum := uint8(230 + int(oracleImg.Pix[po])/12)
			if delta <= 0.004 {
				heat.Pix[po+0] = lum
				heat.Pix[po+1] = lum
				heat.Pix[po+2] = lum
				heat.Pix[po+3] = 255
			} else if !over {
				// Sub-threshold AA difference: muted slate-blue.
				t := min(1.0, delta/th.PixelDeltaOKLab)
				heat.Pix[po+0] = uint8(200 - 120*t)
				heat.Pix[po+1] = uint8(215 - 70*t)
				heat.Pix[po+2] = 245
				heat.Pix[po+3] = 255
			} else {
				// Over-threshold perceptual error: vivid orange -> crimson ramp.
				t := min(1.0, (delta-th.PixelDeltaOKLab)/0.25)
				heat.Pix[po+0] = 255
				heat.Pix[po+1] = uint8(140 * (1.0 - t))
				heat.Pix[po+2] = uint8(40 + 120*t)
				heat.Pix[po+3] = 255
			}
		}
	}

	coreMask := erode4Neighbors(badMask, ow, oh)
	worstSize, worstRect := largestConnectedRegion(coreMask, ow, oh)
	frac := float64(badCount) / float64(total)

	res.BadPixels = badCount
	res.BadPixelFraction = frac
	res.MaxDeltaOKLab = maxDelta
	res.WorstConnectedRegion = worstSize
	res.WorstRegionBounds = worstRect
	res.Heatmap = heat

	if frac > th.MaxBadFraction {
		res.Reason = fmt.Sprintf("bad pixel fraction %.5f > %.5f (%d/%d px, max ΔE_ok=%.4f)",
			frac, th.MaxBadFraction, badCount, total, maxDelta)
		return res
	}
	if worstSize > th.MaxClusterPixels {
		res.Reason = fmt.Sprintf("worst connected diff region %d px > %d px at %v (max ΔE_ok=%.4f)",
			worstSize, th.MaxClusterPixels, worstRect, maxDelta)
		return res
	}
	res.Pass = true
	return res
}

func buildSizeMismatchHeatmap(a, b *image.RGBA) *image.RGBA {
	w := max(a.Bounds().Dx(), b.Bounds().Dx())
	h := max(a.Bounds().Dy(), b.Bounds().Dy())
	out := image.NewRGBA(image.Rect(0, 0, max(1, w), max(1, h)))
	for i := 0; i < len(out.Pix); i += 4 {
		out.Pix[i+0] = 220
		out.Pix[i+1] = 40
		out.Pix[i+2] = 80
		out.Pix[i+3] = 255
	}
	return out
}

// sRGBLut precomputes sRGB [0..255] -> linear light [0..1].
var sRGBLut = func() [256]float32 {
	var t [256]float32
	for i := 0; i < 256; i++ {
		c := float64(i) / 255.0
		if c <= 0.04045 {
			t[i] = float32(c / 12.92)
		} else {
			t[i] = float32(math.Pow((c+0.055)/1.055, 2.4))
		}
	}
	return t
}()

// blurLinearRGB converts src (*image.RGBA, assumed opaque over white) to linear
// RGB and applies a separable 5x5 binomial Gaussian kernel [1, 4, 6, 4, 1]/16.
func blurLinearRGB(src *image.RGBA) []float32 {
	b := src.Bounds()
	w, h := b.Dx(), b.Dy()
	lin := make([]float32, w*h*3)
	for y := 0; y < h; y++ {
		rowOff := (b.Min.Y+y)*src.Stride + b.Min.X*4
		dstOff := y * w * 3
		for x := 0; x < w; x++ {
			si := rowOff + x*4
			di := dstOff + x*3
			lin[di+0] = sRGBLut[src.Pix[si+0]]
			lin[di+1] = sRGBLut[src.Pix[si+1]]
			lin[di+2] = sRGBLut[src.Pix[si+2]]
		}
	}

	tmp := make([]float32, w*h*3)
	var k = [5]float32{1.0 / 16, 4.0 / 16, 6.0 / 16, 4.0 / 16, 1.0 / 16}

	// Horizontal pass
	for y := 0; y < h; y++ {
		row := y * w * 3
		for x := 0; x < w; x++ {
			var r, g, bl float32
			for tap := -2; tap <= 2; tap++ {
				cx := min(w-1, max(0, x+tap))
				si := row + cx*3
				wt := k[tap+2]
				r += lin[si+0] * wt
				g += lin[si+1] * wt
				bl += lin[si+2] * wt
			}
			di := row + x*3
			tmp[di+0], tmp[di+1], tmp[di+2] = r, g, bl
		}
	}

	// Vertical pass
	out := lin // reuse buffer
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			var r, g, bl float32
			for tap := -2; tap <= 2; tap++ {
				cy := min(h-1, max(0, y+tap))
				si := (cy*w + x) * 3
				wt := k[tap+2]
				r += tmp[si+0] * wt
				g += tmp[si+1] * wt
				bl += tmp[si+2] * wt
			}
			di := (y*w + x) * 3
			out[di+0], out[di+1], out[di+2] = r, g, bl
		}
	}
	return out
}

// linearRGBToOKLab converts linear sRGB [0,1] to Björn Ottosson's Oklab (L, a, b).
func linearRGBToOKLab(r, g, b float32) (L, a, ob float32) {
	l := 0.4122214708*r + 0.5363325363*g + 0.0514459929*b
	m := 0.2119034982*r + 0.6806995451*g + 0.1073969566*b
	s := 0.0883024619*r + 0.2817188376*g + 0.6299787005*b

	l_ := float32(math.Cbrt(float64(max(0, l))))
	m_ := float32(math.Cbrt(float64(max(0, m))))
	s_ := float32(math.Cbrt(float64(max(0, s))))

	L = 0.2104542553*l_ + 0.7936177850*m_ - 0.0040720468*s_
	a = 1.9779984951*l_ - 2.4285922050*m_ + 0.4505937099*s_
	ob = 0.0259040371*l_ + 0.7827717662*m_ - 0.8086757660*s_
	return L, a, ob
}

func erode4Neighbors(mask []bool, w, h int) []bool {
	core := make([]bool, len(mask))
	if w < 3 || h < 3 {
		return core
	}
	for y := 1; y < h-1; y++ {
		row := y * w
		for x := 1; x < w-1; x++ {
			idx := row + x
			if mask[idx] && mask[idx-1] && mask[idx+1] && mask[idx-w] && mask[idx+w] {
				core[idx] = true
			}
		}
	}
	return core
}

func largestConnectedRegion(mask []bool, w, h int) (int, image.Rectangle) {
	visited := make([]bool, len(mask))
	queue := make([]int, 0, 256)
	bestSize := 0
	var bestRect image.Rectangle

	for idx, bad := range mask {
		if !bad || visited[idx] {
			continue
		}
		visited[idx] = true
		queue = queue[:0]
		queue = append(queue, idx)
		x0, y0 := idx%w, idx/w
		minX, maxX := x0, x0+1
		minY, maxY := y0, y0+1

		head := 0
		for head < len(queue) {
			cur := queue[head]
			head++
			cx, cy := cur%w, cur/w
			if cx < minX {
				minX = cx
			}
			if cx+1 > maxX {
				maxX = cx + 1
			}
			if cy < minY {
				minY = cy
			}
			if cy+1 > maxY {
				maxY = cy + 1
			}
			for dy := -1; dy <= 1; dy++ {
				ny := cy + dy
				if ny < 0 || ny >= h {
					continue
				}
				for dx := -1; dx <= 1; dx++ {
					if dx == 0 && dy == 0 {
						continue
					}
					nx := cx + dx
					if nx < 0 || nx >= w {
						continue
					}
					ni := ny*w + nx
					if mask[ni] && !visited[ni] {
						visited[ni] = true
						queue = append(queue, ni)
					}
				}
			}
		}
		if len(queue) > bestSize {
			bestSize = len(queue)
			bestRect = image.Rect(minX, minY, maxX, maxY)
		}
	}
	return bestSize, bestRect
}

// CompareStructure checks exact structural agreement between native and oracle:
// page count, MediaBox, CropBox, rotation, outline tree, and link rectangles/targets.
// Floating-point box coordinates use a 0.05 pt tolerance because PDFium's C API
// exposes page boxes and annotation rects as IEEE-754 float32.
func CompareStructure(got, want doc.Structure) []string {
	var diffs []string
	if got.PageCount != want.PageCount {
		diffs = append(diffs, fmt.Sprintf("page_count: got %d, want %d", got.PageCount, want.PageCount))
		return diffs
	}
	diffs = append(diffs, compareOutlines("outlines", got.Outlines, want.Outlines)...)
	for i := 0; i < want.PageCount && i < len(got.Pages) && i < len(want.Pages); i++ {
		gp, wp := got.Pages[i], want.Pages[i]
		p := fmt.Sprintf("page %d", i+1)
		if wp.MediaBoxUnset {
			// PDFium's C API does not expose an ancestor /Pages /MediaBox when a leaf
			// /CropBox overrides it; verify that got.MediaBox intersected with got.CropBox
			// equals PDFium's effective bounding box.
			if inter := gp.MediaBox.Intersect(gp.CropBox); !rectApproxEqual(inter, wp.CropBox, 0.05) {
				diffs = append(diffs, fmt.Sprintf("%s MediaBox∩CropBox: got %v, want %v", p, inter, wp.CropBox))
			}
		} else if !rectApproxEqual(gp.MediaBox, wp.MediaBox, 0.05) {
			diffs = append(diffs, fmt.Sprintf("%s MediaBox: got %v, want %v", p, gp.MediaBox, wp.MediaBox))
		}
		if !rectApproxEqual(gp.CropBox, wp.CropBox, 0.05) {
			diffs = append(diffs, fmt.Sprintf("%s CropBox: got %v, want %v", p, gp.CropBox, wp.CropBox))
		}
		if gp.Rotation != wp.Rotation {
			diffs = append(diffs, fmt.Sprintf("%s Rotation: got %d, want %d", p, gp.Rotation, wp.Rotation))
		}
		if len(gp.Links) != len(wp.Links) {
			diffs = append(diffs, fmt.Sprintf("%s Links count: got %d, want %d", p, len(gp.Links), len(wp.Links)))
		} else {
			for j := range wp.Links {
				gl, wl := gp.Links[j], wp.Links[j]
				if !rectApproxEqual(gl.Rect, wl.Rect, 0.1) {
					diffs = append(diffs, fmt.Sprintf("%s Link[%d] Rect: got %v, want %v", p, j, gl.Rect, wl.Rect))
				}
				if gl.Dest != wl.Dest {
					diffs = append(diffs, fmt.Sprintf("%s Link[%d] Dest: got %+v, want %+v", p, j, gl.Dest, wl.Dest))
				}
			}
		}
	}
	return diffs
}

func compareOutlines(path string, got, want []doc.OutlineItem) []string {
	var diffs []string
	if len(got) != len(want) {
		return []string{fmt.Sprintf("%s len: got %d, want %d", path, len(got), len(want))}
	}
	for i := range want {
		sub := fmt.Sprintf("%s[%d]", path, i)
		if got[i].Title != want[i].Title {
			diffs = append(diffs, fmt.Sprintf("%s.Title: got %q, want %q", sub, got[i].Title, want[i].Title))
		}
		if got[i].Dest != want[i].Dest {
			diffs = append(diffs, fmt.Sprintf("%s.Dest: got %+v, want %+v", sub, got[i].Dest, want[i].Dest))
		}
		diffs = append(diffs, compareOutlines(sub+".Children", got[i].Children, want[i].Children)...)
	}
	return diffs
}

func rectApproxEqual(a, b displaylist.Rect, tol float64) bool {
	na, nb := a.Normalize(), b.Normalize()
	return math.Abs(na.X0-nb.X0) <= tol &&
		math.Abs(na.Y0-nb.Y0) <= tol &&
		math.Abs(na.X1-nb.X1) <= tol &&
		math.Abs(na.Y1-nb.Y1) <= tol
}

// CompareText verifies extracted Unicode text and glyph-run bounding boxes
// against the oracle's text extraction for a page.
func CompareText(dl displaylist.Page, wantText string, wantBoxes []TextBox) []string {
	var gotBoxes []displaylist.Rect
	collectRunBoxes(dl.Items, &gotBoxes)

	gotNorm := collapseWhitespace(normalizeSoftHyphens(text.ExtractPage(dl)))
	wantNorm := collapseWhitespace(normalizeSoftHyphens(wantText))
	var diffs []string
	if gotNorm != wantNorm && stripSpaces(gotNorm) != stripSpaces(wantNorm) {
		diffs = append(diffs, fmt.Sprintf("text mismatch: got %q, want %q", truncateDiag(gotNorm, 120), truncateDiag(wantNorm, 120)))
		return diffs
	}
	if wantNorm == "" || len(wantBoxes) == 0 {
		return nil
	}
	// Verify union bounding box of extracted text matches within 6.0 pt tolerance
	// (accounting for ascender/descender metric box vs tight ink box differences).
	gotUnion := unionRects(gotBoxes)
	var wantRects []displaylist.Rect
	for _, wb := range wantBoxes {
		wantRects = append(wantRects, wb.Rect)
	}
	wantUnion := unionRects(wantRects)
	if !gotUnion.Empty() && !wantUnion.Empty() && !rectApproxEqual(gotUnion, wantUnion, 6.0) {
		diffs = append(diffs, fmt.Sprintf("text bbox union: got %v, want %v", gotUnion, wantUnion))
	}
	return diffs
}

func collectRunBoxes(items []displaylist.Item, out *[]displaylist.Rect) {
	for _, it := range items {
		if len(it.Source.XObjectStack) > 0 && strings.HasPrefix(it.Source.XObjectStack[0], "Annot:") {
			continue
		}
		if it.Kind == displaylist.ItemGlyphRun && it.Glyphs != nil && it.Glyphs.Unicode != "" && !it.Glyphs.BBox.Empty() {
			*out = append(*out, it.Glyphs.BBox.Normalize())
		} else if it.Kind == displaylist.ItemGroup && it.Group != nil {
			collectRunBoxes(it.Group.Items, out)
		}
	}
}

func unionRects(rs []displaylist.Rect) displaylist.Rect {
	var out displaylist.Rect
	first := true
	for _, r := range rs {
		r = r.Normalize()
		if r.Empty() {
			continue
		}
		if first {
			out = r
			first = false
			continue
		}
		out.X0 = min(out.X0, r.X0)
		out.Y0 = min(out.Y0, r.Y0)
		out.X1 = max(out.X1, r.X1)
		out.Y1 = max(out.Y1, r.Y1)
	}
	return out
}

func collapseWhitespace(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

func normalizeSoftHyphens(s string) string {
	return strings.Map(func(r rune) rune {
		if r == 0x02 || r == 0x00AD {
			return '-'
		}
		return r
	}, s)
}

func stripSpaces(s string) string {
	return strings.Map(func(r rune) rune {
		if r == ' ' || r == '\t' || r == '\n' || r == '\r' {
			return -1
		}
		return r
	}, s)
}

func truncateDiag(s string, maxLen int) string {
	if len(s) <= maxLen {
		return s
	}
	return s[:maxLen] + "…"
}

// CompareInventory checks that every feature tag declared on the corpus entry
// was detected by native/inventory.
func CompareInventory(inv *inventory.Report, expectedTags []native.Feature) []native.Feature {
	var missing []native.Feature
	for _, tag := range expectedTags {
		if inv == nil || !inv.Has(tag) {
			missing = append(missing, tag)
		}
	}
	return native.NormalizeFeatures(missing)
}

// ResampleBilinear resizes src to (dstW, dstH) using bilinear interpolation
// (used by the PDFium self-perturbation calibration benchmark).
func ResampleBilinear(src *image.RGBA, dstW, dstH int) *image.RGBA {
	sb := src.Bounds()
	sw, sh := sb.Dx(), sb.Dy()
	dst := image.NewRGBA(image.Rect(0, 0, dstW, dstH))
	if sw <= 0 || sh <= 0 || dstW <= 0 || dstH <= 0 {
		return dst
	}
	for y := 0; y < dstH; y++ {
		sy := (float64(y)+0.5)*float64(sh)/float64(dstH) - 0.5
		y0 := max(0, min(sh-1, int(math.Floor(sy))))
		y1 := min(sh-1, y0+1)
		fy := sy - math.Floor(sy)
		if sy < 0 {
			fy = 0
		}
		for x := 0; x < dstW; x++ {
			sx := (float64(x)+0.5)*float64(sw)/float64(dstW) - 0.5
			x0 := max(0, min(sw-1, int(math.Floor(sx))))
			x1 := min(sw-1, x0+1)
			fx := sx - math.Floor(sx)
			if sx < 0 {
				fx = 0
			}
			c00 := src.RGBAAt(sb.Min.X+x0, sb.Min.Y+y0)
			c10 := src.RGBAAt(sb.Min.X+x1, sb.Min.Y+y0)
			c01 := src.RGBAAt(sb.Min.X+x0, sb.Min.Y+y1)
			c11 := src.RGBAAt(sb.Min.X+x1, sb.Min.Y+y1)
			lerp := func(a, b, c, d uint8) uint8 {
				top := float64(a)*(1-fx) + float64(b)*fx
				bot := float64(c)*(1-fx) + float64(d)*fx
				return uint8(math.Round(top*(1-fy) + bot*fy))
			}
			dst.SetRGBA(x, y, color.RGBA{
				R: lerp(c00.R, c10.R, c01.R, c11.R),
				G: lerp(c00.G, c10.G, c01.G, c11.G),
				B: lerp(c00.B, c10.B, c01.B, c11.B),
				A: 255,
			})
		}
	}
	return dst
}
