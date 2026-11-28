// Copyright (c) 2026 Neomantra Corp
// SPDX-License-Identifier: MIT

// Package workerwire implements the versioned, bounded page-metadata envelope
// and fatal confined-load error marker shared by ntpdf.WorkerRendererFactory
// and render.WorkerRendererFactory so confined loads never parse PDFs or fall
// back to local parsing in the host process.
package workerwire

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"math"
	"strings"
	"unicode/utf8"

	"github.com/ledongthuc/pdf"
)

const (
	MetadataVersion  = 1
	MaxMetadataBytes = 8 << 20
	MaxPages         = 10_000
	MaxRuns          = 100_000
	MaxImagesPerPage = 1024
)

// Limits carries host/worker page and image placeholder caps for metadata validation.
type Limits struct {
	MaxPages         int
	MaxImagesPerPage int
}

// PageMeta is the structured per-page metadata returned by a confined PDF worker.
type PageMeta struct {
	Box    [4]float64 `json:"box"`
	Runs   []pdf.Text `json:"runs"`
	Images int        `json:"images"`
}

// PagesProvider is implemented by confined worker Renderers (and preserved
// across withLimits) so ntpdf.Model consumes worker-validated metadata without
// parsing PDF bytes in the host process.
type PagesProvider interface {
	WorkerPages() []PageMeta
}

// ConfinedError marks an error originating from a confined worker load so
// ntpdf.Model fails closed instead of falling back to host-process PDF parsing.
type ConfinedError struct {
	Err error
}

func (e *ConfinedError) Error() string {
	if e == nil || e.Err == nil {
		return "confined PDF worker error"
	}
	return e.Err.Error()
}

func (e *ConfinedError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}

// WrapConfinedError wraps err in *ConfinedError if non-nil and not already wrapped.
func WrapConfinedError(err error) error {
	if err == nil {
		return nil
	}
	var ce *ConfinedError
	if errors.As(err, &ce) {
		return err
	}
	return &ConfinedError{Err: err}
}

// IsConfinedError reports whether err is marked as a fatal confined-worker error.
func IsConfinedError(err error) bool {
	var ce *ConfinedError
	return errors.As(err, &ce)
}

type metadataEnvelope struct {
	Version int               `json:"version"`
	Pages   []json.RawMessage `json:"pages"`
}

func boundedCoordinate(v float64) bool {
	return !math.IsNaN(v) && !math.IsInf(v, 0) && math.Abs(v) <= 1e9
}

func validatePage(p PageMeta, limits Limits, totalRuns *int) error {
	for _, v := range p.Box {
		if !boundedCoordinate(v) {
			return errors.New("invalid PDF page box")
		}
	}
	if p.Box[2] <= p.Box[0] || p.Box[3] <= p.Box[1] {
		return errors.New("invalid PDF page dimensions")
	}
	maxImages := MaxImagesPerPage
	if limits.MaxImagesPerPage > 0 {
		maxImages = min(maxImages, limits.MaxImagesPerPage)
	}
	if p.Images < 0 || p.Images > maxImages {
		return errors.New("invalid PDF image count")
	}
	*totalRuns += len(p.Runs)
	if *totalRuns > MaxRuns {
		return errors.New("PDF text run budget exceeded")
	}
	for _, r := range p.Runs {
		if !boundedCoordinate(r.X) || !boundedCoordinate(r.Y) || !boundedCoordinate(r.W) || !boundedCoordinate(r.FontSize) || len(r.Font) > 4096 || len(r.S) > 64<<10 || !utf8.ValidString(r.Font) || !utf8.ValidString(r.S) {
			return errors.New("invalid PDF text run")
		}
	}
	return nil
}

// EncodePages validates and serializes per-page metadata inside a confined worker.
func EncodePages(pages []PageMeta, limits Limits) ([]byte, error) {
	if len(pages) < 1 || len(pages) > MaxPages {
		return nil, errors.New("PDF page metadata budget exceeded")
	}
	if limits.MaxPages > 0 && len(pages) > limits.MaxPages {
		return nil, errors.New("PDF page metadata budget exceeded")
	}
	envelope := metadataEnvelope{Version: MetadataVersion}
	total, size := 0, 0
	for _, page := range pages {
		if err := validatePage(page, limits, &total); err != nil {
			return nil, err
		}
		data, err := json.Marshal(page)
		if err != nil {
			return nil, err
		}
		size += len(data) + 1
		if size > MaxMetadataBytes-64 {
			return nil, errors.New("PDF metadata byte budget exceeded")
		}
		envelope.Pages = append(envelope.Pages, data)
	}
	return json.Marshal(envelope)
}

// DecodePages bounds and validates raw untrusted worker metadata before allocating
// page or text-run slices in the host process.
func DecodePages(data []byte, limits Limits) ([]PageMeta, error) {
	if len(data) == 0 || len(data) > MaxMetadataBytes || !utf8.Valid(data) {
		return nil, errors.New("invalid PDF worker metadata size or encoding")
	}
	maxPages := MaxPages
	if limits.MaxPages > 0 {
		maxPages = min(maxPages, limits.MaxPages)
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	if err := checkMetadataTokens(dec, maxPages); err != nil {
		return nil, err
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, errors.New("trailing PDF metadata")
	}
	var envelope metadataEnvelope
	if err := json.Unmarshal(data, &envelope); err != nil {
		return nil, err
	}
	if envelope.Version != MetadataVersion || len(envelope.Pages) < 1 || len(envelope.Pages) > maxPages {
		return nil, errors.New("invalid PDF worker metadata version or pages")
	}
	pages := make([]PageMeta, len(envelope.Pages))
	total := 0
	for i, raw := range envelope.Pages {
		var p PageMeta
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		if err := validatePage(p, limits, &total); err != nil {
			return nil, err
		}
		pages[i] = p
	}
	return pages, nil
}

func checkMetadataTokens(dec *json.Decoder, maxPages int) error {
	tokens, runs := 0, 0
	var value func(string, int) error
	value = func(name string, depth int) error {
		tokens++
		if depth > 8 || tokens > 2_000_000 {
			return errors.New("PDF metadata nesting or token budget exceeded")
		}
		tok, err := dec.Token()
		if err != nil {
			return err
		}
		delim, ok := tok.(json.Delim)
		if !ok {
			return nil
		}
		switch delim {
		case '{':
			for dec.More() {
				key, err := dec.Token()
				if err != nil {
					return err
				}
				field, ok := key.(string)
				if !ok {
					return errors.New("invalid PDF metadata field")
				}
				for _, canonical := range []string{"pages", "runs", "box"} {
					if strings.EqualFold(field, canonical) {
						field = canonical
						break
					}
				}
				if err := value(field, depth+1); err != nil {
					return err
				}
			}
		case '[':
			count := 0
			for dec.More() {
				count++
				if name == "pages" && count > maxPages {
					return errors.New("PDF page metadata budget exceeded")
				}
				if name == "box" && count > 4 {
					return errors.New("invalid PDF page box")
				}
				if name == "runs" {
					runs++
					if runs > MaxRuns {
						return errors.New("PDF text run budget exceeded")
					}
				}
				if err := value("", depth+1); err != nil {
					return err
				}
			}
		default:
			return errors.New("invalid PDF metadata structure")
		}
		_, err = dec.Token()
		return err
	}
	return value("", 0)
}
