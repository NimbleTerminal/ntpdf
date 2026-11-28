# Third-Party Notices

`ntpdf` (`nimbleterminal.dev/ntpdf`) is licensed under the MIT License; see
[LICENSE.txt](./LICENSE.txt).

## Prior-Art Design References Checked (No Code Copied)

During the design of `ntpdf/native` and `ntpdf/conformance`, the architectures of
the following open-source projects were studied and their licences verified:

- **Mozilla `pdf.js`** (`https://github.com/mozilla/pdf.js`) — **Apache License 2.0**.
  Studied for worker/display separation, flat operator/display-list design, and
  strict vs. xref-recovery modes. No code copied. (Note: individual files in
  `pdf.js`'s `test/pdfs/` directory carry per-file provenance and `.link`
  licences; any public corpus entries fetched out-of-tree by the conformance
  harness record their exact licence and SHA-256 in `conformance/corpus.toml`.)
- **`pdfcpu`** (`https://github.com/pdfcpu/pdfcpu`) — **Apache License 2.0**.
  Studied for Go package factoring across COS syntax, xref/object streams,
  lossless filters, encryption, and strict validation. No code copied.
- **`hayro`** (`https://github.com/LaurenzV/hayro`) — **Apache-2.0 OR MIT**.
  Studied for read-only COS parsing (`hayro-syntax`) and interpreter-to-device
  decoupling (`hayro-interpret`). No code copied.

*(Policy note: MuPDF [AGPL-3.0] and Poppler/Xpdf [GPL-2.0/GPL-3.0] were neither
read nor copied.)*

---

## Embedded Test Assets

- `examples/pdfview/testdata/Example.pdf` — Obtained from Wikimedia Commons
  (`https://commons.wikimedia.org/wiki/File:Example.pdf#Licensing`), licensed
  under **AGPL-3.0** as a standalone test document (not linked into library
  binaries).
- `conformance/regress/*.pdf` — Minimized single/few-page regression reproducers
  produced by `ntpdf-conform reduce` exclusively from permissively licensed
  inputs:
  - `regress-alphatrans-p1-57ab63448296.pdf`,
    `regress-annotation-tx-p1-72b67c83631e.pdf` — Minimized from
    `mozilla/pdf.js` (`test/pdfs/`), **Apache License 2.0**.
  - `regress-000010-p2-42d6abcc063f.pdf` — Minimized from Digital Corpora
    `GovDocs1` (`000.zip`), **US Government Public Domain**.

## Out-of-Tree Public Conformance Corpora (`conformance/.corpora/`)

`conformance/corpus.toml` and `conformance/scripts/fetch-public.sh` (`go run
./conformance/cmd/ntpdf-conform fetch`) download and SHA-256 verify 36 external
PDF test documents into the gitignored `conformance/.corpora/` directory (never
committed to this repository):

- **`veraPDF/veraPDF-corpus`** (`https://github.com/veraPDF/veraPDF-corpus`) —
  **Mozilla Public License 2.0 (MPL-2.0)** (12 PDF/A-1b & PDF/A-2b test files).
- **`mozilla/pdf.js`** (`https://github.com/mozilla/pdf.js/tree/master/test/pdfs`) —
  **Apache License 2.0** (12 test files).
- **`Isartor PDF/A-1b Test Suite`**
  (`https://corpora.openpreservation.org/veraPDF/isartor-pdfa-2008-08-13.zip`,
  hosted by the Open Preservation Foundation) — Copyright Isartor Test Suite
  consortium (free to use for PDF/A validation; fetched locally out-of-tree only
  and excluded from `conformance/regress/`).
- **`Digital Corpora GovDocs1`**
  (`https://digitalcorpora.s3.amazonaws.com/corpora/files/govdocs1/zipfiles/000.zip`) —
  **US Government Public Domain** (6 documents fetched via HTTP `Range` ZIP
  extraction).

---

## Direct and Transitive Module Dependencies (`go.mod`)

### The Go runtime and standard library (`golang.org/x/*`)

https://go.dev — **BSD-3-Clause** (`golang.org/x/image`, `golang.org/x/net`,
`golang.org/x/sync`, `golang.org/x/sys`, `golang.org/x/text`, `golang.org/x/tools`)

```text
Copyright 2009 The Go Authors.

Redistribution and use in source and binary forms, with or without
modification, are permitted provided that the following conditions are
met:

   * Redistributions of source code must retain the above copyright
notice, this list of conditions and the following disclaimer.
   * Redistributions in binary form must reproduce the above
copyright notice, this list of conditions and the following disclaimer
in the documentation and/or other materials provided with the
distribution.
   * Neither the name of Google LLC nor the names of its
contributors may be used to endorse or promote products derived from
this software without specific prior written permission.

THIS SOFTWARE IS PROVIDED BY THE COPYRIGHT HOLDERS AND CONTRIBUTORS
"AS IS" AND ANY EXPRESS OR IMPLIED WARRANTIES, INCLUDING, BUT NOT
LIMITED TO, THE IMPLIED WARRANTIES OF MERCHANTABILITY AND FITNESS FOR
A PARTICULAR PURPOSE ARE DISCLAIMED. IN NO EVENT SHALL THE COPYRIGHT
OWNER OR CONTRIBUTORS BE LIABLE FOR ANY DIRECT, INDIRECT, INCIDENTAL,
SPECIAL, EXEMPLARY, OR CONSEQUENTIAL DAMAGES (INCLUDING, BUT NOT
LIMITED TO, PROCUREMENT OF SUBSTITUTE GOODS OR SERVICES; LOSS OF USE,
DATA, OR PROFITS; OR BUSINESS INTERRUPTION) HOWEVER CAUSED AND ON ANY
THEORY OF LIABILITY, WHETHER IN CONTRACT, STRICT LIABILITY, OR TORT
(INCLUDING NEGLIGENCE OR OTHERWISE) ARISING IN ANY WAY OUT OF THE USE
OF THIS SOFTWARE, EVEN IF ADVISED OF THE POSSIBILITY OF SUCH DAMAGE.
```

### `github.com/klippa-app/go-pdfium` v1.21.4 (and bundled PDFium WASM build 8111)

https://github.com/klippa-app/go-pdfium — **MIT License** (Go binding) /
https://pdfium.googlesource.com/pdfium/ — **Apache License 2.0** (bundled PDFium
WebAssembly module and Foxit/Google components, including FreeType [FTL/BSD],
libjpeg-turbo [IJG/BSD-3-Clause/zlib], OpenJPEG [BSD-2-Clause], zlib [zlib],
lcms2 [MIT], agg23 [BSD-style]).

### `github.com/tetratelabs/wazero` v1.12.0

https://github.com/tetratelabs/wazero — **Apache License 2.0**.

### `github.com/ledongthuc/pdf` v0.0.0-20261020125853-5e46805f718e

https://github.com/ledongthuc/pdf — **BSD-3-Clause** (derived from `rsc.io/pdf`,
Copyright Russ Cox & Le Dong Thuc).

### `charm.land/bubbles/v2`, `charm.land/bubbletea/v2`, `charm.land/lipgloss/v2` & `github.com/charmbracelet/*`

https://charm.land — **MIT License** (Copyright Charmbracelet, Inc.).

### `nimbleterminal.dev/ntpicture` v0.1.5, `nimbleterminal.dev/ntfonts` v0.3.1 & `nimbleterminal.dev/ntshim` v0.6.1

https://github.com/NimbleTerminal — **MIT License** (Copyright 2026 Neomantra
Corp; `ntfonts` embeds subsets of Literata, Newsreader, IBM Plex Sans/Mono,
Source Serif 4, Iosevka, JetBrains Mono, and Noto Sans Symbols 2 / Math under
**SIL Open Font License 1.1**; browser demos load `@embedpdf/pdfium@2.15.1`
[MIT / Apache-2.0]).

### `github.com/srwiley/rasterx` (`github.com/neomantra/rasterx` v0.1.1)

https://github.com/srwiley/rasterx & https://github.com/neomantra/rasterx —
**BSD-3-Clause** (Copyright 2018 by the rasterx Authors / S.R.Wiley).

### `github.com/go-text/typesetting` v0.3.5 (`github.com/go-text/typesetting-utils`)

https://github.com/go-text/typesetting — Dual-licensed (**Unlicense OR
BSD-3-Clause**, Copyright The go-text Authors).

### `nimbleterminal.dev/ntmediabox` v0.1.0 & `nimbleterminal.dev/ntconfine` v0.1.1

https://github.com/NimbleTerminal/ntmediabox &
https://github.com/NimbleTerminal/ntconfine — Dual-licensed (**AGPL-3.0-only
WITH LicenseRef-NimbleTerminal-Linking-Exception OR
LicenseRef-Neomantra-Commercial**); subpackages
`nimbleterminal.dev/ntmediabox/pkg/mediabox` and
`nimbleterminal.dev/ntconfine/pkg/confine` are **MIT License** (Copyright 2026
Neomantra Corp).

### Additional Indirect Go Dependencies

- `github.com/Masterminds/semver/v3` v3.5.0 — **MIT License**
- `github.com/clipperhouse/displaywidth` v0.11.0 & `github.com/clipperhouse/uax29/v2` v2.7.0 — **MIT License**
- `github.com/go-logr/logr` v1.4.4 — **Apache License 2.0**
- `github.com/google/pprof` — **Apache License 2.0**
- `github.com/google/uuid` v1.6.0 — **BSD-3-Clause**
- `github.com/jolestar/go-commons-pool/v2` v2.1.2 — **Apache License 2.0**
- `github.com/lucasb-eyer/go-colorful` v1.4.1 — **MIT License**
- `github.com/mattn/go-runewidth` v0.0.31 — **MIT License**
- `github.com/muesli/cancelreader` v0.2.2 — **MIT License**
- `github.com/rivo/uniseg` v0.4.7 — **MIT License**
- `github.com/xo/terminfo` v1.3.1 — **MIT License**
