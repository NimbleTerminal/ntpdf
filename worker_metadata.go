package ntpdf

import (
	"errors"
	"fmt"
	"image"
	"slices"

	"nimbleterminal.dev/ntmediabox/pkg/mediabox"
	"nimbleterminal.dev/ntpdf/internal/workerwire"
)

// This capability survives withLimits without exposing parser objects to the host.
type pdfPagesProvider interface{ pdfPages() []pdfPage }

type confinedLoadError struct{ error }

func (e *confinedLoadError) Unwrap() error { return e.error }

const (
	workerMetadataVersion  = workerwire.MetadataVersion
	maxWorkerMetadataBytes = workerwire.MaxMetadataBytes
	maxWorkerPages         = workerwire.MaxPages
	maxWorkerRuns          = workerwire.MaxRuns
	maxWorkerImagesPerPage = workerwire.MaxImagesPerPage
)

func encodeWorkerPages(pages []pdfPage, limits Limits) ([]byte, error) {
	wire := make([]workerwire.PageMeta, len(pages))
	for i, p := range pages {
		wire[i] = workerwire.PageMeta{
			Box:    [4]float64{p.media.x0, p.media.y0, p.media.x1, p.media.y1},
			Runs:   p.runs,
			Images: p.imageCount,
		}
	}
	return workerwire.EncodePages(wire, workerwire.Limits{
		MaxPages:         limits.MaxPages,
		MaxImagesPerPage: limits.MaxImagesPerPage,
	})
}

func decodeWorkerPages(data []byte, limits Limits) ([]pdfPage, error) {
	wire, err := workerwire.DecodePages(data, workerwire.Limits{
		MaxPages:         limits.MaxPages,
		MaxImagesPerPage: limits.MaxImagesPerPage,
	})
	if err != nil {
		return nil, err
	}
	return pagesFromWorkerMeta(wire), nil
}

func pagesFromWorkerMeta(wire []workerwire.PageMeta) []pdfPage {
	if wire == nil {
		return nil
	}
	pages := make([]pdfPage, len(wire))
	for i, p := range wire {
		pages[i] = pdfPage{
			media:      mediaBox{p.Box[0], p.Box[1], p.Box[2], p.Box[3]},
			runs:       p.Runs,
			imageCount: p.Images,
		}
	}
	return pages
}

func clampWorkerPagesLimits(src []pdfPage, limits Limits) []pdfPage {
	if src == nil {
		return nil
	}
	out := slices.Clone(src)
	if limits.MaxImagesPerPage > 0 {
		for i := range out {
			if out[i].imageCount > limits.MaxImagesPerPage {
				out[i].imageCount = limits.MaxImagesPerPage
			}
		}
	}
	return out
}

func tighterWorkerLimits(a, b Limits) Limits {
	tighter := func(x, y int) int {
		if y > 0 && (x <= 0 || y < x) {
			return y
		}
		return x
	}
	tighter64 := func(x, y int64) int64 {
		if y > 0 && (x <= 0 || y < x) {
			return y
		}
		return x
	}
	a.MaxFileBytes = tighter64(a.MaxFileBytes, b.MaxFileBytes)
	a.MaxStreamBytes = tighter64(a.MaxStreamBytes, b.MaxStreamBytes)
	a.MaxInflatedBytes = tighter64(a.MaxInflatedBytes, b.MaxInflatedBytes)
	a.MaxPages = tighter(a.MaxPages, b.MaxPages)
	a.MaxImagesPerPage = tighter(a.MaxImagesPerPage, b.MaxImagesPerPage)
	a.MaxRenderDPI = tighter(a.MaxRenderDPI, b.MaxRenderDPI)
	a.MaxRenderPixels = tighter(a.MaxRenderPixels, b.MaxRenderPixels)
	return a
}

// Check bounds before ToRGBA can allocate a conversion buffer. The transport
// independently checks the response before allocating an image in the host.
func checkedWorkerImage(img image.Image, req mediabox.RenderRequest, limits Limits) (*image.RGBA, error) {
	if img == nil {
		return nil, errors.New("empty rendered PDF page")
	}
	bounds := img.Bounds()
	// Reject reversed bounds before subtraction: an overflowing negative span
	// can otherwise wrap into a small positive width or height.
	if bounds.Max.X <= bounds.Min.X || bounds.Max.Y <= bounds.Min.Y {
		return nil, errors.New("invalid rendered PDF bounds")
	}
	w, h := bounds.Dx(), bounds.Dy()
	maxW, maxH, maxPixels := mediabox.MaxRenderSide, mediabox.MaxRenderSide, mediabox.MaxRenderPixels
	if req.Width > 0 {
		maxW = min(maxW, req.Width)
	}
	if req.Height > 0 {
		maxH = min(maxH, req.Height)
	}
	if req.MaxPixels > 0 {
		maxPixels = min(maxPixels, req.MaxPixels)
	}
	if limits.MaxRenderPixels > 0 {
		maxPixels = min(maxPixels, limits.MaxRenderPixels)
	}
	if w <= 0 || h <= 0 || w > maxW || h > maxH || w > maxPixels/h {
		return nil, fmt.Errorf("rendered PDF %dx%d exceeds image budget", w, h)
	}
	return mediabox.ToRGBA(img), nil
}
