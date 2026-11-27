# ntpdf Native Renderer Conformance Report

- **Oracle:** `pdfium-8111-v1` (`72` and `150` DPI, `#FFFFFF` paper backdrop)
- **Profile:** `strict`
- **Perceptual thresholds:** Oklab ΔE ≤ `0.150`, bad-pixel fraction ≤ `0.500%`, max 8-connected diff cluster ≤ `64 px`

## Scoreboard Totals

| Metric | Count | Share |
| --- | ---: | ---: |
| **Total Pages Evaluated** | **31** | 100.0% |
| `PASS` | 0 | 0.0% |
| `DECLINED` | 31 | 100.0% |
| `DIFF` | 0 | 0.0% |
| `ERROR` | 0 | 0.0% |
| `PANIC` | 0 | 0.0% |
| `TIMEOUT` | 0 | 0.0% |

### Document Structure & Inventory Preflight

| Check | Files | Notes |
| --- | ---: | --- |
| Files evaluated | 25 | 0 unfetched public files skipped |
| Structure exact match | 0 | Page count, MediaBox, CropBox, rotation, outlines, links |
| Structure cleanly declined | 25 | e.g. `broken-xref` in strict mode or user-password required |
| Structure mismatch / error | 0 | Must be 0 for strict-valid files |
| Inventory tag coverage | 0 / 25 | Corpus feature tags reported by `native/inventory` |

## Breakdown by Corpus Tier

| Tier | Files | Pages | PASS | DECLINED | DIFF | ERROR | PANIC | TIMEOUT |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| `micro` | 25 | 31 | 0 (0.0%) | 31 | 0 | 0 | 0 | 0 |

## Top Declined Features (Work Queue Ranked by Pages Blocked)

| Rank | Feature | Stage | Spec Clause | Pages Blocked | Sole Blocker |
| ---: | --- | ---: | --- | ---: | ---: |
| 1 | `xref-table` | 1 | ISO 32000-2 §7.5.4 | 31 | 31 |

## Breakdown by Feature Tag

| Feature Tag | Files | Pages | PASS | DECLINED | DIFF | ERROR |
| --- | ---: | ---: | ---: | ---: | ---: | ---: |
| `acroform` | 1 | 1 | 0 | 1 | 0 | 0 |
| `ascii85` | 1 | 1 | 0 | 1 | 0 | 0 |
| `asciihex` | 1 | 1 | 0 | 1 | 0 | 0 |
| `blend-mode` | 1 | 1 | 0 | 1 | 0 | 0 |
| `broken-xref` | 1 | 1 | 0 | 1 | 0 | 0 |
| `cid` | 1 | 1 | 0 | 1 | 0 | 0 |
| `clip` | 1 | 1 | 0 | 1 | 0 | 0 |
| `cmap` | 1 | 1 | 0 | 1 | 0 | 0 |
| `crypt-aes128` | 2 | 2 | 0 | 2 | 0 | 0 |
| `crypt-aes256` | 1 | 1 | 0 | 1 | 0 | 0 |
| `crypt-rc4` | 1 | 1 | 0 | 1 | 0 | 0 |
| `dash` | 1 | 1 | 0 | 1 | 0 | 0 |
| `dct` | 2 | 4 | 0 | 4 | 0 | 0 |
| `device-cmyk` | 1 | 1 | 0 | 1 | 0 | 0 |
| `device-gray` | 2 | 2 | 0 | 2 | 0 | 0 |
| `device-rgb` | 6 | 6 | 0 | 6 | 0 | 0 |
| `encrypted` | 4 | 4 | 0 | 4 | 0 | 0 |
| `encrypted-password` | 1 | 1 | 0 | 1 | 0 | 0 |
| `extgstate` | 1 | 1 | 0 | 1 | 0 | 0 |
| `flate` | 3 | 5 | 0 | 5 | 0 | 0 |
| `form-xobject` | 1 | 1 | 0 | 1 | 0 | 0 |
| `func-2` | 1 | 1 | 0 | 1 | 0 | 0 |
| `image-mask` | 1 | 1 | 0 | 1 | 0 | 0 |
| `image-raw` | 1 | 1 | 0 | 1 | 0 | 0 |
| `incremental-update` | 1 | 2 | 0 | 2 | 0 | 0 |
| `indexed` | 1 | 1 | 0 | 1 | 0 | 0 |
| `inline-image` | 1 | 1 | 0 | 1 | 0 | 0 |
| `javascript` | 1 | 1 | 0 | 1 | 0 | 0 |
| `lab` | 1 | 1 | 0 | 1 | 0 | 0 |
| `links` | 1 | 2 | 0 | 2 | 0 | 0 |
| `lzw` | 1 | 1 | 0 | 1 | 0 | 0 |
| `objstm` | 2 | 4 | 0 | 4 | 0 | 0 |
| `outlines` | 1 | 2 | 0 | 2 | 0 | 0 |
| `path-evenodd` | 1 | 1 | 0 | 1 | 0 | 0 |
| `path-fill` | 5 | 5 | 0 | 5 | 0 | 0 |
| `path-stroke` | 1 | 1 | 0 | 1 | 0 | 0 |
| `predictor-png` | 2 | 2 | 0 | 2 | 0 | 0 |
| `predictor-tiff` | 1 | 1 | 0 | 1 | 0 | 0 |
| `runlength` | 1 | 1 | 0 | 1 | 0 | 0 |
| `shading-2` | 1 | 1 | 0 | 1 | 0 | 0 |
| `shading-7` | 1 | 1 | 0 | 1 | 0 | 0 |
| `soft-mask` | 1 | 1 | 0 | 1 | 0 | 0 |
| `standard14` | 1 | 1 | 0 | 1 | 0 | 0 |
| `text` | 4 | 6 | 0 | 6 | 0 | 0 |
| `tounicode` | 1 | 1 | 0 | 1 | 0 | 0 |
| `transparency` | 1 | 1 | 0 | 1 | 0 | 0 |
| `transparency-group` | 1 | 1 | 0 | 1 | 0 | 0 |
| `truetype` | 1 | 3 | 0 | 3 | 0 | 0 |
| `type1` | 1 | 1 | 0 | 1 | 0 | 0 |
| `type3` | 1 | 1 | 0 | 1 | 0 | 0 |
| `xfa` | 1 | 1 | 0 | 1 | 0 | 0 |
| `xref-stream` | 2 | 4 | 0 | 4 | 0 | 0 |
| `xref-table` | 22 | 26 | 0 | 26 | 0 | 0 |

## Per-File Outcomes

| File | Tier | Structure | Inventory | Page Outcomes |
| --- | --- | --- | --- | --- |
| `micro/01-blank` | `micro` | `DECLINED(xref-table)` | `MISSING([xref-table])` | p1:DECLINED(xref-table) |
| `micro/02-boxes-rotation` | `micro` | `DECLINED(xref-table)` | `MISSING([xref-table])` | p1:DECLINED(xref-table), p2:DECLINED(xref-table), p3:DECLINED(xref-table) |
| `micro/03-outlines-links` | `micro` | `DECLINED(xref-table)` | `MISSING([links outlines xref-table])` | p1:DECLINED(xref-table), p2:DECLINED(xref-table) |
| `micro/04-filters-lossless` | `micro` | `DECLINED(xref-table)` | `MISSING([ascii85 asciihex flate lzw predictor-png predictor-tiff runlength xref-table])` | p1:DECLINED(xref-table) |
| `micro/05-xref-objstm` | `micro` | `DECLINED(xref-table)` | `MISSING([flate objstm predictor-png xref-stream])` | p1:DECLINED(xref-table) |
| `micro/06-incremental-update` | `micro` | `DECLINED(xref-table)` | `MISSING([incremental-update xref-table])` | p1:DECLINED(xref-table), p2:DECLINED(xref-table) |
| `micro/07-crypt-rc4-empty` | `micro` | `DECLINED(xref-table)` | `MISSING([crypt-rc4 encrypted xref-table])` | p1:DECLINED(xref-table) |
| `micro/08-crypt-aes128-empty` | `micro` | `DECLINED(xref-table)` | `MISSING([crypt-aes128 encrypted xref-table])` | p1:DECLINED(xref-table) |
| `micro/09-crypt-aes256-empty` | `micro` | `DECLINED(xref-table)` | `MISSING([crypt-aes256 encrypted xref-table])` | p1:DECLINED(xref-table) |
| `micro/10-crypt-user-password` | `micro` | `DECLINED(xref-table)` | `MISSING([crypt-aes128 encrypted encrypted-password xref-table])` | p1:DECLINED(xref-table) |
| `micro/11-vector-fills` | `micro` | `DECLINED(xref-table)` | `MISSING([device-gray device-rgb path-evenodd path-fill xref-table])` | p1:DECLINED(xref-table) |
| `micro/12-vector-strokes-dashes` | `micro` | `DECLINED(xref-table)` | `MISSING([dash device-cmyk device-rgb path-stroke xref-table])` | p1:DECLINED(xref-table) |
| `micro/13-clip-form-xobject` | `micro` | `DECLINED(xref-table)` | `MISSING([clip device-rgb form-xobject path-fill xref-table])` | p1:DECLINED(xref-table) |
| `micro/14-text-type1-std14` | `micro` | `DECLINED(xref-table)` | `MISSING([device-rgb standard14 text type1 xref-table])` | p1:DECLINED(xref-table) |
| `micro/15-text-cid-tounicode` | `micro` | `DECLINED(xref-table)` | `MISSING([cid cmap device-gray text tounicode xref-table])` | p1:DECLINED(xref-table) |
| `micro/16-text-type3` | `micro` | `DECLINED(xref-table)` | `MISSING([path-fill text type3 xref-table])` | p1:DECLINED(xref-table) |
| `micro/17-image-dct` | `micro` | `DECLINED(xref-table)` | `MISSING([dct xref-table])` | p1:DECLINED(xref-table) |
| `micro/18-image-mask-inline` | `micro` | `DECLINED(xref-table)` | `MISSING([device-rgb image-mask inline-image xref-table])` | p1:DECLINED(xref-table) |
| `micro/19-color-indexed-lab` | `micro` | `DECLINED(xref-table)` | `MISSING([image-raw indexed lab path-fill xref-table])` | p1:DECLINED(xref-table) |
| `micro/20-shading-axial` | `micro` | `DECLINED(xref-table)` | `MISSING([func-2 shading-2 xref-table])` | p1:DECLINED(xref-table) |
| `micro/21-shading-tensor-7` | `micro` | `DECLINED(xref-table)` | `MISSING([shading-7 xref-table])` | p1:DECLINED(xref-table) |
| `micro/22-transparency-group-smask` | `micro` | `DECLINED(xref-table)` | `MISSING([blend-mode device-rgb extgstate path-fill soft-mask transparency transparency-group xref-table])` | p1:DECLINED(xref-table) |
| `micro/23-broken-xref` | `micro` | `DECLINED(xref-table)` | `MISSING([broken-xref])` | p1:DECLINED(xref-table) |
| `micro/24-declined-js-xfa` | `micro` | `DECLINED(xref-table)` | `MISSING([acroform javascript xfa xref-table])` | p1:DECLINED(xref-table) |
| `micro/25-example-wikimedia` | `micro` | `DECLINED(xref-table)` | `MISSING([dct flate objstm text truetype xref-stream])` | p1:DECLINED(xref-table), p2:DECLINED(xref-table), p3:DECLINED(xref-table) |
