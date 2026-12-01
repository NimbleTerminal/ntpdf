// Copyright (c) 2026 Neomantra Corp
// SPDX-License-Identifier: MIT

package content_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"nimbleterminal.dev/ntpdf/native"
	"nimbleterminal.dev/ntpdf/native/content"
	"nimbleterminal.dev/ntpdf/native/doc"
)

func TestVectorDisplayListAndSVGExport(t *testing.T) {
	ctx := context.Background()
	raw, err := os.ReadFile(filepath.Join("..", "..", "conformance", "testdata", "micro", "13-clip-form-xobject.pdf"))
	if err != nil {
		t.Fatalf("read 13-clip-form-xobject.pdf: %v", err)
	}
	d, err := doc.Open(ctx, raw, native.StrictProfile())
	if err != nil {
		t.Fatalf("doc.Open: %v", err)
	}
	dl, err := content.InterpretPage(ctx, d, 1, native.StrictProfile())
	if err != nil {
		t.Fatalf("InterpretPage: %v", err)
	}
	if len(dl.Items) == 0 {
		t.Fatal("expected non-empty display list")
	}
	svg := dl.SVGString()
	if !strings.Contains(svg, "<clipPath") || !strings.Contains(svg, "<path") {
		t.Fatalf("unexpected SVG output: %s", svg)
	}
}

func TestFormXObjectCycleGuard(t *testing.T) {
	var buf bytes.Buffer
	buf.WriteString("%PDF-1.4\n")
	o1 := buf.Len()
	buf.WriteString("1 0 obj\n<< /Type /Catalog /Pages 2 0 R >>\nendobj\n")
	o2 := buf.Len()
	buf.WriteString("2 0 obj\n<< /Type /Pages /Kids [3 0 R] /Count 1 >>\nendobj\n")
	o3 := buf.Len()
	buf.WriteString("3 0 obj\n<< /Type /Page /Parent 2 0 R /MediaBox [0 0 100 100] /Resources << /XObject << /Fm1 4 0 R >> >> /Contents 5 0 R >>\nendobj\n")
	o4 := buf.Len()
	buf.WriteString("4 0 obj\n<< /Type /XObject /Subtype /Form /BBox [0 0 100 100] /Resources << /XObject << /Fm1 4 0 R >> >> /Length 8 >>\nstream\n/Fm1 Do\n\nendstream\nendobj\n")
	o5 := buf.Len()
	buf.WriteString("5 0 obj\n<< /Length 8 >>\nstream\n/Fm1 Do\n\nendstream\nendobj\n")
	xr := buf.Len()
	fmt.Fprintf(&buf, "xref\n0 6\n0000000000 65535 f \n%010d 00000 n \n%010d 00000 n \n%010d 00000 n \n%010d 00000 n \n%010d 00000 n \ntrailer\n<< /Size 6 /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", o1, o2, o3, o4, o5, xr)

	d, err := doc.Open(context.Background(), buf.Bytes(), native.StrictProfile())
	if err != nil {
		t.Fatalf("doc.Open: %v", err)
	}
	if _, err := content.InterpretPage(context.Background(), d, 1, native.StrictProfile()); err == nil {
		t.Fatal("expected self-recursive Form XObject to return an error")
	}
}

func TestStreamPageMetadataCancellationStopsImmediately(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "conformance", "testdata", "micro", "15-text-cid-tounicode.pdf"))
	if err != nil {
		t.Fatalf("read 15-text-cid-tounicode.pdf: %v", err)
	}
	d, err := doc.Open(context.Background(), raw, native.StrictProfile())
	if err != nil {
		t.Fatalf("doc.Open: %v", err)
	}

	// Sanity check: full extraction delivers 3 glyphs.
	var full []string
	if _, err := content.StreamPageMetadata(context.Background(), d, 1, native.StrictProfile(), 0, func(_ string, _, _, _, _ float64, u string) error {
		full = append(full, u)
		return nil
	}); err != nil {
		t.Fatalf("StreamPageMetadata(full): %v", err)
	}
	if len(full) != 3 {
		t.Fatalf("expected 3 glyphs on 15-text-cid-tounicode.pdf, got %d (%v)", len(full), full)
	}

	// Cancel in the 1st glyph callback (returning nil): must stop at 1 glyph and return context.Canceled.
	ctx1, cancel1 := context.WithCancel(context.Background())
	var seen1 int
	_, err = content.StreamPageMetadata(ctx1, d, 1, native.StrictProfile(), 0, func(_ string, _, _, _, _ float64, _ string) error {
		seen1++
		cancel1()
		return nil
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled after first glyph cancel, got %v", err)
	}
	if seen1 != 1 {
		t.Fatalf("expected StreamPageMetadata to stop after 1 glyph, delivered %d", seen1)
	}

	// Cancel in the final (3rd) glyph callback (returning nil): must still fail with context.Canceled.
	ctxLast, cancelLast := context.WithCancel(context.Background())
	var seenLast int
	_, err = content.StreamPageMetadata(ctxLast, d, 1, native.StrictProfile(), 0, func(_ string, _, _, _, _ float64, _ string) error {
		seenLast++
		if seenLast == len(full) {
			cancelLast()
		}
		return nil
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled after final glyph cancel, got %v", err)
	}
}

func TestStreamPageMetadataNilCallbackCountsImages(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "conformance", "testdata", "micro", "18-image-mask-inline.pdf"))
	if err != nil {
		t.Fatalf("read 18-image-mask-inline.pdf: %v", err)
	}
	d, err := doc.Open(context.Background(), raw, native.StrictProfile())
	if err != nil {
		t.Fatalf("doc.Open: %v", err)
	}

	withNoop, err := content.StreamPageMetadata(context.Background(), d, 1, native.StrictProfile(), 0, func(string, float64, float64, float64, float64, string) error {
		return nil
	})
	if err != nil {
		t.Fatalf("StreamPageMetadata(noop): %v", err)
	}
	withNil, err := content.StreamPageMetadata(context.Background(), d, 1, native.StrictProfile(), 0, nil)
	if err != nil {
		t.Fatalf("StreamPageMetadata(nil): %v", err)
	}
	if withNoop != 2 || withNil != 2 {
		t.Fatalf("expected 2 images in both modes, got noop=%d nil=%d", withNoop, withNil)
	}
}

func TestStreamPageMetadataWithFormDepthBoundsCallbacks(t *testing.T) {
	var buf bytes.Buffer
	buf.WriteString("%PDF-1.4\n")
	fm1Body := "BT /F1 12 Tf 10 90 Td (Level1) Tj ET\n/Fm2 Do"
	fm2Body := "BT /F1 12 Tf 10 40 Td (Caption) Tj ET"
	pageBody := "BT /F1 14 Tf 10 140 Td (Header) Tj ET\n/Fm1 Do"
	objs := []string{
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 200 200] /Resources << /Font << /F1 4 0 R >> /XObject << /Fm1 5 0 R >> >> /Contents 7 0 R >>",
		"<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>",
		fmt.Sprintf("<< /Type /XObject /Subtype /Form /BBox [0 0 200 200] /Resources << /Font << /F1 4 0 R >> /XObject << /Fm2 6 0 R >> >> /Length %d >>\nstream\n%s\nendstream", len(fm1Body), fm1Body),
		fmt.Sprintf("<< /Type /XObject /Subtype /Form /BBox [0 0 200 200] /Resources << /Font << /F1 4 0 R >> >> /Length %d >>\nstream\n%s\nendstream", len(fm2Body), fm2Body),
		fmt.Sprintf("<< /Length %d >>\nstream\n%s\nendstream", len(pageBody), pageBody),
	}
	offsets := make([]int, len(objs))
	for i, o := range objs {
		offsets[i] = buf.Len()
		fmt.Fprintf(&buf, "%d 0 obj\n%s\nendobj\n", i+1, o)
	}
	xr := buf.Len()
	fmt.Fprintf(&buf, "xref\n0 %d\n0000000000 65535 f \n", len(objs)+1)
	for _, off := range offsets {
		fmt.Fprintf(&buf, "%010d 00000 n \n", off)
	}
	fmt.Fprintf(&buf, "trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", len(objs)+1, xr)

	d, err := doc.Open(context.Background(), buf.Bytes(), native.StrictProfile())
	if err != nil {
		t.Fatalf("doc.Open: %v", err)
	}

	collect := func(maxDepth int) string {
		t.Helper()
		var sb strings.Builder
		_, serr := content.StreamPageMetadataWithFormDepth(context.Background(), d, 1, native.StrictProfile(), 0, maxDepth, func(_ string, _, _, _, _ float64, u string) error {
			sb.WriteString(u)
			return nil
		})
		if serr != nil {
			t.Fatalf("StreamPageMetadataWithFormDepth(maxDepth=%d): %v", maxDepth, serr)
		}
		return sb.String()
	}

	if got := collect(0); got != "Header" {
		t.Fatalf("maxFormDepth=0 text = %q, want %q", got, "Header")
	}
	if got := collect(1); got != "HeaderLevel1" {
		t.Fatalf("maxFormDepth=1 text = %q, want %q (second-level Caption must be skipped)", got, "HeaderLevel1")
	}
	if got := collect(2); got != "HeaderLevel1Caption" {
		t.Fatalf("maxFormDepth=2 text = %q, want %q", got, "HeaderLevel1Caption")
	}
	if got := collect(-1); got != "HeaderLevel1Caption" {
		t.Fatalf("maxFormDepth=-1 text = %q, want %q", got, "HeaderLevel1Caption")
	}
}

func TestImage64BitBPCRejectedBeforeIntTruncation(t *testing.T) {
	// (1<<32)+8 would truncate to 8 on 32-bit platforms if cast to int before checking bpc64 > 16.
	var buf bytes.Buffer
	buf.WriteString("%PDF-1.4\n")
	o1 := buf.Len()
	buf.WriteString("1 0 obj\n<< /Type /Catalog /Pages 2 0 R >>\nendobj\n")
	o2 := buf.Len()
	buf.WriteString("2 0 obj\n<< /Type /Pages /Kids [3 0 R] /Count 1 >>\nendobj\n")
	o3 := buf.Len()
	buf.WriteString("3 0 obj\n<< /Type /Page /Parent 2 0 R /MediaBox [0 0 100 100] /Resources << /XObject << /Im1 4 0 R >> >> /Contents 5 0 R >>\nendobj\n")
	o4 := buf.Len()
	buf.WriteString("4 0 obj\n<< /Type /XObject /Subtype /Image /Width 1 /Height 1 /ColorSpace /DeviceGray /BitsPerComponent 4294967304 /Length 1 >>\nstream\n\xff\nendstream\nendobj\n")
	o5 := buf.Len()
	buf.WriteString("5 0 obj\n<< /Length 8 >>\nstream\n/Im1 Do\n\nendstream\nendobj\n")
	xr := buf.Len()
	fmt.Fprintf(&buf, "xref\n0 6\n0000000000 65535 f \n%010d 00000 n \n%010d 00000 n \n%010d 00000 n \n%010d 00000 n \n%010d 00000 n \ntrailer\n<< /Size 6 /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", o1, o2, o3, o4, o5, xr)

	d, err := doc.Open(context.Background(), buf.Bytes(), native.StrictProfile())
	if err != nil {
		t.Fatalf("doc.Open: %v", err)
	}
	if _, err := content.InterpretPage(context.Background(), d, 1, native.StrictProfile()); err == nil {
		t.Fatal("expected /BitsPerComponent 4294967304 to be rejected")
	}
}

func FuzzContentInterpret(f *testing.F) {
	microDir := filepath.Join("..", "..", "conformance", "testdata", "micro")
	if entries, err := os.ReadDir(microDir); err == nil {
		for _, e := range entries {
			if filepath.Ext(e.Name()) == ".pdf" {
				if raw, rerr := os.ReadFile(filepath.Join(microDir, e.Name())); rerr == nil {
					f.Add(raw)
				}
			}
		}
	}

	f.Fuzz(func(t *testing.T, data []byte) {
		prof := native.StrictProfile()
		prof.Budget.MaxFileBytes = 1 << 20
		prof.Budget.MaxObjects = 2000
		prof.Budget.MaxPages = 16
		prof.Budget.MaxStreamBytes = 64 << 10
		prof.Budget.MaxInflatedBytes = 256 << 10
		prof.Budget.MaxDepth = 16
		prof.Budget.MaxOperators = 5000

		ctx := context.Background()
		d, err := doc.Open(ctx, data, prof)
		if err != nil || d == nil {
			return
		}
		_, _ = content.InterpretPage(ctx, d, 1, prof)
	})
}
