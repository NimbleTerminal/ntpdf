// Copyright (c) 2026 Neomantra Corp
// SPDX-License-Identifier: MIT

package render

import (
	"bytes"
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

	"github.com/ledongthuc/pdf"
	"nimbleterminal.dev/ntmediabox"
	"nimbleterminal.dev/ntpdf"
	"nimbleterminal.dev/ntpdf/internal/workerwire"
	"nimbleterminal.dev/ntpdf/native"
	"nimbleterminal.dev/ntpdf/native/content"
	"nimbleterminal.dev/ntpdf/native/cos"
)

const maxWorkerOpenMetaBytes = 8 << 10

// ConfinedWorkerConfig configures an OS-confined ntmediabox + ntconfine worker
// process running the pure-Go PDF renderer under a closed-by-default
// native.Profile.
type ConfinedWorkerConfig struct {
	// WorkerPath is the worker executable path. When empty, os.Executable() is used.
	WorkerPath string
	// WorkerArgs are arguments passed to WorkerPath to enter ServeWorker mode.
	WorkerArgs []string
	// StagePath is the Linux Landlock + seccomp stage binary ("ntconfine-stage").
	StagePath string
	// StageArgs are optional prefix arguments passed to StagePath.
	StageArgs []string
	// AllowUnsandboxed permits running in an isolated child process without kernel
	// confinement when Landlock/seccomp or sandbox-exec is unavailable. Closed (false)
	// by default so missing kernel confinement fails closed.
	AllowUnsandboxed bool
	// Profile configures requested capability gates and budgets.
	Profile native.Profile
	// MaxRenderDPI optionally clamps per-call DPI when > 0.
	MaxRenderDPI int
	// Start overrides subprocess launch (for tests with in-memory pipes); trusted
	// callers must supply a closable transport and cleanup function.
	Start func(cfg ConfinedWorkerConfig) (io.ReadWriteCloser, func() error, error)
}

type workerOpenMeta struct {
	Profile      native.Profile `json:"profile"`
	MaxRenderDPI int            `json:"max-render-dpi,omitempty"`
}

// WorkerRendererFactory returns an ntpdf.RendererFactory that opens and renders
// PDFs inside a separate OS-confined ntmediabox worker process under
// cfg.Profile. Failures fail closed without host-process fallback.
func WorkerRendererFactory(cfg ConfinedWorkerConfig) ntpdf.RendererFactory {
	budget := cfg.Profile.Budget.Effective()
	if budget.MaxFileBytes <= 0 || budget.MaxFileBytes > ntmediabox.MaxRenderDataBytes {
		budget.MaxFileBytes = ntmediabox.MaxRenderDataBytes
	}
	if budget.MaxImagePixels <= 0 || budget.MaxImagePixels > ntmediabox.MaxRenderPixels {
		budget.MaxImagePixels = ntmediabox.MaxRenderPixels
	}
	cfg.Profile.Budget = budget

	return func(name string, data []byte) (renderer ntpdf.Renderer, err error) {
		defer func() {
			if rec := recover(); rec != nil {
				err = native.RecoverPanic("render.WorkerRendererFactory", rec)
			}
			if err != nil {
				err = workerwire.WrapConfinedError(err)
			}
		}()
		if len(data) == 0 {
			return nil, fmt.Errorf("confined pdf worker Open %q: empty data", name)
		}
		if int64(len(data)) > budget.MaxFileBytes || len(data) > ntmediabox.MaxRenderDataBytes {
			return nil, fmt.Errorf("confined pdf worker Open %q: %d bytes exceeds limit %d", name, len(data), budget.MaxFileBytes)
		}
		if err := cfg.Profile.Validate(); err != nil {
			return nil, err
		}

		startFn := cfg.Start
		if startFn == nil {
			startFn = defaultStartConfinedWorker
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
		metaBytes, err := json.Marshal(workerOpenMeta{
			Profile:      cfg.Profile,
			MaxRenderDPI: cfg.MaxRenderDPI,
		})
		if err != nil {
			return nil, err
		}

		ctx, cancel := context.WithTimeout(context.Background(), budget.Timeout)
		defer cancel()
		resp, err := client.Do(ctx, ntmediabox.RenderRequest{
			Meta:      metaBytes,
			Kind:      "pdf-open",
			Name:      name,
			MaxPixels: int(budget.MaxImagePixels),
			Data:      data,
		})
		if err != nil {
			_ = client.Close()
			_ = killAndClose()
			return nil, err
		}
		workerPages, err := workerwire.DecodePages(resp.Meta, workerwire.Limits{
			MaxPages: budget.MaxPages,
		})
		if err != nil {
			_ = client.Close()
			_ = killAndClose()
			return nil, err
		}
		if resp.Ended || resp.Pages != len(workerPages) || resp.Pages < 1 || resp.Pages > budget.MaxPages {
			_ = client.Close()
			_ = killAndClose()
			return nil, errors.New("confined pdf worker: invalid open response")
		}
		opened = true
		return &confinedClientRenderer{
			client:          client,
			closeFn:         killAndClose,
			workerPages:     workerPages,
			pages:           resp.Pages,
			timeout:         budget.Timeout,
			maxRenderPixels: int(budget.MaxImagePixels),
			maxRenderDPI:    cfg.MaxRenderDPI,
		}, nil
	}
}

func defaultStartConfinedWorker(cfg ConfinedWorkerConfig) (io.ReadWriteCloser, func() error, error) {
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

type confinedClientRenderer struct {
	mu              sync.Mutex
	client          *ntmediabox.RenderClient
	closeFn         func() error
	workerPages     []workerwire.PageMeta
	pages           int
	timeout         time.Duration
	maxRenderPixels int
	maxRenderDPI    int
	stopped         bool
	closed          bool
}

func (r *confinedClientRenderer) WorkerPages() []workerwire.PageMeta { return r.workerPages }

func (r *confinedClientRenderer) RenderPage(pageNum, dpi int) (image.Image, error) {
	return r.RenderPageContext(context.Background(), pageNum, dpi)
}

func (r *confinedClientRenderer) RenderPageContext(ctx context.Context, pageNum, dpi int) (image.Image, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	r.mu.Lock()
	if r.stopped {
		r.mu.Unlock()
		return nil, ntpdf.ErrRendererStopped
	}
	if r.closed || r.client == nil {
		r.mu.Unlock()
		return nil, errors.New("confined pdf worker closed")
	}
	client := r.client
	r.mu.Unlock()

	ctx, cancel := context.WithTimeout(ctx, r.timeout)
	defer cancel()
	if err := ctx.Err(); err != nil {
		r.stop()
		return nil, err
	}
	if pageNum < 1 || pageNum > r.pages {
		return nil, fmt.Errorf("invalid page %d (1..%d)", pageNum, r.pages)
	}
	if dpi <= 0 {
		dpi = ntpdf.DefaultRenderDPI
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
			return nil, ctx.Err()
		}
		return nil, err
	}
	if resp.Ended || resp.Image == nil || resp.Page != pageNum {
		r.stop()
		return nil, errors.New("confined pdf worker: invalid render response")
	}
	return resp.Image, nil
}

func (r *confinedClientRenderer) stop() {
	r.mu.Lock()
	r.stopped = true
	r.mu.Unlock()
	_ = r.client.Close()
}

func (r *confinedClientRenderer) Close() error {
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return nil
	}
	r.closed = true
	client, closeFn := r.client, r.closeFn
	r.mu.Unlock()
	if client != nil {
		_ = client.Close()
	}
	if closeFn != nil {
		return closeFn()
	}
	return nil
}

// ServeWorker runs the confined child-process side of the PDF renderer over conn.
//
// Security perimeter guarantees:
//   - Wire Meta payloads are capped to 8 KiB and parsed with json.Decoder.DisallowUnknownFields()
//     so unknown or malformed fields fail closed.
//   - Requested profiles are intersected monotonically via native.IntersectProfiles(serving, req),
//     so an untrusted peer can tighten gates/budgets but can NEVER open gates, disable
//     RefuseActiveContent, or raise any resource cap.
//   - Rendered images are validated against ntmediabox.MaxRenderSide and MaxImagePixels before
//     wire serialization.
func ServeWorker(conn io.ReadWriter, servingProfile native.Profile) error {
	if err := servingProfile.Validate(); err != nil {
		return err
	}
	servingProfile.Budget = servingProfile.Budget.Effective()
	if servingProfile.Budget.MaxFileBytes > ntmediabox.MaxRenderDataBytes {
		servingProfile.Budget.MaxFileBytes = ntmediabox.MaxRenderDataBytes
	}
	if servingProfile.Budget.MaxImagePixels > ntmediabox.MaxRenderPixels {
		servingProfile.Budget.MaxImagePixels = ntmediabox.MaxRenderPixels
	}
	h := &confinedWorkerHandler{
		servingProfile: servingProfile,
	}
	return ntmediabox.ServeRender(conn, h)
}

type confinedWorkerHandler struct {
	servingProfile native.Profile

	r            Renderer
	activeProf   native.Profile
	maxRenderDPI int
	pages        int
}

func decodeWorkerOpenMeta(raw []byte) (workerOpenMeta, error) {
	if len(raw) > maxWorkerOpenMetaBytes {
		return workerOpenMeta{}, errors.New("worker open metadata exceeds byte cap")
	}
	var m workerOpenMeta
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&m); err != nil {
		return workerOpenMeta{}, fmt.Errorf("invalid worker open metadata: %w", err)
	}
	if _, err := dec.Token(); err != io.EOF {
		return workerOpenMeta{}, errors.New("trailing data in worker open metadata")
	}
	if err := m.Profile.Validate(); err != nil {
		return workerOpenMeta{}, err
	}
	return m, nil
}

func (h *confinedWorkerHandler) Handle(req ntmediabox.RenderRequest) (resp ntmediabox.RenderResponse, err error) {
	defer func() {
		if rec := recover(); rec != nil {
			resp = ntmediabox.RenderResponse{Ended: true}
			err = native.RecoverPanic("render.ServeWorker", rec)
		}
		if err != nil {
			err = errors.New(ntpdf.SanitizeForTerminal(err.Error()))
		}
	}()

	switch req.Kind {
	case "pdf-open":
		if h.r != nil {
			_ = h.r.Close()
			h.r = nil
		}
		effProf := h.servingProfile
		maxDPI := 0

		if len(req.Meta) > 0 {
			m, merr := decodeWorkerOpenMeta(req.Meta)
			if merr != nil {
				return ntmediabox.RenderResponse{Ended: true}, merr
			}
			effProf = native.IntersectProfiles(h.servingProfile, m.Profile)
			if m.MaxRenderDPI > 0 {
				maxDPI = m.MaxRenderDPI
			}
		}
		if req.MaxPixels > 0 && int64(req.MaxPixels) < effProf.Budget.MaxImagePixels {
			effProf.Budget.MaxImagePixels = int64(req.MaxPixels)
		}
		if int64(len(req.Data)) == 0 || int64(len(req.Data)) > effProf.Budget.MaxFileBytes {
			return ntmediabox.RenderResponse{Ended: true}, errors.New("pdf size out of worker budget")
		}

		// Open and validate once under the shared pdf-open context so
		// RefuseActiveContent, MaxPages, Timeout, and MaxInflatedBytes are
		// enforced across the entire open operation without re-parsing twice.
		ctx, cancel := context.WithTimeout(context.Background(), effProf.Budget.Timeout)
		defer cancel()

		r, inv, oerr := openValidatedForWorker(ctx, req.Name, req.Data, effProf)
		if oerr != nil {
			return ntmediabox.RenderResponse{Ended: true}, oerr
		}
		metaBytes, merr := buildConfinedWorkerMeta(ctx, req.Data, r, inv, effProf.Budget)
		if merr != nil {
			_ = r.Close()
			return ntmediabox.RenderResponse{Ended: true}, merr
		}
		if cerr := ctx.Err(); cerr != nil {
			_ = r.Close()
			return ntmediabox.RenderResponse{Ended: true}, cerr
		}
		h.r = r
		h.activeProf = effProf
		h.maxRenderDPI = maxDPI
		h.pages = inv
		return ntmediabox.RenderResponse{Meta: metaBytes, Pages: inv}, nil

	case "pdf-render":
		if h.r == nil {
			return ntmediabox.RenderResponse{Ended: true}, errors.New("no PDF open in worker")
		}
		if req.Page < 1 || req.Page > h.pages {
			return ntmediabox.RenderResponse{}, errors.New("invalid PDF page")
		}
		dpi := req.DPI
		if dpi <= 0 {
			dpi = ntpdf.DefaultRenderDPI
		}
		if h.maxRenderDPI > 0 && dpi > h.maxRenderDPI {
			dpi = h.maxRenderDPI
		}
		ctx, cancel := context.WithTimeout(context.Background(), h.activeProf.Budget.Timeout)
		defer cancel()

		res, rerr := h.r.RenderPage(ctx, req.Page, Options{DPI: dpi})
		if rerr != nil {
			return ntmediabox.RenderResponse{}, rerr
		}
		if res.Image == nil {
			return ntmediabox.RenderResponse{}, errors.New("empty rendered image")
		}
		b := res.Image.Bounds()
		w, hPx := b.Dx(), b.Dy()
		maxPix := h.activeProf.Budget.MaxImagePixels
		if req.MaxPixels > 0 && int64(req.MaxPixels) < maxPix {
			maxPix = int64(req.MaxPixels)
		}
		if w <= 0 || hPx <= 0 || w > ntmediabox.MaxRenderSide || hPx > ntmediabox.MaxRenderSide || int64(w) > maxPix/int64(hPx) {
			return ntmediabox.RenderResponse{}, errors.New("rendered image exceeds worker pixel bounds")
		}
		return ntmediabox.RenderResponse{
			Page:  req.Page,
			Image: res.Image,
		}, nil

	default:
		return ntmediabox.RenderResponse{Ended: true}, fmt.Errorf("unknown pdf worker request %q", req.Kind)
	}
}

func (h *confinedWorkerHandler) Close() error {
	if h.r != nil {
		err := h.r.Close()
		h.r = nil
		return err
	}
	return nil
}

// ValidateAndCountPages performs pure-Go upfront security preflight before a
// confined worker opens a document:
//   - If RefuseActiveContent is set on prof, active content (JavaScript, XFA,
//     Launch, 3D, Multimedia) is refused immediately.
//   - Page count is bounded against prof.Budget.MaxPages.
func ValidateAndCountPages(ctx context.Context, data []byte, prof native.Profile) (int, error) {
	nr, pages, err := openValidatedForWorker(ctx, "worker-preflight", data, prof)
	if err != nil {
		return 0, err
	}
	_ = nr.Close()
	return pages, nil
}

func openValidatedForWorker(ctx context.Context, name string, data []byte, prof native.Profile) (Renderer, int, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	budget := prof.Budget.Effective()
	if budget.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, budget.Timeout)
		defer cancel()
	}
	nr, err := openWithContext(ctx, name, data, prof)
	if err != nil {
		return nil, 0, err
	}
	okClose := false
	defer func() {
		if !okClose {
			_ = nr.Close()
		}
	}()

	insp, ok := nr.(Inspector)
	if !ok {
		return nil, 0, errors.New("missing inspector")
	}
	if prof.RefuseActiveContent {
		if inv := insp.Inventory(); inv != nil {
			for _, u := range inv.Document {
				if info, ok := native.Lookup(u.Feature); ok && info.Gate == native.GateForbidden {
					return nil, 0, native.Decline("active content refused by profile", u.Feature)
				}
			}
		}
	}
	st := insp.Structure()
	if st.PageCount > 0 {
		if st.PageCount > prof.Budget.MaxPages {
			return nil, 0, fmt.Errorf("page count %d exceeds MaxPages=%d", st.PageCount, prof.Budget.MaxPages)
		}
		okClose = true
		return nr, st.PageCount, nil
	}
	// Surface deferred document-level decline (e.g. broken-xref under strict/safe profile).
	_, rerr := nr.RenderPage(ctx, 1, Options{DPI: 72})
	if rerr != nil {
		return nil, 0, rerr
	}
	okClose = true
	return nr, 1, nil
}

func buildConfinedWorkerMeta(ctx context.Context, _ []byte, r Renderer, pageCount int, budget native.Budget) ([]byte, error) {
	wireLimits := workerwire.Limits{
		MaxPages:         budget.MaxPages,
		MaxImagesPerPage: workerwire.MaxImagesPerPage,
	}
	enc, err := workerwire.NewEncoder(pageCount, wireLimits)
	if err != nil {
		return nil, err
	}

	nr, _ := r.(*nativeRenderer)
	if nr != nil && nr.openDec != nil {
		return nil, nr.openDec
	}
	if nr != nil && nr.doc != nil && nr.doc.COS() != nil && nr.doc.COS().Tracker() != nil {
		ctx = cos.WithExistingStreamTracker(ctx, nr.doc.COS().Tracker())
	} else {
		ctx = cos.WithStreamTracker(ctx, budget.Effective())
	}

	var stPages int
	var insp Inspector
	if v, ok := r.(Inspector); ok {
		insp = v
		stPages = len(insp.Structure().Pages)
	}

	for i := 0; i < pageCount; i++ {
		if ctx != nil {
			if cerr := ctx.Err(); cerr != nil {
				return nil, cerr
			}
		}
		box := [4]float64{0, 0, 612, 792}
		if insp != nil && i < stPages {
			pi := insp.Structure().Pages[i]
			mb := pi.MediaBox
			if mb.Empty() {
				mb = pi.CropBox
			}
			if !mb.Empty() {
				mb = mb.Normalize()
				box = [4]float64{mb.X0, mb.Y0, mb.X1, mb.Y1}
			}
			if nr != nil && nr.doc != nil {
				if !nr.profile.SupportsAndAllows(native.FeatureText) && nr.inv != nil {
					if dec := nr.inv.DeclinedForPage(i+1, nr.profile); len(dec) > 0 {
						return nil, native.Decline("unsupported or disallowed page features", dec...)
					}
				}
				pe, err := enc.BeginPage(box)
				if err != nil {
					return nil, err
				}
				imgs, serr := content.StreamPageMetadata(
					ctx,
					nr.doc,
					i+1,
					nr.profile,
					workerwire.MaxImagesPerPage,
					func(fontName string, fontSize, x, y, w float64, unicode string) error {
						return pe.AddRun(pdf.Text{
							Font:     fontName,
							FontSize: fontSize,
							X:        x,
							Y:        y,
							W:        w,
							S:        unicode,
						})
					},
				)
				if serr != nil {
					return nil, serr
				}
				if err := pe.Finish(imgs); err != nil {
					return nil, err
				}
				continue
			}
			dl, derr := insp.DisplayList(ctx, i+1)
			if derr != nil {
				return nil, derr
			}
			if err := workerwire.StreamDisplayListPageMeta(dl, box, workerwire.MaxImagesPerPage, enc); err != nil {
				return nil, err
			}
			continue
		}
		if err := enc.AddPage(workerwire.PageMeta{Box: box}); err != nil {
			return nil, err
		}
	}
	if ctx != nil {
		if cerr := ctx.Err(); cerr != nil {
			return nil, cerr
		}
	}
	return enc.Bytes()
}
