// Copyright (c) 2026 Neomantra Corp
// SPDX-License-Identifier: MIT

package filter_test

import (
	"bytes"
	"compress/zlib"
	"context"
	"errors"
	"testing"

	"nimbleterminal.dev/ntpdf/native"
	"nimbleterminal.dev/ntpdf/native/filter"
)

func TestLosslessFiltersAndPredictors(t *testing.T) {
	ctx := context.Background()
	strict := native.StrictProfile()

	// 1. ASCIIHex with whitespace and odd trailing nibble
	hexOut, err := filter.DecodePipeline(ctx, []byte("48 65 6C 6C 6F 2>"), []filter.Step{{Name: "ASCIIHexDecode"}}, strict, nil)
	if err != nil {
		t.Fatalf("ASCIIHexDecode: %v", err)
	}
	if !bytes.Equal(hexOut, []byte{'H', 'e', 'l', 'l', 'o', 0x20}) {
		t.Fatalf("ASCIIHexDecode = %x", hexOut)
	}

	// 2. ASCII85 with 'z' all-zero group and 3-byte partial final group
	a85Out, err := filter.DecodePipeline(ctx, []byte("z 87cURDZ~>"), []filter.Step{{Name: "ASCII85Decode"}}, strict, nil)
	if err != nil {
		t.Fatalf("ASCII85Decode: %v", err)
	}
	if !bytes.Equal(a85Out, []byte{0, 0, 0, 0, 'H', 'e', 'l', 'l', 'o'}) {
		t.Fatalf("ASCII85Decode = %q (%x)", a85Out, a85Out)
	}

	// 3. RunLength literal + repeat + EOD
	rleSrc := []byte{2, 'A', 'B', 'C', 253, 'Z', 128, 'X'}
	rleOut, err := filter.DecodePipeline(ctx, rleSrc, []filter.Step{{Name: "RunLengthDecode"}}, strict, nil)
	if err != nil {
		t.Fatalf("RunLengthDecode: %v", err)
	}
	if string(rleOut) != "ABCZZZZ" {
		t.Fatalf("RunLengthDecode = %q, want ABCZZZZ", rleOut)
	}

	// 4. Flate + PNG Paeth predictor (filter byte 4)
	row0 := []byte{10, 20, 30, 40}
	row1 := []byte{15, 25, 35, 50}
	var pngRaw bytes.Buffer
	pngRaw.WriteByte(1) // Sub on row0 (bpp=1): 10, 10, 10, 10
	pngRaw.Write([]byte{10, 10, 10, 10})
	pngRaw.WriteByte(4) // Paeth on row1: a=left, b=up, c=up-left -> p=a+b-c
	// x=0: a=0,b=10,c=0 -> p=10 -> diff=5
	// x=1: a=15,b=20,c=10 -> p=25, pa=10,pb=5,pc=15 -> pred=20 -> diff=5
	// x=2: a=25,b=30,c=20 -> p=35, pred=30 -> diff=5
	// x=3: a=35,b=40,c=30 -> p=45, pred=40 -> diff=10
	pngRaw.Write([]byte{5, 5, 5, 10})

	var zbuf bytes.Buffer
	zw := zlib.NewWriter(&zbuf)
	_, _ = zw.Write(pngRaw.Bytes())
	_ = zw.Close()

	flateOut, err := filter.DecodePipeline(ctx, zbuf.Bytes(), []filter.Step{{
		Name:   "FlateDecode",
		Params: filter.Params{Predictor: 15, Columns: 4, Colors: 1, BitsPerComponent: 8},
	}}, strict, nil)
	if err != nil {
		t.Fatalf("Flate+Paeth: %v", err)
	}
	want := append(append([]byte{}, row0...), row1...)
	if !bytes.Equal(flateOut, want) {
		t.Fatalf("Flate+Paeth = %v, want %v", flateOut, want)
	}

	// 5. LZW multi-character dictionary compression (KwKwK pattern "ABABABA")
	// Codes (9-bit MSB): Clear(256), 'A'(65), 'B'(66)->258="AB", 258("AB")->259="BA", 260(KwKwK="ABA"), EOD(257)
	lzwStream := packMSB9([]int{256, 'A', 'B', 258, 260, 257})
	lzwOut, err := filter.DecodePipeline(ctx, lzwStream, []filter.Step{{Name: "LZWDecode"}}, strict, nil)
	if err != nil {
		t.Fatalf("LZWDecode: %v", err)
	}
	if string(lzwOut) != "ABABABA" {
		t.Fatalf("LZWDecode = %q, want ABABABA", lzwOut)
	}
}

func TestDecompressionBombAndProfileGates(t *testing.T) {
	ctx := context.Background()

	// Compress 1 MiB of zeros and cap MaxStreamBytes at 4 KiB
	zeros := make([]byte, 1<<20)
	var zbuf bytes.Buffer
	zw := zlib.NewWriter(&zbuf)
	_, _ = zw.Write(zeros)
	_ = zw.Close()

	prof := native.StrictProfile()
	prof.Budget.MaxStreamBytes = 4096
	_, err := filter.DecodePipeline(ctx, zbuf.Bytes(), []filter.Step{{Name: "FlateDecode"}}, prof, filter.NewTracker(prof.Budget))
	if !errors.Is(err, filter.ErrBudgetExceeded) {
		t.Fatalf("expected ErrBudgetExceeded on decompression bomb, got %v", err)
	}

	// "locked" profile closes GateLegacyFilter -> must decline LZWDecode cleanly
	locked, _ := native.BuiltinProfile("locked")
	lzwStream := packMSB9([]int{256, 'q', 257})
	_, err = filter.DecodePipeline(ctx, lzwStream, []filter.Step{{Name: "LZWDecode"}}, locked, nil)
	var dec *native.DeclinedError
	if !errors.As(err, &dec) || len(dec.Features) != 1 || dec.Features[0] != native.FeatureLZW {
		t.Fatalf("expected DECLINED(lzw) under locked profile, got %v", err)
	}
}

func FuzzLosslessFilters(f *testing.F) {
	f.Add(uint8(0), uint8(1), []byte("48656C6C6F>"))
	f.Add(uint8(1), uint8(1), []byte("87cURDZ~>"))
	f.Add(uint8(2), uint8(1), []byte{2, 'q', ' ', 'Q', 128})
	f.Add(uint8(3), uint8(12), packMSB9([]int{256, 'A', 'B', 258, 257}))

	var zbuf bytes.Buffer
	zw := zlib.NewWriter(&zbuf)
	_, _ = zw.Write([]byte{2, 'q', ' ', 'Q', '\n'})
	_ = zw.Close()
	f.Add(uint8(4), uint8(12), zbuf.Bytes())

	f.Add(uint8(5), uint8(0), []byte{0x00, 0x10, 0x01})

	filterNames := []string{"ASCIIHexDecode", "ASCII85Decode", "RunLengthDecode", "LZWDecode", "FlateDecode", "CCITTFaxDecode"}

	f.Fuzz(func(t *testing.T, which uint8, pred uint8, data []byte) {
		prof := native.StrictProfile()
		prof.Budget.MaxStreamBytes = 64 << 10
		prof.Budget.MaxInflatedBytes = 128 << 10
		tracker := filter.NewTracker(prof.Budget)
		name := filterNames[int(which)%len(filterNames)]
		step := filter.Step{
			Name: name,
			Params: filter.Params{
				Predictor: int(pred % 17),
				Columns:   4,
				Colors:    1,
				K:         int(pred%3) - 1,
				Rows:      4,
			},
		}
		out1, err1 := filter.DecodePipeline(context.Background(), data, []filter.Step{step}, prof, tracker)
		// Determinism check when decoding succeeds
		if err1 == nil {
			out2, err2 := filter.DecodePipeline(context.Background(), data, []filter.Step{step}, prof, filter.NewTracker(prof.Budget))
			if err2 != nil || !bytes.Equal(out1, out2) {
				t.Fatalf("non-deterministic filter output")
			}
		}
	})
}

func packMSB9(codes []int) []byte {
	var out []byte
	var accum uint32
	bits := 0
	for _, c := range codes {
		accum = (accum << 9) | uint32(c&0x1FF)
		bits += 9
		for bits >= 8 {
			bits -= 8
			out = append(out, byte(accum>>bits))
		}
	}
	if bits > 0 {
		out = append(out, byte(accum<<(8-bits)))
	}
	return out
}
