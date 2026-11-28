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

// ExtractPage extracts Unicode text from dl's PlacedGlyph items in logical
// content-stream order while sorting consecutive same-baseline runs left-to-right
// (preserving multi-column reading order without scrambling right-aligned running
// headers/footers) and normalizing visual-order Arabic Presentation Forms.
func ExtractPage(dl displaylist.Page) string {
	var glyphs []spanGlyph
	wPt, hPt := dl.RotatedSizePoints()
	readMat := dl.DeviceMatrix(max(1, int(math.Round(wPt*100))), max(1, int(math.Round(hPt*100))))
	collectGlyphs(dl.Items, readMat, &glyphs)
	if len(glyphs) == 0 {
		return ""
	}

	// Partition consecutive stream-order glyphs into contiguous baseline groups.
	// Unlike global Y-sorting, this never merges across separate columns; within a
	// single unbroken baseline (e.g. a header/footer where the page number is drawn
	// before the title), glyphs sort left-to-right by X.
	var groups [][]spanGlyph
	for _, g := range glyphs {
		if len(groups) == 0 {
			groups = append(groups, []spanGlyph{g})
			continue
		}
		cur := groups[len(groups)-1]
		ref := cur[len(cur)-1]
		minSz := min(g.size, ref.size)
		lineThresh := max(2.0, minSz*0.45)
		if math.Abs(g.y-ref.y) <= lineThresh {
			groups[len(groups)-1] = append(cur, g)
		} else {
			groups = append(groups, []spanGlyph{g})
		}
	}

	var outLines []string
	for _, grp := range groups {
		sort.SliceStable(grp, func(i, j int) bool {
			if math.Abs(grp[i].x-grp[j].x) > 0.5 {
				return grp[i].x < grp[j].x
			}
			return false
		})
		var b strings.Builder
		hasPrev := false
		var prev spanGlyph
		for _, g := range grp {
			if hasPrev {
				minSz := min(g.size, prev.size)
				gap := g.x - prev.xEnd
				spaceThresh := max(0.9, minSz*0.18)
				if gap > spaceThresh && !endsWithSpace(b.String()) && !startsWithSpace(g.text) {
					b.WriteByte(' ')
				}
			}
			b.WriteString(g.text)
			prev = g
			if prev.xEnd < prev.x {
				prev.xEnd = prev.x
			}
			hasPrev = true
		}
		line := strings.TrimSpace(normalizeVisualArabicLine(b.String()))
		if line != "" {
			outLines = append(outLines, line)
		}
	}

	return strings.Join(outLines, "\n")
}

func endsWithSpace(s string) bool {
	if len(s) == 0 {
		return true
	}
	last := s[len(s)-1]
	return last == ' ' || last == '\n' || last == '\t' || last == '\r'
}

func startsWithSpace(s string) bool {
	if len(s) == 0 {
		return true
	}
	return s[0] == ' ' || s[0] == '\n' || s[0] == '\t' || s[0] == '\r'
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

// normalizeVisualArabicLine detects lines encoded with Arabic Presentation
// Forms (U+FB50..U+FDFF, U+FE70..U+FEFC) positioned in visual left-to-right
// order, reverses the visual line into logical RTL reading order, and maps
// presentation forms to canonical base Arabic (U+0621..U+064A).
func normalizeVisualArabicLine(s string) string {
	hasPresForm := false
	for _, r := range s {
		if (r >= 0xFB50 && r <= 0xFDFF) || (r >= 0xFE70 && r <= 0xFEFC) {
			hasPresForm = true
			break
		}
	}
	if !hasPresForm {
		return s
	}
	runes := []rune(s)
	for i, j := 0, len(runes)-1; i < j; i, j = i+1, j-1 {
		runes[i], runes[j] = runes[j], runes[i]
	}
	var out strings.Builder
	for _, r := range runes {
		out.WriteString(decomposeArabicPresForm(r))
	}
	return out.String()
}

func decomposeArabicPresForm(r rune) string {
	switch {
	case r == 0xFE80:
		return "\u0621"
	case r >= 0xFE81 && r <= 0xFE82:
		return "\u0622"
	case r >= 0xFE83 && r <= 0xFE84:
		return "\u0623"
	case r >= 0xFE85 && r <= 0xFE86:
		return "\u0624"
	case r >= 0xFE87 && r <= 0xFE88:
		return "\u0625"
	case r >= 0xFE89 && r <= 0xFE8C:
		return "\u0626"
	case r >= 0xFE8D && r <= 0xFE8E:
		return "\u0627"
	case r >= 0xFE8F && r <= 0xFE92:
		return "\u0628"
	case r >= 0xFE93 && r <= 0xFE94:
		return "\u0629"
	case r >= 0xFE95 && r <= 0xFE98:
		return "\u062A"
	case r >= 0xFE99 && r <= 0xFE9C:
		return "\u062B"
	case r >= 0xFE9D && r <= 0xFEA0:
		return "\u062C"
	case r >= 0xFEA1 && r <= 0xFEA4:
		return "\u062D"
	case r >= 0xFEA5 && r <= 0xFEA8:
		return "\u062E"
	case r >= 0xFEA9 && r <= 0xFEAA:
		return "\u062F"
	case r >= 0xFEAB && r <= 0xFEAC:
		return "\u0630"
	case r >= 0xFEAD && r <= 0xFEAE:
		return "\u0631"
	case r >= 0xFEAF && r <= 0xFEB0:
		return "\u0632"
	case r >= 0xFEB1 && r <= 0xFEB4:
		return "\u0633"
	case r >= 0xFEB5 && r <= 0xFEB8:
		return "\u0634"
	case r >= 0xFEB9 && r <= 0xFEBC:
		return "\u0635"
	case r >= 0xFEBD && r <= 0xFEC0:
		return "\u0636"
	case r >= 0xFEC1 && r <= 0xFEC4:
		return "\u0637"
	case r >= 0xFEC5 && r <= 0xFEC8:
		return "\u0638"
	case r >= 0xFEC9 && r <= 0xFECC:
		return "\u0639"
	case r >= 0xFECD && r <= 0xFED0:
		return "\u063A"
	case r >= 0xFED1 && r <= 0xFED4:
		return "\u0641"
	case r >= 0xFED5 && r <= 0xFED8:
		return "\u0642"
	case r >= 0xFED9 && r <= 0xFEDC:
		return "\u0643"
	case r >= 0xFEDD && r <= 0xFEE0:
		return "\u0644"
	case r >= 0xFEE1 && r <= 0xFEE4:
		return "\u0645"
	case r >= 0xFEE5 && r <= 0xFEE8:
		return "\u0646"
	case r >= 0xFEE9 && r <= 0xFEEC:
		return "\u0647"
	case r >= 0xFEED && r <= 0xFEEE:
		return "\u0648"
	case r >= 0xFEEF && r <= 0xFEF0:
		return "\u0649"
	case r >= 0xFEF1 && r <= 0xFEF4:
		return "\u064A"
	case r >= 0xFEF5 && r <= 0xFEF6:
		return "\u0644\u0622"
	case r >= 0xFEF7 && r <= 0xFEF8:
		return "\u0644\u0623"
	case r >= 0xFEF9 && r <= 0xFEFA:
		return "\u0644\u0625"
	case r >= 0xFEFB && r <= 0xFEFC:
		return "\u0644\u0627"
	case r == 0xFC0B, r == 0xFC8B, r == 0xFCCB, r == 0xFCCC: // Lam-Khah ligature
		return "\u0644\u062E"
	case r == 0xFCCA: // Lam-Hah initial
		return "\u0644\u062D"
	case r == 0xFCC9: // Lam-Jeem initial
		return "\u0644\u062C"
	case r == 0xFCCD: // Lam-Meem initial
		return "\u0644\u0645"
	}
	return string(r)
}
