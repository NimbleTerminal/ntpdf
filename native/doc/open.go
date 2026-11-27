// Copyright (c) 2026 Neomantra Corp
// SPDX-License-Identifier: MIT

package doc

import (
	"context"

	"nimbleterminal.dev/ntpdf/native"
)

// Document is an open, read-only PDF document resolved by native/doc.
type Document struct {
	structure Structure
	profile   native.Profile
}

// Open parses and resolves a PDF document under profile.
// (Day-one stub: declines all inputs until Stage 1 cos/filter/crypt/doc lands.)
func Open(ctx context.Context, data []byte, profile native.Profile) (*Document, error) {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
	}
	return nil, native.Decline("native doc parser not yet enabled", native.FeatureXRefTable)
}

// Structure returns the resolved document structure.
func (d *Document) Structure() Structure {
	if d == nil {
		return Structure{}
	}
	return d.structure
}

// NumPages returns the number of pages in d.
func (d *Document) NumPages() int {
	if d == nil {
		return 0
	}
	return d.structure.PageCount
}
