// Copyright (c) 2026 Neomantra Corp
// SPDX-License-Identifier: MIT

package render_test

import (
	"context"
	"errors"
	"image"
	"image/color"
	"os"
	"path/filepath"
	"testing"

	"nimbleterminal.dev/ntpdf/native"
	"nimbleterminal.dev/ntpdf/render"
)

func TestRendererProfilesAndProvenance(t *testing.T) {
	ctx := context.Background()
	microDir := filepath.Join("..", "conformance", "testdata", "micro")

	blank, err := os.ReadFile(filepath.Join(microDir, "01-blank.pdf"))
	if err != nil {
		t.Fatalf("read 01-blank.pdf: %v", err)
	}
	vecFills, err := os.ReadFile(filepath.Join(microDir, "11-vector-fills.pdf"))
	if err != nil {
		t.Fatalf("read 11-vector-fills.pdf: %v", err)
	}
	jsXFA, err := os.ReadFile(filepath.Join(microDir, "24-declined-js-xfa.pdf"))
	if err != nil {
		t.Fatalf("read 24-declined-js-xfa.pdf: %v", err)
	}

	// 1. Supported Stage-1 blank page renders cleanly in pure Go.
	safeProf, _ := native.BuiltinProfile("safe")
	docBlank, err := render.Open("01-blank.pdf", blank, safeProf)
	if err != nil {
		t.Fatalf("Open(blank): %v", err)
	}
	defer docBlank.Close()
	res, err := docBlank.RenderPage(ctx, 1, render.Options{DPI: 72})
	if err != nil || res.Image == nil {
		t.Fatalf("RenderPage(blank): img=%v err=%v", res.Image, err)
	}

	// 2. Policy-denied feature declines cleanly with structured Declined provenance.
	denyVec := native.StrictProfile()
	denyVec.DenyFeatures = []native.Feature{native.FeaturePathFill}
	natVec, err := render.Open("11-vector-fills.pdf", vecFills, denyVec)
	if err != nil {
		t.Fatalf("Open(vec): %v", err)
	}
	defer natVec.Close()
	var dec *native.DeclinedError
	decRes, err := natVec.RenderPage(ctx, 1, render.Options{DPI: 72})
	if !errors.As(err, &dec) || decRes.Declined == nil {
		t.Fatalf("expected DeclinedError with recorded Declined provenance, got res=%+v err=%v", decRes, err)
	}

	// 3. Active content (JS/XFA) under safe profile (RefuseActiveContent=true) is refused.
	docJS, err := render.Open("24-declined-js-xfa.pdf", jsXFA, safeProf)
	if err != nil {
		t.Fatalf("Open(jsXFA): %v", err)
	}
	defer docJS.Close()
	if _, err := docJS.RenderPage(ctx, 1, render.Options{DPI: 72}); !errors.As(err, &dec) {
		t.Fatalf("expected RefuseActiveContent to decline JS/XFA doc, got %v", err)
	}

	// 4. Broken xref declines cleanly under strict profile and renders natively
	// with recorded repair audit provenance under default profile (GateRepair open).
	brokenXRef, err := os.ReadFile(filepath.Join(microDir, "23-broken-xref.pdf"))
	if err != nil {
		t.Fatalf("read 23-broken-xref.pdf: %v", err)
	}
	strictBroken, err := render.Open("23-broken-xref.pdf", brokenXRef, native.StrictProfile())
	if err != nil {
		t.Fatalf("Open(23-broken-xref, strict): %v", err)
	}
	defer strictBroken.Close()
	if _, err := strictBroken.RenderPage(ctx, 1, render.Options{DPI: 72}); !errors.As(err, &dec) {
		t.Fatalf("expected StrictProfile RenderPage to decline 23-broken-xref.pdf, got %v", err)
	}

	repairedDoc, err := render.Open("23-broken-xref.pdf", brokenXRef, native.DefaultProfile())
	if err != nil {
		t.Fatalf("Open(23-broken-xref, default): %v", err)
	}
	defer repairedDoc.Close()
	repRes, err := repairedDoc.RenderPage(ctx, 1, render.Options{DPI: 72})
	if err != nil {
		t.Fatalf("RenderPage(23-broken-xref, default): %v", err)
	}
	if len(repRes.Repairs) == 0 {
		t.Fatalf("expected non-empty Repairs on 23-broken-xref, got Repairs=%v", repRes.Repairs)
	}
}

func TestRepeatedRenderDoesNotExhaustInflationBudget(t *testing.T) {
	ctx := context.Background()
	microDir := filepath.Join("..", "conformance", "testdata", "micro")
	lossless, err := os.ReadFile(filepath.Join(microDir, "04-filters-lossless.pdf"))
	if err != nil {
		t.Fatalf("read 04-filters-lossless.pdf: %v", err)
	}

	prof := native.StrictProfile()
	prof.Budget.MaxInflatedBytes = 1024

	doc, err := render.Open("04-filters-lossless.pdf", lossless, prof)
	if err != nil {
		t.Fatalf("Open(04-filters-lossless.pdf): %v", err)
	}
	defer doc.Close()

	// Re-rendering a valid page 50 times under a 1 KiB per-render inflation
	// budget must succeed every time instead of accumulating across renders.
	for i := 1; i <= 50; i++ {
		res, err := doc.RenderPage(ctx, 1, render.Options{DPI: 72})
		if err != nil || res.Image == nil {
			t.Fatalf("RenderPage iteration %d failed: img=%v err=%v", i, res.Image, err)
		}
	}
}

func TestCompositeOverBackgroundPremultipliedRGBA(t *testing.T) {
	src := image.NewRGBA(image.Rect(0, 0, 2, 1))
	// Go *image.RGBA stores premultiplied alpha: 50%-transparent pure red is (128, 0, 0, 128).
	src.SetRGBA(0, 0, color.RGBA{R: 128, G: 0, B: 0, A: 128})
	src.SetRGBA(1, 0, color.RGBA{R: 0, G: 0, B: 0, A: 0})

	got := render.CompositeOverBackground(src, color.RGBA{R: 255, G: 255, B: 255, A: 255})
	if p0 := got.RGBAAt(0, 0); p0 != (color.RGBA{R: 255, G: 127, B: 127, A: 255}) {
		t.Fatalf("half-transparent red over white = %v, want (255, 127, 127, 255)", p0)
	}
	if p1 := got.RGBAAt(1, 0); p1 != (color.RGBA{R: 255, G: 255, B: 255, A: 255}) {
		t.Fatalf("transparent pixel over white = %v, want (255, 255, 255, 255)", p1)
	}
}
