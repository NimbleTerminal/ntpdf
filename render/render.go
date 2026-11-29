// Copyright (c) 2026 Neomantra Corp
// SPDX-License-Identifier: MIT

// Package render provides profile-gated, pure-Go PDF page rendering and
// OS-confined worker execution. Unsupported or profile-disallowed features
// decline cleanly via *native.DeclinedError instead of misrendering, and every
// Result records any DeclinedError or GateRepair audit entries performed.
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

// Result holds the rendered bitmap alongside any DeclinedError and GateRepair
// audit entries recorded while opening or rendering the page.
type Result struct {
	Image    *image.RGBA           `json:"-"`
	Declined *native.DeclinedError `json:"declined,omitempty"`
	Repairs  []string              `json:"repairs,omitempty"`
}

// Renderer renders pages of an open PDF document in pure Go.
type Renderer interface {
	RenderPage(ctx context.Context, pageNum int, opts Options) (Result, error)
	Close() error
}

// Inspector exposes the renderer's parsed structure, feature inventory, and
// display list for conformance testing and triage tools.
type Inspector interface {
	Renderer
	Structure() doc.Structure
	Inventory() *inventory.Report
	DisplayList(ctx context.Context, pageNum int) (displaylist.Page, error)
}

// Factory adapts Open into an ntpdf.RendererFactory so ntpdf.Model callers can
// supply custom native.Profile policies.
func Factory(profile native.Profile) ntpdf.RendererFactory {
	return func(name string, data []byte) (ntpdf.Renderer, error) {
		r, err := Open(name, data, profile)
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

// nativeRenderer implements Renderer and Inspector in pure Go.
type nativeRenderer struct {
	name    string
	data    []byte
	profile native.Profile
	doc     *doc.Document
	inv     *inventory.Report
	openDec *native.DeclinedError // Deferred decline when document-level feature is unsupported
}

// Open opens a pure-Go PDF renderer under profile. If the document requires an
// unsupported or profile-disallowed feature at open time, Open records the
// DeclinedError so RenderPage surfaces it per page. Hard syntax errors in
// strict mode return an error immediately.
func Open(name string, data []byte, profile native.Profile) (renderer Renderer, err error) {
	return openWithContext(nil, name, data, profile)
}

func openWithContext(ctx context.Context, name string, data []byte, profile native.Profile) (renderer Renderer, err error) {
	defer func() {
		if rec := recover(); rec != nil {
			err = native.RecoverPanic("render.Open", rec)
		}
	}()
	budget := profile.Budget.Effective()
	if len(data) == 0 {
		return nil, fmt.Errorf("render Open %q: empty PDF data", name)
	}
	if budget.MaxFileBytes > 0 && int64(len(data)) > budget.MaxFileBytes {
		return nil, fmt.Errorf("render Open %q: %d bytes exceeds MaxFileBytes=%d", name, len(data), budget.MaxFileBytes)
	}

	if ctx == nil {
		ctx = context.Background()
		if budget.Timeout > 0 {
			var cancel context.CancelFunc
			ctx, cancel = context.WithTimeout(ctx, budget.Timeout)
			defer cancel()
		}
	} else if err := ctx.Err(); err != nil {
		return nil, err
	}

	inv, invErr := inventory.Inspect(ctx, data, profile)
	if invErr != nil {
		var dec *native.DeclinedError
		if errors.As(invErr, &dec) {
			return &nativeRenderer{name: name, data: data, profile: profile, inv: inv, openDec: dec}, nil
		}
		return nil, invErr
	}
	if profile.RefuseActiveContent && inv != nil {
		for _, u := range inv.Document {
			if info, ok := native.Lookup(u.Feature); ok && info.Gate == native.GateForbidden {
				dec := native.Decline("active content refused by profile", u.Feature)
				return &nativeRenderer{name: name, data: data, profile: profile, inv: inv, openDec: dec}, nil
			}
		}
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
			res = Result{}
			err = native.RecoverPanic("render.RenderPage", rec)
		}
	}()
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	if r.openDec != nil {
		return Result{Declined: r.openDec}, r.openDec
	}
	dl, err := r.DisplayList(ctx, pageNum)
	if err != nil {
		var dec *native.DeclinedError
		if errors.As(err, &dec) {
			return Result{Declined: dec}, dec
		}
		return Result{}, err
	}
	img, err := rasterizeDisplayList(ctx, dl, opts, r.profile.Budget.Effective())
	if err != nil {
		var dec *native.DeclinedError
		if errors.As(err, &dec) {
			return Result{Declined: dec}, dec
		}
		return Result{}, err
	}
	return Result{
		Image:   img,
		Repairs: r.Structure().Repairs,
	}, nil
}

func (r *nativeRenderer) Close() error { return nil }

// rasterizeDisplayList rasterizes a displaylist.Page at opts.DPI using native/raster.
func rasterizeDisplayList(ctx context.Context, dl displaylist.Page, opts Options, budget native.Budget) (*image.RGBA, error) {
	return raster.RenderPage(ctx, dl, opts.effectiveDPI(), opts.effectiveBackground(), budget)
}

// CompositeOverBackground composites src onto a solid bg *image.RGBA buffer so
// any transparent backdrop pixels resolve deterministically against bg using
// Go's premultiplied-alpha Porter-Duff Over semantics.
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
	}
	draw.Draw(dst, dst.Bounds(), image.NewUniform(bg), image.Point{}, draw.Src)
	draw.Draw(dst, dst.Bounds(), src, b.Min, draw.Over)
	return dst
}
