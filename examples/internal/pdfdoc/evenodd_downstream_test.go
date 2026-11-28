package pdfdoc_test

import (
	"image/color"
	"os"
	"path/filepath"
	"testing"

	"nimbleterminal.dev/ntpdf"
)

func TestDownstreamEvenOddFillWinding(t *testing.T) {
	// Verify that downstream modules importing nimbleterminal.dev/ntpdf without
	// any replace directives render even-odd (f*) holes accurately rather than
	// falling back to non-zero winding.
	fixture := filepath.Join("..", "..", "..", "conformance", "testdata", "micro", "11-vector-fills.pdf")
	data, err := os.ReadFile(fixture)
	if err != nil {
		t.Fatalf("read 11-vector-fills.pdf: %v", err)
	}

	r, err := ntpdf.DefaultRendererFactory()("11-vector-fills.pdf", data)
	if err != nil {
		t.Fatalf("open renderer: %v", err)
	}
	defer r.Close()

	img, err := r.RenderPage(1, 72)
	if err != nil {
		t.Fatalf("RenderPage(1, 72): %v", err)
	}

	// At 72 DPI (200x200), (70, 70) lies inside the [60..140]x[60..140] even-odd
	// cutout hole of the blue ring (and outside the [80..120]x[80..120] red center),
	// so it must expose the gray 0.92 backdrop (~235, 235, 235), not blue (38, 115, 209).
	got := color.RGBAModel.Convert(img.At(70, 70)).(color.RGBA)
	if got.R < 225 || got.G < 225 || got.B < 225 {
		t.Fatalf("pixel (70, 70) inside even-odd hole = RGBA(%d,%d,%d,%d), want gray ~(235,235,235,255)",
			got.R, got.G, got.B, got.A)
	}
}
