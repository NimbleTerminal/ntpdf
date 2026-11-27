# ntpdf Native Renderer Conformance Report

- **Oracle:** `pdfium-8111-v2` (`72` and `150` DPI, `#FFFFFF` paper backdrop)
- **Profile:** `strict`
- **Perceptual thresholds:** Oklab ΔE ≤ `0.150`, bad-pixel fraction ≤ `0.500%`, max 8-connected diff cluster ≤ `64 px`

## Scoreboard Totals

| Metric | Count | Share |
| --- | ---: | ---: |
| **Total Pages Evaluated** | **33** | 100.0% |
| `PASS` | 21 | 63.6% |
| `DECLINED` | 12 | 36.4% |
| `DIFF` | 0 | 0.0% |
| `ERROR` | 0 | 0.0% |
| `PANIC` | 0 | 0.0% |
| `TIMEOUT` | 0 | 0.0% |

### Document Structure & Inventory Preflight

| Check | Files | Notes |
| --- | ---: | --- |
| Files evaluated | 27 | 0 unfetched public files skipped |
| Structure exact match | 25 | Page count, MediaBox, CropBox, rotation, outlines, links |
| Structure cleanly declined | 2 | e.g. `broken-xref` in strict mode or user-password required |
| Structure mismatch / error | 0 | Must be 0 for strict-valid files |
| Inventory tag coverage | 27 / 27 | Corpus feature tags reported by `native/inventory` |

## Breakdown by Corpus Tier

| Tier | Files | Pages | PASS | DECLINED | DIFF | ERROR | PANIC | TIMEOUT |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| `micro` | 27 | 33 | 21 (63.6%) | 12 | 0 | 0 | 0 | 0 |

## Top Declined Features (Work Queue Ranked by Pages Blocked)

| Rank | Feature | Stage | Spec Clause | Pages Blocked | Sole Blocker |
| ---: | --- | ---: | --- | ---: | ---: |
| 1 | `image-raw` | 4 | ISO 32000-2 §8.9 | 3 | 2 |
| 2 | `dct` | 4 | ISO 32000-2 §7.4.8 | 2 | 1 |
| 3 | `lab` | 4 | ISO 32000-2 §8.6.5.4 | 2 | 0 |
| 4 | `broken-xref` | 7 | ISO 32000-2 §7.5.4 | 1 | 1 |
| 5 | `encrypted-password` | 1 | ISO 32000-2 §7.6.4 | 1 | 1 |
| 6 | `shading-7` | 5 | ISO 32000-2 §8.7.4.5.8 | 1 | 1 |
| 7 | `xfa` | out-of-scope | ISO 32000-2 Annex K | 1 | 1 |
| 8 | `blend-mode` | 6 | ISO 32000-2 §11.3.5 | 1 | 0 |
| 9 | `func-2` | 4 | ISO 32000-2 §7.10.3 | 1 | 0 |
| 10 | `image-mask` | 4 | ISO 32000-2 §8.9.6 | 1 | 0 |
| 11 | `indexed` | 4 | ISO 32000-2 §8.6.6.3 | 1 | 0 |
| 12 | `inline-image` | 4 | ISO 32000-2 §8.9.7 | 1 | 0 |
| 13 | `shading-2` | 5 | ISO 32000-2 §8.7.4.5.3 | 1 | 0 |
| 14 | `soft-mask` | 6 | ISO 32000-2 §11.6.5 | 1 | 0 |
| 15 | `transparency` | 6 | ISO 32000-2 §11.6.4 | 1 | 0 |
| 16 | `transparency-group` | 6 | ISO 32000-2 §11.4 | 1 | 0 |

## Breakdown by Feature Tag

| Feature Tag | Files | Pages | PASS | DECLINED | DIFF | ERROR |
| --- | ---: | ---: | ---: | ---: | ---: | ---: |
| `acroform` | 1 | 1 | 0 | 1 | 0 | 0 |
| `ascii85` | 1 | 1 | 1 | 0 | 0 | 0 |
| `asciihex` | 1 | 1 | 1 | 0 | 0 | 0 |
| `blend-mode` | 1 | 1 | 0 | 1 | 0 | 0 |
| `broken-xref` | 1 | 1 | 0 | 1 | 0 | 0 |
| `cff` | 1 | 1 | 1 | 0 | 0 | 0 |
| `cid` | 1 | 1 | 1 | 0 | 0 | 0 |
| `clip` | 1 | 1 | 1 | 0 | 0 | 0 |
| `cmap` | 1 | 1 | 1 | 0 | 0 | 0 |
| `crypt-aes128` | 2 | 2 | 1 | 1 | 0 | 0 |
| `crypt-aes256` | 1 | 1 | 1 | 0 | 0 | 0 |
| `crypt-rc4` | 1 | 1 | 1 | 0 | 0 | 0 |
| `dash` | 1 | 1 | 1 | 0 | 0 | 0 |
| `dct` | 2 | 4 | 0 | 4 | 0 | 0 |
| `device-cmyk` | 1 | 1 | 1 | 0 | 0 | 0 |
| `device-gray` | 2 | 2 | 2 | 0 | 0 | 0 |
| `device-rgb` | 8 | 8 | 6 | 2 | 0 | 0 |
| `encrypted` | 4 | 4 | 3 | 1 | 0 | 0 |
| `encrypted-password` | 1 | 1 | 0 | 1 | 0 | 0 |
| `extgstate` | 1 | 1 | 0 | 1 | 0 | 0 |
| `flate` | 5 | 7 | 4 | 3 | 0 | 0 |
| `form-xobject` | 1 | 1 | 1 | 0 | 0 | 0 |
| `func-2` | 1 | 1 | 0 | 1 | 0 | 0 |
| `image-mask` | 1 | 1 | 0 | 1 | 0 | 0 |
| `image-raw` | 1 | 1 | 0 | 1 | 0 | 0 |
| `incremental-update` | 1 | 2 | 2 | 0 | 0 | 0 |
| `indexed` | 1 | 1 | 0 | 1 | 0 | 0 |
| `inline-image` | 1 | 1 | 0 | 1 | 0 | 0 |
| `javascript` | 1 | 1 | 0 | 1 | 0 | 0 |
| `lab` | 1 | 1 | 0 | 1 | 0 | 0 |
| `links` | 1 | 2 | 2 | 0 | 0 | 0 |
| `lzw` | 1 | 1 | 1 | 0 | 0 | 0 |
| `objstm` | 2 | 4 | 1 | 3 | 0 | 0 |
| `outlines` | 1 | 2 | 2 | 0 | 0 | 0 |
| `path-evenodd` | 1 | 1 | 1 | 0 | 0 | 0 |
| `path-fill` | 6 | 6 | 4 | 2 | 0 | 0 |
| `path-stroke` | 2 | 2 | 2 | 0 | 0 | 0 |
| `predictor-png` | 2 | 2 | 2 | 0 | 0 | 0 |
| `predictor-tiff` | 1 | 1 | 1 | 0 | 0 | 0 |
| `runlength` | 1 | 1 | 1 | 0 | 0 | 0 |
| `shading-2` | 1 | 1 | 0 | 1 | 0 | 0 |
| `shading-7` | 1 | 1 | 0 | 1 | 0 | 0 |
| `soft-mask` | 1 | 1 | 0 | 1 | 0 | 0 |
| `standard14` | 1 | 1 | 1 | 0 | 0 | 0 |
| `text` | 6 | 8 | 5 | 3 | 0 | 0 |
| `text-clip` | 1 | 1 | 1 | 0 | 0 | 0 |
| `tounicode` | 1 | 1 | 1 | 0 | 0 | 0 |
| `transparency` | 1 | 1 | 0 | 1 | 0 | 0 |
| `transparency-group` | 1 | 1 | 0 | 1 | 0 | 0 |
| `truetype` | 3 | 5 | 2 | 3 | 0 | 0 |
| `type1` | 2 | 2 | 2 | 0 | 0 | 0 |
| `type3` | 1 | 1 | 1 | 0 | 0 | 0 |
| `xfa` | 1 | 1 | 0 | 1 | 0 | 0 |
| `xref-stream` | 2 | 4 | 1 | 3 | 0 | 0 |
| `xref-table` | 24 | 28 | 20 | 8 | 0 | 0 |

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
| `micro/17-image-dct` | `micro` | `PASS` | `PASS` | p1:DECLINED(dct) |
| `micro/18-image-mask-inline` | `micro` | `PASS` | `PASS` | p1:DECLINED(image-mask, inline-image) |
| `micro/19-color-indexed-lab` | `micro` | `PASS` | `PASS` | p1:DECLINED(image-raw, indexed, lab) |
| `micro/20-shading-axial` | `micro` | `PASS` | `PASS` | p1:DECLINED(func-2, shading-2) |
| `micro/21-shading-tensor-7` | `micro` | `PASS` | `PASS` | p1:DECLINED(shading-7) |
| `micro/22-transparency-group-smask` | `micro` | `PASS` | `PASS` | p1:DECLINED(blend-mode, soft-mask, transparency, transparency-group) |
| `micro/23-broken-xref` | `micro` | `DECLINED(broken-xref)` | `PASS` | p1:DECLINED(broken-xref) |
| `micro/24-declined-js-xfa` | `micro` | `PASS` | `PASS` | p1:DECLINED(xfa) |
| `micro/26-text-truetype-tr` | `micro` | `PASS` | `PASS` | p1:PASS |
| `micro/27-text-type1-cff` | `micro` | `PASS` | `PASS` | p1:PASS |
| `micro/25-example-wikimedia` | `micro` | `PASS` | `PASS` | p1:DECLINED(dct, lab), p2:DECLINED(image-raw), p3:DECLINED(image-raw) |
