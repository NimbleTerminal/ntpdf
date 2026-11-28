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
	"fmt"
	"io"
	"math"
	"strings"
	"unicode/utf8"

	"github.com/ledongthuc/pdf"
	"nimbleterminal.dev/ntpdf/native/displaylist"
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

// Encoder incrementally validates, marshals, and budgets per-page metadata as
// each page is collected so a confined worker never retains unbounded text runs
// or serialized metadata across pages before failing a document-wide budget.
type Encoder struct {
	limits    Limits
	maxPages  int
	totalRuns int
	totalSize int
	pages     []json.RawMessage
}

// NewEncoder constructs a streaming page-metadata encoder bounded by pageCount and limits.
func NewEncoder(pageCount int, limits Limits) (*Encoder, error) {
	maxPages := MaxPages
	if limits.MaxPages > 0 {
		maxPages = min(maxPages, limits.MaxPages)
	}
	if pageCount < 1 || pageCount > maxPages {
		return nil, errors.New("PDF page metadata budget exceeded")
	}
	return &Encoder{
		limits:   limits,
		maxPages: maxPages,
		pages:    make([]json.RawMessage, 0, min(pageCount, 256)),
	}, nil
}

// RemainingRuns returns how many text runs remain in the document-wide MaxRuns budget.
func (e *Encoder) RemainingRuns() int {
	return max(0, MaxRuns-e.totalRuns)
}

// PageEncoder streams a single page's JSON metadata incrementally, validating
// and charging each run's serialized byte cost before appending it so a single
// text-heavy page cannot allocate an unbounded buffer prior to budget rejection.
type PageEncoder struct {
	enc    *Encoder
	buf    bytes.Buffer
	hasRun bool
	images int
	closed bool
}

// BeginPage validates page box and image counts and begins streaming a page into e.
func (e *Encoder) BeginPage(box [4]float64, images int) (*PageEncoder, error) {
	if len(e.pages) >= e.maxPages {
		return nil, errors.New("PDF page metadata budget exceeded")
	}
	for _, v := range box {
		if !boundedCoordinate(v) {
			return nil, errors.New("invalid PDF page box")
		}
	}
	if box[2] <= box[0] || box[3] <= box[1] {
		return nil, errors.New("invalid PDF page dimensions")
	}
	maxImages := MaxImagesPerPage
	if e.limits.MaxImagesPerPage > 0 {
		maxImages = min(maxImages, e.limits.MaxImagesPerPage)
	}
	if images < 0 || images > maxImages {
		return nil, errors.New("invalid PDF image count")
	}

	boxRaw, err := json.Marshal(box)
	if err != nil {
		return nil, err
	}
	pe := &PageEncoder{
		enc:    e,
		images: images,
	}
	headerLen := len(`{"box":`) + len(boxRaw) + len(`,"runs":[`)
	if e.totalSize+headerLen > MaxMetadataBytes-64 {
		return nil, errors.New("PDF metadata byte budget exceeded")
	}
	e.totalSize += headerLen
	pe.buf.Grow(headerLen + 32)
	pe.buf.WriteString(`{"box":`)
	pe.buf.Write(boxRaw)
	pe.buf.WriteString(`,"runs":[`)
	return pe, nil
}

// AddRun validates, marshals, and charges a single pdf.Text run before growing
// the page buffer.
func (pe *PageEncoder) AddRun(r pdf.Text) error {
	if pe.closed {
		return errors.New("PDF page encoder already closed")
	}
	if pe.enc.totalRuns >= MaxRuns {
		return errors.New("PDF text run budget exceeded")
	}
	if !boundedCoordinate(r.X) || !boundedCoordinate(r.Y) || !boundedCoordinate(r.W) || !boundedCoordinate(r.FontSize) ||
		len(r.Font) > 4096 || len(r.S) > 64<<10 || !utf8.ValidString(r.Font) || !utf8.ValidString(r.S) {
		return errors.New("invalid PDF text run")
	}
	// Pre-check lower bound on JSON length before marshaling r.
	minBytes := len(r.Font) + len(r.S) + 24
	if pe.enc.totalSize+minBytes > MaxMetadataBytes-64 {
		return errors.New("PDF metadata byte budget exceeded")
	}
	rawRun, err := json.Marshal(r)
	if err != nil {
		return err
	}
	added := len(rawRun)
	if pe.hasRun {
		added++
	}
	if pe.enc.totalSize+added > MaxMetadataBytes-64 {
		return errors.New("PDF metadata byte budget exceeded")
	}
	pe.enc.totalRuns++
	pe.enc.totalSize += added
	if pe.hasRun {
		pe.buf.WriteByte(',')
	}
	pe.buf.Write(rawRun)
	pe.hasRun = true
	return nil
}

// Finish closes the runs array, writes the images count, and commits the page to Encoder.
func (pe *PageEncoder) Finish() error {
	if pe.closed {
		return errors.New("PDF page encoder already closed")
	}
	pe.closed = true
	footer := fmt.Sprintf(`],"images":%d}`, pe.images)
	added := len(footer) + 1 // +1 for comma separator in outer pages array
	if pe.enc.totalSize+added > MaxMetadataBytes-64 {
		return errors.New("PDF metadata byte budget exceeded")
	}
	pe.enc.totalSize += added
	pe.buf.WriteString(footer)
	pe.enc.pages = append(pe.enc.pages, append(json.RawMessage(nil), pe.buf.Bytes()...))
	return nil
}

// AddPage validates and streams page run-by-run against remaining run and byte budgets.
func (e *Encoder) AddPage(page PageMeta) error {
	pe, err := e.BeginPage(page.Box, page.Images)
	if err != nil {
		return err
	}
	for _, r := range page.Runs {
		if err := pe.AddRun(r); err != nil {
			return err
		}
	}
	return pe.Finish()
}

// StreamDisplayListPageMeta streams positioned Unicode text runs and drawn
// image counts from dl directly into enc run-by-run without allocating a
// per-page []pdf.Text slice.
func StreamDisplayListPageMeta(dl displaylist.Page, box [4]float64, imageCap int, enc *Encoder) error {
	limitImgs := MaxImagesPerPage
	if imageCap > 0 && imageCap < limitImgs {
		limitImgs = imageCap
	}
	imgs := countDisplayListImages(dl.Items, limitImgs)
	pe, err := enc.BeginPage(box, imgs)
	if err != nil {
		return err
	}
	var walkRuns func(items []displaylist.Item) error
	walkRuns = func(items []displaylist.Item) error {
		for _, it := range items {
			isAnnot := len(it.Source.XObjectStack) > 0 && strings.HasPrefix(it.Source.XObjectStack[0], "Annot:")
			switch it.Kind {
			case displaylist.ItemGlyphRun:
				if isAnnot || it.Glyphs == nil {
					continue
				}
				em := max(1.0, it.Glyphs.FontSize)
				fontName := it.Glyphs.Font.BaseFont
				for _, g := range it.Glyphs.Glyphs {
					if g.Unicode == "" {
						continue
					}
					w := g.Advance.X
					if w < 0 {
						w = math.Hypot(g.Advance.X, g.Advance.Y)
					}
					if err := pe.AddRun(pdf.Text{
						Font:     fontName,
						FontSize: em,
						X:        g.Origin.X,
						Y:        g.Origin.Y,
						W:        w,
						S:        g.Unicode,
					}); err != nil {
						return err
					}
				}
			case displaylist.ItemGroup:
				if it.Group != nil {
					if err := walkRuns(it.Group.Items); err != nil {
						return err
					}
				}
			}
		}
		return nil
	}
	if err := walkRuns(dl.Items); err != nil {
		return err
	}
	return pe.Finish()
}

func countDisplayListImages(items []displaylist.Item, limit int) int {
	imgs := 0
	var walk func(sub []displaylist.Item)
	walk = func(sub []displaylist.Item) {
		for _, it := range sub {
			if imgs >= limit {
				return
			}
			isAnnot := len(it.Source.XObjectStack) > 0 && strings.HasPrefix(it.Source.XObjectStack[0], "Annot:")
			switch it.Kind {
			case displaylist.ItemImage:
				if !isAnnot {
					imgs++
				}
			case displaylist.ItemGroup:
				if it.Group != nil {
					walk(it.Group.Items)
				}
			}
		}
	}
	walk(items)
	return imgs
}

// Bytes finalizes the encoded metadata envelope.
func (e *Encoder) Bytes() ([]byte, error) {
	if len(e.pages) < 1 || len(e.pages) > e.maxPages {
		return nil, errors.New("PDF page metadata budget exceeded")
	}
	return json.Marshal(metadataEnvelope{
		Version: MetadataVersion,
		Pages:   e.pages,
	})
}

// EncodePages validates and serializes per-page metadata inside a confined worker.
func EncodePages(pages []PageMeta, limits Limits) ([]byte, error) {
	enc, err := NewEncoder(len(pages), limits)
	if err != nil {
		return nil, err
	}
	for _, page := range pages {
		if err := enc.AddPage(page); err != nil {
			return nil, err
		}
	}
	return enc.Bytes()
}

// ExtractDisplayListMeta extracts positioned Unicode text runs and drawn image
// counts from a native displaylist.Page while enforcing maxRuns incrementally.
// Type 3 glyph subprograms (g.Type3Ops) are intentionally not traversed because
// they paint glyph appearance rather than logical document characters or images.
func ExtractDisplayListMeta(dl displaylist.Page, maxRuns int) ([]pdf.Text, int, error) {
	var runs []pdf.Text
	imgs := 0
	var walk func(items []displaylist.Item) error
	walk = func(items []displaylist.Item) error {
		for _, it := range items {
			isAnnot := len(it.Source.XObjectStack) > 0 && strings.HasPrefix(it.Source.XObjectStack[0], "Annot:")
			switch it.Kind {
			case displaylist.ItemImage:
				if !isAnnot && imgs < MaxImagesPerPage {
					imgs++
				}
			case displaylist.ItemGlyphRun:
				if isAnnot || it.Glyphs == nil {
					continue
				}
				em := max(1.0, it.Glyphs.FontSize)
				fontName := it.Glyphs.Font.BaseFont
				for _, g := range it.Glyphs.Glyphs {
					if g.Unicode == "" {
						continue
					}
					if len(runs) >= maxRuns {
						return errors.New("PDF text run budget exceeded")
					}
					w := g.Advance.X
					if w < 0 {
						w = math.Hypot(g.Advance.X, g.Advance.Y)
					}
					runs = append(runs, pdf.Text{
						Font:     fontName,
						FontSize: em,
						X:        g.Origin.X,
						Y:        g.Origin.Y,
						W:        w,
						S:        g.Unicode,
					})
				}
			case displaylist.ItemGroup:
				if it.Group != nil {
					if err := walk(it.Group.Items); err != nil {
						return err
					}
				}
			}
		}
		return nil
	}
	if err := walk(dl.Items); err != nil {
		return nil, 0, err
	}
	return runs, imgs, nil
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
