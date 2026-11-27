// Copyright (c) 2026 Neomantra Corp
// SPDX-License-Identifier: MIT

package displaylist

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"html"
	"image"
	"image/png"
	"io"
	"strings"
)

// DeviceMatrix returns the affine transformation mapping PDF page-space points
// (with origin at bottom-left, +Y up, cropped to EffectiveBox and rotated
// clockwise by p.Rotation) onto device pixel coordinates in [0..wPx] x [0..hPx]
// (origin at top-left, +Y down).
func (p Page) DeviceMatrix(wPx, hPx int) Matrix {
	eb := p.EffectiveBox()
	wPt, hPt := eb.Width(), eb.Height()
	if wPt <= 0 || hPt <= 0 || wPx <= 0 || hPx <= 0 {
		return Identity()
	}
	rot := ((p.Rotation % 360) + 360) % 360
	switch rot {
	case 90:
		sx := float64(wPx) / hPt
		sy := float64(hPx) / wPt
		return Matrix{0, sy, sx, 0, -eb.Y0 * sx, -eb.X0 * sy}
	case 180:
		sx := float64(wPx) / wPt
		sy := float64(hPx) / hPt
		return Matrix{-sx, 0, 0, sy, eb.X1 * sx, -eb.Y0 * sy}
	case 270:
		sx := float64(wPx) / hPt
		sy := float64(hPx) / wPt
		return Matrix{0, -sy, -sx, 0, eb.Y1 * sx, eb.X1 * sy}
	default:
		sx := float64(wPx) / wPt
		sy := float64(hPx) / hPt
		return Matrix{sx, 0, 0, -sy, -eb.X0 * sx, eb.Y1 * sy}
	}
}

// SVGString serializes the resolution-independent Page display list to a
// standalone SVG 1.1 document compatible with nimbleterminal.dev/ntsvg.
func (p Page) SVGString() string {
	var b bytes.Buffer
	_ = p.WriteSVG(&b)
	return b.String()
}

// WriteSVG writes a standalone SVG 1.1 representation of the Page display list
// to w, allowing PDF pages to be inspected, styled, or rendered directly via
// nimbleterminal.dev/ntsvg.
func (p Page) WriteSVG(w io.Writer) error {
	rw, rh := p.RotatedSizePoints()
	if rw <= 0 || rh <= 0 {
		rw, rh = 612, 792
	}
	devMat := p.DeviceMatrix(int(rw*100), int(rh*100))
	// Scale back from *100 integer precision to exact point units:
	svgMat := Matrix{
		devMat[0] / 100.0, devMat[1] / 100.0,
		devMat[2] / 100.0, devMat[3] / 100.0,
		devMat[4] / 100.0, devMat[5] / 100.0,
	}

	if _, err := fmt.Fprintf(w, `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 %.4g %.4g" width="%.4g" height="%.4g">`+"\n", rw, rh, rw, rh); err != nil {
		return err
	}
	if _, err := fmt.Fprintf(w, `<rect width="100%%" height="100%%" fill="#ffffff"/>`+"\n"); err != nil {
		return err
	}
	clipCounter := 0
	if err := writeSVGItems(w, p.Items, svgMat, &clipCounter); err != nil {
		return err
	}
	_, err := io.WriteString(w, "</svg>\n")
	return err
}

func writeSVGItems(w io.Writer, items []Item, pageMat Matrix, clipID *int) error {
	openClips := 0
	for _, it := range items {
		switch it.Kind {
		case ItemPushClip:
			if it.Clip == nil {
				continue
			}
			*clipID++
			id := fmt.Sprintf("ntpdf-clip-%d", *clipID)
			m := pageMat.Mul(it.Clip.CTM)
			rule := "nonzero"
			if it.Clip.Rule == FillEvenOdd {
				rule = "evenodd"
			}
			d := svgPathData(it.Clip.Path, m)
			if _, err := fmt.Fprintf(w, `<defs><clipPath id="%s"><path d="%s" clip-rule="%s"/></clipPath></defs><g clip-path="url(#%s)">`+"\n", id, d, rule, id); err != nil {
				return err
			}
			openClips++

		case ItemPopClip:
			if openClips > 0 {
				if _, err := io.WriteString(w, "</g>\n"); err != nil {
					return err
				}
				openClips--
			}

		case ItemFillPath:
			if it.Fill == nil {
				continue
			}
			m := pageMat.Mul(it.Fill.CTM)
			d := svgPathData(it.Fill.Path, m)
			rule := "nonzero"
			if it.Fill.Rule == FillEvenOdd {
				rule = "evenodd"
			}
			alphaAttr := ""
			if it.Fill.Paint.Alpha < 0.999 {
				alphaAttr = fmt.Sprintf(` fill-opacity="%.4g"`, it.Fill.Paint.Alpha)
			}
			if _, err := fmt.Fprintf(w, `<path d="%s" fill="%s" fill-rule="%s"%s/>`+"\n",
				d, svgHexColor(it.Fill.Paint.Color), rule, alphaAttr); err != nil {
				return err
			}

		case ItemStrokePath:
			if it.Stroke == nil {
				continue
			}
			m := pageMat.Mul(it.Stroke.CTM)
			d := svgPathData(it.Stroke.Path, Identity())
			capStr := "butt"
			switch it.Stroke.Stroke.Cap {
			case CapRound:
				capStr = "round"
			case CapSquare:
				capStr = "square"
			}
			joinStr := "miter"
			switch it.Stroke.Stroke.Join {
			case JoinRound:
				joinStr = "round"
			case JoinBevel:
				joinStr = "bevel"
			}
			var extra strings.Builder
			if len(it.Stroke.Stroke.DashArray) > 0 {
				var parts []string
				for _, dv := range it.Stroke.Stroke.DashArray {
					parts = append(parts, fmt.Sprintf("%.4g", dv))
				}
				fmt.Fprintf(&extra, ` stroke-dasharray="%s" stroke-dashoffset="%.4g"`, strings.Join(parts, " "), it.Stroke.Stroke.DashPhase)
			}
			if it.Stroke.Paint.Alpha < 0.999 {
				fmt.Fprintf(&extra, ` stroke-opacity="%.4g"`, it.Stroke.Paint.Alpha)
			}
			if _, err := fmt.Fprintf(w, `<g transform="matrix(%.6g %.6g %.6g %.6g %.6g %.6g)"><path d="%s" fill="none" stroke="%s" stroke-width="%.4g" stroke-linecap="%s" stroke-linejoin="%s" stroke-miterlimit="%.4g"%s/></g>`+"\n",
				m[0], m[1], m[2], m[3], m[4], m[5],
				d, svgHexColor(it.Stroke.Paint.Color), it.Stroke.Stroke.Width, capStr, joinStr, max(1.0, it.Stroke.Stroke.MiterLimit), extra.String()); err != nil {
				return err
			}

		case ItemGlyphRun:
			if it.Glyphs == nil {
				continue
			}
			hasOutlines := false
			for _, g := range it.Glyphs.Glyphs {
				if g.Outline != nil && len(g.Outline.Verbs) > 0 {
					hasOutlines = true
					break
				}
			}
			if hasOutlines {
				for _, g := range it.Glyphs.Glyphs {
					if g.Outline == nil || len(g.Outline.Verbs) == 0 {
						continue
					}
					d := svgPathData(*g.Outline, pageMat)
					if _, err := fmt.Fprintf(w, `<path d="%s" fill="%s"/>`+"\n", d, svgHexColor(it.Glyphs.Fill.Color)); err != nil {
						return err
					}
				}
			} else if it.Glyphs.Unicode != "" {
				pt := pageMat.Transform(Point{X: it.Glyphs.BBox.X0, Y: it.Glyphs.BBox.Y0})
				if _, err := fmt.Fprintf(w, `<text x="%.4g" y="%.4g" font-size="%.4g" fill="%s">%s</text>`+"\n",
					pt.X, pt.Y, it.Glyphs.FontSize, svgHexColor(it.Glyphs.Fill.Color), html.EscapeString(it.Glyphs.Unicode)); err != nil {
					return err
				}
			}

		case ItemImage:
			if it.Image == nil || it.Image.Image == nil || it.Image.Image.IsMask {
				continue
			}
			im := it.Image.Image
			rgba := &image.RGBA{
				Pix:    im.Pix,
				Stride: im.Stride,
				Rect:   image.Rect(0, 0, im.Width, im.Height),
			}
			var pbuf bytes.Buffer
			if png.Encode(&pbuf, rgba) == nil {
				// PDF images map unit square [0,1]x[0,1] with (0,1) at top-left!
				flip := Matrix{1, 0, 0, -1, 0, 1}
				m := pageMat.Mul(it.Image.CTM).Mul(flip)
				uri := "data:image/png;base64," + base64.StdEncoding.EncodeToString(pbuf.Bytes())
				if _, err := fmt.Fprintf(w, `<image width="1" height="1" preserveAspectRatio="none" transform="matrix(%.6g %.6g %.6g %.6g %.6g %.6g)" href="%s"/>`+"\n",
					m[0], m[1], m[2], m[3], m[4], m[5], uri); err != nil {
					return err
				}
			}

		case ItemGroup:
			if it.Group == nil {
				continue
			}
			if _, err := fmt.Fprintf(w, `<g opacity="%.4g">`+"\n", it.Group.Alpha); err != nil {
				return err
			}
			if err := writeSVGItems(w, it.Group.Items, pageMat, clipID); err != nil {
				return err
			}
			if _, err := io.WriteString(w, "</g>\n"); err != nil {
				return err
			}
		}
	}
	for openClips > 0 {
		if _, err := io.WriteString(w, "</g>\n"); err != nil {
			return err
		}
		openClips--
	}
	return nil
}

func svgPathData(p Path, m Matrix) string {
	var b strings.Builder
	pi := 0
	for _, v := range p.Verbs {
		switch v {
		case VerbMoveTo:
			pt := m.Transform(p.Points[pi])
			pi++
			fmt.Fprintf(&b, "M%.4g %.4g ", pt.X, pt.Y)
		case VerbLineTo:
			pt := m.Transform(p.Points[pi])
			pi++
			fmt.Fprintf(&b, "L%.4g %.4g ", pt.X, pt.Y)
		case VerbQuadTo:
			c := m.Transform(p.Points[pi])
			e := m.Transform(p.Points[pi+1])
			pi += 2
			fmt.Fprintf(&b, "Q%.4g %.4g %.4g %.4g ", c.X, c.Y, e.X, e.Y)
		case VerbCubicTo:
			c1 := m.Transform(p.Points[pi])
			c2 := m.Transform(p.Points[pi+1])
			e := m.Transform(p.Points[pi+2])
			pi += 3
			fmt.Fprintf(&b, "C%.4g %.4g %.4g %.4g %.4g %.4g ", c1.X, c1.Y, c2.X, c2.Y, e.X, e.Y)
		case VerbClose:
			b.WriteString("Z ")
		}
	}
	return strings.TrimSpace(b.String())
}

func svgHexColor(c Color) string {
	clampByte := func(v float32) uint8 {
		if v <= 0 {
			return 0
		}
		if v >= 1 {
			return 255
		}
		return uint8(v*255 + 0.5)
	}
	return fmt.Sprintf("#%02x%02x%02x", clampByte(c.R), clampByte(c.G), clampByte(c.B))
}
