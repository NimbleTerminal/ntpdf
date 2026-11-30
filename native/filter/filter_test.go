// Copyright (c) 2026 Neomantra Corp
// SPDX-License-Identifier: MIT

package filter_test

import (
	"bytes"
	"compress/zlib"
	"context"
	"encoding/ascii85"
	"errors"
	"io"
	"math"
	"runtime"
	"testing"
	"time"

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

func TestFilterChainChargesFinalOutputOnceAndValidatesOrderBeforeDecoding(t *testing.T) {
	ctx := context.Background()
	prof := native.StrictProfile()
	prof.Budget.MaxStreamBytes = 1024
	prof.Budget.MaxInflatedBytes = 64

	plain := []byte("0123456789ABCDEF") // 16 bytes
	var zbuf bytes.Buffer
	zw := zlib.NewWriter(&zbuf)
	_, _ = zw.Write(plain)
	_ = zw.Close()
	deflated := zbuf.Bytes()

	var a85Buf bytes.Buffer
	aw := ascii85.NewEncoder(&a85Buf)
	_, _ = aw.Write(deflated)
	_ = aw.Close()
	a85Buf.WriteString("~>")

	for _, tc := range []struct {
		name  string
		input []byte
		steps []filter.Step
	}{
		{"raw-unfiltered", plain, nil},
		{"identity-crypt-single", plain, []filter.Step{{Name: "Crypt"}}},
		{"identity-crypt-then-flate", deflated, []filter.Step{{Name: "Crypt"}, {Name: "FlateDecode"}}},
		{"ascii85-then-flate", a85Buf.Bytes(), []filter.Step{{Name: "ASCII85Decode"}, {Name: "FlateDecode"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tr := filter.NewTracker(prof.Budget)
			out, err := filter.DecodePipeline(ctx, tc.input, tc.steps, prof, tr)
			if err != nil {
				t.Fatalf("DecodePipeline(%s): %v", tc.name, err)
			}
			if !bytes.Equal(out, plain) {
				t.Fatalf("got %q, want %q", out, plain)
			}
			if tr.InflatedBytes() != int64(len(plain)) {
				t.Fatalf("tracker charged %d bytes, want exact final output %d", tr.InflatedBytes(), len(plain))
			}
		})
	}

	// Identity /Crypt exceeding remaining document budget must fail with ErrBudgetExceeded.
	tightProf := native.StrictProfile()
	tightProf.Budget.MaxStreamBytes = 1024
	tightProf.Budget.MaxInflatedBytes = 10
	tightTracker := filter.NewTracker(tightProf.Budget)
	if _, err := filter.DecodePipeline(ctx, plain, []filter.Step{{Name: "Crypt"}}, tightProf, tightTracker); !errors.Is(err, filter.ErrBudgetExceeded) {
		t.Fatalf("expected ErrBudgetExceeded on over-budget Crypt stream, got %v", err)
	}

	// Unsupported filter orderings must be rejected BEFORE decoding stage 0.
	// Stage 0 input is invalid zlib: if stage 0 ran, it would return a zlib header error;
	// upfront validation rejects the chain before touching stage 0 and charges 0 bytes.
	var bombBuf bytes.Buffer
	bzw := zlib.NewWriter(&bombBuf)
	_, _ = bzw.Write(bytes.Repeat([]byte("X"), 2048)) // > MaxStreamBytes=1024 if decoded!
	_ = bzw.Close()

	for _, bad := range [][]filter.Step{
		{{Name: "FlateDecode"}, {Name: "Crypt"}},
		{{Name: "CCITTFaxDecode"}, {Name: "FlateDecode"}},
		{{Name: "FlateDecode"}, {Name: "DCTDecode"}},
		{{Name: "DCTDecode"}, {Name: "FlateDecode"}},
		{{Name: "FlateDecode"}, {Name: "NoSuchFilter"}},
	} {
		tr := filter.NewTracker(prof.Budget)
		_, err := filter.DecodePipeline(ctx, bombBuf.Bytes(), bad, prof, tr)
		if err == nil {
			t.Fatalf("expected invalid chain %+v to fail", bad)
		}
		if errors.Is(err, filter.ErrBudgetExceeded) {
			t.Fatalf("stage 0 ran before rejecting invalid chain %+v: %v", bad, err)
		}
		if tr.InflatedBytes() != 0 {
			t.Fatalf("invalid chain %+v charged %d bytes", bad, tr.InflatedBytes())
		}
	}
}

type partialErrorReader struct {
	data []byte
	err  error
	used bool
}

func (r *partialErrorReader) Read(p []byte) (int, error) {
	if r.used {
		return 0, io.EOF
	}
	r.used = true
	n := copy(p, r.data)
	return n, r.err
}

type infiniteClearLZWReader struct {
	off int
}

func (r *infiniteClearLZWReader) Read(p []byte) (int, error) {
	// Eight 9-bit Clear codes (256 = 0b1_0000_0000) pack into 9 repeating bytes:
	// 0x80, 0x40, 0x20, 0x10, 0x08, 0x04, 0x02, 0x01, 0x00 (emitting 0 output bytes forever).
	pat := [9]byte{0x80, 0x40, 0x20, 0x10, 0x08, 0x04, 0x02, 0x01, 0x00}
	for i := range p {
		p[i] = pat[r.off%9]
		r.off++
	}
	return len(p), nil
}

func TestLZWReaderPeriodicCancellationAndPreservesUnderlyingIOError(t *testing.T) {
	// 1. Periodic context polling while consuming zero-output Clear codes.
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	lr, err := filter.NewLZWReaderContext(ctx, &infiniteClearLZWReader{}, 1)
	if err != nil {
		t.Fatal(err)
	}
	var buf [64]byte
	_, err = lr.Read(buf[:])
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected context.DeadlineExceeded during zero-output LZW clear loop, got %v", err)
	}

	// 2. Preserve non-EOF underlying reader error returned alongside final bytes.
	sentinel := errors.New("underlying transport reset")
	truncated := packMSB9([]int{256, 'A', 'B'}) // valid codes without EOD 257
	lrErr, err := filter.NewLZWReader(&partialErrorReader{data: truncated, err: sentinel}, 1)
	if err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(lrErr)
	if !errors.Is(err, sentinel) {
		t.Fatalf("expected sentinel transport error, got %v (decoded=%q)", err, got)
	}
	if string(got) != "AB" {
		t.Fatalf("expected decoded prefix 'AB' before error, got %q", got)
	}

	// 3. Preserve non-EOF source error even when returned alongside complete
	//    encoded output + EOD (257), so upstream checksum failures are never lost.
	completeHello := packMSB9([]int{256, 'H', 'e', 'l', 'l', 'o', 257})
	lrCompleteErr, err := filter.NewLZWReader(&partialErrorReader{data: completeHello, err: sentinel}, 1)
	if err != nil {
		t.Fatal(err)
	}
	gotComplete, err := io.ReadAll(lrCompleteErr)
	if !errors.Is(err, sentinel) {
		t.Fatalf("expected sentinel error on complete LZW stream, got %v (decoded=%q)", err, gotComplete)
	}
	if string(gotComplete) != "Hello" {
		t.Fatalf("expected decoded 'Hello' alongside sentinel error, got %q", gotComplete)
	}
}

func TestPredictorHonorsRemainingInflationBudgetBeforeAllocatingOutput(t *testing.T) {
	ctx := context.Background()
	prof := native.StrictProfile()
	prof.Budget.MaxStreamBytes = 4 << 20 // 4 MiB per stream
	prof.Budget.MaxInflatedBytes = 24    // 24 bytes total across document

	// Pre-charge 16 bytes so only 8 bytes remain in tracker.
	tr := filter.NewTracker(prof.Budget)
	if _, err := filter.DecodePipeline(ctx, make([]byte, 16), nil, prof, tr); err != nil {
		t.Fatal(err)
	}

	// 2 rows of 4 bytes with PNG None tag (0): 10 raw bytes -> 8 output bytes (exact fit!).
	var okPNG bytes.Buffer
	okPNG.Write([]byte{0, 1, 2, 3, 4, 0, 5, 6, 7, 8})
	var okZ bytes.Buffer
	zw := zlib.NewWriter(&okZ)
	_, _ = zw.Write(okPNG.Bytes())
	_ = zw.Close()

	out, err := filter.DecodePipeline(ctx, okZ.Bytes(), []filter.Step{{
		Name:   "FlateDecode",
		Params: filter.Params{Predictor: 12, Columns: 4, Colors: 1, BitsPerComponent: 8},
	}}, prof, tr)
	if err != nil {
		t.Fatalf("expected 8-byte PNG-predicted output to fit remaining 8-byte budget: %v", err)
	}
	if len(out) != 8 || tr.InflatedBytes() != 24 {
		t.Fatalf("len(out)=%d inflated=%d, want 8 and 24", len(out), tr.InflatedBytes())
	}

	// Now build a 512 KiB PNG-predicted Flate bomb under a fresh tracker with 8 bytes remaining:
	// must abort immediately at ~11 raw bytes without inflating 512 KiB.
	var bigPNG bytes.Buffer
	for i := 0; i < 100_000; i++ {
		bigPNG.Write([]byte{0, 1, 2, 3, 4})
	}
	var bigZ bytes.Buffer
	bzw := zlib.NewWriter(&bigZ)
	_, _ = bzw.Write(bigPNG.Bytes())
	_ = bzw.Close()

	tr2 := filter.NewTracker(prof.Budget)
	_, _ = filter.DecodePipeline(ctx, make([]byte, 16), nil, prof, tr2) // 8 bytes remaining
	if _, err := filter.DecodePipeline(ctx, bigZ.Bytes(), []filter.Step{{
		Name:   "FlateDecode",
		Params: filter.Params{Predictor: 12, Columns: 4, Colors: 1, BitsPerComponent: 8},
	}}, prof, tr2); !errors.Is(err, filter.ErrBudgetExceeded) {
		t.Fatalf("expected ErrBudgetExceeded on PNG-predicted bomb, got %v", err)
	}

	// Partial single row with huge declared Columns (rowBytes = 8 MiB) under
	// small remaining allowance must size scratch buffers to actual row data
	// rather than allocating two 8 MiB buffers.
	var partialZ bytes.Buffer
	pzw := zlib.NewWriter(&partialZ)
	_, _ = pzw.Write([]byte{1, 10, 20, 30, 40}) // Sub tag + 4 bytes (< 8 MiB rowBytes)
	_ = pzw.Close()

	wideProf := native.StrictProfile()
	wideProf.Budget.MaxStreamBytes = 64 << 20
	wideProf.Budget.MaxInflatedBytes = 16
	wideTracker := filter.NewTracker(wideProf.Budget)

	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	partialOut, err := filter.DecodePipeline(ctx, partialZ.Bytes(), []filter.Step{{
		Name:   "FlateDecode",
		Params: filter.Params{Predictor: 12, Columns: 1_000_000, Colors: 4, BitsPerComponent: 16},
	}}, wideProf, wideTracker)
	runtime.ReadMemStats(&after)
	if err != nil {
		t.Fatalf("partial PNG row failed: %v", err)
	}
	if len(partialOut) != 4 {
		t.Fatalf("len(partialOut) = %d, want 4", len(partialOut))
	}
	if alloc := after.TotalAlloc - before.TotalAlloc; alloc > 512<<10 {
		t.Fatalf("partial PNG row allocated %d bytes (> 512 KiB); expected bounded scratch buffers", alloc)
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

func TestCCITTRowsOverflowAndBudgetErrorsPreserved(t *testing.T) {
	prof := native.DefaultProfile()
	for _, badRows64 := range []int64{-1, 1_000_001, 1<<30 + 1, 1 << 55, 1 << 56} {
		if badRows64 > int64(math.MaxInt) {
			continue
		}
		badRows := int(badRows64)
		_, err := filter.DecodePipeline(context.Background(), []byte{0xff, 0xff}, []filter.Step{{
			Name:   "CCITTFaxDecode",
			Params: filter.Params{K: -1, Columns: 2048, HasColumns: true, Rows: badRows},
		}}, prof, nil)
		if err == nil {
			t.Fatalf("expected error for invalid CCITT Rows=%d", badRows)
		}
	}

	// Valid 2-row 8-col all-white Group 4 stream (2 decoded bytes) must fail
	// with ErrBudgetExceeded when MaxStreamBytes=1 even when Rows=2 is set.
	g4TwoRows := []byte{0xC0, 0x04, 0x00, 0x40}
	tight := native.DefaultProfile()
	tight.Budget.MaxStreamBytes = 1
	if _, err := filter.DecodePipeline(context.Background(), g4TwoRows, []filter.Step{{
		Name:   "CCITTFaxDecode",
		Params: filter.Params{K: -1, Columns: 8, HasColumns: true, Rows: 2},
	}}, tight, nil); !errors.Is(err, filter.ErrBudgetExceeded) {
		t.Fatalf("expected ErrBudgetExceeded on 2-byte CCITT under MaxStreamBytes=1, got %v", err)
	}

	pixTight := native.DefaultProfile()
	pixTight.Budget.MaxImagePixels = 8
	if _, err := filter.DecodePipeline(context.Background(), g4TwoRows, []filter.Step{{
		Name:   "CCITTFaxDecode",
		Params: filter.Params{K: -1, Columns: 8, HasColumns: true, Rows: 2},
	}}, pixTight, nil); !errors.Is(err, filter.ErrBudgetExceeded) {
		t.Fatalf("expected ErrBudgetExceeded on 8x2 CCITT under MaxImagePixels=8, got %v", err)
	}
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
