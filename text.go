// text.go: PDF loading, positioned text extraction, and the
// TextMode renderer that projects each text run onto a terminal cell grid.

package ntpdf

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
	"sync"
	"unicode"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/ledongthuc/pdf"
	"nimbleterminal.dev/ntpdf/internal/workerwire"
	"nimbleterminal.dev/ntpdf/pdfdoc"
)

// mediaBox is a page's coordinate rectangle in PDF points. Origin is the
// bottom-left of the page; Y increases upward (PDF convention). Defaults
// to US Letter (612×792 pts) when a page declares no MediaBox.
type mediaBox struct{ x0, y0, x1, y1 float64 }

func (b mediaBox) width() float64  { return b.x1 - b.x0 }
func (b mediaBox) height() float64 { return b.y1 - b.y0 }

// pdfPage caches everything renderTextPage needs to lay out a single
// page. runs is the positioned text content; imageCount drives the
// placeholder UI; media gives the bounds we project into.
type pdfPage struct {
	runs       []pdf.Text
	media      mediaBox
	imageCount int
	// width and height are the rasterized source pixel dimensions of
	// this page as last delivered by a Renderer (pageRenderedMsg) or
	// installed via SetPageImage. Zero values mean "not yet rendered".
	width  int
	height int
}

type pdfLazyPagesProvider interface {
	pdfLazyPages() *lazyDocPages
}

// lazyDocPages defers expensive per-page text and image-count extraction until
// a page is actually viewed in TextMode (or queried via TextView / PageImageCount).
// Shared by pointer across Bubble Tea value copies of Model and guarded by mu.
type lazyDocPages struct {
	mu        sync.Mutex
	doc       *pdfdoc.Document
	pages     []pdfPage
	extracted []bool
	remaining int
}

func (l *lazyDocPages) get(pageNum int) (pdfPage, bool) {
	if l == nil {
		return pdfPage{}, false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if pageNum < 1 || pageNum > len(l.pages) {
		return pdfPage{}, false
	}
	idx := pageNum - 1
	if !l.extracted[idx] {
		l.pages[idx] = extractPage(l.doc, pageNum)
		l.extracted[idx] = true
		l.remaining--
		if l.remaining <= 0 {
			l.doc = nil
		}
	}
	return l.pages[idx], true
}

func (l *lazyDocPages) isExtracted(pageNum int) bool {
	if l == nil {
		return true
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if pageNum < 1 || pageNum > len(l.extracted) {
		return false
	}
	return l.extracted[pageNum-1]
}

// pdfLoadedMsg is delivered when a SetPDF Cmd completes successfully.
// renderer is non-nil when the configured RendererFactory produced one
// for this load; the Model takes ownership of Closing it. rendererErr
// is non-nil when a local factory was configured but errored — TextMode is
// fully usable in that case, but ImageMode degrades and hosts can show
// the error to explain why.
type pdfLoadedMsg struct {
	path        string
	pages       []pdfPage
	lazyPages   *lazyDocPages
	renderer    Renderer
	rendererErr error
	gen         uint64
}

// pdfErrMsg is delivered when a SetPDF Cmd fails.
type pdfErrMsg struct {
	err error
	gen uint64
}

// loadPDFFromPathCmd reads the file at path (subject to MaxFileBytes)
// and runs the bytes-based loader against the resulting in-memory copy.
// Returns a Cmd suitable for the Bubble Tea program loop.
func loadPDFFromPathCmd(path string, gen uint64, loadGen *uint64, factory RendererFactory, limits Limits) tea.Cmd {
	return func() tea.Msg {
		if loadGen != nil && currentGen(loadGen) != gen {
			return pdfErrMsg{err: context.Canceled, gen: gen}
		}
		f, err := os.Open(path)
		if err != nil {
			return pdfErrMsg{err: fmt.Errorf("open %q: %w", path, err), gen: gen}
		}
		defer f.Close()
		if limits.MaxFileBytes > 0 {
			info, err := f.Stat()
			if err != nil {
				return pdfErrMsg{err: err, gen: gen}
			}
			if info.Size() > limits.MaxFileBytes {
				return pdfErrMsg{err: fmt.Errorf("PDF %q exceeds MaxFileBytes=%d", path, limits.MaxFileBytes), gen: gen}
			}
		}
		data, err := readPDFBytes(f, limits.MaxFileBytes)
		if err != nil {
			return pdfErrMsg{err: fmt.Errorf("read %q: %w", path, err), gen: gen}
		}
		if loadGen != nil && currentGen(loadGen) != gen {
			return pdfErrMsg{err: context.Canceled, gen: gen}
		}
		return finishTrackedLoad(runLoadFromBytes(path, data, gen, factory, limits), gen, loadGen)
	}
}

// Bound the read itself: stat alone cannot cap a file that grows while read.
func readPDFBytes(r io.Reader, limit int64) ([]byte, error) {
	if limit <= 0 {
		return io.ReadAll(r)
	}
	data, err := io.ReadAll(io.LimitReader(r, limit))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) == limit {
		var extra [1]byte
		n, err := io.ReadFull(r, extra[:])
		if n != 0 {
			return nil, fmt.Errorf("PDF exceeds MaxFileBytes=%d", limit)
		}
		if err != io.EOF {
			return nil, err
		}
	}
	return data, nil
}

// loadPDFFromBytesCmd loads an in-memory PDF without touching the disk.
// name is the display label carried into pdfLoadedMsg.path so the
// status bar can identify the document.
func loadPDFFromBytesCmd(name string, data []byte, gen uint64, loadGen *uint64, factory RendererFactory, limits Limits) tea.Cmd {
	return func() tea.Msg {
		if loadGen != nil && currentGen(loadGen) != gen {
			return pdfErrMsg{err: context.Canceled, gen: gen}
		}
		return finishTrackedLoad(runLoadFromBytes(name, data, gen, factory, limits), gen, loadGen)
	}
}

// finishTrackedLoad closes any newly opened Renderer immediately inside the
// background load goroutine when the generation was superseded while loading
// (by SetPDF, Close, Dispose, or Keep), so a worker subprocess is never leaked
// even if Model.Update is not called after disposal.
func finishTrackedLoad(msg tea.Msg, gen uint64, loadGen *uint64) tea.Msg {
	if loadGen != nil && currentGen(loadGen) != gen {
		if loaded, ok := msg.(pdfLoadedMsg); ok && loaded.renderer != nil {
			_ = loaded.renderer.Close()
			loaded.renderer = nil
			return loaded
		}
	}
	return msg
}

// runLoadFromBytes is the shared body of both loaders. Parses the PDF
// from bytes, runs per-page extraction (recover-wrapped — see
// extractPage), and asks the factory for a Renderer.
//
// limits.MaxFileBytes is checked against len(data) here as well so the
// SetPDFData path can't bypass it.
// limits.MaxPages caps the pdfPage slice allocation; an attacker
// claiming billions of pages can't OOM us before the first read.
// Local renderer-open failures do not fail the whole load — TextMode works
// fine; only ImageMode degrades. The factory's error rides through
// pdfLoadedMsg.rendererErr for hosts to surface. Confined worker failures fail
// the load, without any host parser fallback.
//
// The named-return defer catches panics from anywhere in the parser
// path (pdf.NewReader, NumPage, r.Page(i) — extractPage has its own
// per-page recover, but pre-page calls are unguarded otherwise) and
// turns them into pdfErrMsg so the load goroutine never crashes the
// program.
func runLoadFromBytes(name string, data []byte, gen uint64, factory RendererFactory, limits Limits) (msg tea.Msg) {
	var renderer Renderer
	defer func() {
		if _, ok := msg.(pdfLoadedMsg); !ok && renderer != nil {
			_ = renderer.Close()
		}
	}()
	defer func() {
		if r := recover(); r != nil {
			msg = pdfErrMsg{
				err: fmt.Errorf("panic loading %q: %v", name, r),
				gen: gen,
			}
		}
	}()

	if limits.MaxFileBytes > 0 && int64(len(data)) > limits.MaxFileBytes {
		return pdfErrMsg{
			err: fmt.Errorf("PDF %q is %d bytes, exceeds MaxFileBytes=%d",
				name, len(data), limits.MaxFileBytes),
			gen: gen,
		}
	}
	if len(data) == 0 {
		return pdfErrMsg{err: errors.New("empty pdf data"), gen: gen}
	}
	var rendererErr error
	if factory != nil {
		renderer, rendererErr = factory(name, data)
		var confined *confinedLoadError
		if errors.As(rendererErr, &confined) || workerwire.IsConfinedError(rendererErr) {
			return pdfErrMsg{err: rendererErr, gen: gen}
		}
	}
	// Worker metadata is required for confined loads: never reparse their PDF
	// bytes in the host, including when the worker fails to start or open.
	var pages []pdfPage
	var lazyPages *lazyDocPages
	if provider, ok := renderer.(pdfPagesProvider); ok {
		pages = provider.pdfPages()
	}
	if pages == nil {
		if wp, ok := renderer.(workerwire.PagesProvider); ok {
			pages = pagesFromWorkerMeta(wp.WorkerPages())
		}
	}
	if pages != nil {
		pages = clampWorkerPagesLimits(pages, limits)
		if limits.MaxPages > 0 && len(pages) > limits.MaxPages {
			return pdfErrMsg{
				err: fmt.Errorf("PDF %q has %d pages, exceeds MaxPages=%d", name, len(pages), limits.MaxPages),
				gen: gen,
			}
		}
	}
	if lp, ok := renderer.(pdfLazyPagesProvider); ok {
		lazyPages = lp.pdfLazyPages()
	}
	if pages == nil {
		var err error
		pages, lazyPages, err = openLazyDocumentPages(data, limits)
		if err != nil {
			return pdfErrMsg{err: fmt.Errorf("parse %q: %w", name, err), gen: gen}
		}
	}
	return pdfLoadedMsg{
		path:        name,
		pages:       pages,
		lazyPages:   lazyPages,
		renderer:    renderer,
		rendererErr: rendererErr,
		gen:         gen,
	}
}

// openLazyDocumentPages validates stream budgets and resolves page count and
// MediaBoxes up front while deferring per-page text/image extraction to lazyDocPages.
func openLazyDocumentPages(data []byte, limits Limits) ([]pdfPage, *lazyDocPages, error) {
	doc, err := pdfdoc.Open(data, pdfdoc.Limits{
		MaxFileBytes: limits.MaxFileBytes, MaxPages: limits.MaxPages,
		MaxStreamBytes: limits.MaxStreamBytes, MaxInflatedBytes: limits.MaxInflatedBytes,
		MaxImagePixels: int64(limits.MaxRenderPixels), MaxImageDraws: limits.MaxImagesPerPage,
	})
	if err != nil {
		return nil, nil, err
	}
	n := doc.NumPages()
	pages := make([]pdfPage, n)
	lazySlice := make([]pdfPage, n)
	for i := range pages {
		mb := defaultMediaBox()
		if box, ok, merr := doc.MediaBox(i + 1); merr == nil && ok {
			mb = mediaBox{x0: box.X0, y0: box.Y0, x1: box.X1, y1: box.Y1}
		}
		pages[i] = pdfPage{media: mb}
		lazySlice[i] = pdfPage{media: mb}
	}
	var retained *pdfdoc.Document
	if n > 0 {
		retained = doc
	}
	lp := &lazyDocPages{
		doc:       retained,
		pages:     lazySlice,
		extracted: make([]bool, n),
		remaining: n,
	}
	return pages, lp, nil
}

// extractDocumentPages runs eager all-pages extraction inside a confined PDF worker.
func extractDocumentPages(data []byte, limits Limits) ([]pdfPage, error) {
	doc, err := pdfdoc.Open(data, pdfdoc.Limits{
		MaxFileBytes: limits.MaxFileBytes, MaxPages: limits.MaxPages,
		MaxStreamBytes: limits.MaxStreamBytes, MaxInflatedBytes: limits.MaxInflatedBytes,
		MaxImagePixels: int64(limits.MaxRenderPixels), MaxImageDraws: limits.MaxImagesPerPage,
	})
	if err != nil {
		return nil, err
	}
	pages := make([]pdfPage, doc.NumPages())
	for i := range pages {
		pages[i] = extractPage(doc, i+1)
	}
	return pages, nil
}

// extractPage pulls MediaBox, positioned text runs, and image count from a
// single 1-indexed page via pdfdoc.Document. On per-page extraction failure it
// returns a zero-valued pdfPage with the default US Letter MediaBox so a
// single malformed page degrades to an empty placeholder rather than failing
// the whole document load.
func extractPage(doc *pdfdoc.Document, pageNum int) (out pdfPage) {
	out = pdfPage{media: defaultMediaBox()}
	defer func() {
		if recover() != nil {
			out = pdfPage{media: defaultMediaBox()}
		}
	}()
	if doc == nil {
		return out
	}
	if box, ok, err := doc.MediaBox(pageNum); err == nil && ok {
		out.media = mediaBox{x0: box.X0, y0: box.Y0, x1: box.X1, y1: box.Y1}
	}
	runs, err := doc.PageTextRuns(pageNum)
	if err != nil {
		return pdfPage{media: defaultMediaBox()}
	}
	out.runs = runs
	if imgs := doc.PageImages(pageNum); imgs > 0 {
		out.imageCount = imgs
	}
	return out
}

func defaultMediaBox() mediaBox { return mediaBox{0, 0, 612, 792} }

// TextView renders the current page's spatial text projection and image
// placeholders into a (cols × rows) cell rectangle without changing the
// Model's active Mode or Picture placement.
func (m Model) TextView(cols, rows int) string {
	m.cols, m.rows = cols, rows
	if len(m.docPages) == 0 {
		if m.path != "" {
			return m.style.Status.Render(fmt.Sprintf("Loading %s…", SanitizeForTerminal(m.path)))
		}
		return m.style.Status.Render("No document loaded")
	}
	return m.renderTextPage()
}

// PagePointSize returns the MediaBox dimensions in PDF points (1/72 inch) of
// the 1-indexed page n. ok is false when n is out of range or no document is
// loaded.
func (m Model) PagePointSize(n int) (wPts, hPts float64, ok bool) {
	if n < 1 || n > len(m.docPages) {
		return 0, 0, false
	}
	mb := m.docPages[n-1].media
	return mb.width(), mb.height(), true
}

// PageImageCount returns the number of embedded /Subtype /Image XObjects
// detected on the 1-indexed page n, or 0 when out of range.
func (m Model) PageImageCount(n int) int {
	if n < 1 || n > len(m.docPages) {
		return 0
	}
	if m.lazyPages != nil {
		if lp, ok := m.lazyPages.get(n); ok {
			return lp.imageCount
		}
	}
	return m.docPages[n-1].imageCount
}

// renderTextPage projects the current page's positioned text runs onto a
// (cols × rows) cell grid, preserving the document's spatial layout.
// Each run's leading character is placed at its projected (col, row);
// remaining characters advance one cell per rune.
//
// Collisions (multiple runs landing on the same cell) follow last-write-
// wins, matching the painter's-algorithm ordering of the PDF content
// stream. Out-of-bounds runs (or characters that overflow the right
// edge) are clipped.
//
// Image placeholders are appended below the grid as a styled bullet list
// — they don't share the PDF's coordinate space cleanly, and stacking
// them inline would collide with text runs.
func (m Model) renderTextPage() string {
	if m.page <= 0 || m.page > len(m.docPages) {
		return m.style.Status.Render("(empty)")
	}
	pg := m.docPages[m.page-1]
	if m.lazyPages != nil {
		if lp, ok := m.lazyPages.get(m.page); ok {
			pg.runs = lp.runs
			pg.imageCount = lp.imageCount
			pg.media = lp.media
		}
	}

	cols, rows := m.cols, m.rows
	if cols <= 0 {
		cols = 80
	}

	// Render the placeholder block first so we know its actual height —
	// each bordered placeholder is 3 lines (top border, content, bottom
	// border), so a fixed "1 row per image" reservation truncates the
	// block. Measuring after rendering keeps grid + placeholders sized
	// to the available cell rectangle regardless of placeholder style.
	var placeholderBlock string
	phHeight := 0
	if pg.imageCount > 0 {
		placeholders := make([]string, 0, pg.imageCount)
		for i := 1; i <= pg.imageCount; i++ {
			placeholders = append(placeholders, m.style.Placeholder.Render(
				fmt.Sprintf("🖼  image %d (press 'm' to rasterize)", i),
			))
		}
		placeholderBlock = lipgloss.JoinVertical(lipgloss.Left, placeholders...)
		phHeight = strings.Count(placeholderBlock, "\n") + 1
	}

	gridRows := max(1, rows-phHeight)
	grid := layoutRuns(pg.runs, pg.media, cols, gridRows)
	body := joinGrid(grid)

	rendered := m.style.Text.Render(body)
	if placeholderBlock != "" {
		rendered = lipgloss.JoinVertical(lipgloss.Left, rendered, placeholderBlock)
	}
	// Final safety clamp: if the host's cell-rect is so short that even
	// one grid row plus the placeholder overflows, clip rather than
	// letting the over-tall output corrupt the parent layout.
	if m.rows > 0 {
		rendered = lipgloss.NewStyle().MaxHeight(m.rows).Render(rendered)
	}
	return rendered
}

// layoutRuns projects positioned text runs onto a (cols × rows) rune
// grid. Pure function for testability — exposed un-exported to keep the
// rendering layer separable from the lipgloss styling pass.
//
// ledongthuc/pdf typically emits one run per glyph (with X, Y, W, and
// FontSize), so naive per-run placement scatters the letters of a word
// across multiple cells. We bucket runs by projected row, sort each
// bucket left-to-right, and pack runs whose PDF-space X gap is below a
// font-relative threshold contiguously — collapsing per-glyph runs back
// into readable words while preserving the original inter-word and
// inter-column whitespace.
func layoutRuns(runs []pdf.Text, mb mediaBox, cols, rows int) [][]rune {
	grid := make([][]rune, rows)
	for i := range grid {
		grid[i] = make([]rune, cols)
		for j := range grid[i] {
			grid[i][j] = ' '
		}
	}
	if cols <= 0 || rows <= 0 || mb.width() <= 0 || mb.height() <= 0 || len(runs) == 0 {
		return grid
	}

	type placedRun struct {
		col    int
		endX   float64 // PDF-space right edge: X + W
		startX float64 // PDF-space left edge: X
		emSize float64 // font size in points, drives the "is this a word break" threshold
		text   string
	}

	// Bucket by projected row. Within a bucket the order is whatever
	// order the PDF content stream emitted the runs; we re-sort by X
	// below, since content-stream order isn't guaranteed to be left-to-
	// right (think bidi, columns, or overprint).
	byRow := make(map[int][]placedRun, rows)
	for _, t := range runs {
		col := int((t.X-mb.x0)/mb.width()*float64(cols-1) + 0.5)
		row := int((mb.y1-t.Y)/mb.height()*float64(rows-1) + 0.5)
		if row < 0 || row >= rows {
			continue
		}
		byRow[row] = append(byRow[row], placedRun{
			col:    col,
			startX: t.X,
			endX:   t.X + t.W,
			emSize: t.FontSize,
			text:   t.S,
		})
	}

	for row, items := range byRow {
		sort.Slice(items, func(i, j int) bool { return items[i].startX < items[j].startX })

		cursor := 0
		for i, it := range items {
			// Gap policy: pack contiguously when the PDF-space gap to the
			// previous run is below 20 % of an em (heuristic — tight
			// enough that same-word glyphs always pack, loose enough that
			// most word-space gaps register as breaks). Larger gaps fall
			// back to honoring the projected column to preserve table /
			// multi-column layout.
			placeAt := it.col
			if i > 0 {
				prev := items[i-1]
				gap := it.startX - prev.endX
				if gap < prev.emSize*0.2 {
					placeAt = cursor
				} else if placeAt <= cursor {
					// Ensure at least one space between distinct words
					// when projection rounded them onto the same column.
					placeAt = cursor + 1
				}
			} else if placeAt < 0 {
				placeAt = 0
			}

			c := placeAt
			for _, r := range it.text {
				if c >= cols {
					break
				}
				// Sanitize per-rune at placement time: any non-printable
				// rune (control, format/bidi, surrogate, non-character)
				// is silently skipped so a malicious PDF can't reposition
				// the cursor or run Trojan-Source bidi tricks inside the
				// grid.
				if c >= 0 && unicode.IsPrint(r) {
					grid[row][c] = r
				}
				c++
			}
			cursor = c
		}
	}
	return grid
}

// joinGrid converts the rune grid to a string. Trailing spaces per row
// are preserved — they keep the cell rectangle's geometry stable so
// lipgloss border / Width operations don't reflow the layout.
func joinGrid(grid [][]rune) string {
	var b strings.Builder
	for i, row := range grid {
		if i > 0 {
			b.WriteByte('\n')
		}
		b.WriteString(string(row))
	}
	return b.String()
}
