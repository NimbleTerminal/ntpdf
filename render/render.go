// Copyright (c) 2026 Neomantra Corp
// SPDX-License-Identifier: MIT

// Package render provides unified PDF page rendering across three selectable
// engines:
//
//   - EnginePDFium ("pdfium"): existing PDFium renderer (still the default).
//   - EngineNative ("native"): pure-Go display-list renderer that declines
//     unsupported or profile-disallowed features cleanly instead of misrendering.
//   - EngineAuto ("auto"): tries EngineNative first and falls back to
//     EnginePDFium on DeclinedError when Profile.AllowPDFiumFallback is true.
//
// Every Result explicitly records which Engine drew the page.
package render

import (
	"context"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/draw"

	"nimbleterminal.dev/ntpdf"
	"nimbleterminal.dev/ntpdf/native"
	"nimbleterminal.dev/ntpdf/native/content"
	"nimbleterminal.dev/ntpdf/native/displaylist"
	"nimbleterminal.dev/ntpdf/native/doc"
	"nimbleterminal.dev/ntpdf/native/inventory"
	"nimbleterminal.dev/ntpdf/native/raster"
)

// Engine selects the PDF rendering implementation.
type Engine string

const (
	EnginePDFium Engine = "pdfium"
	EngineNative Engine = "native"
	EngineAuto   Engine = "auto"
)

// Options configures a single page render request.
type Options struct {
	DPI        int
	Background color.RGBA // Zero alpha defaults to opaque white (255, 255, 255, 255)
}

func (o Options) effectiveDPI() int {
	if o.DPI <= 0 {
		return ntpdf.DefaultRenderDPI
	}
	return o.DPI
}

func (o Options) effectiveBackground() color.RGBA {
	if o.Background == (color.RGBA{}) {
		return color.RGBA{R: 255, G: 255, B: 255, A: 255}
	}
	return o.Background
}

// Result holds the rendered bitmap alongside provenance metadata stating which
// Engine produced it, whether native declined prior to fallback, and any
// Stage-7 repairs performed.
type Result struct {
	Image    *image.RGBA           `json:"-"`
	Engine   Engine                `json:"engine"`
	Declined *native.DeclinedError `json:"declined,omitempty"`
	Repairs  []string              `json:"repairs,omitempty"`
}

// Renderer renders pages of an open PDF document and reports engine provenance.
type Renderer interface {
	RenderPage(ctx context.Context, pageNum int, opts Options) (Result, error)
	Close() error
}

// NativeInspector exposes the native renderer's parsed structure, feature
// inventory, and display list for conformance testing and triage tools.
type NativeInspector interface {
	Renderer
	Structure() doc.Structure
	Inventory() *inventory.Report
	DisplayList(ctx context.Context, pageNum int) (displaylist.Page, error)
}

// Open opens data using the requested Engine ("pdfium", "native", or "auto")
// under profile. An empty engine defaults to EnginePDFium.
func Open(engine Engine, name string, data []byte, profile native.Profile) (Renderer, error) {
	switch engine {
	case "", EnginePDFium:
		return OpenPDFium(name, data, profile)
	case EngineNative:
		return OpenNative(name, data, profile)
	case EngineAuto:
		return OpenAuto(name, data, profile)
	default:
		return nil, fmt.Errorf("render: unknown engine %q", engine)
	}
}

// Factory adapts Open into an ntpdf.RendererFactory so existing ntpdf.Model
// callers can opt into EngineNative or EngineAuto without API changes.
func Factory(engine Engine, profile native.Profile) ntpdf.RendererFactory {
	return func(name string, data []byte) (ntpdf.Renderer, error) {
		r, err := Open(engine, name, data, profile)
		if err != nil {
			return nil, err
		}
		return &ntpdfAdapter{r: r}, nil
	}
}

type ntpdfAdapter struct {
	r Renderer
}

func (a *ntpdfAdapter) RenderPage(pageNum, dpi int) (image.Image, error) {
	return a.RenderPageContext(context.Background(), pageNum, dpi)
}

func (a *ntpdfAdapter) RenderPageContext(ctx context.Context, pageNum, dpi int) (image.Image, error) {
	res, err := a.r.RenderPage(ctx, pageNum, Options{DPI: dpi})
	if err != nil {
		return nil, err
	}
	return res.Image, nil
}

func (a *ntpdfAdapter) Close() error { return a.r.Close() }

// nativeRenderer implements Renderer and NativeInspector in pure Go.
type nativeRenderer struct {
	name    string
	data    []byte
	profile native.Profile
	doc     *doc.Document
	inv     *inventory.Report
	openDec *native.DeclinedError // Deferred decline when document-level feature is unsupported
}

// OpenNative opens a pure-Go native renderer. If the document requires an
// unsupported or profile-disallowed feature at open time, OpenNative records
// the DeclinedError so RenderPage surfaces it per page (and OpenAuto can
// decide whether fallback is permitted). Hard syntax errors in strict mode
// return an error immediately.
func OpenNative(name string, data []byte, profile native.Profile) (renderer Renderer, err error) {
	defer func() {
		if rec := recover(); rec != nil {
			err = native.RecoverPanic("render.OpenNative", rec)
		}
	}()
	budget := profile.Budget.Effective()
	if len(data) == 0 {
		return nil, fmt.Errorf("native Open %q: empty PDF data", name)
	}
	if budget.MaxFileBytes > 0 && int64(len(data)) > budget.MaxFileBytes {
		return nil, fmt.Errorf("native Open %q: %d bytes exceeds MaxFileBytes=%d", name, len(data), budget.MaxFileBytes)
	}

	ctx := context.Background()
	var cancel context.CancelFunc
	if budget.Timeout > 0 {
		ctx, cancel = context.WithTimeout(ctx, budget.Timeout)
		defer cancel()
	}

	inv, invErr := inventory.Inspect(ctx, data, profile)
	if invErr != nil {
		var dec *native.DeclinedError
		if errors.As(invErr, &dec) {
			return &nativeRenderer{name: name, data: data, profile: profile, inv: inv, openDec: dec}, nil
		}
		return nil, invErr
	}

	d, docErr := doc.Open(ctx, data, profile)
	if docErr != nil {
		var dec *native.DeclinedError
		if errors.As(docErr, &dec) {
			return &nativeRenderer{name: name, data: data, profile: profile, inv: inv, openDec: dec}, nil
		}
		return nil, docErr
	}

	return &nativeRenderer{
		name:    name,
		data:    data,
		profile: profile,
		doc:     d,
		inv:     inv,
	}, nil
}

func (r *nativeRenderer) Structure() doc.Structure {
	if r.doc == nil {
		return doc.Structure{}
	}
	return r.doc.Structure()
}

func (r *nativeRenderer) Inventory() *inventory.Report { return r.inv }

func (r *nativeRenderer) DisplayList(ctx context.Context, pageNum int) (dl displaylist.Page, err error) {
	defer func() {
		if rec := recover(); rec != nil {
			err = native.RecoverPanic("render.DisplayList", rec)
		}
	}()
	if r.openDec != nil {
		return displaylist.Page{}, r.openDec
	}
	if r.doc == nil {
		return displaylist.Page{}, errors.New("native document not open")
	}
	st := r.doc.Structure()
	if pageNum < 1 || pageNum > len(st.Pages) {
		return displaylist.Page{}, fmt.Errorf("invalid page %d (1..%d)", pageNum, len(st.Pages))
	}
	if r.inv != nil {
		if dec := r.inv.DeclinedForPage(pageNum, r.profile); len(dec) > 0 {
			return displaylist.Page{}, native.Decline("unsupported or disallowed page features", dec...)
		}
	}
	return content.InterpretPage(ctx, r.doc, pageNum, r.profile)
}

func (r *nativeRenderer) RenderPage(ctx context.Context, pageNum int, opts Options) (res Result, err error) {
	defer func() {
		if rec := recover(); rec != nil {
			res = Result{Engine: EngineNative}
			err = native.RecoverPanic("render.RenderPage", rec)
		}
	}()
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return Result{Engine: EngineNative}, err
	}
	if r.openDec != nil {
		return Result{Engine: EngineNative, Declined: r.openDec}, r.openDec
	}
	dl, err := r.DisplayList(ctx, pageNum)
	if err != nil {
		var dec *native.DeclinedError
		if errors.As(err, &dec) {
			return Result{Engine: EngineNative, Declined: dec}, dec
		}
		return Result{Engine: EngineNative}, err
	}
	img, err := rasterizeDisplayList(ctx, dl, opts, r.profile.Budget.Effective())
	if err != nil {
		var dec *native.DeclinedError
		if errors.As(err, &dec) {
			return Result{Engine: EngineNative, Declined: dec}, dec
		}
		return Result{Engine: EngineNative}, err
	}
	return Result{
		Image:   img,
		Engine:  EngineNative,
		Repairs: r.Structure().Repairs,
	}, nil
}

func (r *nativeRenderer) Close() error { return nil }

// rasterizeDisplayList rasterizes a displaylist.Page at opts.DPI using native/raster.
func rasterizeDisplayList(ctx context.Context, dl displaylist.Page, opts Options, budget native.Budget) (*image.RGBA, error) {
	return raster.RenderPage(ctx, dl, opts.effectiveDPI(), opts.effectiveBackground(), budget)
}

// autoRenderer tries native first and falls back to pdfium on DeclinedError
// when permitted by profile.AllowPDFiumFallback (and not blocked by RefuseActiveContent).
type autoRenderer struct {
	name     string
	data     []byte
	profile  native.Profile
	nativeR  Renderer
	nativeEr error
	pdfiumR  Renderer
}

// OpenAuto opens an auto-selecting renderer (native first, pdfium on allowed decline).
func OpenAuto(name string, data []byte, profile native.Profile) (Renderer, error) {
	nr, nerr := OpenNative(name, data, profile)
	if nerr != nil && !profile.AllowPDFiumFallback {
		return nil, nerr
	}
	return &autoRenderer{
		name:     name,
		data:     data,
		profile:  profile,
		nativeR:  nr,
		nativeEr: nerr,
	}, nil
}

func (a *autoRenderer) RenderPage(ctx context.Context, pageNum int, opts Options) (Result, error) {
	var declined *native.DeclinedError
	if a.nativeR != nil {
		res, err := a.nativeR.RenderPage(ctx, pageNum, opts)
		if err == nil {
			return res, nil
		}
		if !errors.As(err, &declined) {
			return res, err
		}
	} else if a.nativeEr != nil {
		if !errors.As(a.nativeEr, &declined) {
			return Result{Engine: EngineNative}, a.nativeEr
		}
	}

	if !a.profile.AllowPDFiumFallback {
		return Result{Engine: EngineNative, Declined: declined}, declined
	}
	if a.profile.RefuseActiveContent && declined != nil {
		for _, f := range declined.Features {
			if info, ok := native.Lookup(f); ok && info.Gate == native.GateForbidden {
				return Result{Engine: EngineNative, Declined: declined}, declined
			}
		}
	}

	if a.pdfiumR == nil {
		pr, err := OpenPDFium(a.name, a.data, a.profile)
		if err != nil {
			return Result{Engine: EnginePDFium, Declined: declined}, err
		}
		a.pdfiumR = pr
	}
	res, err := a.pdfiumR.RenderPage(ctx, pageNum, opts)
	res.Declined = declined
	return res, err
}

func (a *autoRenderer) Close() error {
	var err1, err2 error
	if a.nativeR != nil {
		err1 = a.nativeR.Close()
	}
	if a.pdfiumR != nil {
		err2 = a.pdfiumR.Close()
	}
	return errors.Join(err1, err2)
}

// CompositeOverBackground composites src onto a solid bg *image.RGBA buffer so
// transparent pixels (such as PDFium's FPDFPage_HasTransparency 0x00000000
// straight-alpha FPDFBitmap_BGRA output) resolve deterministically against bg.
func CompositeOverBackground(src image.Image, bg color.RGBA) *image.RGBA {
	if src == nil {
		return nil
	}
	b := src.Bounds()
	w, h := b.Dx(), b.Dy()
	dst := image.NewRGBA(image.Rect(0, 0, w, h))
	if rgba, ok := src.(*image.RGBA); ok {
		allOpaque := true
		for i := 3; i < len(rgba.Pix); i += 4 {
			if rgba.Pix[i] != 255 {
				allOpaque = false
				break
			}
		}
		if allOpaque && bg.A == 255 && b.Min == (image.Point{}) && rgba.Stride == w*4 {
			copy(dst.Pix, rgba.Pix)
			return dst
		}
		// go-pdfium copies PDFium's straight (unpremultiplied) FPDFBitmap_BGRA
		// bytes into *image.RGBA; composite using straight source alpha so R>A
		// pixels never overflow uint16 in image/draw.
		bgR, bgG, bgB := uint32(bg.R), uint32(bg.G), uint32(bg.B)
		for y := 0; y < h; y++ {
			sRow := (y + b.Min.Y - rgba.Rect.Min.Y) * rgba.Stride
			dRow := y * dst.Stride
			for x := 0; x < w; x++ {
				si := sRow + (x+b.Min.X-rgba.Rect.Min.X)*4
				di := dRow + x*4
				sa := uint32(rgba.Pix[si+3])
				if sa == 0 {
					dst.Pix[di+0] = bg.R
					dst.Pix[di+1] = bg.G
					dst.Pix[di+2] = bg.B
					dst.Pix[di+3] = 255
				} else if sa == 255 {
					dst.Pix[di+0] = rgba.Pix[si+0]
					dst.Pix[di+1] = rgba.Pix[si+1]
					dst.Pix[di+2] = rgba.Pix[si+2]
					dst.Pix[di+3] = 255
				} else {
					inv := 255 - sa
					dst.Pix[di+0] = uint8((uint32(rgba.Pix[si+0])*sa + bgR*inv + 127) / 255)
					dst.Pix[di+1] = uint8((uint32(rgba.Pix[si+1])*sa + bgG*inv + 127) / 255)
					dst.Pix[di+2] = uint8((uint32(rgba.Pix[si+2])*sa + bgB*inv + 127) / 255)
					dst.Pix[di+3] = 255
				}
			}
		}
		return dst
	}
	draw.Draw(dst, dst.Bounds(), image.NewUniform(bg), image.Point{}, draw.Src)
	draw.Draw(dst, dst.Bounds(), src, b.Min, draw.Over)
	return dst
}
