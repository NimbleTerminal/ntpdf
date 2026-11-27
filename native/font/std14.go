// Copyright (c) 2026 Neomantra Corp
// SPDX-License-Identifier: MIT

package font

import (
	"bytes"
	"sync"

	gtfont "github.com/go-text/typesetting/font"
	"nimbleterminal.dev/ntfonts"
)

type std14Spec struct {
	canonical string
	ntFamily  string
	ntVariant string
	metrics   string // "helvetica", "helvetica-bold", "courier", "times", "times-bold", "symbol"
}

var std14Aliases = map[string]std14Spec{
	"Helvetica":             {"Helvetica", "IBM Plex Sans", "Regular", "helvetica"},
	"Helvetica-Bold":        {"Helvetica-Bold", "IBM Plex Sans", "Bold", "helvetica-bold"},
	"Helvetica-Oblique":     {"Helvetica-Oblique", "IBM Plex Sans", "Italic", "helvetica"},
	"Helvetica-BoldOblique": {"Helvetica-BoldOblique", "IBM Plex Sans", "BoldItalic", "helvetica-bold"},
	"Arial":                 {"Helvetica", "IBM Plex Sans", "Regular", "helvetica"},
	"Arial,Bold":            {"Helvetica-Bold", "IBM Plex Sans", "Bold", "helvetica-bold"},
	"Arial,Italic":          {"Helvetica-Oblique", "IBM Plex Sans", "Italic", "helvetica"},
	"Arial,BoldItalic":      {"Helvetica-BoldOblique", "IBM Plex Sans", "BoldItalic", "helvetica-bold"},
	"ArialMT":               {"Helvetica", "IBM Plex Sans", "Regular", "helvetica"},
	"Arial-BoldMT":          {"Helvetica-Bold", "IBM Plex Sans", "Bold", "helvetica-bold"},
	"Arial-ItalicMT":        {"Helvetica-Oblique", "IBM Plex Sans", "Italic", "helvetica"},
	"Arial-BoldItalicMT":    {"Helvetica-BoldOblique", "IBM Plex Sans", "BoldItalic", "helvetica-bold"},

	"Courier":             {"Courier", "IBM Plex Mono", "Regular", "courier"},
	"Courier-Bold":        {"Courier-Bold", "IBM Plex Mono", "Bold", "courier"},
	"Courier-Oblique":     {"Courier-Oblique", "IBM Plex Mono", "Italic", "courier"},
	"Courier-BoldOblique": {"Courier-BoldOblique", "IBM Plex Mono", "BoldItalic", "courier"},
	"CourierNew":          {"Courier", "IBM Plex Mono", "Regular", "courier"},
	"CourierNewPSMT":      {"Courier", "IBM Plex Mono", "Regular", "courier"},

	"Times-Roman":            {"Times-Roman", "Source Serif 4", "Regular", "times"},
	"Times-Bold":             {"Times-Bold", "Source Serif 4", "Bold", "times-bold"},
	"Times-Italic":           {"Times-Italic", "Source Serif 4", "Italic", "times"},
	"Times-BoldItalic":       {"Times-BoldItalic", "Source Serif 4", "BoldItalic", "times-bold"},
	"TimesNewRoman":          {"Times-Roman", "Source Serif 4", "Regular", "times"},
	"TimesNewRomanPSMT":      {"Times-Roman", "Source Serif 4", "Regular", "times"},
	"TimesNewRomanPS-BoldMT": {"Times-Bold", "Source Serif 4", "Bold", "times-bold"},

	"Symbol":       {"Symbol", "Noto Sans Symbols 2", "Regular", "symbol"},
	"ZapfDingbats": {"ZapfDingbats", "Noto Sans Symbols 2", "Regular", "symbol"},
}

var (
	ntFaceCacheMu sync.Mutex
	ntFaceCache   = map[string]*gtfont.Font{}
)

func loadNTFont(family, variant string) (*gtfont.Face, error) {
	key := family + "|" + variant
	ntFaceCacheMu.Lock()
	parsed := ntFaceCache[key]
	ntFaceCacheMu.Unlock()
	if parsed != nil {
		return gtfont.NewFace(parsed), nil
	}
	raw, err := ntfonts.Embedded.Face(family, variant)
	if err != nil {
		return nil, err
	}
	face, err := gtfont.ParseTTF(bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	ntFaceCacheMu.Lock()
	ntFaceCache[key] = face.Font
	ntFaceCacheMu.Unlock()
	return face, nil
}

// LookupStandard14 checks whether baseFont is one of PDF's Standard 14 base
// fonts (or standard Acrobat aliases) and returns its canonical name, an
// ntfonts substitute Face, and a glyph-width function in 1/1000 em units.
func LookupStandard14(baseFont string) (canonical string, face *gtfont.Face, afmWidth func(glyphName string, r rune) float64, ok bool) {
	spec, found := std14Aliases[baseFont]
	if !found {
		return "", nil, nil, false
	}
	f, err := loadNTFont(spec.ntFamily, spec.ntVariant)
	if err != nil {
		return "", nil, nil, false
	}
	wFn := func(glyphName string, r rune) float64 {
		return standard14Width(spec.metrics, glyphName, r)
	}
	return spec.canonical, f, wFn, true
}

// standard14Width returns the Adobe Core 14 AFM advance width (in 1/1000 em).
func standard14Width(kind, glyphName string, r rune) float64 {
	if kind == "courier" {
		return 600
	}
	switch kind {
	case "helvetica":
		if r >= 0x20 && r <= 0x7E {
			return float64(helveticaASCIIWidths[r-0x20])
		}
		return 556
	case "helvetica-bold":
		if r >= 0x20 && r <= 0x7E {
			return float64(helveticaBoldASCIIWidths[r-0x20])
		}
		return 611
	case "times":
		if r >= 0x20 && r <= 0x7E {
			return float64(timesASCIIWidths[r-0x20])
		}
		return 500
	case "times-bold":
		if r >= 0x20 && r <= 0x7E {
			return float64(timesBoldASCIIWidths[r-0x20])
		}
		return 500
	default:
		return 600
	}
}

// Exact Adobe AFM ASCII [0x20..0x7E] widths (in 1/1000 em) for Helvetica, Helvetica-Bold, Times-Roman, Times-Bold.
var helveticaASCIIWidths = [95]uint16{
	278, 278, 355, 556, 556, 889, 667, 191, 333, 333, 389, 584, 278, 333, 278, 278,
	556, 556, 556, 556, 556, 556, 556, 556, 556, 556, 278, 278, 584, 584, 584, 556,
	1015, 667, 667, 722, 722, 667, 611, 778, 722, 278, 500, 667, 556, 833, 722, 778,
	667, 778, 722, 667, 611, 722, 667, 944, 667, 667, 611, 278, 278, 278, 469, 556,
	333, 556, 556, 500, 556, 556, 278, 556, 556, 222, 222, 500, 222, 833, 556, 556,
	556, 556, 333, 500, 278, 556, 500, 722, 500, 500, 500, 334, 260, 334, 584,
}

var helveticaBoldASCIIWidths = [95]uint16{
	278, 333, 474, 556, 556, 889, 722, 238, 333, 333, 389, 584, 278, 333, 278, 278,
	556, 556, 556, 556, 556, 556, 556, 556, 556, 556, 333, 333, 584, 584, 584, 611,
	975, 722, 722, 722, 722, 667, 611, 778, 722, 278, 556, 722, 611, 833, 722, 778,
	667, 778, 722, 667, 611, 722, 667, 944, 667, 667, 611, 333, 278, 333, 584, 556,
	333, 556, 611, 556, 611, 556, 333, 611, 611, 278, 278, 556, 278, 889, 611, 611,
	611, 611, 389, 556, 333, 611, 556, 778, 556, 556, 500, 389, 280, 389, 584,
}

var timesASCIIWidths = [95]uint16{
	250, 333, 408, 500, 500, 833, 778, 180, 333, 333, 500, 564, 250, 333, 250, 278,
	500, 500, 500, 500, 500, 500, 500, 500, 500, 500, 278, 278, 564, 564, 564, 444,
	921, 722, 667, 667, 722, 611, 556, 722, 722, 333, 389, 722, 611, 889, 722, 722,
	556, 722, 667, 556, 611, 722, 722, 944, 722, 722, 611, 333, 278, 333, 469, 500,
	333, 444, 500, 444, 500, 444, 333, 500, 500, 278, 278, 500, 278, 778, 500, 500,
	500, 500, 333, 389, 278, 500, 500, 722, 500, 500, 444, 480, 200, 480, 541,
}

var timesBoldASCIIWidths = [95]uint16{
	250, 333, 555, 500, 500, 1000, 833, 278, 333, 333, 500, 570, 250, 333, 250, 278,
	500, 500, 500, 500, 500, 500, 500, 500, 500, 500, 333, 333, 570, 570, 570, 500,
	930, 722, 667, 722, 722, 667, 611, 778, 778, 389, 500, 778, 667, 944, 722, 778,
	611, 778, 722, 556, 667, 722, 722, 1000, 722, 722, 667, 333, 278, 333, 581, 500,
	333, 500, 556, 444, 556, 444, 333, 500, 556, 278, 333, 556, 278, 833, 556, 500,
	556, 556, 444, 389, 333, 556, 500, 722, 500, 500, 444, 394, 220, 394, 520,
}
