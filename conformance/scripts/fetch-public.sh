#!/usr/bin/env bash
# Fetch and SHA-256 verify public PDF conformance corpora into conformance/.corpora/
# (never committed to git).
#
# Checked licences of upstream public suites:
#   - Mozilla pdf.js selected self-authored fixtures: Apache-2.0
#     (https://github.com/mozilla/pdf.js/blob/master/LICENSE)
#   - veraPDF PDF/A-1b & PDF/A-2b test corpus: Dual GPLv3+ / MPL-2.0
#     (https://github.com/veraPDF/veraPDF-corpus/blob/staging/LICENSE.MPL — used under MPL-2.0 as unmodified external test inputs)
#   - Isartor PDF/A-1b test suite: PDF Association Isartor Test Suite Terms
#     (https://pdfa.org/resource/isartor-test-suite/ — local validation only, never redistributed)
#   - Digital Corpora GovDocs1 sample: US Government Public Domain
#     (https://digitalcorpora.org/corpora/files/)

set -euo pipefail

ROOT_DIR="$(cd "$(dirname "$0")/../.." && pwd)"
cd "${ROOT_DIR}"
mkdir -p "${ROOT_DIR}/conformance/.corpora"

exec go run ./conformance/cmd/ntpdf-conform fetch
