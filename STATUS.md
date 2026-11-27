# `ntpdf` Native Renderer Status (`STATUS.md`)

Snapshot after **Stage 4** (COS syntax, lossless & fax filters, Standard Security Handler R2–R6, document structure, vector graphics, fonts/text/ToUnicode, sampled/DCT/CCITT/inline images, masks, PDF Functions 0/2/3/4, and CIE/ICC/Indexed/Separation/DeviceN colour spaces).

---

## 1. Scoreboard by Corpus Tier (`strict` Profile vs `pdfium-8111-v2`)

| Tier | Files | Pages | `PASS` | `DECLINED` | `DIFF` | `ERROR` | `PANIC` | `TIMEOUT` |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| `micro` (committed + `Example.pdf`) | 29 | 35 | **29 (82.9%)** | **6 (17.1%)** | **0** | **0** | **0** | **0** |
| `public` (`conformance/.corpora/`) | 0 fetched | 0 | — | — | 0 | 0 | 0 | 0 |

### Structural & Preflight Agreement
- **Structure (`CompareStructure`):** `27 / 29` exact match on page count, `MediaBox`, `CropBox`, `/Rotate`, `/Outlines`, and `/Link` rects/destinations; `2 / 29` expected declines (`micro/10-crypt-user-password` → `DECLINED(encrypted-password)`, `micro/23-broken-xref` → `DECLINED(broken-xref)`). `0` mismatches.
- **Inventory (`CompareInventory`):** `29 / 29` (`100%`) corpus feature tags detected upfront by `native/inventory`.
- **Text (`CompareText`):** `100%` exact normalized Unicode text and union bounding-box match across every passing page containing text.

---

## 2. Top Declined Features (Ranked by Pages Blocked)

| Rank | Feature | Stage | ISO 32000-2 Clause | Pages Blocked | Sole Blocker | Disposition |
| ---: | --- | ---: | --- | ---: | ---: | --- |
| 1 | `shading-2` | 5 | §8.7.4.5.3 | 1 | 1 | Stage 5 (Axial & Radial gradients) |
| 2 | `shading-7` | 5 | §8.7.4.5.8 | 1 | 1 | Stage 5 (Coons & Tensor-product meshes) |
| 3 | `blend-mode` | 6 | §11.3.5 | 1 | 0 | Stage 6 (16 blend modes) |
| 4 | `soft-mask` | 6 | §11.6.5 | 1 | 0 | Stage 6 (`/SMask` `/Alpha` & `/Luminosity`) |
| 5 | `transparency` | 6 | §11.6.4 | 1 | 0 | Stage 6 (`/CA`, `/ca`, `/AIS`) |
| 6 | `transparency-group` | 6 | §11.4 | 1 | 0 | Stage 6 (Isolated & knockout groups) |
| 7 | `broken-xref` | 7 | §7.5.4 | 1 | 1 | Stage 7 (`GateRepair`, `default` profile only) |
| 8 | `encrypted-password` | 1 | §7.6.4 | 1 | 1 | Clean decline until caller supplies password |
| 9 | `xfa` | 0 | Annex K | 1 | 1 | Permanently declined by design |

---

## 3. Recommendation: Is `render.EngineAuto` Ready as Default?

| Profile | Ready for `EngineAuto` Default? | Rationale |
| --- | --- | --- |
| **`locked`** | **Yes (ready now)** | `locked` (`AllowPDFiumFallback: false`, `RefuseActiveContent: true`) permits only `GateCore`, `GateNavigation`, `GateVector`, `GateText`, `GateImages`, and `GateColor`. Every feature in those gates is implemented through Stage 4 with `DIFF == 0`, giving confined previewers (`ntmediabox`, `GOOS=wasip1`) pure-Go memory-safe rendering with zero WASM/C++ attack surface. |
| **`safe`** | **Yes (ready now)** | `safe` (`AllowPDFiumFallback: true`, `RefuseActiveContent: true`) blocks active content (`javascript`, `xfa`, `launch-action`, `multimedia`, `annot-3d`) before touching PDFium, renders Stage 1–4 pages natively in pure Go (`82.9%` of micro-corpus including all 3 pages of `Example.pdf`), and falls back cleanly to confined PDFium on Stage 5–7 declines without misrendering (`DIFF == 0`). |
| **`default`** | **Yes (with Stages 5–7 reducing fallback rate)** | Safe to enable `EngineAuto` today because unsupported Stage 5–7 pages decline deterministically to PDFium; completing Stages 5–7 next will eliminate PDFium fallback on gradients, transparency groups, damaged xrefs, widget appearances, JBIG2, and JPX. |
| **`strict`** | **After Stage 6** | `strict` disables PDFium fallback (`AllowPDFiumFallback: false`) while opening `GateShading` and `GateTransparency`; completing Stages 5 and 6 brings native coverage across standard PDF 1.4–2.0 visual features before making native-only `strict` the default for general documents. |
