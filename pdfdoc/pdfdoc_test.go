package pdfdoc

import (
	"bytes"
	"compress/lzw"
	"compress/zlib"
	"context"
	"crypto/md5"
	"crypto/rc4"
	"encoding/ascii85"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"nimbleterminal.dev/ntpdf/native"
	"nimbleterminal.dev/ntpdf/native/filter"
)

func budgetStream(filter string, raw []byte) []byte {
	return []byte(fmt.Sprintf("<< /Length %d %s >>\nstream\n%s\nendstream\n", len(raw), filter, raw))
}

func deflateForTest(t *testing.T, data []byte) []byte {
	t.Helper()
	var b bytes.Buffer
	w := zlib.NewWriter(&b)
	if _, err := w.Write(data); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func ascii85ForTest(data []byte) []byte {
	var b bytes.Buffer
	w := ascii85.NewEncoder(&b)
	_, _ = w.Write(data)
	_ = w.Close()
	b.WriteString("~>")
	return b.Bytes()
}

func smallPDFBudget(data []byte) error {
	b := &pdfStreamBudget{
		maxStream: 1024,
		maxTotal:  4096,
		maxPixels: DefaultMaxImagePixels,
		until:     time.Now().Add(time.Second),
		integers:  map[pdfRef]int64{},
	}
	return b.scan(data, 0)
}

// pdfFile writes objects 1..n and a cross-reference table for them.
func pdfFile(version string, trailer string, objects ...string) []byte {
	var b bytes.Buffer
	fmt.Fprintf(&b, "%%PDF-%s\n", version)
	offsets := make([]int, len(objects))
	for i, body := range objects {
		offsets[i] = b.Len()
		fmt.Fprintf(&b, "%d 0 obj\n%s\nendobj\n", i+1, body)
	}
	xref := b.Len()
	fmt.Fprintf(&b, "xref\n0 %d\n0000000000 65535 f \n", len(objects)+1)
	for _, off := range offsets {
		fmt.Fprintf(&b, "%010d 00000 n \n", off)
	}
	fmt.Fprintf(&b, "trailer\n<< /Size %d /Root 1 0 R %s >>\nstartxref\n%d\n%%%%EOF\n", len(objects)+1, trailer, xref)
	return b.Bytes()
}

// samplePDF is a self-contained two-page PDF fixture.
func samplePDF() []byte {
	objects := []string{
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [3 0 R 4 0 R] /Count 2 >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 72 72] /Resources << >> /Contents 5 0 R >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 72 72] /Resources << >> /Contents 6 0 R >>",
	}
	for _, c := range []string{"1 0 0", "0 0 1"} {
		stream := c + " rg 0 0 72 72 re f\n"
		objects = append(objects, fmt.Sprintf("<< /Length %d >>\nstream\n%sendstream", len(stream), stream))
	}
	return pdfFile("1.4", "", objects...)
}

// blankPDF is a one-page PDF with nothing drawn on it.
func blankPDF() []byte {
	return pdfFile("1.4", "",
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 200 200] >>",
	)
}

// pagesPDF is a PDF whose pages draw what contents say, with Helvetica as /F1,
// a one-pixel image as /Im1, and a form that draws it twice as /Fm1.
func pagesPDF(contents ...string) []byte {
	var b bytes.Buffer
	var offsets []int
	object := func(body string) {
		offsets = append(offsets, b.Len())
		fmt.Fprintf(&b, "%d 0 obj\n%s\nendobj\n", len(offsets), body)
	}
	b.WriteString("%PDF-1.4\n")
	kids := make([]string, len(contents))
	for i := range contents {
		kids[i] = fmt.Sprintf("%d 0 R", 6+2*i)
	}
	object("<< /Type /Catalog /Pages 2 0 R >>")
	object(fmt.Sprintf("<< /Type /Pages /Kids [%s] /Count %d >>", strings.Join(kids, " "), len(contents)))
	object("<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>")
	object("<< /Type /XObject /Subtype /Image /Width 1 /Height 1 /ColorSpace /DeviceGray /BitsPerComponent 8 /Length 1 >>\nstream\n\x80\nendstream")
	form := "q /Im1 Do Q q /Im1 Do Q"
	object(fmt.Sprintf("<< /Type /XObject /Subtype /Form /BBox [0 0 1 1] /Resources << /XObject << /Im1 4 0 R >> >> /Length %d >>\nstream\n%s\nendstream", len(form), form))
	for i, c := range contents {
		object(fmt.Sprintf("<< /Type /Page /Parent 2 0 R /MediaBox [0 0 200 200] /Resources << /Font << /F1 3 0 R >> /XObject << /Im1 4 0 R /Fm1 5 0 R >> >> /Contents %d 0 R >>", 7+2*i))
		object(fmt.Sprintf("<< /Length %d >>\nstream\n%s\nendstream", len(c), c))
	}
	start := b.Len()
	fmt.Fprintf(&b, "xref\n0 %d\n0000000000 65535 f \n", len(offsets)+1)
	for _, o := range offsets {
		fmt.Fprintf(&b, "%010d 00000 n \n", o)
	}
	fmt.Fprintf(&b, "trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", len(offsets)+1, start)
	return b.Bytes()
}

func TestPDFStreamFilterBudgets(t *testing.T) {
	for _, size := range []int{100, 1024, 1025, 8192} {
		raw := bytes.Repeat([]byte(" "), size)
		compressed := deflateForTest(t, raw)
		for _, tc := range []struct {
			name, filter string
			data         []byte
		}{
			{"plain", "", raw},
			{"flate", "/Filter /FlateDecode", compressed},
			{"ascii85-flate", "/Filter [/ASCII85Decode /FlateDecode]", ascii85ForTest(compressed)},
			{"escaped names", "/Filter [/ASCII85Decode /Fl#61teDecode]", ascii85ForTest(compressed)},
		} {
			t.Run(fmt.Sprintf("%s/%d", tc.name, size), func(t *testing.T) {
				err := smallPDFBudget(budgetStream(tc.filter, tc.data))
				if (err != nil) != (size > 1024) {
					t.Fatalf("size %d: %v", size, err)
				}
			})
		}
	}
}

func TestPDFStreamBoundaries(t *testing.T) {
	// Literal stream markers in data and strings cannot truncate the check.
	payload := []byte(strings.Repeat("endstream ", 150))
	if err := smallPDFBudget(budgetStream("", payload)); err == nil {
		t.Fatal("embedded endstream bypassed length")
	}
	if err := smallPDFBudget([]byte("(stream\nignored endstream)\n")); err != nil {
		t.Fatal(err)
	}
	indirect := strings.Replace(string(budgetStream("", []byte("abc"))), "/Length 3", "/Length 9 0 R", 1) + "\n9 0 obj\n3\nendobj\n"
	if err := checkPDFStreams([]byte(indirect), Limits{}); err != nil {
		t.Fatal(err)
	}
	if err := checkPDFStreams([]byte(indirect+"9 0 obj\n400\nendobj\n"), Limits{}); err == nil {
		t.Fatal("ambiguous indirect length accepted")
	}
	for _, bad := range []string{
		"<< /Length 100 >>\nstream\na\nendstream",
		"<< /Length 1 /Filter 9 0 R >>\nstream\na\nendstream",
		"<< /Length 1 /Filter /Unknown >>\nstream\na\nendstream",
		"<< /Length 1 /Filter (FlateDecode) >>\nstream\na\nendstream",
		"<< /Length 1 /Filter <466c6174654465636f6465> >>\nstream\na\nendstream",
		"<< /Length 1 /Length 2 >>\nstream\na\nendstream",
		"xref\n0 999999999\n",
		"<< /Type /XRef /Size 999999999 >>",
	} {
		if err := checkPDFStreams([]byte(bad), Limits{}); err == nil {
			t.Fatalf("accepted %q", bad)
		}
	}
}

func TestPDFPredictorAndTotalBudget(t *testing.T) {
	compressed := deflateForTest(t, []byte("small"))
	for _, params := range []string{"/DecodeParms << /Predictor 12 /Columns 2147483647 >>", "/DecodeParms [<< /Columns -1 >>]", "/DecodeParms 9 0 R"} {
		if err := checkPDFStreams(budgetStream("/Filter /FlateDecode "+params, compressed), Limits{}); err == nil {
			t.Fatal("unsafe predictor accepted")
		}
	}
	data := bytes.Repeat(budgetStream("", bytes.Repeat([]byte("x"), 1000)), 5)
	if err := smallPDFBudget(data); err == nil {
		t.Fatal("aggregate decoded budget bypassed")
	}

	// Final filter output must be charged once against MaxInflatedBytes, not twice.
	raw512 := bytes.Repeat([]byte("A"), 512)
	flate512 := deflateForTest(t, raw512)
	single512PDF := pdfFile("1.4", "",
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 72 72] /Contents 4 0 R >>",
		fmt.Sprintf("<< /Filter /FlateDecode /Length %d >>\nstream\n%s\nendstream", len(flate512), flate512),
	)
	if _, err := Open(single512PDF, Limits{MaxStreamBytes: 1024, MaxInflatedBytes: 768}); err != nil {
		t.Fatalf("512-byte Flate stream rejected under MaxInflatedBytes=768: %v", err)
	}
	a85Flate512 := ascii85ForTest(flate512)
	chained512PDF := pdfFile("1.4", "",
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 72 72] /Contents 4 0 R >>",
		fmt.Sprintf("<< /Filter [/ASCII85Decode /FlateDecode] /Length %d >>\nstream\n%s\nendstream", len(a85Flate512), a85Flate512),
	)
	if _, err := Open(chained512PDF, Limits{MaxStreamBytes: 1024, MaxInflatedBytes: 768}); err != nil {
		t.Fatalf("chained ASCII85+Flate 512-byte stream rejected under MaxInflatedBytes=768: %v", err)
	}
	two512PDF := pdfFile("1.4", "",
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [3 0 R 4 0 R] /Count 2 >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 72 72] /Contents 5 0 R >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 72 72] /Contents 6 0 R >>",
		fmt.Sprintf("<< /Filter /FlateDecode /Length %d >>\nstream\n%s\nendstream", len(flate512), flate512),
		fmt.Sprintf("<< /Filter /FlateDecode /Length %d >>\nstream\n%s\nendstream", len(flate512), flate512),
	)
	if _, err := Open(two512PDF, Limits{MaxStreamBytes: 1024, MaxInflatedBytes: 768}); err == nil {
		t.Fatal("two 512-byte Flate streams accepted under MaxInflatedBytes=768")
	}

	// Bounded LZWDecode preflight (EarlyChange=0) charges decoded bytes accurately.
	var lzwBuf bytes.Buffer
	lw := lzw.NewWriter(&lzwBuf, lzw.MSB, 8)
	_, _ = lw.Write(raw512)
	_ = lw.Close()
	lzwBytes := lzwBuf.Bytes()
	lzw512PDF := pdfFile("1.4", "",
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 72 72] /Contents 4 0 R >>",
		fmt.Sprintf("<< /Filter /LZWDecode /DecodeParms << /EarlyChange 0 >> /Length %d >>\nstream\n%s\nendstream", len(lzwBytes), lzwBytes),
	)
	if _, err := Open(lzw512PDF, Limits{MaxStreamBytes: 1024, MaxInflatedBytes: 768}); err != nil {
		t.Fatalf("512-byte LZW stream rejected under MaxInflatedBytes=768: %v", err)
	}
	if _, err := Open(lzw512PDF, Limits{MaxStreamBytes: 256, MaxInflatedBytes: 768}); err == nil {
		t.Fatal("512-byte LZW stream accepted under MaxStreamBytes=256")
	}

	// Stream-order independence: a 24-byte stream and a chained ASCII85+Flate
	// stream with >16 bytes of intermediate zlib bytes and 4 bytes of final
	// output (28 bytes total final output) must pass in BOTH orders under
	// MaxInflatedBytes=32 and fail in BOTH orders under MaxInflatedBytes=27.
	raw24 := bytes.Repeat([]byte("X"), 24)
	flate4 := deflateForTest(t, []byte("ABCD")) // >= 12..17 bytes compressed, 4 bytes final
	a85Flate4 := ascii85ForTest(flate4)
	if len(flate4) <= 8 {
		t.Fatalf("expected zlib stream > 8 bytes, got %d", len(flate4))
	}
	stm24 := fmt.Sprintf("<< /Length %d >>\nstream\n%s\nendstream", len(raw24), raw24)
	stm4 := fmt.Sprintf("<< /Filter [/ASCII85Decode /FlateDecode] /Length %d >>\nstream\n%s\nendstream", len(a85Flate4), a85Flate4)

	orderAB := pdfFile("1.4", "",
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [3 0 R 4 0 R] /Count 2 >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 72 72] /Contents 5 0 R >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 72 72] /Contents 6 0 R >>",
		stm24,
		stm4,
	)
	orderBA := pdfFile("1.4", "",
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [3 0 R 4 0 R] /Count 2 >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 72 72] /Contents 5 0 R >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 72 72] /Contents 6 0 R >>",
		stm4,
		stm24,
	)
	for name, pdfBytes := range map[string][]byte{"AB": orderAB, "BA": orderBA} {
		if _, err := Open(pdfBytes, Limits{MaxStreamBytes: 1024, MaxInflatedBytes: 32}); err != nil {
			t.Fatalf("order %s (28 final bytes) rejected under MaxInflatedBytes=32: %v", name, err)
		}
		if _, err := Open(pdfBytes, Limits{MaxStreamBytes: 1024, MaxInflatedBytes: 27}); err == nil {
			t.Fatalf("order %s (28 final bytes) accepted under MaxInflatedBytes=27", name)
		}
	}

	// LZW PageText and PageTextRuns extraction on preflight-accepted LZW document.
	var lzwTextStream bytes.Buffer
	ltw := lzw.NewWriter(&lzwTextStream, lzw.MSB, 8)
	_, _ = ltw.Write([]byte("BT /F1 12 Tf 20 100 Td (Worker metadata.) Tj ET"))
	_ = ltw.Close()
	lzwTextRaw := lzwTextStream.Bytes()
	lzwTextPDF := pdfFile("1.4", "",
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 200 200] /Resources << /Font << /F1 4 0 R >> >> /Contents 5 0 R >>",
		"<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>",
		fmt.Sprintf("<< /Filter /LZWDecode /DecodeParms << /EarlyChange 0 >> /Length %d >>\nstream\n%s\nendstream", len(lzwTextRaw), lzwTextRaw),
	)
	lzwDoc, err := Open(lzwTextPDF, Limits{})
	if err != nil {
		t.Fatalf("Open(lzwTextPDF): %v", err)
	}
	gotText, err := lzwDoc.PageText(1)
	if err != nil || !strings.Contains(gotText, "Worker metadata.") {
		t.Fatalf("lzwDoc.PageText(1) = %q, %v; want 'Worker metadata.'", gotText, err)
	}
	gotRuns, err := lzwDoc.PageTextRuns(1)
	if err != nil || len(gotRuns) == 0 {
		t.Fatalf("lzwDoc.PageTextRuns(1) = %v, %v; want non-empty runs", gotRuns, err)
	}
}

func FuzzPDFStreamPreflight(f *testing.F) {
	f.Add(samplePDF())
	f.Add(budgetStream("", []byte("endstream")))
	f.Add([]byte("<< /DecodeParms [<<>>] /Length 0 /Filter /FlateDecode >>\nstream\n\nendstream"))
	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) > 1<<20 {
			t.Skip()
		}
		// Exercise the raw parser so its public panic recovery cannot mask a crash.
		_ = checkPDFStreamSyntax(data, Limits{MaxStreamBytes: 64 << 10, MaxInflatedBytes: 256 << 10, MaxImagePixels: 4096, Timeout: time.Second})
	})
}

func TestLZWPostOpenDeadlineObjStmCommentFormsAndTrailingSpaceNewline(t *testing.T) {
	lzwCompress := func(plain string) string {
		var b bytes.Buffer
		lw := lzw.NewWriter(&b, lzw.MSB, 8)
		_, _ = lw.Write([]byte(plain))
		_ = lw.Close()
		raw := b.Bytes()
		return fmt.Sprintf("<< /Filter /LZWDecode /DecodeParms << /EarlyChange 0 >> /Length %d >>\nstream\n%s\nendstream", len(raw), raw)
	}

	// 1 & 8: Post-Open operation deadlines remain fresh after Limits.Deadline passes,
	// and a trailing space on line 1 preserves the '\n' line break before line 2.
	twoLineLZW := pdfFile("1.4", "",
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 200 150] /Resources << /Font << /F1 4 0 R >> /XObject << /Im1 5 0 R >> >> /Contents 6 0 R >>",
		"<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>",
		"<< /Type /XObject /Subtype /Image /Width 1 /Height 1 /ColorSpace /DeviceGray /BitsPerComponent 8 /Length 1 >>\nstream\n\x80\nendstream",
		lzwCompress("BT /F1 12 Tf 20 100 Td (First ) Tj 0 -20 Td (Second) Tj ET q /Im1 Do Q"),
	)
	doc, err := Open(twoLineLZW, Limits{Deadline: time.Now().Add(80 * time.Millisecond)})
	if err != nil {
		t.Fatalf("Open(twoLineLZW): %v", err)
	}
	time.Sleep(100 * time.Millisecond) // Let Open's preflight Deadline expire.

	txt, err := doc.PageText(1)
	if err != nil {
		t.Fatalf("PageText(1) after Deadline expired: %v", err)
	}
	if txt != "First \nSecond" {
		t.Fatalf("PageText(1) = %q, want %q", txt, "First \nSecond")
	}
	runs, err := doc.PageTextRuns(1)
	if err != nil || len(runs) == 0 {
		t.Fatalf("PageTextRuns(1) after Deadline expired: %v, len=%d", err, len(runs))
	}
	if imgs := doc.PageImages(1); imgs != 1 {
		t.Fatalf("PageImages(1) after Deadline expired = %d, want 1", imgs)
	}

	// 2: Ordinary catalog & page tree with page dictionary inside an LZW ObjStm.
	obj3Body := "<< /Type /Page /Parent 2 0 R /MediaBox [0 0 200 150] >>"
	objStmHeader := "3 0\n"
	var objStmLZW bytes.Buffer
	olw := lzw.NewWriter(&objStmLZW, lzw.MSB, 8)
	_, _ = olw.Write([]byte(objStmHeader + obj3Body))
	_ = olw.Close()
	objStmRaw := objStmLZW.Bytes()

	var xpdf bytes.Buffer
	xpdf.WriteString("%PDF-1.5\n")
	off1 := xpdf.Len()
	xpdf.WriteString("1 0 obj\n<< /Type /Catalog /Pages 2 0 R >>\nendobj\n")
	off2 := xpdf.Len()
	xpdf.WriteString("2 0 obj\n<< /Type /Pages /Kids [3 0 R] /Count 1 >>\nendobj\n")
	off4 := xpdf.Len()
	fmt.Fprintf(&xpdf, "4 0 obj\n<< /Type /ObjStm /N 1 /First %d /Filter /LZWDecode /DecodeParms << /EarlyChange 0 >> /Length %d >>\nstream\n%s\nendstream\nendobj\n", len(objStmHeader), len(objStmRaw), objStmRaw)
	off5 := xpdf.Len()
	// XRef stream entries (W [1 4 1]): 0 free, 1->off1, 2->off2, 3->compressed in obj 4 idx 0, 4->off4, 5->off5
	var xrRaw [6 * 6]byte
	putXR := func(idx int, typ byte, f2 uint32, f3 byte) {
		base := idx * 6
		xrRaw[base] = typ
		binary.BigEndian.PutUint32(xrRaw[base+1:base+5], f2)
		xrRaw[base+5] = f3
	}
	putXR(0, 0, 0, 255)
	putXR(1, 1, uint32(off1), 0)
	putXR(2, 1, uint32(off2), 0)
	putXR(3, 2, 4, 0) // object 3 in ObjStm 4 at index 0
	putXR(4, 1, uint32(off4), 0)
	putXR(5, 1, uint32(off5), 0)
	fmt.Fprintf(&xpdf, "5 0 obj\n<< /Type /XRef /Size 6 /Root 1 0 R /W [1 4 1] /Length %d >>\nstream\n", len(xrRaw))
	xpdf.Write(xrRaw[:])
	fmt.Fprintf(&xpdf, "\nendstream\nendobj\nstartxref\n%d\n%%%%EOF\n", off5)

	objStmDoc, err := Open(xpdf.Bytes(), Limits{})
	if err != nil {
		t.Fatalf("Open(LZW ObjStm PDF): %v", err)
	}
	wPt, hPt, ok, err := objStmDoc.PageSize(1)
	if err != nil || !ok || wPt != 200 || hPt != 150 {
		t.Fatalf("LZW ObjStm PageSize(1) = (%v, %v, %v, %v), want (200, 150, true, nil)", wPt, hPt, ok, err)
	}

	// 3 & 4: "% /LZW" comment and PostScript XObject on an image-only Flate page
	// must neither switch readers nor replace empty text runs with an error.
	flateImgPS := deflateForTest(t, []byte("q /Im1 Do /Ps1 Do Q"))
	commentAndPSPDF := pdfFile("1.4\n% /LZW comment only", "",
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 100 100] /Resources << /XObject << /Im1 4 0 R /Ps1 5 0 R >> >> /Contents 6 0 R >>",
		"<< /Type /XObject /Subtype /Image /Width 1 /Height 1 /ColorSpace /DeviceGray /BitsPerComponent 8 /Length 1 >>\nstream\n\x80\nendstream",
		"<< /Type /XObject /Subtype /PS /Length 2 >>\nstream\n{}\nendstream",
		fmt.Sprintf("<< /Filter /FlateDecode /Length %d >>\nstream\n%s\nendstream", len(flateImgPS), flateImgPS),
	)
	psDoc, err := Open(commentAndPSPDF, Limits{})
	if err != nil {
		t.Fatalf("Open(commentAndPSPDF): %v", err)
	}
	if imgs := psDoc.PageImages(1); imgs != 1 {
		t.Fatalf("commentAndPSPDF PageImages(1) = %d, want 1", imgs)
	}
	if emptyRuns, rerr := psDoc.PageTextRuns(1); rerr != nil || len(emptyRuns) != 0 {
		t.Fatalf("commentAndPSPDF PageTextRuns(1) = (%v, %v), want (empty, nil)", emptyRuns, rerr)
	}

	// 5: MaxFormDepth enforced identically on Flate and LZW nested Form XObjects
	//    for PageImages, while PageText and PageTextRuns still extract "Caption"
	//    from inside nested Form XObjects on both Flate and LZW pages!
	buildNestedFormPDF := func(useLZW bool) []byte {
		encode := func(s string) string {
			if useLZW {
				return lzwCompress(s)
			}
			comp := deflateForTest(t, []byte(s))
			return fmt.Sprintf("<< /Filter /FlateDecode /Length %d >>\nstream\n%s\nendstream", len(comp), comp)
		}
		return pdfFile("1.4", "",
			"<< /Type /Catalog /Pages 2 0 R >>",
			"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
			"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 100 100] /Resources << /XObject << /Fm1 5 0 R >> >> /Contents 8 0 R >>",
			"<< /Type /XObject /Subtype /Image /Width 1 /Height 1 /ColorSpace /DeviceGray /BitsPerComponent 8 /Length 1 >>\nstream\n\x80\nendstream",
			"<< /Type /XObject /Subtype /Form /BBox [0 0 100 100] /Resources << /XObject << /Fm2 6 0 R >> >> "+strings.TrimPrefix(encode("q /Fm2 Do Q"), "<< "),
			"<< /Type /XObject /Subtype /Form /BBox [0 0 100 100] /Resources << /Font << /F1 7 0 R >> /XObject << /Im1 4 0 R >> >> "+strings.TrimPrefix(encode("BT /F1 12 Tf 10 50 Td (Caption) Tj ET q /Im1 Do Q"), "<< "),
			"<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>",
			encode("q /Fm1 Do Q"),
		)
	}
	flateForms := buildNestedFormPDF(false)
	lzwForms := buildNestedFormPDF(true)

	for _, tc := range []struct {
		maxDepth int
		wantImgs int
	}{
		{1, 0},
		{2, 1},
	} {
		fDoc, err := Open(flateForms, Limits{MaxFormDepth: tc.maxDepth})
		if err != nil {
			t.Fatal(err)
		}
		lDoc, err := Open(lzwForms, Limits{MaxFormDepth: tc.maxDepth})
		if err != nil {
			t.Fatal(err)
		}
		fGot := fDoc.PageImages(1)
		lGot := lDoc.PageImages(1)
		if fGot != tc.wantImgs || lGot != tc.wantImgs {
			t.Fatalf("MaxFormDepth=%d: Flate=%d LZW=%d, want %d", tc.maxDepth, fGot, lGot, tc.wantImgs)
		}
		for label, d := range map[string]*Document{"Flate": fDoc, "LZW": lDoc} {
			ftxt, ferr := d.PageText(1)
			if ferr != nil || ftxt != "Caption" {
				t.Fatalf("MaxFormDepth=%d %s PageText(1) = %q, %v; want 'Caption'", tc.maxDepth, label, ftxt, ferr)
			}
			fruns, rerr := d.PageTextRuns(1)
			if rerr != nil || len(fruns) != 7 {
				t.Fatalf("MaxFormDepth=%d %s PageTextRuns(1) len=%d, err=%v; want 7 runs", tc.maxDepth, label, len(fruns), rerr)
			}
		}
	}

	// 6: Optional indirect null /CropBox (and even malformed /CropBox when legacy
	//    metadata succeeds) preserves declared 200x125 MediaBox and Info Title on LZW PDFs.
	nullCropLZW := pdfFile("1.4", "/Info 6 0 R",
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 200 125] /CropBox 7 0 R /Resources << /Font << /F1 4 0 R >> >> /Contents 5 0 R >>",
		"<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>",
		lzwCompress("BT /F1 12 Tf 10 50 Td (Body) Tj ET"),
		"<< /Title (Null Crop Report) >>",
		"null",
	)
	ncDoc, err := Open(nullCropLZW, Limits{})
	if err != nil {
		t.Fatalf("Open(nullCropLZW): %v", err)
	}
	if w, h, ok, serr := ncDoc.PageSize(1); serr != nil || !ok || w != 200 || h != 125 {
		t.Fatalf("nullCropLZW PageSize(1) = (%v, %v, %v, %v), want (200, 125, true, nil)", w, h, ok, serr)
	}
	if title := ncDoc.Info().Title; title != "Null Crop Report" {
		t.Fatalf("nullCropLZW Info().Title = %q, want 'Null Crop Report'", title)
	}
	if bodyTxt, berr := ncDoc.PageText(1); berr != nil || bodyTxt != "Body" {
		t.Fatalf("nullCropLZW PageText(1) = %q, %v; want 'Body'", bodyTxt, berr)
	}

	badCropLZW := pdfFile("1.4", "/Info 5 0 R",
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 200 125] /CropBox [1 2] /Contents 4 0 R >>",
		lzwCompress("q Q"),
		"<< /Title (Legacy Metadata Preserved) >>",
	)
	bcDoc, err := Open(badCropLZW, Limits{})
	if err != nil {
		t.Fatalf("Open(badCropLZW): %v", err)
	}
	if w, h, ok, serr := bcDoc.PageSize(1); serr != nil || !ok || w != 200 || h != 125 {
		t.Fatalf("badCropLZW PageSize(1) = (%v, %v, %v, %v), want (200, 125, true, nil)", w, h, ok, serr)
	}
	if title := bcDoc.Info().Title; title != "Legacy Metadata Preserved" {
		t.Fatalf("badCropLZW Info().Title = %q, want 'Legacy Metadata Preserved'", title)
	}

	// 7: PNG predictor preflight accounting excludes 1-byte per-row filter tags,
	//    matching native/filter: 5-byte content stream + 8 decoded image bytes
	//    (with 2 PNG row tags = 10 raw zlib bytes) fits MaxInflatedBytes=13.
	pngImgRaw := deflateForTest(t, []byte{0, 1, 2, 3, 4, 0, 5, 6, 7, 8})
	pngTagAccountingPDF := pdfFile("1.4", "",
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 100 100] /Resources << /XObject << /Im1 4 0 R >> >> /Contents 5 0 R >>",
		fmt.Sprintf("<< /Type /XObject /Subtype /Image /Width 4 /Height 2 /ColorSpace /DeviceGray /BitsPerComponent 8 /Filter /FlateDecode /DecodeParms << /Predictor 12 /Columns 4 /Colors 1 /BitsPerComponent 8 >> /Length %d >>\nstream\n%s\nendstream", len(pngImgRaw), pngImgRaw),
		"<< /Length 5 >>\nstream\nq Q \n\nendstream",
	)
	if err := ValidateStreams(pngTagAccountingPDF, Limits{MaxStreamBytes: 64, MaxInflatedBytes: 13}); err != nil {
		t.Fatalf("ValidateStreams rejected 5+8=13 decoded bytes under MaxInflatedBytes=13: %v", err)
	}
	if err := ValidateStreams(pngTagAccountingPDF, Limits{MaxStreamBytes: 64, MaxInflatedBytes: 12}); err == nil {
		t.Fatal("ValidateStreams accepted 5+8=13 decoded bytes under MaxInflatedBytes=12")
	}

	// 8: PNG predictor per-stream vs cumulative accounting parity with native/filter:
	//    A 1x8 grayscale image has 8 sample bytes + 8 PNG row tags = 16 raw inflated
	//    bytes. MaxStreamBytes=8 must reject (matching DecodePipeline), while
	//    MaxStreamBytes=16, MaxInflatedBytes=8 must accept and decode cleanly.
	png1x8Raw := deflateForTest(t, []byte{
		0, 1, 0, 2, 0, 3, 0, 4,
		0, 5, 0, 6, 0, 7, 0, 8,
	})
	png1x8PDF := pdfFile("1.4", "",
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 100 100] /Resources << /XObject << /Im1 4 0 R >> >> >>",
		fmt.Sprintf("<< /Type /XObject /Subtype /Image /Width 1 /Height 8 /ColorSpace /DeviceGray /BitsPerComponent 8 /Filter /FlateDecode /DecodeParms << /Predictor 12 /Columns 1 /Colors 1 /BitsPerComponent 8 >> /Length %d >>\nstream\n%s\nendstream", len(png1x8Raw), png1x8Raw),
	)
	pngSteps := []filter.Step{{
		Name: "FlateDecode",
		Params: filter.Params{
			Predictor:        12,
			Columns:          1,
			Colors:           1,
			BitsPerComponent: 8,
		},
	}}
	if err := ValidateStreams(png1x8PDF, Limits{MaxStreamBytes: 8, MaxInflatedBytes: 64}); err == nil {
		t.Fatal("ValidateStreams accepted 1x8 PNG-predicted stream (16 raw bytes) under MaxStreamBytes=8")
	}
	prof8 := native.DefaultProfile()
	prof8.Budget = native.Budget{MaxStreamBytes: 8, MaxInflatedBytes: 64}
	if _, err := filter.DecodePipeline(context.Background(), png1x8Raw, pngSteps, prof8, filter.NewTracker(prof8.Budget)); err == nil {
		t.Fatal("DecodePipeline accepted 1x8 PNG-predicted stream (16 raw bytes) under MaxStreamBytes=8")
	}
	if err := ValidateStreams(png1x8PDF, Limits{MaxStreamBytes: 16, MaxInflatedBytes: 8}); err != nil {
		t.Fatalf("ValidateStreams rejected 1x8 PNG-predicted stream under MaxStreamBytes=16, MaxInflatedBytes=8: %v", err)
	}
	prof16 := native.DefaultProfile()
	prof16.Budget = native.Budget{MaxStreamBytes: 16, MaxInflatedBytes: 8}
	if dec, err := filter.DecodePipeline(context.Background(), png1x8Raw, pngSteps, prof16, filter.NewTracker(prof16.Budget)); err != nil || len(dec) != 8 {
		t.Fatalf("DecodePipeline(MaxStreamBytes=16, MaxInflatedBytes=8) = len %d, err %v; want 8 bytes", len(dec), err)
	}

	// 9: PDF 2.0 UTF-8 BOM metadata (/Title with EF BB BF) decodes to "Café"
	//    on both LZW and Flate documents instead of Mojibake "ï»¿CafÃ©".
	flateCompress := func(s string) string {
		comp := deflateForTest(t, []byte(s))
		return fmt.Sprintf("<< /Filter /FlateDecode /Length %d >>\nstream\n%s\nendstream", len(comp), comp)
	}
	utf8Title := "\xef\xbb\xbfCaf\xc3\xa9"
	for label, bodyObj := range map[string]string{
		"LZW":   lzwCompress("BT /F1 12 Tf 10 50 Td (Body) Tj ET"),
		"Flate": flateCompress("BT /F1 12 Tf 10 50 Td (Body) Tj ET"),
	} {
		utf8PDF := pdfFile("1.7", "/Info 6 0 R",
			"<< /Type /Catalog /Version /2.0 /Pages 2 0 R >>",
			"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
			"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 200 125] /Resources << /Font << /F1 4 0 R >> >> /Contents 5 0 R >>",
			"<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>",
			bodyObj,
			fmt.Sprintf("<< /Title (%s) >>", utf8Title),
		)
		uDoc, uerr := Open(utf8PDF, Limits{})
		if uerr != nil {
			t.Fatalf("Open(%s utf8PDF): %v", label, uerr)
		}
		if got := uDoc.Info().Title; got != "Café" {
			t.Fatalf("%s utf8PDF Info().Title = %q, want %q", label, got, "Café")
		}
	}

	// 10: Flate and LZW pages with both direct page text ("Header") and nested
	//     Form XObject text ("Caption") return both strings and all 13 runs.
	captionBody := "BT /F1 12 Tf 10 40 Td (Caption) Tj ET"
	lzwForm := func(bbox, res, body string) string {
		return fmt.Sprintf("<< /Type /XObject /Subtype /Form /BBox [%s] /Resources %s %s", bbox, res, strings.TrimPrefix(lzwCompress(body), "<< "))
	}
	mixedFlate := pdfFile("1.4", "",
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 200 200] /Resources << /Font << /F1 4 0 R >> /XObject << /Fm1 5 0 R >> >> /Contents 7 0 R >>",
		"<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>",
		"<< /Type /XObject /Subtype /Form /BBox [0 0 200 200] /Resources << /XObject << /Fm2 6 0 R >> >> /Length 7 >>\nstream\n/Fm2 Do\nendstream",
		fmt.Sprintf("<< /Type /XObject /Subtype /Form /BBox [0 0 200 200] /Resources << /Font << /F1 4 0 R >> >> /Length %d >>\nstream\n%s\nendstream", len(captionBody), captionBody),
		flateCompress("BT /F1 14 Tf 10 140 Td (Header) Tj ET\n/Fm1 Do"),
	)
	mixedLZW := pdfFile("1.4", "",
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 200 200] /Resources << /Font << /F1 4 0 R >> /XObject << /Fm1 5 0 R >> >> /Contents 7 0 R >>",
		"<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>",
		lzwForm("0 0 200 200", "<< /XObject << /Fm2 6 0 R >> >>", "/Fm2 Do"),
		lzwForm("0 0 200 200", "<< /Font << /F1 4 0 R >> >>", captionBody),
		lzwCompress("BT /F1 14 Tf 10 140 Td (Header) Tj ET\n/Fm1 Do"),
	)
	for label, rawPDF := range map[string][]byte{"Flate": mixedFlate, "LZW": mixedLZW} {
		mDoc, merr := Open(rawPDF, Limits{})
		if merr != nil {
			t.Fatalf("Open(%s mixed): %v", label, merr)
		}
		mtxt, terr := mDoc.PageText(1)
		if terr != nil || !strings.Contains(mtxt, "Header") || !strings.Contains(mtxt, "Caption") {
			t.Fatalf("%s mixed PageText(1) = %q, %v; want both Header and Caption", label, mtxt, terr)
		}
		mruns, rerr := mDoc.PageTextRuns(1)
		if rerr != nil || len(mruns) != 13 {
			t.Fatalf("%s mixed PageTextRuns(1) len=%d, err=%v; want 13 runs", label, len(mruns), rerr)
		}
	}
}

func TestFormPageTextGeometryAndInlineImages(t *testing.T) {
	const header = "BT /F1 12 Tf 10 80 Td (Header) Tj ET "
	const caption = "BT /F1 12 Tf 10 20 Td (Caption) Tj ET"
	for _, tc := range []struct{ name, page, form, want string }{
		{"graphics-state font", "q /G1 gs BT 10 80 Td (Header) Tj ET Q /Fm Do", "q Q", "Header"},
		{"rotated lines", "BT /F1 12 Tf 0 1 -1 0 100 10 Tm (CAPTION) Tj 0 -20 Td (Next) Tj ET /Fm Do", "q Q", "CAPTION\nNext"},
		{"inline image before form", header + "BI /W 1 /H 1 /CS /G /BPC 8 ID % EI /Fm Do\n", caption, "Header\nCaption"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			page := deflateForTest(t, []byte(tc.page))
			data := pdfFile("1.4", "",
				"<< /Type /Catalog /Pages 2 0 R >>",
				"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
				"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 200 200] /Contents 4 0 R /Resources << /Font << /F1 6 0 R >> /XObject << /Fm 5 0 R >> /ExtGState << /G1 << /Font [6 0 R 12] >> >> >> >>",
				string(budgetStream("/Filter /FlateDecode", page)),
				string(budgetStream("/Type /XObject /Subtype /Form /BBox [0 0 100 100] /Resources << /Font << /F1 6 0 R >> >>", []byte(tc.form))),
				"<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>",
			)
			d, err := Open(data, Limits{})
			if err != nil {
				t.Fatal(err)
			}
			if got, err := d.PageText(1); err != nil || got != tc.want {
				t.Fatalf("PageText = %q, %v; want %q", got, err, tc.want)
			}
			runs, err := d.PageTextRuns(1)
			if err != nil {
				t.Fatal(err)
			}
			var text strings.Builder
			for _, r := range runs {
				if r.FontSize != 12 || r.Font != "Helvetica" {
					t.Fatalf("unexpected glyph font: %+v", r)
				}
				text.WriteString(r.S)
			}
			if got, want := text.String(), strings.ReplaceAll(tc.want, "\n", ""); got != want {
				t.Fatalf("glyph text = %q; want %q", got, want)
			}
			for _, r := range runs {
				if r.W <= 0 {
					t.Fatalf("expected positive glyph width, got %+v", r)
				}
			}
		})
	}

	// Pages WITHOUT Form XObjects must preserve rotated lines, positive rotated
	// glyph widths, orientation-change line breaks, Type 3 /ToUnicode mappings,
	// and optional null /Font entries in ExtGState across both Flate and LZW.
	charProcA := "500 0 d0 0 0 400 700 re f"
	toUni := `/CIDInit /ProcSet findresource begin 12 dict begin begincmap /CMapName /T3 def /CMapType 2 def 1 begincodespacerange <41> <41> endcodespacerange 1 beginbfchar <41> <0042> endbfchar endcmap`
	for _, useLZW := range []bool{false, true} {
		encode := func(s string) string {
			if useLZW {
				var lb bytes.Buffer
				lw := lzw.NewWriter(&lb, lzw.MSB, 8)
				_, _ = lw.Write([]byte(s))
				_ = lw.Close()
				return string(budgetStream("/Filter /LZWDecode /DecodeParms << /EarlyChange 0 >>", lb.Bytes()))
			}
			return string(budgetStream("/Filter /FlateDecode", deflateForTest(t, []byte(s))))
		}
		// 1. Rotated lines + orientation change + null ExtGState /Font without any Form XObject.
		rotNoForm := pdfFile("1.4", "",
			"<< /Type /Catalog /Pages 2 0 R >>",
			"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
			"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 200 200] /Contents 4 0 R /Resources << /Font << /F1 5 0 R >> /ExtGState << /GNull << /LW 1 /Font 6 0 R >> >> >> >>",
			encode("q /GNull gs BT /F1 12 Tf 0 1 -1 0 100 10 Tm (CAPTION) Tj 0 -20 Td (Next) Tj 1 0 0 1 100 80 Tm (Title) Tj ET Q"),
			"<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>",
			"null",
		)
		dRot, err := Open(rotNoForm, Limits{})
		if err != nil {
			t.Fatalf("Open(rotNoForm lzw=%v): %v", useLZW, err)
		}
		if got, err := dRot.PageText(1); err != nil || got != "CAPTION\nNext\nTitle" {
			t.Fatalf("lzw=%v rotNoForm PageText = %q, %v; want %q", useLZW, got, err, "CAPTION\nNext\nTitle")
		}
		rotRuns, err := dRot.PageTextRuns(1)
		if err != nil || len(rotRuns) != 16 {
			t.Fatalf("lzw=%v rotNoForm PageTextRuns len=%d, err=%v; want 16", useLZW, len(rotRuns), err)
		}
		for i, r := range rotRuns {
			if r.W <= 0 {
				t.Fatalf("lzw=%v rotNoForm run[%d] has non-positive width: %+v", useLZW, i, r)
			}
		}

		// 2. Direct Helvetica + Type 3 /ToUnicode on the same page without Form XObjects.
		t3Mixed := pdfFile("1.4", "",
			"<< /Type /Catalog /Pages 2 0 R >>",
			"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
			"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 200 200] /Resources << /Font << /F1 5 0 R /F2 6 0 R >> >> /Contents 4 0 R >>",
			encode("BT /F1 12 Tf 10 80 Td (Header) Tj /F2 12 Tf 0 -40 Td (A) Tj ET"),
			"<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>",
			"<< /Type /Font /Subtype /Type3 /FontBBox [0 0 1000 1000] /FontMatrix [0.001 0 0 0.001 0 0] /CharProcs << /g1 7 0 R >> /Encoding << /Type /Encoding /Differences [65 /g1] >> /FirstChar 65 /LastChar 65 /Widths [500] /ToUnicode 8 0 R >>",
			string(budgetStream("", []byte(charProcA))),
			string(budgetStream("", []byte(toUni))),
		)
		dT3, err := Open(t3Mixed, Limits{})
		if err != nil {
			t.Fatalf("Open(t3Mixed lzw=%v): %v", useLZW, err)
		}
		if got, err := dT3.PageText(1); err != nil || got != "Header\nB" {
			t.Fatalf("lzw=%v t3Mixed PageText = %q, %v; want %q", useLZW, got, err, "Header\nB")
		}

		// 3. Unembedded symbolic font does not break PageImages(1) on either Flate or LZW.
		symImg := pdfFile("1.4", "",
			"<< /Type /Catalog /Pages 2 0 R >>",
			"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
			"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 200 150] /Resources << /Font << /F1 5 0 R >> /XObject << /Im1 7 0 R >> >> /Contents 4 0 R >>",
			encode("BT /F1 12 Tf 10 50 Td (X) Tj ET q 50 0 0 50 10 10 cm /Im1 Do Q"),
			"<< /Type /Font /Subtype /Type1 /BaseFont /CustomDingbats /FontDescriptor 6 0 R >>",
			"<< /Type /FontDescriptor /FontName /CustomDingbats /Flags 4 /FontBBox [0 0 1000 1000] /ItalicAngle 0 /Ascent 800 /Descent -200 /CapHeight 700 /StemV 80 >>",
			"<< /Type /XObject /Subtype /Image /Width 1 /Height 1 /ColorSpace /DeviceGray /BitsPerComponent 8 /Length 1 >>\nstream\n\x80\nendstream",
		)
		dSym, err := Open(symImg, Limits{})
		if err != nil {
			t.Fatalf("Open(symImg lzw=%v): %v", useLZW, err)
		}
		if imgs := dSym.PageImages(1); imgs != 1 {
			t.Fatalf("lzw=%v symImg PageImages(1) = %d, want 1", useLZW, imgs)
		}
	}
}

func TestPredictorRowByteLimit(t *testing.T) {
	for _, tc := range []struct {
		columns, bits int
		row           []byte
	}{
		{4, 8, []byte{0, 10, 20, 30, 40}},
		{9, 1, []byte{0, 0xff, 0x80}},
	} {
		params := fmt.Sprintf("/Filter /FlateDecode /DecodeParms << /Predictor 12 /Columns %d /BitsPerComponent %d >>", tc.columns, tc.bits)
		data := pdfFile("1.4", "", "<< /Type /Catalog /Pages 2 0 R >>", "<< /Type /Pages /Count 1 /Kids [3 0 R] >>", "<< /Type /Page /Parent 2 0 R /MediaBox [0 0 20 20] /Resources << /XObject << /Im 4 0 R >> >> >>",
			string(budgetStream(fmt.Sprintf("/Type /XObject /Subtype /Image /Width %d /Height 1 /ColorSpace /DeviceGray /BitsPerComponent %d ", tc.columns, tc.bits)+params, deflateForTest(t, tc.row))))
		limits := Limits{MaxStreamBytes: int64(len(tc.row)), MaxInflatedBytes: int64(len(tc.row) - 1)}
		if err := ValidateStreams(data, limits); err != nil {
			t.Errorf("%d columns, %d bits: %v", tc.columns, tc.bits, err)
		}
		limits.MaxStreamBytes--
		if err := ValidateStreams(data, limits); err == nil {
			t.Errorf("%d columns, %d bits: accepted over per-stream limit", tc.columns, tc.bits)
		}
	}

	// Predictor=1 (no prediction) ignores large /Columns when checking rowBytes vs MaxStreamBytes.
	pred1Stream := budgetStream("/Filter /FlateDecode /DecodeParms << /Predictor 1 /Columns 100 /BitsPerComponent 8 >>", deflateForTest(t, []byte("hello")))
	pred1PDF := pdfFile("1.4", "", "<< /Type /Catalog /Pages 2 0 R >>", "<< /Type /Pages /Count 1 /Kids [3 0 R] >>", "<< /Type /Page /Parent 2 0 R /MediaBox [0 0 20 20] /Contents 4 0 R >>", string(pred1Stream))
	if err := ValidateStreams(pred1PDF, Limits{MaxStreamBytes: 32}); err != nil {
		t.Fatalf("Predictor=1 with Columns=100 rejected under MaxStreamBytes=32: %v", err)
	}

	// Invalid BitsPerComponent=3 on Predictor=12 must fail preflight.
	bpc3Stream := budgetStream("/Type /XObject /Subtype /Image /Width 4 /Height 2 /ColorSpace /DeviceGray /BitsPerComponent 3 /Filter /FlateDecode /DecodeParms << /Predictor 12 /Columns 4 /BitsPerComponent 3 >>", deflateForTest(t, []byte{0, 1, 2, 0, 3, 4}))
	bpc3PDF := pdfFile("1.4", "", "<< /Type /Catalog /Pages 2 0 R >>", "<< /Type /Pages /Count 1 /Kids [3 0 R] >>", "<< /Type /Page /Parent 2 0 R /MediaBox [0 0 20 20] /Resources << /XObject << /Im 4 0 R >> >> >>", string(bpc3Stream))
	if err := ValidateStreams(bpc3PDF, Limits{MaxStreamBytes: 32, MaxInflatedBytes: 32}); err == nil {
		t.Fatal("Predictor=12 with invalid BitsPerComponent=3 was accepted")
	}

	// External stream /F keys and CCITT /Columns*/Rows pixel & inflation limits fail closed.
	extStreamPDF := pdfFile("1.4", "", "<< /Type /Catalog /Pages 2 0 R >>", "<< /Type /Pages /Count 1 /Kids [3 0 R] >>", "<< /Type /Page /Parent 2 0 R /MediaBox [0 0 20 20] /Contents 4 0 R >>",
		string(budgetStream("/F /FlateDecode", deflateForTest(t, bytes.Repeat([]byte("A"), 256)))))
	if err := ValidateStreams(extStreamPDF, Limits{MaxStreamBytes: 64, MaxInflatedBytes: 64}); err == nil {
		t.Fatal("external /F stream key was accepted by ValidateStreams")
	}

	g4TwoRows := []byte{0xC0, 0x04, 0x00, 0x40} // 8x2 white Group 4 = 2 decoded bytes
	ccittPDF := pdfFile("1.4", "", "<< /Type /Catalog /Pages 2 0 R >>", "<< /Type /Pages /Count 1 /Kids [3 0 R] >>", "<< /Type /Page /Parent 2 0 R /MediaBox [0 0 20 20] /Resources << /XObject << /Im 4 0 R >> >> >>",
		string(budgetStream("/Type /XObject /Subtype /Image /Width 8 /Height 2 /ColorSpace /DeviceGray /BitsPerComponent 1 /Filter /CCITTFaxDecode /DecodeParms << /K -1 /Columns 8 /Rows 2 >>", g4TwoRows)))
	if err := ValidateStreams(ccittPDF, Limits{MaxStreamBytes: 2, MaxInflatedBytes: 2, MaxImagePixels: 16}); err != nil {
		t.Fatalf("valid 8x2 CCITT stream rejected: %v", err)
	}
	if err := ValidateStreams(ccittPDF, Limits{MaxStreamBytes: 1, MaxInflatedBytes: 16}); err == nil {
		t.Fatal("8x2 CCITT stream (2 decoded bytes) accepted under MaxStreamBytes=1")
	}
	ccittSpoofCols := pdfFile("1.4", "", "<< /Type /Catalog /Pages 2 0 R >>", "<< /Type /Pages /Count 1 /Kids [3 0 R] >>", "<< /Type /Page /Parent 2 0 R /MediaBox [0 0 20 20] /Resources << /XObject << /Im 4 0 R >> >> >>",
		string(budgetStream("/Type /XObject /Subtype /Image /Width 2 /Height 2 /ColorSpace /DeviceGray /BitsPerComponent 1 /Filter /CCITTFaxDecode /DecodeParms << /K -1 /Columns 8 /Rows 2 >>", g4TwoRows)))
	if err := ValidateStreams(ccittSpoofCols, Limits{MaxImagePixels: 8}); err == nil {
		t.Fatal("CCITT /DecodeParms /Columns=8 /Rows=2 accepted under MaxImagePixels=8")
	}

	// XRef stream with indirect /Predictor 5 0 R resolves and un-filters PNG rows
	// instead of treating indirect /Predictor as 0 (unpredicted).
	var xrefPNG bytes.Buffer
	xrefPNG.WriteString("%PDF-1.5\n")
	xo1 := xrefPNG.Len()
	xrefPNG.WriteString("1 0 obj\n<< /Type /Catalog /Pages 2 0 R >>\nendobj\n")
	xo2 := xrefPNG.Len()
	xrefPNG.WriteString("2 0 obj\n<< /Type /Pages /Kids [3 0 R] /Count 1 >>\nendobj\n")
	xo3 := xrefPNG.Len()
	xrefPNG.WriteString("3 0 obj\n<< /Type /Page /Parent 2 0 R /MediaBox [0 0 100 100] >>\nendobj\n")
	xo4 := xrefPNG.Len()
	xrefPNG.WriteString("4 0 obj\n12\nendobj\n")
	xo5 := xrefPNG.Len()

	// Build 6 XRef entries (/Size 6, /W [1 2 1], row=4) with PNG None filter byte (0x00) per row.
	var xrRows bytes.Buffer
	writeXR := func(typ byte, f1 uint16, f2 byte) {
		xrRows.Write([]byte{0x00, typ, byte(f1 >> 8), byte(f1), f2})
	}
	writeXR(0, 0, 255)
	writeXR(1, uint16(xo1), 0)
	writeXR(1, uint16(xo2), 0)
	writeXR(1, uint16(xo3), 0)
	writeXR(1, uint16(xo4), 0)
	writeXR(1, uint16(xo5), 0)
	xrComp := deflateForTest(t, xrRows.Bytes())
	fmt.Fprintf(&xrefPNG, "5 0 obj\n<< /Type /XRef /Size 6 /W [1 2 1] /Root 1 0 R /Filter /FlateDecode /DecodeParms << /Predictor 4 0 R /Columns 4 >> /Length %d >>\nstream\n%s\nendstream\nendobj\nstartxref\n%d\n%%%%EOF\n", len(xrComp), xrComp, xo5)
	if err := ValidateStreams(xrefPNG.Bytes(), Limits{}); err != nil {
		t.Fatalf("valid XRef stream with indirect /Predictor 4 0 R rejected: %v", err)
	}
}

func TestPDFHiddenObjectReferenceRejected(t *testing.T) {
	spoofObj := "4 0 obj\n<< /Length 3 >>\nstream\nabc\nendstream\nendobj"
	for _, tc := range []struct {
		name      string
		container string
	}{
		{"string", "(" + spoofObj + ")"},
		{"comment", "% " + strings.ReplaceAll(spoofObj, "\n", " ") + "\n(ok)"},
		{"skipped stream", fmt.Sprintf("<< /Length %d >>\nstream\n%s\nendstream", len(spoofObj), spoofObj)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data := pdfFile("1.4", "",
				"<< /Type /Catalog /Pages 2 0 R >>",
				"<< /Type /Pages /Count 0 /Kids [] >>",
				tc.container,
				"(ordinary)",
			)
			if err := checkPDFStreams(data, Limits{}); err != nil {
				t.Fatalf("baseline checkPDFStreams: %v", err)
			}
			real := bytes.LastIndex(data, []byte("4 0 obj"))
			hidden := bytes.Index(data, []byte("4 0 obj"))
			if hidden == real {
				t.Fatalf("failed to locate distinct hidden 4 0 obj in %s", tc.name)
			}
			mutated := bytes.Replace(data, fmt.Appendf(nil, "%010d 00000 n", real), fmt.Appendf(nil, "%010d 00000 n", hidden), 1)
			err := checkPDFStreams(mutated, Limits{})
			if err == nil {
				t.Fatalf("xref followed an object hidden inside a %s", tc.name)
			}
			wantSub := fmt.Sprintf("object 4 at offset %d", hidden)
			if !strings.Contains(err.Error(), wantSub) {
				t.Fatalf("error %q missing %q", err, wantSub)
			}
		})
	}
}

func TestPDFHiddenCrossReferenceRejected(t *testing.T) {
	spoofXref := "xref\n0 1\n0000000000 65535 f \ntrailer\n<< /Size 1 >>"
	for _, tc := range []struct {
		name      string
		container string
	}{
		{"string", "(" + spoofXref + ")"},
		{"comment", "% " + strings.ReplaceAll(spoofXref, "\n", " ") + "\n(ok)"},
		{"skipped stream", fmt.Sprintf("<< /Length %d >>\nstream\n%s\nendstream", len(spoofXref), spoofXref)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			objects := []string{
				"<< /Type /Catalog /Pages 2 0 R >>",
				"<< /Type /Pages /Count 0 /Kids [] >>",
				tc.container,
			}
			base := pdfFile("1.4", "", objects...)
			hidden := bytes.Index(base, []byte("xref"))
			withPrev := pdfFile("1.4", fmt.Sprintf("/Prev %d", hidden), objects...)
			err := checkPDFStreams(withPrev, Limits{})
			if err == nil {
				t.Fatalf("Prev followed a hidden xref inside %s", tc.name)
			}
			wantPrev := fmt.Sprintf("/Prev %d", hidden)
			if !strings.Contains(err.Error(), wantPrev) {
				t.Fatalf("error %q missing %q", err, wantPrev)
			}

			withXRefStm := pdfFile("1.4", fmt.Sprintf("/XRefStm %d", hidden), objects...)
			err = checkPDFStreams(withXRefStm, Limits{})
			if err == nil {
				t.Fatalf("XRefStm followed a hidden xref inside %s", tc.name)
			}
			wantStm := fmt.Sprintf("/XRefStm %d", hidden)
			if !strings.Contains(err.Error(), wantStm) {
				t.Fatalf("error %q missing %q", err, wantStm)
			}
		})
	}

	objects := []string{"<< /Type /Catalog /Pages 2 0 R >>", "<< /Type /Pages /Count 0 /Kids [] >>", "(xref\n0 1\n0000000000 65535 f\ntrailer\n<< /Size 1 >>)"}
	data := pdfFile("1.4", "", objects...)
	hidden := bytes.Index(data, []byte("xref\n"))
	data = append(data, []byte(fmt.Sprintf("(\nstartxref\n%d\n)\n%%%%EOF\n", hidden))...)
	if err := checkPDFStreams(data, Limits{}); err == nil {
		t.Fatal("final startxref inside a string was accepted")
	}
}

func TestPDFInUseEntryAtOffsetZero(t *testing.T) {
	// Case 1a: Quartz PDFContext-style unreferenced in-use entry at offset 0
	// (0000000000 00000 n) in a classic xref table must open cleanly.
	base := samplePDF()
	// Append an extra in-use entry at offset 0 (object 183) via a subsection.
	var withUnrefZero bytes.Buffer
	xrefIdx := bytes.Index(base, []byte("trailer\n"))
	withUnrefZero.Write(base[:xrefIdx])
	withUnrefZero.WriteString("183 1\n0000000000 00000 n \n")
	withUnrefZero.Write(base[xrefIdx:])
	doc, err := Open(withUnrefZero.Bytes(), Limits{})
	if err != nil {
		t.Fatalf("unreferenced in-use xref entry at offset 0 rejected: %v", err)
	}
	if doc.NumPages() != 2 {
		t.Fatalf("NumPages() = %d, want 2", doc.NumPages())
	}

	// Case 1b: Referenced in-use entry at offset 0 resolves to null as a free
	// object would in ledongthuc/pdf, so the document still opens cleanly.
	refZero := pdfFile("1.4", "",
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 200 200] /PieceInfo 4 0 R >>",
		"<< /Unused true >>",
	)
	real4 := bytes.Index(refZero, []byte("4 0 obj"))
	refZero = bytes.Replace(refZero, fmt.Appendf(nil, "%010d 00000 n", real4), []byte("0000000000 00000 n"), 1)
	if _, err := Open(refZero, Limits{}); err != nil {
		t.Fatalf("referenced in-use xref entry at offset 0 rejected: %v", err)
	}

	// Case 1c: An indirect integer used by preflight (e.g. stream /Length 4 0 R)
	// whose xref entry is at offset 0 must be refused naming the object.
	indirectLen := pdfFile("1.4", "",
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 72 72] /Contents 5 0 R >>",
		"3",
		"<< /Length 4 0 R >>\nstream\nq Q\nendstream",
	)
	lenOff := bytes.Index(indirectLen, []byte("4 0 obj"))
	indirectLenZero := bytes.Replace(indirectLen, fmt.Appendf(nil, "%010d 00000 n", lenOff), []byte("0000000000 00000 n"), 1)
	err = checkPDFStreams(indirectLenZero, Limits{})
	if err == nil {
		t.Fatal("indirect /Length resolving to offset-0 xref entry was accepted")
	}
	if !strings.Contains(err.Error(), "object 4") {
		t.Fatalf("error %q did not name object 4", err)
	}
}

func TestPDFLinearizedStartXrefZero(t *testing.T) {
	// Build a small original linearized PDF fixture:
	// First-page section has the /Linearized dictionary, first-page xref, and
	// first-page trailer ending with placeholder `startxref 0`.
	// Main section has the remaining objects, main xref, and final `startxref`
	// pointing at the first-page xref (whose /Prev points at the main xref).
	buildLinearized := func(prevOverride int, finalStartXrefOverride int) ([]byte, int, int) {
		var b bytes.Buffer
		b.WriteString("%PDF-1.4\n")
		off4 := b.Len()
		b.WriteString("4 0 obj\n<< /Linearized 1 /L 1000 /O 6 /E 500 /N 1 /T 800 /H [0 0] >>\nendobj\n")
		off5 := b.Len()
		b.WriteString("5 0 obj\n<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>\nendobj\n")
		off6 := b.Len()
		b.WriteString("6 0 obj\n<< /Type /Page /Parent 2 0 R /MediaBox [0 0 200 200] /Resources << /Font << /F1 5 0 R >> >> /Contents 7 0 R >>\nendobj\n")
		off7 := b.Len()
		stream := "BT /F1 12 Tf 10 10 Td (Linearized OK) Tj ET"
		fmt.Fprintf(&b, "7 0 obj\n<< /Length %d >>\nstream\n%s\nendstream\nendobj\n", len(stream), stream)

		firstXref := b.Len()
		fmt.Fprintf(&b, "xref\n4 4\n%010d 00000 n \n%010d 00000 n \n%010d 00000 n \n%010d 00000 n \n", off4, off5, off6, off7)

		// Reserve fixed-width /Prev placeholder so offsets after the first-page trailer stay exact.
		prevPlaceholder := "0000000000"
		firstTrailer := fmt.Sprintf("trailer\n<< /Size 8 /Prev %s /Root 1 0 R >>\nstartxref\n0\n%%%%EOF\n", prevPlaceholder)
		firstStartXrefByte := b.Len() + strings.Index(firstTrailer, "startxref")
		b.WriteString(firstTrailer)

		off1 := b.Len()
		b.WriteString("1 0 obj\n<< /Type /Catalog /Pages 2 0 R >>\nendobj\n")
		off2 := b.Len()
		b.WriteString("2 0 obj\n<< /Type /Pages /Kids [6 0 R] /Count 1 >>\nendobj\n")
		off3 := b.Len()
		b.WriteString("3 0 obj\n<< /Info true >>\nendobj\n")

		mainXref := b.Len()
		fmt.Fprintf(&b, "xref\n0 4\n0000000000 65535 f \n%010d 00000 n \n%010d 00000 n \n%010d 00000 n \n", off1, off2, off3)
		finalTarget := firstXref
		if finalStartXrefOverride >= 0 {
			finalTarget = finalStartXrefOverride
		}
		finalTail := fmt.Sprintf("trailer\n<< /Size 8 >>\nstartxref\n%d\n%%%%EOF\n", finalTarget)
		finalStartXrefByte := b.Len() + strings.Index(finalTail, "startxref")
		b.WriteString(finalTail)

		prevTarget := mainXref
		if prevOverride >= 0 {
			prevTarget = prevOverride
		}
		out := bytes.Replace(b.Bytes(), []byte("/Prev "+prevPlaceholder), fmt.Appendf(nil, "/Prev %010d", prevTarget), 1)
		_ = firstStartXrefByte
		return out, prevTarget, finalStartXrefByte
	}

	// Valid linearized PDF opens and extracts text.
	valid, _, _ := buildLinearized(-1, -1)
	doc, err := Open(valid, Limits{})
	if err != nil {
		t.Fatalf("valid linearized PDF rejected: %v", err)
	}
	if doc.NumPages() != 1 {
		t.Fatalf("NumPages() = %d, want 1", doc.NumPages())
	}
	txt, err := doc.PageText(1)
	if err != nil || !strings.Contains(txt, "Linearized OK") {
		t.Fatalf("PageText(1) = %q, %v; want 'Linearized OK'", txt, err)
	}

	// Linearized PDF whose /Prev chain points to a bogus offset is still refused.
	badPrev, prevOff, _ := buildLinearized(5, -1)
	err = checkPDFStreams(badPrev, Limits{})
	if err == nil {
		t.Fatal("linearized PDF with invalid /Prev was accepted")
	}
	if !strings.Contains(err.Error(), fmt.Sprintf("/Prev %d", prevOff)) {
		t.Fatalf("error %q missing '/Prev %d'", err, prevOff)
	}

	// A PDF whose final startxref is 0 is still refused with byte offset.
	badFinal, _, finalByte := buildLinearized(-1, 0)
	err = checkPDFStreams(badFinal, Limits{})
	if err == nil {
		t.Fatal("PDF with final startxref 0 was accepted")
	}
	wantFinal := fmt.Sprintf("startxref 0 at byte %d", finalByte)
	if !strings.Contains(err.Error(), wantFinal) {
		t.Fatalf("error %q missing %q", err, wantFinal)
	}
}

func TestPDFCrossReferenceAndObjectStreams(t *testing.T) {
	for _, predictor := range []bool{false, true} {
		t.Run(fmt.Sprint(predictor), func(t *testing.T) {
			var data bytes.Buffer
			data.WriteString("%PDF-1.5\n")
			// Catalog, page tree and page are compressed objects 1..3 inside object 6.
			objects := []string{"<< /Type /Catalog /Pages 2 0 R >>", "<< /Type /Pages /Count 1 /Kids [3 0 R] >>", "<< /Type /Page /Parent 2 0 R /MediaBox [0 0 72 72] /Contents 4 0 R >>"}
			var header, body bytes.Buffer
			for i, obj := range objects {
				fmt.Fprintf(&header, "%d %d ", i+1, body.Len())
				body.WriteString(obj + "\n")
			}
			offsets := map[int]int{}
			offsets[4] = data.Len()
			data.WriteString("4 0 obj\n")
			data.Write(budgetStream("", []byte("q Q\n")))
			data.WriteString("endobj\n")
			offsets[6] = data.Len()
			data.WriteString("6 0 obj\n")
			raw := append(header.Bytes(), body.Bytes()...)
			data.Write(budgetStream(fmt.Sprintf("/Type /ObjStm /N 3 /First %d /Filter /FlateDecode", header.Len()), deflateForTest(t, raw)))
			data.WriteString("endobj\n")
			offsets[5] = data.Len()
			var table bytes.Buffer
			for i := 0; i < 7; i++ {
				var row [7]byte
				switch {
				case i == 0:
					binary.BigEndian.PutUint16(row[5:], 65535)
				case i <= 3:
					row[0] = 2
					binary.BigEndian.PutUint32(row[1:], 6)
					binary.BigEndian.PutUint16(row[5:], uint16(i-1))
				default:
					row[0] = 1
					binary.BigEndian.PutUint32(row[1:], uint32(offsets[i]))
				}
				table.Write(row[:])
			}
			params := ""
			payload := table.Bytes()
			if predictor {
				var predicted bytes.Buffer
				prev := make([]byte, 7)
				for len(payload) > 0 {
					predicted.WriteByte(2)
					for i, c := range payload[:7] {
						predicted.WriteByte(c - prev[i])
						prev[i] = c
					}
					payload = payload[7:]
				}
				payload = predicted.Bytes()
				params = "/DecodeParms << /Predictor 12 /Columns 7 >>"
			}
			data.WriteString("5 0 obj\n")
			data.Write(budgetStream("/Type /XRef /Root 1 0 R /Size 7 /W [1 4 2] /Filter /FlateDecode "+params, deflateForTest(t, payload)))
			data.WriteString("endobj\n")
			fmt.Fprintf(&data, "startxref\n%d\n%%%%EOF\n", offsets[5])
			if err := checkPDFStreams(data.Bytes(), Limits{}); err != nil {
				t.Fatal(err)
			}
			doc, err := Open(data.Bytes(), Limits{})
			if err != nil || doc.NumPages() != 1 {
				t.Fatalf("Open: pages=%v err=%v", doc, err)
			}
			w, h, ok, err := doc.PageSize(1)
			if err != nil || !ok || w != 72 || h != 72 {
				t.Fatalf("PageSize(1) = (%v, %v, %v, %v), want (72, 72, true, nil)", w, h, ok, err)
			}
		})
	}
}

func TestPDFPropertiesAndDates(t *testing.T) {
	data := pdfFile("1.6", "/Info 5 0 R",
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [3 0 R 4 0 R] /Count 2 /MediaBox [0 0 612 792] >>",
		"<< /Type /Page /Parent 2 0 R >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 595.276 841.89] >>",
		"<< /Title (Field Notes) /Author (R. Naturalist) /Subject (Birds) /Keywords (owls, wrens) /Creator (Quill 2) /Producer (libquill) /CreationDate (D:20260304050607+02'00') /ModDate (D:20260405) >>",
	)
	for date, want := range map[string]string{
		"D:20190429190000Z00'00'": "2019-04-29 19:00:00 UTC",
		"D:20190429190000Z":       "2019-04-29 19:00:00 UTC",
		"D:2019":                  "2019",
		"D:20190429190000-08'00":  "2019-04-29 19:00:00 -08:00",
		"last Tuesday":            "last Tuesday",
		"":                        "",
	} {
		if got := FormatDate(date); got != want {
			t.Errorf("FormatDate(%q) = %q, want %q", date, got, want)
		}
	}

	doc, err := Open(data, Limits{})
	if err != nil {
		t.Fatal(err)
	}
	if got := doc.Version(); got != "1.6" {
		t.Errorf("Version() = %q, want 1.6", got)
	}
	if got := doc.NumPages(); got != 2 {
		t.Errorf("NumPages() = %d, want 2", got)
	}
	info := doc.Info()
	wantInfo := Info{
		Title:        "Field Notes",
		Author:       "R. Naturalist",
		Subject:      "Birds",
		Keywords:     "owls, wrens",
		Creator:      "Quill 2",
		Producer:     "libquill",
		CreationDate: "2026-03-04 05:06:07 +02:00",
		ModDate:      "2026-04-05",
	}
	if info != wantInfo {
		t.Errorf("Info() = %+v, want %+v", info, wantInfo)
	}
	if w, h, ok, err := doc.PageSize(1); err != nil || !ok || w != 612 || h != 792 {
		t.Errorf("PageSize(1) = (%v, %v, %v, %v), want (612, 792, true, nil)", w, h, ok, err)
	}
	if w, h, ok, err := doc.PageSize(2); err != nil || !ok || int(w+0.5) != 595 || int(h+0.5) != 842 {
		t.Errorf("PageSize(2) = (%v, %v, %v, %v), want (~595, ~842, true, nil)", w, h, ok, err)
	}
}

func TestPDFPageTextAndImages(t *testing.T) {
	long := strings.Repeat("words ", 40)
	data := pagesPDF(
		"BT /F1 12 Tf 10 10 Td (Fig. 1) Tj ET q 100 0 0 100 0 0 cm /Im1 Do Q", // A figure and its caption.
		"BT /F1 12 Tf 10 10 Td ("+long+") Tj ET q /Im1 Do Q",                  // Text, with a picture.
		"BT /F1 12 Tf 10 10 Td (Only words.) Tj ET",                           // Text alone (Im1 in Resources is not drawn).
		"q /Fm1 Do Q", // Form XObject drawing Im1 twice, no text.
	)
	doc, err := Open(data, Limits{})
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		page, chars, images int
	}{
		{1, 6, 1},
		{2, len(strings.TrimSpace(long)), 1},
		{3, 11, 0},
		{4, 0, 2},
	} {
		text, err := doc.PageText(c.page)
		if err != nil {
			t.Fatalf("PageText(%d): %v", c.page, err)
		}
		if got := utf8.RuneCountInString(strings.TrimSpace(text)); got != c.chars {
			t.Errorf("page %d chars = %d, want %d (text=%q)", c.page, got, c.chars, text)
		}
		if got := doc.PageImages(c.page); got != c.images {
			t.Errorf("page %d images = %d, want %d", c.page, got, c.images)
		}
	}

	// Verify MaxImageDraws caps image counting on page 4 (which draws 2 images).
	capped, err := Open(data, Limits{MaxImageDraws: 1})
	if err != nil {
		t.Fatal(err)
	}
	if got := capped.PageImages(4); got != 1 {
		t.Errorf("capped PageImages(4) = %d, want 1", got)
	}

	// Verify blankPDF opens and yields empty text and 0 images.
	blank, err := Open(blankPDF(), Limits{})
	if err != nil {
		t.Fatal(err)
	}
	if txt, err := blank.PageText(1); err != nil || strings.TrimSpace(txt) != "" {
		t.Errorf("blank PageText(1) = %q, %v", txt, err)
	}
	if got := blank.PageImages(1); got != 0 {
		t.Errorf("blank PageImages(1) = %d, want 0", got)
	}
}

func TestOpenEnforcesLimits(t *testing.T) {
	valid := samplePDF()
	if _, err := Open(nil, Limits{}); err == nil {
		t.Fatal("expected error on empty data")
	}
	if _, err := Open(valid, Limits{MaxFileBytes: 10}); err == nil {
		t.Fatal("expected error when exceeding MaxFileBytes")
	}
	if _, err := Open(valid, Limits{MaxPages: 1}); err == nil || !strings.Contains(err.Error(), "MaxPages") {
		t.Fatalf("expected MaxPages error, got %v", err)
	}
	if _, err := Open(valid, Limits{Deadline: time.Now().Add(-time.Second)}); err == nil {
		t.Fatal("expected error on expired Deadline")
	}
}

func TestPDFLeadingBytesBeforeHeaderRejected(t *testing.T) {
	valid := samplePDF()
	for _, prefix := range []string{" ", "\n", "%comment\n", "junk"} {
		prefixed := append([]byte(prefix), valid...)
		if err := checkPDFStreams(prefixed, Limits{}); err == nil {
			t.Fatalf("checkPDFStreams accepted prefix %q before %%PDF- header", prefix)
		}
		if _, err := Open(prefixed, Limits{}); err == nil {
			t.Fatalf("Open accepted prefix %q before %%PDF- header", prefix)
		}
	}

	// Regression: leading space before %PDF- previously disabled strict mode
	// and skipped final startxref boundary checks.
	objects := []string{
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Count 0 /Kids [] >>",
		"(xref\n0 1\n0000000000 65535 f\ntrailer\n<< /Size 1 >>)",
	}
	data := append([]byte(" "), pdfFile("1.4", "", objects...)...)
	hidden := bytes.Index(data, []byte("xref\n"))
	data = append(data, []byte(fmt.Sprintf("(\nstartxref\n%d\n)\n%%%%EOF\n", hidden))...)
	if _, err := Open(data, Limits{}); err == nil {
		t.Fatal("Open accepted hidden startxref via leading-space header bypass")
	}
}

func TestPDFIndirectLengthMustBeInUseInXref(t *testing.T) {
	indirectLen := pdfFile("1.4", "",
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 72 72] /Contents 5 0 R >>",
		"3",
		"<< /Length 4 0 R >>\nstream\nq Q\nendstream",
	)
	lenOff := bytes.Index(indirectLen, []byte("4 0 obj"))
	freeEntry := bytes.Replace(indirectLen, fmt.Appendf(nil, "%010d 00000 n", lenOff), []byte("0000000000 65535 f"), 1)
	if err := checkPDFStreams(freeEntry, Limits{}); err == nil {
		t.Fatal("indirect /Length resolving to free ('f') xref entry was accepted")
	}
}

func TestPageImagesBoundsFormXObjectDAG(t *testing.T) {
	// Build a depth-8 Form XObject chain where each Form invokes the next 20
	// times with no Image XObjects (20^8 = 25.6 billion walks if unbounded).
	var b bytes.Buffer
	var offsets []int
	object := func(body string) {
		offsets = append(offsets, b.Len())
		fmt.Fprintf(&b, "%d 0 obj\n%s\nendobj\n", len(offsets), body)
	}
	b.WriteString("%PDF-1.4\n")
	object("<< /Type /Catalog /Pages 2 0 R >>")
	object("<< /Type /Pages /Kids [3 0 R] /Count 1 >>")

	var xobjMap strings.Builder
	for i := 1; i <= 8; i++ {
		fmt.Fprintf(&xobjMap, "/Fm%d %d 0 R ", i, 4+i)
	}
	res := fmt.Sprintf("<< /XObject << %s >> >>", xobjMap.String())
	object(fmt.Sprintf("<< /Type /Page /Parent 2 0 R /MediaBox [0 0 200 200] /Resources %s /Contents 4 0 R >>", res))
	pageStream := strings.Repeat("/Fm1 Do ", 20)
	object(fmt.Sprintf("<< /Length %d >>\nstream\n%s\nendstream", len(pageStream), pageStream))
	for i := 1; i <= 8; i++ {
		body := "q Q"
		if i < 8 {
			body = strings.Repeat(fmt.Sprintf("/Fm%d Do ", i+1), 20)
		}
		object(fmt.Sprintf("<< /Type /XObject /Subtype /Form /BBox [0 0 1 1] /Resources %s /Length %d >>\nstream\n%s\nendstream", res, len(body), body))
	}
	start := b.Len()
	fmt.Fprintf(&b, "xref\n0 %d\n0000000000 65535 f \n", len(offsets)+1)
	for _, o := range offsets {
		fmt.Fprintf(&b, "%010d 00000 n \n", o)
	}
	fmt.Fprintf(&b, "trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", len(offsets)+1, start)

	doc, err := Open(b.Bytes(), Limits{})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t0 := time.Now()
	if got := doc.PageImages(1); got != 0 {
		t.Fatalf("PageImages(1) = %d, want 0", got)
	}
	if elapsed := time.Since(t0); elapsed > 500*time.Millisecond {
		t.Fatalf("PageImages took %v on Form XObject DAG; expected bounded execution", elapsed)
	}
}

func TestPDFJPXAndJBIG2ImageBudgeting(t *testing.T) {
	// 1. Committed conformance JPX and JBIG2 fixtures must open and count images cleanly.
	for _, name := range []string{"35-image-jpx.pdf", "34-image-jbig2.pdf"} {
		raw, err := os.ReadFile(filepath.Join("..", "conformance", "testdata", "micro", name))
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		doc, err := Open(raw, Limits{})
		if err != nil {
			t.Fatalf("Open(%s): %v", name, err)
		}
		if doc.NumPages() < 1 || doc.PageImages(1) < 1 {
			t.Fatalf("Open(%s): pages=%d images=%d", name, doc.NumPages(), doc.PageImages(1))
		}
	}

	// 2. Hostile JPX stream whose dictionary claims 4x4 while its J2K SIZ header
	// claims 50000x50000 (2.5 GP > MaxImagePixels) must be rejected.
	var siz bytes.Buffer
	siz.Write([]byte{0xFF, 0x4F, 0xFF, 0x51})
	_ = binary.Write(&siz, binary.BigEndian, uint16(41))    // Lsiz
	_ = binary.Write(&siz, binary.BigEndian, uint16(0))     // Rsiz
	_ = binary.Write(&siz, binary.BigEndian, uint32(50000)) // Xsiz
	_ = binary.Write(&siz, binary.BigEndian, uint32(50000)) // Ysiz
	_ = binary.Write(&siz, binary.BigEndian, uint32(0))     // XOsiz
	_ = binary.Write(&siz, binary.BigEndian, uint32(0))     // YOsiz
	siz.Write(make([]byte, 41-20))
	hostileJPX := pdfFile("1.5", "",
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 72 72] /Resources << /XObject << /Im1 4 0 R >> >> /Contents 5 0 R >>",
		fmt.Sprintf("<< /Type /XObject /Subtype /Image /Width 4 /Height 4 /Filter /JPXDecode /Length %d >>\nstream\n%s\nendstream", siz.Len(), siz.Bytes()),
		"<< /Length 7 >>\nstream\n/Im1 Do\nendstream",
	)
	if _, err := Open(hostileJPX, Limits{MaxImagePixels: 1_000_000}); err == nil {
		t.Fatal("expected oversized J2K SIZ dimensions inside JPXDecode to be rejected")
	}

	// 3. Hostile JP2 box container whose ihdr claims 50000x50000 must also be rejected.
	var jp2 bytes.Buffer
	jp2.Write([]byte{0x00, 0x00, 0x00, 0x0C, 'j', 'P', ' ', ' ', 0x0D, 0x0A, 0x87, 0x0A})
	var ihdr bytes.Buffer
	_ = binary.Write(&ihdr, binary.BigEndian, uint32(22))
	ihdr.WriteString("ihdr")
	_ = binary.Write(&ihdr, binary.BigEndian, uint32(50000)) // HEIGHT
	_ = binary.Write(&ihdr, binary.BigEndian, uint32(50000)) // WIDTH
	ihdr.Write(make([]byte, 6))
	_ = binary.Write(&jp2, binary.BigEndian, uint32(8+ihdr.Len()))
	jp2.WriteString("jp2h")
	jp2.Write(ihdr.Bytes())
	hostileJP2 := pdfFile("1.5", "",
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 72 72] /Resources << /XObject << /Im1 4 0 R >> >> /Contents 5 0 R >>",
		fmt.Sprintf("<< /Type /XObject /Subtype /Image /Width 4 /Height 4 /Filter /JPXDecode /Length %d >>\nstream\n%s\nendstream", jp2.Len(), jp2.Bytes()),
		"<< /Length 7 >>\nstream\n/Im1 Do\nendstream",
	)
	if _, err := Open(hostileJP2, Limits{MaxImagePixels: 1_000_000}); err == nil {
		t.Fatal("expected oversized JP2 ihdr dimensions inside JPXDecode to be rejected")
	}
}

func TestPDFDuplicateDictionaryKeys(t *testing.T) {
	// Real-world Google Docs / Skia exports sometimes emit duplicate named-destination
	// keys (e.g. /h.3l1b6og241wu) inside /Dests dictionaries. Non-budget duplicate
	// keys must open cleanly.
	withDupDests := pdfFile("1.4", "",
		"<< /Type /Catalog /Pages 2 0 R /Dests 4 0 R >>",
		"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 612 792] >>",
		"<< /h.3l1b6og241wu [3 0 R /XYZ 72 720 0] /h.3l1b6og241wu [3 0 R /XYZ 72 693.5 0] >>",
	)
	doc, err := Open(withDupDests, Limits{})
	if err != nil {
		t.Fatalf("duplicate non-critical /Dests key rejected: %v", err)
	}
	if doc.NumPages() != 1 {
		t.Fatalf("NumPages() = %d, want 1", doc.NumPages())
	}

	// Budget- and structure-critical duplicate keys must continue to fail closed.
	for _, badDict := range []string{
		"<< /Type /Catalog /Pages 2 0 R /Pages 2 0 R >>",
		"<< /Type /Page /Type /XRef /Parent 2 0 R /MediaBox [0 0 72 72] >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 72 72] /MediaBox [0 0 612 792] >>",
	} {
		data := pdfFile("1.4", "",
			badDict,
			"<< /Type /Pages /Kids [1 0 R] /Count 1 >>",
		)
		if err := checkPDFStreams(data, Limits{}); err == nil || !strings.Contains(err.Error(), "ambiguous duplicate PDF dictionary key") {
			t.Fatalf("expected ambiguous duplicate PDF dictionary key error for %q, got %v", badDict, err)
		}
	}
}

func TestEncryptedFlateIndirectStreamEntriesGroup3NoEOLAndNegativeTc(t *testing.T) {
	// 1. Empty-password RC4 document with /FlateDecode content stream passes
	//    ValidateStreams and Open, while still enforcing MaxStreamBytes.
	pad := [32]byte{
		0x28, 0xBF, 0x4E, 0x5E, 0x4E, 0x75, 0x8A, 0x41,
		0x64, 0x00, 0x4E, 0x56, 0xFF, 0xFA, 0x01, 0x08,
		0x2E, 0x2E, 0x00, 0xB6, 0xD0, 0x68, 0x3E, 0x80,
		0x2F, 0x0C, 0xA9, 0xFE, 0x64, 0x53, 0x69, 0x7A,
	}
	id0 := []byte("fedcba9876543210")
	perms := int32(-4)
	sum := md5.Sum(pad[:])
	for i := 0; i < 50; i++ {
		sum = md5.Sum(sum[:])
	}
	oHash := pad
	c0, _ := rc4.NewCipher(sum[:])
	c0.XORKeyStream(oHash[:], oHash[:])
	var xk [16]byte
	for step := 1; step <= 19; step++ {
		for j := 0; j < 16; j++ {
			xk[j] = sum[j] ^ byte(step)
		}
		cs, _ := rc4.NewCipher(xk[:])
		cs.XORKeyStream(oHash[:], oHash[:])
	}
	kh := md5.New()
	kh.Write(pad[:])
	kh.Write(oHash[:])
	var pBuf [4]byte
	binary.LittleEndian.PutUint32(pBuf[:], uint32(perms))
	kh.Write(pBuf[:])
	kh.Write(id0)
	var ek [16]byte
	copy(ek[:], kh.Sum(nil))
	for i := 0; i < 50; i++ {
		ek = md5.Sum(ek[:])
	}
	uh := md5.New()
	uh.Write(pad[:])
	uh.Write(id0)
	var uBlock [16]byte
	copy(uBlock[:], uh.Sum(nil))
	cu, _ := rc4.NewCipher(ek[:])
	cu.XORKeyStream(uBlock[:], uBlock[:])
	for step := 1; step <= 19; step++ {
		for j := 0; j < 16; j++ {
			xk[j] = ek[j] ^ byte(step)
		}
		cs, _ := rc4.NewCipher(xk[:])
		cs.XORKeyStream(uBlock[:], uBlock[:])
	}
	var uHash [32]byte
	copy(uHash[:16], uBlock[:])

	comp := deflateForTest(t, []byte("BT /F1 12 Tf 20 60 Td (RC4 Flate OK) Tj ET"))
	oh := md5.New()
	oh.Write(ek[:])
	oh.Write([]byte{4, 0, 0, 0, 0})
	encComp := make([]byte, len(comp))
	co, _ := rc4.NewCipher(oh.Sum(nil))
	co.XORKeyStream(encComp, comp)

	idHex := hex.EncodeToString(id0)
	rc4PDF := pdfFile("1.4",
		fmt.Sprintf("/Encrypt 6 0 R /ID [<%s> <%s>]", idHex, idHex),
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 200 100] /Resources << /Font << /F1 5 0 R >> >> /Contents 4 0 R >>",
		fmt.Sprintf("<< /Filter /FlateDecode /Length %d >>\nstream\n%s\nendstream", len(encComp), encComp),
		"<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>",
		fmt.Sprintf("<< /Filter /Standard /V 2 /R 3 /Length 128 /P %d /O <%s> /U <%s> >>",
			perms, hex.EncodeToString(oHash[:]), hex.EncodeToString(uHash[:])),
	)
	rc4Doc, err := Open(rc4PDF, Limits{})
	if err != nil {
		t.Fatalf("Open(rc4PDF): %v", err)
	}
	if txt, err := rc4Doc.PageText(1); err != nil || txt != "RC4 Flate OK" {
		t.Fatalf("rc4Doc.PageText(1) = %q, %v; want %q", txt, err, "RC4 Flate OK")
	}
	if err := ValidateStreams(rc4PDF, Limits{MaxStreamBytes: 10}); err == nil {
		t.Fatal("ValidateStreams accepted RC4 Flate stream exceeding MaxStreamBytes=10")
	}

	// 2. Indirect /Filter -> /FlateDecode and indirect /F -> null open cleanly;
	//    indirect /F -> (external.dat) still fails closed as external file stream.
	indComp := deflateForTest(t, []byte("BT /F1 12 Tf 20 60 Td (Indirect OK) Tj ET"))
	indPDF := pdfFile("1.4", "",
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 200 100] /Resources << /Font << /F1 5 0 R >> >> /Contents 4 0 R >>",
		fmt.Sprintf("<< /Filter 6 0 R /DecodeParms 7 0 R /F 8 0 R /Length %d >>\nstream\n%s\nendstream", len(indComp), indComp),
		"<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>",
		"/FlateDecode",
		"<< /Predictor 1 >>",
		"null",
	)
	indDoc, err := Open(indPDF, Limits{})
	if err != nil {
		t.Fatalf("Open(indPDF) with indirect /Filter and null /F failed: %v", err)
	}
	if txt, err := indDoc.PageText(1); err != nil || txt != "Indirect OK" {
		t.Fatalf("indDoc.PageText(1) = %q, %v; want %q", txt, err, "Indirect OK")
	}
	badFPDF := pdfFile("1.4", "",
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 200 100] /Contents 4 0 R >>",
		fmt.Sprintf("<< /Filter 5 0 R /F 6 0 R /Length %d >>\nstream\n%s\nendstream", len(indComp), indComp),
		"/FlateDecode",
		"(external.dat)",
	)
	if _, err := Open(badFPDF, Limits{}); err == nil || !strings.Contains(err.Error(), "external PDF file streams") {
		t.Fatalf("expected external PDF file streams error for indirect non-null /F, got %v", err)
	}

	// 3. 8x1 Group 3 CCITT image with /K 0 and /EndOfLine false passes Open.
	g3NoEOL := pdfFile("1.4", "",
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 100 100] /Resources << /XObject << /Im1 4 0 R >> >> /Contents 5 0 R >>",
		"<< /Type /XObject /Subtype /Image /Width 8 /Height 1 /ColorSpace /DeviceGray /BitsPerComponent 1 /Filter /CCITTFaxDecode /DecodeParms << /K 0 /EndOfLine false /Columns 8 /Rows 1 >> /Length 1 >>\nstream\n\x98\nendstream",
		"<< /Length 11 >>\nstream\nq /Im1 Do Q\nendstream",
	)
	g3Doc, err := Open(g3NoEOL, Limits{})
	if err != nil {
		t.Fatalf("Open(g3NoEOL) rejected valid 8x1 K=0 EndOfLine=false CCITT image: %v", err)
	}
	if got := g3Doc.PageImages(1); got != 1 {
		t.Fatalf("g3Doc.PageImages(1) = %d, want 1", got)
	}

	// 4. Negative character spacing (-3 Tc at 12 pt) keeps horizontal "WiW" on one
	//    line instead of splitting at narrow 'i', while still splitting genuine
	//    orientation changes onto a new line.
	negTcPDF := pagesPDF(
		"BT /F1 12 Tf -3 Tc 20 100 Td (WiW) Tj ET",
		"BT /F1 12 Tf -3 Tc 1 0 0 1 20 100 Tm (WiW) Tj 0 Tc 0 1 -1 0 140 40 Tm (Axis) Tj ET",
	)
	negDoc, err := Open(negTcPDF, Limits{})
	if err != nil {
		t.Fatalf("Open(negTcPDF): %v", err)
	}
	got1, err := negDoc.PageText(1)
	if err != nil || got1 != "WiW" {
		t.Fatalf("PageText(1) with -3 Tc = %q, %v; want %q", got1, err, "WiW")
	}
	got2, err := negDoc.PageText(2)
	if err != nil || got2 != "WiW\nAxis" {
		t.Fatalf("PageText(2) with -3 Tc + rotated Axis = %q, %v; want %q", got2, err, "WiW\nAxis")
	}
}

func TestCompressedValueFollowsActiveXref(t *testing.T) {
	b := pdfStreamBudget{
		until:     time.Now().Add(time.Second),
		xrefBuilt: true,
		activeXref: map[int64]pdfSectionEntry{7: {entry: pdfXrefEntry{
			ref: pdfRef{7, 0}, offset: 20, compressed: true,
		}}},
		objStmValues:  make(map[pdfRef]any),
		objectStreams: make(map[int64][]int64),
	}
	// A full rewrite may place an obsolete container after the active one.
	dict := pdfDict{"N": int64(1), "First": int64(4)}
	if err := b.objectStream(pdfRef{20, 0}, dict, []byte("7 0 /FlateDecode")); err != nil {
		t.Fatal(err)
	}
	if err := b.objectStream(pdfRef{10, 0}, dict, []byte("7 0 /ASCII85Decode")); err != nil {
		t.Fatal(err)
	}
	if value, ok := b.resolve(pdfRef{7, 0}); !ok || value != pdfName("FlateDecode") {
		t.Fatalf("active compressed filter = %v, resolved = %v", value, ok)
	}
}

func TestCCITTPreflightRequiresCompleteRows(t *testing.T) {
	imageDict := "/Type /XObject /Subtype /Image /Width 8 /Height 2 /ColorSpace /DeviceGray /BitsPerComponent 1 /Filter /CCITTFaxDecode /DecodeParms << /Columns 8 /Rows 2 /EndOfBlock false /EncodedByteAlign true >>"
	makePDF := func(rows []byte) []byte {
		return pdfFile("1.4", "", "<< /Type /Catalog /Pages 2 0 R >>",
			"<< /Type /Pages /Count 1 /Kids [3 0 R] >>",
			"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 8 2] /Resources << /XObject << /I 4 0 R >> >> >>",
			string(budgetStream(imageDict, rows)))
	}
	if err := ValidateStreams(makePDF([]byte{0x98, 0x98}), Limits{}); err != nil {
		t.Fatal(err)
	}
	if err := ValidateStreams(makePDF([]byte{0x98}), Limits{}); err == nil {
		t.Fatal("preflight accepted only one of the two declared rows")
	}

	// Mixed-mode Group 3 (/K > 0) with a 1D row ("1" + "10011" = 8 white) followed
	// by a 2D V(0) row ("0" + "1" = 8 white -> single byte 0xCD) passes preflight,
	// while declaring 3 rows on that 2-row stream fails preflight.
	mixed2RowDict := "/Type /XObject /Subtype /Image /Width 8 /Height 2 /ColorSpace /DeviceGray /BitsPerComponent 1 /Filter /CCITTFaxDecode /DecodeParms << /K 2 /EndOfLine false /EndOfBlock false /Columns 8 /Rows 2 >>"
	mixed2RowPDF := pdfFile("1.4", "", "<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Count 1 /Kids [3 0 R] >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 8 2] /Resources << /XObject << /I 4 0 R >> >> >>",
		string(budgetStream(mixed2RowDict, []byte{0xCD})))
	if err := ValidateStreams(mixed2RowPDF, Limits{}); err != nil {
		t.Fatalf("valid mixed-mode Group 3 (/K 2) stream rejected: %v", err)
	}
	mixedTruncDict := "/Type /XObject /Subtype /Image /Width 8 /Height 3 /ColorSpace /DeviceGray /BitsPerComponent 1 /Filter /CCITTFaxDecode /DecodeParms << /K 2 /EndOfLine false /EndOfBlock false /Columns 8 /Rows 3 >>"
	mixedTruncPDF := pdfFile("1.4", "", "<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Count 1 /Kids [3 0 R] >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 8 3] /Resources << /XObject << /I 4 0 R >> >> >>",
		string(budgetStream(mixedTruncDict, []byte{0xCD})))
	if err := ValidateStreams(mixedTruncPDF, Limits{}); err == nil {
		t.Fatal("preflight accepted truncated mixed-mode Group 3 (/K 2) stream")
	}
}

func TestCCITTPreflightCountsRowsThroughRTC(t *testing.T) {
	// Two white rows and a tagged RTC, with different optional Rows hints.
	data := []byte{0xcd, 0x00, 0x18, 0x00, 0xc0, 0x06, 0x00, 0x30, 0x01, 0x80, 0x0c}
	imageStream := func(rows int) string {
		dict := fmt.Sprintf("/Type /XObject /Subtype /Image /Width 8 /Height 2 /BitsPerComponent 1 /ColorSpace /DeviceGray /Filter /CCITTFaxDecode /DecodeParms << /K 2 /Columns 8 /Rows %d >>", rows)
		return string(budgetStream(dict, data))
	}
	document := pdfFile("1.4", "", "<< /Type /Catalog /Pages 2 0 R >>", "<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 8 2] /Resources << /XObject << /A 4 0 R /B 5 0 R >> >> >>",
		imageStream(1), imageStream(5))
	if err := ValidateStreams(document, Limits{MaxStreamBytes: 2, MaxInflatedBytes: 4, MaxImagePixels: 16}); err != nil {
		t.Fatalf("two complete two-byte images: %v", err)
	}
	if err := ValidateStreams(document, Limits{MaxStreamBytes: 2, MaxInflatedBytes: 3, MaxImagePixels: 16}); err == nil {
		t.Fatal("preflight failed to charge all four decoded bytes")
	}

	// Group 4 (/K -1, /EndOfBlock true) 8x2 images with /Rows 1 and /Rows 5
	// decode both rows through the 24-bit EOFB marker and charge all 4 bytes.
	g4Data := []byte{0xC0, 0x04, 0x00, 0x40}
	g4Stream := func(rows int) string {
		dict := fmt.Sprintf("/Type /XObject /Subtype /Image /Width 8 /Height 2 /BitsPerComponent 1 /ColorSpace /DeviceGray /Filter /CCITTFaxDecode /DecodeParms << /K -1 /EndOfBlock true /Columns 8 /Rows %d >>", rows)
		return string(budgetStream(dict, g4Data))
	}
	g4DocBytes := pdfFile("1.4", "", "<< /Type /Catalog /Pages 2 0 R >>", "<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 8 2] /Resources << /XObject << /A 4 0 R /B 5 0 R >> >> >>",
		g4Stream(1), g4Stream(5))
	if _, err := Open(g4DocBytes, Limits{MaxStreamBytes: 2, MaxInflatedBytes: 4, MaxImagePixels: 16}); err != nil {
		t.Fatalf("Open rejected valid 8x2 Group 4 images with Rows=1 and Rows=5: %v", err)
	}
	if err := ValidateStreams(g4DocBytes, Limits{MaxStreamBytes: 2, MaxInflatedBytes: 3, MaxImagePixels: 16}); err == nil {
		t.Fatal("preflight failed to charge all four Group 4 decoded bytes")
	}

	// 37x1 mixed-mode (/K 2, /EncodedByteAlign true) image with unaligned RTC
	// immediately after the 9-bit row passes Open under a 5-byte stream budget.
	packBits := func(bits string) []byte {
		out := make([]byte, (len(bits)+7)/8)
		for i := 0; i < len(bits); i++ {
			if bits[i] == '1' {
				out[i>>3] |= 1 << uint(7-(i&7))
			}
		}
		return out
	}
	unaligned37 := packBits("1" + "00010110" + strings.Repeat("0000000000011", 6))
	unaligned37PDF := pdfFile("1.4", "", "<< /Type /Catalog /Pages 2 0 R >>", "<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 37 1] /Resources << /XObject << /Im 4 0 R >> >> >>",
		string(budgetStream("/Type /XObject /Subtype /Image /Width 37 /Height 1 /BitsPerComponent 1 /ColorSpace /DeviceGray /Filter /CCITTFaxDecode /DecodeParms << /K 2 /EncodedByteAlign true /Columns 37 /Rows 1 >>", unaligned37)))
	if _, err := Open(unaligned37PDF, Limits{MaxStreamBytes: 5, MaxInflatedBytes: 5, MaxImagePixels: 37}); err != nil {
		t.Fatalf("Open rejected 37x1 aligned mixed-mode Group 3 image with unaligned RTC: %v", err)
	}

	// 29x2 byte-aligned Group 3 image whose final white row ("00000010") starts
	// after 6 zero padding bits and is followed by a 6-EOL RTC must decode all
	// 8 bytes (both scanlines) instead of dropping the second row.
	var aligned29x2 bytes.Buffer
	aligned29x2.Write(packBits("000111" + "00011" + "0010111")) // 1W + 7B + 21W = 18 bits (+ 6 pad zeros)
	aligned29x2.Write(packBits("00000010"))                     // Row 1: 29W = 8 bits
	aligned29x2.Write(packBits(strings.Repeat("000000000001", 6)))
	aligned29x2PDF := pdfFile("1.4", "", "<< /Type /Catalog /Pages 2 0 R >>", "<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 29 2] /Resources << /XObject << /Im 4 0 R >> >> >>",
		string(budgetStream("/Type /XObject /Subtype /Image /Width 29 /Height 2 /BitsPerComponent 1 /ColorSpace /DeviceGray /Filter /CCITTFaxDecode /DecodeParms << /K 0 /EncodedByteAlign true /Columns 29 /Rows 2 >>", aligned29x2.Bytes())))
	if _, err := Open(aligned29x2PDF, Limits{MaxStreamBytes: 8, MaxInflatedBytes: 8, MaxImagePixels: 58}); err != nil {
		t.Fatalf("Open rejected valid 29x2 byte-aligned Group 3 image: %v", err)
	}
	if err := ValidateStreams(aligned29x2PDF, Limits{MaxStreamBytes: 8, MaxInflatedBytes: 7, MaxImagePixels: 58}); err == nil {
		t.Fatal("preflight failed to charge all 8 bytes of 29x2 Group 3 image")
	}

	// Same 29x2 byte-aligned Group 3 layout when row 0 has an optional EOL
	// marker ("000000000001") and row 1 omits the optional EOL must still decode
	// all 8 bytes and pass ValidateStreams.
	var optEOL29x2 bytes.Buffer
	optEOL29x2.Write(packBits("000000000001" + "1011" + "011" + "0010111")) // EOL + 4W + 4B + 21W = 26 bits (+ 6 pad zeros)
	optEOL29x2.Write(packBits("00000010"))                                  // Row 1 unmarked: 29W = 8 bits
	optEOL29x2.Write(packBits(strings.Repeat("000000000001", 6)))
	optEOL29x2PDF := pdfFile("1.4", "", "<< /Type /Catalog /Pages 2 0 R >>", "<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 29 2] /Resources << /XObject << /Im 4 0 R >> >> >>",
		string(budgetStream("/Type /XObject /Subtype /Image /Width 29 /Height 2 /BitsPerComponent 1 /ColorSpace /DeviceGray /Filter /CCITTFaxDecode /DecodeParms << /K 0 /EncodedByteAlign true /Columns 29 /Rows 2 >>", optEOL29x2.Bytes())))
	if _, err := Open(optEOL29x2PDF, Limits{MaxStreamBytes: 8, MaxInflatedBytes: 8, MaxImagePixels: 58}); err != nil {
		t.Fatalf("Open rejected 29x2 byte-aligned Group 3 image with optional first-row EOL: %v", err)
	}
	if err := ValidateStreams(optEOL29x2PDF, Limits{MaxStreamBytes: 8, MaxInflatedBytes: 7, MaxImagePixels: 58}); err == nil {
		t.Fatal("preflight failed to charge all 8 bytes of optional-EOL 29x2 Group 3 image")
	}

	// 16,000x1 striped Group 3 scanline (9,000 encoded bytes -> 2,000 decoded bytes)
	// must not trip the speculative lookahead cap during ValidateStreams or Open.
	striped16000 := packBits(strings.Repeat("000111"+"010", 8000) + strings.Repeat("000000000001", 6))
	striped16000PDF := pdfFile("1.4", "", "<< /Type /Catalog /Pages 2 0 R >>", "<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 16000 1] /Resources << /XObject << /Im 4 0 R >> >> >>",
		string(budgetStream("/Type /XObject /Subtype /Image /Width 16000 /Height 1 /BitsPerComponent 1 /ColorSpace /DeviceGray /Filter /CCITTFaxDecode /DecodeParms << /K 0 /Columns 16000 /Rows 1 >>", striped16000)))
	if _, err := Open(striped16000PDF, Limits{MaxStreamBytes: 2000, MaxInflatedBytes: 2000, MaxImagePixels: 16000}); err != nil {
		t.Fatalf("Open rejected valid 16000x1 striped Group 3 image: %v", err)
	}
	if err := ValidateStreams(striped16000PDF, Limits{MaxStreamBytes: 2000, MaxInflatedBytes: 1999, MaxImagePixels: 16000}); err == nil {
		t.Fatal("preflight failed to charge all 2000 decoded bytes of 16000x1 striped image")
	}

	// 3x1 all-black mixed-mode (/K 2, /EncodedByteAlign true) Group 3 image
	// with 6-marker tagged RTC passes Open and ValidateStreams under a 1-byte budget
	// for both /Rows 1 and overstated /Rows 2.
	black3x1 := packBits("1" + "00110101" + "10" + strings.Repeat("0000000000011", 6))
	for _, rows := range []int{1, 2} {
		dict := fmt.Sprintf("/Type /XObject /Subtype /Image /Width 3 /Height 1 /BitsPerComponent 1 /ColorSpace /DeviceGray /Filter /CCITTFaxDecode /DecodeParms << /K 2 /EncodedByteAlign true /EndOfBlock true /Columns 3 /Rows %d >>", rows)
		black3x1PDF := pdfFile("1.4", "", "<< /Type /Catalog /Pages 2 0 R >>", "<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
			"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 3 1] /Resources << /XObject << /Im 4 0 R >> >> >>",
			string(budgetStream(dict, black3x1)))
		if _, err := Open(black3x1PDF, Limits{MaxStreamBytes: 1, MaxInflatedBytes: 1, MaxImagePixels: 3}); err != nil {
			t.Fatalf("Open rejected valid 3x1 all-black mixed-mode Group 3 image (Rows=%d): %v", rows, err)
		}
	}

	// 32x2 mixed-mode (/K 2, /EncodedByteAlign true, /EndOfBlock true) images with
	// both pad=5 and pad=7 before a VR(3) second row and complete 6-marker RTC pass
	// Open and ValidateStreams for /Rows 0, 1, and 2, charging all 8 decoded bytes.
	for _, tc := range []struct {
		name string
		row0 string
	}{
		{"pad5", "1" + "00000010" + "10"},            // 29W + 3B = 11 bits (+ 5 pad zeros)
		{"pad7", "1" + "00000010" + "11" + "000111"}, // 29W + 2B + 1W = 17 bits (+ 7 pad zeros)
	} {
		var mix32x2 bytes.Buffer
		mix32x2.Write(packBits(tc.row0))
		mix32x2.Write(packBits("0" + "0000011")) // Row 1: VR(3) = 8 bits
		mix32x2.Write(packBits(strings.Repeat("0000000000011", 6)))
		for _, rows := range []int{0, 1, 2} {
			dict := fmt.Sprintf("/Type /XObject /Subtype /Image /Width 32 /Height 2 /BitsPerComponent 1 /ColorSpace /DeviceGray /Filter /CCITTFaxDecode /DecodeParms << /K 2 /EncodedByteAlign true /EndOfBlock true /Columns 32 /Rows %d >>", rows)
			mix32x2PDF := pdfFile("1.4", "", "<< /Type /Catalog /Pages 2 0 R >>", "<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
				"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 32 2] /Resources << /XObject << /Im 4 0 R >> >> >>",
				string(budgetStream(dict, mix32x2.Bytes())))
			if _, err := Open(mix32x2PDF, Limits{MaxStreamBytes: 8, MaxInflatedBytes: 8, MaxImagePixels: 64}); err != nil {
				t.Fatalf("Open rejected valid 32x2 (%s) mixed-mode Group 3 image (Rows=%d): %v", tc.name, rows, err)
			}
			if err := ValidateStreams(mix32x2PDF, Limits{MaxStreamBytes: 8, MaxInflatedBytes: 7, MaxImagePixels: 64}); err == nil {
				t.Fatalf("preflight failed to charge all 8 bytes of 32x2 (%s) mixed-mode image (Rows=%d)", tc.name, rows)
			}
		}
	}

	// 1792x2 byte-aligned Group 3 image whose row 0 has an optional EOL and whose
	// unmarked all-white row 1 begins with 0x01 ("00000001000" + "00110101") must
	// decode all 448 bytes and pass ValidateStreams.
	var optEOL1792x2 bytes.Buffer
	optEOL1792x2.Write(packBits("0000000000000001" + "00000001000" + "00110101")) // 16-bit EOL + 1792W = 35 bits (+ 5 pad zeros)
	optEOL1792x2.Write(packBits("00000001000" + "00110101"))                      // Unmarked 1792W starting with 0x01
	optEOL1792x2.Write(packBits(strings.Repeat("000000000001", 6)))
	optEOL1792x2PDF := pdfFile("1.4", "", "<< /Type /Catalog /Pages 2 0 R >>", "<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 1792 2] /Resources << /XObject << /Im 4 0 R >> >> >>",
		string(budgetStream("/Type /XObject /Subtype /Image /Width 1792 /Height 2 /BitsPerComponent 1 /ColorSpace /DeviceGray /Filter /CCITTFaxDecode /DecodeParms << /K 0 /EncodedByteAlign true /Columns 1792 /Rows 2 >>", optEOL1792x2.Bytes())))
	if _, err := Open(optEOL1792x2PDF, Limits{MaxStreamBytes: 448, MaxInflatedBytes: 448, MaxImagePixels: 3584}); err != nil {
		t.Fatalf("Open rejected valid 1792x2 byte-aligned Group 3 image with optional first-row EOL: %v", err)
	}
	if err := ValidateStreams(optEOL1792x2PDF, Limits{MaxStreamBytes: 448, MaxInflatedBytes: 447, MaxImagePixels: 3584}); err == nil {
		t.Fatal("preflight failed to charge all 448 bytes of 1792x2 Group 3 image")
	}

	// 1856x2 byte-aligned Group 3 image with a genuine 0x01-ending filled EOL
	// on row 1 and /EndOfBlock false passes Open and ValidateStreams (464 bytes).
	fixed1856x2 := packBits(
		"0000000000000001" + "00000001100" + "00110101" +
			"00000" + "00000001" +
			"0000011" + "00000001000" + "000011011010",
	)
	fixed1856x2PDF := pdfFile("1.4", "", "<< /Type /Catalog /Pages 2 0 R >>", "<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 1856 2] /Resources << /XObject << /Im 4 0 R >> >> >>",
		string(budgetStream("/Type /XObject /Subtype /Image /Width 1856 /Height 2 /BitsPerComponent 1 /ColorSpace /DeviceGray /Filter /CCITTFaxDecode /DecodeParms << /K 0 /EncodedByteAlign true /EndOfBlock false /Columns 1856 /Rows 2 >>", fixed1856x2)))
	if _, err := Open(fixed1856x2PDF, Limits{MaxStreamBytes: 464, MaxInflatedBytes: 464, MaxImagePixels: 3712}); err != nil {
		t.Fatalf("Open rejected valid 1856x2 fixed-row Group 3 image: %v", err)
	}
	if err := ValidateStreams(fixed1856x2PDF, Limits{MaxStreamBytes: 464, MaxInflatedBytes: 463, MaxImagePixels: 3712}); err == nil {
		t.Fatal("preflight failed to charge all 464 bytes of 1856x2 Group 3 image")
	}

	// 2304x2 Group 3 image with a 0x00 fill byte before its 6-EOL RTC and a
	// 2304x3 Group 3 image with an unmarked third row both pass Open and ValidateStreams.
	rows2304x2Base := packBits(
		"0000000000000001" + "000000010111" + "00110101" +
			"0000" + "00000001" +
			"01100100" + "00010110" + "00000001000" + "000011001011",
	)
	var filled2304x2 bytes.Buffer
	filled2304x2.Write(rows2304x2Base)
	filled2304x2.WriteByte(0x00)
	filled2304x2.Write(packBits(strings.Repeat("000000000001", 6)))
	filled2304x2PDF := pdfFile("1.4", "", "<< /Type /Catalog /Pages 2 0 R >>", "<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 2304 2] /Resources << /XObject << /Im 4 0 R >> >> >>",
		string(budgetStream("/Type /XObject /Subtype /Image /Width 2304 /Height 2 /BitsPerComponent 1 /ColorSpace /DeviceGray /Filter /CCITTFaxDecode /DecodeParms << /K 0 /EncodedByteAlign true /Columns 2304 /Rows 2 >>", filled2304x2.Bytes())))
	if _, err := Open(filled2304x2PDF, Limits{MaxStreamBytes: 576, MaxInflatedBytes: 576, MaxImagePixels: 4608}); err != nil {
		t.Fatalf("Open rejected valid 2304x2 Group 3 image with RTC fill: %v", err)
	}
	if err := ValidateStreams(filled2304x2PDF, Limits{MaxStreamBytes: 576, MaxInflatedBytes: 575, MaxImagePixels: 4608}); err == nil {
		t.Fatal("preflight failed to charge all 576 bytes of 2304x2 Group 3 image")
	}

	var unmarkedRow3_2304x3 bytes.Buffer
	unmarkedRow3_2304x3.Write(packBits("0000000000000001" + "000000010111" + "00110101"))
	unmarkedRow3_2304x3.Write(packBits("00000001000" + "00001011" + "000100" + "1000" + "0010" + "00111" + "0010" + "0100111" + "000000110100" + "000011001100"))
	unmarkedRow3_2304x3.Write(packBits("00000001000" + "01100101" + "00110101"))
	unmarkedRow3_2304x3.Write(packBits(strings.Repeat("000000000001", 6)))
	unmarked2304x3PDF := pdfFile("1.4", "", "<< /Type /Catalog /Pages 2 0 R >>", "<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 2304 3] /Resources << /XObject << /Im 4 0 R >> >> >>",
		string(budgetStream("/Type /XObject /Subtype /Image /Width 2304 /Height 3 /BitsPerComponent 1 /ColorSpace /DeviceGray /Filter /CCITTFaxDecode /DecodeParms << /K 0 /EncodedByteAlign true /Columns 2304 /Rows 3 >>", unmarkedRow3_2304x3.Bytes())))
	if _, err := Open(unmarked2304x3PDF, Limits{MaxStreamBytes: 864, MaxInflatedBytes: 864, MaxImagePixels: 6912}); err != nil {
		t.Fatalf("Open rejected valid 2304x3 Group 3 image with unmarked third row: %v", err)
	}
	if err := ValidateStreams(unmarked2304x3PDF, Limits{MaxStreamBytes: 864, MaxInflatedBytes: 863, MaxImagePixels: 6912}); err == nil {
		t.Fatal("preflight failed to charge all 864 bytes of 2304x3 Group 3 image")
	}

	// Bounded 2304x2 fixed-row (/EndOfBlock false, /Rows 2) image whose 49-bit final
	// scanline ends in the first bit of a 0x00 byte passes Open and ValidateStreams.
	var fixed49Bit2304x2 bytes.Buffer
	fixed49Bit2304x2.Write(rows2304x2Base)
	fixed49Bit2304x2.WriteByte(0x00)
	fixed49BitPDF := pdfFile("1.4", "", "<< /Type /Catalog /Pages 2 0 R >>", "<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 2304 2] /Resources << /XObject << /Im 4 0 R >> >> >>",
		string(budgetStream("/Type /XObject /Subtype /Image /Width 2304 /Height 2 /BitsPerComponent 1 /ColorSpace /DeviceGray /Filter /CCITTFaxDecode /DecodeParms << /K 0 /EncodedByteAlign true /EndOfBlock false /Columns 2304 /Rows 2 >>", fixed49Bit2304x2.Bytes())))
	if _, err := Open(fixed49BitPDF, Limits{MaxStreamBytes: 576, MaxInflatedBytes: 576, MaxImagePixels: 4608}); err != nil {
		t.Fatalf("Open rejected valid bounded 49-bit 2304x2 fixed-row Group 3 image: %v", err)
	}
	if err := ValidateStreams(fixed49BitPDF, Limits{MaxStreamBytes: 576, MaxInflatedBytes: 575, MaxImagePixels: 4608}); err == nil {
		t.Fatal("preflight failed to charge all 576 bytes of bounded 49-bit 2304x2 image")
	}

	// Same 49-bit 2304x2 frame with /EndOfBlock true, /Rows 2, and the RTC marker
	// omitted passes Open and ValidateStreams (charging all 576 decoded bytes).
	missingRTC49BitPDF := pdfFile("1.4", "", "<< /Type /Catalog /Pages 2 0 R >>", "<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 2304 2] /Resources << /XObject << /Im 4 0 R >> >> >>",
		string(budgetStream("/Type /XObject /Subtype /Image /Width 2304 /Height 2 /BitsPerComponent 1 /ColorSpace /DeviceGray /Filter /CCITTFaxDecode /DecodeParms << /K 0 /EncodedByteAlign true /EndOfBlock true /Columns 2304 /Rows 2 >>", fixed49Bit2304x2.Bytes())))
	if _, err := Open(missingRTC49BitPDF, Limits{MaxStreamBytes: 576, MaxInflatedBytes: 576, MaxImagePixels: 4608}); err != nil {
		t.Fatalf("Open rejected valid 2304x2 Group 3 image with omitted RTC: %v", err)
	}
	if err := ValidateStreams(missingRTC49BitPDF, Limits{MaxStreamBytes: 576, MaxInflatedBytes: 575, MaxImagePixels: 4608}); err == nil {
		t.Fatal("preflight failed to charge all 576 bytes of omitted-RTC 2304x2 image")
	}
}
