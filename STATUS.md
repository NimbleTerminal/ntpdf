# `ntpdf` Native Renderer Status (`STATUS.md`)

Snapshot after **Stages 1–7 + Security Perimeter Hardening + Public-Corpus Shakeout** (`cos` syntax & `GateRepair` recovery, lossless/fax/`JBIG2`/`JPX` filters, Standard Security Handler R2–R6, document structure, vector graphics, fonts/text/`ToUnicode`, sampled/DCT/CCITT/JBIG2/JPX/inline images & masks, PDF Functions 0/2/3/4, CIE/ICC/Indexed/Separation/DeviceN colour spaces, tiling patterns, Shadings 1–7, 16-mode transparency/groups/soft masks, annotation/AcroForm appearances, and confined `ntmediabox`/`ntconfine` worker execution).

---

## 1. Scoreboard by Corpus Tier (`strict` Profile vs `pdfium-8111-v4`)

| Tier | Files | Pages | `PASS` | `DECLINED` | `DIFF` | `ERROR` | `PANIC` | `TIMEOUT` |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| `micro` (committed + `Example.pdf`) | 35 | 41 | **38 (92.7%)** | **3 (7.3%)** | **0** | **0** | **0** | **0** |
| `regress` (minimized reproducers) | 3 | 6 | **6 (100.0%)** | **0 (0.0%)** | **0** | **0** | **0** | **0** |
| `public` (`veraPDF`, `pdf.js`, `Isartor`, `GovDocs1`) | 36 | 69 | **60 (87.0%)** | **9 (13.0%)** | **0** | **0** | **0** | **0** |
| **Total** | **74** | **116** | **104 (89.7%)** | **12 (10.3%)** | **0** | **0** | **0** | **0** |

> - **Suite breakdown in `public` (`36` files, `69` pages):**
>   - `veraPDF` (`12` PDF/A-1b & PDF/A-2b files): **`12 / 12` (`100%`) `PASS`**
>   - `GovDocs1` (`6` real-world US Gov multi-page PDFs, `18` pages): **`18 / 18` (`100%`) `PASS`**
>   - `Isartor` (`6` negative PDF/A-1b torture tests): **`2` `PASS`, `4` cleanly `DECLINED` (`0` `DIFF` / `0` `ERROR`)**
>   - `mozilla/pdf.js` (`12` files, `33` pages): **`28` `PASS` (including `17 / 17` `calrgb.pdf`), `5` cleanly `DECLINED` (`0` `DIFF` / `0` `ERROR`)**
> - Under `default` profile (`GateRepair` open), `micro/23-broken-xref` also repairs and renders natively.

### Structural, Inventory & Text Agreement
- **Structure (`CompareStructure`):** `72 / 72` strict-openable documents match PDFium on page count, `MediaBox`, `CropBox`, `/Rotate`, `/Outlines`, and `/Link` rects/destinations; `2 / 74` expected document-level declines under `strict` (`micro/10-crypt-user-password` → `DECLINED(encrypted-password)`, `micro/23-broken-xref` → `DECLINED(broken-xref)`). `0` mismatches.
- **Inventory (`CompareInventory`):** `74 / 74` (`100%`) corpus feature tags detected upfront by `native/inventory` (including compressed `/ObjStm`, Form XObject, and annotation `/AP` scanning).
- **Text (`CompareText`):** `100%` normalized Unicode text and union bounding-box match across all `104` passing pages (`0` text diffs, including Arabic presentation-form decomposition and multi-column reading order).

---

## 2. Remaining Declined Features in `strict` Mode (`12` Pages)

| Rank | Feature | Stage | ISO 32000-2 Clause | Pages Blocked | Sole Blocker | Disposition |
| ---: | --- | ---: | --- | ---: | ---: | --- |
| 1 | `broken-xref` | 7 | §7.5.4 | 2 | 2 | `micro/23-broken-xref` (repaired in `default` profile) + `isartor-6-3-2-t01-fail-a` (`[0 0 0 0]` corrupt `/FontFile2` torture test) |
| 2 | `javascript` | out-of-scope | §12.6.4.17 | 2 | 2 | Permanently declined active content (`pdfjs-evaljs` p1–p2) |
| 3 | `optional-content` | out-of-scope | §8.11 | 2 | 2 | Optional content groups (`/OCProperties` in `pdfjs-cid-cff`, `pdfjs-cmykjpeg`) |
| 4 | `annot-3d` | out-of-scope | §13.6 | 1 | 1 | Permanently declined rich/3D media (`isartor-6-5-2-t01-fail-a`) |
| 5 | `cmap` | 3 | §9.7.5 | 1 | 1 | External Adobe CJK `90ms-RKSJ-H` Shift-JIS CMap table (`pdfjs-90ms-rksj-h-sample`) |
| 6 | `encrypted-password` | 1 | §7.6.4 | 1 | 1 | Non-empty user password required (`micro/10-crypt-user-password`) |
| 7 | `launch-action` | out-of-scope | §12.6.4.5 | 1 | 1 | Permanently declined `/Launch` action (`isartor-6-6-1-t01-fail-a`) |
| 8 | `unknown-operator` | out-of-scope | §8.2 | 1 | 1 | Deliberate invalid content operator in `isartor-6-2-10-t01-fail-a` |
| 9 | `xfa` | out-of-scope | Annex K | 1 | 1 | Permanently declined XFA forms (`micro/24-declined-js-xfa`) |

---

## 3. Recommendation: Is `render.EngineAuto` Ready as Default?

| Profile | Ready for `EngineAuto` Default? | Rationale |
| --- | --- | --- |
| **`locked`** | **Yes (ready)** | `locked` (`AllowPDFiumFallback: false`, `RefuseActiveContent: true`) restricts rendering to pure-Go `GateCore`, `GateNavigation`, `GateVector`, `GateText`, `GateImages`, and `GateColor` with `DIFF == 0` and zero WASM/C++ attack surface (`ntmediabox`, `ntconfine`, `GOOS=wasip1`). |
| **`safe`** | **Yes (ready)** | `safe` (`AllowPDFiumFallback: true`, `RefuseActiveContent: true`) blocks active content (`javascript`, `xfa`, `launch-action`, `multimedia`, `annot-3d`) before PDFium sees the bytes, renders `~90%` of real-world pages natively in pure Go, and falls back cleanly with `Result.Declined` provenance on optional-content or CJK predefined-CMap extensions (`DIFF == 0`). |
| **`default`** | **Yes (ready)** | `default` (`AllowPDFiumFallback: true`, `RefuseActiveContent: false`, all visual gates + `GateRepair` open) repairs damaged xrefs/streams natively (`Repairs` audit log on `render.Result`) and renders Stages 1–7 natively with `DIFF == 0`. |
| **`strict`** | **Yes (ready)** | `strict` (`AllowPDFiumFallback: false`, all visual gates open except `GateRepair`) renders `104 / 116` corpus pages (`100%` of supported well-formed pages across `micro`, `regress`, and `public`) purely in Go with `DIFF == 0`, `ERROR == 0`, `PANIC == 0`, `TIMEOUT == 0`. |
