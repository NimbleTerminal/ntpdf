// Copyright (c) 2026 Neomantra Corp
// SPDX-License-Identifier: MIT

// native_renderer.go: pure-Go PDF page renderer for all build targets
// (Linux, macOS, Windows, GOOS=js GOARCH=wasm, and GOOS=wasip1 GOARCH=wasm).
// Zero CGO, zero WebAssembly sub-runtimes, and zero external JS shims.

package ntpdf

import (
	"context"
	"errors"
	"fmt"
	"image"
	"image/color"
	"math"
	"sync"
	"time"

	"nimbleterminal.dev/ntpdf/native"
	"nimbleterminal.dev/ntpdf/native/content"
	"nimbleterminal.dev/ntpdf/native/doc"
	"nimbleterminal.dev/ntpdf/native/inventory"
	"nimbleterminal.dev/ntpdf/native/raster"
)

// nativeDocRenderer holds a parsed pure-Go PDF document and serializes
// RenderPageContext and Close across goroutines.
type nativeDocRenderer struct {
	pages           []pdfPage
	lazyPages       *lazyDocPages
	mu              sync.Mutex
	profile         native.Profile
	doc             *doc.Document
	scanner         *inventory.PageScanner
	maxRenderPixels int
	closed          bool
	stopped         bool

	// beforeRender is an optional test hook invoked while holding r.mu
	// immediately prior to interpreting and rasterizing the page.
	beforeRender func(ctx context.Context)
}

// DefaultRendererFactory returns a pure-Go RendererFactory backed by
// ntpdf/native with default Limits applied. Works identically on native OS
// targets, browser WebAssembly (GOOS=js GOARCH=wasm), and WASI
// (GOOS=wasip1 GOARCH=wasm).
func DefaultRendererFactory() RendererFactory {
	return DefaultRendererFactoryWithLimits(Limits{})
}

// DefaultRendererFactoryWithLimits returns a pure-Go RendererFactory
// parameterised by resource caps. MaxRenderPixels is enforced by clamping
// effective DPI to fit the page's physical dimensions; MaxRenderDPI is
// enforced by the withLimits wrapper NewWithConfig applies upstream.
func DefaultRendererFactoryWithLimits(limits Limits) RendererFactory {
	limits.applyDefaults()
	return func(name string, data []byte) (Renderer, error) {
		pages, lazyPages, err := openLazyDocumentPages(data, limits)
		if err != nil {
			return nil, err
		}
		r, err := openRendererWithPages(name, data, pages, limits)
		if err != nil {
			return nil, err
		}
		if nr, ok := r.(*nativeDocRenderer); ok {
			nr.lazyPages = lazyPages
		}
		return r, nil
	}
}

func openRendererWithPages(name string, data []byte, pages []pdfPage, limits Limits) (Renderer, error) {
	return openRendererWithPagesContext(nil, name, data, pages, limits)
}

func openRendererWithPagesContext(ctx context.Context, name string, data []byte, pages []pdfPage, limits Limits) (renderer Renderer, err error) {
	defer func() {
		if rec := recover(); rec != nil {
			err = native.RecoverPanic("ntpdf.openRendererWithPages", rec)
		}
	}()
	if len(data) == 0 {
		return nil, fmt.Errorf("native OpenDocument %q: empty data", name)
	}

	profile := native.DefaultProfile()
	profile.Budget = native.Budget{
		MaxFileBytes:     limits.MaxFileBytes,
		MaxPages:         limits.MaxPages,
		MaxStreamBytes:   limits.MaxStreamBytes,
		MaxInflatedBytes: limits.MaxInflatedBytes,
		MaxImagePixels:   int64(limits.MaxRenderPixels),
	}.Effective()
	if limits.MaxFileBytes < 0 {
		profile.Budget.MaxFileBytes = -1
	}
	if limits.MaxPages < 0 {
		profile.Budget.MaxPages = -1
	}
	if limits.MaxStreamBytes < 0 {
		profile.Budget.MaxStreamBytes = -1
	}
	if limits.MaxInflatedBytes < 0 {
		profile.Budget.MaxInflatedBytes = -1
	}
	if limits.MaxRenderPixels < 0 {
		profile.Budget.MaxImagePixels = -1
	}

	if profile.Budget.MaxFileBytes > 0 && int64(len(data)) > profile.Budget.MaxFileBytes {
		return nil, fmt.Errorf("native OpenDocument %q: %d bytes exceeds MaxFileBytes=%d", name, len(data), profile.Budget.MaxFileBytes)
	}

	if ctx == nil {
		ctx = context.Background()
		if profile.Budget.Timeout > 0 {
			var cancel context.CancelFunc
			ctx, cancel = context.WithTimeout(ctx, profile.Budget.Timeout)
			defer cancel()
		}
	} else if d, ok := ctx.Deadline(); ok {
		if rem := time.Until(d); rem > 0 {
			profile.Budget.Timeout = rem
		}
	}

	scanner, invErr := inventory.NewPageScanner(ctx, data, profile)
	if invErr != nil {
		return nil, fmt.Errorf("native OpenDocument %q: %w", name, invErr)
	}
	d, docErr := doc.Open(ctx, data, profile)
	if docErr != nil {
		return nil, fmt.Errorf("native OpenDocument %q: %w", name, docErr)
	}

	return &nativeDocRenderer{
		pages:           pages,
		profile:         profile,
		doc:             d,
		scanner:         scanner,
		maxRenderPixels: limits.MaxRenderPixels,
	}, nil
}

// RenderPage rasterizes a 1-indexed page at the requested DPI onto an opaque
// white backdrop. When maxRenderPixels is positive and the projected bitmap
// area exceeds the budget, DPI is reduced to fit (graceful degradation).
func (r *nativeDocRenderer) RenderPage(pageNum, dpi int) (image.Image, error) {
	return r.RenderPageContext(context.Background(), pageNum, dpi)
}

// RenderPageContext rasterizes a 1-indexed page with context cancellation
// support. If ctx is cancelled before or during rendering, an error wrapping
// ctx.Err() is returned and the renderer is marked as stopped so subsequent
// calls fail with ErrRendererStopped.
func (r *nativeDocRenderer) RenderPageContext(ctx context.Context, pageNum, dpi int) (img image.Image, err error) {
	defer func() {
		if rec := recover(); rec != nil {
			err = native.RecoverPanic("ntpdf.RenderPageContext", rec)
		}
	}()
	if ctx == nil {
		ctx = context.Background()
	}

	r.mu.Lock()
	defer r.mu.Unlock()

	if r.stopped {
		return nil, ErrRendererStopped
	}
	if r.closed || r.doc == nil {
		return nil, errors.New("pdf renderer closed")
	}
	if cerr := ctx.Err(); cerr != nil {
		r.doc = nil
		r.stopped = true
		return nil, fmt.Errorf("RenderPage page=%d: %w", pageNum, cerr)
	}

	st := r.doc.Structure()
	if pageNum < 1 || pageNum > len(st.Pages) {
		return nil, fmt.Errorf("invalid page %d (1..%d)", pageNum, len(st.Pages))
	}
	if dpi <= 0 {
		dpi = DefaultRenderDPI
	}
	if r.maxRenderPixels > 0 {
		dpi = r.clampDPIToBudget(st.Pages[pageNum-1], dpi)
	}
	if r.beforeRender != nil {
		r.beforeRender(ctx)
	}
	if cerr := ctx.Err(); cerr != nil {
		r.doc = nil
		r.stopped = true
		return nil, fmt.Errorf("RenderPage page=%d: %w", pageNum, cerr)
	}

	if r.scanner != nil {
		scanErr := r.scanner.CheckPage(ctx, pageNum)
		if cerr := ctx.Err(); cerr != nil {
			r.doc = nil
			r.stopped = true
			return nil, fmt.Errorf("RenderPage page=%d: %w", pageNum, cerr)
		}
		if scanErr != nil {
			return nil, scanErr
		}
	}

	dl, err := content.InterpretPage(ctx, r.doc, pageNum, r.profile)
	if cerr := ctx.Err(); cerr != nil {
		r.doc = nil
		r.stopped = true
		return nil, fmt.Errorf("RenderPage page=%d: %w", pageNum, cerr)
	}
	if err != nil {
		return nil, fmt.Errorf("RenderPage page=%d: %w", pageNum, err)
	}

	rasterBudget := r.profile.Budget
	if r.maxRenderPixels > 0 {
		// Ensure a 1-DPI graceful-degradation floor never trips MaxImagePixels
		// on standard page aspect ratios when callers set a tiny pixel cap.
		w1, h1 := projectedPagePixels(st.Pages[pageNum-1], 1)
		if floor := int64(w1) * int64(h1); floor > rasterBudget.MaxImagePixels && w1 <= 8192 && h1 <= 8192 {
			rasterBudget.MaxImagePixels = floor
		}
	}

	rgba, err := raster.RenderPage(ctx, dl, dpi, color.RGBA{R: 255, G: 255, B: 255, A: 255}, rasterBudget)
	if cerr := ctx.Err(); cerr != nil {
		r.doc = nil
		r.stopped = true
		return nil, fmt.Errorf("RenderPage page=%d: %w", pageNum, cerr)
	}
	if err != nil {
		return nil, fmt.Errorf("RenderPage page=%d: %w", pageNum, err)
	}
	return rgba, nil
}

func projectedPagePixels(pi doc.PageInfo, dpi int) (int, int) {
	box := pi.CropBox
	if box.Empty() {
		box = pi.MediaBox
	}
	wPt, hPt := box.Width(), box.Height()
	if pi.Rotation == 90 || pi.Rotation == 270 {
		wPt, hPt = hPt, wPt
	}
	scale := float64(dpi) / 72.0
	wPx := max(1, int(math.Ceil(float64(float32(wPt))*scale)))
	hPx := max(1, int(math.Ceil(float64(float32(hPt))*scale)))
	return wPx, hPx
}

func (r *nativeDocRenderer) clampDPIToBudget(pi doc.PageInfo, dpi int) int {
	box := pi.CropBox
	if box.Empty() {
		box = pi.MediaBox
	}
	wPt, hPt := box.Width(), box.Height()
	if wPt <= 0 || hPt <= 0 || math.IsNaN(wPt) || math.IsNaN(hPt) || math.IsInf(wPt, 0) || math.IsInf(hPt, 0) {
		return dpi
	}
	wPx, hPx := projectedPagePixels(pi, dpi)
	if int64(wPx)*int64(hPx) <= int64(r.maxRenderPixels) {
		return dpi
	}
	wIn := wPt / 72.0
	hIn := hPt / 72.0
	maxDPI := math.Sqrt(float64(r.maxRenderPixels) / (wIn * hIn))
	if math.IsNaN(maxDPI) || math.IsInf(maxDPI, 0) || maxDPI > float64(dpi) {
		return dpi
	}
	cand := max(1, int(maxDPI))
	for cand > 1 {
		cw, ch := projectedPagePixels(pi, cand)
		if int64(cw)*int64(ch) <= int64(r.maxRenderPixels) {
			break
		}
		cand--
	}
	return cand
}

// Close releases the parsed document. Acquires r.mu so Close serializes cleanly
// with any concurrent RenderPageContext call. Idempotent.
func (r *nativeDocRenderer) Close() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.closed = true
	r.doc = nil
	r.scanner = nil
	return nil
}

func (r *nativeDocRenderer) pdfPages() []pdfPage          { return r.pages }
func (r *nativeDocRenderer) pdfLazyPages() *lazyDocPages { return r.lazyPages }
