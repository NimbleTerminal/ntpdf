// Copyright (c) 2026 Neomantra Corp
// SPDX-License-Identifier: MIT

package conformance

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"strings"

	"nimbleterminal.dev/ntpdf/native"
	"nimbleterminal.dev/ntpdf/native/displaylist"
	"nimbleterminal.dev/ntpdf/native/doc"
	"nimbleterminal.dev/ntpdf/render"
)

// PDFiumOracleVersion identifies the reference expectation schema version used
// for committed golden expectations (conformance/expected/) and local disk
// cache keys (conformance/.cache/).
const PDFiumOracleVersion = "pdfium-8111-v4"

// StandardDPIs are the fixed resolutions rendered for every page in the harness.
var StandardDPIs = []int{72, 150}

// TextBox is a character or run bounding box reported by the reference oracle in PDF page points.
type TextBox struct {
	Text string           `json:"text"`
	Rect displaylist.Rect `json:"rect"`
}

// OraclePage holds reference outputs for a single 1-indexed page.
type OraclePage struct {
	PageNum   int                 `json:"page_num"`
	PageInfo  doc.PageInfo        `json:"page_info"`
	Text      string              `json:"text"`
	TextBoxes []TextBox           `json:"text_boxes,omitempty"`
	Rasters   map[int]*image.RGBA `json:"-"` // Keyed by DPI (72, 150)
}

// OracleDoc holds the complete reference output for a PDF file.
type OracleDoc struct {
	PDFiumVersion string        `json:"pdfium_version"`
	OpenError     string        `json:"open_error,omitempty"` // Non-empty when reference reader rejects or needs a password
	PasswordReq   bool          `json:"password_required,omitempty"`
	Structure     doc.Structure `json:"structure"`
	Pages         []OraclePage  `json:"pages,omitempty"`
}

// Oracle loads pre-recorded golden reference expectations from ExpectedDir
// (committed for micro + regress fixtures and oracle_override entries) and
// CacheDir (for optional out-of-tree public corpora) in 100% pure Go with zero
// external C++/WASM dependencies.
type Oracle struct {
	CacheDir    string // Directory for cached oracle results (e.g. conformance/.cache)
	ExpectedDir string // Directory for committed golden expectations (e.g. conformance/expected)
	CacheOnly   bool   // Retained for CLI flag compatibility; Oracle is always pure-Go golden/cache-backed
}

func (o *Oracle) cachePrefix(fileSHA256 string) string {
	h := sha256.Sum256([]byte(strings.ToLower(fileSHA256) + "|" + PDFiumOracleVersion + "|bg=ffffff|dpis=72,150"))
	hexKey := hex.EncodeToString(h[:16])
	return filepath.Join(o.CacheDir, hexKey[:2], hexKey)
}

// Evaluate loads the OracleDoc (including 72 & 150 DPI RGBA rasters) for entry
// from ExpectedDir first, then CacheDir.
func (o *Oracle) Evaluate(_ context.Context, entry CorpusEntry, _ []byte) (*OracleDoc, error) {
	if o.ExpectedDir != "" {
		expectedPrefix := filepath.Join(o.ExpectedDir, filepath.FromSlash(entry.ID), "oracle")
		if od, ok, err := loadCachedOracle(expectedPrefix, StandardDPIs); err != nil {
			return nil, fmt.Errorf("expected %s: %w", entry.ID, err)
		} else if ok {
			return od, nil
		}
	}

	if o.CacheDir != "" {
		prefix := o.cachePrefix(entry.SHA256)
		if od, ok, err := loadCachedOracle(prefix, StandardDPIs); err != nil {
			return nil, fmt.Errorf("cache %s: %w", entry.ID, err)
		} else if ok {
			return od, nil
		}
	}

	return nil, fmt.Errorf("no golden expectation in %q or cache entry in %q for %s (%s)",
		o.ExpectedDir, o.CacheDir, entry.ID, entry.SHA256)
}

// LookupReferenceRaster checks committed ExpectedDir and local CacheDir for a
// pre-recorded reference PNG of data at (pageNum, dpi). Returns ("", nil) when
// no cached raster exists for that file/DPI.
func LookupReferenceRaster(repoRoot string, data []byte, pageNum, dpi int) (string, *image.RGBA) {
	sum := sha256.Sum256(data)
	hexSHA := hex.EncodeToString(sum[:])

	if m, err := LoadManifest(filepath.Join(repoRoot, "conformance", "corpus.toml")); err == nil {
		for _, e := range m.Entries {
			if strings.EqualFold(e.SHA256, hexSHA) {
				expPNG := filepath.Join(repoRoot, "conformance", "expected", filepath.FromSlash(e.ID),
					fmt.Sprintf("oracle-p%d-%ddpi.png", pageNum, dpi))
				if img := readPNGOverWhite(expPNG); img != nil {
					return "Expected (" + e.ID + ")", img
				}
			}
		}
	}

	o := &Oracle{CacheDir: filepath.Join(repoRoot, "conformance", ".cache")}
	cachePNG := fmt.Sprintf("%s-p%d-%ddpi.png", o.cachePrefix(hexSHA), pageNum, dpi)
	if img := readPNGOverWhite(cachePNG); img != nil {
		return "Cached Oracle", img
	}
	return "", nil
}

func readPNGOverWhite(path string) *image.RGBA {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	img, err := png.Decode(bytes.NewReader(raw))
	if err != nil {
		return nil
	}
	return render.CompositeOverBackground(img, color.RGBA{R: 255, G: 255, B: 255, A: 255})
}

// RenderSingleDPI renders a single 1-indexed page at an arbitrary DPI via the
// pure-Go native renderer (used by `ntpdf-conform calibrate` to measure
// subpixel anti-aliasing self-perturbation).
func RenderSingleDPI(ctx context.Context, name string, data []byte, pageNum, dpi int) (*image.RGBA, error) {
	nr, err := render.OpenNative(name, data, native.DefaultProfile())
	if err != nil {
		return nil, err
	}
	defer nr.Close()
	res, err := nr.RenderPage(ctx, pageNum, render.Options{
		DPI:        dpi,
		Background: color.RGBA{R: 255, G: 255, B: 255, A: 255},
	})
	if err != nil {
		return nil, err
	}
	return res.Image, nil
}

func loadCachedOracle(prefix string, dpis []int) (*OracleDoc, bool, error) {
	metaBytes, err := os.ReadFile(prefix + ".json")
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, false, nil
		}
		return nil, false, err
	}
	var od OracleDoc
	if err := json.Unmarshal(metaBytes, &od); err != nil {
		return nil, false, err
	}
	if od.OpenError != "" {
		return &od, true, nil
	}
	for i := range od.Pages {
		od.Pages[i].Rasters = make(map[int]*image.RGBA, len(dpis))
		for _, dpi := range dpis {
			pngPath := fmt.Sprintf("%s-p%d-%ddpi.png", prefix, od.Pages[i].PageNum, dpi)
			rawPNG, err := os.ReadFile(pngPath)
			if err != nil {
				if errors.Is(err, os.ErrNotExist) {
					return nil, false, nil
				}
				return nil, false, err
			}
			img, err := png.Decode(bytes.NewReader(rawPNG))
			if err != nil {
				return nil, false, err
			}
			od.Pages[i].Rasters[dpi] = render.CompositeOverBackground(img, color.RGBA{R: 255, G: 255, B: 255, A: 255})
		}
	}
	return &od, true, nil
}
