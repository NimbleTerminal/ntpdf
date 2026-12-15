# `ntpdf` Native Renderer Status (`STATUS.md`)

Snapshot for **`v0.8.0`** (**Stages 1–7 + Optional Content (`/OCProperties`) + Predefined Adobe CJK CMaps + Group 3/4 CCITT Fax (`K < 0`, `K = 0`, `K > 0`) + Lazy Loading + Confined Streaming Worker + 23 Fuzz Targets + TinyGo 0.45.0+ Support + Complete PDFium Removal**):
`ntpdf` is **100% pure Go** (`CGO_ENABLED=0`) across native OS targets, `GOOS=js GOARCH=wasm`, `GOOS=wasip1 GOARCH=wasm`, and TinyGo 0.45.0+ (`-gc=boehm`) with zero `go-pdfium`, `wazero`, or `ntshim/pdfium` dependencies and zero AGPL test assets.

---

## 1. Scoreboard by Corpus Tier (`strict` Profile vs Golden `pdfium-8111-v4` Expectations)

| Tier | Files | Pages | `PASS` | `DECLINED` | `DIFF` | `ERROR` | `PANIC` | `TIMEOUT` |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| `micro` (committed + MIT `Example.pdf`) | 37 | 43 | **40 (93.0%)** | **3 (7.0%)** | **0** | **0** | **0** | **0** |
| `regress` (minimized reproducers) | 3 | 6 | **6 (100.0%)** | **0 (0.0%)** | **0** | **0** | **0** | **0** |
| `public` (`veraPDF`, `pdf.js`, `Isartor`, `GovDocs1`) | 36 | 69 | **62 (89.9%)** | **7 (10.1%)** | **0** | **0** | **0** | **0** |
| **Total** | **76** | **118** | **108 (91.5%)** | **10 (8.5%)** | **0** | **0** | **0** | **0** |

> - **Committed vs. out-of-tree tiers:** `micro` and `regress` (`40` files, `49` pages: **`46` `PASS`, `3` `DECLINED`, `0` `DIFF`**) and their golden expectations (`conformance/expected/`) are committed in git and verified offline by `go test ./conformance` and `task conform` (`ntpdf-conform --cache-only --no-write`). The `public` tier (`36` files, `69` pages) uses gitignored `conformance/.corpora/` (`ntpdf-conform fetch`) and `conformance/.cache/`; pass `--require-public` to fail closed if `public` files or caches are absent.
> - **Suite breakdown in `public` (`36` files, `69` pages):**
>   - `veraPDF` (`12` PDF/A-1b & PDF/A-2b files): **`12 / 12` (`100%`) `PASS`**
>   - `GovDocs1` (`6` real-world US Gov multi-page PDFs, `18` pages): **`18 / 18` (`100%`) `PASS`**
>   - `Isartor` (`6` negative PDF/A-1b torture tests): **`2` `PASS`, `4` cleanly `DECLINED` (`0` `DIFF` / `0` `ERROR`)**
>   - `mozilla/pdf.js` (`12` files, `33` pages): **`30` `PASS` (including `calrgb.pdf` `17/17`, `cid_cff.pdf`, and `cmykjpeg.pdf`), `3` cleanly `DECLINED` (`0` `DIFF` / `0` `ERROR`)**
> - Under `default` profile (`GateRepair` open), `micro/23-broken-xref` also repairs and renders natively with an explicit `Repairs` audit log.

### Structural, Inventory & Text Agreement
- **Structure (`CompareStructure`):** `74 / 74` strict-openable documents match golden expectations on page count, `MediaBox`, `CropBox`, `/Rotate`, `/Outlines`, and `/Link` rects/destinations; `2 / 76` expected document-level declines under `strict` (`micro/10-crypt-user-password` → `DECLINED(encrypted-password)`, `micro/23-broken-xref` → `DECLINED(broken-xref)`). `0` mismatches.
- **Inventory (`CompareInventory`):** `76 / 76` (`100%`) corpus feature tags detected upfront by `native/inventory`.
- **Text (`CompareText`):** `100%` normalized Unicode text and union bounding-box match across all `108` passing pages (`0` text diffs, including predefined CJK CMaps without `/ToUnicode`, Arabic presentation-form decomposition, and multi-column reading order).

---

## 2. Remaining Declined Features in `strict` Mode (`10` Pages — All Deliberate / Corrupt / Forbidden)

| Rank | Feature | Stage | ISO 32000-2 Clause | Pages Blocked | Sole Blocker | Disposition |
| ---: | --- | ---: | ---: | ---: | ---: | --- |
| 1 | `broken-xref` | 7 | §7.5.4 | 2 | 2 | `micro/23-broken-xref` (repaired in `default` profile) + `isartor-6-3-2-t01-fail-a` (`[0 0 0 0]` corrupt `/FontFile2` torture test) |
| 2 | `javascript` | out-of-scope | §12.6.4.17 | 2 | 2 | Permanently declined active content (`pdfjs-evaljs` p1–p2) |
| 3 | `annot-3d` | out-of-scope | §13.6 | 1 | 1 | Permanently declined rich/3D media (`isartor-6-5-2-t01-fail-a`) |
| 4 | `cid` | 3 | §9.7 | 1 | 1 | Unembedded Japanese CIDFont without `/FontFile*` (`pdfjs-90ms-rksj-h-sample`; CMap itself parses natively, font program omitted) |
| 5 | `encrypted-password` | 1 | §7.6.4 | 1 | 1 | Non-empty user password required (`micro/10-crypt-user-password`) |
| 6 | `launch-action` | out-of-scope | §12.6.4.5 | 1 | 1 | Permanently declined `/Launch` action (`isartor-6-6-1-t01-fail-a`) |
| 7 | `unknown-operator` | out-of-scope | §8.2 | 1 | 1 | Deliberate invalid content operator in `isartor-6-2-10-t01-fail-a` |
| 8 | `xfa` | out-of-scope | Annex K | 1 | 1 | Permanently declined XFA forms (`micro/24-declined-js-xfa`) |

---

## 3. Security Profiles & Platform Matrix

| Profile / Target | Status | Summary |
| --- | --- | --- |
| **`locked` / `safe` / `strict` / `default`** | **Active** | Pure-Go capability-gated profiles with closed-by-default zero value, monotonic `IntersectProfiles`, `RefuseActiveContent`, and bounded `Budget` enforcement (`DIFF == 0`). |
| **Native (`!wasm`) & Confined Worker (`ntmediabox` + `ntconfine`)** | **Active** | Default `ntpdf` renderer and OS-confined subprocess worker run 100% memory-safe Go with zero CGO or embedded C++ WASM blobs. |
| **Browser WASM (`GOOS=js GOARCH=wasm`) & WASI (`GOOS=wasip1 GOARCH=wasm`)** | **Active** | Full `ImageMode` and `TextMode` rendering work natively inside Go WASM with zero external JS shims or CDN fetches. |
