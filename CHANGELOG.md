# CHANGELOG

## v0.9.0 (2027-01-01)

- **Go 1.27:** Require Go 1.27 or newer. TinyGo builds use it too, with an Ultraviolet fork that TinyGo 0.45.0 can compile.
- **Dependency upgrades:** Upgrade `nimbleterminal.dev/ntmediabox` to v0.8.0, `nimbleterminal.dev/ntpicture` to v0.4.0, `charm.land/bubbletea/v2` to v2.4.2, and `charm.land/lipgloss/v2` to v2.1.2, and the demos to `nimbleterminal.dev/booba` v0.16.1.

## v0.8.0 (2026-12-15)

- **TinyGo 0.45.0+ & full-module WASI support:** Add TinyGo 0.45.0+ (`-gc=boehm`) support across native, `wasm` (`GOOS=js GOARCH=wasm`), and `wasip1` (`GOOS=wasip1 GOARCH=wasm`) targets, including `Taskfile.yml` tasks (`tinygo-version`, `test-tinygo`, `build-wasm-site-tinygo`, `check-tinygo`), a parallel `tinygo` GitHub Actions CI job, browser demo builds (~50% smaller `.wasm` binaries), and full-module `GOOS=wasip1 GOARCH=wasm go build ./...` by splitting worker wire helpers onto `nimbleterminal.dev/ntmediabox/pkg/mediabox` with fail-closed WASM worker subprocess stubs.
- **CFF, SFNT, JPX, and LZW security & fuzz hardening:**
  - Preflight embedded CFF 1.0 programs (`Name` and `Top DICT` INDEX count `== 1`, `offset[0] == 1`, `CharStrings`/`Private`/`LocalSubrs`/`FDSelect`/`FDArray` bounds, `float32` BCD real operand parity, and per-glyph Type 2 charstring `32,768`-step and `4,096`-stem budgets) and embedded SFNT streams (`uint64` directory, `head`/`maxp`, `hhea.numberOfHMetrics`, `loca`/`glyf` contour endpoints, and 32-bit `cmap` bounds while filtering to PDF outline/metric/cmap tables) before invoking `go-text/typesetting`.
  - Require an `SOD` (`0xFF93`) marker after J2K `SOT` (`0xFF90`), guard `EOC` (`0xFFD9`) trimming and `PSOT` bounds, and cap JP2 `cmap` channel expansion to `<= 5` channels before allocating pixel planes.
  - Poll wall-clock `ctx.Deadline()` during zero-output LZW Clear-code runs on single-threaded WASM runtimes, and fix return/call operand evaluation order across examples and tests.
- **Dependency upgrades & `wasm.work` retirement:** Upgrade `charm.land/bubbletea/v2` to v2.3.0 (retiring `wasm.work` and the browser Bubble Tea `replace` fork), `nimbleterminal.dev/booba` to v0.14.0 (`@nimbleterminal/ntwebterm` v0.6.2), `nimbleterminal.dev/ntpicture` to v0.3.1, `nimbleterminal.dev/ntmediabox` to v0.3.0, `nimbleterminal.dev/ntconfine` to v0.4.0, `golang.org/x/image` to v0.49.0, `golang.org/x/sys` to v0.51.0, `golang.org/x/text` to v0.45.0, `github.com/ledongthuc/pdf`, `github.com/charmbracelet/ultraviolet`, and `github.com/mattn/go-runewidth` to v0.0.33.

## v0.7.1 (2026-12-01)

- Add local PDF file opening (`o`) and drag-and-drop support in both native `pdfview` (directory/PDF modal picker and bracketed-paste path drops) and the browser WASM viewer (`Open PDF…` button, drop overlay, and cross-tab local IndexedDB handoff).
- Initialize `ntwebterm` in parallel before starting the Go WASM runtime in `web/site.js` so `ntpicture`'s 250 ms Kitty capability probe never races cold WebGPU or WASM initialization.
- Upgrade `nimbleterminal.dev/booba` to v0.13.1 (`ntwebterm` v0.6.1), `nimbleterminal.dev/ntpicture` to v0.2.0 (`NT_KITTY`), `nimbleterminal.dev/ntmediabox` & `ntconfine` to v0.2.0, `charm.land/bubbletea/v2` to v2.2.0 (`nm-wasm-js`), `charm.land/bubbles/v2` to v2.2.2, `charm.land/lipgloss/v2` to v2.1.1, and `golang.org/x/image` to v0.48.0.

## v0.7.0 (2026-12-01)

`v0.7.0` replaces the PDFium/WASI/JS-shim stack with `ntpdf/native`, a 100% pure-Go (`CGO_ENABLED=0`) PDF parsing, text extraction, and display-list rasterization engine with capability-gated security profiles across native OS targets, browser WebAssembly, and WASI.

- **Pure-Go PDF engine (`ntpdf/native` & `ntpdf/render`) and PDFium removal:** Replace `go-pdfium`, `wazero`, `go-commons-pool`, and `ntshim/pdfium` (`@embedpdf/pdfium`) with a 100% pure-Go PDF 1.7 / ISO 32000-2 parsing and display-list rasterization engine (`CGO_ENABLED=0`). `ImageMode` and `TextMode` now run natively across OS targets, `GOOS=js GOARCH=wasm`, and `GOOS=wasip1 GOARCH=wasm` with zero embedded C++ WASM runtimes or external JS/CDN shims.
- **Full-fidelity rendering & CJK/Type 3 text extraction:** Support COS, `/ObjStm`, and `/XRef` stream parsing (plus optional broken-xref recovery under `DefaultProfile`), RC4 and AES-128/AES-256 empty-user-password decryption, vector paths and clipping, TrueType/OpenType/Type 1/CFF/CID/Type 3 fonts (`go-text/typesetting` + `ntfonts` Standard 14 fallback) with embedded BSD-3-Clause Adobe CJK CMaps, DCT/Flate/LZW/RunLength/ASCIIHex/ASCII85/CCITT Group 3 (`K = 0` 1D and `K > 0` mixed 2D) and Group 4 (`K < 0`)/JBIG2 (`JBIG2Decode`)/JPEG 2000 (`JPXDecode`) and inline images, CIE (`CalGray`, `CalRGB`, `Lab`), ICC v2/v4, CMYK, `Separation`, and `DeviceN` colour spaces, Type 0/2/3/4 functions, tiling patterns, Shadings 1–7, 16-mode transparency/soft-mask/isolated & knockout group compositing, optional content layers (`/OCProperties`), and annotation/AcroForm `/AP` appearance streams.
- **Capability-gated security profiles & clean declines:** Add closed-by-default `native.Profile` presets via `native.BuiltinProfile` (`"locked"`, `"safe"`, `"strict"`, `"default"`, plus `StrictProfile` and `DefaultProfile` helpers) with monotonic `IntersectProfiles`, `RefuseActiveContent`, structured `*native.DeclinedError` reporting (*"decline, never misrender"*) for active or unsupported PDF features (`JavaScript`, `XFA`, `/Launch`, `3D`, non-empty user passwords, public-key encryption), `Budget` enforcement (`MaxFileBytes`, `MaxObjects`, `MaxPages`, `MaxStreamBytes`, `MaxInflatedBytes`, `MaxDepth`, `MaxImagePixels`, `MaxOperators`, `Timeout`), bounded live transparency/soft-mask surfaces, and terminal/bidi string sanitization (`Structure.Sanitized()`).
- **Lazy loading & streaming confined worker metadata:** Load page dimensions, positioned text runs, feature inventory, and font programs lazily on demand; stream per-run and per-glyph metadata incrementally across the `ntmediabox` + `ntconfine` worker boundary with cooperative cancellation and unified CJK/Type 3 text fallback across local and custom renderer factories.
- **`ntpdf/pdfdoc` preflight & Form XObject hardening:** Accurately budget `JPXDecode`, `JBIG2Decode`, `CCITTFaxDecode`, `LZWDecode`, and PNG predictor filter chains without double-charging streams; preflight encrypted streams and indirect `/Length` & `/DecodeParms` values against active `xref` entries; handle benign duplicate dictionary keys, inherited `/CropBox null` overrides, and UTF-8 `/Info` strings; and bound nested Form XObject text/image traversal under `MaxFormDepth`.
- **Differential conformance harness & 23 fuzz targets:** Add `nimbleterminal.dev/ntpdf/conformance` (`ntpdf-conform`) with committed golden expectations for in-tree `micro` and `regress` fixtures (`40` files / `49` pages: `46 PASS`, `3 DECLINED`, `0 DIFF`) and out-of-tree `public` validation across `veraPDF`, `mozilla/pdf.js`, `Isartor`, and `GovDocs1` (`36` files / `69` pages: `62 PASS`, `7 DECLINED`; `76` files / `118` pages total: `108 PASS`, `10 DECLINED`, `0 DIFF`, `0 ERROR`), replace AGPL test fixtures with clean-room MIT equivalents (`THIRD_PARTY_NOTICES.md`), and expand fuzzing from 10 to 23 targets across `ntpdf`, `render`, `pdfdoc`, and `native/*`.
- **Demos & dependencies:** Start `pdfview` in `ImageMode` by default, ship self-contained browser WASM demos via `booba` v0.12.1 without external PDF shims, and add `github.com/go-text/typesetting` v0.3.5 and `nimbleterminal.dev/ntfonts` v0.3.1.

## v0.6.1 (2026-11-06)

- Mount nothing for PDFium's WASI filesystem. Documents arrive as bytes, and go-pdfium's default of mounting `/` made an OS-confined worker (Landlock) fail to start PDFium at `fd_prestat_get` with permission denied; gloss's `--strict` and its Linux tests saw every PDF worker answer EOF.
- Add fuzz targets for worker metadata round trips, PDF stream filter round trips, and malformed stream decoding across read buffer sizes, bringing the total to ten targets.
- Discover fuzz targets automatically for `task fuzz` and CI smoke campaigns, preserve CI crash reproducers as artifacts, and document the existing ntfuzz fleet integration.
- Update the pprof and pflag dependencies and refresh module checksums.

## v0.6.0 (2026-11-05)

- Add `WorkerRendererFactory`, `WorkerConfig`, and worker serving APIs for OS-confined PDF preflight, text extraction, page metadata, and rasterization through ntmediabox. Confinement is opt-in; the default renderer continues to run in the host process.
- **Worker compatibility:** Deploy host and worker binaries together. Confined loads require the versioned metadata handshake and fail on worker startup, parsing, protocol, or metadata errors without falling back to host PDF parsing.
- Add bounded worker RPC deadlines (both host-side and worker-side), single-pass worker preflight without duplicate page retention, interruptible disposal of in-flight worker loads, validated metadata budgets, and session image/DPI checks before RGBA conversion.
- Harden `pdfdoc` preflight to require `%PDF-` at byte 0, verify indirect stream/predictor integers against active `xref` entries, and bound Form XObject DAG traversal in `PageImages`.
- Bound host file reads even when files grow after stat, reject oversized `InitialData`/`SetPDFData` buffers before copying, and sanitize terminal filenames in examples.
- Reject reversed worker image bounds before coordinate subtraction can overflow.
- Add security fuzz targets for terminal text, layout geometry, image budgets, and structured PDF/xref mutations; strengthen worker metadata assertions and expose raw preflight panics to fuzzing. Run all seven targets with `task fuzz`.
- Add `SECURITY.md` describing loading paths, worker setup, confinement boundaries, resource limits, fuzzing, and vulnerability reporting.
- Migrate Booba imports and the asset tool to `nimbleterminal.dev/booba` v0.12.1 and update browser runtime assets to ntwebterm.
- Update ntpicture to v0.1.5 and terminfo to v1.3.1, use published ntmediabox v0.1.0 and ntconfine v0.1.1 modules, and refresh the browser Bubble Tea fork.

## v0.5.3 (2026-10-30)

- Update ntpicture to v0.1.4 and terminfo to v1.3.0 across the library and examples.
- Remove unused indirect dependencies and tidy module checksums.

## v0.5.2 (2026-10-28)

- Update PDFium to v1.21.4, ntpicture to v0.1.3, ntshim to v0.6.1, Bubble Tea to v2.1.1, and go-booba to v0.10.7.
- Refresh the PDF parser and indirect dependencies across the library and examples.

## v0.5.1 (2026-10-20)

- Treat uncompressed in-use cross-reference entries at offset `0` (`0000000000 00000 n`, emitted by Quartz PDFContext and other writers for missing objects) as free in `pdfdoc` preflight unless referenced as an indirect integer by stream/predictor preflight, while continuing to reject any non-zero offset that does not land on a validated `N G obj` boundary.
- Check only the final `startxref` before the last `%%EOF` in `pdfdoc` cross-reference preflight so linearized PDFs whose first-page trailer carries a placeholder `startxref 0` open cleanly while `/Prev` and `/XRefStm` chains remain validated.
- Include exact object numbers and byte offsets in `pdfdoc` cross-reference boundary errors (e.g. `object 183 at offset 0`, `startxref 0 at byte 116`, `/Prev 42`).
- Add `ContextRenderer`, `RenderPageContext`, and `ErrRendererStopped` to support context-cancellable page rasterization, configuring wazero with `WithCloseOnContextDone(true)` and killing/invalidating the worker instance on in-flight native cancellation so the pool slot is released immediately.

## v0.5.0 (2026-10-19)

- Add `nimbleterminal.dev/ntpdf/pdfdoc`, a headless, resource-budgeted PDF reader with fail-closed stream, filter, predictor, object-stream, and cross-reference preflight checks, plus panic-guarded document metadata (`Version`, `Info`, `FormatDate`) and page queries (`MediaBox`, `PageSize`, `PageText`, `PageTextRuns`, `PageImages`).
- Route `ntpdf` text-mode loading (`SetPDF`, `SetPDFData`, `InitialPath`, `InitialData`) through `ntpdf/pdfdoc` and add `MaxStreamBytes` and `MaxInflatedBytes` caps to `ntpdf.Limits`.
- Surface `pdfdoc` metadata (`Version`, `Info`, per-page character count) in the `inspector` demo and emit trailer `/Info` metadata in the example PDF builder.
- Migrate browser-WASM PDFium shim from `github.com/NimbleMarkets/booba-shim` to `nimbleterminal.dev/ntshim` v0.6.0.
- Upgrade `nimbleterminal.dev/ntpicture` to v0.1.1 and `github.com/NimbleMarkets/go-booba` to v0.10.3.

## v0.4.0 (2026-10-17)

- **Breaking:** Rename module from `github.com/NimbleMarkets/ntcharts-pdf` to `nimbleterminal.dev/ntpdf` (`package ntpdf` at the module root).
- Migrate terminal image rendering from `github.com/NimbleMarkets/ntcharts/v2/picture` to `nimbleterminal.dev/ntpicture` v0.1.0.
- Expose `ntpicture.Picture` configuration and lifecycle controls on `Config` and `Model` (`Fit`, `Anchor`, `RenderAuto`, `AutoRenderMode`, `Crop`, `Viewport`, `Stop`, `Keep`, `KeepOnMainScreen`, `Dispose`, `Session`, `TerminalState`, `RasterGeometry`, and `PictureStatus`).
- Add `TextView`, `PagePointSize`, and `PageImageCount` helpers on `Model`.
- Add `gallery`, `report`, and `inspector` demos alongside `pdfview` and `pagedims`, with a multi-demo browser site powered by `go-booba` v0.9.2 and `booba-shim` v0.5.0.
- Move the browser Bubble Tea `replace` directive into `wasm.work` and isolate demo dependencies in `examples/go.mod`.
- Upgrade `go-pdfium` to v1.21.3 and `charm.land/bubbletea/v2` to v2.1.0.

## v0.3.1 (2026-09-29)

 - Update Go dependencies, including NTCharts performance improvements.

## v0.3.0 (2026-06-13)

- **Browser renderer via booba-shim**: The browser-WASM backend now uses
  [`booba-shim/pdfium`](https://github.com/NimbleMarkets/booba-shim)
  instead of a private JS bridge. 

## v0.2.0 (2026-05-22)

### Added
- **Page-Image Cache**: Added a configurable LRU page-image cache for `ImageMode` to optimize page navigation transitions (`PageCacheSize` config option).
- **Dynamic DPI Auto-Scaling**: Added dynamic DPI calculations based on terminal window cell dimensions to improve rendering clarity (`DynamicDPI` config option).

### Changed
- **Resource Finalization**: Upgraded legacy finalization to use Go 1.24's robust `runtime.AddCleanup` for safer background cleanup of JS, native, and WASM Pdfium documents.
- **Test Suite Isolation**: Separated slow WASM integration tests into an isolated test suite (`-tags=integration`) and added a fast local unit test suite (runs in ~0.3s).

### Fixed
- **Terminal Redraws**: Enabled `AltScreen` in full-screen interactive example programs to fix VS Code terminal redraw and scrollback overlap issues.

## v0.1.0 (2026-05-12)

  * Initial release
