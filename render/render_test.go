// Copyright (c) 2026 Neomantra Corp
// SPDX-License-Identifier: MIT

package render_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"nimbleterminal.dev/ntpdf/native"
	"nimbleterminal.dev/ntpdf/render"
)

func TestRendererSelectionAndProvenance(t *testing.T) {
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

	// 1. Supported Stage-1 blank page in EngineAuto uses EngineNative directly.
	safeProf, _ := native.BuiltinProfile("safe")
	autoBlank, err := render.Open(render.EngineAuto, "01-blank.pdf", blank, safeProf)
	if err != nil {
		t.Fatalf("Open(auto, blank): %v", err)
	}
	defer autoBlank.Close()
	res, err := autoBlank.RenderPage(ctx, 1, render.Options{DPI: 72})
	if err != nil {
		t.Fatalf("RenderPage(auto, blank): %v", err)
	}
	if res.Engine != render.EngineNative {
		t.Fatalf("Engine = %q, want native", res.Engine)
	}

	// 2. Policy-denied feature declines in EngineNative, and falls back to
	// EnginePDFium in EngineAuto when AllowPDFiumFallback=true while recording Declined provenance.
	denyVec := native.StrictProfile()
	denyVec.DenyFeatures = []native.Feature{native.FeaturePathFill}
	natVec, err := render.Open(render.EngineNative, "11-vector-fills.pdf", vecFills, denyVec)
	if err != nil {
		t.Fatalf("Open(native, vec): %v", err)
	}
	defer natVec.Close()
	var dec *native.DeclinedError
	if _, err := natVec.RenderPage(ctx, 1, render.Options{DPI: 72}); !errors.As(err, &dec) {
		t.Fatalf("expected DeclinedError from EngineNative on denied feature, got %v", err)
	}

	safeDeny := safeProf
	safeDeny.DenyFeatures = []native.Feature{native.FeaturePathFill}
	autoVec, err := render.Open(render.EngineAuto, "11-vector-fills.pdf", vecFills, safeDeny)
	if err != nil {
		t.Fatalf("Open(auto, vec): %v", err)
	}
	defer autoVec.Close()
	fbRes, err := autoVec.RenderPage(ctx, 1, render.Options{DPI: 72})
	if err != nil {
		t.Fatalf("RenderPage(auto fallback): %v", err)
	}
	if fbRes.Engine != render.EnginePDFium || fbRes.Declined == nil {
		t.Fatalf("expected EnginePDFium with recorded Declined reason, got Engine=%q Declined=%v", fbRes.Engine, fbRes.Declined)
	}

	// 3. Active content (JS/XFA) under safe profile (RefuseActiveContent=true)
	// MUST NOT fall back to PDFium even though AllowPDFiumFallback=true!
	autoJS, err := render.Open(render.EngineAuto, "24-declined-js-xfa.pdf", jsXFA, safeProf)
	if err != nil {
		t.Fatalf("Open(auto, jsXFA): %v", err)
	}
	defer autoJS.Close()
	if _, err := autoJS.RenderPage(ctx, 1, render.Options{DPI: 72}); !errors.As(err, &dec) {
		t.Fatalf("expected RefuseActiveContent to block PDFium fallback on JS/XFA doc, got %v", err)
	}

	// 4. Broken xref declines cleanly under strict profile and renders natively
	// with recorded repair audit provenance under default profile (GateRepair open).
	brokenXRef, err := os.ReadFile(filepath.Join(microDir, "23-broken-xref.pdf"))
	if err != nil {
		t.Fatalf("read 23-broken-xref.pdf: %v", err)
	}
	strictBroken, err := render.Open(render.EngineNative, "23-broken-xref.pdf", brokenXRef, native.StrictProfile())
	if err != nil {
		t.Fatalf("Open(native, 23-broken-xref, strict): %v", err)
	}
	defer strictBroken.Close()
	if _, err := strictBroken.RenderPage(ctx, 1, render.Options{DPI: 72}); !errors.As(err, &dec) {
		t.Fatalf("expected StrictProfile RenderPage to decline 23-broken-xref.pdf, got %v", err)
	}
	defNoFB := native.DefaultProfile()
	defNoFB.AllowPDFiumFallback = false
	repairedDoc, err := render.Open(render.EngineAuto, "23-broken-xref.pdf", brokenXRef, defNoFB)
	if err != nil {
		t.Fatalf("Open(auto, 23-broken-xref, default): %v", err)
	}
	defer repairedDoc.Close()
	repRes, err := repairedDoc.RenderPage(ctx, 1, render.Options{DPI: 72})
	if err != nil {
		t.Fatalf("RenderPage(23-broken-xref, default): %v", err)
	}
	if repRes.Engine != render.EngineNative || len(repRes.Repairs) == 0 {
		t.Fatalf("expected EngineNative with non-empty Repairs on 23-broken-xref, got Engine=%q Repairs=%v", repRes.Engine, repRes.Repairs)
	}
}
