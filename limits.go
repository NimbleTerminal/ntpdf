// limits.go: RendererFactory wrapper that enforces caps that
// don't depend on a Renderer's storage model (currently just per-call
// DPI clamping). MaxFileBytes is enforced inside the default local
// renderer because file-size checks via os.Stat only make sense for
// filesystem paths — a custom factory might receive URLs, document
// IDs, in-memory handles, or browser blob refs where os.Stat would
// fail. MaxRenderPixels lives in the concrete renderer because only
// it can query page dimensions.

package ntpdf

import (
	"context"
	"image"

	"nimbleterminal.dev/ntpdf/internal/workerwire"
)

// withLimits returns a RendererFactory that decorates `inner` with the
// path-agnostic resource caps (currently MaxRenderDPI). Custom
// factories opting out of DPI clamping can set Limits.MaxRenderDPI to
// -1; the file-size cap is not enforced by this wrapper, so factories
// using virtual paths work unmodified.
func withLimits(inner RendererFactory, limits Limits) RendererFactory {
	if inner == nil {
		return nil
	}
	return func(name string, data []byte) (Renderer, error) {
		r, err := inner(name, data)
		if err != nil {
			return nil, err
		}
		if r == nil {
			return nil, nil
		}
		return &limitedRenderer{inner: r, limits: limits}, nil
	}
}

// limitedRenderer enforces per-call DPI clamping. MaxRenderPixels is
// best handled inside the concrete renderer (it needs page dimensions),
// so this wrapper only clamps DPI; the default native renderer additionally
// applies the pixel-budget check internally.
type limitedRenderer struct {
	inner  Renderer
	limits Limits
}

func (l *limitedRenderer) RenderPage(pageNum, dpi int) (image.Image, error) {
	return l.RenderPageContext(context.Background(), pageNum, dpi)
}

func (l *limitedRenderer) RenderPageContext(ctx context.Context, pageNum, dpi int) (image.Image, error) {
	if l.limits.MaxRenderDPI > 0 && dpi > l.limits.MaxRenderDPI {
		dpi = l.limits.MaxRenderDPI
	}
	return RenderPageContext(ctx, l.inner, pageNum, dpi)
}

func (l *limitedRenderer) Close() error { return l.inner.Close() }

// Preserve the confined metadata capability through the DPI wrapper.
func (l *limitedRenderer) pdfPages() []pdfPage {
	if p, ok := l.inner.(pdfPagesProvider); ok {
		if pages := p.pdfPages(); pages != nil {
			return clampWorkerPagesLimits(pages, l.limits)
		}
	}
	if wp, ok := l.inner.(workerwire.PagesProvider); ok {
		return clampWorkerPagesLimits(pagesFromWorkerMeta(wp.WorkerPages()), l.limits)
	}
	return nil
}

func (l *limitedRenderer) pdfLazyPages() *lazyDocPages {
	if p, ok := l.inner.(pdfLazyPagesProvider); ok {
		return p.pdfLazyPages()
	}
	return nil
}

func (l *limitedRenderer) WorkerPages() []workerwire.PageMeta {
	if p, ok := l.inner.(workerwire.PagesProvider); ok {
		return p.WorkerPages()
	}
	return nil
}
