//go:build !js && !wasm

package ntpdf

import (
	"bytes"
	"compress/lzw"
	"compress/zlib"
	"context"
	"errors"
	"fmt"
	"image"
	"image/color"
	"io"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"nimbleterminal.dev/ntmediabox"
)

func init() {
	if len(os.Args) >= 2 && os.Args[1] == "--ntpdf-test-worker" {
		conn := ntmediabox.WorkerConn()
		defer conn.Close()
		if err := ServeWorkerWithFactory(conn, Limits{}, func(name string, data []byte) (Renderer, error) {
			return &stubWorkerPDFRenderer{}, nil
		}); err != nil {
			os.Exit(1)
		}
		os.Exit(0)
	}
}

type stubWorkerPDFRenderer struct {
	hang bool
}

func (s *stubWorkerPDFRenderer) RenderPage(pageNum, dpi int) (image.Image, error) {
	if s.hang {
		time.Sleep(5 * time.Second)
	}
	img := image.NewRGBA(image.Rect(0, 0, 8, 6))
	img.SetRGBA(0, 0, color.RGBA{R: uint8(pageNum), G: uint8(dpi & 0xff), B: 42, A: 255})
	return img, nil
}

func (s *stubWorkerPDFRenderer) Close() error { return nil }

func TestWorkerRendererInMemoryPipeAndCancel(t *testing.T) {
	data, err := os.ReadFile(repoTestdata(t, "Example.pdf"))
	if err != nil {
		t.Fatal(err)
	}
	hangNext := false
	factory := WorkerRendererFactory(WorkerConfig{
		Start: func(cfg WorkerConfig) (io.ReadWriteCloser, func() error, error) {
			a, b := net.Pipe()
			go ServeWorkerWithFactory(b, cfg.Limits, func(name string, data []byte) (Renderer, error) {
				return &stubWorkerPDFRenderer{hang: hangNext}, nil
			})
			return a, func() error { return a.Close() }, nil
		},
	})

	r, err := factory("doc.pdf", data)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()

	img, err := RenderPageContext(context.Background(), r, 2, 144)
	if err != nil {
		t.Fatal(err)
	}
	rgba, ok := img.(*image.RGBA)
	if !ok || rgba.Bounds() != image.Rect(0, 0, 8, 6) || rgba.RGBAAt(0, 0) != (color.RGBA{R: 2, G: 144, B: 42, A: 255}) {
		t.Fatalf("unexpected rendered page: %T %v %v", img, img.Bounds(), rgba.RGBAAt(0, 0))
	}

	// Cancel a render and verify ErrRendererStopped on subsequent calls.
	_ = r.Close()
	hangNext = true
	r2, err := factory("doc.pdf", data)
	if err != nil {
		t.Fatal(err)
	}
	defer r2.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	_, err = RenderPageContext(ctx, r2, 1, 72)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected DeadlineExceeded, got %v", err)
	}
	if _, err := RenderPageContext(context.Background(), r2, 1, 72); !errors.Is(err, ErrRendererStopped) {
		t.Fatalf("expected ErrRendererStopped after cancel, got %v", err)
	}
}

func TestWorkerRendererSandboxedSubprocess(t *testing.T) {
	sup := ntmediabox.Probe()
	if !sup.Available && runtime.GOOS != "windows" {
		t.Skipf("sandbox unavailable: %s", sup.Detail)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cfg := WorkerConfig{
		WorkerPath:       exe,
		WorkerArgs:       []string{"--ntpdf-test-worker"},
		AllowUnsandboxed: !sup.Available,
	}
	if runtime.GOOS == "linux" {
		// On Linux in tests, if ntconfine-stage isn't built beside test binary, use in-memory pipe or stage if pure Go.
		if _, err := ntmediabox.ResolveSibling(ntmediabox.DefaultStageBinary); err != nil {
			t.Skip("ntconfine-stage not beside test binary on Linux")
		}
	}
	data, err := os.ReadFile(repoTestdata(t, "Example.pdf"))
	if err != nil {
		t.Fatal(err)
	}
	factory := WorkerRendererFactory(cfg)
	r, err := factory("sandboxed.pdf", data)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()

	img, err := r.RenderPage(3, 96)
	if err != nil {
		t.Fatal(err)
	}
	if img.Bounds() != image.Rect(0, 0, 8, 6) {
		t.Fatalf("unexpected bounds: %v", img.Bounds())
	}
}

func TestWorkerTextModeCJKPredefinedCMap(t *testing.T) {
	cjkPath := filepath.Join("conformance", "testdata", "micro", "37-text-cjk-predefined-cmap.pdf")
	cjkPDF, err := os.ReadFile(cjkPath)
	if err != nil {
		t.Fatalf("read %s: %v", cjkPath, err)
	}
	for _, tc := range []struct {
		name    string
		factory RendererFactory
	}{
		{"nil-factory", nil},
		{"explicit-default-factory", DefaultRendererFactory()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			factory := WorkerRendererFactory(WorkerConfig{
				Start: func(cfg WorkerConfig) (io.ReadWriteCloser, func() error, error) {
					a, b := net.Pipe()
					done := make(chan struct{})
					go func() {
						defer close(done)
						defer b.Close()
						_ = ServeWorkerWithFactory(b, cfg.Limits, tc.factory)
					}()
					return a, func() error {
						_ = a.Close()
						<-done
						return nil
					}, nil
				},
			})
			m := NewWithConfig(Config{
				Cols:            80,
				Rows:            24,
				RendererFactory: factory,
			})
			defer m.Close()
			msg := m.SetPDFData("37-text-cjk-predefined-cmap.pdf", cjkPDF)()
			m, _ = m.Update(msg)
			if m.Err() != nil {
				t.Fatalf("SetPDFData(37-text-cjk-predefined-cmap.pdf): %v", m.Err())
			}
			if tv := m.TextView(80, 24); !strings.Contains(tv, "CJKＡＢ") {
				t.Fatalf("expected WorkerRendererFactory (%s) TextView to contain 'CJKＡＢ', got:\n%s", tc.name, tv)
			}
		})
	}
}

func TestCustomWorkerFactoryPreflightsLimitsBeforeInvokingFactory(t *testing.T) {
	data, err := os.ReadFile(repoTestdata(t, "Example.pdf")) // multi-page PDF
	if err != nil {
		t.Fatal(err)
	}
	factoryCalled := false
	factory := WorkerRendererFactory(WorkerConfig{
		Limits: Limits{MaxPages: 1},
		Start: func(cfg WorkerConfig) (io.ReadWriteCloser, func() error, error) {
			a, b := net.Pipe()
			done := make(chan struct{})
			go func() {
				defer close(done)
				defer b.Close()
				_ = ServeWorkerWithFactory(b, cfg.Limits, func(name string, raw []byte) (Renderer, error) {
					factoryCalled = true
					return &stubWorkerPDFRenderer{}, nil
				})
			}()
			return a, func() error {
				_ = a.Close()
				<-done
				return nil
			}, nil
		},
	})
	if _, err := factory("Example.pdf", data); err == nil {
		t.Fatal("expected multi-page PDF to fail MaxPages=1 preflight")
	}
	if factoryCalled {
		t.Fatal("custom worker factory was invoked before preflight rejected MaxPages")
	}

	// Verify whole-document MaxStreamBytes (on an unreferenced/image stream skipped
	// by page text metadata) and aggregate MaxInflatedBytes across multiple pages
	// are enforced BEFORE invoking a custom factory.
	flateStream := func(plain []byte) string {
		var z bytes.Buffer
		zw := zlib.NewWriter(&z)
		_, _ = zw.Write(plain)
		_ = zw.Close()
		comp := z.Bytes()
		return fmt.Sprintf("<< /Filter /FlateDecode /Length %d >>\nstream\n%s\nendstream", len(comp), comp)
	}
	imageStream := func(plain []byte) string {
		var z bytes.Buffer
		zw := zlib.NewWriter(&z)
		_, _ = zw.Write(plain)
		_ = zw.Close()
		comp := z.Bytes()
		return fmt.Sprintf("<< /Type /XObject /Subtype /Image /Width 64 /Height 64 /ColorSpace /DeviceGray /BitsPerComponent 8 /Filter /FlateDecode /Length %d >>\nstream\n%s\nendstream", len(comp), comp)
	}
	buildTestPDF := func(objects ...string) []byte {
		var buf bytes.Buffer
		buf.WriteString("%PDF-1.4\n")
		offsets := make([]int, len(objects))
		for i, obj := range objects {
			offsets[i] = buf.Len()
			fmt.Fprintf(&buf, "%d 0 obj\n%s\nendobj\n", i+1, obj)
		}
		xref := buf.Len()
		fmt.Fprintf(&buf, "xref\n0 %d\n0000000000 65535 f \n", len(objects)+1)
		for _, off := range offsets {
			fmt.Fprintf(&buf, "%010d 00000 n \n", off)
		}
		fmt.Fprintf(&buf, "trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", len(objects)+1, xref)
		return buf.Bytes()
	}

	// Case 1: Page content stream is tiny, but an image XObject stream inflates to 4096 bytes > MaxStreamBytes=1024.
	imgPayloadPDF := buildTestPDF(
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 100 100] /Resources << /XObject << /Im1 5 0 R >> >> /Contents 4 0 R >>",
		flateStream([]byte("q /Im1 Do Q")),
		imageStream(bytes.Repeat([]byte{0x80}, 4096)),
	)

	// Case 2: Two pages whose content streams each inflate to 512 bytes (fitting
	// MaxStreamBytes=1024 AND fitting MaxInflatedBytes=768 individually), while
	// their document-wide sum (1024 bytes) exceeds MaxInflatedBytes=768.
	page1Content := "BT /F1 12 Tf 10 50 Td (One) Tj ET "
	page1Content += strings.Repeat(" ", 512-len(page1Content))
	page2Content := "BT /F1 12 Tf 10 50 Td (Two) Tj ET "
	page2Content += strings.Repeat(" ", 512-len(page2Content))

	singlePage1PDF := buildTestPDF(
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 100 100] /Resources << /Font << /F1 4 0 R >> >> /Contents 5 0 R >>",
		"<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>",
		flateStream([]byte(page1Content)),
	)
	singlePage2PDF := buildTestPDF(
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 100 100] /Resources << /Font << /F1 4 0 R >> >> /Contents 5 0 R >>",
		"<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>",
		flateStream([]byte(page2Content)),
	)
	multiStreamPDF := buildTestPDF(
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [3 0 R 4 0 R] /Count 2 >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 100 100] /Resources << /Font << /F1 5 0 R >> >> /Contents 6 0 R >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 100 100] /Resources << /Font << /F1 5 0 R >> >> /Contents 7 0 R >>",
		"<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>",
		flateStream([]byte(page1Content)),
		flateStream([]byte(page2Content)),
	)

	// Verify either 512-byte page opens individually under MaxInflatedBytes=768.
	for idx, singlePDF := range [][]byte{singlePage1PDF, singlePage2PDF} {
		called := false
		wf := WorkerRendererFactory(WorkerConfig{
			Limits: Limits{MaxStreamBytes: 1024, MaxInflatedBytes: 768},
			Start: func(cfg WorkerConfig) (io.ReadWriteCloser, func() error, error) {
				a, b := net.Pipe()
				done := make(chan struct{})
				go func() {
					defer close(done)
					defer b.Close()
					_ = ServeWorkerWithFactory(b, cfg.Limits, func(name string, raw []byte) (Renderer, error) {
						called = true
						return &stubWorkerPDFRenderer{}, nil
					})
				}()
				return a, func() error {
					_ = a.Close()
					<-done
					return nil
				}, nil
			},
		})
		r, err := wf(fmt.Sprintf("single-%d.pdf", idx+1), singlePDF)
		if err != nil {
			t.Fatalf("expected single 512-byte page %d to pass MaxInflatedBytes=768, got %v", idx+1, err)
		}
		_ = r.Close()
		if !called {
			t.Fatalf("expected custom factory to be called for valid single page %d", idx+1)
		}
	}

	for _, tc := range []struct {
		name   string
		pdf    []byte
		limits Limits
	}{
		{
			name:   "image-stream-exceeds-MaxStreamBytes",
			pdf:    imgPayloadPDF,
			limits: Limits{MaxStreamBytes: 1024, MaxInflatedBytes: 16384},
		},
		{
			name:   "two-page-streams-exceed-MaxInflatedBytes",
			pdf:    multiStreamPDF,
			limits: Limits{MaxStreamBytes: 1024, MaxInflatedBytes: 768},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			called := false
			wf := WorkerRendererFactory(WorkerConfig{
				Limits: tc.limits,
				Start: func(cfg WorkerConfig) (io.ReadWriteCloser, func() error, error) {
					a, b := net.Pipe()
					done := make(chan struct{})
					go func() {
						defer close(done)
						defer b.Close()
						_ = ServeWorkerWithFactory(b, cfg.Limits, func(name string, raw []byte) (Renderer, error) {
							called = true
							return &stubWorkerPDFRenderer{}, nil
						})
					}()
					return a, func() error {
						_ = a.Close()
						<-done
						return nil
					}, nil
				},
			})
			if _, err := wf(tc.name+".pdf", tc.pdf); err == nil {
				t.Fatalf("expected %s to fail preflight", tc.name)
			}
			if called {
				t.Fatalf("custom worker factory was invoked before preflight rejected %s", tc.name)
			}
		})
	}
}

func TestBuildNativeWorkerMetaFinalPageCancellation(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("conformance", "testdata", "micro", "15-text-cid-tounicode.pdf"))
	if err != nil {
		t.Fatal(err)
	}
	lim := Limits{}
	lim.applyDefaults()
	r, err := openRendererWithPages("cid.pdf", data, nil, lim)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, _, err := buildNativeWorkerMeta(ctx, r, lim); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled from buildNativeWorkerMeta, got %v", err)
	}
}

func TestCustomWorkerFactorySupportsLZWAndEnforcesLZWBudget(t *testing.T) {
	var lzwStream bytes.Buffer
	lw := lzw.NewWriter(&lzwStream, lzw.MSB, 8)
	_, _ = lw.Write([]byte("BT /F1 12 Tf 20 100 Td (Worker metadata.) Tj ET"))
	_ = lw.Close()
	lzwBytes := lzwStream.Bytes()

	var buf bytes.Buffer
	buf.WriteString("%PDF-1.4\n")
	objects := []string{
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 120 120] /Resources << /Font << /F1 4 0 R >> >> /Contents 5 0 R >>",
		"<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>",
		fmt.Sprintf("<< /Filter /LZWDecode /DecodeParms << /EarlyChange 0 >> /Length %d >>\nstream\n%s\nendstream", len(lzwBytes), lzwBytes),
	}
	offsets := make([]int, len(objects))
	for i, obj := range objects {
		offsets[i] = buf.Len()
		fmt.Fprintf(&buf, "%d 0 obj\n%s\nendobj\n", i+1, obj)
	}
	xref := buf.Len()
	fmt.Fprintf(&buf, "xref\n0 %d\n0000000000 65535 f \n", len(objects)+1)
	for _, off := range offsets {
		fmt.Fprintf(&buf, "%010d 00000 n \n", off)
	}
	fmt.Fprintf(&buf, "trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", len(objects)+1, xref)
	lzwPDF := buf.Bytes()

	customNativeFactory := func(name string, data []byte) (Renderer, error) {
		lim := Limits{}
		lim.applyDefaults()
		return openRendererWithPages(name, data, nil, lim)
	}

	for _, tc := range []struct {
		name    string
		factory RendererFactory
	}{
		{"default-worker", nil},
		{"custom-native-factory", customNativeFactory},
		{"explicit-default-factory", DefaultRendererFactory()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wf := WorkerRendererFactory(WorkerConfig{
				Start: func(cfg WorkerConfig) (io.ReadWriteCloser, func() error, error) {
					a, b := net.Pipe()
					done := make(chan struct{})
					go func() {
						defer close(done)
						defer b.Close()
						_ = ServeWorkerWithFactory(b, cfg.Limits, tc.factory)
					}()
					return a, func() error {
						_ = a.Close()
						<-done
						return nil
					}, nil
				},
			})
			m := NewWithConfig(Config{Cols: 80, Rows: 24, RendererFactory: wf})
			defer m.Close()
			msg := m.SetPDFData("lzw.pdf", lzwPDF)()
			m, _ = m.Update(msg)
			if m.Err() != nil {
				t.Fatalf("%s SetPDFData(lzw.pdf): %v", tc.name, m.Err())
			}
			if tv := m.TextView(80, 24); !strings.Contains(tv, "Worker metadata.") {
				t.Fatalf("%s TextView missing 'Worker metadata.':\n%s", tc.name, tv)
			}
			r, err := wf("lzw.pdf", lzwPDF)
			if err != nil {
				t.Fatalf("%s open: %v", tc.name, err)
			}
			defer r.Close()
			if _, err := r.RenderPage(1, 72); err != nil {
				t.Fatalf("%s RenderPage: %v", tc.name, err)
			}
		})
	}

	// Over-budget LZW stream is still rejected before invoking the custom factory.
	called := false
	wfTight := WorkerRendererFactory(WorkerConfig{
		Limits: Limits{MaxStreamBytes: 16},
		Start: func(cfg WorkerConfig) (io.ReadWriteCloser, func() error, error) {
			a, b := net.Pipe()
			done := make(chan struct{})
			go func() {
				defer close(done)
				defer b.Close()
				_ = ServeWorkerWithFactory(b, cfg.Limits, func(name string, raw []byte) (Renderer, error) {
					called = true
					return &stubWorkerPDFRenderer{}, nil
				})
			}()
			return a, func() error {
				_ = a.Close()
				<-done
				return nil
			}, nil
		},
	})
	if _, err := wfTight("lzw-over.pdf", lzwPDF); err == nil {
		t.Fatal("expected over-budget LZW stream to fail preflight")
	}
	if called {
		t.Fatal("custom factory invoked despite over-budget LZW stream")
	}

	// Local non-worker TextMode (both default factory and nil RendererFactory)
	// must also extract and display text from the accepted LZW page.
	for _, tc := range []struct {
		name    string
		factory RendererFactory
	}{
		{"local-default-factory", DefaultRendererFactory()},
		{"local-nil-factory", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := NewWithConfig(Config{Cols: 80, Rows: 24, RendererFactory: tc.factory})
			defer m.Close()
			msg := m.SetPDFData("lzw-local.pdf", lzwPDF)()
			m, _ = m.Update(msg)
			if m.Err() != nil {
				t.Fatalf("%s SetPDFData(lzw-local.pdf): %v", tc.name, m.Err())
			}
			if tv := m.TextView(80, 24); !strings.Contains(tv, "Worker metadata.") {
				t.Fatalf("%s local TextView missing 'Worker metadata.':\n%s", tc.name, tv)
			}
		})
	}

	// Image-only Flate page with a "% /LZW" comment and a PostScript XObject
	// must preserve PageImageCount(1) == 1 in local TextMode.
	var flatePS bytes.Buffer
	fzw := zlib.NewWriter(&flatePS)
	_, _ = fzw.Write([]byte("q /Im1 Do /Ps1 Do Q"))
	_ = fzw.Close()
	flatePSBytes := flatePS.Bytes()
	var psBuf bytes.Buffer
	psBuf.WriteString("%PDF-1.4\n% /LZW comment\n")
	psObjs := []string{
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 100 100] /Resources << /XObject << /Im1 4 0 R /Ps1 5 0 R >> >> /Contents 6 0 R >>",
		"<< /Type /XObject /Subtype /Image /Width 1 /Height 1 /ColorSpace /DeviceGray /BitsPerComponent 8 /Length 1 >>\nstream\n\x80\nendstream",
		"<< /Type /XObject /Subtype /PS /Length 2 >>\nstream\n{}\nendstream",
		fmt.Sprintf("<< /Filter /FlateDecode /Length %d >>\nstream\n%s\nendstream", len(flatePSBytes), flatePSBytes),
	}
	psOffs := make([]int, len(psObjs))
	for i, obj := range psObjs {
		psOffs[i] = psBuf.Len()
		fmt.Fprintf(&psBuf, "%d 0 obj\n%s\nendobj\n", i+1, obj)
	}
	psXref := psBuf.Len()
	fmt.Fprintf(&psBuf, "xref\n0 %d\n0000000000 65535 f \n", len(psObjs)+1)
	for _, off := range psOffs {
		fmt.Fprintf(&psBuf, "%010d 00000 n \n", off)
	}
	fmt.Fprintf(&psBuf, "trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", len(psObjs)+1, psXref)

	mPS := NewWithConfig(Config{Cols: 80, Rows: 24})
	defer mPS.Close()
	msgPS := mPS.SetPDFData("flate-ps.pdf", psBuf.Bytes())()
	mPS, _ = mPS.Update(msgPS)
	if mPS.Err() != nil {
		t.Fatalf("SetPDFData(flate-ps.pdf): %v", mPS.Err())
	}
	if gotImgs := mPS.PageImageCount(1); gotImgs != 1 {
		t.Fatalf("flate-ps.pdf PageImageCount(1) = %d, want 1", gotImgs)
	}
}

type closeTrackingStubRenderer struct {
	stubWorkerPDFRenderer
	closed *atomic.Int32
}

func (c *closeTrackingStubRenderer) Close() error {
	c.closed.Add(1)
	return nil
}

func TestWorkerOpenHonorsConfiguredTimeoutAndPreservesExplicitServerCap(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("conformance", "testdata", "micro", "01-blank.pdf"))
	if err != nil {
		t.Fatal(err)
	}

	origDefault := workerDefaultTimeout
	workerDefaultTimeout = 40 * time.Millisecond
	defer func() { workerDefaultTimeout = origDefault }()

	// 1. With ServeWorkerWithFactory (no explicit server cap), WorkerConfig.Timeout
	//    longer than the default timeout allows a slower custom factory open to succeed.
	wfExtended := WorkerRendererFactory(WorkerConfig{
		Timeout: 600 * time.Millisecond,
		Start: func(cfg WorkerConfig) (io.ReadWriteCloser, func() error, error) {
			a, b := net.Pipe()
			done := make(chan struct{})
			go func() {
				defer close(done)
				defer b.Close()
				_ = ServeWorkerWithFactory(b, cfg.Limits, func(name string, raw []byte) (Renderer, error) {
					time.Sleep(90 * time.Millisecond)
					return &stubWorkerPDFRenderer{}, nil
				})
			}()
			return a, func() error {
				_ = a.Close()
				<-done
				return nil
			}, nil
		},
	})
	r, err := wfExtended("slow-open.pdf", data)
	if err != nil {
		t.Fatalf("expected extended WorkerConfig.Timeout open to succeed, got %v", err)
	}
	if _, err := r.RenderPage(1, 72); err != nil {
		t.Fatalf("RenderPage after extended open: %v", err)
	}
	_ = r.Close()

	// 2. An explicit server-side timeout cap via ServeWorkerWithConfig still
	//    bounds a larger client Timeout and closes any late renderer cleanly.
	var closedLate atomic.Int32
	wfServerCapped := WorkerRendererFactory(WorkerConfig{
		Timeout: 2 * time.Second,
		Start: func(cfg WorkerConfig) (io.ReadWriteCloser, func() error, error) {
			a, b := net.Pipe()
			done := make(chan struct{})
			go func() {
				defer close(done)
				defer b.Close()
				_ = ServeWorkerWithConfig(b, WorkerServerConfig{
					Limits:     cfg.Limits,
					MaxTimeout: 40 * time.Millisecond,
					Factory: func(name string, raw []byte) (Renderer, error) {
						time.Sleep(100 * time.Millisecond)
						return &closeTrackingStubRenderer{closed: &closedLate}, nil
					},
				})
			}()
			return a, func() error {
				_ = a.Close()
				<-done
				return nil
			}, nil
		},
	})
	if _, err := wfServerCapped("capped-open.pdf", data); err == nil {
		t.Fatal("expected explicit server timeout cap to reject slow factory open")
	}
	if closedLate.Load() != 1 {
		t.Fatalf("expected late custom renderer to be closed once, got %d", closedLate.Load())
	}
}

func TestDefaultServeWorkerEnforcesStreamAndXRefBoundariesAndPreservesLazyDeclinedFontImageMeta(t *testing.T) {
	// 1. Default ServeWorker (nil custom factory) rejects classic xref pointing inside a string.
	spoofObj := "4 0 obj\n<< /Length 36 >>\nstream\nBT /F1 12 Tf 10 50 Td (Spoof!) Tj ET\nendstream\nendobj"
	var base bytes.Buffer
	base.WriteString("%PDF-1.4\n")
	objs := []string{
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 200 200] /Resources << /Font << /F1 5 0 R >> >> /Contents 4 0 R >>",
		"<< /Length 35 >>\nstream\nBT /F1 12 Tf 10 50 Td (Legit) Tj ET\nendstream",
		"<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>",
		"(" + spoofObj + ")",
	}
	offs := make([]int, len(objs))
	for i, o := range objs {
		offs[i] = base.Len()
		fmt.Fprintf(&base, "%d 0 obj\n%s\nendobj\n", i+1, o)
	}
	xr := base.Len()
	fmt.Fprintf(&base, "xref\n0 %d\n0000000000 65535 f \n", len(objs)+1)
	for _, off := range offs {
		fmt.Fprintf(&base, "%010d 00000 n \n", off)
	}
	fmt.Fprintf(&base, "trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", len(objs)+1, xr)
	rawBase := base.Bytes()
	realOff := bytes.Index(rawBase, []byte("4 0 obj"))
	hiddenOff := bytes.LastIndex(rawBase, []byte("4 0 obj"))
	spoofedXRef := bytes.Replace(rawBase, fmt.Appendf(nil, "%010d 00000 n", realOff), fmt.Appendf(nil, "%010d 00000 n", hiddenOff), 1)

	openDefaultWorker := func(lim Limits, pdfBytes []byte) error {
		a, b := net.Pipe()
		done := make(chan struct{})
		go func() {
			defer close(done)
			defer b.Close()
			_ = ServeWorker(b, lim)
		}()
		wf := WorkerRendererFactory(WorkerConfig{
			Limits: lim,
			Start: func(WorkerConfig) (io.ReadWriteCloser, func() error, error) {
				return a, func() error { _ = a.Close(); <-done; return nil }, nil
			},
		})
		r, err := wf("check.pdf", pdfBytes)
		if r != nil {
			_ = r.Close()
		}
		return err
	}
	if err := openDefaultWorker(Limits{}, spoofedXRef); err == nil {
		t.Fatal("default ServeWorker accepted xref entry pointing inside a string literal")
	}

	// 2. Default ServeWorker rejects oversized Flate image XObject on pdf-open.
	var zImg bytes.Buffer
	zw := zlib.NewWriter(&zImg)
	_, _ = zw.Write(bytes.Repeat([]byte{0x42}, 2048))
	_ = zw.Close()
	var imgBuf bytes.Buffer
	imgBuf.WriteString("%PDF-1.4\n")
	imgObjs := []string{
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 100 100] /Resources << /XObject << /Im1 4 0 R >> >> /Contents 5 0 R >>",
		fmt.Sprintf("<< /Type /XObject /Subtype /Image /Width 64 /Height 32 /ColorSpace /DeviceGray /BitsPerComponent 8 /Filter /FlateDecode /Length %d >>\nstream\n%s\nendstream", zImg.Len(), zImg.Bytes()),
		"<< /Length 8 >>\nstream\n/Im1 Do\nendstream",
	}
	imgOffs := make([]int, len(imgObjs))
	for i, o := range imgObjs {
		imgOffs[i] = imgBuf.Len()
		fmt.Fprintf(&imgBuf, "%d 0 obj\n%s\nendobj\n", i+1, o)
	}
	imgXR := imgBuf.Len()
	fmt.Fprintf(&imgBuf, "xref\n0 %d\n0000000000 65535 f \n", len(imgObjs)+1)
	for _, off := range imgOffs {
		fmt.Fprintf(&imgBuf, "%010d 00000 n \n", off)
	}
	fmt.Fprintf(&imgBuf, "trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", len(imgObjs)+1, imgXR)
	if err := openDefaultWorker(Limits{MaxStreamBytes: 256, MaxInflatedBytes: 256}, imgBuf.Bytes()); err == nil {
		t.Fatal("default ServeWorker accepted 2048-byte Flate image stream under MaxStreamBytes=256")
	}

	// 3. Local TextMode on an LZW page with a declined font still preserves
	//    200x150 MediaBox and PageImageCount(1) == 1.
	var lzwSym bytes.Buffer
	lw := lzw.NewWriter(&lzwSym, lzw.MSB, 8)
	_, _ = lw.Write([]byte("BT /F1 12 Tf 10 50 Td (X) Tj ET q 50 0 0 50 10 10 cm /Im1 Do Q"))
	_ = lw.Close()
	var symBuf bytes.Buffer
	symBuf.WriteString("%PDF-1.4\n")
	symObjs := []string{
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 200 150] /Resources << /Font << /F1 5 0 R >> /XObject << /Im1 7 0 R >> >> /Contents 4 0 R >>",
		fmt.Sprintf("<< /Filter /LZWDecode /DecodeParms << /EarlyChange 0 >> /Length %d >>\nstream\n%s\nendstream", lzwSym.Len(), lzwSym.Bytes()),
		"<< /Type /Font /Subtype /Type1 /BaseFont /CustomDingbats /FontDescriptor 6 0 R >>",
		"<< /Type /FontDescriptor /FontName /CustomDingbats /Flags 4 /FontBBox [0 0 1000 1000] /ItalicAngle 0 /Ascent 800 /Descent -200 /CapHeight 700 /StemV 80 >>",
		"<< /Type /XObject /Subtype /Image /Width 1 /Height 1 /ColorSpace /DeviceGray /BitsPerComponent 8 /Length 1 >>\nstream\n\x80\nendstream",
	}
	symOffs := make([]int, len(symObjs))
	for i, o := range symObjs {
		symOffs[i] = symBuf.Len()
		fmt.Fprintf(&symBuf, "%d 0 obj\n%s\nendobj\n", i+1, o)
	}
	symXR := symBuf.Len()
	fmt.Fprintf(&symBuf, "xref\n0 %d\n0000000000 65535 f \n", len(symObjs)+1)
	for _, off := range symOffs {
		fmt.Fprintf(&symBuf, "%010d 00000 n \n", off)
	}
	fmt.Fprintf(&symBuf, "trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", len(symObjs)+1, symXR)

	m := NewWithConfig(Config{Cols: 80, Rows: 24, DefaultMode: TextMode})
	defer m.Close()
	msg := m.SetPDFData("sym-lzw.pdf", symBuf.Bytes())()
	m, _ = m.Update(msg)
	tv := m.TextView(80, 24)
	if got := m.PageImageCount(1); got != 1 {
		t.Fatalf("sym-lzw PageImageCount(1) = %d, want 1", got)
	}
	if !strings.Contains(tv, "image 1") {
		t.Fatalf("sym-lzw TextView missing image placeholder:\n%s", tv)
	}
	if w, h, ok := m.PagePointSize(1); !ok || w != 200 || h != 150 {
		t.Fatalf("sym-lzw PagePointSize(1) = (%v, %v, %v), want (200, 150, true)", w, h, ok)
	}
}
