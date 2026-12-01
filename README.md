# ntpdf — Pure-Go Terminal PDF Viewer & Renderer for Bubble Tea

<p>
    <a href="https://github.com/nimbleterminal/ntpdf/tags"><img src="https://img.shields.io/github/tag/nimbleterminal/ntpdf.svg" alt="Latest Release"></a>
    <a href="https://pkg.go.dev/nimbleterminal.dev/ntpdf?tab=doc"><img src="https://godoc.org/github.com/golang/gddo?status.svg" alt="GoDoc"></a>
    <a href="https://github.com/nimbleterminal/ntpdf/blob/main/CODE_OF_CONDUCT.md"><img src="https://img.shields.io/badge/Contributor%20Covenant-2.1-4baaaa.svg" alt="Code Of Conduct"></a>
</p>

`ntpdf` (`nimbleterminal.dev/ntpdf`) is a [Bubble Tea](https://github.com/charmbracelet/bubbletea) widget and headless PDF rendering library written in **100% pure Go** (`CGO_ENABLED=0`, zero C++/WASM sub-runtimes, zero external JS/CDN shims). It pairs pure-Go PDF parsing and display-list rasterization ([`ntpdf/native`](./native) + [`ntpdf/render`](./render)) with [`ntpicture`](https://github.com/nimbleterminal/ntpicture) (`nimbleterminal.dev/ntpicture`) for terminal presentation — half-block glyphs anywhere, full-resolution Kitty graphics on terminals that support them (Kitty, Ghostty, WezTerm), and shared-memory RGBA frames in browser WebAssembly.

[**Try out the live WASM demo.**](https://nimbleterminal.github.io/ntpdf)

<p align="center"><img src="examples/pdfview/demo.gif" alt="ntpdf demo" width="65%"/></p>

The widget has two modes:

- **Text mode** extracts positioned text runs from the PDF and shows styled placeholders for embedded images.
- **Image mode** rasterizes pages via a pluggable `Renderer`. The built-in `DefaultRendererFactory()` runs `ntpdf/native` in pure Go across **native OS builds, browser WebAssembly (`GOOS=js GOARCH=wasm`), and WASI (`GOOS=wasip1 GOARCH=wasm`)** — supporting vector paths, TrueType/Type 1/CFF/CID/CJK/Type 3 fonts, DCT/CCITT/JBIG2/JPX/inline images, CIE/ICC/CMYK/Separation/DeviceN colour spaces, tiling patterns, Shadings 1–7, 16-mode transparency/soft-mask/knockout compositing, optional content layers (`/OCProperties`), and annotation/AcroForm appearances while cleanly declining active content (`JavaScript`, `XFA`, `/Launch`, `3D`).

## Quickstart

```go
package main

import (
    "fmt"
    "os"

    tea "charm.land/bubbletea/v2"
    "nimbleterminal.dev/ntpdf"
)

type model struct{ pv ntpdf.Model }

func (m model) Init() tea.Cmd { return m.pv.Init() }

func (m model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
    if k, ok := msg.(tea.KeyMsg); ok && (k.String() == "q" || k.String() == "ctrl+c") {
        return m, tea.Sequence(m.pv.Dispose(), tea.Quit)
    }
    if sz, ok := msg.(tea.WindowSizeMsg); ok {
        return m, m.pv.SetSize(sz.Width, sz.Height)
    }
    var cmd tea.Cmd
    m.pv, cmd = m.pv.Update(msg)
    return m, cmd
}

func (m model) View() tea.View { return m.pv.View() }

func main() {
    pv := ntpdf.NewWithConfig(ntpdf.Config{
        InitialPath: os.Args[1],
        DefaultMode: ntpdf.ImageMode, // omit for TextMode default
    })
    if _, err := tea.NewProgram(model{pv: pv}).Run(); err != nil {
        fmt.Println(err); os.Exit(1)
    }
}
```

Page with `n` / `p`, toggle Text ↔ Image with `m`, swap Glyph ↔ Kitty with `g`, zoom with `+` / `-`, pan with arrows, fit with `f`, reset view with `0`. The widget's `Update` dispatches all of these through `DefaultKeyMap()`; rebind a field to change the keystroke (or set a binding to `key.Binding{}` to disable it).

## Demos

Building requires Go 1.26.8 or newer. See [`examples/README.md`](./examples/README.md) for the full list of controls.

- **`task run-gallery`** ([`examples/gallery`](./examples/gallery/main.go)) — browse embedded multi-page PDF decks, specs, and statements across Image and Text modes, fit policies, and zoom levels.
- **`task run-report`** ([`examples/report`](./examples/report/main.go)) — live multi-page vector PDF report builder with selectable datasets, bar/line charts, and color themes.
- **`task run-inspector`** ([`examples/inspector`](./examples/inspector/main.go)) — split-pane viewer pairing `ImageMode` rasterization with synchronized `TextMode` extraction and live telemetry (`TextView`, `PagePointSize`, `PageDimensions`, `RasterGeometry`).
- **`task run-pagedims`** ([`examples/pagedims`](./examples/pagedims/main.go)) — aspect-matched cell-rectangle demo across `16:9` widescreen, portrait US Letter, and `1:1` square pages.
- **`task run-pdfview`** ([`examples/pdfview`](./examples/pdfview/main.go)) — single-pane CLI & browser viewer (`./bin/ntpdf-pdfview [path.pdf]`) with local PDF opening (`o`) and drag-and-drop support, zoom, pan, fit modes, status bar, and help bubble.

```sh
task build-examples
./bin/ntpdf-pdfview path/to/your.pdf
```

All five examples also compile to WebAssembly and run in the browser via [`booba`](https://github.com/nimbleterminal/booba) with zero external JS PDF libraries or CDN downloads:

```sh
task serve-wasm-site   # builds web/demos/*.wasm, stages booba assets, serves http://localhost:8000/web/
```

The browser demos use booba v0.13.1 (ntwebterm v0.6.1) and request `ntpicture`'s Kitty shared-memory transport, passing raw RGBA frames without PNG encoding or base64 image payloads, and falling back to direct PNG when the browser bridge is unavailable. Call `Model.Dispose()` (returning the terminal placement cleanup `tea.Cmd`) or `Model.Close()` when disposing the widget.

## Modes

| Mode | What it does | Where it works |
|---|---|---|
| `ntpdf.TextMode` (default) | Lazy per-page positioned text via `ntpdf/pdfdoc` (using `ntpdf/native` with legacy fallback), styled with lipgloss; embedded images shown as boxed placeholders | Everywhere, including `js/wasm` and `wasip1/wasm` |
| `ntpdf.ImageMode` | Rasterized page via a `Renderer` (default: pure-Go `ntpdf/native`), fed to `nimbleterminal.dev/ntpicture`. Supports zoom (`+`/`-` up to ×64) and pan (arrow keys when zoomed) | Everywhere — native OS, `GOOS=js GOARCH=wasm`, and `GOOS=wasip1 GOARCH=wasm` |

`pv.ToggleMode()` returns a `tea.Cmd` that swaps modes and re-renders. Image mode internally uses `ntpicture.PictureGlyph` (universal half-blocks) or `ntpicture.PictureKitty` (high-resolution); switch between them with `pv.ToggleRenderMode()`.

## Renderer & Security Profiles (`ntpdf/render` & `ntpdf/native`)

```go
type Renderer interface {
    RenderPage(pageNum, dpi int) (image.Image, error)
    Close() error
}

type RendererFactory func(name string, data []byte) (Renderer, error)
```

The factory is **bytes-first**: the widget reads file contents once (subject to `Limits.MaxFileBytes`) and hands the bytes to the factory, so custom factories never have to implement their own file I/O. Hosts that already have the bytes in memory — an `//go:embed` blob, an HTTP response, a server-pushed buffer — can skip the path round-trip via `pv.SetPDFData(name, data)` or `Config.InitialData` / `InitialName`.

When `Config.RendererFactory` is nil, `NewWithConfig` uses `DefaultRendererFactoryWithLimits(cfg.Limits)`, running `ntpdf/native` directly in Go on every platform. Callers that want explicit capability gating (`locked`, `safe`, `strict`, `default`) can wire `render.Factory(profile)` or `render.WorkerRendererFactory(...)` from [`nimbleterminal.dev/ntpdf/render`](./render).

### Loading APIs

| Call | When to use |
|---|---|
| `pv.SetPDF(path)` / `Config.InitialPath` | PDF is on disk; widget reads it once (`Limits.MaxFileBytes` enforced during the read) |
| `pv.SetPDFData(name, data)` / `Config.InitialData` + `InitialName` | PDF bytes already in memory (embedded, fetched, pre-decompressed); `len(data)` checked against `MaxFileBytes` |
| `pv.SetPageImage(page, img)` | Install a pre-rasterized `image.Image` for a page, bypassing the `Renderer` |

`Config.RenderDPI` (default 300) sets the rasterization resolution; raise it for crisper Kitty output, lower it to trade fidelity for speed.

### Renderer state introspection

- `pv.HasRenderer() bool` — true when the configured factory opened a Renderer for the current document.
- `pv.RendererErr() error` — the most recent factory error, persisted across the document's lifetime (cleared on the next `SetPDF`). Surface it in your status bar to explain why ImageMode declined or failed.

## Resource limits (`Config.Limits`) & Headless Packages (`ntpdf/pdfdoc`, `ntpdf/native`, `ntpdf/render`)

PDFs are an untrusted-input format; hostile or malformed documents can claim billions of pages, hide objects or cross-reference tables inside strings, chain decompression bombs, demand 100 GB rasterizations, or panic a naive parser.

- [`nimbleterminal.dev/ntpdf/native`](./native) & [`nimbleterminal.dev/ntpdf/render`](./render) provide a closed-by-default `Profile` and `Budget` system (`MaxFileBytes`, `MaxObjects`, `MaxPages`, `MaxStreamBytes`, `MaxInflatedBytes`, `MaxDepth`, `MaxImagePixels`, `MaxOperators`, `Timeout`), upfront feature inventory, panic-to-error recovery, and clean `*native.DeclinedError` reporting (*"decline, never misrender"*).
- [`nimbleterminal.dev/ntpdf/pdfdoc`](./pdfdoc) provides a standalone, headless text/box reader with fail-closed lexical, cross-reference, and stream-inflation preflight before constructing a `Document`.

`Config.Limits` exposes conservative caps applied automatically:

| Field | Default | What it caps |
|---|---|---|
| `MaxFileBytes` | 256 MiB | Input PDF byte length (bounded filesystem read and in-memory byte slice) |
| `MaxPages` | 10 000 | Refuses to load PDFs claiming more pages |
| `MaxStreamBytes` | 256 MiB | Maximum inflated size of any single PDF stream |
| `MaxInflatedBytes` | 1 GiB | Maximum total inflated size across all PDF streams |
| `MaxImagesPerPage` | 1024 | Caps image draw enumeration (`Do` XObjects, nested `Form` XObjects, inline `BI`) per page |
| `MaxRenderDPI` | 600 | Per-call DPI clamp applied to every renderer (custom factories included) |
| `MaxRenderPixels` | 100 000 000 | Default renderer queries page size and lowers DPI to fit the bitmap budget |

Set any field to `-1` to disable that cap for trusted input; zero uses the default.

> **Process isolation for untrusted input:** The default renderer and direct `pdfdoc.Open` / `render.Open` calls run pure-Go parsing in the calling process. Select `ntpdf.WorkerRendererFactory` or `render.WorkerRendererFactory` to move preflight, text extraction, page metadata, and rasterization into an OS-confined `ntmediabox` + `ntconfine` worker process with bounded RPC deadlines and monotonic profile intersection. Confined loading fails closed on worker errors without host parsing fallback. See [SECURITY.md](./SECURITY.md) for setup, limits, platform requirements, and the security boundary.

### Sanitizing PDF-derived strings

PDF metadata, error messages, and host-supplied paths can carry C0/C1 control sequences and Unicode bidi format chars ("Trojan Source"-style attacks). The widget's own status text is already sanitized, and `native/doc.Structure.Sanitized()` strips terminal/bidi controls from parsed metadata, outlines, and link URIs. For host-displayed strings derived from the PDF or its filename, call `ntpdf.SanitizeForTerminal(s string) string`.

## Known caveats

- **WASM dependencies.** `wasm.work` selects the Bubble Tea fork with browser support; native builds use the upstream dependency in `go.mod`. The WASM tasks and CI select this workspace automatically.
- **PDFs are read into memory before parsing/rasterization.** Both `SetPDF` and `SetPDFData` operate on a bounded `[]byte` slice capped by `Limits.MaxFileBytes`.
- **Unsupported or active PDF features decline cleanly.** Documents requiring non-empty user passwords, public-key encryption, XFA forms, JavaScript, `/Launch`, or 3D/multimedia annotations return a structured `*native.DeclinedError` rather than misrendering; in the TUI widget, ImageMode gracefully falls back to TextMode when a document or page declines.
- **Kitty placement composition through lipgloss** is best-effort. `ntpicture.Picture.View()` embeds the Kitty placement escapes directly in the rendered string, which composes cleanly inside `lipgloss.JoinVertical` and basic borders. Glyph mode has no such caveat.

## Conformance & Documentation

- **[STATUS.md](./STATUS.md)** — `ntpdf/native` differential conformance scoreboard (`46 PASS / 3 DECLINED / 0 DIFF` across the `40` committed `micro` + `regress` fixtures; `108 PASS / 10 DECLINED / 0 DIFF / 0 ERROR` across all `76` files / `118` pages including out-of-tree public corpora) and ISO 32000-2 feature disposition.
- **[SECURITY.md](./SECURITY.md)** — loading paths, `ntmediabox` + `ntconfine` OS worker confinement, capability profiles, resource limits, and the 23-target fuzz suite.
- **[DECISIONS.md](./DECISIONS.md)** — perceptual Oklab pixel comparison calibration and rendering parity notes.
- **[AGENTS.md](./AGENTS.md)** — contributor and AI coding agent reference for package boundaries, cross-target builds, fuzzing, and conformance checks (`task ci`, `task conform`).

## Acknowledgments

We gratefully acknowledge [Chromium PDFium](https://pdfium.googlesource.com/pdfium) (BSD-3-Clause), which powered early releases of `ntpdf` and served as the differential conformance oracle when building and calibrating our pure-Go `ntpdf/native` renderer, as well as [Mozilla `pdf.js`](https://github.com/mozilla/pdf.js), [`pdfcpu`](https://github.com/pdfcpu/pdfcpu), [`hayro`](https://github.com/LaurenzV/hayro), and [Adobe CMap Resources](https://github.com/adobe-type-tools/cmap-resources).

## License

[MIT License](./LICENSE.txt) — Copyright (c) 2026 [Neomantra Corp](https://www.neomantra.com).
See [THIRD_PARTY_NOTICES.md](./THIRD_PARTY_NOTICES.md) for third-party dependency and embedded Adobe CMap BSD-3-Clause notices.

----
Made with :heart: and :fire: by the team behind [Nimble.Markets](https://nimble.markets).
