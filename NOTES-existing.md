# Architecture, Security Profiles, Prior Art & ISO 32000-2 Notes

This document summarizes `nimbleterminal.dev/ntpdf`'s pure-Go architecture,
capability-gating and confinement model, ecosystem building blocks, prior-art
and differential-oracle acknowledgments, and ISO 32000-2:2020 coverage.

---

## 1. `ntpdf` Architecture Overview

### Module & Build Targets

- **Module:** `nimbleterminal.dev/ntpdf` (`go 1.26.8`, MIT License, Copyright 2026 Neomantra Corp).
- **Zero CGO / Zero Sub-Runtimes:** 100% pure Go (`CGO_ENABLED=0`) across Linux, macOS, Windows, browser WebAssembly (`GOOS=js GOARCH=wasm`), and WASI (`GOOS=wasip1 GOARCH=wasm`), with zero C++/WASM PDF sub-runtimes and zero external JS/CDN shims.
- **Packages:**
  - `nimbleterminal.dev/ntpdf` — Bubble Tea v2 terminal PDF viewer widget (`Model`), pluggable `Renderer` / `ContextRenderer` / `RendererFactory`, lazy per-page `TextMode` extraction (`lazyDocPages`), pure-Go `DefaultRendererFactory`, `ntmediabox` confined worker client/server (`WorkerRendererFactory`, `ServeWorker`), and terminal string sanitization (`SanitizeForTerminal`).
  - `nimbleterminal.dev/ntpdf/native` — Pure-Go ISO 32000-2 PDF engine factored into read-only COS parsing (`native/cos`), encryption (`native/crypt`), stream filters including `JBIG2Decode` and `JPXDecode` (`native/filter`), document structure & optional content (`native/doc`), upfront & lazy per-page feature inventory (`native/inventory`), font/CMap loading & caching (`native/font`, `native/text`), colour spaces & functions (`native/color`), content-stream interpretation (`native/content`), display list (`native/displaylist`), and scanline/analytic RGBA rasterization with transparency & mesh shadings (`native/raster`).
  - `nimbleterminal.dev/ntpdf/render` — Profile-gated headless rendering API (`Open`, `Factory`, `Inspector`) and profile-intersecting OS-confined worker (`WorkerRendererFactory`, `ServeWorker`).
  - `nimbleterminal.dev/ntpdf/pdfdoc` — Standalone headless PDF preflight validator and text/box reader wrapping `github.com/ledongthuc/pdf` with lexical/xref/stream/predictor/image budgets and panic recovery.
  - `nimbleterminal.dev/ntpdf/conformance` — Differential conformance harness (`ntpdf-conform`), perceptual Oklab pixel comparator, structure/inventory/text verifiers, and structural test-case reducer.
  - `examples/` — Separate Go module (`go.mod` + `wasm.work`) with five Bubble Tea / Booba demos (`pdfview`, `gallery`, `report`, `inspector`, `pagedims`) and a deterministic PDF 1.4 fixture builder (`examples/internal/pdfdoc`).

### Public API Surface

- **Widget & configuration (`config.go`, `pdfview.go`, `viewport.go`, `sanitize.go`):**
  - `New(cols, rows int) Model`, `NewWithConfig(cfg Config) Model`
  - `Config`, `Limits` (`MaxFileBytes`, `MaxPages`, `MaxStreamBytes`, `MaxInflatedBytes`, `MaxImagesPerPage`, `MaxRenderDPI`, `MaxRenderPixels`), `KeyMap`, `DefaultKeyMap()`, `Styles`, `DefaultStyles()`, `DefaultRenderDPI` (`300`)
  - `Mode` (`TextMode`, `ImageMode`), `RenderMode` (`RenderGlyph`, `RenderKitty`, `RenderAuto`), `FitMode` (`FitContain`, `FitFill`, `FitCover`), `FitAnchor`, `Viewport`
  - Document loading & lifecycle: `SetPDF(path)`, `SetPDFData(name, data)`, `SetPageImage(page, img)`, `Init()`, `Update(msg)`, `View()`, `Stop()`, `Keep()`, `KeepOnMainScreen()`, `Dispose()`, `Close()`
  - Navigation & inspection: `Page()`, `SetPage(n)`, `NextPage()`, `PrevPage()`, `NumPages()`, `Name()`, `PageDimensions(n)`, `PagePointSize(n)`, `PageImageCount(n)`, `TextView(cols, rows)`, `Image()`, `Renderer()`, `HasRenderer()`, `RendererErr()`, `Err()`, `Zoom()`, `ZoomIn()`, `ZoomOut()`, `PanLeft()`, `PanRight()`, `PanUp()`, `PanDown()`, `ResetView()`
  - Sanitization: `SanitizeForTerminal(s string) string`
- **Renderer abstraction (`image.go`, `native_renderer.go`, `limits.go`, `worker.go`):**
  - `Renderer`: `RenderPage(pageNum, dpi int) (image.Image, error)`, `Close() error` (1-indexed pages)
  - `ContextRenderer`: embeds `Renderer` + `RenderPageContext(ctx context.Context, pageNum, dpi int) (image.Image, error)`
  - `RenderPageContext(ctx, r, pageNum, dpi)` helper + `ErrRendererStopped`
  - `RendererFactory`: `func(name string, data []byte) (Renderer, error)`
  - `DefaultRendererFactory()`, `DefaultRendererFactoryWithLimits(limits Limits)`
  - `WorkerConfig`, `WorkerRendererFactory(cfg WorkerConfig)`, `ServeWorker(conn, limits)`, `ServeWorkerWithFactory(conn, limits, factory)`
- **Profile-gated renderer (`render/render.go`, `render/worker.go`):**
  - `Open(name string, data []byte, profile native.Profile) (Renderer, error)`
  - `Factory(profile native.Profile) ntpdf.RendererFactory`
  - `ConfinedWorkerConfig`, `WorkerRendererFactory(cfg ConfinedWorkerConfig)`, `ServeWorker(conn, servingProfile)`
- **Headless reader (`pdfdoc/pdfdoc.go`):**
  - `Open(data []byte, limits Limits) (*Document, error)`
  - `Document.NumPages() int`, `Document.Version() string`, `Document.Info() Info`
  - `Document.MediaBox(page int) (Box, bool, error)`, `Document.PageSize(page int) (wPt, hPt float64, ok bool, err error)`
  - `Document.PageText(page int) (string, error)`, `Document.PageTextRuns(page int) ([]pdf.Text, error)`
  - `Document.PageImages(page int) int`
  - `HeaderVersion(data []byte) string`, `FormatDate(s string) string`

### Lazy Open & Cross-Page Caching

Opening large multi-page documents stays fast across both `ImageMode` and `TextMode`:
1. **Lazy `TextMode` extraction (`openLazyDocumentPages` / `lazyDocPages`):** At open time, `pdfdoc.Open` validates stream/xref budgets and resolves only `NumPages` and per-page `MediaBox` geometry; `PageTextRuns` and `PageImages` are deferred until a page is actually viewed in `TextMode` (or queried via `TextView` / `PageImageCount`).
2. **Lazy per-page feature inventory (`inventory.PageScanner`):** `DefaultRendererFactoryWithLimits` validates document-level syntax, encryption, and `/Catalog` policy gates upfront and scans each page's content/resources on demand during `RenderPageContext`, caching the per-page verdict.
3. **Document-level font & glyph outline caching (`doc.Document` + `font.Font`):** Parsed `*font.Font` instances are cached by `(objID, profileMask)` across pages on `doc.Document`, and OpenType/CFF glyph outlines are cached per `GID` on `font.Font` under mutex synchronization.

---

## 2. Profiles and Sandboxing Across NT

NimbleTerminal expresses sandboxing, resource budgets, and capability gates through three cooperating layers:

1. **OS Process Confinement (`nimbleterminal.dev/ntconfine`, `pkg/confine`):**
   - `confine.Policy` has a **closed-by-default zero value**: no readable/writable/executable paths, no network, no `/dev/tty`, `AllowUnsandboxed: false` (fails closed with `ErrUnavailable` if Landlock+seccomp on Linux or `sandbox-exec` on macOS is unavailable), and Linux `rlimits` (`RLIMIT_CORE=0`, `NOFILE=1024`, `AS=16 GiB`, `NPROC=4096`).
   - Serialized inside `StageSpec` JSON (`DisallowUnknownFields()`—unknown fields fail closed rather than being ignored).
2. **Hostile-Peer Worker Protocol & Budget Tightening (`nimbleterminal.dev/ntmediabox`, `pkg/mediabox`):**
   - `StartRenderHelper` / `StartHelper` launches the confined worker connected over `fd 3` (`socketpair`).
   - `RenderClient` / `ServeRender` enforce hard pre-allocation wire ceilings (`MaxRenderDataBytes = 128 MiB`, `MaxRenderMetaBytes = 16 MiB`, `MaxRenderSide = 8192`, `MaxRenderPixels = 32 Mi` / `128 MiB RGBA`, `MaxErrBytes = 1024`) and strip terminal escape/bidi sequences from worker errors.
   - Confined failures wrap `&confinedLoadError{}` so `ntpdf.Model` fails closed without ever reparsing untrusted bytes in the host process.
3. **Named Capability Profiles & Feature Gates (`native.Profile`):**
   - Following `ntbrowser/profile`, `native.Profile` is a value-type struct whose **zero value has every gate closed**.
   - Named built-in presets (`locked`, `safe`, `strict`, `default`) open explicit sets of `Gate` capabilities; JSON profile definitions specify an optional `"base"` preset plus overrides decoded with `DisallowUnknownFields()`.
   - `native.IntersectProfiles(serving, requested)` merges worker and request profiles monotonically (**tighter budgets win; a gate is open only if permitted by both worker policy and request; `RefuseActiveContent` is monotonic OR**).
   - Permanently declined features (`GateForbidden`: `JavaScript`, `XFA`, `LaunchAction`, `Annot3D`, `Multimedia`, `CryptPubKey`) are refused unconditionally regardless of profile.

---

## 3. Ecosystem Building Blocks

| Area | Package | Role in `ntpdf` |
| --- | --- | --- |
| **Vector rasterizer** | `native/internal/rasterx` (BSD-3-Clause `neomantra/rasterx` v0.1.1 fork of `srwiley/rasterx` over `golang.org/x/image/vector`, internalized so downstream modules need no `replace` directive) | Pure-Go 2D scanline/analytic anti-aliased path filler (`Filler`, `ScannerGV` non-zero & even-odd rules), stroker (`Stroker`), and dasher (`Dasher`), paired with tight device-bbox clipping and bounded `*image.Alpha` clip/soft-mask stencils in `native/raster`. |
| **Font loading & glyph outlines** | `github.com/go-text/typesetting v0.3.5` (Unlicense OR BSD-3-Clause) + `nimbleterminal.dev/ntfonts v0.3.1` (MIT + OFL-1.1) | SFNT/TTF/OTF/CFF parsing (`GlyphDataOutline` by raw `GID`), embedded OFL Standard-14 metric-compatible substitutes (`IBM Plex Sans`, `IBM Plex Mono`, `Source Serif 4`, `Noto Sans Symbols 2`), supplemented by pure-Go Type 1 `.pfa`/`.pfb` `eexec` + charstring decoding, Type 3 `/CharProcs`, and embedded BSD-3-Clause Adobe CJK CMaps (`native/text/cjk_cmaps.bin.gz`). |
| **Colour & functions** | `native/color` | Stateful PDF colour spaces (`DeviceGray`, `DeviceRGB`, `DeviceCMYK` 4D SWOP LUT, `CalGray`, `CalRGB`, `Lab`, `ICCBased`, `Indexed`, `Separation`, `DeviceN`, `Pattern`) and PDF Function evaluators (Types 0, 2, 3, 4). |
| **Image codecs** | Go stdlib (`image/jpeg`, `image/png`), `golang.org/x/image/ccitt`, `native/filter` | Bounded `DCTDecode` (including 4-channel CMYK/YCCK + centered chroma upsampling), `CCITTFaxDecode` Group 3/4, pure-Go `JBIG2Decode` (MQ + Huffman + generic/refinement/symbol/halftone regions), pure-Go `JPXDecode` (5/3 reversible & 9/7 irreversible wavelets), sample bit-unpacking (`1..16` bpc), `/ImageMask`, `/Mask`, and `/SMask`. |
| **Terminal & WASM surfaces** | `nimbleterminal.dev/ntpicture v0.1.5` | Kitty graphics protocol (APC PNG + POSIX/JS shared-memory RGBA) and Unicode half-block glyph rendering. |

---

## 4. Acknowledgments & Prior Art

All licences were verified and recorded in [THIRD_PARTY_NOTICES.md](./THIRD_PARTY_NOTICES.md).
**Strict policy:** Zero code or test fixtures were copied or translated from MuPDF (`AGPL-3.0`) or Poppler / Xpdf (`GPL-2.0` / `GPL-3.0`).

### Differential Conformance Oracle — Chromium PDFium
- **Chromium PDFium** (`https://pdfium.googlesource.com/pdfium`, **BSD-3-Clause**):
  Earlier versions of `ntpdf` bound PDFium via `go-pdfium`/`wazero` and `@embedpdf/pdfium`. During the ground-up development of `ntpdf/native`, PDFium (build 8111) served as our differential reference oracle (`pdfium-8111-v4`) across `micro`, `regress`, `veraPDF`, `mozilla/pdf.js`, `Isartor`, and `GovDocs1` corpora — calibrating perceptual Oklab diff thresholds, SWOP `DeviceCMYK` colorimetry, `CalRGB`/`CalGray` white-point adaptation, constant-spacing pattern cells, and axis-aligned image/clip pixel snapping (documented in [DECISIONS.md](./DECISIONS.md)). All runtime PDFium dependencies have been removed; `ntpdf` ships 100% pure Go.

### Architectural References Studied (No Code Copied)
1. **Mozilla `pdf.js`** (`https://github.com/mozilla/pdf.js`, **Apache-2.0**): studied for evaluator/display-list separation (`OperatorList`) and strict vs. xref-repair isolation.
2. **`pdfcpu`** (`https://github.com/pdfcpu/pdfcpu`, **Apache-2.0**): studied for idiomatic Go COS, xref-stream, object-stream, filter, and encryption package factoring.
3. **`hayro`** (`https://github.com/LaurenzV/hayro`, **Apache-2.0 OR MIT**): studied for read-only COS parsing over immutable byte slices, interpreter-to-device decoupling, and isolated pure-safe binary codecs (`jbig2`, `jpeg2000`, `cmap`).

---

## 5. ISO 32000-2:2020 (PDF 2.0) Clause Mapping

### Stage 1: Syntax, Lossless Filters, Standard Security, Document Structure & Inventory
- **§7.2–7.3 Lexical conventions & COS objects:** booleans, integers, reals, literal & hex strings, `#xx`-escaped names, arrays, dictionaries, streams & indirect `/Length`, indirect references.
- **§7.4 Lossless filters:** `ASCIIHexDecode`, `ASCII85Decode`, `LZWDecode`, `FlateDecode`, TIFF Predictor 2 & PNG Predictors 10–15, `RunLengthDecode`.
- **§7.5 File structure:** classic `xref` tables, `trailer`, incremental `/Prev` updates, `/Type /ObjStm` compressed object streams, `/Type /XRef` streams, hybrid `/XRefStm`, linearized PDFs.
- **§7.6 Encryption:** Standard Security Handler Revisions 2–6 (RC4 40–128-bit, AES-128, AES-256) with empty user-password unlock, `/CF` crypt filters, `/Identity` streams.
- **§7.7, §12.3, §12.5, §14.3 Document structure:** `/Catalog`, `/Pages` tree & inherited `/MediaBox`/`/CropBox`/`/Resources`/`/Rotate`, `/Names` & `/Dests`, `/Outlines`, `/Subtype /Link` annotations (`/URI`, `/GoTo`), trailer `/Info`.

### Stage 2: Vector Graphics & Form XObjects
- **§8.2–8.5 Graphics state & paths:** `q`/`Q`, `cm`, `w`, `J`, `j`, `M`, `d`, `ri`, `i`, `gs`; path construction (`m`, `l`, `c`, `v`, `y`, `h`, `re`), painting (`S`, `s`, `f`, `F`, `f*`, `B`, `B*`, `b`, `b*`, `n`), non-zero & even-odd winding, clipping (`W`, `W*`).
- **§8.6.4 & §8.10:** `DeviceGray`, `DeviceRGB`, `DeviceCMYK`, and `/Subtype /Form` XObjects (`Do`).

### Stage 3: Text, Fonts & Predefined CJK CMaps
- **§9.2–9.4 Text state & positioning:** `BT`/`ET`, `Tc`, `Tw`, `Tz`, `TL`, `Tf`, `Tr` (modes 0–7 including clip), `Ts`, `Td`, `TD`, `Tm`, `T*`, `Tj`, `TJ`, `'`, `"`.
- **§9.6–9.10 Fonts & encodings:** Type 1, Multiple Master, Standard-14 (metric-matched OFL substitution), TrueType, bare CFF (`/Type1C`, `/CIDFontType0C`), Type 3 (`/CharProcs`), Composite Type 0 (`CIDFontType0` & `CIDFontType2`, `/DW`, `/W`, `/CIDToGIDMap`), embedded & 88 predefined Adobe CJK CMaps, `/Encoding` + `/Differences`, `/ToUnicode` & reading-order text extraction.

### Stage 4: Images, Functions & CIE/Special Colour Spaces
- **§7.4.8–7.4.9 & §8.9 Images:** `DCTDecode` (RGB/Gray/CMYK/YCCK), `CCITTFaxDecode` (Group 3/4), raw `1..16` bpc samples, `/Decode` arrays, `/ImageMask`, explicit & color-key `/Mask`, `/SMask`, inline images (`BI`/`ID`/`EI`).
- **§7.10 & §8.6.5–8.6.6:** Functions (Types 0, 2, 3, 4) and `CalGray`, `CalRGB`, `Lab`, `ICCBased`, `Indexed`, `Separation`, `DeviceN` colour spaces.

### Stage 5: Tiling Patterns & Shadings 1–7
- **§8.7.3 Tiling patterns:** colored (`PaintType 1`) and uncolored (`PaintType 2`) tiling patterns with constant-spacing cell caching.
- **§8.7.4 Shadings (`sh` & `/PatternType 2`):** Type 1 (function), Type 2 (axial), Type 3 (radial), Type 4 (free-form Gouraud mesh), Type 5 (lattice Gouraud mesh), Type 6 (Coons patch mesh), Type 7 (tensor-product patch mesh).

### Stage 6: Transparency & Optional Content
- **§11.1–11.7 Transparency:** all 16 separable & non-separable blend modes, isolated (`/I`) and knockout (`/K`) transparency groups, `/Alpha` and `/Luminosity` `/SMask` (with `/BC` and `/TR`), `/CA`, `/ca`, `/AIS`.
- **§8.11 Optional Content:** `/OCProperties` (`/BaseState`, `/ON`, `/OFF`, `/AS` `/View`), `/OCG` intents, `/OCMD` (`/P`, `/VE`), `BDC`/`EMC`, XObject & Annotation `/OC`.

### Stage 7: Repair Mode, Annotations / AcroForm, JBIG2 & JPEG 2000
- **§7.5.4 Repair mode (`GateRepair`):** malformed xref reconstruction, wrong stream `/Length` recovery, missing `endobj` tolerance, explicit `Repairs` audit log.
- **§12.5.5 & §12.7 Annotations & AcroForm:** `/AP` (`/N`, `/AS`) appearance streams and `/AcroForm` widget field rendering (`Tx`, `Btn`, `Ch`).
- **§7.4.7 & §7.4.9 Heavy codecs:** pure-Go `JBIG2Decode` (with `/JBIG2Globals`) and `JPXDecode` (JP2 container & raw J2K codestream, 5/3 & 9/7 DWT, ICT/RCT/sYCC).

### Permanently Declined by Design (`GateForbidden`)
- **§12.6.4.17 JavaScript (`/S /JavaScript`, `/Names /JavaScript`)**
- **Annex K / legacy XFA forms (`/AcroForm /XFA`)**
- **§13 Multimedia, Sound, Movie, RichMedia & 3D annotations (`/Subtype /3D`, `/RichMedia`, `/Movie`, `/Sound`)**
- **§12.6.4.5 Launch actions (`/S /Launch`)**
