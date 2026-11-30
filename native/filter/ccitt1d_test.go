// Copyright (c) 2026 Neomantra Corp
// SPDX-License-Identifier: MIT

package filter

import (
	"bytes"
	"context"
	"io"
	"testing"

	"golang.org/x/image/ccitt"
	"nimbleterminal.dev/ntpdf/native"
)

func packBitString(bits string) []byte {
	out := make([]byte, (len(bits)+7)/8)
	for i := 0; i < len(bits); i++ {
		if bits[i] == '1' {
			out[i>>3] |= 1 << uint(7-(i&7))
		}
	}
	return out
}

func TestCCITTGroup31DWithoutEOLAndFullTableParity(t *testing.T) {
	ctx := context.Background()
	prof := native.DefaultProfile()

	// 1. Exact 8x1 Group 3 fax image with /K 0 and /EndOfLine false:
	//    T.4 white terminating run 8 = "10011" -> 0x98, no 12-bit EOL marker.
	outWhite, err := DecodePipeline(ctx, []byte{0x98}, []Step{{
		Name:   "CCITTFaxDecode",
		Params: Params{K: 0, EndOfLine: false, Columns: 8, HasColumns: true, Rows: 1},
	}}, prof, nil)
	if err != nil {
		t.Fatalf("8x1 K=0 EndOfLine=false CCITT failed: %v", err)
	}
	if !bytes.Equal(outWhite, []byte{0xFF}) {
		t.Fatalf("8x1 white row = %x, want ff", outWhite)
	}

	outInvert, err := DecodePipeline(ctx, []byte{0x98}, []Step{{
		Name:   "CCITTFaxDecode",
		Params: Params{K: 0, EndOfLine: false, BlackIs1: true, Columns: 8, HasColumns: true, Rows: 1},
	}}, prof, nil)
	if err != nil {
		t.Fatalf("8x1 K=0 EndOfLine=false BlackIs1=true CCITT failed: %v", err)
	}
	if !bytes.Equal(outInvert, []byte{0x00}) {
		t.Fatalf("8x1 white row (BlackIs1=true) = %x, want 00", outInvert)
	}

	// 2. Multi-row mixed runs without EOLs (Row 0: 4 white + 4 black = 0xF0;
	//    Row 1: 0 white + 4 black + 4 white = 0x0F).
	twoRowBits := "1011" + "011" + "00110101" + "011" + "1011"
	twoRowOut, err := DecodePipeline(ctx, packBitString(twoRowBits), []Step{{
		Name:   "CCITTFaxDecode",
		Params: Params{K: 0, EndOfLine: false, Columns: 8, HasColumns: true, Rows: 2},
	}}, prof, nil)
	if err != nil {
		t.Fatalf("2-row mixed EOL-less CCITT failed: %v", err)
	}
	if !bytes.Equal(twoRowOut, []byte{0xF0, 0x0F}) {
		t.Fatalf("2-row mixed = %x, want f00f", twoRowOut)
	}

	// 3. Cross-verify EVERY White and Black T.4 Huffman code (all 208 codes:
	//    0..63 terminating, 64..1728 make-up, and 1792..2560 extended make-up)
	//    against golang.org/x/image/ccitt.NewReader (Group3).
	const eol = "000000000001"
	const rtc = eol + eol + eol + eol + eol + eol
	whiteZero := "00110101"
	blackZero := "0000110111"

	var allWhite []ccittCodeSpec
	allWhite = append(allWhite, ccittWhiteSpecs...)
	allWhite = append(allWhite, ccittExtendedSpecs...)
	for _, sp := range allWhite {
		cols := int(sp.run) + 1
		rowCode := sp.bits
		if sp.run >= 64 {
			rowCode += whiteZero // terminate make-up run with 0 white
		}
		rowCode += "010" // 1 black pixel so cols >= 1 even for run==0

		withEOL := packBitString(eol + rowCode + rtc)
		refR := ccitt.NewReader(bytes.NewReader(withEOL), ccitt.MSB, ccitt.Group3, cols, 1, nil)
		want, rerr := io.ReadAll(refR)
		if rerr != nil {
			t.Fatalf("x/image/ccitt rejected white run=%d (%s): %v", sp.run, sp.bits, rerr)
		}

		noEOL := packBitString(rowCode)
		got, gerr := DecodePipeline(ctx, noEOL, []Step{{
			Name:   "CCITTFaxDecode",
			Params: Params{K: 0, EndOfLine: false, Columns: cols, HasColumns: true, Rows: 1},
		}}, prof, nil)
		if gerr != nil {
			t.Fatalf("DecodePipeline rejected white run=%d (%s): %v", sp.run, sp.bits, gerr)
		}
		if !bytes.Equal(got, want) {
			t.Fatalf("white run=%d (%s) mismatch: got %x, want %x", sp.run, sp.bits, got, want)
		}
	}

	var allBlack []ccittCodeSpec
	allBlack = append(allBlack, ccittBlackSpecs...)
	allBlack = append(allBlack, ccittExtendedSpecs...)
	for _, sp := range allBlack {
		cols := int(sp.run) + 1
		// Start row with 1 white pixel ("000111"), then black code (+ blackZero if make-up).
		rowCode := "000111" + sp.bits
		if sp.run >= 64 {
			rowCode += blackZero
		}

		withEOL := packBitString(eol + rowCode + rtc)
		refR := ccitt.NewReader(bytes.NewReader(withEOL), ccitt.MSB, ccitt.Group3, cols, 1, nil)
		want, rerr := io.ReadAll(refR)
		if rerr != nil {
			t.Fatalf("x/image/ccitt rejected black run=%d (%s): %v", sp.run, sp.bits, rerr)
		}

		noEOL := packBitString(rowCode)
		got, gerr := DecodePipeline(ctx, noEOL, []Step{{
			Name:   "CCITTFaxDecode",
			Params: Params{K: 0, EndOfLine: false, Columns: cols, HasColumns: true, Rows: 1},
		}}, prof, nil)
		if gerr != nil {
			t.Fatalf("DecodePipeline rejected black run=%d (%s): %v", sp.run, sp.bits, gerr)
		}
		if !bytes.Equal(got, want) {
			t.Fatalf("black run=%d (%s) mismatch: got %x, want %x", sp.run, sp.bits, got, want)
		}
	}
}

func TestCCITTUnknownHeightEndsAtBytePadding(t *testing.T) {
	profile := native.DefaultProfile()
	profile.Budget.MaxStreamBytes = 1
	profile.Budget.MaxImagePixels = 8
	out, err := DecodePipeline(context.Background(), []byte{0x98}, []Step{{
		Name: "CCITTFaxDecode", Params: Params{Columns: 8, HasColumns: true, HasEndOfBlock: true},
	}}, profile, nil)
	if err != nil || !bytes.Equal(out, []byte{0xff}) {
		t.Fatalf("single padded row = %x, %v", out, err)
	}
}
