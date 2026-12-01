// Copyright (c) 2026 Neomantra Corp
// SPDX-License-Identifier: MIT

package content

import (
	"math"
	"testing"

	"nimbleterminal.dev/ntpdf/native/displaylist"
)

type stubDeviceNSpace struct {
	n int
}

func (s stubDeviceNSpace) Name() string       { return "DeviceN" }
func (s stubDeviceNSpace) NumComponents() int { return s.n }
func (s stubDeviceNSpace) DefaultComponents() []float32 {
	return make([]float32, s.n)
}
func (s stubDeviceNSpace) ToSRGB(comps []float32) displaylist.Color {
	var v float32
	if len(comps) > 0 {
		v = comps[0]
	}
	return displaylist.Color{R: v, G: v, B: v}
}

func TestCheckedRawImageLayout32BitBounds(t *testing.T) {
	const max32 = int64(math.MaxInt32)

	// Width 1<<24 with 8-colorant 16-bpc DeviceN (rowBits = 1<<31, rowBytes = 256 MiB, pix = 64 MiB)
	// overflows a signed 32-bit rowBits multiply, but fits in a 32-bit byte slice when computed in int64.
	rowBytes, pixBytes, stride, err := checkedRawImageLayout(1<<24, 1, 8, 16, max32)
	if err != nil {
		t.Fatalf("expected 1<<24 x 1 (8x16-bit) to fit 32-bit byte layout, got %v", err)
	}
	if rowBytes != 1<<28 || pixBytes != 1<<26 || stride != 1<<26 {
		t.Fatalf("unexpected layout: rowBytes=%d pixBytes=%d stride=%d", rowBytes, pixBytes, stride)
	}

	// Same width with 32-colorant 16-bpc DeviceN (rowBits = 1<<33, rowBytes = 1 GiB) fits for h=1,
	// and must be rejected when h * rowBytes exceeds math.MaxInt32 (e.g. h=3 -> 3 GiB > MaxInt32).
	if _, _, _, err := checkedRawImageLayout(1<<24, 1, 32, 16, max32); err != nil {
		t.Fatalf("expected 1<<24 x 1 (32x16-bit) to fit 32-bit byte layout, got %v", err)
	}
	if _, _, _, err := checkedRawImageLayout(1<<24, 3, 32, 16, max32); err == nil {
		t.Fatal("expected h*rowBytes > MaxInt32 (3 GiB) to be rejected before indexing")
	}

	// Moderate width where rowBytes fits (8_000_000 * 32 * 16 / 8 = 512 MB),
	// h=5 -> 2.56 GB > MaxInt32 while w*h = 40 MP <= 100 MP default MaxImagePixels.
	if _, _, _, err := checkedRawImageLayout(8_000_000, 5, 32, 16, max32); err == nil {
		t.Fatal("expected 8_000_000 x 5 (32x16-bit) multi-row byte span > MaxInt32 to be rejected")
	}

	// RGBA destination buffer exceeding MaxInt32 (1<<24 * 32 * 4 = 2 GiB > MaxInt32).
	if _, _, _, err := checkedRawImageLayout(1<<24, 32, 1, 8, max32); err == nil {
		t.Fatal("expected RGBA pixel buffer > MaxInt32 to be rejected")
	}
}

func TestReadPackedSampleHighBitCursor(t *testing.T) {
	// Verify readPackedSample never wraps bitPos negative at or past 1<<31 bits on a short slice.
	shortRaw := []byte{0xAB, 0xCD, 0xEF, 0x12}
	for _, bpc := range []int{1, 2, 4, 8, 16} {
		for _, bitPos := range []int64{1 << 31, (1 << 31) + 16, 1 << 33} {
			if got := readPackedSample(shortRaw, 0, bitPos, bpc); got != 0 {
				t.Fatalf("bpc=%d bitPos=%d: got %d on truncated slice, want 0", bpc, bitPos, got)
			}
		}
	}
}

func TestDecodeRawSampledImageCrossesInt32BitBoundary(t *testing.T) {
	// 32 colorants * 16 bpc = 512 bits/pixel.
	// At w = (1<<22) + 2 (4,194,306 px, ~16.8 MiB RGBA), rowBits = 2,147,484,672 > math.MaxInt32.
	// With a non-empty truncated stream, 32-bit int rowBits/bitPos wrapped negative at x = 1<<22
	// and panicked indexing raw[bi] (bi < 0 < len(raw)).
	const w = (1 << 22) + 2
	sp := stubDeviceNSpace{n: 32}
	dec := make([][2]float64, 32)
	for i := range dec {
		dec[i] = [2]float64{0, 1}
	}
	// First sample of pixel 0 is 0xFFFF (1.0 -> 255); remaining bytes absent (0 -> 0).
	img, err := decodeRawSampledImage("wide-devicen", w, 1, 16, false, []byte{0xFF, 0xFF}, sp, dec, nil)
	if err != nil {
		t.Fatalf("decodeRawSampledImage failed: %v", err)
	}
	if img.Pix[0] != 255 || img.Pix[3] != 255 {
		t.Fatalf("pixel 0 RGBA = %v, want [255 255 255 255]", img.Pix[0:4])
	}
	last := (w - 1) * 4
	if img.Pix[last] != 0 || img.Pix[last+3] != 255 {
		t.Fatalf("last pixel RGBA = %v, want [0 0 0 255]", img.Pix[last:last+4])
	}
}
