package ntpdf

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"io"
	"os"
	"runtime"
	"slices"
	"sync"
	"time"

	"nimbleterminal.dev/ntmediabox"
	"nimbleterminal.dev/ntpdf/internal/workerwire"
	"nimbleterminal.dev/ntpdf/native"
	"nimbleterminal.dev/ntpdf/native/content"
	"nimbleterminal.dev/ntpdf/pdfdoc"
)

// DefaultWorkerTimeout bounds each worker open (including text extraction) or render.
const DefaultWorkerTimeout = 15 * time.Second

// WorkerConfig configures an OS-confined ntmediabox worker process for PDF page
// parsing, text extraction, and rasterization.
type WorkerConfig struct {
	// WorkerPath is the worker executable path. When empty, os.Executable() is used.
	WorkerPath string
	// WorkerArgs are arguments passed to WorkerPath to enter ServeWorker mode.
	WorkerArgs []string
	// StagePath is the Linux Landlock + seccomp stage binary. When empty on Linux,
	// WorkerRendererFactory checks for "ntconfine-stage" beside os.Executable() and
	// falls back to WorkerPath when StageArgs is non-empty.
	StagePath string
	// StageArgs are optional prefix arguments passed to StagePath before
	// ntmediabox.StageArg.
	StageArgs []string
	// AllowUnsandboxed permits running the worker in an isolated child process
	// without OS kernel confinement when Probe().Available is false.
	AllowUnsandboxed bool
	// Timeout bounds each open or render operation. Non-positive values use DefaultWorkerTimeout.
	Timeout time.Duration
	// Limits bounds parsing and rendering. Also set Config.Limits for host file reads.
	// Negative values cannot disable wire or worker-side caps.
	Limits Limits
	// Start overrides startup and confinement; trusted callers must supply a closable
	// transport and a cleanup function that kills and reaps their worker.
	Start func(cfg WorkerConfig) (io.ReadWriteCloser, func() error, error)
}

type workerRenderer struct {
	mu              sync.Mutex
	client          *ntmediabox.RenderClient
	closeFn         func() error
	maxRenderPixels int
	maxRenderDPI    int
	timeout         time.Duration
	pages           []pdfPage
	stopped         bool
	closed          bool
}

// WorkerRendererFactory returns a RendererFactory that opens and rasterizes each
// PDF inside a separate OS-confined ntmediabox worker process, including text
// extraction. Worker failures fail widget loading without host parsing fallback.
func WorkerRendererFactory(cfg WorkerConfig) RendererFactory {
	cfg.Limits.applyDefaults()
	if cfg.Limits.MaxFileBytes <= 0 || cfg.Limits.MaxFileBytes > ntmediabox.MaxRenderDataBytes {
		cfg.Limits.MaxFileBytes = ntmediabox.MaxRenderDataBytes
	}
	if cfg.Limits.MaxRenderPixels <= 0 || cfg.Limits.MaxRenderPixels > ntmediabox.MaxRenderPixels {
		cfg.Limits.MaxRenderPixels = ntmediabox.MaxRenderPixels
	}
	if cfg.Timeout <= 0 {
		cfg.Timeout = DefaultWorkerTimeout
	}
	return func(name string, data []byte) (renderer Renderer, err error) {
		defer func() {
			if rec := recover(); rec != nil {
				err = fmt.Errorf("PDF worker panic: %v", rec)
			}
			if err != nil {
				err = &confinedLoadError{err}
			}
		}()
		if len(data) == 0 {
			return nil, fmt.Errorf("pdf worker OpenDocument %q: empty data", name)
		}
		if cfg.Limits.MaxFileBytes > 0 && int64(len(data)) > cfg.Limits.MaxFileBytes {
			return nil, fmt.Errorf("pdf worker OpenDocument %q: %d bytes exceeds limit %d", name, len(data), cfg.Limits.MaxFileBytes)
		}
		if len(data) > ntmediabox.MaxRenderDataBytes {
			return nil, fmt.Errorf("pdf worker OpenDocument %q: %d bytes exceeds wire limit %d", name, len(data), ntmediabox.MaxRenderDataBytes)
		}

		startFn := cfg.Start
		if startFn == nil {
			startFn = defaultStartPDFWorker
		}
		conn, closeFn, err := startFn(cfg)
		if err != nil {
			return nil, err
		}
		var closeOnce sync.Once
		killAndClose := func() error {
			var cerr error
			closeOnce.Do(func() {
				_ = conn.Close()
				if closeFn != nil {
					cerr = closeFn()
				}
			})
			return cerr
		}

		opened := false
		defer func() {
			if !opened {
				_ = killAndClose()
			}
		}()
		client := ntmediabox.NewRenderClientWithKill(conn, func() {
			_ = killAndClose()
		})
		maxPixels := cfg.Limits.MaxRenderPixels
		if maxPixels <= 0 || maxPixels > ntmediabox.MaxRenderPixels {
			maxPixels = ntmediabox.MaxRenderPixels
		}
		ctx, cancel := context.WithTimeout(context.Background(), cfg.Timeout)
		defer cancel()
		options, err := json.Marshal(cfg.Limits)
		if err != nil {
			return nil, err
		}
		resp, err := client.Do(ctx, ntmediabox.RenderRequest{
			Meta:      options,
			Kind:      "pdf-open",
			Name:      name,
			MaxPixels: maxPixels,
			Data:      data,
		})
		if err != nil {
			_ = client.Close()
			_ = killAndClose()
			return nil, err
		}
		pages, err := decodeWorkerPages(resp.Meta, cfg.Limits)
		if err != nil {
			return nil, err
		}
		if resp.Ended || resp.Pages != len(pages) {
			return nil, errors.New("invalid PDF worker open response")
		}
		opened = true
		return &workerRenderer{
			pages:           pages,
			timeout:         cfg.Timeout,
			client:          client,
			closeFn:         killAndClose,
			maxRenderPixels: maxPixels,
			maxRenderDPI:    cfg.Limits.MaxRenderDPI,
		}, nil
	}
}

func defaultStartPDFWorker(cfg WorkerConfig) (io.ReadWriteCloser, func() error, error) {
	workerPath := cfg.WorkerPath
	if workerPath == "" {
		exe, err := os.Executable()
		if err != nil {
			return nil, nil, err
		}
		workerPath = exe
	}
	resolvedWorker, err := ntmediabox.VerifyBinary(workerPath)
	if err != nil {
		return nil, nil, err
	}
	stagePath := cfg.StagePath
	stageArgs := slices.Clone(cfg.StageArgs)
	if runtime.GOOS == "linux" && stagePath == "" {
		if sib, sibErr := ntmediabox.ResolveSibling(ntmediabox.DefaultStageBinary); sibErr == nil {
			stagePath = sib
		} else if len(stageArgs) > 0 {
			stagePath = resolvedWorker
		}
	}
	execPaths := append(slices.Clone(ntmediabox.DefaultExecPaths()), resolvedWorker)
	h, err := ntmediabox.StartHelper(ntmediabox.HelperConfig{
		WorkerPath: resolvedWorker,
		WorkerArgs: slices.Clone(cfg.WorkerArgs),
		StagePath:  stagePath,
		StageArgs:  stageArgs,
		Policy: ntmediabox.Policy{
			ReadPaths:        ntmediabox.DefaultLibPaths(),
			ExecPaths:        execPaths,
			AllowUnsandboxed: cfg.AllowUnsandboxed,
		},
	})
	if err != nil {
		return nil, nil, err
	}
	return h.Conn, h.Close, nil
}

func (r *workerRenderer) RenderPage(pageNum, dpi int) (image.Image, error) {
	return r.RenderPageContext(context.Background(), pageNum, dpi)
}

func (r *workerRenderer) RenderPageContext(ctx context.Context, pageNum, dpi int) (image.Image, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	r.mu.Lock()
	if r.stopped {
		r.mu.Unlock()
		return nil, ErrRendererStopped
	}
	if r.closed || r.client == nil {
		r.mu.Unlock()
		return nil, errors.New("pdf worker renderer closed")
	}
	client := r.client
	r.mu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, r.timeout)
	defer cancel()
	if err := ctx.Err(); err != nil {
		r.stop()
		return nil, fmt.Errorf("RenderPageInDPI page=%d: %w", pageNum, err)
	}
	if pageNum < 1 || pageNum > len(r.pages) {
		return nil, fmt.Errorf("invalid page %d (1-indexed)", pageNum)
	}
	if dpi <= 0 {
		dpi = DefaultRenderDPI
	}
	if r.maxRenderDPI > 0 && dpi > r.maxRenderDPI {
		dpi = r.maxRenderDPI
	}
	resp, err := client.Do(ctx, ntmediabox.RenderRequest{
		Kind:      "pdf-render",
		Page:      pageNum,
		DPI:       dpi,
		MaxPixels: r.maxRenderPixels,
	})
	if err != nil {
		if ctx.Err() != nil {
			r.stop()
			return nil, fmt.Errorf("RenderPageInDPI page=%d: %w", pageNum, ctx.Err())
		}
		return nil, err
	}
	if resp.Ended || resp.Image == nil || resp.Page != pageNum {
		r.stop()
		return nil, fmt.Errorf("RenderPageInDPI page=%d: invalid worker response", pageNum)
	}
	return resp.Image, nil
}

func (r *workerRenderer) pdfPages() []pdfPage { return r.pages }

func (r *workerRenderer) stop() {
	r.mu.Lock()
	r.stopped = true
	r.mu.Unlock()
	_ = r.client.Close()
}

func (r *workerRenderer) Close() error {
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return nil
	}
	r.closed = true
	client, closeFn := r.client, r.closeFn
	r.mu.Unlock()
	// Never hold the state lock across RPC: Close must interrupt a hung render.
	if client != nil {
		_ = client.Close()
	}
	if closeFn != nil {
		return closeFn()
	}
	return nil
}

// ServeWorker runs the confined worker side of a PDF renderer over conn using
// DefaultRendererFactoryWithLimits(limits).
func ServeWorker(conn io.ReadWriter, limits Limits) error {
	return ServeWorkerWithFactory(conn, limits, nil)
}

// ServeWorkerWithFactory runs the confined worker side of a PDF renderer over conn.
// When factory is nil, DefaultRendererFactoryWithLimits is used.
func ServeWorkerWithFactory(conn io.ReadWriter, limits Limits, factory RendererFactory) error {
	limits.applyDefaults()
	h := &pdfWorkerHandler{
		limits:  limits,
		factory: factory,
		timeout: DefaultWorkerTimeout,
	}
	return ntmediabox.ServeRender(conn, h)
}

type pdfWorkerHandler struct {
	limits       Limits
	factory      RendererFactory
	timeout      time.Duration
	r            Renderer
	renderLimits Limits
	pages        int
}

func (h *pdfWorkerHandler) Handle(req ntmediabox.RenderRequest) (ntmediabox.RenderResponse, error) {
	switch req.Kind {
	case "pdf-open":
		if h.r != nil {
			_ = h.r.Close()
			h.r = nil
		}
		lim := h.limits
		if len(req.Meta) > 0 {
			var options Limits
			if len(req.Meta) > 1024 || json.Unmarshal(req.Meta, &options) != nil {
				return ntmediabox.RenderResponse{Ended: true}, errors.New("invalid PDF open limits")
			}
			lim = tighterWorkerLimits(lim, options)
		}
		if req.MaxPixels > 0 && (lim.MaxRenderPixels <= 0 || req.MaxPixels < lim.MaxRenderPixels) {
			lim.MaxRenderPixels = req.MaxPixels
		}
		if lim.MaxFileBytes > 0 && int64(len(req.Data)) > lim.MaxFileBytes {
			return ntmediabox.RenderResponse{Ended: true}, fmt.Errorf("pdf exceeds %d bytes", lim.MaxFileBytes)
		}
		openCtx, openCancel := context.WithTimeout(context.Background(), max(h.timeout, DefaultWorkerTimeout))
		defer openCancel()

		var (
			r         Renderer
			meta      []byte
			pageCount int
			err       error
		)
		if h.factory != nil {
			// Enforce full PDF preflight and metadata limits BEFORE invoking a
			// caller-supplied custom factory on untrusted bytes.
			meta, pageCount, err = buildCustomFactoryWorkerMeta(openCtx, req.Data, lim)
			if err != nil {
				return ntmediabox.RenderResponse{Ended: true}, err
			}
			r, err = h.factory(req.Name, req.Data)
			if err != nil {
				if r != nil {
					_ = r.Close()
				}
				return ntmediabox.RenderResponse{Ended: true}, err
			}
			if r == nil {
				return ntmediabox.RenderResponse{Ended: true}, errors.New("pdf renderer factory returned nil")
			}
		} else {
			r, err = openRendererWithPages(req.Name, req.Data, nil, lim)
			if err != nil {
				if r != nil {
					_ = r.Close()
				}
				return ntmediabox.RenderResponse{Ended: true}, err
			}
			if r == nil {
				return ntmediabox.RenderResponse{Ended: true}, errors.New("pdf renderer factory returned nil")
			}
			meta, pageCount, err = buildNativeWorkerMeta(openCtx, r, lim)
			if err != nil {
				_ = r.Close()
				return ntmediabox.RenderResponse{Ended: true}, err
			}
		}
		h.r = r
		h.renderLimits, h.pages = lim, pageCount
		return ntmediabox.RenderResponse{Meta: meta, Pages: pageCount}, nil

	case "pdf-render":
		if h.r == nil {
			return ntmediabox.RenderResponse{Ended: true}, errors.New("no PDF document open in worker")
		}
		if req.Page < 1 || req.Page > h.pages {
			return ntmediabox.RenderResponse{}, errors.New("invalid PDF page")
		}
		dpi := req.DPI
		if dpi <= 0 {
			dpi = DefaultRenderDPI
		}
		if h.renderLimits.MaxRenderDPI > 0 && dpi > h.renderLimits.MaxRenderDPI {
			dpi = h.renderLimits.MaxRenderDPI
		}
		timeout := h.timeout
		if timeout <= 0 {
			timeout = DefaultWorkerTimeout
		}
		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		defer cancel()
		img, err := RenderPageContext(ctx, h.r, req.Page, dpi)
		if err != nil {
			return ntmediabox.RenderResponse{}, err
		}
		rgba, err := checkedWorkerImage(img, req, h.renderLimits)
		if err != nil {
			return ntmediabox.RenderResponse{}, err
		}
		return ntmediabox.RenderResponse{
			Page:  req.Page,
			Image: rgba,
		}, nil

	default:
		return ntmediabox.RenderResponse{Ended: true}, fmt.Errorf("unknown pdf worker request %q", req.Kind)
	}
}

func (h *pdfWorkerHandler) Close() error {
	if h.r != nil {
		err := h.r.Close()
		h.r = nil
		return err
	}
	return nil
}

func buildNativeWorkerMeta(ctx context.Context, r Renderer, lim Limits) ([]byte, int, error) {
	nr, ok := r.(*nativeDocRenderer)
	if !ok || nr.doc == nil {
		return nil, 0, errors.New("missing native PDF document")
	}
	wireLimits := workerwire.Limits{
		MaxPages:         lim.MaxPages,
		MaxImagesPerPage: lim.MaxImagesPerPage,
	}
	st := nr.doc.Structure()
	pageCount := st.PageCount
	enc, err := workerwire.NewEncoder(pageCount, wireLimits)
	if err != nil {
		return nil, 0, err
	}
	for i := 0; i < pageCount; i++ {
		if ctx != nil {
			if cerr := ctx.Err(); cerr != nil {
				return nil, 0, cerr
			}
		}
		box := [4]float64{0, 0, 612, 792}
		if i < len(st.Pages) {
			mb := st.Pages[i].MediaBox
			if mb.Empty() {
				mb = st.Pages[i].CropBox
			}
			if !mb.Empty() {
				mb = mb.Normalize()
				box = [4]float64{mb.X0, mb.Y0, mb.X1, mb.Y1}
			}
		}
		dl, derr := content.InterpretPage(ctx, nr.doc, i+1, nr.profile)
		if derr != nil {
			var dec *native.DeclinedError
			if errors.As(derr, &dec) && nr.profile.SupportsAndAllows(native.FeatureText) {
				dl, derr = content.InterpretPageMetadata(ctx, nr.doc, i+1, nr.profile)
			}
			if derr != nil {
				return nil, 0, derr
			}
		}
		if err := workerwire.StreamDisplayListPageMeta(dl, box, lim.MaxImagesPerPage, enc); err != nil {
			return nil, 0, err
		}
	}
	raw, err := enc.Bytes()
	return raw, pageCount, err
}

func buildCustomFactoryWorkerMeta(ctx context.Context, data []byte, lim Limits) ([]byte, int, error) {
	wireLimits := workerwire.Limits{
		MaxPages:         lim.MaxPages,
		MaxImagesPerPage: lim.MaxImagesPerPage,
	}
	doc, err := pdfdoc.Open(data, pdfdoc.Limits{
		MaxFileBytes:     lim.MaxFileBytes,
		MaxPages:         lim.MaxPages,
		MaxStreamBytes:   lim.MaxStreamBytes,
		MaxInflatedBytes: lim.MaxInflatedBytes,
		MaxImagePixels:   int64(lim.MaxRenderPixels),
		MaxImageDraws:    lim.MaxImagesPerPage,
	})
	if err != nil {
		return nil, 0, err
	}
	pageCount := doc.NumPages()
	enc, err := workerwire.NewEncoder(pageCount, wireLimits)
	if err != nil {
		return nil, 0, err
	}
	for i := 0; i < pageCount; i++ {
		if ctx != nil {
			if cerr := ctx.Err(); cerr != nil {
				return nil, 0, cerr
			}
		}
		mb := defaultMediaBox()
		if b, ok, merr := doc.MediaBox(i + 1); merr == nil && ok {
			x0, x1 := min(b.X0, b.X1), max(b.X0, b.X1)
			y0, y1 := min(b.Y0, b.Y1), max(b.Y0, b.Y1)
			mb = mediaBox{x0: x0, y0: y0, x1: x1, y1: y1}
		}
		runs, rerr := doc.PageTextRuns(i + 1)
		if rerr != nil {
			return nil, 0, rerr
		}
		imgs := doc.PageImages(i + 1)
		if imgs < 0 {
			return nil, 0, errors.New("failed to inspect PDF page images")
		}
		if lim.MaxImagesPerPage > 0 && imgs > lim.MaxImagesPerPage {
			imgs = lim.MaxImagesPerPage
		}
		if err := enc.AddPage(workerwire.PageMeta{
			Box:    [4]float64{mb.x0, mb.y0, mb.x1, mb.y1},
			Runs:   runs,
			Images: imgs,
		}); err != nil {
			return nil, 0, err
		}
	}
	raw, err := enc.Bytes()
	return raw, pageCount, err
}
