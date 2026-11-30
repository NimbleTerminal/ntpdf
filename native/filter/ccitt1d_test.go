// Copyright (c) 2026 Neomantra Corp
// SPDX-License-Identifier: MIT

package filter

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"io"
	"strings"
	"testing"
	"testing/iotest"
	"time"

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
		cols := int(sp.run) + 2
		// Start row with 1 white pixel ("000111"), then black code (+ blackZero if make-up).
		rowCode := "000111" + sp.bits
		if sp.run >= 64 {
			rowCode += blackZero
		}
		rowCode += "000111" // Keep even the zero-length black run inside the scanline.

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

func encodeTestRun1D(run int, white bool) string {
	specs := ccittBlackSpecs
	if white {
		specs = ccittWhiteSpecs
	}
	findCode := func(target int) string {
		for _, sp := range specs {
			if int(sp.run) == target {
				return sp.bits
			}
		}
		for _, sp := range ccittExtendedSpecs {
			if int(sp.run) == target {
				return sp.bits
			}
		}
		panic("missing T.4 code")
	}
	var out string
	for run >= 64 {
		chunk := (run / 64) * 64
		if chunk > 2560 {
			chunk = 2560
		}
		out += findCode(chunk)
		run -= chunk
	}
	out += findCode(run)
	return out
}

func encodeTestRow1D(row []byte, cols int, blackIs1 bool) string {
	var bits string
	x := 0
	white := true
	for x < cols {
		n := 0
		for x+n < cols && refPixelWhite(row, x+n, blackIs1) == white {
			n++
		}
		bits += encodeTestRun1D(n, white)
		x += n
		white = !white
	}
	return bits
}

func encodeTestRow2D(row, refRow []byte, cols int, blackIs1 bool) string {
	vCodes := map[int]string{
		-3: "0000010",
		-2: "000010",
		-1: "010",
		0:  "1",
		1:  "011",
		2:  "000011",
		3:  "0000011",
	}
	nextChange := func(r []byte, from int, curWhite bool) int {
		start := max(from, 0)
		for x := start; x < cols; x++ {
			if refPixelWhite(r, x, blackIs1) != curWhite {
				return x
			}
		}
		return cols
	}
	var bits string
	a0 := -1
	white := true
	for a0 < cols {
		startX := max(a0, 0)
		a1 := nextChange(row, startX, white)
		b1, b2 := findRefChanges(refRow, cols, a0, white, blackIs1)
		if b2 < a1 {
			bits += "0001" // Pass mode
			a0 = b2
			continue
		}
		if d := a1 - b1; d >= -3 && d <= 3 {
			bits += vCodes[d]
			a0 = a1
			white = !white
			continue
		}
		a2 := nextChange(row, a1, !white)
		bits += "001" + encodeTestRun1D(a1-startX, white) + encodeTestRun1D(a2-a1, !white)
		a0 = a2
	}
	return bits
}

func TestCCITTGroup3Mixed2DParityAndBounds(t *testing.T) {
	ctx := context.Background()
	prof := native.DefaultProfile()
	const eol = "000000000001"
	const eofbG4 = eol + eol
	const rtc2D = eol + "1" + eol + "1" + eol + "1" + eol + "1" + eol + "1" + eol + "1"

	for _, cols := range []int{8, 13, 64, 73} {
		rowBytes := (cols + 7) / 8
		const numRows = 8
		want := make([]byte, numRows*rowBytes)

		// Construct diverse rows exercising Pass, Horizontal (including >=64 make-up),
		// V(0), VR(1..3), VL(1..3), black at x=0, all-white, and all-black rows.
		setWhite := func(rIdx, x int) {
			want[rIdx*rowBytes+(x>>3)] |= 1 << uint(7-(x&7))
		}
		// Row 0: all white except a black bar in [2..min(6,cols))
		for x := 0; x < cols; x++ {
			if x < 2 || x >= min(6, cols) {
				setWhite(0, x)
			}
		}
		// Row 1: shift bar right by +2 (VR2)
		for x := 0; x < cols; x++ {
			if x < 4 || x >= min(8, cols) {
				setWhite(1, x)
			}
		}
		// Row 2: shift bar left by -3 (VL3) -> starts near x=1
		for x := 0; x < cols; x++ {
			if x < 1 || x >= min(5, cols) {
				setWhite(2, x)
			}
		}
		// Row 3: starts with black at x=0 (b1/a1 at 0)
		for x := 3; x < cols; x++ {
			setWhite(3, x)
		}
		// Row 4: all white (Pass over Row 3's black run + V0)
		for x := 0; x < cols; x++ {
			setWhite(4, x)
		}
		// Row 5: far black run near right edge (Horizontal mode, >=64 make-up when cols>=64)
		for x := 0; x < cols-2; x++ {
			setWhite(5, x)
		}
		// Row 6: alternating 1-pixel checkerboard (dense Horizontal / Vertical mix)
		for x := 0; x < cols; x += 2 {
			setWhite(6, x)
		}
		// Row 7: all black (stays 0x00)

		// Verify our test 2D encoder against golang.org/x/image/ccitt Group 4 first!
		var g4Bits string
		whiteRef := bytes.Repeat([]byte{0xFF}, rowBytes)
		prev := whiteRef
		for r := 0; r < numRows; r++ {
			cur := want[r*rowBytes : (r+1)*rowBytes]
			g4Bits += encodeTestRow2D(cur, prev, cols, false)
			prev = cur
		}
		g4Bits += eofbG4
		g4Reader := ccitt.NewReader(bytes.NewReader(packBitString(g4Bits)), ccitt.MSB, ccitt.Group4, cols, numRows, nil)
		g4Got, err := io.ReadAll(g4Reader)
		if err != nil {
			t.Fatalf("cols=%d reference Group4 failed: %v", cols, err)
		}
		if !bytes.Equal(g4Got, want) {
			t.Fatalf("cols=%d reference Group4 mismatch:\ngot  %x\nwant %x", cols, g4Got, want)
		}

		// Encode as mixed Group 3 (/K = 4): rows 0 and 4 use 1D (tag=1), all other rows use 2D (tag=0).
		var g3WithEOL, g3NoEOL string
		prev = whiteRef
		for r := 0; r < numRows; r++ {
			cur := want[r*rowBytes : (r+1)*rowBytes]
			if r%4 == 0 {
				body := "1" + encodeTestRow1D(cur, cols, false)
				g3WithEOL += eol + body
				g3NoEOL += body
			} else {
				body := "0" + encodeTestRow2D(cur, prev, cols, false)
				g3WithEOL += eol + body
				g3NoEOL += body
			}
			prev = cur
		}

		// Case A: /K = 4, EndOfLine = true, Rows = 0 (auto-detect via 6x EOL+1 RTC).
		gotEOLAuto, err := DecodePipeline(ctx, packBitString(g3WithEOL+rtc2D), []Step{{
			Name:   "CCITTFaxDecode",
			Params: Params{K: 4, EndOfLine: true, Columns: cols, HasColumns: true, Rows: 0},
		}}, prof, nil)
		if err != nil || !bytes.Equal(gotEOLAuto, want) {
			t.Fatalf("cols=%d K=4 EndOfLine=true Rows=0: err=%v\ngot  %x\nwant %x", cols, err, gotEOLAuto, want)
		}

		// Case B: /K = 4, EndOfLine = false, Rows = numRows (pure EOL-less mixed 1D/2D).
		gotNoEOL, err := DecodePipeline(ctx, packBitString(g3NoEOL), []Step{{
			Name:   "CCITTFaxDecode",
			Params: Params{K: 4, EndOfLine: false, Columns: cols, HasColumns: true, Rows: numRows},
		}}, prof, nil)
		if err != nil || !bytes.Equal(gotNoEOL, want) {
			t.Fatalf("cols=%d K=4 EndOfLine=false Rows=%d: err=%v\ngot  %x\nwant %x", cols, numRows, err, gotNoEOL, want)
		}

		// Case C: /K = 2, EndOfLine = false with optional EOLs present anyway + BlackIs1 = true.
		wantInvert := make([]byte, len(want))
		for i, b := range want {
			wantInvert[i] = ^b
		}
		if rem := cols % 8; rem != 0 {
			mask := byte(0xFF << uint(8-rem))
			for r := 0; r < numRows; r++ {
				wantInvert[(r+1)*rowBytes-1] &= mask
			}
		}
		gotInvert, err := DecodePipeline(ctx, packBitString(g3WithEOL+rtc2D), []Step{{
			Name:   "CCITTFaxDecode",
			Params: Params{K: 2, EndOfLine: false, BlackIs1: true, Columns: cols, HasColumns: true, Rows: numRows},
		}}, prof, nil)
		if err != nil || !bytes.Equal(gotInvert, wantInvert) {
			t.Fatalf("cols=%d K=2 BlackIs1=true: err=%v\ngot  %x\nwant %x", cols, err, gotInvert, wantInvert)
		}
	}

	// Missing EOL when EndOfLine=true on K>0 must fail.
	if _, err := DecodePipeline(ctx, packBitString("1"+"10011"), []Step{{
		Name:   "CCITTFaxDecode",
		Params: Params{K: 2, EndOfLine: true, Columns: 8, HasColumns: true, Rows: 1},
	}}, prof, nil); err == nil {
		t.Fatal("expected missing End-of-Line error when K=2 and EndOfLine=true")
	}

	// Out-of-bounds 2D vertical offset (VR3 when b1 == cols == 8 -> a1 = 11 > 8) must fail.
	if _, err := DecodePipeline(ctx, packBitString("0"+"0000011"), []Step{{
		Name:   "CCITTFaxDecode",
		Params: Params{K: 2, EndOfLine: false, Columns: 8, HasColumns: true, Rows: 1},
	}}, prof, nil); err == nil {
		t.Fatal("expected out-of-bounds vertical offset error on VR3 at row end")
	}

	// Zero-length Horizontal mode H(0, 0) must fail instead of looping.
	if _, err := DecodePipeline(ctx, packBitString("0"+"001"+"00110101"+"0000110111"), []Step{{
		Name:   "CCITTFaxDecode",
		Params: Params{K: 2, EndOfLine: false, Columns: 8, HasColumns: true, Rows: 1},
	}}, prof, nil); err == nil {
		t.Fatal("expected error on zero-length Horizontal mode run H(0,0)")
	}
}

func TestGroup3AlignedRowsWithoutEOL(t *testing.T) {
	tests := []struct {
		name          string
		k             int
		first, second string
		want          []byte
	}{
		// Padding before a tagged VL(3) row brings the leading zero count above eleven.
		{"mixed", 2, "1" + "00010110", "0" + "0000010" + "1",
			[]byte{255, 255, 255, 255, 248, 255, 255, 255, 255, 192}},
		// White 35 / black 2, then white 29 / black 8.
		{"one-dimensional", 0, "00010100" + "11", "00000010" + "000101",
			[]byte{255, 255, 255, 255, 224, 255, 255, 255, 248, 0}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			data := append(packBitString(tc.first), packBitString(tc.second)...)
			var out bytes.Buffer
			p := Params{K: tc.k, Columns: 37, Rows: 2, EncodedByteAlign: true, HasEndOfBlock: true}
			if err := DecodeCCITTTo(context.Background(), &out, bytes.NewReader(data), p, 10, 74); err != nil || !bytes.Equal(out.Bytes(), tc.want) {
				t.Fatalf("decoded %x, %v; want %x", out.Bytes(), err, tc.want)
			}
		})
	}
}

func TestGroup3LibTIFFFilledEOL(t *testing.T) {
	// Strips produced by libtiff 4.7.2 (tiffcp -c g3:1d:fill and g3:2d:fill)
	// from the same five 19-pixel rows. Each EOL ends at a byte boundary.
	const pixels = "1e3c603e7ce03e7dc03c7fc07ce7c0"
	for _, tc := range []struct {
		k     int
		strip string
	}{
		{0, "0001870e3001737378000173731e1c000177020e00011cde731c"},
		{2, "0001c3871800012aa80001b9b98f0e00015470018e6f398e"},
	} {
		raw, err := hex.DecodeString(tc.strip)
		if err != nil {
			t.Fatal(err)
		}
		for _, required := range []bool{false, true} {
			p := Params{K: tc.k, Columns: 19, Rows: 5, BlackIs1: true, EncodedByteAlign: true, EndOfLine: required}
			var out bytes.Buffer
			err := DecodeCCITTTo(context.Background(), &out, bytes.NewReader(raw), p, 15, 95)
			if err != nil || hex.EncodeToString(out.Bytes()) != pixels {
				t.Fatalf("K=%d EndOfLine=%v: pixels=%x, err=%v", tc.k, required, out.Bytes(), err)
			}
		}
	}
}

func TestMixedGroup3RTCOverridesRows(t *testing.T) {
	// Two 8-pixel white rows, followed by the six tagged EOLs of an RTC.
	rtc := strings.Repeat("0000000000011", 6)
	data := packBitString("11001101" + rtc)
	for _, rows := range []int{0, 1, 2, 3} {
		var out bytes.Buffer
		p := Params{K: 2, Columns: 8, Rows: rows}
		err := DecodeCCITTTo(context.Background(), &out, bytes.NewReader(data), p, 2, 16)
		if err != nil || !bytes.Equal(out.Bytes(), []byte{255, 255}) {
			t.Fatalf("Rows=%d: decoded %x, %v", rows, out.Bytes(), err)
		}
	}
}

func TestGroup4EOFBOverridesUnderstatedRows(t *testing.T) {
	// Two 8-pixel white rows ("1" + "1" = V0, V0) followed by 24-bit Group 4 EOFB.
	eofb := "000000000001" + "000000000001"
	data := packBitString("11" + eofb)
	for _, rows := range []int{0, 1, 2, 3} {
		var out bytes.Buffer
		p := Params{K: -1, Columns: 8, HasColumns: true, Rows: rows, EndOfBlock: true, HasEndOfBlock: true}
		err := DecodeCCITTTo(context.Background(), &out, bytes.NewReader(data), p, 2, 16)
		if err != nil || !bytes.Equal(out.Bytes(), []byte{0xff, 0xff}) {
			t.Fatalf("Group 4 EndOfBlock=true Rows=%d: decoded %x, %v; want ffff", rows, out.Bytes(), err)
		}
	}

	// With EndOfBlock=false, Rows=1 stops after the first row.
	var oneRow bytes.Buffer
	pNoEOB := Params{K: -1, Columns: 8, HasColumns: true, Rows: 1, EndOfBlock: false, HasEndOfBlock: true}
	if err := DecodeCCITTTo(context.Background(), &oneRow, bytes.NewReader(data), pNoEOB, 2, 16); err != nil || !bytes.Equal(oneRow.Bytes(), []byte{0xff}) {
		t.Fatalf("Group 4 EndOfBlock=false Rows=1: decoded %x, %v; want ff", oneRow.Bytes(), err)
	}
}

func TestGroup3AndGroup4UnalignedEndOfBlockWithEncodedByteAlign(t *testing.T) {
	// 37x1 row ("1" + "00010110" = 37 white pixels -> 5 bytes: ff ff ff ff f8),
	// immediately followed at bit 9 (unaligned) by the six-marker RTC.
	want37 := []byte{0xff, 0xff, 0xff, 0xff, 0xf8}
	rtcTagged := strings.Repeat("0000000000011", 6)
	rtcUntagged := strings.Repeat("000000000001", 6)
	eofbG4 := "000000000001" + "000000000001"

	for _, tc := range []struct {
		name      string
		k         int
		endOfLine bool
		bits      string
	}{
		{"mixed-tagged-no-eol", 2, false, "1" + "00010110" + rtcTagged},
		{"mixed-untagged-no-eol", 2, false, "1" + "00010110" + rtcUntagged},
		{"mixed-tagged-with-eol", 2, true, "000000000001" + "1" + "00010110" + rtcTagged},
		{"1d-unaligned-rtc", 0, false, "00010110" + rtcUntagged},
		{"g4-unaligned-eofb", -1, false, "1" + eofbG4},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, rows := range []int{0, 1, 2} {
				var out bytes.Buffer
				p := Params{
					K:                tc.k,
					Columns:          37,
					HasColumns:       true,
					Rows:             rows,
					EncodedByteAlign: true,
					EndOfLine:        tc.endOfLine,
					EndOfBlock:       true,
					HasEndOfBlock:    true,
				}
				err := DecodeCCITTTo(context.Background(), &out, bytes.NewReader(packBitString(tc.bits)), p, 5, 37)
				if err != nil || !bytes.Equal(out.Bytes(), want37) {
					t.Fatalf("Rows=%d: decoded %x, %v; want %x", rows, out.Bytes(), err, want37)
				}
			}
		})
	}
}

type failOnRead struct {
	called bool
}

func (f *failOnRead) Read(_ []byte) (int, error) {
	f.called = true
	return 0, io.ErrNoProgress
}

func TestGroup3Aligned29x2PreservesFinalWhiteRow(t *testing.T) {
	// On 29x2 byte-aligned Group 3 images, zero padding at the end of row 0
	// (pad = 5, 6, or 7 bits) plus row 1's White 29 ("00000010") or mixed VR(3)
	// ("0" + "0000011") creates >= 11 leading zeros before a '1'. When followed
	// by a 6-EOL RTC, the decoder must still emit row 1 (all 8 bytes).
	rtc1D := packBitString(strings.Repeat("000000000001", 6))
	rtc2D := packBitString(strings.Repeat("0000000000011", 6))
	whiteRow29 := []byte{0xff, 0xff, 0xff, 0xf8}

	buildRow29 := func(spans ...struct {
		w bool
		n int
	}) ([]byte, string) {
		row := make([]byte, 4)
		x := 0
		var bits string
		for _, s := range spans {
			if s.w {
				setBitSpanMSB(row, x, s.n)
			}
			bits += encodeTestRun1D(s.n, s.w)
			x += s.n
		}
		return row, bits
	}
	type span = struct {
		w bool
		n int
	}
	r0Pad7, b0Pad7 := buildRow29(span{true, 2}, span{false, 8}, span{true, 19})  // 4+6+7 = 17 bits -> pad=7
	r0Pad6, b0Pad6 := buildRow29(span{true, 1}, span{false, 7}, span{true, 21})  // 6+5+7 = 18 bits -> pad=6
	r0Pad5, b0Pad5 := buildRow29(span{true, 1}, span{false, 8}, span{true, 20})  // 6+6+7 = 19 bits -> pad=5
	r0Mix6, _ := buildRow29(span{true, 26}, span{false, 3})                      // b1=26; "1"+"0010011"+"10" = 10 bits -> pad=6
	b0Mix6 := "1" + "0010011" + "10"

	for _, tc := range []struct {
		name string
		k    int
		raw  []byte
		want []byte
	}{
		{"k0-pad7", 0, slicesJoin(packBitString(b0Pad7), packBitString("00000010"), rtc1D), append(append([]byte{}, r0Pad7...), whiteRow29...)},
		{"k0-pad6", 0, slicesJoin(packBitString(b0Pad6), packBitString("00000010"), rtc1D), append(append([]byte{}, r0Pad6...), whiteRow29...)},
		{"k0-pad5", 0, slicesJoin(packBitString(b0Pad5), packBitString("00000010"), rtc1D), append(append([]byte{}, r0Pad5...), whiteRow29...)},
		{"k2-pad6-vr3", 2, slicesJoin(packBitString(b0Mix6), packBitString("0"+"0000011"), rtc2D), append(append([]byte{}, r0Mix6...), whiteRow29...)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, rows := range []int{0, 2} {
				tail := &failOnRead{}
				var out bytes.Buffer
				p := Params{
					K:                tc.k,
					Columns:          29,
					HasColumns:       true,
					Rows:             rows,
					EncodedByteAlign: true,
					EndOfBlock:       true,
					HasEndOfBlock:    true,
				}
				err := DecodeCCITTTo(context.Background(), &out, io.MultiReader(bytes.NewReader(tc.raw), tail), p, 8, 58)
				if err != nil || !bytes.Equal(out.Bytes(), tc.want) {
					t.Fatalf("Rows=%d: got %x (len=%d), err=%v; want %x", rows, out.Bytes(), out.Len(), err, tc.want)
				}
				if tail.called {
					t.Fatalf("Rows=%d: DecodeCCITTTo read past complete RTC into trailing reader", rows)
				}
			}
		})
	}
}

func TestDecodeCCITTToDoesNotReadPastEndMarker(t *testing.T) {
	rtc1D := strings.Repeat("000000000001", 6)
	rtc2D := strings.Repeat("0000000000011", 6)
	eofbG4 := "000000000001" + "000000000001"

	cases := []struct {
		name  string
		parms Params
		frame []byte
		want  []byte
	}{
		{
			name:  "group3-1d-rtc",
			parms: Params{K: 0, Columns: 8, HasColumns: true, Rows: 2, EndOfBlock: true, HasEndOfBlock: true},
			frame: packBitString("10011" + "10011" + rtc1D),
			want:  []byte{0xff, 0xff},
		},
		{
			name:  "group3-mixed-tagged-rtc",
			parms: Params{K: 2, Columns: 8, HasColumns: true, Rows: 2, EndOfBlock: true, HasEndOfBlock: true},
			frame: packBitString("1" + "10011" + "0" + "1" + rtc2D),
			want:  []byte{0xff, 0xff},
		},
		{
			name:  "group3-mixed-untagged-rtc-aligned-37x1",
			parms: Params{K: 2, Columns: 37, HasColumns: true, Rows: 1, EncodedByteAlign: true, EndOfBlock: true, HasEndOfBlock: true},
			frame: packBitString("1" + "00010110" + rtc1D),
			want:  []byte{0xff, 0xff, 0xff, 0xff, 0xf8},
		},
		{
			name:  "group3-mixed-all-black-aligned-3x1-rows1",
			parms: Params{K: 2, Columns: 3, HasColumns: true, Rows: 1, EncodedByteAlign: true, EndOfBlock: true, HasEndOfBlock: true},
			frame: packBitString("1" + "00110101" + "10" + rtc2D),
			want:  []byte{0x00},
		},
		{
			name:  "group3-mixed-all-black-aligned-3x1-rows0",
			parms: Params{K: 2, Columns: 3, HasColumns: true, Rows: 0, EncodedByteAlign: true, EndOfBlock: true, HasEndOfBlock: true},
			frame: packBitString("1" + "00110101" + "10" + rtc2D),
			want:  []byte{0x00},
		},
		{
			name:  "group3-mixed-all-black-aligned-3x1-rows2",
			parms: Params{K: 2, Columns: 3, HasColumns: true, Rows: 2, EncodedByteAlign: true, EndOfBlock: true, HasEndOfBlock: true},
			frame: packBitString("1" + "00110101" + "10" + rtc2D),
			want:  []byte{0x00},
		},
		{
			name:  "group3-mixed-all-black-byte-padded-rtc-3x1",
			parms: Params{K: 2, Columns: 3, HasColumns: true, Rows: 1, EncodedByteAlign: true, EndOfBlock: true, HasEndOfBlock: true},
			frame: slicesJoin(packBitString("1"+"00110101"+"10"), packBitString(rtc2D)),
			want:  []byte{0x00},
		},
		{
			name:  "group4-eofb",
			parms: Params{K: -1, Columns: 8, HasColumns: true, Rows: 2, EndOfBlock: true, HasEndOfBlock: true},
			frame: packBitString("1" + "1" + eofbG4),
			want:  []byte{0xff, 0xff},
		},
		{
			name:  "group3-no-eob-1byte",
			parms: Params{K: 0, Columns: 8, HasColumns: true, Rows: 1, EndOfBlock: false, HasEndOfBlock: true},
			frame: []byte{0x98},
			want:  []byte{0xff},
		},
		{
			name:  "group4-no-eob-1byte",
			parms: Params{K: -1, Columns: 8, HasColumns: true, Rows: 1, EndOfBlock: false, HasEndOfBlock: true},
			frame: []byte{0x80},
			want:  []byte{0xff},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tail := &failOnRead{}
			var out bytes.Buffer
			err := DecodeCCITTTo(context.Background(), &out, io.MultiReader(bytes.NewReader(tc.frame), tail), tc.parms, 16, 128)
			if err != nil {
				t.Fatalf("DecodeCCITTTo failed: %v", err)
			}
			if !bytes.Equal(out.Bytes(), tc.want) {
				t.Fatalf("got %x, want %x", out.Bytes(), tc.want)
			}
			if tail.called {
				t.Fatal("DecodeCCITTTo read past complete frame into following reader")
			}
		})
	}
}

func slicesJoin(parts ...[]byte) []byte {
	var out []byte
	for _, p := range parts {
		out = append(out, p...)
	}
	return out
}

func TestCCITTStriped16000x1ExceedsSpeculativeLookahead(t *testing.T) {
	ctx := context.Background()
	const cols = 16000
	wantRow := bytes.Repeat([]byte{0xAA}, cols/8) // 2,000 bytes of alternating W/B pixels

	// 8,000 pairs of White 1 ("000111", 6 bits) + Black 1 ("010", 3 bits) = 72,000 bits = 9,000 bytes.
	striped1DBits := strings.Repeat("000111"+"010", cols/2)
	// 8,000 pairs in 2D Horizontal mode ("001" + "000111" + "010" = 12 bits) = 96,000 bits = 12,000 bytes.
	striped2DBits := strings.Repeat("001"+"000111"+"010", cols/2)
	rtc1D := strings.Repeat("000000000001", 6)
	rtc2D := strings.Repeat("0000000000011", 6)
	eofbG4 := "000000000001" + "000000000001"

	prof := native.DefaultProfile()
	for _, tc := range []struct {
		name  string
		parms Params
		frame []byte
		want  []byte
	}{
		{
			name:  "group3-1d-rtc",
			parms: Params{K: 0, Columns: cols, HasColumns: true, Rows: 1, EndOfBlock: true, HasEndOfBlock: true},
			frame: packBitString(striped1DBits + rtc1D),
			want:  wantRow,
		},
		{
			name:  "group3-mixed-1d-and-2d-horiz",
			parms: Params{K: 2, Columns: cols, HasColumns: true, Rows: 2, EndOfBlock: true, HasEndOfBlock: true},
			frame: packBitString("1" + striped1DBits + "0" + striped2DBits + rtc2D),
			want:  append(append([]byte{}, wantRow...), wantRow...),
		},
		{
			name:  "group4-horiz-eofb",
			parms: Params{K: -1, Columns: cols, HasColumns: true, Rows: 1, EndOfBlock: true, HasEndOfBlock: true},
			frame: packBitString(striped2DBits + eofbG4),
			want:  wantRow,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if len(tc.frame) <= 8200 {
				t.Fatalf("encoded frame %d bytes must exceed old 8200-byte cap", len(tc.frame))
			}
			tail := &failOnRead{}
			var out bytes.Buffer
			if err := DecodeCCITTTo(ctx, &out, io.MultiReader(bytes.NewReader(tc.frame), tail), tc.parms, 8192, 64000); err != nil {
				t.Fatalf("DecodeCCITTTo failed: %v", err)
			}
			if !bytes.Equal(out.Bytes(), tc.want) {
				t.Fatalf("decoded length=%d mismatch", out.Len())
			}
			if tail.called {
				t.Fatal("DecodeCCITTTo read past end marker into following reader")
			}

			gotPipe, err := DecodePipeline(ctx, tc.frame, []Step{{Name: "CCITTFaxDecode", Params: tc.parms}}, prof, nil)
			if err != nil || !bytes.Equal(gotPipe, tc.want) {
				t.Fatalf("DecodePipeline err=%v, len=%d (want %d)", err, len(gotPipe), len(tc.want))
			}
		})
	}
}

func TestGroup3Aligned29x2OptionalEOLFirstRowPreservesUnmarkedSecondRow(t *testing.T) {
	rtc1D := packBitString(strings.Repeat("000000000001", 6))
	rtc2D := packBitString(strings.Repeat("0000000000011", 6))
	whiteRow29 := []byte{0xff, 0xff, 0xff, 0xf8}
	whiteRow32 := []byte{0xff, 0xff, 0xff, 0xff}

	type span struct {
		w bool
		n int
	}
	buildRow := func(cols int, spans ...span) ([]byte, string) {
		row := make([]byte, (cols+7)/8)
		x := 0
		var bits string
		for _, s := range spans {
			if s.w {
				setBitSpanMSB(row, x, s.n)
			}
			bits += encodeTestRun1D(s.n, s.w)
			x += s.n
		}
		return row, bits
	}

	// Prepending a 12-bit optional EOL ("000000000001") leaves pad in {7, 6, 5}:
	// 12 + (4+2+7=13) = 25 bits -> pad=7
	r0Pad7, b0Pad7 := buildRow(29, span{true, 4}, span{false, 3}, span{true, 22})
	// 12 + (4+3+7=14) = 26 bits -> pad=6
	r0Pad6, b0Pad6 := buildRow(29, span{true, 4}, span{false, 4}, span{true, 21})
	// 12 + (4+4+7=15) = 27 bits -> pad=5
	r0Pad5, b0Pad5 := buildRow(29, span{true, 3}, span{false, 5}, span{true, 21})
	// Mixed K=2 with optional filled EOL on row 0 ("0000000000000001" + "1" = 17 bits) + 9 bits = 26 bits -> pad=6, b1=26 -> VR(3).
	r0Mix29, b0Mix29 := buildRow(29, span{true, 26}, span{false, 3})
	// Mixed K=2 32x2 with pad=5 ("1" + White 29 "00000010" + Black 3 "10" = 11 bits -> pad=5, b1=29 -> VR(3)).
	r0Mix32Pad5, b0Mix32Pad5 := buildRow(32, span{true, 29}, span{false, 3})
	// Mixed K=2 32x2 with pad=7 ("1" + White 29 "00000010" + Black 2 "11" + White 1 "000111" = 17 bits -> pad=7, b1=29 -> VR(3)).
	r0Mix32Pad7, b0Mix32Pad7 := buildRow(32, span{true, 29}, span{false, 2}, span{true, 1})

	for _, tc := range []struct {
		name      string
		k         int
		cols      int
		rowsModes []int
		bounded   bool
		raw       []byte
		want      []byte
	}{
		{
			name:      "k0-opt-eol-pad7",
			k:         0,
			cols:      29,
			rowsModes: []int{0, 2},
			raw:       slicesJoin(packBitString("000000000001"+b0Pad7), packBitString("00000010"), rtc1D),
			want:      append(append([]byte{}, r0Pad7...), whiteRow29...),
		},
		{
			name:      "k0-opt-eol-pad6",
			k:         0,
			cols:      29,
			rowsModes: []int{0, 2},
			raw:       slicesJoin(packBitString("000000000001"+b0Pad6), packBitString("00000010"), rtc1D),
			want:      append(append([]byte{}, r0Pad6...), whiteRow29...),
		},
		{
			name:      "k0-opt-eol-pad5",
			k:         0,
			cols:      29,
			rowsModes: []int{0, 2},
			raw:       slicesJoin(packBitString("000000000001"+b0Pad5), packBitString("00000010"), rtc1D),
			want:      append(append([]byte{}, r0Pad5...), whiteRow29...),
		},
		{
			name:      "k2-opt-eol-pad6-vr3",
			k:         2,
			cols:      29,
			rowsModes: []int{0, 2},
			raw:       slicesJoin(packBitString("0000000000000001"+"1"+b0Mix29), packBitString("0"+"0000011"), rtc2D),
			want:      append(append([]byte{}, r0Mix29...), whiteRow29...),
		},
		{
			name:      "k2-pad5-vr3-32x2",
			k:         2,
			cols:      32,
			rowsModes: []int{0, 1, 2, 5},
			bounded:   true,
			raw:       slicesJoin(packBitString("1"+b0Mix32Pad5), packBitString("0"+"0000011"), rtc2D),
			want:      append(append([]byte{}, r0Mix32Pad5...), whiteRow32...),
		},
		{
			name:      "k2-pad7-vr3-32x2",
			k:         2,
			cols:      32,
			rowsModes: []int{0, 1, 2, 5},
			raw:       slicesJoin(packBitString("1"+b0Mix32Pad7), packBitString("0"+"0000011"), rtc2D),
			want:      append(append([]byte{}, r0Mix32Pad7...), whiteRow32...),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, rows := range tc.rowsModes {
				p := Params{
					K:                tc.k,
					Columns:          tc.cols,
					HasColumns:       true,
					Rows:             rows,
					EncodedByteAlign: true,
					EndOfBlock:       true,
					HasEndOfBlock:    true,
				}
				// Standalone reader with explicit BoundedStream matching tc.bounded.
				standalone := bytes.NewReader(tc.raw)
				var standaloneOut bytes.Buffer
				pStandalone := p
				pStandalone.BoundedStream = tc.bounded
				if err := DecodeCCITTTo(context.Background(), &standaloneOut, standalone, pStandalone, 16, 128); err != nil || !bytes.Equal(standaloneOut.Bytes(), tc.want) {
					t.Fatalf("standalone Rows=%d: got %x (len=%d), err=%v; want %x", rows, standaloneOut.Bytes(), standaloneOut.Len(), err, tc.want)
				}
				if standalone.Len() != 0 {
					t.Fatalf("standalone Rows=%d: left %d encoded byte(s) unread", rows, standalone.Len())
				}

				gotPipe, err := DecodePipeline(context.Background(), tc.raw, []Step{{Name: "CCITTFaxDecode", Params: p}}, native.DefaultProfile(), nil)
				if err != nil || !bytes.Equal(gotPipe, tc.want) {
					t.Fatalf("DecodePipeline Rows=%d: got %x, err=%v; want %x", rows, gotPipe, err, tc.want)
				}

				tail := &failOnRead{}
				var out bytes.Buffer
				pMulti := p
				pMulti.BoundedStream = tc.bounded
				err = DecodeCCITTTo(context.Background(), &out, io.MultiReader(bytes.NewReader(tc.raw), tail), pMulti, 16, 128)
				if err != nil || !bytes.Equal(out.Bytes(), tc.want) {
					t.Fatalf("Rows=%d: got %x (len=%d), err=%v; want %x", rows, out.Bytes(), out.Len(), err, tc.want)
				}
				if tail.called {
					t.Fatalf("Rows=%d: DecodeCCITTTo read past complete RTC into trailing reader", rows)
				}
			}
		})
	}
}

type finalByteErrReader struct {
	data []byte
	pos  int
	err  error
}

func (r *finalByteErrReader) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if r.pos >= len(r.data) {
		return 0, io.EOF
	}
	p[0] = r.data[r.pos]
	r.pos++
	if r.pos == len(r.data) {
		return 1, r.err
	}
	return 1, nil
}

func TestDecodeCCITTToPreservesFinalByteSourceError(t *testing.T) {
	errBoom := errors.New("accompanying final-byte source error")
	rtc1D := strings.Repeat("000000000001", 6)
	rtc2D := strings.Repeat("0000000000011", 6)
	eofbG4 := "000000000001" + "000000000001"

	for _, tc := range []struct {
		name  string
		parms Params
		frame []byte
		want  []byte
	}{
		{
			name:  "group3-fixed-1byte",
			parms: Params{K: 0, Columns: 8, HasColumns: true, Rows: 1, EndOfBlock: false, HasEndOfBlock: true},
			frame: []byte{0x98},
			want:  []byte{0xff},
		},
		{
			name:  "group4-two-rows-in-1byte",
			parms: Params{K: -1, Columns: 8, HasColumns: true, Rows: 2, EndOfBlock: false, HasEndOfBlock: true},
			frame: []byte{0xC0},
			want:  []byte{0xff, 0xff},
		},
		{
			name:  "group3-1d-rtc",
			parms: Params{K: 0, Columns: 8, HasColumns: true, Rows: 1, EndOfBlock: true, HasEndOfBlock: true},
			frame: packBitString("10011" + rtc1D),
			want:  []byte{0xff},
		},
		{
			name:  "group3-mixed-3x1-rtc",
			parms: Params{K: 2, Columns: 3, HasColumns: true, Rows: 1, EncodedByteAlign: true, EndOfBlock: true, HasEndOfBlock: true},
			frame: packBitString("1" + "00110101" + "10" + rtc2D),
			want:  []byte{0x00},
		},
		{
			name:  "group4-eofb",
			parms: Params{K: -1, Columns: 8, HasColumns: true, Rows: 2, EndOfBlock: true, HasEndOfBlock: true},
			frame: packBitString("1" + "1" + eofbG4),
			want:  []byte{0xff, 0xff},
		},
		{
			name:  "group3-zero-padded-eof",
			parms: Params{K: 0, Columns: 8, HasColumns: true, Rows: 0, EndOfBlock: false, HasEndOfBlock: true},
			frame: []byte{0x98, 0x00},
			want:  []byte{0xff},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			src := &finalByteErrReader{data: tc.frame, err: errBoom}
			err := DecodeCCITTTo(context.Background(), &out, src, tc.parms, 16, 128)
			if !errors.Is(err, errBoom) {
				t.Fatalf("got err=%v, want %v", err, errBoom)
			}
			if !bytes.Equal(out.Bytes(), tc.want) {
				t.Fatalf("decoded pixels before surfacing final-byte error: got %x, want %x", out.Bytes(), tc.want)
			}
		})
	}

	// A source error attached to a byte strictly after a complete frame must not be read.
	t.Run("error-on-following-frame-untouched", func(t *testing.T) {
		frame := packBitString("10011" + rtc1D)
		next := &finalByteErrReader{data: []byte{0x98}, err: errBoom}
		var out bytes.Buffer
		p := Params{K: 0, Columns: 8, HasColumns: true, Rows: 1, EndOfBlock: true, HasEndOfBlock: true}
		if err := DecodeCCITTTo(context.Background(), &out, io.MultiReader(bytes.NewReader(frame), next), p, 16, 128); err != nil {
			t.Fatalf("unexpected error from following frame: %v", err)
		}
		if !bytes.Equal(out.Bytes(), []byte{0xff}) || next.pos != 0 {
			t.Fatalf("got out=%x, next.pos=%d", out.Bytes(), next.pos)
		}
	})
}

func TestGroup3MixedPad5PreservesFollowingFrameBytes(t *testing.T) {
	rtc2DStr := strings.Repeat("0000000000011", 6)

	// After a 3x1 all-black (or 32x1) mixed-mode frame and its 6-marker RTC,
	// trailing bytes in the underlying reader (including 0x98, which begins a
	// valid 8x1 frame, and 0x0c, which completes a 7th "0000000000011" marker)
	// must remain untouched and must never invent a second scanline.
	for _, tc := range []struct {
		name  string
		cols  int
		frame []byte
		want  []byte
	}{
		{
			name:  "3x1-all-black",
			cols:  3,
			frame: packBitString("1" + "00110101" + "10" + rtc2DStr),
			want:  []byte{0x00},
		},
		{
			name:  "32x1-29w-3b",
			cols:  32,
			frame: packBitString("1" + "00000010" + "10" + rtc2DStr),
			want:  []byte{0xff, 0xff, 0xff, 0xf8},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, rows := range []int{0, 1, 2, 5} {
				p := Params{
					K:                2,
					Columns:          tc.cols,
					HasColumns:       true,
					Rows:             rows,
					EncodedByteAlign: true,
					EndOfBlock:       true,
					HasEndOfBlock:    true,
				}

				// Following 0x98 must remain unread so the second frame decodes cleanly.
				next98 := bytes.NewReader([]byte{0x98})
				multi98 := io.MultiReader(bytes.NewReader(tc.frame), next98)
				var out bytes.Buffer
				if err := DecodeCCITTTo(context.Background(), &out, multi98, p, 16, 128); err != nil || !bytes.Equal(out.Bytes(), tc.want) {
					t.Fatalf("Rows=%d before 0x98: got %x, err=%v; want %x", rows, out.Bytes(), err, tc.want)
				}
				if next98.Len() != 1 {
					t.Fatalf("Rows=%d: trailing 0x98 was consumed (remaining=%d)", rows, next98.Len())
				}
				var out2 bytes.Buffer
				pNext := Params{K: 0, Columns: 8, HasColumns: true, Rows: 1, EndOfBlock: false, HasEndOfBlock: true}
				if err := DecodeCCITTTo(context.Background(), &out2, multi98, pNext, 16, 128); err != nil || !bytes.Equal(out2.Bytes(), []byte{0xff}) {
					t.Fatalf("Rows=%d second frame 0x98: got %x, err=%v; want ff", rows, out2.Bytes(), err)
				}

				// Following 0x0c must remain unread and must not emit a spurious second row.
				next0C := bytes.NewReader([]byte{0x0c})
				out.Reset()
				if err := DecodeCCITTTo(context.Background(), &out, io.MultiReader(bytes.NewReader(tc.frame), next0C), p, 16, 128); err != nil || !bytes.Equal(out.Bytes(), tc.want) {
					t.Fatalf("Rows=%d before 0x0c: got %x (len=%d), err=%v; want %x", rows, out.Bytes(), out.Len(), err, tc.want)
				}
				if next0C.Len() != 1 {
					t.Fatalf("Rows=%d: trailing 0x0c was consumed (remaining=%d)", rows, next0C.Len())
				}

				// Consecutive frames inside a single *bytes.Reader (BoundedStream=false)
				// must also leave trailing 0x98 and 0x0c unread without inventing rows.
				singleReader98 := bytes.NewReader(slicesJoin(tc.frame, []byte{0x98}))
				out.Reset()
				if err := DecodeCCITTTo(context.Background(), &out, singleReader98, p, 16, 128); err != nil || !bytes.Equal(out.Bytes(), tc.want) {
					t.Fatalf("bytes.Reader Rows=%d before 0x98: got %x, err=%v; want %x", rows, out.Bytes(), err, tc.want)
				}
				if singleReader98.Len() != 1 {
					t.Fatalf("bytes.Reader Rows=%d: trailing 0x98 was consumed (remaining=%d)", rows, singleReader98.Len())
				}
				out2.Reset()
				if err := DecodeCCITTTo(context.Background(), &out2, singleReader98, pNext, 16, 128); err != nil || !bytes.Equal(out2.Bytes(), []byte{0xff}) {
					t.Fatalf("bytes.Reader Rows=%d second frame 0x98: got %x, err=%v; want ff", rows, out2.Bytes(), err)
				}

				singleReader0C := bytes.NewReader(slicesJoin(tc.frame, []byte{0x0c}))
				out.Reset()
				if err := DecodeCCITTTo(context.Background(), &out, singleReader0C, p, 16, 128); err != nil || !bytes.Equal(out.Bytes(), tc.want) {
					t.Fatalf("bytes.Reader Rows=%d before 0x0c: got %x (len=%d), err=%v; want %x", rows, out.Bytes(), out.Len(), err, tc.want)
				}
				if singleReader0C.Len() != 1 {
					t.Fatalf("bytes.Reader Rows=%d: trailing 0x0c was consumed (remaining=%d)", rows, singleReader0C.Len())
				}
			}
		})
	}
}

func TestGroup3FilledEOL0x01PreservesPixelsAndFixedRowBounds(t *testing.T) {
	const cols = 1856
	const rowBytes = cols / 8 // 232 bytes
	whiteRow := bytes.Repeat([]byte{0xff}, rowBytes)
	rtc1D := packBitString(strings.Repeat("000000000001", 6))

	// Row 0: 16-bit filled EOL + White 1856 ("00000001100") + White 0 ("00110101") = 35 bits -> pad=5.
	encRow0 := packBitString("0000000000000001" + "00000001100" + "00110101")

	// Finding 1: Row 1 has a genuine fill-aligned EOL ending in 0x01, followed
	// by 22 white pixels + 1,834 black pixels (White 22 "0000011" + Black 1792
	// "00000001000" + Black 42 "000011011010"). Treating 0x01 as pixel data
	// would falsely produce a 1,856-pixel row with 1,842 white pixels.
	wantRow1_22W := make([]byte, rowBytes)
	setBitSpanMSB(wantRow1_22W, 0, 22)
	rawFinding1 := packBitString(
		"0000000000000001" + "00000001100" + "00110101" + // Row 0 (35 bits)
			"00000" + "00000001" + // Row 1 fill-aligned EOL ending in 0x01 at byte boundary
			"0000011" + "00000001000" + "000011011010", // Row 1: 22W + 1834B
	)
	wantFinding1 := append(append([]byte{}, whiteRow...), wantRow1_22W...)

	t.Run("genuine-eol-22-white-pixels-with-rtc", func(t *testing.T) {
		tail := &failOnRead{}
		var out bytes.Buffer
		p := Params{K: 0, Columns: cols, HasColumns: true, Rows: 2, EncodedByteAlign: true, EndOfBlock: true, HasEndOfBlock: true}
		err := DecodeCCITTTo(context.Background(), &out, io.MultiReader(bytes.NewReader(slicesJoin(rawFinding1, rtc1D)), tail), p, 1024, 8192)
		if err != nil || !bytes.Equal(out.Bytes(), wantFinding1) {
			t.Fatalf("got len=%d, err=%v; row1 prefix=%x (want %x)", out.Len(), err, out.Bytes()[rowBytes:min(out.Len(), rowBytes+4)], wantRow1_22W[:4])
		}
		if tail.called {
			t.Fatal("read past complete RTC")
		}
	})

	// Finding 3: 1856x2 fixed-row images (/Rows 2, /EndOfBlock false) with a
	// genuine 0x01-ending EOL on row 1 must decode all 464 bytes without
	// touching a following error reader.
	rawAllWhiteFixed := packBitString(
		"0000000000000001" + "00000001100" + "00110101" + // Row 0 (35 bits)
			"00000" + "00000001" + // Row 1 fill-aligned EOL ending in 0x01
			"00000001100" + "00110101", // Row 1: 1856W
	)
	_ = encRow0
	for _, tc := range []struct {
		name string
		raw  []byte
		want []byte
	}{
		{"fixed-22w-row1", rawFinding1, wantFinding1},
		{"fixed-all-white-row1", rawAllWhiteFixed, bytes.Repeat([]byte{0xff}, 2*rowBytes)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			errTrailing := errors.New("trailing reader error after fixed-row image")
			p := Params{K: 0, Columns: cols, HasColumns: true, Rows: 2, EncodedByteAlign: true, EndOfBlock: false, HasEndOfBlock: true}

			var out bytes.Buffer
			if err := DecodeCCITTTo(context.Background(), &out, io.MultiReader(bytes.NewReader(tc.raw), iotest.ErrReader(errTrailing)), p, 1024, 8192); err != nil || !bytes.Equal(out.Bytes(), tc.want) {
				t.Fatalf("ErrReader: got len=%d, err=%v; want len=%d", out.Len(), err, len(tc.want))
			}

			tail := &failOnRead{}
			out.Reset()
			if err := DecodeCCITTTo(context.Background(), &out, io.MultiReader(bytes.NewReader(tc.raw), tail), p, 1024, 8192); err != nil || !bytes.Equal(out.Bytes(), tc.want) {
				t.Fatalf("failOnRead: got len=%d, err=%v; want len=%d", out.Len(), err, len(tc.want))
			}
			if tail.called {
				t.Fatal("DecodeCCITTTo touched trailing reader after fixed-row 1856x2 frame")
			}
		})
	}
}

func TestGroup3Aligned1792x2OptionalEOLPreserves0x01SecondRow(t *testing.T) {
	const cols = 1792
	const rowBytes = cols / 8 // 224 bytes
	whiteRow := bytes.Repeat([]byte{0xff}, rowBytes)
	blackRow := make([]byte, rowBytes)
	// Unmarked all-white 1792-pixel row: White 1792 ("00000001000") + White 0 ("00110101") = 0x01, 0x06, 0xa0.
	unmarkedWhite1792 := packBitString("00000001000" + "00110101")
	if unmarkedWhite1792[0] != 0x01 {
		t.Fatalf("expected 0x01 leading byte, got %02x", unmarkedWhite1792[0])
	}
	rtc1D := packBitString(strings.Repeat("000000000001", 6))

	makeMixedRow0 := func(whitePrefix, blackTail int, eolBits string) ([]byte, []byte) {
		row := make([]byte, rowBytes)
		setBitSpanMSB(row, 0, whitePrefix)
		bits := eolBits + encodeTestRun1D(whitePrefix, true) + encodeTestRun1D(blackTail, false)
		return row, packBitString(bits)
	}
	// Cover pad = 4, 5, 6, 7 after an optional EOL on row 0:
	// 12 + (9+8+7=24) = 36 bits -> pad=4
	r0Pad4, b0Pad4 := makeMixedRow0(1782, 10, "000000000001")
	// 16 + (11+8=19) = 35 bits -> pad=5 (all-white row 0 with 16-bit filled EOL)
	b0Pad5AllWhite := packBitString("0000000000000001" + "00000001000" + "00110101")
	// 12 + (9+8+5=22) = 34 bits -> pad=6
	r0Pad6, b0Pad6 := makeMixedRow0(1785, 7, "000000000001")
	// 12 + (8+11+10=29) = 41 bits -> pad=7 (all-black row 0 with 12-bit EOL)
	b0Pad7AllBlack := packBitString("000000000001" + "00110101" + "00000001000" + "0000110111")

	for _, tc := range []struct {
		name string
		row0 []byte
		enc0 []byte
	}{
		{"pad4-12bit-eol", r0Pad4, b0Pad4},
		{"pad5-16bit-eol-all-white", whiteRow, b0Pad5AllWhite},
		{"pad6-12bit-eol", r0Pad6, b0Pad6},
		{"pad7-12bit-eol-all-black", blackRow, b0Pad7AllBlack},
	} {
		t.Run(tc.name, func(t *testing.T) {
			want := append(append([]byte{}, tc.row0...), whiteRow...)

			// With RTC (EndOfBlock=true, Rows=0 and Rows=2)
			rawRTC := slicesJoin(tc.enc0, unmarkedWhite1792, rtc1D)
			for _, rows := range []int{0, 2} {
				tail := &failOnRead{}
				var out bytes.Buffer
				p := Params{K: 0, Columns: cols, HasColumns: true, Rows: rows, EncodedByteAlign: true, EndOfBlock: true, HasEndOfBlock: true}
				if err := DecodeCCITTTo(context.Background(), &out, io.MultiReader(bytes.NewReader(rawRTC), tail), p, 1024, 8192); err != nil || !bytes.Equal(out.Bytes(), want) {
					t.Fatalf("RTC Rows=%d: got len=%d, err=%v; want len=%d", rows, out.Len(), err, len(want))
				}
				if tail.called {
					t.Fatalf("RTC Rows=%d: read past complete RTC", rows)
				}
			}

			// Without RTC (EndOfBlock=false, Rows=2)
			rawNoRTC := slicesJoin(tc.enc0, unmarkedWhite1792)
			tail := &failOnRead{}
			var out bytes.Buffer
			pNoRTC := Params{K: 0, Columns: cols, HasColumns: true, Rows: 2, EncodedByteAlign: true, EndOfBlock: false, HasEndOfBlock: true}
			if err := DecodeCCITTTo(context.Background(), &out, io.MultiReader(bytes.NewReader(rawNoRTC), tail), pNoRTC, 1024, 8192); err != nil || !bytes.Equal(out.Bytes(), want) {
				t.Fatalf("no-RTC: got len=%d, err=%v; want len=%d", out.Len(), err, len(want))
			}
			if tail.called {
				t.Fatal("no-RTC: read past second row")
			}
		})
	}

	// Verify a 1792x2 image where row 1 genuinely has a byte-end-aligned filled EOL
	// (...00000001) before an all-white 1792-pixel row still decodes all 448 bytes.
	t.Run("genuine-filled-eol-on-second-row", func(t *testing.T) {
		filledRow1 := packBitString("0000000000000001" + "00000001000" + "00110101")
		raw := slicesJoin(b0Pad5AllWhite[:len(b0Pad5AllWhite)-1], packBitString("101"+"00000"+"00000001"+"00000001000"+"00110101"), rtc1D)
		_ = filledRow1
		var out bytes.Buffer
		p := Params{K: 0, Columns: cols, HasColumns: true, Rows: 2, EncodedByteAlign: true, EndOfBlock: true, HasEndOfBlock: true}
		want := bytes.Repeat([]byte{0xff}, 2*rowBytes)
		if err := DecodeCCITTTo(context.Background(), &out, bytes.NewReader(raw), p, 1024, 8192); err != nil || !bytes.Equal(out.Bytes(), want) {
			t.Fatalf("filled-EOL 1792x2: got len=%d, err=%v; want %d", out.Len(), err, len(want))
		}
	})
}

func TestCCITTLongFillLookaheadLinearTime(t *testing.T) {
	// Six EOLs each preceded by 64,000 fill zero bits (48,006 bytes in br.pending).
	// Quadratic pending-error scanning would take ~1.15B iterations; O(1) index
	// tracking completes in milliseconds while still surfacing a final-byte error.
	oneFilledEOL := append(make([]byte, 8000), 0x01)
	var stream bytes.Buffer
	stream.WriteByte(0x98) // Row 0: 8 white pixels ("10011" + 3 zero bits)
	for i := 0; i < 6; i++ {
		stream.Write(oneFilledEOL)
	}
	raw := stream.Bytes()

	start := time.Now()
	var out bytes.Buffer
	p := Params{K: 0, Columns: 8, HasColumns: true, Rows: 1, EndOfBlock: true, HasEndOfBlock: true}
	if err := DecodeCCITTTo(context.Background(), &out, bytes.NewReader(raw), p, 16, 128); err != nil || !bytes.Equal(out.Bytes(), []byte{0xff}) {
		t.Fatalf("got %x, err=%v", out.Bytes(), err)
	}
	if elapsed := time.Since(start); elapsed > 500*time.Millisecond {
		t.Fatalf("long fill lookahead took %v (expected O(n) millisecond completion)", elapsed)
	}

	errBoom := errors.New("final byte error after long fill")
	out.Reset()
	err := DecodeCCITTTo(context.Background(), &out, &finalByteErrReader{data: raw, err: errBoom}, p, 16, 128)
	if !errors.Is(err, errBoom) || !bytes.Equal(out.Bytes(), []byte{0xff}) {
		t.Fatalf("got out=%x, err=%v; want ff and %v", out.Bytes(), err, errBoom)
	}
}

func TestGroup3OptionalEOLPreservesBlackPixelsInUnmarked0x01Row(t *testing.T) {
	const cols = 1856
	const rowBytes = cols / 8 // 232 bytes
	whiteRow := bytes.Repeat([]byte{0xff}, rowBytes)
	rtc1D := packBitString(strings.Repeat("000000000001", 6))

	// Row 1 (unmarked, starting with 0x01): 1,805 white + 39 black + 12 white = 1,856 pixels.
	// White 1792 ("00000001000") + White 13 ("000011") + Black 39 ("000011010111") + White 12 ("001000") = 35 bits.
	// Skipping 0x01 would falsely match White 1856 ("00000001100") + White 0 ("00110101")
	// at bit 27 while leaving nonzero row data ("11001000") behind.
	wantRow1 := make([]byte, rowBytes)
	setBitSpanMSB(wantRow1, 0, 1805)
	setBitSpanMSB(wantRow1, 1805+39, 12)
	encRow1 := packBitString("00000001000" + "000011" + "000011010111" + "001000")
	if encRow1[0] != 0x01 {
		t.Fatalf("expected 0x01 leading byte, got %02x", encRow1[0])
	}

	// Row 0 with optional 16-bit EOL ("0000000000000001") + 1,856 white = 35 bits -> pad=5.
	encRow0WithEOL := packBitString("0000000000000001" + "00000001100" + "00110101")
	encRow0NoEOL := packBitString("00000001100" + "00110101")
	want := append(append([]byte{}, whiteRow...), wantRow1...)

	for _, tc := range []struct {
		name string
		row0 []byte
		eob  bool
		tail []byte
	}{
		{"with-opt-eol-rtc", encRow0WithEOL, true, rtc1D},
		{"no-opt-eol-rtc", encRow0NoEOL, true, rtc1D},
		{"with-opt-eol-fixed", encRow0WithEOL, false, nil},
		{"no-opt-eol-fixed", encRow0NoEOL, false, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := slicesJoin(tc.row0, encRow1, tc.tail)
			tail := &failOnRead{}
			var out bytes.Buffer
			p := Params{K: 0, Columns: cols, HasColumns: true, Rows: 2, EncodedByteAlign: true, EndOfBlock: tc.eob, HasEndOfBlock: true}
			if err := DecodeCCITTTo(context.Background(), &out, io.MultiReader(bytes.NewReader(raw), tail), p, 1024, 8192); err != nil || !bytes.Equal(out.Bytes(), want) {
				t.Fatalf("got len=%d, err=%v; equal=%v", out.Len(), err, bytes.Equal(out.Bytes(), want))
			}
			if tail.called {
				t.Fatal("read past complete frame")
			}
		})
	}
}

func TestGroup3Fixed1792x2FinalByteErrorFlushesBothRows(t *testing.T) {
	const cols = 1792
	const rowBytes = cols / 8 // 224 bytes
	want := bytes.Repeat([]byte{0xff}, 2*rowBytes)
	errBoom := errors.New("final byte accompanying error")

	// Row 0: 16-bit optional EOL + 1,792 white (35 bits -> pad=5).
	// Row 1: unmarked 1,792 white starting with 0x01 ("00000001000" + "00110101").
	enc0 := packBitString("0000000000000001" + "00000001000" + "00110101")
	enc1 := packBitString("00000001000" + "00110101")
	raw := slicesJoin(enc0, enc1)

	var out bytes.Buffer
	p := Params{K: 0, Columns: cols, HasColumns: true, Rows: 2, EncodedByteAlign: true, EndOfBlock: false, HasEndOfBlock: true}
	err := DecodeCCITTTo(context.Background(), &out, &finalByteErrReader{data: raw, err: errBoom}, p, 1024, 8192)
	if !errors.Is(err, errBoom) {
		t.Fatalf("got err=%v, want %v", err, errBoom)
	}
	if !bytes.Equal(out.Bytes(), want) {
		t.Fatalf("wrote %d bytes (equal=%v) before surfacing final-byte error; want all %d bytes", out.Len(), bytes.Equal(out.Bytes(), want), len(want))
	}
}

func TestGroup3EndMarkerFillPreserves2304x2Pixels(t *testing.T) {
	const cols = 2304
	const rowBytes = cols / 8 // 288 bytes
	whiteRow := bytes.Repeat([]byte{0xff}, rowBytes)
	rtc1D := packBitString(strings.Repeat("000000000001", 6))

	// Row 0: 16-bit optional EOL + White 2304 ("000000010111") + White 0 ("00110101") = 36 bits (pad=4).
	// Row 1: fill-aligned EOL ("0000" + "00000001" = 0x01) + 485W ("01100100" + "00010110") +
	//        1819B ("00000001000" + "000011001011") = 39 bits (+ 1 zero pad bit).
	// If the decoder consumes 1 zero bit from a following 0x00 fill byte to test an
	// unmarked-0x01 interpretation, Row 1 silently changes from 485 white pixels to 2,274.
	wantRow1 := make([]byte, rowBytes)
	setBitSpanMSB(wantRow1, 0, 485)
	want2Rows := append(append([]byte{}, whiteRow...), wantRow1...)

	encRows0And1 := packBitString(
		"0000000000000001" + "000000010111" + "00110101" +
			"0000" + "00000001" +
			"01100100" + "00010110" + "00000001000" + "000011001011",
	)

	for _, fillBytes := range []int{0, 1, 2, 8} {
		fill := make([]byte, fillBytes)
		raw := slicesJoin(encRows0And1, fill, rtc1D)
		for _, rows := range []int{0, 2, 5} {
			p := Params{
				K:                0,
				Columns:          cols,
				HasColumns:       true,
				Rows:             rows,
				EncodedByteAlign: true,
				EndOfBlock:       true,
				HasEndOfBlock:    true,
			}
			tail := &failOnRead{}
			var out bytes.Buffer
			if err := DecodeCCITTTo(context.Background(), &out, io.MultiReader(bytes.NewReader(raw), tail), p, 4096, 16384); err != nil || !bytes.Equal(out.Bytes(), want2Rows) {
				t.Fatalf("fillBytes=%d Rows=%d: got len=%d, err=%v, equal=%v", fillBytes, rows, out.Len(), err, bytes.Equal(out.Bytes(), want2Rows))
			}
			if tail.called {
				t.Fatalf("fillBytes=%d Rows=%d: read past complete RTC", fillBytes, rows)
			}

			gotPipe, err := DecodePipeline(context.Background(), raw, []Step{{Name: "CCITTFaxDecode", Params: p}}, native.DefaultProfile(), nil)
			if err != nil || !bytes.Equal(gotPipe, want2Rows) {
				t.Fatalf("DecodePipeline fillBytes=%d Rows=%d: err=%v, equal=%v", fillBytes, rows, err, bytes.Equal(gotPipe, want2Rows))
			}
		}
	}

	// Also verify a 2304x3 image where a 0x00 fill byte precedes Row 2's EOL.
	encRow2Marked := packBitString("0000000000000001" + "000000010111" + "00110101")
	raw3Rows := slicesJoin(encRows0And1, []byte{0x00}, encRow2Marked, rtc1D)
	want3Rows := slicesJoin(want2Rows, whiteRow)
	p3 := Params{K: 0, Columns: cols, HasColumns: true, Rows: 3, EncodedByteAlign: true, EndOfBlock: true, HasEndOfBlock: true}
	got3, err := DecodePipeline(context.Background(), raw3Rows, []Step{{Name: "CCITTFaxDecode", Params: p3}}, native.DefaultProfile(), nil)
	if err != nil || !bytes.Equal(got3, want3Rows) {
		t.Fatalf("2304x3 with fill before Row 2 EOL: err=%v, equal=%v", err, bytes.Equal(got3, want3Rows))
	}

	// Finding 2: Without an end marker (/EndOfBlock false, /Rows 2, BoundedStream=true),
	// the exact same bytes (encRows0And1 + 0x00) form a 49-bit unmarked second row
	// whose final codeword ("1100" = White 5) ends in the first bit of the trailing
	// 0x00 byte, rendering 2,274 white pixels across the bounded frame.
	wantFixedRow1 := make([]byte, rowBytes)
	fx := 0
	for _, run := range []struct {
		n     int
		white bool
	}{
		{2251, true}, {6, false}, {5, true}, {18, false},
		{13, true}, {6, false}, {5, true},
	} {
		if run.white {
			setBitSpanMSB(wantFixedRow1, fx, run.n)
		}
		fx += run.n
	}
	wantFixed2Rows := append(append([]byte{}, whiteRow...), wantFixedRow1...)
	rawBounded49Bit := slicesJoin(encRows0And1, []byte{0x00})
	pFixed := Params{
		K:                0,
		Columns:          cols,
		HasColumns:       true,
		Rows:             2,
		EncodedByteAlign: true,
		EndOfBlock:       false,
		HasEndOfBlock:    true,
		BoundedStream:    true,
	}
	var fixedOut bytes.Buffer
	if err := DecodeCCITTTo(context.Background(), &fixedOut, bytes.NewReader(rawBounded49Bit), pFixed, 4096, 16384); err != nil || !bytes.Equal(fixedOut.Bytes(), wantFixed2Rows) {
		t.Fatalf("bounded 49-bit fixed 2304x2: got len=%d, err=%v, equal=%v", fixedOut.Len(), err, bytes.Equal(fixedOut.Bytes(), wantFixed2Rows))
	}
	gotFixedPipe, err := DecodePipeline(context.Background(), rawBounded49Bit, []Step{{Name: "CCITTFaxDecode", Params: pFixed}}, native.DefaultProfile(), nil)
	if err != nil || !bytes.Equal(gotFixedPipe, wantFixed2Rows) {
		t.Fatalf("DecodePipeline bounded 49-bit fixed 2304x2: err=%v, equal=%v", err, bytes.Equal(gotFixedPipe, wantFixed2Rows))
	}

	// A non-EOF source error returned when probing for the bounded frame boundary
	// must reach the caller instead of being treated as io.EOF.
	errBoundary := errors.New("bounded frame-boundary read error")
	fixedOut.Reset()
	err = DecodeCCITTTo(context.Background(), &fixedOut, io.MultiReader(bytes.NewReader(rawBounded49Bit), iotest.ErrReader(errBoundary)), pFixed, 4096, 16384)
	if !errors.Is(err, errBoundary) {
		t.Fatalf("bounded 49-bit fixed 2304x2 boundary error: got err=%v, want %v", err, errBoundary)
	}
	fixedOut.Reset()
	err = DecodeCCITTTo(context.Background(), &fixedOut, &finalByteErrReader{data: rawBounded49Bit, err: errBoundary}, pFixed, 4096, 16384)
	if !errors.Is(err, errBoundary) || !bytes.Equal(fixedOut.Bytes(), wantFixed2Rows) {
		t.Fatalf("bounded 49-bit fixed 2304x2 final-byte error: got len=%d, err=%v, equal=%v", fixedOut.Len(), err, bytes.Equal(fixedOut.Bytes(), wantFixed2Rows))
	}

	// With /EndOfBlock true and /Rows 2, omitting the 6-EOL end marker on the same
	// 49-bit frame must still select the full-frame 2,274-white-pixel interpretation
	// at EOF (matching the unmarked first-row version) instead of failing with unexpected EOF.
	for _, bounded := range []bool{false, true} {
		pMissingRTC := Params{
			K:                0,
			Columns:          cols,
			HasColumns:       true,
			Rows:             2,
			EncodedByteAlign: true,
			EndOfBlock:       true,
			HasEndOfBlock:    true,
			BoundedStream:    bounded,
		}
		var missingOut bytes.Buffer
		if err := DecodeCCITTTo(context.Background(), &missingOut, bytes.NewReader(rawBounded49Bit), pMissingRTC, 4096, 16384); err != nil || !bytes.Equal(missingOut.Bytes(), wantFixed2Rows) {
			t.Fatalf("missing-RTC bounded=%v: got len=%d, err=%v, equal=%v", bounded, missingOut.Len(), err, bytes.Equal(missingOut.Bytes(), wantFixed2Rows))
		}
	}
	gotMissingPipe, err := DecodePipeline(context.Background(), rawBounded49Bit, []Step{{Name: "CCITTFaxDecode", Params: Params{
		K:                0,
		Columns:          cols,
		HasColumns:       true,
		Rows:             2,
		EncodedByteAlign: true,
		EndOfBlock:       true,
		HasEndOfBlock:    true,
	}}}, native.DefaultProfile(), nil)
	if err != nil || !bytes.Equal(gotMissingPipe, wantFixed2Rows) {
		t.Fatalf("DecodePipeline missing-RTC 2304x2: err=%v, equal=%v", err, bytes.Equal(gotMissingPipe, wantFixed2Rows))
	}
}

func TestGroup3OptionalEOL2304x3PreservesUnmarkedThirdRow(t *testing.T) {
	const cols = 2304
	const rowBytes = cols / 8 // 288 bytes
	whiteRow := bytes.Repeat([]byte{0xff}, rowBytes)
	rtc1D := packBitString(strings.Repeat("000000000001", 6))

	// Row 0: 16-bit optional EOL + 2304W = 36 bits (pad=4).
	encRow0 := packBitString("0000000000000001" + "000000010111" + "00110101")

	// Row 1 (unmarked, starting with 0x01, 1,871 total white pixels):
	// 1840W + 9B + 3W + 6B + 10W + 6B + 18W + 412B = 2,304 pixels (73 bits + 7 zero pad bits).
	// Skipping the leading 0x01 falsely decodes Bytes 1..4 as 2293W + 9B + 2W = 2,304
	// pixels (2,295 white) ending on two zero bits, leaving Bytes 5..9 to corrupt Row 2.
	wantRow1 := make([]byte, rowBytes)
	x := 0
	for _, run := range []struct {
		n     int
		white bool
	}{
		{1840, true}, {9, false}, {3, true}, {6, false},
		{10, true}, {6, false}, {18, true}, {412, false},
	} {
		if run.white {
			setBitSpanMSB(wantRow1, x, run.n)
		}
		x += run.n
	}
	encRow1 := packBitString(
		"00000001000" + "00001011" + // 1840W
			"000100" + // 9B
			"1000" + // 3W
			"0010" + // 6B
			"00111" + // 10W
			"0010" + // 6B
			"0100111" + // 18W (total white = 1871)
			"000000110100" + "000011001100", // 412B
	)
	if encRow1[0] != 0x01 {
		t.Fatalf("expected 0x01 leading byte on Row 1, got %02x", encRow1[0])
	}

	// Row 2: test both unmarked (starting with White 1792 + White 512 + White 0) and marked.
	encRow2Unmarked := packBitString("00000001000" + "01100101" + "00110101")
	encRow2Marked := packBitString("0000000000000001" + "00000001000" + "01100101" + "00110101")
	want := slicesJoin(whiteRow, wantRow1, whiteRow)

	for _, tc := range []struct {
		name string
		row2 []byte
		eob  bool
		rows int
		tail []byte
	}{
		{"unmarked-row2-rtc-rows3", encRow2Unmarked, true, 3, rtc1D},
		{"unmarked-row2-rtc-rows0", encRow2Unmarked, true, 0, rtc1D},
		{"marked-row2-rtc-rows3", encRow2Marked, true, 3, rtc1D},
		{"unmarked-row2-fixed-rows3", encRow2Unmarked, false, 3, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := slicesJoin(encRow0, encRow1, tc.row2, tc.tail)
			p := Params{
				K:                0,
				Columns:          cols,
				HasColumns:       true,
				Rows:             tc.rows,
				EncodedByteAlign: true,
				EndOfBlock:       tc.eob,
				HasEndOfBlock:    true,
			}

			tail := &failOnRead{}
			var out bytes.Buffer
			if err := DecodeCCITTTo(context.Background(), &out, io.MultiReader(bytes.NewReader(raw), tail), p, 4096, 16384); err != nil || !bytes.Equal(out.Bytes(), want) {
				t.Fatalf("DecodeCCITTTo: got len=%d, err=%v, equal=%v", out.Len(), err, bytes.Equal(out.Bytes(), want))
			}
			if tail.called {
				t.Fatal("DecodeCCITTTo read past complete 2304x3 frame")
			}

			gotPipe, err := DecodePipeline(context.Background(), raw, []Step{{Name: "CCITTFaxDecode", Params: p}}, native.DefaultProfile(), nil)
			if err != nil || !bytes.Equal(gotPipe, want) {
				t.Fatalf("DecodePipeline: got len=%d, err=%v, equal=%v", len(gotPipe), err, bytes.Equal(gotPipe, want))
			}
		})
	}
}

func TestGroup3EndOfBlock2256x2RowsHintDoesNotChangePixels(t *testing.T) {
	const cols = 2256
	const rowBytes = cols / 8 // 282 bytes
	whiteRow := bytes.Repeat([]byte{0xff}, rowBytes)

	// Row 0: 16-bit optional EOL + White 2240 + White 16 = 34 bits (pad=6).
	encRow0 := packBitString("0000000000000001" + "000000010110" + "101010")

	// Row 1 (unmarked, starting with 0x01, 1,940 white pixels in 80 bits = 10 bytes):
	// 1839W + 230B + 53W + 86B + 48W = 2,256 columns.
	// Followed by a 6-EOL filled RTC, skipping 0x01 would consume 3 zero bits from
	// the RTC's leading 0x00 byte to produce 2,216 white pixels while leaving 6 valid EOLs.
	// With EndOfBlock=true, /Rows 0, 1, 2, 3, and 5 must all render identical 1,940-white pixels.
	wantRow1 := make([]byte, rowBytes)
	x := 0
	for _, run := range []struct {
		n     int
		white bool
	}{
		{1839, true}, {230, false}, {53, true}, {86, false}, {48, true},
	} {
		if run.white {
			setBitSpanMSB(wantRow1, x, run.n)
		}
		x += run.n
	}
	encRow1 := packBitString("00000001000000010100000110010010000110101100010010000000011110000011011100001011")
	filledRTC := packBitString(strings.Repeat("0000000000000001", 6))
	raw := slicesJoin(encRow0, encRow1, filledRTC)
	want := append(append([]byte{}, whiteRow...), wantRow1...)

	for _, rows := range []int{0, 1, 2, 3, 5} {
		p := Params{
			K:                0,
			Columns:          cols,
			HasColumns:       true,
			Rows:             rows,
			EncodedByteAlign: true,
			EndOfBlock:       true,
			HasEndOfBlock:    true,
		}
		tail := &failOnRead{}
		var out bytes.Buffer
		if err := DecodeCCITTTo(context.Background(), &out, io.MultiReader(bytes.NewReader(raw), tail), p, 4096, 16384); err != nil || !bytes.Equal(out.Bytes(), want) {
			t.Fatalf("Rows=%d: got len=%d, err=%v, equal=%v", rows, out.Len(), err, bytes.Equal(out.Bytes(), want))
		}
		if tail.called {
			t.Fatalf("Rows=%d: read past complete RTC", rows)
		}

		gotPipe, err := DecodePipeline(context.Background(), raw, []Step{{Name: "CCITTFaxDecode", Params: p}}, native.DefaultProfile(), nil)
		if err != nil || !bytes.Equal(gotPipe, want) {
			t.Fatalf("DecodePipeline Rows=%d: got len=%d, err=%v, equal=%v", rows, len(gotPipe), err, bytes.Equal(gotPipe, want))
		}
	}
}

func TestCCITTContinuationLongFillLinearTime(t *testing.T) {
	const cols = 2304
	const rowBytes = cols / 8 // 288 bytes
	whiteRow := bytes.Repeat([]byte{0xff}, rowBytes)
	rtc1D := packBitString(strings.Repeat("000000000001", 6))

	// Row 0 + Row 1 trigger resolve0x01Continuation, followed by 8,000 zero fill
	// bytes (64,000 zero bits) before Row 2's EOL. Saved scan state keeps this O(n).
	encRows0And1 := packBitString(
		"0000000000000001" + "000000010111" + "00110101" +
			"0000" + "00000001" +
			"01100100" + "00010110" + "00000001000" + "000011001011",
	)
	wantRow1 := make([]byte, rowBytes)
	setBitSpanMSB(wantRow1, 0, 485)
	want := slicesJoin(whiteRow, wantRow1, whiteRow)

	fill64kBits := make([]byte, 8000)
	encRow2AfterFill := packBitString("00000001" + "000000010111" + "00110101")
	raw := slicesJoin(encRows0And1, fill64kBits, encRow2AfterFill, rtc1D)

	start := time.Now()
	p := Params{K: 0, Columns: cols, HasColumns: true, Rows: 3, EncodedByteAlign: true, EndOfBlock: true, HasEndOfBlock: true}
	got, err := DecodePipeline(context.Background(), raw, []Step{{Name: "CCITTFaxDecode", Params: p}}, native.DefaultProfile(), nil)
	if err != nil || !bytes.Equal(got, want) {
		t.Fatalf("got len=%d, err=%v, equal=%v", len(got), err, bytes.Equal(got, want))
	}
	if elapsed := time.Since(start); elapsed > 500*time.Millisecond {
		t.Fatalf("continuation lookahead across 64,000 fill bits took %v (expected O(n) millisecond completion)", elapsed)
	}
}

func TestDecodeCCITTToOmittedEndMarkerFinalByteErrorMatchesCleanEOF(t *testing.T) {
	errBoom := errors.New("final-byte source error without end marker")

	// 1. 2304x2 Group 3 image with optional EOL on Row 0, 49-bit unmarked 0x01 Row 1
	//    (2,274 white pixels ending in 0x00), EndOfBlock=true, Rows=2, and RTC omitted.
	whiteRow2304 := bytes.Repeat([]byte{0xff}, 2304/8)
	want2304Row1 := make([]byte, 2304/8)
	fx := 0
	for _, run := range []struct {
		n     int
		white bool
	}{
		{2251, true}, {6, false}, {5, true}, {18, false},
		{13, true}, {6, false}, {5, true},
	} {
		if run.white {
			setBitSpanMSB(want2304Row1, fx, run.n)
		}
		fx += run.n
	}
	want2304x2 := append(append([]byte{}, whiteRow2304...), want2304Row1...)
	frame2304x2 := slicesJoin(
		packBitString(
			"0000000000000001"+"000000010111"+"00110101"+
				"0000"+"00000001"+
				"01100100"+"00010110"+"00000001000"+"000011001011",
		),
		[]byte{0x00},
	)

	// 2. 32x2 mixed-mode (/K 2, EncodedByteAlign=true, EndOfBlock=true, Rows=2)
	//    images (pad=5 and pad=7) with VR(3) second row ("0" + "0000011" = 0x03) and RTC omitted.
	whiteRow32 := []byte{0xff, 0xff, 0xff, 0xff}
	r0Mix32Pad5 := []byte{0xff, 0xff, 0xff, 0xf8}
	frame32x2Pad5 := slicesJoin(packBitString("1"+"00000010"+"10"), packBitString("0"+"0000011"))
	want32x2Pad5 := append(append([]byte{}, r0Mix32Pad5...), whiteRow32...)

	r0Mix32Pad7 := []byte{0xff, 0xff, 0xff, 0xf9}
	frame32x2Pad7 := slicesJoin(packBitString("1"+"00000010"+"11"+"000111"), packBitString("0"+"0000011"))
	want32x2Pad7 := append(append([]byte{}, r0Mix32Pad7...), whiteRow32...)

	for _, tc := range []struct {
		name  string
		parms Params
		frame []byte
		want  []byte
	}{
		{
			name:  "group3-2304x2-49bit-omitted-rtc",
			parms: Params{K: 0, Columns: 2304, HasColumns: true, Rows: 2, EncodedByteAlign: true, EndOfBlock: true, HasEndOfBlock: true},
			frame: frame2304x2,
			want:  want2304x2,
		},
		{
			name:  "group3-mixed-32x2-pad5-omitted-rtc",
			parms: Params{K: 2, Columns: 32, HasColumns: true, Rows: 2, EncodedByteAlign: true, EndOfBlock: true, HasEndOfBlock: true},
			frame: frame32x2Pad5,
			want:  want32x2Pad5,
		},
		{
			name:  "group3-mixed-32x2-pad7-omitted-rtc",
			parms: Params{K: 2, Columns: 32, HasColumns: true, Rows: 2, EncodedByteAlign: true, EndOfBlock: true, HasEndOfBlock: true},
			frame: frame32x2Pad7,
			want:  want32x2Pad7,
		},
		{
			name:  "group4-8x2-1byte-omitted-eofb",
			parms: Params{K: -1, Columns: 8, HasColumns: true, Rows: 2, EndOfBlock: true, HasEndOfBlock: true},
			frame: []byte{0xC0},
			want:  []byte{0xff, 0xff},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, bounded := range []bool{false, true} {
				p := tc.parms
				p.BoundedStream = bounded

				var cleanOut bytes.Buffer
				if err := DecodeCCITTTo(context.Background(), &cleanOut, bytes.NewReader(tc.frame), p, 4096, 16384); err != nil {
					t.Fatalf("clean EOF (bounded=%v) failed: %v", bounded, err)
				}
				if !bytes.Equal(cleanOut.Bytes(), tc.want) {
					t.Fatalf("clean EOF (bounded=%v): got len=%d, want len=%d", bounded, cleanOut.Len(), len(tc.want))
				}

				var errOut bytes.Buffer
				err := DecodeCCITTTo(context.Background(), &errOut, &finalByteErrReader{data: tc.frame, err: errBoom}, p, 4096, 16384)
				if !errors.Is(err, errBoom) {
					t.Fatalf("final-byte error (bounded=%v): got err=%v, want %v", bounded, err, errBoom)
				}
				if !bytes.Equal(errOut.Bytes(), cleanOut.Bytes()) {
					t.Fatalf("final-byte error output mismatch vs clean EOF (bounded=%v): got len=%d, clean len=%d, equal=%v",
						bounded, errOut.Len(), cleanOut.Len(), bytes.Equal(errOut.Bytes(), cleanOut.Bytes()))
				}
			}
		})
	}
}
