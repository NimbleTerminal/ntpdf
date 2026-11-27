// Copyright (c) 2026 Neomantra Corp
// SPDX-License-Identifier: MIT

package text_test

import (
	"testing"

	"nimbleterminal.dev/ntpdf/native/displaylist"
	"nimbleterminal.dev/ntpdf/native/text"
)

func TestParseCMapAndToUnicode(t *testing.T) {
	src := []byte(`
begincmap
1 begincodespacerange
<0000> <FFFF>
endcodespacerange
1 beginbfchar
<0010> <00480069>
endbfchar
2 beginbfrange
<0020> <0022> <0041>
<0030> <0031> [<03B1> <03B2>]
endbfrange
endcmap
`)
	cm, err := text.ParseCMap(src)
	if err != nil {
		t.Fatalf("ParseCMap: %v", err)
	}
	if got, ok := cm.LookupUnicode(text.CodeUnit{Code: 0x0010, ByteLen: 2}); !ok || got != "Hi" {
		t.Fatalf("bfchar LookupUnicode(0x0010) = %q, %v", got, ok)
	}
	if got, ok := cm.LookupUnicode(text.CodeUnit{Code: 0x0022, ByteLen: 2}); !ok || got != "C" {
		t.Fatalf("bfrange LookupUnicode(0x0022) = %q, %v", got, ok)
	}
	if got, ok := cm.LookupUnicode(text.CodeUnit{Code: 0x0031, ByteLen: 2}); !ok || got != "β" {
		t.Fatalf("bfrange array LookupUnicode(0x0031) = %q, %v", got, ok)
	}

	dl := displaylist.Page{
		PageNum:  1,
		MediaBox: displaylist.Rect{X0: 0, Y0: 0, X1: 200, Y1: 200},
		Items: []displaylist.Item{{
			Kind: displaylist.ItemGlyphRun,
			Glyphs: &displaylist.GlyphRun{
				FontSize: 12,
				Glyphs: []displaylist.PlacedGlyph{
					{Unicode: "Hello", Origin: displaylist.Point{X: 20, Y: 150}, Advance: displaylist.Point{X: 28, Y: 0}},
					{Unicode: "World", Origin: displaylist.Point{X: 54, Y: 150}, Advance: displaylist.Point{X: 30, Y: 0}},
				},
			},
		}},
	}
	if got := text.ExtractPage(dl); got != "Hello World" {
		t.Fatalf("ExtractPage = %q, want %q", got, "Hello World")
	}
}

func FuzzCMapParser(f *testing.F) {
	f.Add([]byte("begincmap\n1 begincodespacerange\n<00> <FF>\nendcodespacerange\n1 beginbfchar\n<41> <0041>\nendbfchar\nendcmap\n"))
	f.Fuzz(func(t *testing.T, data []byte) {
		cm, err := text.ParseCMap(data)
		if err != nil || cm == nil {
			return
		}
		units := cm.DecodeCodeUnits([]byte{0x00, 0x41, 0x42}, 2)
		for _, u := range units {
			_, _ = cm.LookupCID(u)
			_, _ = cm.LookupUnicode(u)
		}
	})
}
