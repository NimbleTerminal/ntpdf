# ntpdf Native Renderer Conformance Report

- **Oracle:** `pdfium-8111-v4` (`72` and `150` DPI, `#FFFFFF` paper backdrop)
- **Profile:** `strict`
- **Perceptual thresholds:** Oklab ΔE ≤ `0.150`, bad-pixel fraction ≤ `0.500%`, max 8-connected diff cluster ≤ `64 px`

## Scoreboard Totals

| Metric | Count | Share |
| --- | ---: | ---: |
| **Total Pages Evaluated** | **118** | 100.0% |
| `PASS` | 108 | 91.5% |
| `DECLINED` | 10 | 8.5% |
| `DIFF` | 0 | 0.0% |
| `ERROR` | 0 | 0.0% |
| `PANIC` | 0 | 0.0% |
| `TIMEOUT` | 0 | 0.0% |

### Document Structure & Inventory Preflight

| Check | Files | Notes |
| --- | ---: | --- |
| Files evaluated | 76 | 0 unfetched public files skipped |
| Structure exact match | 74 | Page count, MediaBox, CropBox, rotation, outlines, links |
| Structure cleanly declined | 2 | e.g. `broken-xref` in strict mode or user-password required |
| Structure mismatch / error | 0 | Must be 0 for strict-valid files |
| Inventory tag coverage | 76 / 76 | Corpus feature tags reported by `native/inventory` |

## Breakdown by Corpus Tier

| Tier | Files | Pages | PASS | DECLINED | DIFF | ERROR | PANIC | TIMEOUT |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| `micro` | 37 | 43 | 40 (93.0%) | 3 | 0 | 0 | 0 | 0 |
| `public` | 36 | 69 | 62 (89.9%) | 7 | 0 | 0 | 0 | 0 |
| `regress` | 3 | 6 | 6 (100.0%) | 0 | 0 | 0 | 0 | 0 |

## Top Declined Features (Work Queue Ranked by Pages Blocked)

| Rank | Feature | Stage | Spec Clause | Pages Blocked | Sole Blocker |
| ---: | --- | ---: | --- | ---: | ---: |
| 1 | `broken-xref` | 7 | ISO 32000-2 §7.5.4 | 2 | 2 |
| 2 | `javascript` | out-of-scope | ISO 32000-2 §12.6.4.17 | 2 | 2 |
| 3 | `annot-3d` | out-of-scope | ISO 32000-2 §13.6 | 1 | 1 |
| 4 | `cid` | 3 | ISO 32000-2 §9.7 | 1 | 1 |
| 5 | `encrypted-password` | 1 | ISO 32000-2 §7.6.4 | 1 | 1 |
| 6 | `launch-action` | out-of-scope | ISO 32000-2 §12.6.4.5 | 1 | 1 |
| 7 | `unknown-operator` | out-of-scope | ISO 32000-2 §8.2 | 1 | 1 |
| 8 | `xfa` | out-of-scope | ISO 32000-2 Annex K | 1 | 1 |

## Breakdown by Feature Tag

| Feature Tag | Files | Pages | PASS | DECLINED | DIFF | ERROR |
| --- | ---: | ---: | ---: | ---: | ---: | ---: |
| `acroform` | 8 | 9 | 6 | 3 | 0 | 0 |
| `annot-3d` | 1 | 1 | 0 | 1 | 0 | 0 |
| `annot-appearance` | 7 | 8 | 5 | 3 | 0 | 0 |
| `ascii85` | 1 | 1 | 1 | 0 | 0 | 0 |
| `asciihex` | 1 | 1 | 1 | 0 | 0 | 0 |
| `blend-mode` | 2 | 2 | 2 | 0 | 0 | 0 |
| `broken-xref` | 1 | 1 | 0 | 1 | 0 | 0 |
| `calgray` | 1 | 1 | 1 | 0 | 0 | 0 |
| `calrgb` | 2 | 18 | 18 | 0 | 0 | 0 |
| `ccitt` | 1 | 1 | 1 | 0 | 0 | 0 |
| `cff` | 7 | 12 | 12 | 0 | 0 | 0 |
| `cid` | 8 | 10 | 9 | 1 | 0 | 0 |
| `clip` | 8 | 15 | 13 | 2 | 0 | 0 |
| `cmap` | 8 | 10 | 9 | 1 | 0 | 0 |
| `crypt-aes128` | 2 | 2 | 1 | 1 | 0 | 0 |
| `crypt-aes256` | 1 | 1 | 1 | 0 | 0 | 0 |
| `crypt-rc4` | 1 | 1 | 1 | 0 | 0 | 0 |
| `dash` | 1 | 1 | 1 | 0 | 0 | 0 |
| `dct` | 8 | 12 | 10 | 2 | 0 | 0 |
| `dct-cmyk` | 2 | 2 | 2 | 0 | 0 | 0 |
| `device-cmyk` | 3 | 3 | 3 | 0 | 0 | 0 |
| `device-gray` | 16 | 42 | 40 | 2 | 0 | 0 |
| `device-rgb` | 39 | 59 | 56 | 3 | 0 | 0 |
| `devicen` | 1 | 1 | 1 | 0 | 0 | 0 |
| `encrypted` | 4 | 4 | 3 | 1 | 0 | 0 |
| `encrypted-password` | 1 | 1 | 0 | 1 | 0 | 0 |
| `extgstate` | 19 | 36 | 35 | 1 | 0 | 0 |
| `flate` | 36 | 58 | 52 | 6 | 0 | 0 |
| `form-xobject` | 13 | 16 | 13 | 3 | 0 | 0 |
| `func-0` | 1 | 1 | 1 | 0 | 0 | 0 |
| `func-2` | 6 | 6 | 6 | 0 | 0 | 0 |
| `func-3` | 3 | 3 | 3 | 0 | 0 | 0 |
| `func-4` | 2 | 2 | 2 | 0 | 0 | 0 |
| `icc` | 12 | 26 | 26 | 0 | 0 | 0 |
| `image-mask` | 2 | 7 | 7 | 0 | 0 | 0 |
| `image-raw` | 7 | 9 | 6 | 3 | 0 | 0 |
| `image-smask` | 2 | 3 | 1 | 2 | 0 | 0 |
| `incremental-update` | 7 | 20 | 18 | 2 | 0 | 0 |
| `indexed` | 2 | 2 | 2 | 0 | 0 | 0 |
| `inline-image` | 1 | 1 | 1 | 0 | 0 | 0 |
| `javascript` | 2 | 3 | 0 | 3 | 0 | 0 |
| `jbig2` | 1 | 1 | 1 | 0 | 0 | 0 |
| `jpx` | 1 | 1 | 1 | 0 | 0 | 0 |
| `knockout-group` | 1 | 1 | 1 | 0 | 0 | 0 |
| `lab` | 3 | 3 | 1 | 2 | 0 | 0 |
| `launch-action` | 1 | 1 | 0 | 1 | 0 | 0 |
| `links` | 5 | 9 | 8 | 1 | 0 | 0 |
| `lzw` | 2 | 2 | 2 | 0 | 0 | 0 |
| `objstm` | 4 | 5 | 3 | 2 | 0 | 0 |
| `optional-content` | 3 | 3 | 3 | 0 | 0 | 0 |
| `outlines` | 23 | 30 | 24 | 6 | 0 | 0 |
| `path-evenodd` | 1 | 1 | 1 | 0 | 0 | 0 |
| `path-fill` | 30 | 61 | 59 | 2 | 0 | 0 |
| `path-stroke` | 19 | 36 | 34 | 2 | 0 | 0 |
| `predictor-png` | 6 | 8 | 6 | 2 | 0 | 0 |
| `predictor-tiff` | 2 | 2 | 2 | 0 | 0 | 0 |
| `runlength` | 1 | 1 | 1 | 0 | 0 | 0 |
| `separation` | 1 | 1 | 1 | 0 | 0 | 0 |
| `shading-1` | 1 | 1 | 1 | 0 | 0 | 0 |
| `shading-2` | 3 | 3 | 3 | 0 | 0 | 0 |
| `shading-3` | 1 | 1 | 1 | 0 | 0 | 0 |
| `shading-4` | 1 | 1 | 1 | 0 | 0 | 0 |
| `shading-5` | 1 | 1 | 1 | 0 | 0 | 0 |
| `shading-6` | 1 | 1 | 1 | 0 | 0 | 0 |
| `shading-7` | 1 | 1 | 1 | 0 | 0 | 0 |
| `soft-mask` | 3 | 3 | 3 | 0 | 0 | 0 |
| `standard14` | 15 | 48 | 45 | 3 | 0 | 0 |
| `text` | 31 | 69 | 65 | 4 | 0 | 0 |
| `text-clip` | 1 | 1 | 1 | 0 | 0 | 0 |
| `tiling-pattern` | 2 | 7 | 7 | 0 | 0 | 0 |
| `tounicode` | 9 | 15 | 15 | 0 | 0 | 0 |
| `transparency` | 5 | 5 | 5 | 0 | 0 | 0 |
| `transparency-group` | 11 | 13 | 13 | 0 | 0 | 0 |
| `truetype` | 15 | 29 | 28 | 1 | 0 | 0 |
| `type1` | 13 | 39 | 36 | 3 | 0 | 0 |
| `type3` | 1 | 1 | 1 | 0 | 0 | 0 |
| `unknown-operator` | 1 | 1 | 0 | 1 | 0 | 0 |
| `xfa` | 1 | 1 | 0 | 1 | 0 | 0 |
| `xref-stream` | 6 | 7 | 5 | 2 | 0 | 0 |
| `xref-table` | 69 | 110 | 103 | 7 | 0 | 0 |

## Per-File Outcomes

| File | Tier | Structure | Inventory | Page Outcomes |
| --- | --- | --- | --- | --- |
| `micro/01-blank` | `micro` | `PASS` | `PASS` | p1:PASS |
| `micro/02-boxes-rotation` | `micro` | `PASS` | `PASS` | p1:PASS, p2:PASS, p3:PASS |
| `micro/03-outlines-links` | `micro` | `PASS` | `PASS` | p1:PASS, p2:PASS |
| `micro/04-filters-lossless` | `micro` | `PASS` | `PASS` | p1:PASS |
| `micro/05-xref-objstm` | `micro` | `PASS` | `PASS` | p1:PASS |
| `micro/06-incremental-update` | `micro` | `PASS` | `PASS` | p1:PASS, p2:PASS |
| `micro/07-crypt-rc4-empty` | `micro` | `PASS` | `PASS` | p1:PASS |
| `micro/08-crypt-aes128-empty` | `micro` | `PASS` | `PASS` | p1:PASS |
| `micro/09-crypt-aes256-empty` | `micro` | `PASS` | `PASS` | p1:PASS |
| `micro/10-crypt-user-password` | `micro` | `DECLINED(encrypted-password)` | `PASS` | p1:DECLINED(encrypted-password) |
| `micro/11-vector-fills` | `micro` | `PASS` | `PASS` | p1:PASS |
| `micro/12-vector-strokes-dashes` | `micro` | `PASS` | `PASS` | p1:PASS |
| `micro/13-clip-form-xobject` | `micro` | `PASS` | `PASS` | p1:PASS |
| `micro/14-text-type1-std14` | `micro` | `PASS` | `PASS` | p1:PASS |
| `micro/15-text-cid-tounicode` | `micro` | `PASS` | `PASS` | p1:PASS |
| `micro/16-text-type3` | `micro` | `PASS` | `PASS` | p1:PASS |
| `micro/17-image-dct` | `micro` | `PASS` | `PASS` | p1:PASS |
| `micro/18-image-mask-inline` | `micro` | `PASS` | `PASS` | p1:PASS |
| `micro/19-color-indexed-lab` | `micro` | `PASS` | `PASS` | p1:PASS |
| `micro/20-shading-axial` | `micro` | `PASS` | `PASS` | p1:PASS |
| `micro/21-shading-tensor-7` | `micro` | `PASS` | `PASS` | p1:PASS |
| `micro/22-transparency-group-smask` | `micro` | `PASS` | `PASS` | p1:PASS |
| `micro/23-broken-xref` | `micro` | `DECLINED(broken-xref)` | `PASS` | p1:DECLINED(broken-xref) |
| `micro/24-declined-js-xfa` | `micro` | `PASS` | `PASS` | p1:DECLINED(xfa) |
| `micro/26-text-truetype-tr` | `micro` | `PASS` | `PASS` | p1:PASS |
| `micro/27-text-type1-cff` | `micro` | `PASS` | `PASS` | p1:PASS |
| `micro/28-image-ccitt-smask` | `micro` | `PASS` | `PASS` | p1:PASS |
| `micro/29-color-cie-spot-funcs` | `micro` | `PASS` | `PASS` | p1:PASS |
| `micro/30-patterns-shadings-1-3` | `micro` | `PASS` | `PASS` | p1:PASS |
| `micro/31-shadings-mesh-4-5-6` | `micro` | `PASS` | `PASS` | p1:PASS |
| `micro/32-transparency-blend-knockout` | `micro` | `PASS` | `PASS` | p1:PASS |
| `micro/33-annot-acroform` | `micro` | `PASS` | `PASS` | p1:PASS |
| `micro/34-image-jbig2` | `micro` | `PASS` | `PASS` | p1:PASS |
| `micro/35-image-jpx` | `micro` | `PASS` | `PASS` | p1:PASS |
| `micro/36-optional-content-ocg` | `micro` | `PASS` | `PASS` | p1:PASS |
| `micro/37-text-cjk-predefined-cmap` | `micro` | `PASS` | `PASS` | p1:PASS |
| `micro/25-example-report` | `micro` | `PASS` | `PASS` | p1:PASS, p2:PASS, p3:PASS |
| `regress/regress-000010-p2-42d6abcc063f` | `regress` | `PASS` | `PASS` | p1:PASS, p2:PASS, p3:PASS, p4:PASS |
| `regress/regress-alphatrans-p1-57ab63448296` | `regress` | `PASS` | `PASS` | p1:PASS |
| `regress/regress-annotation-tx-p1-72b67c83631e` | `regress` | `PASS` | `PASS` | p1:PASS |
| `public/verapdf-6-1-4-xref` | `public` | `PASS` | `PASS` | p1:PASS |
| `public/verapdf-6-1-7-stream` | `public` | `PASS` | `PASS` | p1:PASS |
| `public/verapdf-6-2-3-icc` | `public` | `PASS` | `PASS` | p1:PASS |
| `public/verapdf-6-2-4-images` | `public` | `PASS` | `PASS` | p1:PASS |
| `public/verapdf-6-3-fonts` | `public` | `PASS` | `PASS` | p1:PASS |
| `public/verapdf-6-4-transparency` | `public` | `PASS` | `PASS` | p1:PASS |
| `public/verapdf-6-5-annot` | `public` | `PASS` | `PASS` | p1:PASS |
| `public/verapdf-6-6-action` | `public` | `PASS` | `PASS` | p1:PASS |
| `public/verapdf-pdfa2-jpx` | `public` | `PASS` | `PASS` | p1:PASS |
| `public/verapdf-pdfa2-transparency` | `public` | `PASS` | `PASS` | p1:PASS |
| `public/verapdf-pdfa2-fonts` | `public` | `PASS` | `PASS` | p1:PASS |
| `public/verapdf-pdfa2-objstm` | `public` | `PASS` | `PASS` | p1:PASS |
| `public/pdfjs-basicapi` | `public` | `PASS` | `PASS` | p1:PASS, p2:PASS, p3:PASS |
| `public/pdfjs-canvas` | `public` | `PASS` | `PASS` | p1:PASS, p2:PASS |
| `public/pdfjs-alphatrans` | `public` | `PASS` | `PASS` | p1:PASS |
| `public/pdfjs-cid-cff` | `public` | `PASS` | `PASS` | p1:PASS |
| `public/pdfjs-evaljs` | `public` | `PASS` | `PASS` | p1:DECLINED(javascript), p2:DECLINED(javascript) |
| `public/pdfjs-annotation-tx` | `public` | `PASS` | `PASS` | p1:PASS |
| `public/pdfjs-annotation-stamp` | `public` | `PASS` | `PASS` | p1:PASS |
| `public/pdfjs-empty` | `public` | `PASS` | `PASS` | p1:PASS |
| `public/pdfjs-calrgb` | `public` | `PASS` | `PASS` | p1:PASS, p2:PASS, p3:PASS, p4:PASS, p5:PASS, p6:PASS, p7:PASS, p8:PASS, p9:PASS, p10:PASS, p11:PASS, p12:PASS, p13:PASS, p14:PASS, p15:PASS, p16:PASS, p17:PASS |
| `public/pdfjs-cmykjpeg` | `public` | `PASS` | `PASS` | p1:PASS |
| `public/pdfjs-90ms-rksj-h-sample` | `public` | `PASS` | `PASS` | p1:DECLINED(cid) |
| `public/pdfjs-arabiccidtruetype` | `public` | `PASS` | `PASS` | p1:PASS |
| `public/isartor-6-1-10-t01-fail-a` | `public` | `PASS` | `PASS` | p1:PASS |
| `public/isartor-6-2-10-t01-fail-a` | `public` | `PASS` | `PASS` | p1:DECLINED(unknown-operator) |
| `public/isartor-6-3-2-t01-fail-a` | `public` | `PASS` | `PASS` | p1:DECLINED(broken-xref) |
| `public/isartor-6-4-t01-fail-a` | `public` | `PASS` | `PASS` | p1:PASS |
| `public/isartor-6-5-2-t01-fail-a` | `public` | `PASS` | `PASS` | p1:DECLINED(annot-3d) |
| `public/isartor-6-6-1-t01-fail-a` | `public` | `PASS` | `PASS` | p1:DECLINED(launch-action) |
| `public/govdocs1-000009` | `public` | `PASS` | `PASS` | p1:PASS, p2:PASS, p3:PASS, p4:PASS |
| `public/govdocs1-000010` | `public` | `PASS` | `PASS` | p1:PASS, p2:PASS, p3:PASS, p4:PASS |
| `public/govdocs1-000011` | `public` | `PASS` | `PASS` | p1:PASS |
| `public/govdocs1-000012` | `public` | `PASS` | `PASS` | p1:PASS, p2:PASS, p3:PASS, p4:PASS, p5:PASS, p6:PASS |
| `public/govdocs1-000013` | `public` | `PASS` | `PASS` | p1:PASS, p2:PASS |
| `public/govdocs1-000015` | `public` | `PASS` | `PASS` | p1:PASS, p2:PASS |
