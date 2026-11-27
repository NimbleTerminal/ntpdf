# `ntpdf` Native Renderer Status (`STATUS.md`)

Snapshot after **Stages 1–7** (`cos` syntax & `GateRepair` recovery, lossless/fax/`JBIG2`/`JPX` filters, Standard Security Handler R2–R6, document structure, vector graphics, fonts/text/`ToUnicode`, sampled/DCT/CCITT/JBIG2/JPX/inline images & masks, PDF Functions 0/2/3/4, CIE/ICC/Indexed/Separation/DeviceN colour spaces, tiling patterns, Shadings 1–7, 16-mode transparency/groups/soft masks, and annotation/AcroForm appearances).

---

## 1. Scoreboard by Corpus Tier (`strict` Profile vs `pdfium-8111-v3`)

| Tier | Files | Pages | `PASS` | `DECLINED` | `DIFF` | `ERROR` | `PANIC` | `TIMEOUT` |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| `micro` (committed + `Example.pdf`) | 35 | 41 | **38 (92.7%)** | **3 (7.3%)** | **0** | **0** | **0** | **0** |
| `public` (`conformance/.corpora/`) | 0 fetched | 0 | — | — | 0 | 0 | 0 | 0 |

> Under `default` profile (`GateRepair` open, `AllowPDFiumFallback: false`), `micro/23-broken-xref.pdf` also repairs and renders natively (`39 / 41` pages, `95.1%`), leaving only password-locked `10-crypt-user-password.pdf` (when opened with empty password) and permanently out-of-scope `24-declined-js-xfa.pdf` declined.

### Structural & Preflight Agreement
- **Structure (`CompareStructure`):** `33 / 33` valid documents match on page count, `MediaBox`, `CropBox`, `/Rotate`, `/Outlines`, and `/Link` rects/destinations; `2 / 35` expected declines under `strict` (`micro/10-crypt-user-password` → `DECLINED(encrypted-password)`, `micro/23-broken-xref` → `DECLINED(broken-xref)`). `0` mismatches.
- **Inventory (`CompareInventory`):** `35 / 35` (`100%`) corpus feature tags detected upfront by `native/inventory` (including recursive Form XObject and annotation `/AP` scanning).
- **Text (`CompareText`):** `100%` exact normalized Unicode text and union bounding-box match across every passing page containing text.

---

## 2. Remaining Declined Features in `strict` Mode

| Rank | Feature | Stage | ISO 32000-2 Clause | Pages Blocked | Sole Blocker | Disposition |
| ---: | --- | ---: | --- | ---: | ---: | --- |
| 1 | `broken-xref` | 7 | §7.5.4 | 1 | 1 | Implemented behind `GateRepair` (`default` profile repairs & renders natively; `strict` declines intentionally) |
| 2 | `encrypted-password` | 1 | §7.6.4 | 1 | 1 | Clean decline when document requires a non-empty user password not supplied by caller |
| 3 | `xfa` / `javascript` | 0 | Annex K / §12.6.4.17 | 1 | 1 | Permanently declined by design (active content) |

---

## 3. Recommendation: Is `render.EngineAuto` Ready as Default?

| Profile | Ready for `EngineAuto` Default? | Rationale |
| --- | --- | --- |
| **`locked`** | **Yes (ready)** | `locked` (`AllowPDFiumFallback: false`, `RefuseActiveContent: true`) restricts rendering to pure-Go `GateCore`, `GateNavigation`, `GateVector`, `GateText`, `GateImages`, and `GateColor` with `DIFF == 0` and zero WASM/C++ attack surface (`ntmediabox`, `GOOS=wasip1`). |
| **`safe`** | **Yes (ready)** | `safe` (`AllowPDFiumFallback: true`, `RefuseActiveContent: true`) blocks active content (`javascript`, `xfa`, `launch-action`, `multimedia`, `annot-3d`) before PDFium sees the bytes, renders standard PDFs natively in pure Go (`92.7%` of corpus), and falls back cleanly with `Result.Declined` provenance on any unsupported extension (`DIFF == 0`). |
| **`default`** | **Yes (ready)** | `default` (`AllowPDFiumFallback: true`, `RefuseActiveContent: false`, all visual gates + `GateRepair` open) repairs damaged xrefs/streams natively (`Repairs` audit log on `render.Result`) and renders Stages 1–7 natively with `DIFF == 0`. |
| **`strict`** | **Yes (ready)** | `strict` (`AllowPDFiumFallback: false`, all visual gates open except `GateRepair`) renders `38 / 41` corpus pages (`100%` of well-formed, unencrypted/empty-password, non-XFA pages) purely in Go with `DIFF == 0`. |
