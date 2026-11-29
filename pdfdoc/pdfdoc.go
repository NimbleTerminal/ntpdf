// Package pdfdoc provides a headless, resource-budgeted PDF reader backed by
// github.com/ledongthuc/pdf. It has no Bubble Tea or UI dependencies.
//
// Every Document is constructed via Open, which runs a strict, fail-closed
// lexical and stream-decoding preflight before handing the byte slice to
// pdf.NewReader:
//
//   - Input size and page count caps (MaxFileBytes, MaxPages).
//   - Declared stream lengths (including indirect integer lengths, rejecting
//     ambiguous or duplicate definitions) verified against endstream boundaries.
//   - Filter chains (FlateDecode, ASCII85Decode, ASCIIHexDecode,
//     RunLengthDecode, DCTDecode, CCITTFaxDecode, JPXDecode, JBIG2Decode)
//     decoded through per-stream (MaxStreamBytes) and whole-document
//     (MaxInflatedBytes) byte budgets, plus pixel caps (MaxImagePixels) for
//     image streams and PNG predictors.
//   - Cross-reference tables, cross-reference streams, and object streams
//     checked so that startxref, /Prev, /XRefStm, and object offsets cannot
//     point inside strings, comments, or unvalidated streams.
//   - Cooperative deadline checks (Timeout / Deadline) during preflight
//     lexing and stream inflation.
//   - Bounded page-tree Parent walks (MaxTreeWalk) for MediaBox inheritance
//     and bounded content-stream / Form XObject walks (MaxFormDepth,
//     MaxImageDraws) for image counting.
//   - Synchronous panic recovery around all downstream github.com/ledongthuc/pdf
//     calls so library panics on malformed structures return ordinary errors.
//
// What this package does NOT guard against:
//
// A Go library cannot preempt an uncooperative CPU loop or unbounded
// allocation inside github.com/ledongthuc/pdf once preflight succeeds and the
// downstream parser is running in the same OS process. Hosts that handle
// untrusted PDFs and require hard wall-clock termination should invoke Open
// and page extraction inside a separate, killable worker process with an OS
// timeout (as gloss does).
package pdfdoc

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/ledongthuc/pdf"
	"nimbleterminal.dev/ntpdf/native"
	"nimbleterminal.dev/ntpdf/native/content"
	"nimbleterminal.dev/ntpdf/native/cos"
	ndoc "nimbleterminal.dev/ntpdf/native/doc"
)

// Default resource caps applied by Open when the corresponding Limits field is zero.
const (
	DefaultMaxFileBytes     int64         = 256 << 20        // 256 MiB input file size
	DefaultMaxPages         int           = 10_000           // maximum pages per document
	DefaultMaxStreamBytes   int64         = 256 << 20        // 256 MiB per decoded stream
	DefaultMaxInflatedBytes int64         = 1 << 30          // 1 GiB across all decoded streams
	DefaultMaxImagePixels   int64         = 100_000_000      // 100 MP per encoded image stream or predictor row
	DefaultParseTimeout     time.Duration = 15 * time.Second // cooperative preflight deadline
	DefaultMaxTreeWalk      int           = 64               // maximum Parent hops in page tree
	DefaultMaxFormDepth     int           = 8                // maximum nested Form XObject depth
	DefaultMaxImageDraws    int           = 100_000          // maximum image draws counted per page
)

// Limits configures the resource caps enforced by Open and Document methods.
// Zero-valued fields use the package defaults above. Setting a numeric or
// duration field to a negative value disables that cap (use only with trusted
// input).
type Limits struct {
	// MaxFileBytes caps the input PDF byte length. Zero = DefaultMaxFileBytes (256 MiB).
	MaxFileBytes int64

	// MaxPages caps the number of pages a PDF may report. Zero = DefaultMaxPages (10,000).
	MaxPages int

	// MaxStreamBytes caps how many bytes a single PDF stream may inflate to
	// during preflight. Zero = DefaultMaxStreamBytes (256 MiB).
	MaxStreamBytes int64

	// MaxInflatedBytes caps the total bytes all PDF streams in a document may
	// inflate to during preflight. Zero = DefaultMaxInflatedBytes (1 GiB).
	MaxInflatedBytes int64

	// MaxImagePixels caps the pixel count (width * height) of DCTDecode and
	// CCITTFaxDecode image streams and predictor Columns.
	// Zero = DefaultMaxImagePixels (100,000,000).
	MaxImagePixels int64

	// Timeout bounds cooperative syntax and stream preflight decoding when
	// Deadline is zero. Zero = DefaultParseTimeout (15s).
	Timeout time.Duration

	// Deadline is an optional absolute deadline for cooperative preflight
	// checks. When non-zero, it takes precedence over Timeout.
	Deadline time.Time

	// MaxTreeWalk caps the number of Parent links followed up the page tree
	// when resolving a page's MediaBox. Zero = DefaultMaxTreeWalk (64).
	MaxTreeWalk int

	// MaxFormDepth caps nested Form XObject traversal depth when counting
	// page images. Zero = DefaultMaxFormDepth (8).
	MaxFormDepth int

	// MaxImageDraws caps the number of image draw operations counted on a
	// single page. Zero = DefaultMaxImageDraws (100,000).
	MaxImageDraws int
}

func (l *Limits) applyDefaults() {
	if l.MaxFileBytes == 0 {
		l.MaxFileBytes = DefaultMaxFileBytes
	}
	if l.MaxPages == 0 {
		l.MaxPages = DefaultMaxPages
	}
	if l.MaxStreamBytes == 0 {
		l.MaxStreamBytes = DefaultMaxStreamBytes
	}
	if l.MaxInflatedBytes == 0 {
		l.MaxInflatedBytes = DefaultMaxInflatedBytes
	}
	if l.MaxImagePixels == 0 {
		l.MaxImagePixels = DefaultMaxImagePixels
	}
	if l.Timeout == 0 && l.Deadline.IsZero() {
		l.Timeout = DefaultParseTimeout
	}
	if l.MaxTreeWalk == 0 {
		l.MaxTreeWalk = DefaultMaxTreeWalk
	}
	if l.MaxFormDepth == 0 {
		l.MaxFormDepth = DefaultMaxFormDepth
	}
	if l.MaxImageDraws == 0 {
		l.MaxImageDraws = DefaultMaxImageDraws
	}
}

func (l Limits) maxStreamBytes() int64 {
	if l.MaxStreamBytes < 0 {
		return math.MaxInt64
	}
	if l.MaxStreamBytes == 0 {
		return DefaultMaxStreamBytes
	}
	return l.MaxStreamBytes
}

func (l Limits) maxInflatedBytes() int64 {
	if l.MaxInflatedBytes < 0 {
		return math.MaxInt64
	}
	if l.MaxInflatedBytes == 0 {
		return DefaultMaxInflatedBytes
	}
	return l.MaxInflatedBytes
}

func (l Limits) maxImagePixels() int64 {
	if l.MaxImagePixels < 0 {
		return math.MaxInt64
	}
	if l.MaxImagePixels == 0 {
		return DefaultMaxImagePixels
	}
	return l.MaxImagePixels
}

func (l Limits) deadline() time.Time {
	if !l.Deadline.IsZero() {
		return l.Deadline
	}
	return l.opDeadline()
}

// opDeadline returns a fresh per-operation deadline for post-Open Document
// methods so an already-opened Document does not expire once its Open-time
// Limits.Deadline has passed.
func (l Limits) opDeadline() time.Time {
	if l.Timeout < 0 {
		return time.Now().Add(100 * 365 * 24 * time.Hour)
	}
	if l.Timeout == 0 {
		return time.Now().Add(DefaultParseTimeout)
	}
	return time.Now().Add(l.Timeout)
}

func (l Limits) maxTreeWalk() int {
	if l.MaxTreeWalk < 0 {
		return math.MaxInt
	}
	if l.MaxTreeWalk == 0 {
		return DefaultMaxTreeWalk
	}
	return l.MaxTreeWalk
}

func (l Limits) maxFormDepth() int {
	if l.MaxFormDepth < 0 {
		return math.MaxInt
	}
	if l.MaxFormDepth == 0 {
		return DefaultMaxFormDepth
	}
	return l.MaxFormDepth
}

func (l Limits) maxImageDraws() int {
	if l.MaxImageDraws < 0 {
		return math.MaxInt
	}
	if l.MaxImageDraws == 0 {
		return DefaultMaxImageDraws
	}
	return l.MaxImageDraws
}

// Box is a page rectangle in PDF points (1/72 inch).
type Box struct {
	X0, Y0, X1, Y1 float64
}

// Width returns the absolute width of the box in PDF points.
func (b Box) Width() float64 { return math.Abs(b.X1 - b.X0) }

// Height returns the absolute height of the box in PDF points.
func (b Box) Height() float64 { return math.Abs(b.Y1 - b.Y0) }

// Info holds document metadata read from the PDF trailer Info dictionary.
// CreationDate and ModDate are normalized via FormatDate.
type Info struct {
	Title        string
	Author       string
	Subject      string
	Keywords     string
	Creator      string
	Producer     string
	CreationDate string
	ModDate      string
}

// Document is a preflight-validated, open PDF reader. Construct via Open.
type Document struct {
	reader  *pdf.Reader
	data    []byte
	limits  Limits
	pages   int
	version string
	hasLZW  bool

	mu        sync.Mutex
	nativeDoc *ndoc.Document
}

// ValidateStreams runs the whole-document lexical, xref-boundary, and stream
// filter/inflation/pixel preflight against limits without invoking the
// downstream pdf.Reader (supporting Flate, LZW, ASCII85, ASCIIHex, RunLength,
// DCT, CCITT, JPX, and JBIG2 streams in bounded memory).
func ValidateStreams(data []byte, limits Limits) error {
	_, err := validateStreamsDetailed(data, limits)
	return err
}

func validateStreamsDetailed(data []byte, limits Limits) (bool, error) {
	limits.applyDefaults()
	if len(data) == 0 {
		return false, errors.New("empty pdf data")
	}
	if limits.MaxFileBytes > 0 && int64(len(data)) > limits.MaxFileBytes {
		return false, fmt.Errorf("PDF is %d bytes, exceeds MaxFileBytes=%d", len(data), limits.MaxFileBytes)
	}
	if !bytes.HasPrefix(data, []byte("%PDF-")) {
		return false, errors.New("missing %PDF- header at start of file")
	}
	return checkPDFStreamsDetailed(data, limits)
}

func nativeProfileForLimits(limits Limits) native.Profile {
	prof := native.DefaultProfile()
	timeout := limits.Timeout
	if timeout == 0 {
		timeout = DefaultParseTimeout
	}
	prof.Budget = native.Budget{
		MaxFileBytes:     limits.MaxFileBytes,
		MaxPages:         limits.MaxPages,
		MaxStreamBytes:   limits.MaxStreamBytes,
		MaxInflatedBytes: limits.MaxInflatedBytes,
		MaxImagePixels:   limits.MaxImagePixels,
		Timeout:          timeout,
	}.Effective()
	if limits.MaxFileBytes < 0 {
		prof.Budget.MaxFileBytes = -1
	}
	if limits.MaxPages < 0 {
		prof.Budget.MaxPages = -1
	}
	if limits.MaxStreamBytes < 0 {
		prof.Budget.MaxStreamBytes = -1
	}
	if limits.MaxInflatedBytes < 0 {
		prof.Budget.MaxInflatedBytes = -1
	}
	if limits.MaxImagePixels < 0 {
		prof.Budget.MaxImagePixels = -1
	}
	return prof
}

func openNativeDocumentWithDeadline(data []byte, limits Limits, dl time.Time) (*ndoc.Document, error) {
	prof := nativeProfileForLimits(limits)
	ctx, cancel := context.WithDeadline(context.Background(), dl)
	defer cancel()
	return ndoc.Open(ctx, data, prof)
}

// Open validates data against limits (input size, stream/filter/predictor
// inflation budgets, and cross-reference boundary checks), opens the PDF
// reader, and verifies the page count. The budget check is mandatory: there is
// no separate unvalidated constructor.
func Open(data []byte, limits Limits) (*Document, error) {
	limits.applyDefaults()
	openDL := limits.deadline()
	preflightLimits := limits
	preflightLimits.Deadline = openDL
	hasLZW, err := validateStreamsDetailed(data, preflightLimits)
	if err != nil {
		return nil, err
	}
	type openResult struct {
		reader *pdf.Reader
		pages  int
	}
	res, err := recoverParse("opening PDF", func() (openResult, error) {
		r, err := pdf.NewReader(bytes.NewReader(data), int64(len(data)))
		if err != nil {
			return openResult{}, err
		}
		return openResult{reader: r, pages: r.NumPage()}, nil
	})
	if err != nil {
		// Fall back to the pure-Go native reader when the downstream reader
		// cannot open a preflight-accepted document (e.g. LZW XRef/ObjStm).
		nd, nerr := openNativeDocumentWithDeadline(data, limits, openDL)
		if nerr != nil {
			return nil, err
		}
		pages := nd.Structure().PageCount
		if pages < 1 {
			return nil, errors.New("PDF reports zero pages")
		}
		if limits.MaxPages > 0 && pages > limits.MaxPages {
			return nil, fmt.Errorf("PDF page count %d exceeds MaxPages=%d (must be 1..%d)", pages, limits.MaxPages, limits.MaxPages)
		}
		return &Document{
			data:      data,
			limits:    limits,
			pages:     pages,
			version:   HeaderVersion(data),
			hasLZW:    hasLZW,
			nativeDoc: nd,
		}, nil
	}
	if res.pages < 1 {
		return nil, errors.New("PDF reports zero pages")
	}
	if limits.MaxPages > 0 && res.pages > limits.MaxPages {
		return nil, fmt.Errorf("PDF page count %d exceeds MaxPages=%d (must be 1..%d)", res.pages, limits.MaxPages, limits.MaxPages)
	}
	return &Document{
		reader:  res.reader,
		data:    data,
		limits:  limits,
		pages:   res.pages,
		version: HeaderVersion(data),
		hasLZW:  hasLZW,
	}, nil
}

func (d *Document) ensureNativeDoc() (*ndoc.Document, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.nativeDoc != nil {
		return d.nativeDoc, nil
	}
	if len(d.data) == 0 {
		return nil, errors.New("missing PDF source data")
	}
	nd, err := openNativeDocumentWithDeadline(d.data, d.limits, d.limits.opDeadline())
	if err != nil {
		return nil, err
	}
	d.nativeDoc = nd
	return nd, nil
}

func (d *Document) nativePageTextRuns(page int) ([]pdf.Text, error) {
	nd, err := d.ensureNativeDoc()
	if err != nil {
		return nil, err
	}
	prof := nativeProfileForLimits(d.limits)
	ctx, cancel := context.WithDeadline(context.Background(), d.limits.opDeadline())
	defer cancel()
	var runs []pdf.Text
	_, serr := content.StreamPageMetadata(ctx, nd, page, prof, 0, func(fontName string, fontSize, x, y, w float64, u string) error {
		runs = append(runs, pdf.Text{
			Font:     fontName,
			FontSize: fontSize,
			X:        x,
			Y:        y,
			W:        w,
			S:        u,
		})
		return nil
	})
	if serr != nil {
		return nil, serr
	}
	return runs, nil
}

func (d *Document) nativePageImages(page int) (int, error) {
	nd, err := d.ensureNativeDoc()
	if err != nil {
		return 0, err
	}
	prof := nativeProfileForLimits(d.limits)
	ctx, cancel := context.WithDeadline(context.Background(), d.limits.opDeadline())
	defer cancel()
	maxDraws := d.limits.maxImageDraws()
	maxFormDepth := -1
	if d.limits.MaxFormDepth >= 0 {
		maxFormDepth = d.limits.maxFormDepth()
	}
	return content.StreamPageMetadataWithFormDepth(ctx, nd, page, prof, maxDraws, maxFormDepth, nil)
}

func (d *Document) nativePageText(page int) (string, error) {
	runs, err := d.nativePageTextRuns(page)
	if err != nil {
		return "", err
	}
	var sb strings.Builder
	prevY := math.NaN()
	prevEndX := math.NaN()
	prevWasSpace := true
	prevWasNewline := true
	for _, r := range runs {
		if r.S == "" {
			continue
		}
		if !math.IsNaN(prevY) {
			if math.Abs(r.Y-prevY) > max(1.0, r.FontSize*0.5) {
				if !prevWasNewline {
					sb.WriteByte('\n')
					prevWasSpace = true
					prevWasNewline = true
				}
			} else if !prevWasSpace && !strings.HasPrefix(r.S, " ") && !math.IsNaN(prevEndX) && r.X-prevEndX > max(1.0, r.FontSize*0.25) {
				sb.WriteByte(' ')
			}
		}
		sb.WriteString(r.S)
		lastRune := ' '
		for _, ch := range r.S {
			lastRune = ch
		}
		prevWasSpace = unicode.IsSpace(lastRune)
		prevWasNewline = lastRune == '\n' || lastRune == '\r'
		prevY = r.Y
		prevEndX = r.X + r.W
	}
	return sb.String(), nil
}

func (d *Document) nativeInfo() Info {
	nd, err := d.ensureNativeDoc()
	if err != nil {
		return Info{}
	}
	md := nd.Structure().Info
	return Info{
		Title:        md.Title,
		Author:       md.Author,
		Subject:      md.Subject,
		Keywords:     md.Keywords,
		Creator:      md.Creator,
		Producer:     md.Producer,
		CreationDate: FormatDate(md.CreationDate),
		ModDate:      FormatDate(md.ModDate),
	}
}

func (d *Document) nativeMediaBox(page int) (Box, bool, error) {
	nd, err := d.ensureNativeDoc()
	if err != nil {
		return Box{}, false, err
	}
	pageDict, _, pageObjID, ok := nd.PageDict(page)
	if !ok {
		return Box{}, false, nil
	}
	ctx, cancel := context.WithDeadline(context.Background(), d.limits.opDeadline())
	defer cancel()
	cf := nd.COS()
	maxWalk := d.limits.maxTreeWalk()
	visited := make(map[int]bool)
	if pageObjID > 0 {
		visited[pageObjID] = true
	}
	cur := pageDict
	for depth := 0; depth < maxWalk; depth++ {
		if mbVal, hasMB := cur.Get("MediaBox"); hasMB {
			rv, rerr := cf.Resolve(ctx, mbVal)
			if rerr != nil {
				return Box{}, false, rerr
			}
			arr, isArr := rv.(cos.Array)
			if isArr && len(arr) == 4 {
				var coords [4]float64
				allNums := true
				for i := 0; i < 4; i++ {
					elem, eerr := cf.Resolve(ctx, arr[i])
					if eerr != nil {
						return Box{}, false, eerr
					}
					fv, fok := cos.AsFloat(elem)
					if !fok {
						allNums = false
						break
					}
					coords[i] = fv
				}
				if !allNums {
					return Box{}, false, nil
				}
				x0, y0, x1, y1 := coords[0], coords[1], coords[2], coords[3]
				w, h := math.Abs(x1-x0), math.Abs(y1-y0)
				valid := w > 0 && h > 0 &&
					!math.IsNaN(w) && !math.IsNaN(h) && !math.IsInf(w, 0) && !math.IsInf(h, 0) &&
					!math.IsNaN(x0) && !math.IsNaN(y0) && !math.IsNaN(x1) && !math.IsNaN(y1) &&
					!math.IsInf(x0, 0) && !math.IsInf(y0, 0) && !math.IsInf(x1, 0) && !math.IsInf(y1, 0)
				if !valid {
					return Box{}, false, nil
				}
				return Box{X0: x0, Y0: y0, X1: x1, Y1: y1}, true, nil
			}
		}
		pVal, hasParent := cur.Get("Parent")
		if !hasParent {
			break
		}
		if ref, isRef := pVal.(cos.Ref); isRef {
			if visited[ref.Obj] {
				break
			}
			visited[ref.Obj] = true
		}
		pv, perr := cf.Resolve(ctx, pVal)
		if perr != nil {
			return Box{}, false, perr
		}
		pDict, isDict := pv.(cos.Dict)
		if !isDict {
			break
		}
		cur = pDict
	}
	return Box{}, false, nil
}

// NumPages returns the number of pages in the document (1..MaxPages).
func (d *Document) NumPages() int {
	return d.pages
}

// Version returns the PDF header version (for example, "1.6"), or "" if the
// header did not declare one.
func (d *Document) Version() string {
	return d.version
}

// Info reads the trailer Info dictionary strings. Malformed trailers or Info
// dictionaries recover cleanly and return whatever fields were readable.
func (d *Document) Info() Info {
	if d.reader == nil {
		return d.nativeInfo()
	}
	out, err := recoverParse("reading PDF Info dictionary", func() (Info, error) {
		info := d.reader.Trailer().Key("Info")
		text := func(key string) string {
			v := info.Key(key)
			if v.Kind() != pdf.String {
				return ""
			}
			return cos.DecodePDFText([]byte(v.RawString()))
		}
		return Info{
			Title:        text("Title"),
			Author:       text("Author"),
			Subject:      text("Subject"),
			Keywords:     text("Keywords"),
			Creator:      text("Creator"),
			Producer:     text("Producer"),
			CreationDate: FormatDate(text("CreationDate")),
			ModDate:      FormatDate(text("ModDate")),
		}, nil
	})
	if err != nil {
		return d.nativeInfo()
	}
	if out == (Info{}) && d.hasLZW {
		if ni := d.nativeInfo(); ni != (Info{}) {
			return ni
		}
	}
	return out
}

// MediaBox walks the page tree up to Limits.MaxTreeWalk levels to find the
// 1-indexed page's inherited MediaBox in PDF points. ok is false if no valid,
// finite, positive-area MediaBox is found.
func (d *Document) MediaBox(page int) (Box, bool, error) {
	if page < 1 || page > d.pages {
		return Box{}, false, nil
	}
	if d.reader == nil {
		return d.nativeMediaBox(page)
	}
	maxWalk := d.limits.maxTreeWalk()
	type boxResult struct {
		box Box
		ok  bool
	}
	res, err := recoverParse("reading PDF MediaBox", func() (boxResult, error) {
		for node, depth := d.reader.Page(page).V, 0; !node.IsNull() && depth < maxWalk; node, depth = node.Key("Parent"), depth+1 {
			box := node.Key("MediaBox")
			if box.Len() != 4 {
				continue
			}
			x0, y0 := box.Index(0).Float64(), box.Index(1).Float64()
			x1, y1 := box.Index(2).Float64(), box.Index(3).Float64()
			w, h := math.Abs(x1-x0), math.Abs(y1-y0)
			valid := w > 0 && h > 0 &&
				!math.IsNaN(w) && !math.IsNaN(h) && !math.IsInf(w, 0) && !math.IsInf(h, 0) &&
				!math.IsNaN(x0) && !math.IsNaN(y0) && !math.IsNaN(x1) && !math.IsNaN(y1) &&
				!math.IsInf(x0, 0) && !math.IsInf(y0, 0) && !math.IsInf(x1, 0) && !math.IsInf(y1, 0)
			if !valid {
				return boxResult{}, nil
			}
			return boxResult{box: Box{X0: x0, Y0: y0, X1: x1, Y1: y1}, ok: true}, nil
		}
		return boxResult{}, nil
	})
	if err != nil {
		return d.nativeMediaBox(page)
	}
	if !res.ok && d.hasLZW {
		if nb, nok, nerr := d.nativeMediaBox(page); nerr == nil && nok {
			return nb, true, nil
		}
	}
	return res.box, res.ok, nil
}

// PageSize returns the 1-indexed page's MediaBox width and height in PDF
// points (1/72 inch). ok is false when the page declares no valid MediaBox.
func (d *Document) PageSize(page int) (widthPt, heightPt float64, ok bool, err error) {
	box, ok, err := d.MediaBox(page)
	if !ok || err != nil {
		return 0, 0, false, err
	}
	return box.Width(), box.Height(), true, nil
}

func (d *Document) pageDrawsForm(page int) bool {
	if d.reader == nil || page < 1 || page > d.pages {
		return false
	}
	const maxOps = 2_000_000
	found, err := recoverParse("checking PDF page Form XObjects", func() (bool, error) {
		p := d.reader.Page(page)
		if p.V.IsNull() {
			return false, nil
		}
		xobjects := p.Resources().Key("XObject")
		if xobjects.IsNull() {
			return false, nil
		}
		hasForm := false
		ops := 0
		pdf.Interpret(p.V.Key("Contents"), func(stk *pdf.Stack, op string) {
			var operand pdf.Value
			for stk.Len() > 0 {
				operand = stk.Pop()
			}
			ops++
			if hasForm || ops > maxOps {
				return
			}
			if op == "Do" && xobjects.Key(operand.Name()).Key("Subtype").Name() == "Form" {
				hasForm = true
			}
		})
		return hasForm, nil
	})
	return err == nil && found
}

// PageText extracts the plain text of the 1-indexed page.
func (d *Document) PageText(page int) (string, error) {
	if page < 1 || page > d.pages {
		return "", fmt.Errorf("PDF page %d out of range 1..%d", page, d.pages)
	}
	if d.reader == nil || d.hasLZW {
		return d.nativePageText(page)
	}
	triedNative := false
	if d.pageDrawsForm(page) {
		triedNative = true
		if ntxt, nerr := d.nativePageText(page); nerr == nil {
			return ntxt, nil
		}
	}
	txt, err := recoverParse("reading PDF page text", func() (string, error) {
		return d.reader.Page(page).GetPlainText(nil)
	})
	if !triedNative && (err != nil || txt == "") {
		if ntxt, nerr := d.nativePageText(page); nerr == nil {
			if ntxt != "" || err != nil {
				return ntxt, nil
			}
		}
	}
	return txt, err
}

// PageTextRuns extracts the positioned text runs of the 1-indexed page for
// spatial terminal layout.
func (d *Document) PageTextRuns(page int) ([]pdf.Text, error) {
	if page < 1 || page > d.pages {
		return nil, fmt.Errorf("PDF page %d out of range 1..%d", page, d.pages)
	}
	if d.reader == nil || d.hasLZW {
		return d.nativePageTextRuns(page)
	}
	triedNative := false
	if d.pageDrawsForm(page) {
		triedNative = true
		if nruns, nerr := d.nativePageTextRuns(page); nerr == nil {
			return nruns, nil
		}
	}
	runs, err := recoverParse("reading PDF page text runs", func() ([]pdf.Text, error) {
		p := d.reader.Page(page)
		if p.V.IsNull() {
			return nil, nil
		}
		return p.Content().Text, nil
	})
	if !triedNative && (err != nil || len(runs) == 0) {
		if nruns, nerr := d.nativePageTextRuns(page); nerr == nil {
			if len(nruns) > 0 || err != nil {
				return nruns, nil
			}
		}
	}
	return runs, err
}

// PageImages counts the images a 1-indexed page draws: image XObjects painted
// with Do, those inside Form XObjects up to Limits.MaxFormDepth, and inline BI
// images, capped at Limits.MaxImageDraws. An image drawn twice counts twice;
// an image only listed in Resources without being drawn does not count.
// Returns -1 when the content stream could not be interpreted.
func (d *Document) PageImages(page int) int {
	if page < 1 || page > d.pages {
		return 0
	}
	if d.reader == nil || d.hasLZW {
		imgs, err := d.nativePageImages(page)
		if err != nil {
			return -1
		}
		return imgs
	}
	maxFormDepth := d.limits.maxFormDepth()
	maxImageDraws := d.limits.maxImageDraws()
	n, err := recoverParse("counting the PDF's images", func() (int, error) {
		p := d.reader.Page(page)
		if p.V.IsNull() {
			return 0, nil
		}
		count := 0
		forms := 0
		ops := 0
		const maxFormWalks = 256
		maxOps := max(1024, min(maxImageDraws, 100_000)*16)
		var walk func(content, resources pdf.Value, depth int)
		walk = func(content, resources pdf.Value, depth int) {
			if content.IsNull() || depth > maxFormDepth || count >= maxImageDraws || ops >= maxOps {
				return
			}
			pdf.Interpret(content, func(stk *pdf.Stack, op string) {
				var operand pdf.Value
				for stk.Len() > 0 {
					operand = stk.Pop() // Do takes one; the last popped is the first pushed.
				}
				ops++
				if count >= maxImageDraws || ops > maxOps {
					return
				}
				switch op {
				case "BI":
					count++
				case "Do":
					x := resources.Key("XObject").Key(operand.Name())
					switch x.Key("Subtype").Name() {
					case "Image":
						count++
					case "Form":
						if forms >= maxFormWalks {
							return
						}
						forms++
						inner := x.Key("Resources")
						if inner.IsNull() {
							inner = resources
						}
						walk(x, inner, depth+1)
					}
				}
			})
		}
		walk(p.V.Key("Contents"), p.Resources(), 0)
		return count, nil
	})
	if err != nil {
		return -1
	}
	return n
}

// HeaderVersion extracts the PDF version string from the "%PDF-x.y" header
// within the first 1 KiB of data, or returns "" if absent.
func HeaderVersion(data []byte) string {
	head := bytes.TrimSpace(data[:min(len(data), 1024)])
	if !bytes.HasPrefix(head, []byte("%PDF-")) {
		return ""
	}
	version := string(head[5:min(len(head), 16)])
	if i := strings.IndexFunc(version, func(r rune) bool { return r != '.' && !unicode.IsDigit(r) }); i >= 0 {
		version = version[:i]
	}
	return version
}

// FormatDate formats a PDF date string such as "D:20260304050607+02'00'", of
// which only the year is required, into a human-readable timestamp.
// Unrecognized strings are returned unchanged.
func FormatDate(s string) string {
	s = strings.TrimPrefix(strings.TrimSpace(s), "D:")
	digits := strings.IndexFunc(s, func(r rune) bool { return r < '0' || r > '9' })
	if digits < 0 {
		digits = len(s)
	}
	if digits < 4 {
		return s
	}
	zone := strings.NewReplacer("'", ":").Replace(strings.TrimSuffix(s[digits:], "'"))
	s = s[:min(digits, 14)]
	out := s[:4]
	for i, sep := range []string{"-", "-", " ", ":", ":"} {
		if len(s) < 6+2*i {
			return out
		}
		out += sep + s[4+2*i : 6+2*i]
	}
	switch {
	case strings.HasPrefix(zone, "Z"):
		out += " UTC"
	case len(zone) == 6:
		out += " " + zone
	}
	return out
}

// recoverParse turns library panics into errors synchronously so a timeout or
// caller return never leaves a background goroutine running.
func recoverParse[T any](what string, work func() (T, error)) (value T, err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("%s: %v", what, r)
		}
	}()
	return work()
}
