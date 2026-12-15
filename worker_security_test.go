//go:build !js && !wasm

package ntpdf

import (
	"context"
	"errors"
	"image"
	"image/color"
	"io"
	"math"
	"net"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/ledongthuc/pdf"
	"nimbleterminal.dev/ntmediabox"
)

func testWorkerMetadata(t *testing.T) []byte {
	t.Helper()
	data, err := encodeWorkerPages([]pdfPage{{media: defaultMediaBox(), runs: []pdf.Text{{X: 50, Y: 700, FontSize: 12, W: 50, S: "Worker text"}}}}, Limits{})
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func responseWorkerFactory(t *testing.T, timeout time.Duration, handler ntmediabox.RenderFunc) (RendererFactory, *atomic.Int32) {
	t.Helper()
	killed := new(atomic.Int32)
	return WorkerRendererFactory(WorkerConfig{Timeout: timeout, Start: func(WorkerConfig) (io.ReadWriteCloser, func() error, error) {
		a, b := net.Pipe()
		go func() { defer b.Close(); _ = ntmediabox.ServeRender(b, handler) }()
		return a, func() error { killed.Add(1); return a.Close() }, nil
	}}), killed
}

func TestWorkerMetadataAvoidsHostParsing(t *testing.T) {
	meta := testWorkerMetadata(t)
	factory, killed := responseWorkerFactory(t, time.Second, func(ntmediabox.RenderRequest) (ntmediabox.RenderResponse, error) {
		return ntmediabox.RenderResponse{Pages: 1, Meta: meta}, nil
	})
	// Invalid source bytes prove that the host consumes metadata, rather than
	// parsing the PDF; withLimits must preserve this behavior in a real widget.
	m := NewWithConfig(Config{Cols: 80, Rows: 24, RendererFactory: factory})
	cmd := m.SetPDFData("worker.pdf", []byte("not a PDF"))
	m = driveCmd(m, cmd)
	if m.Err() != nil || m.NumPages() != 1 || !strings.Contains(m.TextView(80, 24), "Worker text") {
		t.Fatalf("confined load: %v, %q", m.Err(), m.TextView(80, 24))
	}
	if err := m.Close(); err != nil {
		t.Fatal(err)
	}
	if killed.Load() != 1 {
		t.Fatalf("cleanup called %d times", killed.Load())
	}
}

func TestWorkerFailureCannotFallBackToHost(t *testing.T) {
	source, err := os.ReadFile(repoTestdata(t, "Example.pdf"))
	if err != nil {
		t.Fatal(err)
	}
	for name, meta := range map[string][]byte{
		"missing": nil, "malformed": []byte(`{"version":1}`), "version": []byte(`{"version":99,"pages":[{"box":[0,0,1,1]}]}`),
		"images": []byte(`{"version":1,"pages":[{"box":[0,0,1,1],"images":999999}]}`),
		"box":    []byte(`{"version":1,"pages":[{"box":[0,0,0,1]}]}`),
	} {
		t.Run(name, func(t *testing.T) {
			factory, killed := responseWorkerFactory(t, time.Second, func(ntmediabox.RenderRequest) (ntmediabox.RenderResponse, error) {
				return ntmediabox.RenderResponse{Pages: 1, Meta: meta}, nil
			})
			if _, ok := runLoadFromBytes("valid.pdf", source, 1, factory, Limits{}).(pdfErrMsg); !ok {
				t.Fatal("worker failure fell back to host parsing")
			}
			if killed.Load() != 1 {
				t.Fatalf("cleanup called %d times", killed.Load())
			}
		})
	}
	factory := WorkerRendererFactory(WorkerConfig{Start: func(WorkerConfig) (io.ReadWriteCloser, func() error, error) { return nil, nil, os.ErrPermission }})
	if _, ok := runLoadFromBytes("valid.pdf", source, 1, factory, Limits{}).(pdfErrMsg); !ok {
		t.Fatal("startup failure fell back to host")
	}
}

func TestWorkerMetadataCollectionBounds(t *testing.T) {
	for _, data := range []string{
		`{"version":1,"pages":[` + strings.Repeat(`null,`, maxWorkerPages) + `null]}`,
		`{"version":1,"pages":[{"box":[0,0,1,1],"runs":[` + strings.Repeat(`null,`, maxWorkerRuns) + `null]}]}`,
		`{"version":1,"pages":[{"box":[0,0,1,1,2]}]}`,
		`{"version":1,"PAGES":[` + strings.Repeat(`null,`, maxWorkerPages) + `null]}`,
		`{"version":1,"pages":[{"box":[0,0,1,1],"runſ":[` + strings.Repeat(`null,`, maxWorkerRuns) + `null]}]}`,
		`{"version":1,"pages":[{"box":[0,0,1e300,1]}]}`,
		`{"version":1,"pages":[{"box":[0,0,1,1]}]} {}`,
	} {
		if _, err := decodeWorkerPages([]byte(data), Limits{}); err == nil {
			t.Fatal("accepted invalid metadata")
		}
	}
	if _, err := decodeWorkerPages(testWorkerMetadata(t), Limits{MaxPages: 1}); err != nil {
		t.Fatal(err)
	}
}

func TestWorkerTimeoutsAndCloseInterruptRPC(t *testing.T) {
	for _, operation := range []string{"open", "render", "close"} {
		t.Run(operation, func(t *testing.T) {
			started, release := make(chan struct{}), make(chan struct{})
			defer close(release)
			meta := testWorkerMetadata(t)
			timeout := 40 * time.Millisecond
			if operation == "close" {
				timeout = time.Minute
			}
			factory, killed := responseWorkerFactory(t, timeout, func(req ntmediabox.RenderRequest) (ntmediabox.RenderResponse, error) {
				if req.Kind == "pdf-open" && operation != "open" {
					return ntmediabox.RenderResponse{Pages: 1, Meta: meta}, nil
				}
				close(started)
				<-release
				return ntmediabox.RenderResponse{}, nil
			})
			if operation == "open" {
				_, err := factory("hung.pdf", []byte("source"))
				if !errors.Is(err, context.DeadlineExceeded) {
					t.Fatalf("open: %v", err)
				}
			} else {
				r, err := factory("hung.pdf", []byte("source"))
				if err != nil {
					t.Fatal(err)
				}
				defer r.Close()
				done := make(chan error, 1)
				go func() { _, err := r.RenderPage(1, 72); done <- err }()
				select {
				case <-started:
				case <-time.After(time.Second):
					t.Fatal("render did not start")
				}
				if operation == "close" {
					closed := make(chan error, 1)
					go func() { closed <- r.Close() }()
					select {
					case err := <-closed:
						if err != nil {
							t.Fatal(err)
						}
					case <-time.After(time.Second):
						t.Fatal("Close blocked behind RPC")
					}
				}
				select {
				case err := <-done:
					if err == nil {
						t.Fatal("blocked RPC succeeded")
					}
					if operation == "render" && !errors.Is(err, context.DeadlineExceeded) {
						t.Fatalf("render: %v", err)
					}
				case <-time.After(time.Second):
					t.Fatal("RPC was not interrupted")
				}
			}
			if killed.Load() != 1 {
				t.Fatalf("cleanup called %d times", killed.Load())
			}
		})
	}
}

// At must never be reached when the dimensions are over budget: converting
// this synthetic image would allocate/copy before the transport could reject it.
type budgetImage struct{ bounds image.Rectangle }

func (b budgetImage) Bounds() image.Rectangle { return b.bounds }
func (b budgetImage) ColorModel() color.Model { return color.RGBAModel }
func (b budgetImage) At(int, int) color.Color { panic("converted over-budget image") }

type imageWorkerRenderer struct {
	image image.Image
	dpi   int
}

func (r *imageWorkerRenderer) RenderPage(_, dpi int) (image.Image, error) {
	r.dpi = dpi
	return r.image, nil
}
func (r *imageWorkerRenderer) Close() error { return nil }

func TestWorkerSessionLimitsAndRecoverableImageBudget(t *testing.T) {
	source := buildSlowRenderPDF()
	r := &imageWorkerRenderer{image: budgetImage{image.Rect(0, 0, 3, 3)}}
	limits := Limits{}
	limits.applyDefaults()
	h := &pdfWorkerHandler{limits: limits, factory: func(string, []byte) (Renderer, error) { return r, nil }}
	defer h.Close()
	_, err := h.Handle(ntmediabox.RenderRequest{Kind: "pdf-open", Data: source, MaxPixels: 4, Meta: []byte(`{"MaxRenderDPI":80}`)})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.Handle(ntmediabox.RenderRequest{Kind: "pdf-render", Page: 1, DPI: 300, MaxPixels: 100}); err == nil {
		t.Fatal("session image budget ignored")
	}
	if r.dpi != 80 {
		t.Fatalf("DPI=%d", r.dpi)
	}
	r.image = image.NewRGBA(image.Rect(0, 0, 1, 1))
	if _, err := h.Handle(ntmediabox.RenderRequest{Kind: "pdf-render", Page: 1, DPI: 300}); err != nil {
		t.Fatalf("session lost after recoverable error: %v", err)
	}
	if _, err := h.Handle(ntmediabox.RenderRequest{Kind: "pdf-render", Page: 0}); err == nil {
		t.Fatal("invalid page accepted")
	}
}

func TestPDFReadEnforcesByteBudget(t *testing.T) {
	for _, tc := range []struct {
		source string
		fail   bool
	}{{"abc", false}, {"abcd", false}, {"abcde", true}} {
		data, err := readPDFBytes(strings.NewReader(tc.source), 4)
		if (err != nil) != tc.fail {
			t.Fatalf("read %q: %q, %v", tc.source, data, err)
		}
		if err == nil && string(data) != tc.source {
			t.Fatalf("read truncated %q", tc.source)
		}
	}
}

func FuzzDecodeWorkerPages(f *testing.F) {
	f.Add([]byte(`{"version":1,"pages":[{"box":[0,0,612,792],"images":1,"runs":[{"Font":"Sans","FontSize":12,"X":50,"Y":700,"W":60,"S":"text\u001b\u202e"}]}]}`), uint8(10), uint16(4))
	f.Add([]byte(`{"version":99,"pages":null}`), uint8(0), uint16(0))
	f.Add([]byte(`{"version":1,"PAGES":[{"box":[0,0,1,1],"runſ":[null]}]}`), uint8(1), uint16(1))
	f.Fuzz(func(t *testing.T, data []byte, pageCap uint8, imageCap uint16) {
		limits := Limits{MaxPages: int(pageCap) - 1, MaxImagesPerPage: int(imageCap) - 1}
		pages, err := decodeWorkerPages(data, limits)
		if err != nil {
			return
		}
		maxPages, maxImages := maxWorkerPages, maxWorkerImagesPerPage
		if limits.MaxPages > 0 {
			maxPages = min(maxPages, limits.MaxPages)
		}
		if limits.MaxImagesPerPage > 0 {
			maxImages = min(maxImages, limits.MaxImagesPerPage)
		}
		if len(pages) == 0 || len(pages) > maxPages {
			t.Fatalf("invalid decoded page count %d", len(pages))
		}
		finite := func(v float64) bool { return !math.IsNaN(v) && !math.IsInf(v, 0) && math.Abs(v) <= 1e9 }
		runs := 0
		for _, p := range pages {
			for _, v := range []float64{p.media.x0, p.media.y0, p.media.x1, p.media.y1} {
				if !finite(v) {
					t.Fatal("invalid page coordinate")
				}
			}
			if p.media.width() <= 0 || p.media.height() <= 0 || p.imageCount < 0 || p.imageCount > maxImages {
				t.Fatal("invalid page geometry or image count")
			}
			runs += len(p.runs)
			for _, r := range p.runs {
				if !finite(r.X) || !finite(r.Y) || !finite(r.W) || !finite(r.FontSize) || len(r.Font) > 4096 || len(r.S) > 64<<10 || !utf8.ValidString(r.Font) || !utf8.ValidString(r.S) {
					t.Fatal("invalid accepted text run")
				}
			}
		}
		if runs > maxWorkerRuns {
			t.Fatal("accepted excessive text runs")
		}
	})
}

type ctxBlockingWorkerRenderer struct{}

func (ctxBlockingWorkerRenderer) RenderPage(int, int) (image.Image, error) {
	return nil, errors.New("unexpected RenderPage without context")
}

func (ctxBlockingWorkerRenderer) RenderPageContext(ctx context.Context, _, _ int) (image.Image, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

func (ctxBlockingWorkerRenderer) Close() error { return nil }

func TestWorkerHandlerEnforcesRenderDeadline(t *testing.T) {
	source := buildSlowRenderPDF()
	limits := Limits{}
	limits.applyDefaults()
	h := &pdfWorkerHandler{
		limits:  limits,
		timeout: 30 * time.Millisecond,
		factory: func(string, []byte) (Renderer, error) { return ctxBlockingWorkerRenderer{}, nil },
	}
	defer h.Close()
	if _, err := h.Handle(ntmediabox.RenderRequest{Kind: "pdf-open", Data: source}); err != nil {
		t.Fatal(err)
	}
	_, err := h.Handle(ntmediabox.RenderRequest{Kind: "pdf-render", Page: 1, DPI: 72})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected worker render deadline exceeded, got %v", err)
	}
}

func TestCloseAndDisposeDuringInFlightWorkerLoadReleaseWorker(t *testing.T) {
	meta := testWorkerMetadata(t)
	for _, action := range []string{"close", "dispose", "supersede"} {
		t.Run(action, func(t *testing.T) {
			started := make(chan struct{})
			release := make(chan struct{})
			factory, killed := responseWorkerFactory(t, time.Second, func(ntmediabox.RenderRequest) (ntmediabox.RenderResponse, error) {
				close(started)
				<-release
				return ntmediabox.RenderResponse{Pages: 1, Meta: meta}, nil
			})
			m := NewWithConfig(Config{Cols: 80, Rows: 24, RendererFactory: factory})
			cmd := m.SetPDFData("first.pdf", []byte("%PDF-1.4"))
			done := make(chan any, 1)
			go func() {
				done <- cmd()
			}()
			<-started
			switch action {
			case "close":
				if err := m.Close(); err != nil {
					t.Fatal(err)
				}
			case "dispose":
				_ = m.Dispose()
			case "supersede":
				_ = m.SetPDFData("second.pdf", []byte("%PDF-1.4"))
			}
			close(release)
			// Wait for the in-flight load Cmd to finish without feeding its
			// result into m.Update; finishTrackedLoad must still close and
			// reap the superseded worker.
			<-done
			if killed.Load() != 1 {
				t.Fatalf("expected superseded worker cleanup called once, got %d", killed.Load())
			}
			_ = m.Close()
		})
	}
}
