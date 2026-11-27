// Copyright (c) 2026 Neomantra Corp
// SPDX-License-Identifier: MIT

package inventory

import (
	"context"

	"nimbleterminal.dev/ntpdf/native"
)

// MaxLocationsPerFeature bounds retained diagnostic locations per feature so
// large documents have predictable memory footprints.
const MaxLocationsPerFeature = 16

// Inspect analyzes raw PDF bytes without rendering and returns a complete
// feature Report.
// (Day-one stub: declines all inputs until Stage 1 cos/filter/crypt/doc/inventory lands.)
func Inspect(ctx context.Context, data []byte, profile native.Profile) (*Report, error) {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
	}
	return nil, native.Decline("native inventory not yet enabled", native.FeatureXRefTable)
}
