// Copyright (c) 2026 Neomantra Corp
// SPDX-License-Identifier: MIT

package render_test

import (
	"bytes"
	"compress/lzw"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"nimbleterminal.dev/ntmediabox"
	"nimbleterminal.dev/ntpdf"
	"nimbleterminal.dev/ntpdf/internal/workerwire"
	"nimbleterminal.dev/ntpdf/native"
	"nimbleterminal.dev/ntpdf/native/displaylist"
	"nimbleterminal.dev/ntpdf/native/doc"
	"nimbleterminal.dev/ntpdf/native/raster"
	"nimbleterminal.dev/ntpdf/render"
)

type staticMetaHandler struct {
	meta []byte
}

func (h staticMetaHandler) Handle(ntmediabox.RenderRequest) (ntmediabox.RenderResponse, error) {
	return ntmediabox.RenderResponse{Meta: h.meta, Pages: 1}, nil
}

func (staticMetaHandler) Close() error { return nil }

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
	if zeroProf.AllowsFeature(native.FeaturePathFill) {
		t.Fatal("expected zero native.Profile to have all gates closed")
	}
	if _, err := native.ParseProfile([]byte(`{"base":"locked","unknown-field":true}`)); err == nil {
		t.Fatal("expected ParseProfile to reject unknown JSON fields (fail-closed)")
	}
	if _, err := native.ParseProfile([]byte(`{"base":"default","allow-features":["javascript"]}`)); err == nil {
		t.Fatal("expected ParseProfile to reject permanently forbidden active content")
	}

	// 3. Monotonic IntersectProfiles: untrusted request cannot widen gates, AllowFeatures, or budgets
	locked, _ := native.BuiltinProfile("locked")
	hostileReq := native.DefaultProfile()
	hostileReq.RefuseActiveContent = false
	hostileReq.AllowFeatures = []native.Feature{native.FeatureJBIG2, native.FeatureBrokenXRef}
	hostileReq.Budget.MaxFileBytes = -1 // Attempt to disable cap
	hostileReq.Budget.MaxPages = 999_999

	inter := native.IntersectProfiles(locked, hostileReq)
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
	//    - Serving worker runs `locked` profile in pure Go.
	//    - Valid vector PDF renders cleanly over confined worker pipe.
	//    - Unknown wire metadata fields and active-content (JS/XFA) documents fail closed!
	microDir := filepath.Join("..", "conformance", "testdata", "micro")
	vecPDF, err := os.ReadFile(filepath.Join(microDir, "11-vector-fills.pdf"))
	if err != nil {
		t.Fatalf("read 11-vector-fills.pdf: %v", err)
	}
	jsXFA, err := os.ReadFile(filepath.Join(microDir, "24-declined-js-xfa.pdf"))
	if err != nil {
		t.Fatalf("read 24-declined-js-xfa.pdf: %v", err)
	}

	pipeStart := func(serving native.Profile) func(render.ConfinedWorkerConfig) (io.ReadWriteCloser, func() error, error) {
		return func(_ render.ConfinedWorkerConfig) (io.ReadWriteCloser, func() error, error) {
			c1, c2 := net.Pipe()
			done := make(chan struct{})
			go func() {
				defer close(done)
				defer c2.Close()
				_ = render.ServeWorker(c2, serving)
			}()
			return c1, func() error {
				_ = c1.Close()
				<-done
				return nil
			}, nil
		}
	}

	factory := render.WorkerRendererFactory(render.ConfinedWorkerConfig{
		Profile: hostileReq, // Even if client asks for DefaultProfile, serving `locked` clamps it!
		Start:   pipeStart(locked),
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

	// Unknown JSON fields in workerOpenMeta (such as a rogue "engine" field) fail closed.
	c1, c2 := net.Pipe()
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer c2.Close()
		_ = render.ServeWorker(c2, locked)
	}()
	rawClient := ntmediabox.NewRenderClient(c1)
	if _, err := rawClient.Do(ctx, ntmediabox.RenderRequest{
		Kind:      "pdf-open",
		Name:      "11-vector-fills.pdf",
		Meta:      []byte(`{"engine":"external","profile":{}}`),
		Data:      vecPDF,
		MaxPixels: 4096,
	}); err == nil {
		t.Fatal("expected worker open metadata decoder to reject unknown field")
	}
	_ = rawClient.Close()
	_ = c1.Close()
	<-done

	// Active-content PDF (JS/XFA) is blocked upfront on a safe worker
	safeProf, _ := native.BuiltinProfile("safe")
	safeWorker := render.WorkerRendererFactory(render.ConfinedWorkerConfig{
		Profile: safeProf,
		Start:   pipeStart(safeProf),
	})
	if _, err := safeWorker("24-declined-js-xfa.pdf", jsXFA); err == nil {
		t.Fatal("expected confined safe worker to block JS/XFA active content upfront")
	}

	// 6. Widget isolation contract for render.WorkerRendererFactory:
	//    (a) On success, ntpdf.Model consumes worker-supplied PageMeta without
	//        parsing bytes in the host process (proven by feeding opaque non-PDF
	//        bytes that would fail host parsing if touched).
	mockMeta, err := workerwire.EncodePages([]workerwire.PageMeta{
		{Box: [4]float64{0, 0, 720, 405}, Images: 2},
	}, workerwire.Limits{MaxPages: 10})
	if err != nil {
		t.Fatalf("EncodePages: %v", err)
	}
	mockWorkerFactory := render.WorkerRendererFactory(render.ConfinedWorkerConfig{
		Profile: safeProf,
		Start: func(_ render.ConfinedWorkerConfig) (io.ReadWriteCloser, func() error, error) {
			c1, c2 := net.Pipe()
			done := make(chan struct{})
			go func() {
				defer close(done)
				defer c2.Close()
				_ = ntmediabox.ServeRender(c2, staticMetaHandler{meta: mockMeta})
			}()
			return c1, func() error {
				_ = c1.Close()
				<-done
				return nil
			}, nil
		},
	})
	mOK := ntpdf.NewWithConfig(ntpdf.Config{
		Cols:            80,
		Rows:            24,
		RendererFactory: mockWorkerFactory,
	})
	defer mOK.Close()
	loadMsg := mOK.SetPDFData("opaque.bin", []byte("not-a-pdf-host-must-not-parse"))()
	mOK, _ = mOK.Update(loadMsg)
	if mOK.Err() != nil {
		t.Fatalf("expected confined widget load to use worker metadata without host parsing, got err=%v", mOK.Err())
	}
	if wPts, hPts, ok := mOK.PagePointSize(1); !ok || wPts != 720 || hPts != 405 {
		t.Fatalf("PagePointSize(1) = (%v, %v, %v), want (720, 405, true)", wPts, hPts, ok)
	}
	if got := mOK.PageImageCount(1); got != 2 {
		t.Fatalf("PageImageCount(1) = %d, want 2", got)
	}

	//    (b) On worker failure (startup or policy refusal), ntpdf.Model fails closed
	//        with an error and zero pages instead of falling back to local parsing,
	//        even when given a valid PDF that local parsing would succeed on.
	mFail := ntpdf.NewWithConfig(ntpdf.Config{
		Cols:            80,
		Rows:            24,
		RendererFactory: safeWorker,
	})
	defer mFail.Close()
	failMsg := mFail.SetPDFData("24-declined-js-xfa.pdf", jsXFA)()
	mFail, _ = mFail.Update(failMsg)
	if mFail.Err() == nil {
		t.Fatal("expected confined load failure to surface error on Model")
	}
	if mFail.NumPages() != 0 {
		t.Fatalf("expected confined load failure to prevent host fallback, got NumPages=%d", mFail.NumPages())
	}

	//    (c) Fallback worker metadata (e.g. LZW-compressed page where pdfdoc
	//        declines) preserves positioned text runs and MediaBox PagePointSize.
	var lzwStream bytes.Buffer
	lw := lzw.NewWriter(&lzwStream, lzw.MSB, 8)
	_, _ = lw.Write([]byte("BT /F1 12 Tf 20 100 Td (Worker metadata.) Tj ET"))
	_ = lw.Close()
	lzwPDF := buildSinglePageStreamPDF(
		"[0 0 200 200]",
		"[25 25 175 175]",
		"/Filter /LZWDecode /DecodeParms << /EarlyChange 0 >>",
		lzwStream.Bytes(),
	)
	defProf := native.DefaultProfile()
	defWorker := render.WorkerRendererFactory(render.ConfinedWorkerConfig{
		Profile: defProf,
		Start:   pipeStart(defProf),
	})
	mLZW := ntpdf.NewWithConfig(ntpdf.Config{
		Cols:            80,
		Rows:            24,
		RendererFactory: defWorker,
	})
	defer mLZW.Close()
	lzwMsg := mLZW.SetPDFData("lzw-meta.pdf", lzwPDF)()
	mLZW, _ = mLZW.Update(lzwMsg)
	if mLZW.Err() != nil {
		t.Fatalf("SetPDFData(lzw-meta.pdf): %v", mLZW.Err())
	}
	if wPts, hPts, ok := mLZW.PagePointSize(1); !ok || wPts != 200 || hPts != 200 {
		t.Fatalf("LZW PagePointSize(1) = (%v, %v, %v), want MediaBox (200, 200, true)", wPts, hPts, ok)
	}
	if tv := mLZW.TextView(80, 24); !strings.Contains(tv, "Worker metadata.") {
		t.Fatalf("expected LZW confined worker TextView to contain 'Worker metadata.', got:\n%s", tv)
	}

	//    (d) Worker-backed widget enforces Config.Limits.MaxImagesPerPage when
	//        importing validated worker metadata.
	ccittSMask, err := os.ReadFile(filepath.Join(microDir, "28-image-ccitt-smask.pdf"))
	if err != nil {
		t.Fatalf("read 28-image-ccitt-smask.pdf: %v", err)
	}
	strictProf := native.StrictProfile()
	strictWorker := render.WorkerRendererFactory(render.ConfinedWorkerConfig{
		Profile: strictProf,
		Start:   pipeStart(strictProf),
	})
	mImgLim := ntpdf.NewWithConfig(ntpdf.Config{
		Cols:            80,
		Rows:            24,
		Limits:          ntpdf.Limits{MaxImagesPerPage: 1},
		RendererFactory: strictWorker,
	})
	defer mImgLim.Close()
	imgMsg := mImgLim.SetPDFData("28-image-ccitt-smask.pdf", ccittSMask)()
	mImgLim, _ = mImgLim.Update(imgMsg)
	if mImgLim.Err() != nil {
		t.Fatalf("SetPDFData(28-image-ccitt-smask.pdf): %v", mImgLim.Err())
	}
	if got := mImgLim.PageImageCount(1); got != 1 {
		t.Fatalf("PageImageCount(1) with MaxImagesPerPage=1 = %d, want 1", got)
	}
	if tv := mImgLim.TextView(80, 24); !strings.Contains(tv, "image 1") || strings.Contains(tv, "image 2") {
		t.Fatalf("expected single image placeholder under MaxImagesPerPage=1, got:\n%s", tv)
	}

	//    (e) Predefined CJK CMap fixture (37-text-cjk-predefined-cmap.pdf) renders
	//        "CJKＡＢ" in worker-backed widget TextMode via native CMap extraction.
	cjkPDF, err := os.ReadFile(filepath.Join(microDir, "37-text-cjk-predefined-cmap.pdf"))
	if err != nil {
		t.Fatalf("read 37-text-cjk-predefined-cmap.pdf: %v", err)
	}
	mCJK := ntpdf.NewWithConfig(ntpdf.Config{
		Cols:            80,
		Rows:            24,
		RendererFactory: strictWorker,
	})
	defer mCJK.Close()
	cjkMsg := mCJK.SetPDFData("37-text-cjk-predefined-cmap.pdf", cjkPDF)()
	mCJK, _ = mCJK.Update(cjkMsg)
	if mCJK.Err() != nil {
		t.Fatalf("SetPDFData(37-text-cjk-predefined-cmap.pdf): %v", mCJK.Err())
	}
	if tv := mCJK.TextView(80, 24); !strings.Contains(tv, "CJKＡＢ") {
		t.Fatalf("expected worker TextView to contain 'CJKＡＢ', got:\n%s", tv)
	}

	//    (f) Type 3 glyph whose CharProc paints 'X' for logical character 'A'
	//        emits only 'A' in worker TextMode (matching native extraction).
	t3PDF := buildType3PaintingXForAPDF()
	mT3 := ntpdf.NewWithConfig(ntpdf.Config{
		Cols:            80,
		Rows:            24,
		RendererFactory: strictWorker,
	})
	defer mT3.Close()
	t3Msg := mT3.SetPDFData("type3-glyph.pdf", t3PDF)()
	mT3, _ = mT3.Update(t3Msg)
	if mT3.Err() != nil {
		t.Fatalf("SetPDFData(type3-glyph.pdf): %v", mT3.Err())
	}
	t3View := mT3.TextView(80, 24)
	if !strings.Contains(t3View, "A") || strings.Contains(t3View, "X") {
		t.Fatalf("expected Type 3 worker TextView to contain 'A' without inner CharProc 'X', got:\n%s", t3View)
	}

	//    (g) Document-wide worker text-run and byte budgets are enforced
	//        incrementally as pages are collected and propagated immediately.
	runBombPDF := buildSharedPageTextBombPDF(25, 5000) // 25 * 5,000 = 125,000 runs (> MaxRuns / MaxMetadataBytes)
	if _, err := strictWorker("run-bomb.pdf", runBombPDF); err == nil ||
		(!strings.Contains(err.Error(), "text run budget exceeded") && !strings.Contains(err.Error(), "metadata byte budget exceeded")) {
		t.Fatalf("expected confined worker to fail on incremental document metadata budget, got %v", err)
	}
	// Short integer coordinates stay under 8 MiB so the 100,000-run cap triggers first.
	enc, err := workerwire.NewEncoder(25, workerwire.Limits{MaxPages: 100})
	if err != nil {
		t.Fatalf("NewEncoder: %v", err)
	}
	hitRunCap := false
	for p := 0; p < 25; p++ {
		dl := displaylist.Page{
			PageNum:  p + 1,
			MediaBox: displaylist.Rect{X0: 0, Y0: 0, X1: 100, Y1: 100},
			Items: []displaylist.Item{{
				Kind: displaylist.ItemGlyphRun,
				Glyphs: &displaylist.GlyphRun{
					FontSize: 8,
					Glyphs:   makeTestGlyphs(5000),
				},
			}},
		}
		runs, imgs, rerr := workerwire.ExtractDisplayListMeta(dl, enc.RemainingRuns())
		if rerr != nil {
			if !strings.Contains(rerr.Error(), "text run budget exceeded") {
				t.Fatalf("unexpected ExtractDisplayListMeta error: %v", rerr)
			}
			hitRunCap = true
			break
		}
		if err := enc.AddPage(workerwire.PageMeta{Box: [4]float64{0, 0, 100, 100}, Runs: runs, Images: imgs}); err != nil {
			t.Fatalf("AddPage(%d): %v", p+1, err)
		}
	}
	if !hitRunCap {
		t.Fatal("expected incremental RemainingRuns allowance to reject page 21 before page 25")
	}

	//    (h) Single-page per-run JSON streaming rejects oversized metadata mid-page
	//        before allocating a full-page JSON buffer (200 * 60 KiB = 12 MiB > 8 MiB,
	//        while satisfying MaxRuns=100,000 and <=64 KiB per string).
	singleEnc, err := workerwire.NewEncoder(1, workerwire.Limits{MaxPages: 1})
	if err != nil {
		t.Fatalf("NewEncoder(1): %v", err)
	}
	bigGlyph := strings.Repeat("W", 60<<10)
	bigGlyphs := make([]displaylist.PlacedGlyph, 200)
	for i := range bigGlyphs {
		bigGlyphs[i] = displaylist.PlacedGlyph{
			Unicode: bigGlyph,
			Origin:  displaylist.Point{X: 1, Y: 1},
			Advance: displaylist.Point{X: 1, Y: 0},
		}
	}
	bigDL := displaylist.Page{
		PageNum:  1,
		MediaBox: displaylist.Rect{X0: 0, Y0: 0, X1: 100, Y1: 100},
		Items: []displaylist.Item{{
			Kind: displaylist.ItemGlyphRun,
			Glyphs: &displaylist.GlyphRun{
				FontSize: 10,
				Glyphs:   bigGlyphs,
			},
		}},
	}
	if err := workerwire.StreamDisplayListPageMeta(bigDL, [4]float64{0, 0, 100, 100}, 10, singleEnc); err == nil || !strings.Contains(err.Error(), "metadata byte budget exceeded") {
		t.Fatalf("expected single-page per-run byte budget rejection, got %v", err)
	}

	//    (i) A declined drawing operation (path-fill disabled) does not erase
	//        readable page text in the worker when text is permitted, and
	//        surfaces the page error when text itself is disabled or corrupt.
	fillAndTextPDF := buildSinglePageStreamPDF(
		"[0 0 200 200]",
		"[0 0 200 200]",
		"",
		[]byte("0 0 50 50 re f BT /F1 12 Tf 20 100 Td (Worker metadata) Tj ET"),
	)
	noFillProf := native.StrictProfile()
	noFillProf.DenyFeatures = []native.Feature{native.FeaturePathFill}
	noFillWorker := render.WorkerRendererFactory(render.ConfinedWorkerConfig{
		Profile: noFillProf,
		Start:   pipeStart(noFillProf),
	})
	mNoFill := ntpdf.NewWithConfig(ntpdf.Config{
		Cols:            80,
		Rows:            24,
		RendererFactory: noFillWorker,
	})
	defer mNoFill.Close()
	nfMsg := mNoFill.SetPDFData("no-fill-text.pdf", fillAndTextPDF)()
	mNoFill, _ = mNoFill.Update(nfMsg)
	if mNoFill.Err() != nil {
		t.Fatalf("expected worker load with path-fill disabled to preserve text, got err=%v", mNoFill.Err())
	}
	if tv := mNoFill.TextView(80, 24); !strings.Contains(tv, "Worker metadata") {
		t.Fatalf("expected TextView to contain 'Worker metadata' when path-fill is disabled, got:\n%s", tv)
	}

	noTextProf := native.StrictProfile()
	noTextProf.DenyFeatures = []native.Feature{native.FeaturePathFill, native.FeatureText}
	noTextWorker := render.WorkerRendererFactory(render.ConfinedWorkerConfig{
		Profile: noTextProf,
		Start:   pipeStart(noTextProf),
	})
	if _, err := noTextWorker("no-text.pdf", fillAndTextPDF); err == nil {
		t.Fatal("expected worker to surface page error when text extraction is also disallowed")
	}

	//    (j) Disabling path-stroke still allows opening readable stroked text (1 Tr)
	//        in the worker while declining rasterization.
	strokedTextPDF := buildSinglePageStreamPDF(
		"[0 0 200 200]",
		"[0 0 200 200]",
		"",
		[]byte("BT /F1 12 Tf 1 Tr 20 100 Td (Stroked worker text) Tj ET"),
	)
	noStrokeProf := native.StrictProfile()
	noStrokeProf.DenyFeatures = []native.Feature{native.FeaturePathStroke}
	noStrokeWorker := render.WorkerRendererFactory(render.ConfinedWorkerConfig{
		Profile: noStrokeProf,
		Start:   pipeStart(noStrokeProf),
	})
	mNoStroke := ntpdf.NewWithConfig(ntpdf.Config{
		Cols:            80,
		Rows:            24,
		RendererFactory: noStrokeWorker,
	})
	defer mNoStroke.Close()
	nsMsg := mNoStroke.SetPDFData("stroked-text.pdf", strokedTextPDF)()
	mNoStroke, _ = mNoStroke.Update(nsMsg)
	if mNoStroke.Err() != nil {
		t.Fatalf("expected worker load with path-stroke disabled to retain 1 Tr text, got err=%v", mNoStroke.Err())
	}
	if tv := mNoStroke.TextView(80, 24); !strings.Contains(tv, "Stroked worker text") {
		t.Fatalf("expected TextView to contain 'Stroked worker text', got:\n%s", tv)
	}

	//    (k) Single-page PDF exceeding 100,000 glyphs aborts during glyph decoding
	//        before constructing a full-page display list.
	singlePageBomb := buildSharedPageTextBombPDF(1, 105_000)
	if _, err := strictWorker("single-page-bomb.pdf", singlePageBomb); err == nil ||
		(!strings.Contains(err.Error(), "text run budget exceeded") && !strings.Contains(err.Error(), "metadata byte budget exceeded")) {
		t.Fatalf("expected single-page glyph-decode budget rejection, got %v", err)
	}
}

func buildSinglePageStreamPDF(mediaBox, cropBox, extraStreamDict string, streamRaw []byte) []byte {
	var buf bytes.Buffer
	buf.WriteString("%PDF-1.4\n")
	var offs [5]int
	offs[1] = buf.Len()
	buf.WriteString("1 0 obj\n<< /Type /Catalog /Pages 2 0 R >>\nendobj\n")
	offs[2] = buf.Len()
	buf.WriteString("2 0 obj\n<< /Type /Pages /Kids [3 0 R] /Count 1 >>\nendobj\n")
	offs[3] = buf.Len()
	fmt.Fprintf(&buf, "3 0 obj\n<< /Type /Page /Parent 2 0 R /MediaBox %s /CropBox %s /Resources << /Font << /F1 << /Type /Font /Subtype /Type1 /BaseFont /Helvetica >> >> >> /Contents 4 0 R >>\nendobj\n", mediaBox, cropBox)
	offs[4] = buf.Len()
	fmt.Fprintf(&buf, "4 0 obj\n<< /Length %d %s >>\nstream\n", len(streamRaw), extraStreamDict)
	buf.Write(streamRaw)
	buf.WriteString("\nendstream\nendobj\n")
	xrefOff := buf.Len()
	buf.WriteString("xref\n0 5\n0000000000 65535 f \n")
	for i := 1; i <= 4; i++ {
		fmt.Fprintf(&buf, "%010d 00000 n \n", offs[i])
	}
	fmt.Fprintf(&buf, "trailer\n<< /Size 5 /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", xrefOff)
	return buf.Bytes()
}

func buildType3PaintingXForAPDF() []byte {
	charProc := []byte("500 0 d0 BT /InnerF 800 Tf 0 0 Td (X) Tj ET")
	pageStream := []byte("BT /T3 24 Tf 30 100 Td (A) Tj ET")

	var buf bytes.Buffer
	buf.WriteString("%PDF-1.4\n")
	var offs [7]int
	offs[1] = buf.Len()
	buf.WriteString("1 0 obj\n<< /Type /Catalog /Pages 2 0 R >>\nendobj\n")
	offs[2] = buf.Len()
	buf.WriteString("2 0 obj\n<< /Type /Pages /Kids [3 0 R] /Count 1 >>\nendobj\n")
	offs[3] = buf.Len()
	buf.WriteString("3 0 obj\n<< /Type /Page /Parent 2 0 R /MediaBox [0 0 200 200] /Resources << /Font << /T3 4 0 R >> >> /Contents 6 0 R >>\nendobj\n")
	offs[4] = buf.Len()
	buf.WriteString("4 0 obj\n<< /Type /Font /Subtype /Type3 /FontBBox [0 0 1000 1000] /FontMatrix [0.001 0 0 0.001 0 0] /CharProcs << /A 5 0 R >> /Encoding << /Type /Encoding /Differences [65 /A] >> /FirstChar 65 /LastChar 65 /Widths [500] /Resources << /Font << /InnerF << /Type /Font /Subtype /Type1 /BaseFont /Helvetica >> >> >> >>\nendobj\n")
	offs[5] = buf.Len()
	fmt.Fprintf(&buf, "5 0 obj\n<< /Length %d >>\nstream\n", len(charProc))
	buf.Write(charProc)
	buf.WriteString("\nendstream\nendobj\n")
	offs[6] = buf.Len()
	fmt.Fprintf(&buf, "6 0 obj\n<< /Length %d >>\nstream\n", len(pageStream))
	buf.Write(pageStream)
	buf.WriteString("\nendstream\nendobj\n")

	xrefOff := buf.Len()
	buf.WriteString("xref\n0 7\n0000000000 65535 f \n")
	for i := 1; i <= 6; i++ {
		fmt.Fprintf(&buf, "%010d 00000 n \n", offs[i])
	}
	fmt.Fprintf(&buf, "trailer\n<< /Size 7 /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", xrefOff)
	return buf.Bytes()
}

func buildSharedPageTextBombPDF(pages, glyphsPerPage int) []byte {
	var cs bytes.Buffer
	cs.WriteString("BT /F1 8 Tf 10 700 Td (")
	for i := 0; i < glyphsPerPage; i++ {
		cs.WriteByte('A')
	}
	cs.WriteString(") Tj ET")
	streamRaw := cs.Bytes()

	var buf bytes.Buffer
	buf.WriteString("%PDF-1.4\n")
	totalObjs := 3 + pages
	offs := make([]int, totalObjs+1)
	offs[1] = buf.Len()
	buf.WriteString("1 0 obj\n<< /Type /Catalog /Pages 2 0 R >>\nendobj\n")

	var kids strings.Builder
	for i := 0; i < pages; i++ {
		if i > 0 {
			kids.WriteByte(' ')
		}
		fmt.Fprintf(&kids, "%d 0 R", 4+i)
	}
	offs[2] = buf.Len()
	fmt.Fprintf(&buf, "2 0 obj\n<< /Type /Pages /Kids [%s] /Count %d >>\nendobj\n", kids.String(), pages)

	offs[3] = buf.Len()
	fmt.Fprintf(&buf, "3 0 obj\n<< /Length %d >>\nstream\n", len(streamRaw))
	buf.Write(streamRaw)
	buf.WriteString("\nendstream\nendobj\n")

	for i := 0; i < pages; i++ {
		objID := 4 + i
		offs[objID] = buf.Len()
		fmt.Fprintf(&buf, "%d 0 obj\n<< /Type /Page /Parent 2 0 R /MediaBox [0 0 612 792] /Resources << /Font << /F1 << /Type /Font /Subtype /Type1 /BaseFont /Helvetica >> >> >> /Contents 3 0 R >>\nendobj\n", objID)
	}

	xrefOff := buf.Len()
	fmt.Fprintf(&buf, "xref\n0 %d\n0000000000 65535 f \n", totalObjs+1)
	for i := 1; i <= totalObjs; i++ {
		fmt.Fprintf(&buf, "%010d 00000 n \n", offs[i])
	}
	fmt.Fprintf(&buf, "trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", totalObjs+1, xrefOff)
	return buf.Bytes()
}

func makeTestGlyphs(n int) []displaylist.PlacedGlyph {
	out := make([]displaylist.PlacedGlyph, n)
	for i := range out {
		out[i] = displaylist.PlacedGlyph{
			Unicode: "A",
			Origin:  displaylist.Point{X: 1, Y: 1},
			Advance: displaylist.Point{X: 1, Y: 0},
		}
	}
	return out
}

func TestValidateAndCountPagesHonorsCancelledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	pdfBytes := buildSharedPageTextBombPDF(1, 4)
	if _, err := render.ValidateAndCountPages(ctx, pdfBytes, native.StrictProfile()); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled from ValidateAndCountPages, got %v", err)
	}

	// Non-nil context.Background() must still apply prof.Budget.Timeout so the
	// earlier deadline wins.
	tightProf := native.StrictProfile()
	tightProf.Budget.Timeout = time.Nanosecond
	if _, err := render.ValidateAndCountPages(context.Background(), pdfBytes, tightProf); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected context.DeadlineExceeded from 1ns profile timeout with context.Background(), got %v", err)
	}
}

func FuzzConfinedWorkerOpenMeta(f *testing.F) {
	validMeta, _ := json.Marshal(map[string]any{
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
			_ = render.ServeWorker(c2, locked)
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
