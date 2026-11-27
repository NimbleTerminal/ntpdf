// Copyright (c) 2026 Neomantra Corp
// SPDX-License-Identifier: MIT

// Package font implements PDF font loading, character encodings, Standard-14
// metric-compatible substitution, PostScript Type 1, CFF, TrueType, CIDFont,
// and Type 3 glyph outlines (ISO 32000-2 §9.6-§9.9).
package font

import (
	"strconv"
	"strings"
)

// Encoding maps 1-byte character codes [0..255] to PostScript glyph names and
// Unicode runes (ISO 32000-2 §9.6.6 & Annex D).
type Encoding struct {
	Names [256]string
}

// NewEncoding returns a copy of the named base encoding ("WinAnsiEncoding",
// "MacRomanEncoding", "StandardEncoding", "SymbolEncoding", "ZapfDingbatsEncoding").
func NewEncoding(name string) Encoding {
	switch name {
	case "WinAnsiEncoding":
		return buildWinAnsiEncoding()
	case "MacRomanEncoding":
		return buildMacRomanEncoding()
	case "SymbolEncoding":
		return buildSymbolEncoding()
	default:
		return buildStandardEncoding()
	}
}

// ApplyDifferences applies a PDF `/Differences [code1 /name1 /name2 ...]` list.
func (e *Encoding) ApplyDifferences(diffs []DiffEntry) {
	code := -1
	for _, d := range diffs {
		if d.IsCode {
			code = d.Code
			continue
		}
		if code >= 0 && code < 256 {
			e.Names[code] = d.Name
			code++
		}
	}
}

// DiffEntry represents either a starting code integer or a `/Name` in `/Differences`.
type DiffEntry struct {
	IsCode bool
	Code   int
	Name   string
}

// Rune returns the Unicode rune for 1-byte character code c.
func (e *Encoding) Rune(c byte) (rune, bool) {
	name := e.Names[c]
	if name == "" || name == ".notdef" {
		return 0, false
	}
	return GlyphToUnicode(name)
}

// GlyphToUnicode resolves a PostScript/AGL glyph name (including `uniXXXX` and
// `uXXXX` conventions) to a Unicode rune.
func GlyphToUnicode(name string) (rune, bool) {
	if name == "" || name == ".notdef" {
		return 0, false
	}
	if idx := strings.IndexByte(name, '.'); idx > 0 {
		name = name[:idx]
	}
	if r, ok := aglMap[name]; ok {
		return r, true
	}
	if strings.HasPrefix(name, "uni") && len(name) >= 7 {
		if v, err := strconv.ParseUint(name[3:7], 16, 32); err == nil {
			return rune(v), true
		}
	}
	if len(name) >= 5 && name[0] == 'u' {
		if v, err := strconv.ParseUint(name[1:], 16, 32); err == nil && v <= 0x10FFFF {
			return rune(v), true
		}
	}
	if len(name) == 1 && name[0] >= 0x20 && name[0] <= 0x7E {
		return rune(name[0]), true
	}
	return 0, false
}

func buildWinAnsiEncoding() Encoding {
	var e Encoding
	for c := 0x20; c <= 0x7E; c++ {
		e.Names[c] = asciiGlyphNames[c-0x20]
	}
	for c := 0xA0; c <= 0xFF; c++ {
		e.Names[c] = latin1HighNames[c-0xA0]
	}
	// Windows-1252 0x80..0x9F printable characters
	win80 := map[byte]string{
		0x80: "Euro", 0x82: "quotesinglbase", 0x83: "florin", 0x84: "quotedblbase",
		0x85: "ellipsis", 0x86: "dagger", 0x87: "daggerdbl", 0x88: "circumflex",
		0x89: "perthousand", 0x8A: "Scaron", 0x8B: "guilsinglleft", 0x8C: "OE",
		0x8E: "Zcaron", 0x91: "quoteleft", 0x92: "quoteright", 0x93: "quotedblleft",
		0x94: "quotedblright", 0x95: "bullet", 0x96: "endash", 0x97: "emdash",
		0x98: "tilde", 0x99: "trademark", 0x9A: "scaron", 0x9B: "guilsinglright",
		0x9C: "oe", 0x9E: "zcaron", 0x9F: "ydieresis",
	}
	for k, v := range win80 {
		e.Names[k] = v
	}
	return e
}

func buildStandardEncoding() Encoding {
	e := buildWinAnsiEncoding()
	// Clear Win1252 extras and apply Adobe StandardEncoding overrides
	for c := 0x80; c <= 0xFF; c++ {
		e.Names[c] = ""
	}
	e.Names[0x27] = "quoteright"
	e.Names[0x60] = "quoteleft"
	stdHigh := map[byte]string{
		0xA1: "exclamdown", 0xA2: "cent", 0xA3: "sterling", 0xA4: "fraction",
		0xA5: "yen", 0xA6: "florin", 0xA7: "section", 0xA8: "currency",
		0xA9: "quotesingle", 0xAA: "quotedblleft", 0xAB: "guillemotleft",
		0xAC: "guilsinglleft", 0xAD: "guilsinglright", 0xAE: "fi", 0xAF: "fl",
		0xB1: "endash", 0xB2: "dagger", 0xB3: "daggerdbl", 0xB4: "periodcentered",
		0xB6: "paragraph", 0xB7: "bullet", 0xB8: "quotesinglbase", 0xB9: "quotedblbase",
		0xBA: "quotedblright", 0xBB: "guillemotright", 0xBC: "ellipsis",
		0xBD: "perthousand", 0xBF: "questiondown",
		0xC1: "grave", 0xC2: "acute", 0xC3: "circumflex", 0xC4: "tilde",
		0xC5: "macron", 0xC6: "breve", 0xC7: "dotaccent", 0xC8: "dieresis",
		0xCA: "ring", 0xCB: "cedilla", 0xCD: "hungarumlaut", 0xCE: "ogonek", 0xCF: "caron",
		0xD0: "emdash", 0xE1: "AE", 0xE3: "ordfeminine", 0xE8: "Lslash", 0xE9: "Oslash",
		0xEA: "OE", 0xEB: "ordmasculine", 0xF1: "ae", 0xF5: "dotlessi", 0xF8: "lslash",
		0xF9: "oslash", 0xFA: "oe", 0xFB: "germandbls",
	}
	for k, v := range stdHigh {
		e.Names[k] = v
	}
	return e
}

func buildMacRomanEncoding() Encoding {
	var e Encoding
	for c := 0x20; c <= 0x7E; c++ {
		e.Names[c] = asciiGlyphNames[c-0x20]
	}
	macHigh := [128]string{
		"Adieresis", "Aring", "Ccedilla", "Eacute", "Ntilde", "Odieresis", "Udieresis", "aacute",
		"agrave", "acircumflex", "adieresis", "atilde", "aring", "ccedilla", "eacute", "egrave",
		"ecircumflex", "edieresis", "iacute", "igrave", "icircumflex", "idieresis", "ntilde", "oacute",
		"ograve", "ocircumflex", "odieresis", "otilde", "uacute", "ugrave", "ucircumflex", "udieresis",
		"dagger", "degree", "cent", "sterling", "section", "bullet", "paragraph", "germandbls",
		"registered", "copyright", "trademark", "acute", "dieresis", "notequal", "AE", "Oslash",
		"infinity", "plusminus", "lessequal", "greaterequal", "yen", "mu", "partialdiff", "summation",
		"product", "pi", "integral", "ordfeminine", "ordmasculine", "Omega", "ae", "oslash",
		"questiondown", "exclamdown", "logicalnot", "radical", "florin", "approxequal", "Delta", "guillemotleft",
		"guillemotright", "ellipsis", "space", "Agrave", "Atilde", "Otilde", "OE", "oe",
		"endash", "emdash", "quotedblleft", "quotedblright", "quoteleft", "quoteright", "divide", "lozenge",
		"ydieresis", "Ydieresis", "fraction", "currency", "guilsinglleft", "guilsinglright", "fi", "fl",
		"daggerdbl", "periodcentered", "quotesinglbase", "quotedblbase", "perthousand", "Acircumflex", "Ecircumflex", "Aacute",
		"Edieresis", "Egrave", "Iacute", "Icircumflex", "Idieresis", "Igrave", "Oacute", "Ocircumflex",
		"apple", "Ograve", "Uacute", "Ucircumflex", "Ugrave", "dotlessi", "circumflex", "tilde",
		"macron", "breve", "dotaccent", "ring", "cedilla", "hungarumlaut", "ogonek", "caron",
	}
	for i, nm := range macHigh {
		e.Names[0x80+i] = nm
	}
	return e
}

func buildSymbolEncoding() Encoding {
	var e Encoding
	for c := 0x20; c <= 0x7E; c++ {
		e.Names[c] = asciiGlyphNames[c-0x20]
	}
	sym := map[byte]string{
		0x41: "Alpha", 0x42: "Beta", 0x47: "Gamma", 0x44: "Delta", 0x50: "Pi", 0x53: "Sigma", 0x57: "Omega",
		0x61: "alpha", 0x62: "beta", 0x67: "gamma", 0x64: "delta", 0x6C: "lambda", 0x6D: "mu", 0x70: "pi", 0x73: "sigma", 0x77: "omega",
		0xA3: "lessequal", 0xA5: "infinity", 0xB0: "degree", 0xB1: "plusminus", 0xB3: "greaterequal",
		0xB4: "multiply", 0xB7: "bullet", 0xB8: "divide", 0xB9: "notequal", 0xBB: "approxequal",
	}
	for k, v := range sym {
		e.Names[k] = v
	}
	return e
}

var asciiGlyphNames = [95]string{
	"space", "exclam", "quotedbl", "numbersign", "dollar", "percent", "ampersand", "quotesingle",
	"parenleft", "parenright", "asterisk", "plus", "comma", "hyphen", "period", "slash",
	"zero", "one", "two", "three", "four", "five", "six", "seven",
	"eight", "nine", "colon", "semicolon", "less", "equal", "greater", "question",
	"at", "A", "B", "C", "D", "E", "F", "G",
	"H", "I", "J", "K", "L", "M", "N", "O",
	"P", "Q", "R", "S", "T", "U", "V", "W",
	"X", "Y", "Z", "bracketleft", "backslash", "bracketright", "asciicircum", "underscore",
	"grave", "a", "b", "c", "d", "e", "f", "g",
	"h", "i", "j", "k", "l", "m", "n", "o",
	"p", "q", "r", "s", "t", "u", "v", "w",
	"x", "y", "z", "braceleft", "bar", "braceright", "asciitilde",
}

var latin1HighNames = [96]string{
	"space", "exclamdown", "cent", "sterling", "currency", "yen", "brokenbar", "section",
	"dieresis", "copyright", "ordfeminine", "guillemotleft", "logicalnot", "hyphen", "registered", "macron",
	"degree", "plusminus", "twosuperior", "threesuperior", "acute", "mu", "paragraph", "periodcentered",
	"cedilla", "onesuperior", "ordmasculine", "guillemotright", "onequarter", "onehalf", "threequarters", "questiondown",
	"Agrave", "Aacute", "Acircumflex", "Atilde", "Adieresis", "Aring", "AE", "Ccedilla",
	"Egrave", "Eacute", "Ecircumflex", "Edieresis", "Igrave", "Iacute", "Icircumflex", "Idieresis",
	"Eth", "Ntilde", "Ograve", "Oacute", "Ocircumflex", "Otilde", "Odieresis", "multiply",
	"Oslash", "Ugrave", "Uacute", "Ucircumflex", "Udieresis", "Yacute", "Thorn", "germandbls",
	"agrave", "aacute", "acircumflex", "atilde", "adieresis", "aring", "ae", "ccedilla",
	"egrave", "eacute", "ecircumflex", "edieresis", "igrave", "iacute", "icircumflex", "idieresis",
	"eth", "ntilde", "ograve", "oacute", "ocircumflex", "otilde", "odieresis", "divide",
	"oslash", "ugrave", "uacute", "ucircumflex", "udieresis", "yacute", "thorn", "ydieresis",
}

var aglMap = func() map[string]rune {
	m := make(map[string]rune, 320)
	for i, nm := range asciiGlyphNames {
		m[nm] = rune(0x20 + i)
	}
	for i, nm := range latin1HighNames {
		if nm != "space" && nm != "hyphen" {
			m[nm] = rune(0xA0 + i)
		}
	}
	extras := map[string]rune{
		"nbspace": 0x00A0, "sfthyphen": 0x00AD,
		"Euro": 0x20AC, "euro": 0x20AC, "quotesinglbase": 0x201A, "florin": 0x0192,
		"quotedblbase": 0x201E, "ellipsis": 0x2026, "dagger": 0x2020, "daggerdbl": 0x2021,
		"circumflex": 0x02C6, "perthousand": 0x2030, "Scaron": 0x0160, "guilsinglleft": 0x2039,
		"OE": 0x0152, "Zcaron": 0x017D, "quoteleft": 0x2018, "quoteright": 0x2019,
		"quotedblleft": 0x201C, "quotedblright": 0x201D, "bullet": 0x2022, "endash": 0x2013,
		"emdash": 0x2014, "tilde": 0x02DC, "trademark": 0x2122, "scaron": 0x0161,
		"guilsinglright": 0x203A, "oe": 0x0153, "zcaron": 0x017E, "Ydieresis": 0x0178,
		"fi": 0xFB01, "fl": 0xFB02, "ff": 0xFB00, "ffi": 0xFB03, "ffl": 0xFB04,
		"Lslash": 0x0141, "lslash": 0x0142, "dotlessi": 0x0131, "fraction": 0x2044,
		"minus": 0x2212, "breve": 0x02D8, "dotaccent": 0x02D9, "ring": 0x02DA,
		"ogonek": 0x02DB, "hungarumlaut": 0x02DD, "caron": 0x02C7,
		"notequal": 0x2260, "infinity": 0x221E, "lessequal": 0x2264, "greaterequal": 0x2265,
		"partialdiff": 0x2202, "summation": 0x2211, "product": 0x220F, "pi": 0x03C0,
		"integral": 0x222B, "Omega": 0x03A9, "radical": 0x221A, "approxequal": 0x2248,
		"Delta": 0x0394, "lozenge": 0x25CA, "Alpha": 0x0391, "Beta": 0x0392,
		"Gamma": 0x0393, "Pi": 0x03A0, "Sigma": 0x03A3, "alpha": 0x03B1,
		"beta": 0x03B2, "gamma": 0x03B3, "delta": 0x03B4, "lambda": 0x03BB,
		"sigma": 0x03C3, "omega": 0x03C9,
	}
	for k, v := range extras {
		m[k] = v
	}
	return m
}()
