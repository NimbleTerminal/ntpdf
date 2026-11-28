//go:build !js && !wasm

package ntpdf

import (
	"bytes"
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

	// Case 2: Two pages whose content streams each inflate to ~3000 bytes (fitting MaxStreamBytes=4096),
	// while their document-wide sum (~6000 bytes) exceeds MaxInflatedBytes=4500.
	pageContent := "BT /F1 12 Tf 10 50 Td (Hello) Tj ET " + strings.Repeat("q Q ", 750)
	multiStreamPDF := buildTestPDF(
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [3 0 R 4 0 R] /Count 2 >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 100 100] /Resources << /Font << /F1 5 0 R >> >> /Contents 6 0 R >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 100 100] /Resources << /Font << /F1 5 0 R >> >> /Contents 7 0 R >>",
		"<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>",
		flateStream([]byte(pageContent)),
		flateStream([]byte(pageContent)),
	)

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
			limits: Limits{MaxStreamBytes: 4096, MaxInflatedBytes: 4500},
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
