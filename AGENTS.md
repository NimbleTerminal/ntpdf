# AGENTS.md — Repository Guide for Coding Agents & Contributors

`ntpdf` (`nimbleterminal.dev/ntpdf`) is a **100% pure-Go** (`CGO_ENABLED=0`) Bubble Tea v2 PDF viewer widget and headless PDF parsing/rasterization engine.

## Core Design & Non-Negotiable Invariants

1. **Pure Go everywhere (`CGO_ENABLED=0`):** Never introduce CGO, C/C++ bindings, embedded WASM sub-runtimes (`wazero`/`go-pdfium`), or external JS/CDN PDF shims. Rendering and text extraction must work across native OS builds, `GOOS=js GOARCH=wasm`, and `GOOS=wasip1 GOARCH=wasm`.
2. **Decline, never misrender:** Unsupported, corrupt (when repair is closed), or active PDF features (`JavaScript`, `XFA`, `/Launch`, `3D`, non-empty user passwords, public-key encryption) must return a structured `*native.DeclinedError` rather than guessing or silently altering pixels.
3. **Fail-closed security & budgets:**
   - `native.Profile` zero value is closed-by-default; `IntersectProfiles` is strictly monotonic (worker RPCs can tighten limits/gates, never widen them).
   - Confined loads via `WorkerRendererFactory` (`ntmediabox` + `ntconfine`) must **never** reparse PDF bytes in the host process or fall back to local `TextMode` on worker startup, timeout, protocol, or metadata failure.
   - Enforce `Limits` / `Budget` caps (`MaxFileBytes`, `MaxObjects`, `MaxPages`, `MaxStreamBytes`, `MaxInflatedBytes`, `MaxDepth`, `MaxImagePixels`, `MaxOperators`, `Timeout`) *before* allocating buffers, decoded streams, or RGBA/mask surfaces.
   - Sanitize PDF-derived strings, metadata, error messages, and filenames before terminal display via `ntpdf.SanitizeForTerminal` or `Structure.Sanitized()`. See [`SECURITY.md`](./SECURITY.md).
4. **License & provenance discipline:** All first-party code and committed test fixtures in this repository ship under MIT, and module dependencies must remain compatible as recorded in [`THIRD_PARTY_NOTICES.md`](./THIRD_PARTY_NOTICES.md): permissive MIT/BSD/Apache-2.0/OFL/Unlicense packages plus `nimbleterminal.dev/ntmediabox` and `nimbleterminal.dev/ntconfine` (`AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial`; their `pkg/mediabox` and `pkg/confine` subpackages are MIT). Never read or copy code, tables, CMap resources, or test fixtures from incompatible GPL/AGPL sources (such as MuPDF, Ghostscript, Poppler, or AGPL PDF corpora).

## Package Map

| Path | Responsibility |
| --- | --- |
| `.` (`package ntpdf`) | Bubble Tea v2 widget (`Model`, `Config`, `Limits`), lazy `TextMode` + `ImageMode`, viewport zoom/pan, LRU page-image cache, `SanitizeForTerminal`, and confined worker entrypoints (`WorkerRendererFactory`, `ServeWorker`). |
| `./render` | Headless pure-Go `Document`, `Factory(profile)`, and `WorkerRendererFactory` / `ServeWorker` wrapping `ntpdf/native` with capability profiles (`native.BuiltinProfile` presets `"locked"`, `"safe"`, `"strict"`, `"default"`, plus `StrictProfile` and `DefaultProfile`). |
| `./pdfdoc` | Standalone headless PDF reader (`Version`, `Info`, `MediaBox`, `PageSize`, `PageText`, `PageTextRuns`, `PageImages`) with fail-closed lexical, `xref`, `/ObjStm`, and stream/filter preflight, extracting text via `ntpdf/native` first with legacy `ledongthuc/pdf` fallback. |
| `./native` | Capability-gated PDF 1.7 / ISO 32000-2 engine: `cos` (lexer/xref/ObjStm/repair), `filter` (Flate, LZW, ASCIIHex/85, RunLength, CCITT Group 3/4, DCT, JBIG2, JPX, predictors), `crypt` (RC4, AES-128/256), `doc`, `inventory`, `color` (Device, CIE, ICC, CMYK, Separation, DeviceN, Type 0/2/3/4 functions), `font` (TrueType/OTF, Type 1, CFF, CID, Type 3, Standard 14), `text` (ToUnicode & embedded BSD-3 Adobe CJK CMaps), `content` (interpreter, Form XObjects, patterns, Shadings 1–7, OCGs, `/AP` annotations), and `raster` (`rasterx` + 16-mode PDF transparency/soft-mask/knockout compositor). |
| `./internal/workerwire` | Versioned, bounded incremental streaming metadata encoder/decoder shared between `ntpdf` and `ntpdf/render` workers. |
| `./conformance` | Differential conformance harness and CLI (`./conformance/cmd/ntpdf-conform`) validating structure, feature inventory, Unicode text, and perceptual Oklab pixel parity against committed `conformance/expected/` oracles (`40` `micro` + `regress` files / `49` pages) plus optional out-of-tree `public` corpora in gitignored `conformance/.corpora/` + `conformance/.cache/` (`76` files / `118` pages total). |
| `./examples` | Separate Go module (`examples/go.mod`, wired via `replace nimbleterminal.dev/ntpdf => ..`) housing `gallery`, `report`, `inspector`, `pagedims`, and `pdfview`, plus the `booba` browser WASM site under `./web`. |

## Build, Test & Verification Commands

Run native commands with `GOWORK=off` so `wasm.work` (which swaps Bubble Tea for the browser WASM fork) stays isolated to `GOOS=js GOARCH=wasm` builds. `task ci` runs the full suite end to end (with `FUZZTIME=5s` per target by default).

```sh
# Full CI check (vet, tests, integration, conformance, cross-target, WASM site, and fuzz smoke)
task ci

# Vet both modules
GOWORK=off go vet ./...
GOWORK=off go -C examples vet ./...

# Fast unit tests with race detector + integration & example suites
GOWORK=off go test -race -count=1 . ./internal/... ./render/... ./pdfdoc/... ./native/... ./conformance/cmd/...
GOWORK=off CGO_ENABLED=0 go test -count=1 -tags=integration ./...
GOWORK=off CGO_ENABLED=0 go -C examples test -count=1 ./...

# 32-bit overflow/bounds check (root & ./render import 64-bit ntconfine syscalls)
GOWORK=off GOOS=linux GOARCH=386 go test -exec=true ./pdfdoc/... ./native/...

# WASI pure-Go build check
GOWORK=off GOOS=wasip1 GOARCH=wasm go build ./native/... ./pdfdoc/...

# Browser WASM site build + smoke tests (requires wasm.work)
task build-wasm-site
GOWORK="$PWD/wasm.work" GOOS=js GOARCH=wasm go test -exec="$(go env GOROOT)/lib/wasm/go_js_wasm_exec" . -run TestBrowserSharedMemoryLifecycle

# Differential conformance check without rewriting tracked conformance/REPORT.md:
# evaluates committed micro+regress (40 files / 49 pages) offline, plus public (36 files / 69 pages; 76 files / 118 pages total) when cached;
# add --require-public to fail closed if out-of-tree public corpora or oracle caches are missing.
GOWORK=off CGO_ENABLED=0 go run ./conformance/cmd/ntpdf-conform --cache-only --no-write

# Fuzz all 23 targets (see scripts/fuzz.sh and SECURITY.md)
FUZZTIME=5s FUZZPARALLEL=2 bash scripts/fuzz.sh
```

Before committing, remove generated build artifacts in `bin/` and `web/` with `task clean`.

## Reference Docs

- [`STATUS.md`](./STATUS.md) — conformance scoreboard (`40` committed `micro` + `regress` files / `49` pages offline; `76` files / `118` pages with out-of-tree `public` corpora) and remaining deliberate `strict`-mode declines.
- [`DECISIONS.md`](./DECISIONS.md) — rendering parity notes and perceptual comparison tolerances.
- [`SECURITY.md`](./SECURITY.md) — confinement boundaries, wire caps, and the 23-target fuzz table.
- [`examples/README.md`](./examples/README.md) — interactive TUI and browser WASM demo controls (`examples/pdfview/demo.tape` records `examples/pdfview/demo.gif` via `task record` / `ntrecord`).
