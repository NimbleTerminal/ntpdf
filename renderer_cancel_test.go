//go:build !wasm

package ntpdf

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"
)

// buildSlowRenderPDF constructs a 1-page PDF whose content stream draws thousands
// of overlapping full-page bezier paths so that rasterizing at 600 DPI takes
// noticeable CPU work unless interrupted promptly by context cancellation.
func buildSlowRenderPDF() []byte {
	var stream bytes.Buffer
	stream.WriteString("0.5 w 0.2 0.4 0.8 RG 0.8 0.3 0.2 rg\n")
	unit := "0 0 m 612 200 0 600 612 792 c 0 792 l 612 0 l b\n"
	stream.WriteString(strings.Repeat(unit, 8000))
	body := stream.String()

	objects := []string{
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 612 792] /Contents 4 0 R >>",
		fmt.Sprintf("<< /Length %d >>\nstream\n%sendstream", len(body), body),
	}

	var pdfBuf bytes.Buffer
	pdfBuf.WriteString("%PDF-1.4\n")
	offsets := make([]int, len(objects))
	for i, obj := range objects {
		offsets[i] = pdfBuf.Len()
		fmt.Fprintf(&pdfBuf, "%d 0 obj\n%s\nendobj\n", i+1, obj)
	}
	xref := pdfBuf.Len()
	fmt.Fprintf(&pdfBuf, "xref\n0 %d\n0000000000 65535 f \n", len(objects)+1)
	for _, off := range offsets {
		fmt.Fprintf(&pdfBuf, "%010d 00000 n \n", off)
	}
	fmt.Fprintf(&pdfBuf, "trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", len(objects)+1, xref)
	return pdfBuf.Bytes()
}

func TestRenderPageContextCancelBeforeAndDuringRender(t *testing.T) {
	path := repoTestdata(t, "Example.pdf")
	exampleData, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	slowData := buildSlowRenderPDF()

	// Disable MaxRenderPixels so the 600-DPI slow render isn't down-clamped.
	factory := DefaultRendererFactoryWithLimits(Limits{MaxRenderPixels: -1})

	// 1. Cancel BEFORE render starts.
	rBefore, err := factory("before.pdf", exampleData)
	if err != nil {
		t.Fatalf("open rBefore: %v", err)
	}
	defer rBefore.Close()

	preCtx, preCancel := context.WithCancel(context.Background())
	preCancel()

	start := time.Now()
	if _, err := RenderPageContext(preCtx, rBefore, 1, 72); !errors.Is(err, context.Canceled) {
		t.Fatalf("pre-cancelled RenderPageContext err = %v, want context.Canceled", err)
	}
	if elapsed := time.Since(start); elapsed > 200*time.Millisecond {
		t.Errorf("pre-cancelled RenderPageContext took %v, want prompt return", elapsed)
	}
	if _, err := rBefore.RenderPage(1, 72); !errors.Is(err, ErrRendererStopped) {
		t.Fatalf("subsequent RenderPage after pre-cancel = %v, want ErrRendererStopped", err)
	}

	// 2. Cancel DURING render via beforeRender hook.
	rHook, err := factory("hook.pdf", exampleData)
	if err != nil {
		t.Fatalf("open rHook: %v", err)
	}
	defer rHook.Close()

	nrHook := rHook.(*nativeDocRenderer)
	entered := make(chan struct{})
	nrHook.beforeRender = func(ctx context.Context) {
		close(entered)
		<-ctx.Done()
	}

	hookCtx, hookCancel := context.WithCancel(context.Background())
	go func() {
		<-entered
		time.Sleep(10 * time.Millisecond)
		hookCancel()
	}()

	start = time.Now()
	if _, err := nrHook.RenderPageContext(hookCtx, 1, 72); !errors.Is(err, context.Canceled) {
		t.Fatalf("hook-cancelled RenderPageContext err = %v, want context.Canceled", err)
	}
	if elapsed := time.Since(start); elapsed > 500*time.Millisecond {
		t.Errorf("hook-cancelled RenderPageContext took %v, want prompt return", elapsed)
	}
	if _, err := nrHook.RenderPage(1, 72); !errors.Is(err, ErrRendererStopped) {
		t.Fatalf("subsequent RenderPage after hook cancel = %v, want ErrRendererStopped", err)
	}

	// 3. Cancel DURING an expensive in-flight native path rasterization.
	rSlow, err := factory("slow.pdf", slowData)
	if err != nil {
		t.Fatalf("open rSlow: %v", err)
	}
	defer rSlow.Close()

	nrSlow := rSlow.(*nativeDocRenderer)
	drawStarted := make(chan struct{})
	nrSlow.beforeRender = func(context.Context) {
		close(drawStarted)
	}

	slowCtx, slowCancel := context.WithCancel(context.Background())
	go func() {
		<-drawStarted
		time.Sleep(25 * time.Millisecond)
		slowCancel()
	}()

	start = time.Now()
	if _, err := RenderPageContext(slowCtx, rSlow, 1, 600); !errors.Is(err, context.Canceled) {
		t.Fatalf("in-flight cancelled RenderPageContext err = %v, want context.Canceled", err)
	}
	if elapsed := time.Since(start); elapsed > 1500*time.Millisecond {
		t.Errorf("in-flight cancelled RenderPageContext took %v, want prompt interruption", elapsed)
	}
	if _, err := rSlow.RenderPage(1, 72); !errors.Is(err, ErrRendererStopped) {
		t.Fatalf("subsequent RenderPage after in-flight cancel = %v, want ErrRendererStopped", err)
	}

	// 4. Verify a fresh renderer opens and renders cleanly afterwards, and
	// MaxRenderPixels gracefully down-clamps DPI to fit within budget.
	cappedFactory := DefaultRendererFactoryWithLimits(Limits{MaxRenderPixels: 50_000})
	rAfter, err := cappedFactory("after.pdf", exampleData)
	if err != nil {
		t.Fatalf("open rAfter: %v", err)
	}
	defer rAfter.Close()

	img, err := RenderPageContext(context.Background(), rAfter, 1, 300)
	if err != nil {
		t.Fatalf("rAfter.RenderPageContext failed: %v", err)
	}
	b := img.Bounds()
	if b.Empty() || b.Dx()*b.Dy() > 50_000 {
		t.Fatalf("MaxRenderPixels clamp violated: bounds=%v (%d px > 50000)", b, b.Dx()*b.Dy())
	}
}
