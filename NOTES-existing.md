# Phase 0 Notes: Existing Stack, Profiles, Reusable Pieces, Prior Art & Spec

This document captures Phase 0 findings before building the native pure-Go PDF
renderer and conformance harness inside `nimbleterminal.dev/ntpdf`.

---

## 1. `ntpdf` Today

### Module & Build Targets

- **Module:** `nimbleterminal.dev/ntpdf` (`go 1.26.8`, MIT License, Copyright 2026 Neomantra Corp).
- **Subpackages:**
  - `nimbleterminal.dev/ntpdf` — Bubble Tea v2 terminal PDF viewer widget (`Model`), pluggable `Renderer` / `ContextRenderer` / `RendererFactory`, `pdfium` bindings, `ntmediabox` confined worker client/server (`WorkerRendererFactory`, `ServeWorker`), and terminal string sanitization (`SanitizeForTerminal`).
  - `nimbleterminal.dev/ntpdf/pdfdoc` — Headless, UI-free PDF preflight validator and reader wrapping `github.com/ledongthuc/pdf` with lexical/xref/stream/predictor budgets and panic recovery.
  - `examples/` — Separate Go module (`go.mod` + `wasm.work`) with five Bubble Tea / Booba WASM demos (`pdfview`, `gallery`, `report`, `inspector`, `pagedims`) and a pure-Go deterministic PDF 1.4 fixture builder (`examples/internal/pdfdoc`).

### Public API Surface

- **Widget & configuration (`config.go`, `pdfview.go`, `viewport.go`, `sanitize.go`):**
  - `New(cols, rows int) Model`, `NewWithConfig(cfg Config) Model`
  - `Config`, `Limits` (`MaxFileBytes`, `MaxPages`, `MaxStreamBytes`, `MaxInflatedBytes`, `MaxImagesPerPage`, `MaxRenderDPI`, `MaxRenderPixels`), `KeyMap`, `DefaultKeyMap()`, `Styles`, `DefaultStyles()`, `DefaultRenderDPI` (`300`)
  - `Mode` (`TextMode`, `ImageMode`), `RenderMode` (`RenderGlyph`, `RenderKitty`, `RenderAuto`), `FitMode` (`FitContain`, `FitFill`, `FitCover`), `FitAnchor`, `Viewport`
  - Document loading & lifecycle: `SetPDF(path)`, `SetPDFData(name, data)`, `SetPageImage(page, img)`, `Init()`, `Update(msg)`, `View()`, `Stop()`, `Keep()`, `KeepOnMainScreen()`, `Dispose()`, `Close()`
  - Navigation & inspection: `Page()`, `SetPage(n)`, `NextPage()`, `PrevPage()`, `NumPages()`, `Name()`, `PageDimensions(n)`, `PagePointSize(n)`, `PageImageCount(n)`, `TextView(cols, rows)`, `Image()`, `Renderer()`, `HasRenderer()`, `RendererErr()`, `Err()`, `Zoom()`, `ZoomIn()`, `ZoomOut()`, `PanLeft()`, `PanRight()`, `PanUp()`, `PanDown()`, `ResetView()`
  - Sanitization: `SanitizeForTerminal(s string) string`
- **Renderer abstraction (`image.go`, `limits.go`, `worker.go`):**
  - `Renderer`: `RenderPage(pageNum, dpi int) (image.Image, error)`, `Close() error` (1-indexed pages)
  - `ContextRenderer`: embeds `Renderer` + `RenderPageContext(ctx context.Context, pageNum, dpi int) (image.Image, error)`
  - `RenderPageContext(ctx, r, pageNum, dpi)` helper + `ErrRendererStopped`
  - `RendererFactory`: `func(name string, data []byte) (Renderer, error)`
  - `DefaultRendererFactory()`, `DefaultRendererFactoryWithLimits(limits Limits)`
  - `WorkerConfig`, `WorkerRendererFactory(cfg WorkerConfig)`, `ServeWorker(conn, limits)`, `ServeWorkerWithFactory(conn, limits, factory)`
- **Headless reader (`pdfdoc/pdfdoc.go`):**
  - `Open(data []byte, limits Limits) (*Document, error)`
  - `Document.NumPages() int`, `Document.Version() string`, `Document.Info() Info`
  - `Document.MediaBox(page int) (Box, bool, error)`, `Document.PageSize(page int) (wPt, hPt float64, ok bool, err error)`
  - `Document.PageText(page int) (string, error)`, `Document.PageTextRuns(page int) ([]pdf.Text, error)`
  - `Document.PageImages(page int) int`
  - `HeaderVersion(data []byte) string`, `FormatDate(s string) string`

### How `ntpdf` Binds PDFium & PDFium Versions

1. **Native (`!wasm`, `pdfium_native.go`):**
   - Binds PDFium **in-process via WebAssembly** (`CGO_ENABLED=0`) using `github.com/klippa-app/go-pdfium v1.21.4` (`webassembly` package) on top of `github.com/tetratelabs/wazero v1.12.0`.
   - **PDFium version:** Chromium PDFium build **8111**, embedded as a ~5 MiB `pdfium.wasm` binary inside `go-pdfium/internal/pdfium_wasm`.
   - Configured with `MinIdle: 1, MaxIdle: 1, MaxTotal: 4`, an empty `wazero.NewFSConfig()` (no host filesystem mounted into WASI, so it runs under Landlock), and `WithCoreFeatures(CoreFeaturesV2 | CoreFeaturesExceptionHandling).WithCloseOnContextDone(true)` for immediate cancellation.
2. **Confined subprocess (`worker.go`, `worker_metadata.go`):**
   - `WorkerRendererFactory` spawns a separate OS-confined worker process through `nimbleterminal.dev/ntmediabox` (`StartHelper` + `ntconfine`) and drives `ServeWorker` over `fd 3` (`pdf-open` and `pdf-render` RPCs). Inside the worker, `ServeWorker` uses the same `go-pdfium`/wazero backend (`openRendererWithPages`).
3. **Browser WASM (`js && wasm`, `jsrenderer_js.go`):**
   - Uses `nimbleterminal.dev/ntshim/pdfium v0.6.1`, which bridges over `syscall/js` to `window.ntshim.pdfium` backed by **`@embedpdf/pdfium@2.15.1`** loaded from jsDelivr CDN.
4. **WASI (`wasm && !js`, `pdfium_wasi.go`):**
   - `DefaultRendererFactory` returns `nil`; `ImageMode` degrades to `TextMode`.

### Feature Exposure Today vs Missing Surface

| Capability | Status in `ntpdf` today | Current implementation |
| --- | --- | --- |
| Page bitmap rendering | Exposed | `Renderer.RenderPage(pageNum, dpi)` via `go-pdfium` (native) or `ntshim/pdfium` (`js/wasm`) |
| Plain & positioned text | Exposed | `pdfdoc.PageText` & `pdfdoc.PageTextRuns` via `github.com/ledongthuc/pdf` (not PDFium) |
| Document metadata & boxes | Partial | `NumPages`, `Version`, trailer `Info`, inherited `MediaBox`, drawn image count (`PageImages`). Does **not** expose `CropBox`/`BleedBox`/`TrimBox`/`ArtBox` or page `/Rotate` yet |
| Outlines (bookmarks) | Not exposed | Not in `ntpdf` or `pdfdoc` today (`go-pdfium` binds `GetBookmarks` / `FPDFBookmark_*`) |
| Links & destinations | Not exposed | Not in `ntpdf` or `pdfdoc` today (`go-pdfium` binds `GetPageLinks` / `FPDFLink_*`) |
| Forms (AcroForm / XFA) | Not exposed | `RenderPageInDPI` leaves `RenderForm: false`; no form inspection or widget filling |
| Text search | Not exposed | Consumers (e.g. `gloss --grep`) search `pdfdoc.PageText` strings |

### Every PDFium Call `ntpdf` Makes

In `pdfium_native.go`, `ntpdf` calls the following `go-pdfium` methods (with the underlying WASM C exports executed by `go-pdfium` shown on the right):

1. `webassembly.Init(pdfiumPoolConfig())` → compiles `pdfium.wasm`, instantiates WASI + Emscripten env, calls `_initialize` and `FPDF_InitLibrary()`.
2. `pdfiumPool.GetInstance(30 * time.Second)` → borrows a pooled WASM module (`Ping` health check).
3. `inst.OpenDocument(&requests.OpenDocument{File: &data})` → `malloc`, copies PDF bytes into WASM linear memory, calls `FPDF_LoadMemDocument(dataPtr, size, password)`.
4. `inst.FPDF_GetPageSizeByIndex(&requests.FPDF_GetPageSizeByIndex{Document: docRef, Index: pageNum - 1})` → `FPDF_GetPageSizeByIndex` (used by `clampDPIToBudget` when `MaxRenderPixels > 0`).
5. `inst.RenderPageInDPI(&requests.RenderPageInDPI{Page: ByIndex(docRef, pageNum-1), DPI: dpi})` → internally calls:
   - `FPDF_LoadPage(doc, index)`
   - `FPDF_GetPageWidth(page)` and `FPDF_GetPageHeight(page)` (`px = ceil(pts * dpi / 72.0)`)
   - `FPDFBitmap_Create(width, height, 1)`
   - `FPDFPage_HasTransparency(page)`
   - `FPDFBitmap_FillRect(bitmap, 0, 0, width, height, fillColor)`
   - `FPDF_RenderPageBitmap(bitmap, page, 0, 0, width, height, 0, FPDF_RENDER_FLAG_REVERSE_BYTE_ORDER)`
   - `FPDFBitmap_GetBuffer(bitmap)` (copied out into Go `*image.RGBA` before `resp.Cleanup()`)
   - `resp.Cleanup()` → `FPDFBitmap_Destroy(bitmap)` and `FPDF_ClosePage(page)`
6. `inst.FPDF_CloseDocument(&requests.FPDF_CloseDocument{Document: docRef})` → `FPDF_CloseDocument` + `free(dataPtr)`.
7. `inst.Close()` / `inst.Kill()` → returns worker to pool or cancels WASM context (`WithCloseOnContextDone`) and invalidates the instance.

Under `GOOS=js GOARCH=wasm` (`jsrenderer_js.go`), `ntpdf` calls `ntshim/pdfium.Load`, `(*Document).PageSize`, `(*Document).RenderPage`, and `(*Document).Close`.

### Determinism Check for the Conformance Oracle

`ntpdf`'s native `go-pdfium`/wazero path **does** render pages to raw `*image.RGBA` bitmaps at arbitrary DPIs (`72` and `150` DPI) deterministically:
- `pdfium.wasm` executes inside pure-Go `wazero` with no host filesystem or system-font access, using PDFium's bundled Foxit/FreeType rasterizer.
- **Important nuance discovered in `go-pdfium` (`implementation_webassembly/render.go:682-699`):** when `FPDFPage_HasTransparency(page) == 1`, `go-pdfium`'s `RenderPageInDPI` initializes the bitmap with `0x00000000` (transparent black) rather than `0xFFFFFFFF` (opaque white), and leaves `FPDF_ANNOT` unset unless passed in `RenderFlags`. For the conformance oracle, compositing the returned `*image.RGBA` over opaque white (`#FFFFFF`) produces a completely deterministic, white-backed RGBA bitmap through `ntpdf`'s public `Renderer` API, while direct `go-pdfium` queries on the same `pdfium.wasm` pool provide independent oracle truth for structure (page count, boxes, rotation, outlines, links) and text (`FPDFText_*`).

### Existing Tests & Fuzz Targets

- **Root package (`nimbleterminal.dev/ntpdf`):**
  - `pdfview_test.go`, `viewport_test.go`, `limits_test.go`: widget state, key handling, caching, viewport zoom/pan, byte/page/DPI/pixel limits.
  - `pdfium_cancel_test.go`: pre-render, hook-point, and mid-WASM-draw `RenderPageContext` cancellation and pool slot recovery.
  - `worker_test.go`, `worker_security_test.go`: `ntmediabox` worker round-trips, hostile metadata rejection, timeout kills, sandboxed subprocess execution.
  - `integration_test.go` (`-tags=integration`): end-to-end `Example.pdf` loads and spatial text checks.
  - `transport_js_test.go`: browser WASM transport checks.
  - `security_fuzz_test.go` (5 fuzz targets): `FuzzDecodeWorkerPages`, `FuzzWorkerPagesRoundTrip`, `FuzzSanitizeForTerminal`, `FuzzLayoutRuns`, `FuzzCheckedWorkerImage`.
- **`pdfdoc` subpackage (`nimbleterminal.dev/ntpdf/pdfdoc`):**
  - `pdfdoc_test.go`: preflight validation, indirect stream lengths, xref streams, object streams, predictors, page-tree loops, form XObject depth caps.
  - `filters_fuzz_test.go` & `security_fuzz_test.go` (5 fuzz targets): `FuzzPDFStreamPreflight`, `FuzzPDFStructuredPreflight`, `FuzzPDFXrefBoundaries`, `FuzzPDFStreamFilterRoundTrip`, `FuzzPDFStreamFilterChunks`.

---

## 2. `ntshim`'s Use of PDFium

In `/Users/evan/projects/ntshim`:
- **Go package (`pdfium/doc.go`, `pdfium/bridge_js.go`, `pdfium/document_js.go`):** exposes `pdfium.Load(ctx, data) (*Document, error)`, `(*Document).NumPages() (int, error)`, `(*Document).PageSize(page int) (wPt, hPt float64, err error)`, `(*Document).RenderPage(ctx, page, dpi int) (*image.RGBA, error)`, and `(*Document).Close() error` (0-indexed pages). Non-JS builds return `ErrNonJSPlatform`.
- **Browser shim (`web/pdfium/pdfium-shim.js`):** imports `@embedpdf/pdfium@2.15.1` from jsDelivr CDN, calls `FPDF_InitLibrary()` and `PDFiumExt_Init()`, and exposes `window.ntshim.pdfium.{ready, loadDocument, closeDocument, numPages, pageSize, renderPage}` using:
  - `pdfium.wasmExports.malloc` / `free` + `FPDF_LoadMemDocument64(dataPtr, size, '')` / `FPDF_CloseDocument`
  - `FPDF_GetPageCount(doc)`
  - `FPDF_GetPageSizeByIndexF(doc, pageIdx, sizePtr)`
  - `FPDF_LoadPage` / `FPDF_ClosePage`, `FPDFBitmap_Create(w, h, 1)`, `FPDFBitmap_FillRect(bitmap, 0, 0, w, h, 0xFFFFFFFF)`, `FPDF_RenderPageBitmap(bitmap, pagePtr, 0, 0, w, h, 0, FPDF_ANNOT | FPDF_REVERSE_BYTE_ORDER)`, `FPDFBitmap_GetBuffer`, `FPDFBitmap_GetStride`, `FPDFBitmap_Destroy`.
- **Behavioral differences vs `go-pdfium`:** `ntshim` rounds dimensions with `Math.round(pts * dpi / 72)` (whereas `go-pdfium` uses `math.Ceil`), always fills `0xFFFFFFFF`, and passes `FPDF_ANNOT`.

**How `ntshim` (and WASM callers) can adopt the native renderer later:** Because `ntpdf/native` and `ntpdf/render` are pure Go with zero CGO or host syscalls, they compile directly to both `GOOS=js GOARCH=wasm` and `GOOS=wasip1 GOARCH=wasm`. `ntpdf` in browser-WASM can default to `render.Auto`—rendering supported PDFs entirely inside the Go WASM module with zero CDN download, no `@embedpdf/pdfium` heap copy, and full profile feature gating, while delegating to `ntshim/pdfium` only when a page declines (and if `pdfium-shim.js` is absent or disallowed by profile, returning the clean `Declined` error). `ntshim/pdfium` itself can remain a pure PDFium JS bridge or offer a thin option in `ntpdf` without changing `ntshim`'s contract; additionally, `GOOS=wasip1` gains built-in PDF rasterization for the first time.

---

## 3. Profiles and Sandboxing Across NT

NimbleTerminal expresses sandboxing, resource budgets, and capability gates through three cooperating layers:

1. **OS Process Confinement (`nimbleterminal.dev/ntconfine`, `pkg/confine`):**
   - `confine.Policy` has a **closed-by-default zero value**: no readable/writable/executable paths, no network, no `/dev/tty`, `AllowUnsandboxed: false` (fails closed with `ErrUnavailable` if Landlock+seccomp on Linux or `sandbox-exec` on macOS is unavailable), and Linux `rlimits` (`RLIMIT_CORE=0`, `NOFILE=1024`, `AS=16 GiB`, `NPROC=4096`).
   - Serialized inside `StageSpec` JSON (`DisallowUnknownFields()`—unknown fields fail closed rather than being ignored).
2. **Hostile-Peer Worker Protocol & Budget Tightening (`nimbleterminal.dev/ntmediabox`, `pkg/mediabox`):**
   - `StartRenderHelper` / `StartHelper` launches the confined worker connected over `fd 3` (`socketpair`).
   - `RenderClient` / `ServeRender` enforce hard pre-allocation wire ceilings (`MaxRenderDataBytes = 128 MiB`, `MaxRenderMetaBytes = 16 MiB`, `MaxRenderSide = 8192`, `MaxRenderPixels = 32 Mi` / `128 MiB RGBA`, `MaxErrBytes = 1024`) and strip terminal escape/bidi sequences from worker errors.
   - **How `ntpdf` is invoked under a profile today (`worker.go:313-362`):**
     - Host constructs `WorkerRendererFactory(WorkerConfig{WorkerPath, StagePath, AllowUnsandboxed, Timeout, Limits})`.
     - On `pdf-open`, the host JSON-encodes `WorkerConfig.Limits` into `RenderRequest.Meta` and sends raw PDF bytes in `RenderRequest.Data` (the worker has **no** filesystem access to the document directory).
     - Inside the sandboxed child, `ServeWorkerWithFactory(conn, servingLimits, factory)` unmarshals `req.Meta` and combines it with `servingLimits` via `tighterWorkerLimits(serving, requested)`: **a request can tighten positive budgets, never relax the worker's configured caps or `ntmediabox`'s wire maxima.**
     - Confined failures wrap `&confinedLoadError{}` so `ntpdf.Model` fails closed without ever reparsing untrusted bytes in the host process.
3. **Named Capability Profiles & Feature Gates (`ntbrowser/profile` pattern):**
   - In `ntbrowser/profile/profile.go`, a `Profile` is a value-type struct whose **zero value has every gate closed**. Named built-ins (`locked`, `reader`, `browse`) open an explicit set of gates; JSON profile files specify an optional `"base"` preset plus overrides decoded with `DisallowUnknownFields()`. Gates report how they are held (`checked`, `os`, `compiled-out`) and validate dependencies via `Validate()`.

### How `ntpdf`'s Native Renderer Uses This Same Mechanism

Rather than inventing a parallel policy system, `ntpdf`'s profile and feature-gating model follows the exact `ntbrowser/profile` + `ntmediabox` `tighterLimits` pattern:
- A value-type `Profile` whose zero value is closed/strict (all optional/risky features closed, `AllowPDFiumFallback: false`, `AllowRepair: false`, conservative `Limits` budgets).
- Named built-in presets (`Strict`, `Safe`, `Full` / `Default`) plus JSON serialization (`"base"` + explicit feature-gate map + budget fields, parsed with `DisallowUnknownFields()`), so `WorkerConfig` / `pdf-open` `req.Meta` can carry the profile alongside `Limits` and merge via monotonic intersection (**tighter budgets win; a gate is open only if permitted by both worker policy and request**).
- Every feature in the single `Feature` registry (`cos`, `xref-stream`, `objstm`, `repair`, `crypt-aes256`, `crypt-rc4`, `filter-flate`, `filter-lzw`, `font-truetype`, `font-type1`, `shading-axial`, `transparency-group`, `jbig2`, `jpx`, `javascript`, `xfa`, etc.) checks:
  1. **Implementation status** (`Supported` vs `Declined` in the native renderer), and
  2. **Profile gate** (permitted vs forbidden by the active `Profile`, plus whether `auto` may fall back to `pdfium` on decline).
- Every file-controlled loop in `native/` (`MaxObjects`, `MaxStreamBytes`, `MaxInflatedBytes`, `MaxRecursionDepth` / `MaxFormDepth`, `MaxTreeWalk`, `MaxImagePixels`, `MaxOperators`, `Timeout` / `context.Context`) enforces the profile's budgets.

---

## 4. Reusable NT Pieces & PDF Gap Analysis

> **Dependency note:** Per project rules, `native/` uses **no CGO** and adds **no new module dependencies** beyond the Go standard library, `golang.org/x/image` (already in `ntpdf/go.mod` at `v0.47.0`), and existing NT packages without asking first. Stage 1 requires only the Go standard library.

| Area | Existing NT / Ecosystem Package & Path | What It Does Today | Fitness for PDF's Needs |
| --- | --- | --- | --- |
| **Vector rasterizer** | `github.com/neomantra/rasterx v0.1.1` (fork of `srwiley/rasterx` over `golang.org/x/image/vector`, BSD-3-Clause), used in `/Users/evan/projects/ntsvg`, `/Users/evan/projects/nttypeset/raster`, `/Users/evan/projects/nthtml` | Pure-Go 2D scanline/analytic anti-aliased path filler (`Filler`, `ScannerGV`), stroker (`Stroker`), and dasher (`Dasher`). | **Fill rules:** Yes — `ScannerGV.SetWinding(true)` = non-zero (`f`), `SetWinding(false)` = even-odd (`f*`).<br>**Strokes, joins, caps, dashes:** Yes — `Dasher.SetStroke` supports line width, miter limit (`MiterClip`, `Round`, `Bevel`), caps (`ButtCap`, `RoundCap`, `SquareCap`), dash array, and dash phase (`d`).<br>**Clipping:** Partial — `ScannerGV.SetClip` only clips to an axis-aligned `image.Rectangle`. Arbitrary PDF path clipping (`W`, `W*`) and soft masks require rasterizing clip paths with `golang.org/x/image/vector` into `*image.Alpha` stencil buffers and intersecting coverage masks. |
| **Font loading & glyph outlines** | `github.com/go-text/typesetting v0.3.5` (`font`, `font/opentype`, `font/cff`; Unlicense OR BSD-3-Clause) + `/Users/evan/projects/ntfonts` (`nimbleterminal.dev/ntfonts v0.3.1`; MIT + OFL-1.1 subsets) + `/Users/evan/projects/nttypeset/raster/raster.go` | Parses TTF/OTF/TTC (`glyf`, `CFF`, `CFF2`, `cmap`, `hmtx`, `vmtx`, bitmap/SVG glyphs); `ntfonts.Embedded` provides 7 OFL families (28 faces + symbol fallback); `nttypeset/raster` caches 1/4-px subpixel `*image.Alpha` glyph masks. | **Outlines by Glyph ID (not rune):** **Yes** — `(*font.Face).GlyphData(gid font.GID)` takes raw `font.GID` directly and returns `font.GlyphOutline` (`MoveTo`, `LineTo`, `QuadTo`, `CubeTo` segments).<br>**Gaps for PDF (`native/font`):** (1) Classic PostScript Type 1 (`.pfa`/`.pfb` `eexec` decryption + Type 1 charstring interpreter), (2) bare `/FontFile3` `/Subtype /Type1C` or `/CIDFontType0C` raw CFF streams not wrapped in an SFNT header (can either wrap in minimal `OTTO` SFNT or parse CFF INDEX/CharStrings directly), (3) PDF Type 3 content-stream glyph procs, (4) PDF encoding tables (`StandardEncoding`, `MacRomanEncoding`, `WinAnsiEncoding`, `/Differences`, predefined & embedded CMaps, `/ToUnicode`), and (5) Standard-14 AFM width tables + metric-compatible substitution. |
| **Text shaping** | `github.com/go-text/typesetting/shaping` in `/Users/evan/projects/nttypeset` | HarfBuzz-style OpenType shaping from Unicode runes to positioned `shaping.Glyph` runs; UAX #14 line breaking. | **Not used for PDF content streams** (and must not be): PDF content streams (`Tj`, `TJ`, `'`, `"`) already specify exact character codes / CIDs, glyph advances (`Widths` / `W` + `Tc`, `Tw`, `Tz`, `Ts`), and matrices (`Tm`, `Td`). Re-shaping Unicode would corrupt glyph IDs and placement. `nttypeset/raster`'s bounded subpixel glyph-mask cache design is directly reusable for Stage 3 glyph drawing. |
| **Colour handling** | `/Users/evan/projects/nthtml/document/colors.go` (`cssColor`, sRGB/HSL/hex premultiplication); `github.com/lucasb-eyer/go-colorful v1.4.1` (indirect in `ntpdf/go.mod`); `golang.org/x/image/colornames` | CSS color parsing, alpha premultiplication, CIE Lab / XYZ / sRGB conversions in `go-colorful`. | **Gaps for PDF (`native/color`):** PDF requires stateful stroking/non-stroking color spaces (`DeviceGray`, `DeviceRGB`, `DeviceCMYK`, `CalGray`, `CalRGB`, `Lab` with white/black points & `/Range`, `ICCBased` ICC v2/v4 profiles, `Indexed` lookup tables, `Separation`, `DeviceN`, `Pattern`) plus PDF Function evaluators (Types 0 sampled, 2 exponential, 3 stitching, 4 PostScript calculator). Needs a dedicated `native/color` package. |
| **Image decoders & scaling** | Go stdlib (`image/jpeg`, `image/png`, `image/gif`), `golang.org/x/image v0.47.0` (`ccitt`, `tiff`, `bmp`, `webp`, `draw`), `/Users/evan/projects/ntpicture/decoders`, `/Users/evan/projects/nthtml/document/image.go` | Bounded `DecodeConfig` pre-checks, bilinear/nearest scaling (`golang.org/x/image/draw`), CCITT Group 3/4 fax reader (`golang.org/x/image/ccitt`), baseline/progressive JPEG (`image/jpeg`). | **Reusable:** `image/jpeg` (baseline/progressive), `golang.org/x/image/ccitt` (for `CCITTFaxDecode` Group 3/4 with `/K`, `/Columns`, `/BlackIs1`, `/EndOfBlock`), `golang.org/x/image/draw` (affine/CatmullRom/BiLinear image transformation).<br>**Gaps for PDF:** (1) Raw PDF sample bit-unpacking (`1, 2, 4, 8, 16` bits/component interleaved across any PDF color space + `/Decode` linear mapping), (2) Adobe APP14 CMYK/YCCK JPEG inversion handling on `image.CMYK`, (3) `/ImageMask` stencil painting, `/Mask` color-key/explicit masks, and `/SMask` soft-mask alpha channels, and (4) Stage 7 `JBIG2Decode` and `JPXDecode` (JPEG 2000). |
| **Terminal surfaces** | `/Users/evan/projects/ntpicture` (`nimbleterminal.dev/ntpicture v0.1.5`), `/Users/evan/projects/ntcharts` (`canvas`) | Kitty graphics protocol (APC PNG + POSIX/JS shared-memory RGBA) and Unicode half-block glyph rendering; 2D terminal rune canvas. | `ntpicture` already consumes `*image.RGBA` in `ntpdf` `ImageMode` and can render side-by-side triage diffs in Ghostty/Kitty terminals (`ntpdf-conform show`). Our `native/displaylist` will also enable direct TTY cell projection and high-DPI/GPU surface backends without re-interpreting the PDF. |

---

## 5. Prior Art & Licensing Review

All licences were verified prior to writing any code and recorded in `THIRD_PARTY_NOTICES.md`.
**Strict rule:** **Zero code or test fixtures may be copied or translated from MuPDF (`AGPL-3.0`) or Poppler / Xpdf (`GPL-2.0` / `GPL-3.0`).**

### 1. Mozilla `pdf.js` (`https://github.com/mozilla/pdf.js`)
- **Code Licence:** **Apache-2.0** (compatible with MIT distribution when attribution/notices are preserved; note we are studying architecture, not copying JS code, and note that individual files in `test/pdfs/` carry heterogeneous upstream licences/`.link` files that must be checked per file before fetching).
- **Architectural lessons adopted:**
  - **Worker / Display split via a flat display list:** `src/core/evaluator.js` (`PartialEvaluator`) resolves resources, fonts, images, and graphics state on the worker side and emits a flat, self-contained `OperatorList` (`fnArray` + `argsArray`) consumed by `CanvasGraphics` and text extraction. This mirrors our `native/content` → `native/displaylist` → raster/text/TTY architecture.
  - **Upfront resource & font preparation:** Decoding streams, `/ToUnicode` CMaps, and font encodings during evaluation avoids lazy I/O failures mid-rasterization.
  - **Repair isolation:** `pdf.js`'s `XRef.indexObjects` full-file scan recovers broken xref tables, which is essential for browser compatibility on wild PDFs—confirming our separation of **Strict mode** (deterministic fail-closed validation) from an explicitly gated **Repair mode** (Stage 7) that logs every repair.

### 2. `pdfcpu` (`https://github.com/pdfcpu/pdfcpu`)
- **Code Licence:** **Apache-2.0** (pure Go, PDF 1.0–2.0 parser/validator/optimizer; no rendering).
- **Architectural lessons adopted:**
  - Clean separation between low-level COS types (`types`), cross-reference & object-stream resolution (`model`, `read.go`), stream filter pipelines (`filter`), encryption (`crypto`), and strict vs relaxed structural validation (`validate`).
  - Demonstrates Go idioms for handling PDF 1.5+ cross-reference streams (`/Type /XRef` with `/W` widths and PNG predictors), `/Type /ObjStm` compressed object streams, hybrid-reference files (`/XRefStm`), and incremental `/Prev` chains.

### 3. `hayro` (`https://github.com/LaurenzV/hayro`)
- **Code Licence:** Dual **Apache-2.0 OR MIT** (`#![forbid(unsafe_code)]` pure Rust).
- **Architectural lessons adopted:**
  - **Read-only zero-mutation COS layer (`hayro-syntax`):** Since `ntpdf` never edits or writes PDFs, our `native/cos` and `native/doc` layers can be strictly read-only over an immutable `[]byte` slice with lazy indirect-object resolution and cycle guards (`visited` sets + depth caps).
  - **Interpreter decoupled from backend (`hayro-interpret` → `Device`):** Interpreting graphics/text state, CTM, clipping, and color spaces once into device-independent primitives allows bitmap rasterization, vector inspection, and text extraction to share one interpreter.
  - **Isolated codec packages:** Keeping complex binary codecs (`ccitt`, `jbig2`, `jpeg2000`, `cmap`) isolated with dedicated fuzz targets prevents parser bugs from contaminating core document traversal.

---

## 6. ISO 32000-2:2020 (PDF 2.0) Clause Mapping by Stage

Every stage implements and tests specific clauses of **ISO 32000-2:2020**:

### Stage 1: Harness, Syntax, Lossless Filters, Standard Security, Document Structure & Inventory
- **§7.2 Lexical conventions:** character sets (§7.2.2), whitespace & comments (§7.2.3–7.2.4), names with `#xx` hex escapes (§7.3.5).
- **§7.3 Objects:** booleans (§7.3.2), integers & reals (§7.3.3), literal & hexadecimal strings (§7.3.4), names (§7.3.5), arrays (§7.3.6), dictionaries (§7.3.7), streams & indirect `/Length` (§7.3.8), `null` (§7.3.9), indirect objects & references (§7.3.10).
- **§7.4 Filters (lossless):** filter pipelines & `/DecodeParms` (§7.4.1–7.4.2), `ASCIIHexDecode` (§7.4.3), `ASCII85Decode` (§7.4.4), `LZWDecode` & `FlateDecode` (§7.4.5), LZW/Flate TIFF Predictor 2 & PNG Predictors 10–15 (§7.4.5.4), `RunLengthDecode` (§7.4.6).
- **§7.5 File structure:** header (§7.5.2), body (§7.5.3), cross-reference table (§7.5.4), file trailer (§7.5.5), incremental updates & `/Prev` (§7.5.6), object streams `/Type /ObjStm` (§7.5.7), cross-reference streams `/Type /XRef` & hybrid-reference `/XRefStm` (§7.5.8), linearized PDFs treated as standard xref (§Annex F).
- **§7.6 Encryption:** general encryption & `/Encrypt` dictionary (§7.6.1–7.6.2), RC4 & AES-128/AES-256 stream/string decryption (§7.6.3), Standard Security Handler Revisions 2–6 with empty/user password check (§7.6.4), crypt filters `/CF` & `/StmF`/`/StrF`/`/Identity` (§7.6.6).
- **§7.7 Document structure:** Document Catalog `/Type /Catalog` (§7.7.2), Page Tree `/Type /Pages` & `/Type /Page`, inherited attributes (`/MediaBox`, `/CropBox`, `/Resources`, `/Rotate`) (§7.7.3), name dictionaries `/Names` & `/Dests` (§7.7.4), `/Resources` dictionaries (§7.8.3), rectangles & dates (§7.9.4–7.9.5), file Metadata/Info (§14.3, §14.3.3).
- **§12.3 & §12.5.6.5 Structure navigation:** destinations (§12.3.2), document outline tree `/Outlines` (§12.3.3), link annotations `/Subtype /Link`, `/Rect`, `/Dest`, and `/A` (`/S /URI`, `/S /GoTo`) (§12.5.2, §12.5.6.5, §12.6.4.2, §12.6.4.8).

### Stage 2: Vector Graphics
- **§8.2–8.3 Coordinate systems:** user space, device space, CTM, `cm` operator (§8.3.2–8.3.4).
- **§8.4 Graphics state:** `q`/`Q` stack, `w`, `J`, `j`, `M`, `d`, `ri`, `i`, `gs` (`ExtGState` basic stroke/dash/miter entries) (§8.4.1–8.4.5).
- **§8.5 Path construction & painting:** `m`, `l`, `c`, `v`, `y`, `h`, `re` (§8.5.2); `S`, `s`, `f`, `F`, `f*`, `B`, `B*`, `b`, `b*`, `n` (§8.5.3); non-zero winding (§8.5.3.3.2) and even-odd (§8.5.3.3.3) rules; clipping path operators `W`, `W*` (§8.5.4).
- **§8.6.4 Device colour spaces:** `DeviceGray` (`g`/`G`), `DeviceRGB` (`rg`/`RG`), `DeviceCMYK` (`k`/`K`), `CS`/`cs`, `SC`/`sc`, `SCN`/`scn`.
- **§8.8 & §8.10 Form XObjects:** `Do` operator (§8.8), `/Subtype /Form`, `/BBox`, `/Matrix`, `/Resources` (§8.10).

### Stage 3: Text & Fonts
- **§9.2–9.4 Text state, positioning & showing:** `BT`/`ET`, `Tc`, `Tw`, `Tz`, `TL`, `Tf`, `Tr` (all rendering modes 0–7), `Ts` (§9.3); `Td`, `TD`, `Tm`, `T*` (§9.4.2); `Tj`, `TJ`, `'`, `"` (§9.4.3).
- **§9.6 Simple fonts:** Type 1 & Standard 14 fonts (§9.6.2, §9.6.2.2), Multiple Master (§9.6.2.3), TrueType (§9.6.3), Font subsets (§9.6.4), Type 3 fonts (`d0`, `d1`, `/CharProcs`) (§9.6.5), `/FontDescriptor` (§9.8).
- **§9.7 Composite fonts:** Type 0 (§9.7.1), CIDSystemInfo (§9.7.3), CIDFontType0 & CIDFontType2, `/DW`, `/W`, `/CIDToGIDMap` (§9.7.4), CMaps (`usecmap`, `begincodespacerange`, `beginbfchar`, `beginbfrange`, `begincidchar`, `begincidrange`) (§9.7.5).
- **§9.6.6 & §9.10 Encodings & text extraction:** character encodings & `/Differences` (§9.6.6, Annex D), `/ToUnicode` CMaps & ActualText / Unicode mapping (§9.10.2–9.10.3).

### Stage 4: Images & Advanced Colour Spaces
- **§7.4.8–7.4.9 Image filters:** `DCTDecode` including CMYK & Adobe APP14 marker (§7.4.8), `CCITTFaxDecode` Group 3/4 (§7.4.6 / §7.4.9).
- **§8.9 Images:** `/Subtype /Image` XObjects (§8.9.5), sample representation & `/Decode` arrays (§8.9.2–8.9.5.2), image coordinate space (§8.9.4), stencil `/ImageMask` & explicit/color-key `/Mask` (§8.9.6), inline images `BI`/`ID`/`EI` (§8.9.7), image `/SMask` (§11.6.5.3).
- **§7.10 Functions:** Type 0 sampled (§7.10.2), Type 2 exponential (§7.10.3), Type 3 stitching (§7.10.4), Type 4 PostScript calculator subset (§7.10.5).
- **§8.6.5–8.6.6 CIE & special colour spaces:** `CalGray` (§8.6.5.2), `CalRGB` (§8.6.5.3), `Lab` (§8.6.5.4), `ICCBased` (§8.6.5.5), `Indexed` (§8.6.6.3), `Separation` (§8.6.6.4), `DeviceN` (§8.6.6.5).

### Stage 5: Shadings & Patterns
- **§8.7.3 Tiling patterns:** colored (`PaintType 1`) and uncolored (`PaintType 2`) tiling patterns, `/BBox`, `/XStep`, `/YStep`, `/Matrix` (§8.7.3.1–8.7.3.3).
- **§8.7.4 Shading patterns & `sh` operator:** `/PatternType 2` (§8.7.4.2), `sh` (§8.7.4.4), Shading Dictionaries (§8.7.4.5): Type 1 function-based (§8.7.4.5.2), Type 2 axial (§8.7.4.5.3), Type 3 radial (§8.7.4.5.4), Type 4 free-form Gouraud triangle mesh (§8.7.4.5.5), Type 5 lattice-form Gouraud mesh (§8.7.4.5.6), Type 6 Coons patch mesh (§8.7.4.5.7), Type 7 tensor-product patch mesh (§8.7.4.5.8).

### Stage 6: Transparency
- **§11.1–11.7 Transparency imaging model:** basic compositing & blend modes (`Normal`, `Multiply`, `Screen`, `Overlay`, `Darken`, `Lighten`, `ColorDodge`, `ColorBurn`, `HardLight`, `SoftLight`, `Difference`, `Exclusion`, non-separable `Hue`, `Saturation`, `Color`, `Luminosity`) (§11.3), transparency groups (`/S /Transparency`, isolated `/I`, knockout `/K`) (§11.4), soft masks (`/SMask` `/S /Alpha` & `/S /Luminosity`, `/BC`, `/TR`) (§11.5–11.6.5), constant alpha `/CA` & `/ca` and `/AIS` in `ExtGState` (§11.6.4, §8.4.5).

### Stage 7: Repair Mode, Annotations / AcroForm Appearances, JBIG2 & JPEG 2000 (Ordered by Scoreboard)
- **Repair mode (profile-gated):** malformed xref reconstruction, wrong stream `/Length` scan to `endstream`, missing `endobj`, offset drift recovery (with full repair audit log).
- **§12.5.5 & §12.7 Annotation & AcroForm appearances:** `/AP` (`/N` appearance streams, `/AS` appearance state) (§12.5.5), `/AcroForm` fields & `/NeedAppearances` widget rendering (§12.7).
- **§7.4.7 `JBIG2Decode`:** JBIG2 bi-level streams and `/JBIG2Globals` (§7.4.7).
- **§7.4.9 `JPXDecode`:** JPEG 2000 streams (§7.4.9).

### Permanently Out of Scope (Declined Cleanly by Design)
- **§12.6.4.17 JavaScript actions (`/S /JavaScript`, `/Names /JavaScript`)**
- **Annex K / legacy XFA forms (`/AcroForm /XFA`)**
- **§13 Multimedia, Sound, Movie, RichMedia & 3D annotations (`/Subtype /3D`, `/RichMedia`, `/Movie`, `/Sound`)**
- **§12.6.4.5 Launch actions (`/S /Launch`)**
