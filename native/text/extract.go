// Copyright (c) 2026 Neomantra Corp
// SPDX-License-Identifier: MIT

package text

import (
	"math"
	"sort"
	"strings"

	"nimbleterminal.dev/ntpdf/native/displaylist"
)

// Span is a positioned Unicode text span extracted from a displaylist.Page.
type Span struct {
	Text     string
	BBox     displaylist.Rect
	FontSize float64
}

// ExtractPage extracts reading-order Unicode text from dl's PlacedGlyph items
// (including nested transparency groups).
func ExtractPage(dl displaylist.Page) string {
	var glyphs []spanGlyph
	wPt, hPt := dl.RotatedSizePoints()
	// Use 1 pt = 1 unit top-down reading space so rotated pages sort top-to-bottom, left-to-right.
	readMat := dl.DeviceMatrix(max(1, int(math.Round(wPt*100))), max(1, int(math.Round(hPt*100))))
	collectGlyphs(dl.Items, readMat, &glyphs)
	if len(glyphs) == 0 {
		return ""
	}

	// Group into visual lines by baseline Y within tolerance
	type line struct {
		y      float64
		height float64
		glyphs []spanGlyph
	}
	var lines []line
	for _, g := range glyphs {
		placed := false
		tol := max(2.0, g.size*0.45)
		for li := range lines {
			if math.Abs(lines[li].y-g.y) <= tol {
				lines[li].glyphs = append(lines[li].glyphs, g)
				placed = true
				break
			}
		}
		if !placed {
			lines = append(lines, line{y: g.y, height: max(4.0, g.size), glyphs: []spanGlyph{g}})
		}
	}

	sort.SliceStable(lines, func(i, j int) bool {
		return lines[i].y < lines[j].y
	})

	var outLines []string
	for _, ln := range lines {
		sort.SliceStable(ln.glyphs, func(i, j int) bool {
			return ln.glyphs[i].x < ln.glyphs[j].x
		})
		var b strings.Builder
		prevEnd := 0.0
		hasPrev := false
		for _, g := range ln.glyphs {
			if hasPrev {
				gap := g.x - prevEnd
				spaceThresh := max(1.5, g.size*0.20)
				if gap > spaceThresh && !strings.HasSuffix(b.String(), " ") && !strings.HasPrefix(g.text, " ") {
					b.WriteByte(' ')
				}
			}
			b.WriteString(g.text)
			prevEnd = max(g.xEnd, g.x)
			hasPrev = true
		}
		trimmed := strings.TrimSpace(b.String())
		if trimmed != "" {
			outLines = append(outLines, trimmed)
		}
	}
	return strings.Join(outLines, "\n")
}

type spanGlyph struct {
	text string
	x    float64
	xEnd float64
	y    float64
	size float64
}

func collectGlyphs(items []displaylist.Item, readMat displaylist.Matrix, out *[]spanGlyph) {
	for _, it := range items {
		if len(it.Source.XObjectStack) > 0 && strings.HasPrefix(it.Source.XObjectStack[0], "Annot:") {
			continue
		}
		switch it.Kind {
		case displaylist.ItemGlyphRun:
			if it.Glyphs == nil {
				continue
			}
			for _, g := range it.Glyphs.Glyphs {
				if g.Unicode == "" {
					continue
				}
				p0 := readMat.Transform(g.Origin)
				p1 := readMat.Transform(displaylist.Point{
					X: g.Origin.X + g.Advance.X,
					Y: g.Origin.Y + g.Advance.Y,
				})
				*out = append(*out, spanGlyph{
					text: g.Unicode,
					x:    p0.X / 100.0,
					xEnd: p1.X / 100.0,
					y:    p0.Y / 100.0,
					size: max(4.0, it.Glyphs.FontSize),
				})
			}
		case displaylist.ItemGroup:
			if it.Group != nil {
				collectGlyphs(it.Group.Items, readMat, out)
			}
		}
	}
}
