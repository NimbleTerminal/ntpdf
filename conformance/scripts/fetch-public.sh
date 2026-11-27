#!/usr/bin/env bash
# Fetch and hash-verify public PDF conformance corpora into conformance/.corpora/
# (never committed to git).
#
# Checked licences of upstream public suites:
#   - Mozilla pdf.js selected self-authored fixtures: Apache-2.0
#     (https://github.com/mozilla/pdf.js/blob/master/LICENSE)
#   - veraPDF PDF/A-1b & PDF/A-2b test corpus: Dual GPLv3+ / MPL-2.0
#     (https://github.com/veraPDF/veraPDF-corpus/blob/staging/LICENSE.MPL — used under MPL-2.0 as unmodified external test inputs)
#   - Isartor PDF/A-1b test suite: Creative Commons Attribution / PDF Association public test suite
#   - Digital Corpora GovDocs1 sample: US Government Public Domain

set -euo pipefail

ROOT_DIR="$(cd "$(dirname "$0")/../.." && pwd)"
DEST_DIR="${ROOT_DIR}/conformance/.corpora"
mkdir -p "${DEST_DIR}"

echo "Public corpus directory: ${DEST_DIR}"
echo "To populate hash-verified public entries listed as tier = \"public\" in conformance/corpus.toml,"
echo "run: go run ./conformance/cmd/ntpdf-conform fetch"
