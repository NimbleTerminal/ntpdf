// Copyright (c) 2026 Neomantra Corp
// SPDX-License-Identifier: MIT

package render

import (
	"context"
	"errors"

	"nimbleterminal.dev/ntpdf"
	"nimbleterminal.dev/ntpdf/native"
)

type pdfiumWrap struct {
	inner ntpdf.Renderer
}

// OpenPDFium opens a PDF using ntpdf's existing DefaultRendererFactoryWithLimits
// (go-pdfium via wazero on native builds; ntshim/pdfium on js/wasm).
func OpenPDFium(name string, data []byte, profile native.Profile) (Renderer, error) {
	b := profile.Budget.Effective()
	lim := ntpdf.Limits{
		MaxFileBytes:     b.MaxFileBytes,
		MaxPages:         b.MaxPages,
		MaxStreamBytes:   b.MaxStreamBytes,
		MaxInflatedBytes: b.MaxInflatedBytes,
		MaxRenderPixels:  int(b.MaxImagePixels),
		MaxRenderDPI:     -1,
	}
	factory := ntpdf.DefaultRendererFactoryWithLimits(lim)
	if factory == nil {
		return nil, errors.New("pdfium renderer unavailable on this build target")
	}
	r, err := factory(name, data)
	if err != nil {
		return nil, err
	}
	if r == nil {
		return nil, errors.New("pdfium renderer factory returned nil")
	}
	return &pdfiumWrap{inner: r}, nil
}

func (p *pdfiumWrap) RenderPage(ctx context.Context, pageNum int, opts Options) (Result, error) {
	img, err := ntpdf.RenderPageContext(ctx, p.inner, pageNum, opts.effectiveDPI())
	if err != nil {
		return Result{Engine: EnginePDFium}, err
	}
	rgba := CompositeOverBackground(img, opts.effectiveBackground())
	return Result{
		Image:  rgba,
		Engine: EnginePDFium,
	}, nil
}

func (p *pdfiumWrap) Close() error {
	if p.inner == nil {
		return nil
	}
	return p.inner.Close()
}
