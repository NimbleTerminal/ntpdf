# Architectural & Oracle Decisions (`DECISIONS.md`)

This log records conformance calibration parameters, deliberate oracle overrides
where PDFium diverges from ISO 32000-2, and any baseline adjustments.

---

## 2026-11-27 — Perceptual Pixel Comparison & PDFium Self-Calibration

### Context
Two independent PDF rasterizers (`ntpdf/native` using pure-Go scanline/analytic
coverage and PDFium's AGG/Skia rasterizer inside `pdfium.wasm` build 8111) never
produce byte-identical anti-aliased edge coverage or subpixel hint rounding.
Byte-for-byte comparison produces false `DIFF` failures on 100% of vector curves
and text runs, while overly loose RMSE thresholds hide missing glyphs or broken
clipping paths on mostly-white pages.

### Method
`conformance.ComparePixels` compares rendered RGBA bitmaps (composited over
opaque `#FFFFFF` paper) at **72 DPI** and **150 DPI**:
1. Convert sRGB `[0..255]` pixels to linear light.
2. Apply a separable 5×5 binomial Gaussian blur (`[1, 4, 6, 4, 1] / 16` in X and
   Y, $\sigma \approx 1.0\text{ px}$) to attenuate 1-pixel anti-aliasing phase
   offsets.
3. Convert blurred linear RGB to **Oklab** $(L, a, b)$ and compute per-pixel
   Euclidean perceptual distance $\Delta E_{\text{OK}} = \sqrt{\Delta L^2 + \Delta a^2 + \Delta b^2}$.
4. Flag any pixel with $\Delta E_{\text{OK}} > \tau_{\text{pixel}}$ and measure:
   - **(a) Bad-pixel fraction:** `badPixels / totalPixels`.
   - **(b) Worst connected region:** pixel area of the largest 8-connected
     component of bad pixels.

### Calibration Run (`ntpdf-conform calibrate`)
Rendering vector, dashed-stroke, Type 1 text, and multi-page table/JPEG fixtures
through PDFium WASM (`pdfium-8111-v1`) at `150 DPI` vs `151 DPI` bilinearly
resampled back to `150 DPI` dimensions (measuring subpixel anti-aliasing phase
shift across long straight edges and glyph stems after the 5×5 linear-light
Gaussian blur):

| Fixture | 150 vs 151 DPI Max $\Delta E_{\text{OK}}$ | Notes |
| --- | ---: | --- |
| `12-vector-strokes-dashes.pdf` | `0.0489` | Diagonal/joined strokes & dashes |
| `14-text-type1-std14.pdf` | `0.0890` | 12–18 pt Helvetica & Courier stems |
| `11-vector-fills.pdf` | `0.1275` | Long axis-aligned high-contrast fill edges |
| `Example.pdf` | `0.1437` | High-contrast table rules across 1275×1650 px page |

Along a long axis-aligned step edge (e.g. a 400 px table rule or rectangle
border), a ~0.5 px subpixel phase difference shifts every pixel along that edge
simultaneously, producing an 8-connected 1 px ribbon with blurred
$\Delta E_{\text{OK}}$ up to `0.1437`. Setting $\tau_{\text{pixel}} = 0.150$
places pure subpixel phase shifts below threshold (`0` false-positive bad pixels
across all four calibration documents), while a missing 12×12 shape or missing
glyph interior produces $\Delta E_{\text{OK}} \approx 0.45\text{–}0.75$ over a
contiguous `100–400+ px` connected region (`> 64 px`).

### Adopted Thresholds (`conformance.DefaultThresholds()`)
- `PixelDeltaOKLab = 0.150`
- `MaxBadFraction = 0.005` (`0.5%` of page pixels)
- `MaxClusterPixels = 64` (`8×8 px` connected component ceiling)

---

## 2026-11-27 — White Paper Backdrop Normalization on Transparent PDFium Pages

### Context
In `github.com/klippa-app/go-pdfium v1.21.4` (`implementation_webassembly/render.go`),
`RenderPageInDPI` checks `FPDFPage_HasTransparency(page)`: when `0`, it fills the
page bitmap with `0xFFFFFFFF` (opaque white), whereas when `1` (any page carrying
a `/Group /S /Transparency` or non-unit alpha), it fills the bitmap with
`0x00000000` (transparent black).

### Decision
Both the conformance oracle (`conformance/oracle.go`) and `render.OpenPDFium`
composite rendered bitmaps over opaque white (`#FFFFFF`) by default (matching
standard PDF viewer paper backdrop and `ntpicture` light-page presentation),
ensuring pages with and without transparency groups compare in an identical
opaque colour space.

---

## 2026-11-27 — Inherited `/MediaBox` vs `FPDFPage_GetMediaBox` in PDFium C API

### Context
Per ISO 32000-2 §7.7.3.4 (Table 31), `/MediaBox` and `/CropBox` are inheritable
attributes that may be placed on an intermediate `/Pages` dictionary and omitted
from leaf `/Page` dictionaries. PDFium's C export `FPDFPage_GetMediaBox(page)`
(`fpdf_transformpage.cpp`) reads only the direct `"MediaBox"` entry on the leaf
`/Page` dictionary and returns `false` whenever `/MediaBox` is inherited, whereas
`FPDF_GetPageBoundingBox(page)` resolves the full inherited `MediaBox ∩ CropBox`.

### Decision
`conformance/oracle.go` (`pdfium-8111-v2`) queries `FPDF_GetPageBoundingBox` in
addition to `FPDFPage_GetMediaBox` and `FPDFPage_GetCropBox`, using
`FPDF_GetPageBoundingBox` when `/MediaBox` is inherited on `/Pages` so structure
comparison validates inherited page geometry accurately.

---

## 2026-11-27 — `DeviceCMYK` to sRGB Calibration (`5×5×5×5` SWOP LUT)

### Context
ISO 32000-2 §10.3.5 defines an uncalibrated additive-complement formula
$R = 1 - \min(1, C+K)$, whereas PDFium (and Adobe Acrobat / `pdf.js`) converts
uncalibrated `DeviceCMYK` to sRGB using a US Web Coated (SWOP) colourimetric
table (for example, `0 0 0 1 k` renders as `#231F20` `[35, 31, 32]`, and
`0.8 0.1 0.2 0 k` renders as `[1, 169, 196]`).

### Decision
Per rule #6 (*"follow pdfium for rendering behaviour users would notice"*),
`native/color/cmyk_lut.go` uses 4D multilinear interpolation over a 625-entry
(`5×5×5×5`) grid sampled directly from `ntpdf`'s PDFium oracle, matching
PDFium's `DeviceCMYK` output within `< 1/255` across the gamut.

---

## 2026-11-27 — Image Outer-Bounds Snapping, Moderate-Upscale Bilinear & Chroma Upsampling

### Context
Differential testing on Stage 4 image fixtures (`17-image-dct.pdf`,
`18-image-mask-inline.pdf`, and `Example.pdf` pages 2–3) surfaced three PDFium
image-rendering behaviours:
1. **Axis-aligned outer bounds (`CFX_FloatRect::GetOuterRect`):** For
   axis-aligned (`0/90/180/270°`) images, PDFium snaps destination bounds to
   `[floor(min), ceil(max))` without anti-aliasing the outer quad perimeter,
   while preserving the exact geometric `imgToDev` inverse for interior pixel
   sampling.
2. **Moderate upscale interpolation (`CPDF_ImageRenderer` / `CStretchEngine`):**
   Even when `/Interpolate` is omitted (`false`), PDFium enables bilinear
   interpolation for non-mask images upscaled by at most `2×` (`du, dv >= 0.5`),
   preventing beat-frequency stair-stepping on 100–200 DPI document scans
   rendered at 150 DPI while preserving crisp nearest-neighbor cells for small
   pixel grids (`< 0.5`) and `/ImageMask` stencils.
3. **4:2:0 / 4:2:2 JPEG chroma upsampling:** Go's `image.YCbCr.COffset` uses
   box/nearest chroma lookup, whereas `libjpeg-turbo` in PDFium uses centered
   bilinear (`[3, 1]/4`) chroma upsampling (`h2v2_fancy_upsample`).
4. **4-channel CMYK / YCCK `DCTDecode` polarity vs Go `image/jpeg`:** Go's
   `image/jpeg` (`applyBlack`) unconditionally inverts all 4 channels (`255 - v`)
   for standalone JPEG viewers, whereas in PDF (`ISO 32000-2 §7.4.8` & PDFium
   `CPDF_DIB`), `libjpeg` outputs raw `JCS_CMYK` samples and Adobe-created PDFs
   specify `/Decode [1 0 1 0 1 0 1 0]` on the Image XObject dictionary.
   `native/content/image.go` undoes Go's automatic inversion prior to applying
   `/Decode` so `/Decode [1 0 1 0 1 0 1 0]` is applied once rather than twice.

### Decision
`native/raster/image.go` and `native/content/image.go` implement all four
behaviours so axis-aligned scans, subsampled JPEGs, CMYK JPEGs, and tiny
pixel-grid masks match PDFium within perceptual tolerance (`DIFF = 0`).

---

## 2026-11-27 — Tiling Pattern Constant-Spacing Cache, Axis-Aligned Clip Snapping & Mesh Shadings

### Context
Differential testing on Stage 5 pattern and shading fixtures (`20-shading-axial`,
`21-shading-tensor-7`, `30-patterns-shadings-1-3`, and `31-shadings-mesh-4-5-6`)
surfaced three PDFium rendering behaviours:
1. **Constant-spacing tiling pattern cell cache (`CPDF_TilingPattern`):** For
   axis-aligned non-overlapping tiling patterns, PDFium implements ISO 32000-2
   §8.7.4.2 constant device-pixel spacing by sizing the cached cell bitmap via
   `GetOuterRect()` (`stepW = ceil(|XStep * sx|)`, `stepH = ceil(|YStep * sy|)`)
   anchored at pattern origin `(bb.X0, bb.Y0)`. Using `round` instead of `ceil`
   drifted by 1 px per tile at fractional DPI scales (e.g. 150 DPI).
2. **Axis-aligned rectangular clip snapping (`CFX_RenderDevice::SetClip_Rect`):**
   When `W` / `W*` clips to an axis-aligned rectangle, PDFium snaps the clip box
   to `[floor(min), ceil(max))` with crisp `alpha = 255` rather than applying
   fractional scanline anti-aliasing along the clip perimeter.
3. **Mesh shading vertex and diagonal conventions (`ShadingType 4–7`):**
   - `ShadingType 4` carries `BitsPerFlag` before every vertex record, including
     all three vertices of an initial `flag == 0` triangle.
   - `ShadingType 5` splits each lattice quad `(v00, v10, v11, v01)` along
     diagonal `(v10, v01)`.
   - `ShadingType 6` converts 12-point Coons patches to 16-point tensor bicubic
     patches via ISO 32000-2 §8.7.4.5.8 and renders sub-patches without subpixel
     seams.

### Decision
`native/raster/shading.go`, `native/raster/raster.go`, and
`native/content/shading.go` match PDFium's constant-spacing tile cache,
rectangular clip snapping, and mesh conventions (`PASS = 33/37`, `DIFF = 0`).

---

## 2026-11-27 — Straight-Alpha `FPDFBitmap_BGRA` in `go-pdfium` & Knockout Group (`oracle_override`)

### Context
1. **Straight (unpremultiplied) alpha in `go-pdfium`:** When
   `FPDFPage_HasTransparency(page) == 1`, `go-pdfium` initializes PDFium's
   `FPDFBitmap_BGRA` buffer to `0x00000000` and copies PDFium's straight
   (unpremultiplied) `(R, G, B, A)` bytes directly into Go's `*image.RGBA`.
   Passing that `*image.RGBA` directly to `image/draw` (`draw.Over`, which
   assumes premultiplied `R <= A`) overflows `uint16` whenever `R > A` over
   unpainted page backdrop. `render.CompositeOverBackground` (`pdfium-8111-v3`)
   now composites `*image.RGBA` inputs with straight source alpha.
2. **PDFium unimplemented `/K true` knockout groups (`crbug.com/pdfium/128`):**
   In `micro/32-transparency-blend-knockout.pdf`, `/FmKO` is an isolated
   knockout transparency group (`/Group << /S /Transparency /I true /K true >>`)
   where a gold square (`0.95 0.72 0.18 rg`) with `/BM /Multiply` overlaps a
   blue square (`0.15 0.45 0.85 rg`). Per ISO 32000-2 §11.4.6, in a knockout
   group each child composites against the group's initial backdrop
   (transparent, yielding pure gold) and knocks out earlier group siblings.
   PDFium (`pdfium.wasm` 8111) does not implement `/K true` and multiplies gold
   with blue (producing dark green), whereas both `ntpdf/native` and Poppler
   (`pdftoppm`) produce pure gold per ISO 32000-2 §11.4.6.

### Decision
Per the oracle rule (*"where pdfium is plainly wrong against the spec, record
the case in `DECISIONS.md`, mark the fixture `oracle-override`, and commit a
reviewed expected image"*), `micro/32-transparency-blend-knockout` is marked
`oracle_override = true` in `conformance/corpus.toml`, with reviewed 72 & 150
DPI reference rasters generated independently by Poppler (`pdftoppm`) committed
under `conformance/expected/micro/32-transparency-blend-knockout/`.

---

## 2026-11-27 — Stage 7 Annotation / AcroForm Appearances, Body Text Scoping & `GateRepair`

### Context
1. **Oracle annotation & form rendering (`conformance/oracle.go`):** In
   `go-pdfium`, `RenderPageInDPI` passes `Flags: 0` unless `FPDF_RENDER_FLAG_ANNOT`
   and `RenderForm: true` are requested, which omits non-widget annotations and
   form field appearances. Enabling `FPDF_RENDER_FLAG_ANNOT` + `RenderForm: true`
   (`pdfium-8111-v3`) renders both `/Annots` `/AP /N` streams and AcroForm
   `/Subtype /Widget` fields in the oracle.
2. **Page body text extraction vs `/AP` streams (`FPDFText_LoadPage`):** PDFium's
   `FPDFText_LoadPage` extracts text strictly from the page's `/Contents` stream
   (and Form XObjects invoked from `/Contents`), excluding annotation `/AP`
   overlays. `native/content` tags annotation appearance invocations on
   `XObjectStack` with `"Annot:..."` so `native/text.Extract` (and
   `conformance.CompareText`) matches `FPDFText_LoadPage` on page body text while
   still rendering all annotation and widget glyphs onto the display list.
3. **Repair mode isolation (`GateRepair`):** Broken cross-reference tables,
   missing `startxref`, wrong stream `/Length` values, and omitted `endobj`
   keywords remain strictly declined (`DECLINED(broken-xref)`) under `strict`,
   `safe`, and `locked` profiles, and are recovered (with an explicit
   `Repairs() []string` audit log) only when `GateRepair` is open (`default`
   profile).
