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
	"sync"
	"time"

	"github.com/klippa-app/go-pdfium"
	"github.com/klippa-app/go-pdfium/enums"
	"github.com/klippa-app/go-pdfium/references"
	"github.com/klippa-app/go-pdfium/requests"
	"github.com/klippa-app/go-pdfium/webassembly"
	"github.com/tetratelabs/wazero"
	"github.com/tetratelabs/wazero/api"
	"github.com/tetratelabs/wazero/experimental"

	"nimbleterminal.dev/ntpdf"
	"nimbleterminal.dev/ntpdf/native/displaylist"
	"nimbleterminal.dev/ntpdf/native/doc"
	"nimbleterminal.dev/ntpdf/render"
)

// PDFiumOracleVersion identifies the exact PDFium WASM engine + oracle schema
// version used for disk-cache keys.
const PDFiumOracleVersion = "pdfium-8111-v4"

// StandardDPIs are the fixed resolutions rendered for every page in the harness.
var StandardDPIs = []int{72, 150}

// TextBox is a character or run bounding box reported by the oracle in PDF page points.
type TextBox struct {
	Text string           `json:"text"`
	Rect displaylist.Rect `json:"rect"`
}

// OraclePage holds cached oracle outputs for a single 1-indexed page.
type OraclePage struct {
	PageNum   int                 `json:"page_num"`
	PageInfo  doc.PageInfo        `json:"page_info"`
	Text      string              `json:"text"`
	TextBoxes []TextBox           `json:"text_boxes,omitempty"`
	Rasters   map[int]*image.RGBA `json:"-"` // Keyed by DPI (72, 150)
}

// OracleDoc holds the complete oracle reference output for a PDF file.
type OracleDoc struct {
	PDFiumVersion string       `json:"pdfium_version"`
	OpenError     string       `json:"open_error,omitempty"` // Non-empty when PDFium itself rejects or needs a password
	PasswordReq   bool         `json:"password_required,omitempty"`
	Structure     doc.Structure `json:"structure"`
	Pages         []OraclePage `json:"pages,omitempty"`
}

var (
	oraclePoolOnce sync.Once
	oraclePool     pdfium.Pool
	oraclePoolErr  error
)

func getOraclePool() (pdfium.Pool, error) {
	oraclePoolOnce.Do(func() {
		oraclePool, oraclePoolErr = webassembly.Init(webassembly.Config{
			MinIdle:  1,
			MaxIdle:  2,
			MaxTotal: 4,
			FSConfig: wazero.NewFSConfig(),
			RuntimeConfig: wazero.NewRuntimeConfig().
				WithCoreFeatures(api.CoreFeaturesV2 | experimental.CoreFeaturesExceptionHandling).
				WithCloseOnContextDone(true),
		})
	})
	return oraclePool, oraclePoolErr
}

// Oracle manages PDFium reference evaluation and deterministic disk caching.
type Oracle struct {
	CacheDir    string // Directory for cached oracle results (e.g. conformance/.cache)
	ExpectedDir string // Directory for oracle_override expected overrides (e.g. conformance/expected)
	CacheOnly   bool   // When true, fail on cache miss rather than invoking PDFium (for PDFium-free CI)
}

func (o *Oracle) cachePrefix(fileSHA256 string) string {
	h := sha256.Sum256([]byte(strings.ToLower(fileSHA256) + "|" + PDFiumOracleVersion + "|bg=ffffff|dpis=72,150"))
	hexKey := hex.EncodeToString(h[:16])
	return filepath.Join(o.CacheDir, hexKey[:2], hexKey)
}

// Evaluate returns the OracleDoc (including 72 & 150 DPI RGBA rasters) for entry,
// loading from the disk cache (or ExpectedDir when entry.OracleOverride is set)
// and populating the cache on misses.
func (o *Oracle) Evaluate(ctx context.Context, entry CorpusEntry, data []byte) (*OracleDoc, error) {
	if entry.OracleOverride && o.ExpectedDir != "" {
		overrideDir := filepath.Join(o.ExpectedDir, filepath.FromSlash(entry.ID))
		if od, ok, err := loadCachedOracle(filepath.Join(overrideDir, "oracle"), StandardDPIs); err != nil {
			return nil, fmt.Errorf("oracle_override %s: %w", entry.ID, err)
		} else if ok {
			return od, nil
		}
	}

	var prefix string
	if o.CacheDir != "" {
		prefix = o.cachePrefix(entry.SHA256)
		if od, ok, err := loadCachedOracle(prefix, StandardDPIs); err == nil && ok {
			return od, nil
		}
	}
	if o.CacheOnly {
		return nil, fmt.Errorf("oracle cache miss for %s (%s) with CacheOnly=true", entry.ID, entry.SHA256)
	}

	od, err := evaluatePDFium(ctx, entry.ID, data, StandardDPIs)
	if err != nil {
		return nil, err
	}
	if prefix != "" {
		_ = saveCachedOracle(prefix, od, StandardDPIs)
	}
	return od, nil
}

// RenderSingleDPI renders a single 1-indexed page at an arbitrary DPI via PDFium
// (used by `ntpdf-conform show` and `calibrate`).
func RenderSingleDPI(ctx context.Context, name string, data []byte, pageNum, dpi int) (*image.RGBA, error) {
	bg := color.RGBA{R: 255, G: 255, B: 255, A: 255}
	hasVisualAnnots := bytes.Contains(data, []byte("/Annots")) ||
		bytes.Contains(data, []byte("/AcroForm")) ||
		bytes.Contains(data, []byte("/ObjStm"))

	if !hasVisualAnnots {
		// Try ntpdf's public DefaultRendererFactoryWithLimits first ("the same API users call").
		factory := ntpdf.DefaultRendererFactoryWithLimits(ntpdf.Limits{MaxRenderDPI: -1, MaxRenderPixels: -1})
		if factory != nil {
			if r, err := factory(name, data); err == nil && r != nil {
				defer r.Close()
				img, rerr := ntpdf.RenderPageContext(ctx, r, pageNum, dpi)
				if rerr == nil {
					return render.CompositeOverBackground(img, bg), nil
				}
			}
		}
	}

	// Direct go-pdfium WASM call (with FPDF_RENDER_FLAG_ANNOT + RenderForm when
	// visible annotations or AcroForm widgets are present, or when ntpdf's
	// preflight declines encrypted, LZW, or broken-xref files).
	pool, err := getOraclePool()
	if err != nil {
		return nil, err
	}
	inst, err := pool.GetInstance(30 * time.Second)
	if err != nil {
		return nil, err
	}
	defer inst.Close()

	docResp, err := inst.OpenDocument(&requests.OpenDocument{File: &data})
	if err != nil {
		return nil, err
	}
	defer inst.FPDF_CloseDocument(&requests.FPDF_CloseDocument{Document: docResp.Document})

	var flags enums.FPDF_RENDER_FLAG
	if hasVisualAnnots {
		flags = enums.FPDF_RENDER_FLAG_ANNOT
	}
	resp, err := inst.RenderPageInDPI(&requests.RenderPageInDPI{
		Page: requests.Page{
			ByIndex: &requests.PageByIndex{
				Document: docResp.Document,
				Index:    pageNum - 1,
			},
		},
		DPI:         dpi,
		RenderFlags: flags,
		RenderForm:  hasVisualAnnots,
	})
	if err != nil {
		return nil, err
	}
	defer resp.Cleanup()
	if resp.Result.Image == nil {
		return nil, errors.New("pdfium returned nil image")
	}
	cp := *resp.Result.Image
	cp.Pix = append([]byte(nil), resp.Result.Image.Pix...)
	return render.CompositeOverBackground(&cp, bg), nil
}

func evaluatePDFium(ctx context.Context, name string, data []byte, dpis []int) (*OracleDoc, error) {
	pool, err := getOraclePool()
	if err != nil {
		return nil, fmt.Errorf("oracle pdfium pool: %w", err)
	}
	inst, err := pool.GetInstance(30 * time.Second)
	if err != nil {
		return nil, fmt.Errorf("oracle GetInstance: %w", err)
	}
	defer inst.Close()

	docResp, err := inst.OpenDocument(&requests.OpenDocument{File: &data})
	if err != nil {
		msg := err.Error()
		lc := strings.ToLower(msg)
		pw := strings.Contains(lc, "password")
		return &OracleDoc{
			PDFiumVersion: PDFiumOracleVersion,
			OpenError:     msg,
			PasswordReq:   pw,
		}, nil
	}
	docRef := docResp.Document
	defer inst.FPDF_CloseDocument(&requests.FPDF_CloseDocument{Document: docRef})

	// Also open ntpdf's public Renderer when preflight accepts the document so
	// pixel rendering exercises the exact user-facing API whenever applicable.
	var publicRenderer ntpdf.Renderer
	if factory := ntpdf.DefaultRendererFactoryWithLimits(ntpdf.Limits{MaxRenderDPI: -1, MaxRenderPixels: -1}); factory != nil {
		if r, rerr := factory(name, data); rerr == nil {
			publicRenderer = r
			defer publicRenderer.Close()
		}
	}

	cntResp, err := inst.FPDF_GetPageCount(&requests.FPDF_GetPageCount{Document: docRef})
	if err != nil {
		return nil, err
	}
	pageCount := cntResp.PageCount

	var info doc.Metadata
	metaTag := func(tag string) string {
		r, merr := inst.FPDF_GetMetaText(&requests.FPDF_GetMetaText{Document: docRef, Tag: tag})
		if merr != nil {
			return ""
		}
		return r.Value
	}
	info = doc.Metadata{
		Title:        metaTag("Title"),
		Author:       metaTag("Author"),
		Subject:      metaTag("Subject"),
		Keywords:     metaTag("Keywords"),
		Creator:      metaTag("Creator"),
		Producer:     metaTag("Producer"),
		CreationDate: metaTag("CreationDate"),
		ModDate:      metaTag("ModDate"),
	}

	outlines := extractPDFiumOutlines(inst, docRef, nil, 0)

	pages := make([]OraclePage, pageCount)
	structPages := make([]doc.PageInfo, pageCount)
	bg := color.RGBA{R: 255, G: 255, B: 255, A: 255}

	for idx := 0; idx < pageCount; idx++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		pageNum := idx + 1
		pgReq := requests.Page{
			ByIndex: &requests.PageByIndex{
				Document: docRef,
				Index:    idx,
			},
		}

		// Note: PDFium's FPDFPage_GetMediaBox and FPDFPage_GetCropBox inspect ONLY
		// the leaf /Page dictionary and fail when /MediaBox is inherited from /Pages,
		// whereas FPDF_GetPageBoundingBox resolves the full inherited MediaBox ∩ CropBox.
		bbox := displaylist.Rect{X0: 0, Y0: 0, X1: 612, Y1: 792}
		if bbResp, bberr := inst.FPDF_GetPageBoundingBox(&requests.FPDF_GetPageBoundingBox{Page: pgReq}); bberr == nil {
			r := displaylist.Rect{
				X0: float64(bbResp.Rect.Left),
				Y0: float64(bbResp.Rect.Bottom),
				X1: float64(bbResp.Rect.Right),
				Y1: float64(bbResp.Rect.Top),
			}.Normalize()
			if !r.Empty() {
				bbox = r
			}
		}

		var hasLeafMedia, hasLeafCrop bool
		mb := bbox
		if mbResp, merr := inst.FPDFPage_GetMediaBox(&requests.FPDFPage_GetMediaBox{Page: pgReq}); merr == nil {
			r := displaylist.Rect{
				X0: float64(mbResp.Left),
				Y0: float64(mbResp.Bottom),
				X1: float64(mbResp.Right),
				Y1: float64(mbResp.Top),
			}.Normalize()
			if !r.Empty() {
				mb = r
				hasLeafMedia = true
			}
		}

		cb := bbox
		if cbResp, cerr := inst.FPDFPage_GetCropBox(&requests.FPDFPage_GetCropBox{Page: pgReq}); cerr == nil {
			r := displaylist.Rect{
				X0: float64(cbResp.Left),
				Y0: float64(cbResp.Bottom),
				X1: float64(cbResp.Right),
				Y1: float64(cbResp.Top),
			}.Normalize()
			if !r.Empty() {
				hasLeafCrop = true
				if hasLeafMedia {
					if inter := mb.Intersect(r); !inter.Empty() {
						cb = inter
					}
				} else {
					cb = bbox
				}
			}
		}
		mediaUnset := !hasLeafMedia && hasLeafCrop

		rot := 0
		if rotResp, rerr := inst.FPDFPage_GetRotation(&requests.FPDFPage_GetRotation{Page: pgReq}); rerr == nil {
			switch rotResp.PageRotation {
			case enums.FPDF_PAGE_ROTATION_90_CW:
				rot = 90
			case enums.FPDF_PAGE_ROTATION_180_CW:
				rot = 180
			case enums.FPDF_PAGE_ROTATION_270_CW:
				rot = 270
			}
		}

		links := extractPDFiumLinks(inst, docRef, pgReq)
		pinfo := doc.PageInfo{
			PageNum:       pageNum,
			MediaBox:      mb,
			MediaBoxUnset: mediaUnset,
			CropBox:       cb,
			Rotation:      rot,
			Links:         links,
		}
		structPages[idx] = pinfo

		var pageText string
		if txtResp, terr := inst.GetPageText(&requests.GetPageText{Page: pgReq}); terr == nil {
			pageText = normalizeOracleText(txtResp.Text)
		}
		var textBoxes []TextBox
		if stResp, serr := inst.GetPageTextStructured(&requests.GetPageTextStructured{
			Page: pgReq,
			Mode: requests.GetPageTextStructuredModeRects,
		}); serr == nil {
			for _, rc := range stResp.Rects {
				if strings.TrimSpace(rc.Text) == "" {
					continue
				}
				textBoxes = append(textBoxes, TextBox{
					Text: normalizeOracleText(rc.Text),
					Rect: displaylist.Rect{
						X0: rc.PointPosition.Left,
						Y0: rc.PointPosition.Bottom,
						X1: rc.PointPosition.Right,
						Y1: rc.PointPosition.Top,
					}.Normalize(),
				})
			}
		}

		hasVisualAnnots := bytes.Contains(data, []byte("/Annots")) ||
			bytes.Contains(data, []byte("/AcroForm")) ||
			bytes.Contains(data, []byte("/ObjStm"))

		rasters := make(map[int]*image.RGBA, len(dpis))
		for _, dpi := range dpis {
			var rgba *image.RGBA
			if publicRenderer != nil && !hasVisualAnnots {
				if img, rerr := ntpdf.RenderPageContext(ctx, publicRenderer, pageNum, dpi); rerr == nil {
					rgba = render.CompositeOverBackground(img, bg)
				}
			}
			if rgba == nil {
				var flags enums.FPDF_RENDER_FLAG
				if hasVisualAnnots {
					flags = enums.FPDF_RENDER_FLAG_ANNOT
				}
				rResp, rerr := inst.RenderPageInDPI(&requests.RenderPageInDPI{
					Page:        pgReq,
					DPI:         dpi,
					RenderFlags: flags,
					RenderForm:  hasVisualAnnots,
				})
				if rerr != nil {
					return nil, fmt.Errorf("oracle RenderPageInDPI page %d @ %d: %w", pageNum, dpi, rerr)
				}
				if rResp.Result.Image == nil {
					rResp.Cleanup()
					return nil, fmt.Errorf("oracle RenderPageInDPI page %d @ %d: nil image", pageNum, dpi)
				}
				cp := *rResp.Result.Image
				cp.Pix = append([]byte(nil), rResp.Result.Image.Pix...)
				rResp.Cleanup()
				rgba = render.CompositeOverBackground(&cp, bg)
			}
			rasters[dpi] = rgba
		}

		pages[idx] = OraclePage{
			PageNum:   pageNum,
			PageInfo:  pinfo,
			Text:      pageText,
			TextBoxes: textBoxes,
			Rasters:   rasters,
		}
	}

	return &OracleDoc{
		PDFiumVersion: PDFiumOracleVersion,
		Structure: doc.Structure{
			PageCount: pageCount,
			Info:      info,
			Pages:     structPages,
			Outlines:  outlines,
		},
		Pages: pages,
	}, nil
}

func extractPDFiumOutlines(inst pdfium.Pdfium, docRef references.FPDF_DOCUMENT, parent *references.FPDF_BOOKMARK, depth int) []doc.OutlineItem {
	if depth > 32 {
		return nil
	}
	first, err := inst.FPDFBookmark_GetFirstChild(&requests.FPDFBookmark_GetFirstChild{
		Document: docRef,
		Bookmark: parent,
	})
	if err != nil || first.Bookmark == nil {
		return nil
	}
	var items []doc.OutlineItem
	seen := map[references.FPDF_BOOKMARK]bool{}
	cur := first.Bookmark
	for cur != nil && len(items) < 4096 {
		if seen[*cur] {
			break
		}
		seen[*cur] = true
		var title string
		if tResp, terr := inst.FPDFBookmark_GetTitle(&requests.FPDFBookmark_GetTitle{Bookmark: *cur}); terr == nil {
			title = tResp.Title
		}
		dest := resolveBookmarkDest(inst, docRef, *cur)
		children := extractPDFiumOutlines(inst, docRef, cur, depth+1)
		items = append(items, doc.OutlineItem{
			Title:    title,
			Dest:     dest,
			Children: children,
		})
		next, nerr := inst.FPDFBookmark_GetNextSibling(&requests.FPDFBookmark_GetNextSibling{
			Document: docRef,
			Bookmark: *cur,
		})
		if nerr != nil || next.Bookmark == nil {
			break
		}
		cur = next.Bookmark
	}
	return items
}

func resolveBookmarkDest(inst pdfium.Pdfium, docRef references.FPDF_DOCUMENT, bm references.FPDF_BOOKMARK) doc.Dest {
	if dResp, err := inst.FPDFBookmark_GetDest(&requests.FPDFBookmark_GetDest{Document: docRef, Bookmark: bm}); err == nil && dResp.Dest != nil {
		if idxResp, ierr := inst.FPDFDest_GetDestPageIndex(&requests.FPDFDest_GetDestPageIndex{Document: docRef, Dest: *dResp.Dest}); ierr == nil && idxResp.Index >= 0 {
			return doc.Dest{Kind: doc.DestPage, Page: idxResp.Index + 1}
		}
	}
	if aResp, err := inst.FPDFBookmark_GetAction(&requests.FPDFBookmark_GetAction{Bookmark: bm}); err == nil && aResp.Action != nil {
		return resolvePDFiumAction(inst, docRef, *aResp.Action)
	}
	return doc.Dest{Kind: doc.DestNone}
}

func extractPDFiumLinks(inst pdfium.Pdfium, docRef references.FPDF_DOCUMENT, pg requests.Page) []doc.Link {
	var links []doc.Link
	startPos := 0
	for len(links) < 2048 {
		enumResp, err := inst.FPDFLink_Enumerate(&requests.FPDFLink_Enumerate{
			Page:     pg,
			StartPos: startPos,
		})
		if err != nil || enumResp.Link == nil {
			break
		}
		lnk := *enumResp.Link
		var rect displaylist.Rect
		if rResp, rerr := inst.FPDFLink_GetAnnotRect(&requests.FPDFLink_GetAnnotRect{Link: lnk}); rerr == nil && rResp.Rect != nil {
			rect = displaylist.Rect{
				X0: float64(rResp.Rect.Left),
				Y0: float64(rResp.Rect.Bottom),
				X1: float64(rResp.Rect.Right),
				Y1: float64(rResp.Rect.Top),
			}.Normalize()
		}
		dest := doc.Dest{Kind: doc.DestNone}
		if dResp, derr := inst.FPDFLink_GetDest(&requests.FPDFLink_GetDest{Document: docRef, Link: lnk}); derr == nil && dResp.Dest != nil {
			if idxResp, ierr := inst.FPDFDest_GetDestPageIndex(&requests.FPDFDest_GetDestPageIndex{Document: docRef, Dest: *dResp.Dest}); ierr == nil && idxResp.Index >= 0 {
				dest = doc.Dest{Kind: doc.DestPage, Page: idxResp.Index + 1}
			}
		} else if aResp, aerr := inst.FPDFLink_GetAction(&requests.FPDFLink_GetAction{Link: lnk}); aerr == nil && aResp.Action != nil {
			dest = resolvePDFiumAction(inst, docRef, *aResp.Action)
		}
		links = append(links, doc.Link{Rect: rect, Dest: dest})
		if enumResp.NextStartPos == nil || *enumResp.NextStartPos <= startPos {
			break
		}
		startPos = *enumResp.NextStartPos
	}
	return links
}

func resolvePDFiumAction(inst pdfium.Pdfium, docRef references.FPDF_DOCUMENT, act references.FPDF_ACTION) doc.Dest {
	tResp, err := inst.FPDFAction_GetType(&requests.FPDFAction_GetType{Action: act})
	if err != nil {
		return doc.Dest{Kind: doc.DestNone}
	}
	switch tResp.Type {
	case enums.FPDF_ACTION_ACTION_GOTO:
		if dResp, derr := inst.FPDFAction_GetDest(&requests.FPDFAction_GetDest{Document: docRef, Action: act}); derr == nil && dResp.Dest != nil {
			if idxResp, ierr := inst.FPDFDest_GetDestPageIndex(&requests.FPDFDest_GetDestPageIndex{Document: docRef, Dest: *dResp.Dest}); ierr == nil && idxResp.Index >= 0 {
				return doc.Dest{Kind: doc.DestPage, Page: idxResp.Index + 1}
			}
		}
	case enums.FPDF_ACTION_ACTION_URI:
		if uResp, uerr := inst.FPDFAction_GetURIPath(&requests.FPDFAction_GetURIPath{Document: docRef, Action: act}); uerr == nil && uResp.URIPath != nil {
			return doc.Dest{Kind: doc.DestURI, URI: *uResp.URIPath}
		}
	}
	return doc.Dest{Kind: doc.DestNone}
}

func normalizeOracleText(s string) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	return strings.TrimSpace(s)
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
			od.Pages[i].Rasters[dpi] = render.CompositeOverBackground(img, color.RGBA{255, 255, 255, 255})
		}
	}
	return &od, true, nil
}

func saveCachedOracle(prefix string, od *OracleDoc, dpis []int) error {
	if err := os.MkdirAll(filepath.Dir(prefix), 0o755); err != nil {
		return err
	}
	for _, pg := range od.Pages {
		for _, dpi := range dpis {
			img := pg.Rasters[dpi]
			if img == nil {
				continue
			}
			var buf bytes.Buffer
			enc := png.Encoder{CompressionLevel: png.BestSpeed}
			if err := enc.Encode(&buf, img); err != nil {
				return err
			}
			pngPath := fmt.Sprintf("%s-p%d-%ddpi.png", prefix, pg.PageNum, dpi)
			if err := writeAtomic(pngPath, buf.Bytes()); err != nil {
				return err
			}
		}
	}
	metaBytes, err := json.MarshalIndent(od, "", "  ")
	if err != nil {
		return err
	}
	return writeAtomic(prefix+".json", metaBytes)
}

func writeAtomic(path string, data []byte) error {
	tmp := fmt.Sprintf("%s.tmp.%d", path, os.Getpid())
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
