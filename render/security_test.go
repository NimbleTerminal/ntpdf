// Copyright (c) 2026 Neomantra Corp
// SPDX-License-Identifier: MIT

package render_test

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"nimbleterminal.dev/ntmediabox"
	"nimbleterminal.dev/ntpdf/native"
	"nimbleterminal.dev/ntpdf/native/displaylist"
	"nimbleterminal.dev/ntpdf/native/doc"
	"nimbleterminal.dev/ntpdf/native/raster"
	"nimbleterminal.dev/ntpdf/render"
)

func TestSecurityPerimeterControls(t *testing.T) {
	ctx := context.Background()

	// 1. Astronomical page MediaBox & integer overflow bounds fail closed without OOM/panic
	hugeDL := displaylist.Page{
		PageNum:  1,
		MediaBox: displaylist.Rect{X0: 0, Y0: 0, X1: 1e30, Y1: 1e30},
		CropBox:  displaylist.Rect{X0: 0, Y0: 0, X1: 1e30, Y1: 1e30},
	}
	if _, err := raster.RenderPage(ctx, hugeDL, 300, render.Options{}.Background, native.StrictProfile().Budget); err == nil {
		t.Fatal("expected astronomical MediaBox to fail closed in raster.RenderPage")
	}

	// 2. Closed-by-default zero Profile and DisallowUnknownFields on ParseProfile
	var zeroProf native.Profile
	if zeroProf.AllowsFeature(native.FeaturePathFill) || zeroProf.AllowPDFiumFallback {
		t.Fatal("expected zero native.Profile to have all gates and fallback closed")
	}
	if _, err := native.ParseProfile([]byte(`{"base":"locked","unknown-field":true}`)); err == nil {
		t.Fatal("expected ParseProfile to reject unknown JSON fields (fail-closed)")
	}
	if _, err := native.ParseProfile([]byte(`{"base":"default","allow-features":["javascript"]}`)); err == nil {
		t.Fatal("expected ParseProfile to reject permanently forbidden active content")
	}

	// 3. Monotonic IntersectProfiles: untrusted request cannot widen gates, AllowFeatures, fallback, or budgets
	locked, _ := native.BuiltinProfile("locked")
	hostileReq := native.DefaultProfile()
	hostileReq.AllowPDFiumFallback = true
	hostileReq.RefuseActiveContent = false
	hostileReq.AllowFeatures = []native.Feature{native.FeatureJBIG2, native.FeatureBrokenXRef}
	hostileReq.Budget.MaxFileBytes = -1 // Attempt to disable cap
	hostileReq.Budget.MaxPages = 999_999

	inter := native.IntersectProfiles(locked, hostileReq)
	if inter.AllowPDFiumFallback {
		t.Fatal("IntersectProfiles allowed hostile request to enable AllowPDFiumFallback")
	}
	if !inter.RefuseActiveContent {
		t.Fatal("IntersectProfiles allowed hostile request to clear RefuseActiveContent")
	}
	if inter.AllowsFeature(native.FeatureJBIG2) || inter.AllowsFeature(native.FeatureBrokenXRef) {
		t.Fatal("IntersectProfiles allowed hostile request to widen closed gates via AllowFeatures")
	}
	if inter.Budget.MaxFileBytes != locked.Budget.MaxFileBytes || inter.Budget.MaxPages != locked.Budget.MaxPages {
		t.Fatalf("IntersectProfiles failed to preserve tighter serving budget: got %+v, want %+v", inter.Budget, locked.Budget)
	}

	// 4. Terminal escape & Trojan-Source Bidi sanitization on doc.Structure.Sanitized()
	dirty := doc.Structure{
		Version:   "1.7\x1b]0;pwned\x07",
		PageCount: 1,
		Info: doc.Metadata{
			Title: "Invoice \u202eFDP.exe\x1b[31m",
		},
		Outlines: []doc.OutlineItem{{
			Title: "Chapter\n1\x00",
			Dest:  doc.Dest{Kind: doc.DestURI, URI: "https://example.com/\x1b[2J"},
		}},
	}
	clean := dirty.Sanitized()
	if strings.ContainsAny(clean.Info.Title, "\x1b\u202e") || strings.Contains(clean.Version, "\x1b") || strings.Contains(clean.Outlines[0].Dest.URI, "\x1b") {
		t.Fatalf("Structure.Sanitized() left terminal control/bidi runes: %+v", clean)
	}

	// 5. Confined worker wire perimeter:
	//    - Serving worker runs `locked` profile with only EngineNative allowed.
	//    - Valid vector PDF renders cleanly over confined worker pipe.
	//    - Hostile client requesting EnginePDFium or JS/XFA document is refused!
	microDir := filepath.Join("..", "conformance", "testdata", "micro")
	vecPDF, err := os.ReadFile(filepath.Join(microDir, "11-vector-fills.pdf"))
	if err != nil {
		t.Fatalf("read 11-vector-fills.pdf: %v", err)
	}
	jsXFA, err := os.ReadFile(filepath.Join(microDir, "24-declined-js-xfa.pdf"))
	if err != nil {
		t.Fatalf("read 24-declined-js-xfa.pdf: %v", err)
	}

	pipeStart := func(allowed []render.Engine, serving native.Profile) func(render.ConfinedWorkerConfig) (io.ReadWriteCloser, func() error, error) {
		return func(_ render.ConfinedWorkerConfig) (io.ReadWriteCloser, func() error, error) {
			c1, c2 := net.Pipe()
			done := make(chan struct{})
			go func() {
				defer close(done)
				defer c2.Close()
				_ = render.ServeWorker(c2, allowed, serving)
			}()
			return c1, func() error {
				_ = c1.Close()
				<-done
				return nil
			}, nil
		}
	}

	factory := render.WorkerRendererFactory(render.ConfinedWorkerConfig{
		Engine:  render.EngineNative,
		Profile: hostileReq, // Even if client asks for DefaultProfile, serving `locked` clamps it!
		Start:   pipeStart([]render.Engine{render.EngineNative}, locked),
	})
	wr, err := factory("11-vector-fills.pdf", vecPDF)
	if err != nil {
		t.Fatalf("WorkerRendererFactory valid PDF: %v", err)
	}
	img, err := wr.RenderPage(1, 72)
	if err != nil || img == nil {
		t.Fatalf("WorkerRendererFactory RenderPage: img=%v err=%v", img, err)
	}
	_ = wr.Close()

	// Requesting EnginePDFium against a native-only worker policy fails closed
	pdfiumAttempt := render.WorkerRendererFactory(render.ConfinedWorkerConfig{
		Engine:  render.EnginePDFium,
		Profile: hostileReq,
		Start:   pipeStart([]render.Engine{render.EngineNative}, locked),
	})
	if _, err := pdfiumAttempt("11-vector-fills.pdf", vecPDF); err == nil {
		t.Fatal("expected worker policy to reject disallowed EnginePDFium request")
	}

	// Active-content PDF (JS/XFA) is blocked upfront even on an EngineAuto + safe worker
	safeProf, _ := native.BuiltinProfile("safe")
	safeWorker := render.WorkerRendererFactory(render.ConfinedWorkerConfig{
		Engine:  render.EngineAuto,
		Profile: safeProf,
		Start:   pipeStart([]render.Engine{render.EngineAuto, render.EngineNative}, safeProf),
	})
	if _, err := safeWorker("24-declined-js-xfa.pdf", jsXFA); err == nil {
		t.Fatal("expected confined safe worker to block JS/XFA active content before PDFium")
	}
}

func FuzzConfinedWorkerOpenMeta(f *testing.F) {
	validMeta, _ := json.Marshal(map[string]any{
		"engine":  "native",
		"profile": native.StrictProfile(),
	})
	f.Add(validMeta, []byte("%PDF-1.4\n%%EOF\n"))
	f.Add([]byte(`{"unknown":1}`), []byte("%PDF-1.4\n"))

	locked, _ := native.BuiltinProfile("locked")
	locked.Budget.MaxFileBytes = 64 << 10
	locked.Budget.MaxStreamBytes = 32 << 10
	locked.Budget.MaxInflatedBytes = 64 << 10

	f.Fuzz(func(t *testing.T, meta, pdfData []byte) {
		if len(meta) > 16<<10 || len(pdfData) > 64<<10 {
			return
		}
		c1, c2 := net.Pipe()
		done := make(chan struct{})
		go func() {
			defer close(done)
			defer c2.Close()
			_ = render.ServeWorker(c2, []render.Engine{render.EngineNative}, locked)
		}()
		client := ntmediabox.NewRenderClient(c1)
		_, _ = client.Do(context.Background(), ntmediabox.RenderRequest{
			Kind:      "pdf-open",
			Name:      "fuzz.pdf",
			Meta:      meta,
			Data:      pdfData,
			MaxPixels: 4096,
		})
		_ = client.Close()
		_ = c1.Close()
		<-done
	})
}
