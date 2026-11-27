// Copyright (c) 2026 Neomantra Corp
// SPDX-License-Identifier: MIT

package displaylist_test

import (
	"bytes"
	"strings"
	"testing"

	"nimbleterminal.dev/ntpdf/native/displaylist"
)

func TestPageGeometryAndFormatTrace(t *testing.T) {
	pg := displaylist.Page{
		PageNum:  1,
		MediaBox: displaylist.Rect{X0: 0, Y0: 0, X1: 400, Y1: 600},
		CropBox:  displaylist.Rect{X0: 20, Y0: 30, X1: 380, Y1: 570},
		Rotation: 90,
		Items: []displaylist.Item{
			{
				Kind: displaylist.ItemFillPath,
				Source: displaylist.SourceSpan{
					StreamObj:  4,
					OpIndex:    2,
					ByteOffset: 18,
					Operator:   "f",
				},
				Fill: &displaylist.FillPath{
					Rule: displaylist.FillNonZero,
					CTM:  displaylist.Identity(),
					Paint: displaylist.Paint{
						Kind:  displaylist.PaintSolid,
						Alpha: 1.0,
						Color: displaylist.Color{R: 0.2, G: 0.4, B: 0.8},
					},
				},
			},
		},
	}

	wPt, hPt := pg.RotatedSizePoints()
	if wPt != 540 || hPt != 360 {
		t.Fatalf("RotatedSizePoints = (%v, %v), want (540, 360)", wPt, hPt)
	}

	var buf bytes.Buffer
	if err := pg.FormatTrace(&buf); err != nil {
		t.Fatalf("FormatTrace: %v", err)
	}
	if !strings.Contains(buf.String(), "obj:4+18#2 f") {
		t.Fatalf("FormatTrace missing source provenance: %s", buf.String())
	}
}
