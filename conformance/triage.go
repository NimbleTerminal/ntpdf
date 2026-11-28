// Copyright (c) 2026 Neomantra Corp
// SPDX-License-Identifier: MIT

package conformance

import (
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"html"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"

	"nimbleterminal.dev/ntpicture"
	"nimbleterminal.dev/ntpicture/legacy"
	"nimbleterminal.dev/ntpdf/native"
	"nimbleterminal.dev/ntpdf/render"
)

// ShowOptions configures `ntpdf-conform show <file> <page>`.
type ShowOptions struct {
	RepoRoot string
	FilePath string
	PageNum  int
	DPI      int
	HTMLPath string
	Profile  native.Profile
	Stdout   io.Writer // Terminal output writer for Ghostty/Kitty/glyph preview (nil skips terminal render)
}

// ShowResult holds the rendered comparison artefacts produced by ShowPage.
type ShowResult struct {
	NativeOutcome string
	NativeImg     *image.RGBA
	OracleImg     *image.RGBA
	HeatmapImg    *image.RGBA
	SecondName    string // "mutool" or "pdftoppm" when found on PATH
	SecondImg     *image.RGBA
	SideBySide    *image.RGBA
	Diff          PixelDiffResult
	HTMLPath      string
}

// ShowPage renders native, golden/reference expectation (or mutool/pdftoppm if
// installed on PATH), and Oklab difference heat map, prints a side-by-side
// strip to Stdout via ntpicture, and writes an HTML visual triage report.
func ShowPage(ctx context.Context, opts ShowOptions) (*ShowResult, error) {
	if opts.DPI <= 0 {
		opts.DPI = 150
	}
	if opts.PageNum <= 0 {
		opts.PageNum = 1
	}
	if opts.Profile.Name == "" && len(opts.Profile.Gates) == 0 {
		opts.Profile = native.StrictProfile()
	}

	data, err := os.ReadFile(opts.FilePath)
	if err != nil {
		return nil, err
	}

	root := opts.RepoRoot
	if root == "" {
		root = "."
	}
	_, oracleImg := LookupReferenceRaster(root, data, opts.PageNum, opts.DPI)
	secName, secImg := tryExternalRenderer(ctx, opts.FilePath, opts.PageNum, opts.DPI)
	if oracleImg == nil && secImg != nil {
		oracleImg = secImg
		secImg = nil
		secName = ""
	}

	res := &ShowResult{}
	nr, nerr := render.OpenNative(opts.FilePath, data, opts.Profile)
	if nr != nil {
		defer nr.Close()
	}
	fallbackW, fallbackH := 612, 792
	if oracleImg != nil {
		fallbackW, fallbackH = oracleImg.Bounds().Dx(), oracleImg.Bounds().Dy()
	}
	if nerr != nil {
		res.NativeOutcome = nerr.Error()
		res.NativeImg = placeholderBanner(fallbackW, fallbackH, color.RGBA{55, 65, 81, 255})
	} else {
		nres, rerr := nr.RenderPage(ctx, opts.PageNum, render.Options{DPI: opts.DPI})
		if rerr != nil {
			res.NativeOutcome = rerr.Error()
			res.NativeImg = placeholderBanner(fallbackW, fallbackH, color.RGBA{55, 65, 81, 255})
		} else {
			res.NativeOutcome = "PASS / RENDERED"
			res.NativeImg = nres.Image
		}
	}
	if oracleImg == nil {
		oracleImg = res.NativeImg
	}
	res.OracleImg = oracleImg

	pdiff := ComparePixels(opts.DPI, res.NativeImg, res.OracleImg, DefaultThresholds(), true)
	res.Diff = pdiff
	res.HeatmapImg = pdiff.Heatmap
	if res.NativeOutcome == "PASS / RENDERED" {
		if pdiff.Pass {
			res.NativeOutcome = "PASS"
		} else {
			res.NativeOutcome = "DIFF: " + pdiff.Reason
		}
	}

	if secImg != nil {
		res.SecondName = secName
		res.SecondImg = secImg
	}

	panels := []*image.RGBA{res.NativeImg, res.OracleImg, res.HeatmapImg}
	if res.SecondImg != nil {
		panels = append(panels, res.SecondImg)
	}
	res.SideBySide = stitchHorizontal(panels, 12, color.RGBA{24, 28, 36, 255})

	if opts.Stdout != nil {
		writeTerminalPreview(opts.Stdout, res.SideBySide)
	}

	htmlOut := opts.HTMLPath
	if htmlOut == "" {
		htmlOut = filepath.Join(os.TempDir(), fmt.Sprintf("ntpdf-show-p%d.html", opts.PageNum))
	}
	if err := writeShowHTML(htmlOut, opts, res); err != nil {
		return nil, err
	}
	res.HTMLPath = htmlOut
	return res, nil
}

func writeTerminalPreview(w io.Writer, img *image.RGBA) {
	if img == nil || w == nil {
		return
	}
	if legacy.KittyEnvSignalled() {
		var buf bytes.Buffer
		if err := png.Encode(&buf, img); err == nil {
			b64 := base64.StdEncoding.EncodeToString(buf.Bytes())
			const chunkSize = 4096
			for off := 0; off < len(b64); off += chunkSize {
				end := min(len(b64), off+chunkSize)
				more := 1
				if end == len(b64) {
					more = 0
				}
				if off == 0 {
					_, _ = fmt.Fprintf(w, "\x1b_Gf=100,a=T,m=%d;%s\x1b\\", more, b64[off:end])
				} else {
					_, _ = fmt.Fprintf(w, "\x1b_Gm=%d;%s\x1b\\", more, b64[off:end])
				}
			}
			_, _ = io.WriteString(w, "\n")
			return
		}
	}
	m := legacy.NewModelWithConfig(ntpicture.Config{Fit: ntpicture.FitContain})
	m.SetSize(108, 28)
	m.SetImage(img)
	_, _ = fmt.Fprintln(w, m.String())
}

func placeholderBanner(w, h int, bg color.RGBA) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, max(64, w), max(64, h)))
	draw.Draw(img, img.Bounds(), image.NewUniform(bg), image.Point{}, draw.Src)
	// Diagonal stripe indicating DECLINED / unrendered panel.
	stripe := color.RGBA{95, 110, 135, 255}
	bw, bh := img.Bounds().Dx(), img.Bounds().Dy()
	for y := 0; y < bh; y++ {
		for x := 0; x < bw; x++ {
			if (x+y)%24 < 3 {
				img.SetRGBA(x, y, stripe)
			}
		}
	}
	return img
}

func stitchHorizontal(panels []*image.RGBA, gap int, border color.RGBA) *image.RGBA {
	totalW := gap
	maxH := 1
	for _, p := range panels {
		if p == nil {
			continue
		}
		totalW += p.Bounds().Dx() + gap
		if p.Bounds().Dy() > maxH {
			maxH = p.Bounds().Dy()
		}
	}
	out := image.NewRGBA(image.Rect(0, 0, totalW, maxH+2*gap))
	draw.Draw(out, out.Bounds(), image.NewUniform(border), image.Point{}, draw.Src)
	x := gap
	for _, p := range panels {
		if p == nil {
			continue
		}
		b := p.Bounds()
		draw.Draw(out, image.Rect(x, gap, x+b.Dx(), gap+b.Dy()), p, b.Min, draw.Src)
		x += b.Dx() + gap
	}
	return out
}

func tryExternalRenderer(ctx context.Context, pdfPath string, pageNum, dpi int) (string, *image.RGBA) {
	if mutool, err := exec.LookPath("mutool"); err == nil {
		tmpPNG := filepath.Join(os.TempDir(), fmt.Sprintf("ntpdf-mutool-%d.png", os.Getpid()))
		defer os.Remove(tmpPNG)
		cmd := exec.CommandContext(ctx, mutool, "draw", "-r", strconv.Itoa(dpi), "-o", tmpPNG, pdfPath, strconv.Itoa(pageNum))
		if cmd.Run() == nil {
			if raw, rerr := os.ReadFile(tmpPNG); rerr == nil {
				if img, derr := png.Decode(bytes.NewReader(raw)); derr == nil {
					return "mutool", render.CompositeOverBackground(img, color.RGBA{255, 255, 255, 255})
				}
			}
		}
	}
	if pdftoppm, err := exec.LookPath("pdftoppm"); err == nil {
		cmd := exec.CommandContext(ctx, pdftoppm, "-png", "-r", strconv.Itoa(dpi), "-f", strconv.Itoa(pageNum), "-l", strconv.Itoa(pageNum), "-singlefile", pdfPath)
		if raw, rerr := cmd.Output(); rerr == nil {
			if img, derr := png.Decode(bytes.NewReader(raw)); derr == nil {
				return "pdftoppm", render.CompositeOverBackground(img, color.RGBA{255, 255, 255, 255})
			}
		}
	}
	return "", nil
}

func encodePNGDataURI(img *image.RGBA) (string, error) {
	if img == nil {
		return "", nil
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		return "", err
	}
	return "data:image/png;base64," + base64.StdEncoding.EncodeToString(buf.Bytes()), nil
}

func writeShowHTML(outPath string, opts ShowOptions, res *ShowResult) error {
	natURI, err := encodePNGDataURI(res.NativeImg)
	if err != nil {
		return err
	}
	oraURI, err := encodePNGDataURI(res.OracleImg)
	if err != nil {
		return err
	}
	heatURI, err := encodePNGDataURI(res.HeatmapImg)
	if err != nil {
		return err
	}
	var secCard string
	if res.SecondImg != nil {
		secURI, serr := encodePNGDataURI(res.SecondImg)
		if serr == nil {
			secCard = fmt.Sprintf(`<div class="card"><h3>Second Opinion (%s)</h3><img src="%s" alt="second opinion"/></div>`,
				html.EscapeString(res.SecondName), secURI)
		}
	}

	docHTML := fmt.Sprintf(`<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8"/>
<title>ntpdf-conform show — %s (page %d)</title>
<style>
  body { font-family: ui-sans-serif, system-ui, sans-serif; background: #0f172a; color: #e2e8f0; margin: 24px; }
  h1 { font-size: 1.25rem; margin-bottom: 6px; }
  .meta { color: #94a3b8; font-family: ui-monospace, monospace; font-size: 0.9rem; margin-bottom: 20px; }
  .grid { display: flex; gap: 16px; flex-wrap: wrap; align-items: flex-start; }
  .card { background: #1e293b; border: 1px solid #334155; border-radius: 8px; padding: 12px; }
  .card h3 { margin: 0 0 10px 0; font-size: 0.95rem; color: #cbd5e1; }
  .card img { max-width: 460px; height: auto; border: 1px solid #475569; background: #fff; display: block; }
</style>
</head>
<body>
<h1>ntpdf Triage Comparison — %s (Page %d @ %d DPI)</h1>
<div class="meta">Outcome: <strong>%s</strong> | Bad pixels: %d/%d (%.4f%%) | Worst cluster: %d px | Max ΔE_ok: %.4f</div>
<div class="grid">
  <div class="card"><h3>Native Renderer</h3><img src="%s" alt="native"/></div>
  <div class="card"><h3>Reference Expectation</h3><img src="%s" alt="reference"/></div>
  <div class="card"><h3>Oklab Perceptual Heatmap</h3><img src="%s" alt="diff heatmap"/></div>
  %s
</div>
</body>
</html>
`,
		html.EscapeString(filepath.Base(opts.FilePath)), opts.PageNum,
		html.EscapeString(opts.FilePath), opts.PageNum, opts.DPI,
		html.EscapeString(res.NativeOutcome),
		res.Diff.BadPixels, res.Diff.TotalPixels, res.Diff.BadPixelFraction*100,
		res.Diff.WorstConnectedRegion, res.Diff.MaxDeltaOKLab,
		natURI, oraURI, heatURI, secCard,
	)
	return os.WriteFile(outPath, []byte(docHTML), 0o644)
}

// TracePage writes the native feature inventory and display-list operator trace
// for 1-indexed pageNum of pdfPath to w (`ntpdf-conform trace <file> <page>`).
func TracePage(ctx context.Context, w io.Writer, pdfPath string, pageNum int, profile native.Profile) error {
	if profile.Name == "" && len(profile.Gates) == 0 {
		profile = native.StrictProfile()
	}
	data, err := os.ReadFile(pdfPath)
	if err != nil {
		return err
	}
	nr, err := render.OpenNative(pdfPath, data, profile)
	if err != nil {
		return err
	}
	defer nr.Close()

	insp, ok := nr.(render.NativeInspector)
	if !ok {
		return fmt.Errorf("renderer does not implement NativeInspector")
	}

	fmt.Fprintf(w, "=== Inventory: %s ===\n", pdfPath)
	if inv := insp.Inventory(); inv != nil {
		fmt.Fprintf(w, "Document features (%d): %v\n", len(inv.Document), inv.FeatureNames())
		if pageNum >= 1 && pageNum <= len(inv.Pages) {
			fmt.Fprintf(w, "Page %d features: %v\n", pageNum, inv.Pages[pageNum-1].FeatureNames())
		}
		if dec := inv.DeclinedForPage(pageNum, profile); len(dec) > 0 {
			fmt.Fprintf(w, "Page %d upfront decline under profile %q: %v\n", pageNum, profile.Name, dec)
		}
	}

	fmt.Fprintf(w, "\n=== Display List: Page %d ===\n", pageNum)
	dl, err := insp.DisplayList(ctx, pageNum)
	if err != nil {
		fmt.Fprintf(w, "DisplayList result: %v\n", err)
		return nil
	}
	return dl.FormatTrace(w)
}
