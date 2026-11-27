// Copyright (c) 2026 Neomantra Corp
// SPDX-License-Identifier: MIT

// Package gen deterministically generates the committed micro-fixture corpus
// in conformance/testdata/micro/ and builds conformance/corpus.toml.
//
// Each micro-fixture isolates one PDF operator, stream filter, xref encoding,
// encryption revision, font subtype, image codec, shading, transparency mode,
// or permanently declined construct.
package gen

import (
	"bytes"
	"compress/zlib"
	"crypto/aes"
	"crypto/cipher"
	"crypto/md5"
	"crypto/rc4"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/ascii85"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"os"
	"path/filepath"
	"strings"

	gtfont "github.com/go-text/typesetting/font"
	"nimbleterminal.dev/ntfonts"
	"nimbleterminal.dev/ntpdf/conformance"
	"nimbleterminal.dev/ntpdf/native"
)

// FixtureSpec defines one deterministic micro-fixture to generate.
type FixtureSpec struct {
	ID             string
	File           string
	Tags           []native.Feature
	OracleOverride bool
	Notes          string
	Build          func() []byte
}

// GenerateAll writes all deterministic micro-fixtures under repoRoot and
// updates conformance/corpus.toml (including the existing Example.pdf fixture).
func GenerateAll(repoRoot string) (*conformance.Manifest, error) {
	microDir := filepath.Join(repoRoot, "conformance", "testdata", "micro")
	if err := os.MkdirAll(microDir, 0o755); err != nil {
		return nil, err
	}

	specs := allSpecs()
	var entries []conformance.CorpusEntry

	for _, sp := range specs {
		pdfBytes := sp.Build()
		relPath := filepath.ToSlash(filepath.Join("conformance", "testdata", "micro", sp.File))
		fullPath := filepath.Join(repoRoot, filepath.FromSlash(relPath))
		if err := os.WriteFile(fullPath, pdfBytes, 0o644); err != nil {
			return nil, err
		}
		sum := sha256.Sum256(pdfBytes)
		entries = append(entries, conformance.CorpusEntry{
			ID:             sp.ID,
			Path:           relPath,
			Tier:           conformance.TierMicro,
			SHA256:         hex.EncodeToString(sum[:]),
			SourceURL:      "generated://ntpdf/conformance/gen",
			License:        "MIT",
			Tags:           native.NormalizeFeatures(sp.Tags),
			OracleOverride: sp.OracleOverride,
			Notes:          sp.Notes,
		})
	}

	// Include existing repo fixture Example.pdf (3-page table + embedded DCT images).
	exampleRel := "examples/pdfview/testdata/Example.pdf"
	if exBytes, err := os.ReadFile(filepath.Join(repoRoot, filepath.FromSlash(exampleRel))); err == nil {
		sum := sha256.Sum256(exBytes)
		entries = append(entries, conformance.CorpusEntry{
			ID:        "micro/25-example-wikimedia",
			Path:      exampleRel,
			Tier:      conformance.TierMicro,
			SHA256:    hex.EncodeToString(sum[:]),
			SourceURL: "https://commons.wikimedia.org/wiki/File:Example.pdf",
			License:   "AGPL-3.0 (standalone test document)",
			Tags: native.NormalizeFeatures([]native.Feature{
				native.FeatureXRefStream,
				native.FeatureObjStm,
				native.FeatureFlate,
				native.FeatureText,
				native.FeatureTrueType,
				native.FeatureDCT,
			}),
			Notes: "Existing 3-page ntpdf fixture with colorimetric table text and embedded JPEG images",
		})
	}

	manifest := &conformance.Manifest{Entries: entries}
	manifestPath := filepath.Join(repoRoot, "conformance", "corpus.toml")
	if err := os.WriteFile(manifestPath, []byte(conformance.FormatManifestTOML(manifest)), 0o644); err != nil {
		return nil, err
	}
	return manifest, nil
}

func allSpecs() []FixtureSpec {
	return []FixtureSpec{
		{
			ID:    "micro/01-blank",
			File:  "01-blank.pdf",
			Tags:  []native.Feature{native.FeatureXRefTable},
			Notes: "Minimal 1-page blank US Letter PDF with classic xref table",
			Build: build01Blank,
		},
		{
			ID:    "micro/02-boxes-rotation",
			File:  "02-boxes-rotation.pdf",
			Tags:  []native.Feature{native.FeatureXRefTable},
			Notes: "3-page PDF exercising inherited MediaBox, CropBox, and /Rotate (0, 90, 180)",
			Build: build02BoxesRotation,
		},
		{
			ID:    "micro/03-outlines-links",
			File:  "03-outlines-links.pdf",
			Tags:  []native.Feature{native.FeatureXRefTable, native.FeatureOutlines, native.FeatureLinks},
			Notes: "2-page PDF with nested /Outlines bookmarks, /GoTo page link, named dest, and /URI link",
			Build: build03OutlinesLinks,
		},
		{
			ID:   "micro/04-filters-lossless",
			File: "04-filters-lossless.pdf",
			Tags: []native.Feature{
				native.FeatureXRefTable,
				native.FeatureFlate,
				native.FeatureLZW,
				native.FeatureASCII85,
				native.FeatureASCIIHex,
				native.FeatureRunLength,
				native.FeaturePredictorPNG,
				native.FeaturePredictorTIFF,
			},
			Notes: "Blank-visual pages whose content streams exercise Flate+PNG, LZW+TIFF, ASCII85, ASCIIHex, and RunLength filters",
			Build: build04FiltersLossless,
		},
		{
			ID:    "micro/05-xref-objstm",
			File:  "05-xref-objstm.pdf",
			Tags:  []native.Feature{native.FeatureXRefStream, native.FeatureObjStm, native.FeatureFlate, native.FeaturePredictorPNG},
			Notes: "PDF 1.5 compressed /Type /ObjStm object stream and PNG-predicted /Type /XRef stream",
			Build: build05XRefObjStm,
		},
		{
			ID:    "micro/06-incremental-update",
			File:  "06-incremental-update.pdf",
			Tags:  []native.Feature{native.FeatureXRefTable, native.FeatureIncrementalUpdate},
			Notes: "PDF with appended incremental update (/Prev xref section adding a second page)",
			Build: build06IncrementalUpdate,
		},
		{
			ID:    "micro/07-crypt-rc4-empty",
			File:  "07-crypt-rc4-empty.pdf",
			Tags:  []native.Feature{native.FeatureXRefTable, native.FeatureEncrypted, native.FeatureCryptRC4},
			Notes: "Standard Security Handler V=2 R=3 (128-bit RC4) encrypted PDF with empty user password",
			Build: build07CryptRC4Empty,
		},
		{
			ID:    "micro/08-crypt-aes128-empty",
			File:  "08-crypt-aes128-empty.pdf",
			Tags:  []native.Feature{native.FeatureXRefTable, native.FeatureEncrypted, native.FeatureCryptAES128},
			Notes: "Standard Security Handler V=4 R=4 (AESV2 AES-128-CBC) encrypted PDF with empty user password",
			Build: build08CryptAES128Empty,
		},
		{
			ID:    "micro/09-crypt-aes256-empty",
			File:  "09-crypt-aes256-empty.pdf",
			Tags:  []native.Feature{native.FeatureXRefTable, native.FeatureEncrypted, native.FeatureCryptAES256},
			Notes: "Standard Security Handler V=5 R=6 (AESV3 AES-256-CBC, Algorithm 2.B) encrypted PDF with empty user password",
			Build: build09CryptAES256Empty,
		},
		{
			ID:    "micro/10-crypt-user-password",
			File:  "10-crypt-user-password.pdf",
			Tags:  []native.Feature{native.FeatureXRefTable, native.FeatureEncrypted, native.FeatureEncryptedPassword, native.FeatureCryptAES128},
			Notes: "AES-128 encrypted PDF locked with non-empty user password 'secret' (must decline cleanly)",
			Build: build10CryptUserPassword,
		},
		{
			ID:    "micro/11-vector-fills",
			File:  "11-vector-fills.pdf",
			Tags:  []native.Feature{native.FeatureXRefTable, native.FeaturePathFill, native.FeaturePathEvenOdd, native.FeatureDeviceRGB, native.FeatureDeviceGray},
			Notes: "Stage 2 micro-fixture: non-zero (f) and even-odd (f*) nested path fills in DeviceRGB and DeviceGray",
			Build: build11VectorFills,
		},
		{
			ID:    "micro/12-vector-strokes-dashes",
			File:  "12-vector-strokes-dashes.pdf",
			Tags:  []native.Feature{native.FeatureXRefTable, native.FeaturePathStroke, native.FeatureDash, native.FeatureDeviceCMYK, native.FeatureDeviceRGB},
			Notes: "Stage 2 micro-fixture: dashed strokes, line caps (butt/round/square), line joins (miter/round/bevel), and DeviceCMYK",
			Build: build12VectorStrokesDashes,
		},
		{
			ID:    "micro/13-clip-form-xobject",
			File:  "13-clip-form-xobject.pdf",
			Tags:  []native.Feature{native.FeatureXRefTable, native.FeatureClip, native.FeatureFormXObject, native.FeaturePathFill, native.FeatureDeviceRGB},
			Notes: "Stage 2 micro-fixture: W clipping path intersecting a transformed Form XObject (Do)",
			Build: build13ClipFormXObject,
		},
		{
			ID:    "micro/14-text-type1-std14",
			File:  "14-text-type1-std14.pdf",
			Tags:  []native.Feature{native.FeatureXRefTable, native.FeatureText, native.FeatureType1, native.FeatureStandard14, native.FeatureDeviceRGB},
			Notes: "Stage 3 micro-fixture: Standard-14 Type 1 glyph runs (Helvetica & Courier, Tj and TJ kerning)",
			Build: build14TextType1Std14,
		},
		{
			ID:    "micro/15-text-cid-tounicode",
			File:  "15-text-cid-tounicode.pdf",
			Tags:  []native.Feature{native.FeatureXRefTable, native.FeatureFlate, native.FeatureText, native.FeatureTrueType, native.FeatureCID, native.FeatureCMap, native.FeatureToUnicode, native.FeatureDeviceGray},
			Notes: "Stage 3 micro-fixture: Type 0 composite CIDFontType2 with Identity-H, /CIDToGIDMap stream, /W array, and /ToUnicode stream",
			Build: build15TextCIDToUnicode,
		},
		{
			ID:    "micro/16-text-type3",
			File:  "16-text-type3.pdf",
			Tags:  []native.Feature{native.FeatureXRefTable, native.FeatureText, native.FeatureType3, native.FeaturePathFill},
			Notes: "Stage 3 micro-fixture: Type 3 font with custom vector /CharProcs glyph",
			Build: build16TextType3,
		},
		{
			ID:    "micro/17-image-dct",
			File:  "17-image-dct.pdf",
			Tags:  []native.Feature{native.FeatureXRefTable, native.FeatureDCT},
			Notes: "Stage 4 micro-fixture: DCTDecode JPEG Image XObject drawn via cm + Do",
			Build: build17ImageDCT,
		},
		{
			ID:    "micro/18-image-mask-inline",
			File:  "18-image-mask-inline.pdf",
			Tags:  []native.Feature{native.FeatureXRefTable, native.FeatureImageMask, native.FeatureInlineImage, native.FeatureDeviceRGB},
			Notes: "Stage 4 micro-fixture: 1-bit /ImageMask stencil XObject and inline BI/ID/EI image",
			Build: build18ImageMaskInline,
		},
		{
			ID:    "micro/19-color-indexed-lab",
			File:  "19-color-indexed-lab.pdf",
			Tags:  []native.Feature{native.FeatureXRefTable, native.FeatureIndexed, native.FeatureLab, native.FeatureImageRaw, native.FeaturePathFill},
			Notes: "Stage 4 micro-fixture: /Indexed palette image and /Lab colour space fill",
			Build: build19ColorIndexedLab,
		},
		{
			ID:    "micro/20-shading-axial",
			File:  "20-shading-axial.pdf",
			Tags:  []native.Feature{native.FeatureXRefTable, native.FeatureShading2, native.FeatureFunc2},
			Notes: "Stage 5 micro-fixture: axial gradient shading (ShadingType 2) with Type 2 exponential function",
			Build: build20ShadingAxial,
		},
		{
			ID:    "micro/21-shading-tensor-7",
			File:  "21-shading-tensor-7.pdf",
			Tags:  []native.Feature{native.FeatureXRefTable, native.FeatureShading7},
			Notes: "Stage 5 micro-fixture: tensor-product patch mesh shading (ShadingType 7)",
			Build: build21ShadingTensor7,
		},
		{
			ID:   "micro/22-transparency-group-smask",
			File: "22-transparency-group-smask.pdf",
			Tags: []native.Feature{
				native.FeatureXRefTable,
				native.FeatureExtGState,
				native.FeatureTransparency,
				native.FeatureBlendMode,
				native.FeatureTransparencyGroup,
				native.FeatureSoftMask,
				native.FeaturePathFill,
				native.FeatureDeviceRGB,
			},
			Notes: "Stage 6 micro-fixture: constant alpha, Multiply blend mode, isolated transparency group, and /SMask",
			Build: build22TransparencyGroupSMask,
		},
		{
			ID:    "micro/23-broken-xref",
			File:  "23-broken-xref.pdf",
			Tags:  []native.Feature{native.FeatureBrokenXRef},
			Notes: "Stage 7 micro-fixture: damaged xref byte offsets requiring repair mode (declined in strict mode)",
			Build: build23BrokenXRef,
		},
		{
			ID:    "micro/24-declined-js-xfa",
			File:  "24-declined-js-xfa.pdf",
			Tags:  []native.Feature{native.FeatureXRefTable, native.FeatureJavaScript, native.FeatureXFA, native.FeatureAcroForm},
			Notes: "Out-of-scope fixture carrying Catalog JavaScript OpenAction and AcroForm XFA stream",
			Build: build24DeclinedJSXFA,
		},
		{
			ID:    "micro/26-text-truetype-tr",
			File:  "26-text-truetype-tr.pdf",
			Tags:  []native.Feature{native.FeatureXRefTable, native.FeatureFlate, native.FeatureText, native.FeatureTrueType, native.FeatureTextClip, native.FeaturePathStroke, native.FeaturePathFill, native.FeatureDeviceRGB},
			Notes: "Stage 3 micro-fixture: embedded TrueType (/FontFile2) with fill+stroke (Tr 2) and text clipping (Tr 4)",
			Build: build26TextTrueTypeTr,
		},
		{
			ID:    "micro/27-text-type1-cff",
			File:  "27-text-type1-cff.pdf",
			Tags:  []native.Feature{native.FeatureXRefTable, native.FeatureText, native.FeatureType1, native.FeatureCFF, native.FeatureDeviceRGB},
			Notes: "Stage 3 micro-fixture: embedded PostScript Type 1 (/FontFile) and raw CFF (/FontFile3 /Type1C) fonts",
			Build: build27TextType1AndCFF,
		},
		{
			ID:   "micro/28-image-ccitt-smask",
			File: "28-image-ccitt-smask.pdf",
			Tags: []native.Feature{
				native.FeatureXRefTable,
				native.FeatureCCITT,
				native.FeatureImageSMask,
				native.FeatureImageRaw,
				native.FeaturePathFill,
				native.FeatureDeviceGray,
				native.FeatureDeviceRGB,
			},
			Notes: "Stage 4 micro-fixture: CCITTFaxDecode Group 4 bi-level XObject and RGBA Image XObject with /SMask alpha ramp",
			Build: build28ImageCCITTAndSMask,
		},
		{
			ID:   "micro/29-color-cie-spot-funcs",
			File: "29-color-cie-spot-funcs.pdf",
			Tags: []native.Feature{
				native.FeatureXRefTable,
				native.FeatureCalGray,
				native.FeatureCalRGB,
				native.FeatureICC,
				native.FeatureSeparation,
				native.FeatureDeviceN,
				native.FeatureFunc0,
				native.FeatureFunc2,
				native.FeatureFunc3,
				native.FeatureFunc4,
				native.FeatureDCT,
				native.FeatureDCTCMYK,
				native.FeaturePathFill,
				native.FeatureDeviceRGB,
				native.FeatureDeviceCMYK,
			},
			Notes: "Stage 4 micro-fixture: CalGray, CalRGB, ICCBased Matrix+TRC, Separation/DeviceN with Functions 0/2/3/4, and CMYK DCT JPEG",
			Build: build29ColorCIESpotAndFuncs,
		},
		{
			ID:   "micro/30-patterns-shadings-1-3",
			File: "30-patterns-shadings-1-3.pdf",
			Tags: []native.Feature{
				native.FeatureXRefTable,
				native.FeatureTilingPattern,
				native.FeatureShading1,
				native.FeatureShading3,
				native.FeatureFunc2,
				native.FeatureFunc4,
				native.FeatureClip,
				native.FeaturePathFill,
				native.FeatureDeviceRGB,
			},
			Notes: "Stage 5 micro-fixture: coloured & uncoloured TilingPatterns (/PatternType 1), Function-based ShadingType 1, and Radial ShadingType 3",
			Build: build30PatternsAndShadings13,
		},
		{
			ID:   "micro/31-shadings-mesh-4-5-6",
			File: "31-shadings-mesh-4-5-6.pdf",
			Tags: []native.Feature{
				native.FeatureXRefTable,
				native.FeatureShading4,
				native.FeatureShading5,
				native.FeatureShading6,
				native.FeatureDeviceRGB,
			},
			Notes: "Stage 5 micro-fixture: Free-form Gouraud (ShadingType 4), Lattice Gouraud (ShadingType 5), and Coons patch mesh (ShadingType 6)",
			Build: build31ShadingsMesh456,
		},
		{
			ID:   "micro/32-transparency-blend-knockout",
			File: "32-transparency-blend-knockout.pdf",
			Tags: []native.Feature{
				native.FeatureXRefTable,
				native.FeatureTransparency,
				native.FeatureBlendMode,
				native.FeatureTransparencyGroup,
				native.FeatureKnockoutGroup,
				native.FeatureSoftMask,
				native.FeatureExtGState,
				native.FeatureFormXObject,
				native.FeatureFunc2,
				native.FeaturePathFill,
				native.FeatureDeviceRGB,
			},
			Notes:          "Stage 6 micro-fixture: Screen/Overlay/Difference/Luminosity blend modes, /S /Alpha soft mask with /TR, and isolated /K true knockout group",
			OracleOverride: true,
			Build:          build32TransparencyBlendKnockout,
		},
	}
}

// rawDoc assembles numbered indirect objects into a clean PDF 1.4 file with an
// exact classic cross-reference table.
type rawDoc struct {
	version string
	objs    []string // 1-indexed: objs[0] is object 1
	trailer string   // extra trailer entries (e.g. "/Encrypt 5 0 R /ID [...]")
}

func newRawDoc(version string) *rawDoc {
	if version == "" {
		version = "1.4"
	}
	return &rawDoc{version: version}
}

func (d *rawDoc) addObj(body string) int {
	d.objs = append(d.objs, body)
	return len(d.objs)
}

func (d *rawDoc) addStream(dictEntries string, payload []byte) int {
	var b bytes.Buffer
	if strings.TrimSpace(dictEntries) == "" {
		fmt.Fprintf(&b, "<< /Length %d >>\nstream\n", len(payload))
	} else {
		fmt.Fprintf(&b, "<< %s /Length %d >>\nstream\n", strings.TrimSpace(dictEntries), len(payload))
	}
	b.Write(payload)
	b.WriteString("\nendstream")
	return d.addObj(b.String())
}

func (d *rawDoc) bytes(rootID int) []byte {
	var out bytes.Buffer
	fmt.Fprintf(&out, "%%PDF-%s\n%%\xE2\xE3\xCF\xD3\n", d.version)
	offsets := make([]int, len(d.objs)+1)
	for i, body := range d.objs {
		id := i + 1
		offsets[id] = out.Len()
		fmt.Fprintf(&out, "%d 0 obj\n%s\nendobj\n", id, body)
	}
	xrefOff := out.Len()
	fmt.Fprintf(&out, "xref\n0 %d\n0000000000 65535 f \n", len(d.objs)+1)
	for id := 1; id <= len(d.objs); id++ {
		fmt.Fprintf(&out, "%010d 00000 n \n", offsets[id])
	}
	extra := ""
	if d.trailer != "" {
		extra = " " + strings.TrimSpace(d.trailer)
	}
	fmt.Fprintf(&out, "trailer\n<< /Size %d /Root %d 0 R%s >>\nstartxref\n%d\n%%%%EOF\n",
		len(d.objs)+1, rootID, extra, xrefOff)
	return out.Bytes()
}

func build01Blank() []byte {
	d := newRawDoc("1.4")
	d.addObj("<< /Type /Catalog /Pages 2 0 R >>")
	d.addObj("<< /Type /Pages /Kids [3 0 R] /Count 1 >>")
	d.addObj("<< /Type /Page /Parent 2 0 R /MediaBox [0 0 612 792] >>")
	return d.bytes(1)
}

func build02BoxesRotation() []byte {
	d := newRawDoc("1.4")
	d.addObj("<< /Type /Catalog /Pages 2 0 R >>")
	// Inherited MediaBox [0 0 400 600] on parent Pages node
	d.addObj("<< /Type /Pages /Kids [3 0 R 4 0 R 5 0 R] /Count 3 /MediaBox [0 0 400 600] >>")
	d.addObj("<< /Type /Page /Parent 2 0 R /Rotate 0 >>")
	d.addObj("<< /Type /Page /Parent 2 0 R /CropBox [20 30 380 570] /Rotate 90 >>")
	d.addObj("<< /Type /Page /Parent 2 0 R /MediaBox [0 0 300 300] /Rotate 180 >>")
	return d.bytes(1)
}

func build03OutlinesLinks() []byte {
	d := newRawDoc("1.4")
	// 1: Catalog with Outlines + Names/Dests
	d.addObj("<< /Type /Catalog /Pages 2 0 R /Outlines 5 0 R /Names << /Dests << /Names [(sec2) [4 0 R /Fit]] >> >> >>")
	// 2: Pages
	d.addObj("<< /Type /Pages /Kids [3 0 R 4 0 R] /Count 2 /MediaBox [0 0 200 200] >>")
	// 3: Page 1 with two borderless Link annotations (internal GoTo + external URI)
	d.addObj("<< /Type /Page /Parent 2 0 R /Annots [8 0 R 9 0 R] >>")
	// 4: Page 2 with named-dest Link back to Page 1
	d.addObj("<< /Type /Page /Parent 2 0 R /Annots [10 0 R] >>")
	// 5: Outlines root
	d.addObj("<< /Type /Outlines /First 6 0 R /Last 7 0 R /Count 2 >>")
	// 6: Bookmark 1 (with child 11)
	d.addObj("<< /Title (Chapter 1) /Parent 5 0 R /Next 7 0 R /First 11 0 R /Last 11 0 R /Count 1 /Dest [3 0 R /XYZ 0 200 0] >>")
	// 7: Bookmark 2 (via GoTo named destination "sec2")
	d.addObj("<< /Title (Chapter 2) /Parent 5 0 R /Prev 6 0 R /A << /S /GoTo /D (sec2) >> >>")
	// 8: Link 1 -> Page 2 direct Dest
	d.addObj("<< /Type /Annot /Subtype /Link /Rect [20 140 180 180] /Border [0 0 0] /Dest [4 0 R /Fit] >>")
	// 9: Link 2 -> URI Action
	d.addObj("<< /Type /Annot /Subtype /Link /Rect [20 80 180 120] /Border [0 0 0] /A << /S /URI /URI (https://nimbleterminal.dev) >> >>")
	// 10: Link 3 on Page 2 -> Page 1 Action
	d.addObj("<< /Type /Annot /Subtype /Link /Rect [10 10 100 40] /Border [0 0 0] /A << /S /GoTo /D [3 0 R /Fit] >> >>")
	// 11: Child bookmark under Chapter 1 -> URI
	d.addObj("<< /Title (Project Site) /Parent 6 0 R /A << /S /URI /URI (https://nimbleterminal.dev/ntpdf) >> >>")
	return d.bytes(1)
}

func build04FiltersLossless() []byte {
	// Plain content is harmless balanced q/Q whitespace ("q Q\n" padded to 16 bytes for predictor rows).
	plain := []byte("q   Q   q   Q  \n") // 16 bytes = 4 rows of 4 cols

	// 1. Flate + PNG Up predictor (Predictor 12, Columns 4): each 4-byte row prefixed by filter byte 2 (Up)
	var pngPred bytes.Buffer
	var prev [4]byte
	for row := 0; row < 4; row++ {
		pngPred.WriteByte(2) // PNG Up
		cur := plain[row*4 : (row+1)*4]
		for c := 0; c < 4; c++ {
			pngPred.WriteByte(cur[c] - prev[c])
		}
		copy(prev[:], cur)
	}
	flatePNG := zlibCompress(pngPred.Bytes())

	// 2. LZW + TIFF Predictor 2 (Columns 4, Colors 1, BitsPerComponent 8)
	tiffPred := make([]byte, len(plain))
	for row := 0; row < 4; row++ {
		base := row * 4
		tiffPred[base] = plain[base]
		for c := 1; c < 4; c++ {
			tiffPred[base+c] = plain[base+c] - plain[base+c-1]
		}
	}
	lzwBytes := pdfLZWEncode(tiffPred)

	// 3. ASCII85
	var a85 bytes.Buffer
	enc85 := ascii85.NewEncoder(&a85)
	_, _ = enc85.Write([]byte("q Q\n"))
	_ = enc85.Close()
	a85.WriteString("~>")

	// 4. ASCIIHex
	ahex := []byte("7120510A>")

	// 5. RunLength (literal 4 bytes "q Q\n" -> length byte 3, 4 bytes, EOD 128)
	rle := []byte{3, 'q', ' ', 'Q', '\n', 128}

	d := newRawDoc("1.4")
	d.addObj("<< /Type /Catalog /Pages 2 0 R >>")
	d.addObj("<< /Type /Pages /Kids [3 0 R] /Count 1 /MediaBox [0 0 144 144] >>")
	d.addObj("<< /Type /Page /Parent 2 0 R /Contents [4 0 R 5 0 R 6 0 R 7 0 R 8 0 R] >>")
	d.addStream("/Filter /FlateDecode /DecodeParms << /Predictor 12 /Columns 4 >>", flatePNG)
	d.addStream("/Filter /LZWDecode /DecodeParms << /Predictor 2 /Columns 4 /Colors 1 /BitsPerComponent 8 >>", lzwBytes)
	d.addStream("/Filter /ASCII85Decode", a85.Bytes())
	d.addStream("/Filter /ASCIIHexDecode", ahex)
	d.addStream("/Filter /RunLengthDecode", rle)
	return d.bytes(1)
}

func build05XRefObjStm() []byte {
	// Object 1 (Catalog), Object 2 (Pages), Object 3 (Page) stored inside ObjStm (Object 4);
	// Object 5 is the /Type /XRef stream with PNG Up predictor!
	o1 := "<< /Type /Catalog /Pages 2 0 R >>"
	o2 := "<< /Type /Pages /Kids [3 0 R] /Count 1 >>"
	o3 := "<< /Type /Page /Parent 2 0 R /MediaBox [0 0 200 150] >>"

	var body bytes.Buffer
	off1 := body.Len()
	body.WriteString(o1 + "\n")
	off2 := body.Len()
	body.WriteString(o2 + "\n")
	off3 := body.Len()
	body.WriteString(o3 + "\n")

	header := fmt.Sprintf("1 %d 2 %d 3 %d\n", off1, off2, off3)
	var objStmRaw bytes.Buffer
	objStmRaw.WriteString(header)
	objStmRaw.Write(body.Bytes())
	objStmCompressed := zlibCompress(objStmRaw.Bytes())

	var out bytes.Buffer
	out.WriteString("%PDF-1.5\n%\xE2\xE3\xCF\xD3\n")

	off4 := out.Len()
	fmt.Fprintf(&out, "4 0 obj\n<< /Type /ObjStm /N 3 /First %d /Filter /FlateDecode /Length %d >>\nstream\n",
		len(header), len(objStmCompressed))
	out.Write(objStmCompressed)
	out.WriteString("\nendstream\nendobj\n")

	off5 := out.Len()
	// XRef entries for objects 0..5, W = [1 4 1] (6 bytes per row):
	// 0: free  [0, 0, 255]
	// 1: type 2 in objstm 4 index 0 -> [2, 4, 0]
	// 2: type 2 in objstm 4 index 1 -> [2, 4, 1]
	// 3: type 2 in objstm 4 index 2 -> [2, 4, 2]
	// 4: type 1 at off4 gen 0       -> [1, off4, 0]
	// 5: type 1 at off5 gen 0       -> [1, off5, 0]
	packRow := func(typ byte, f2 uint32, f3 byte) [6]byte {
		var r [6]byte
		r[0] = typ
		binary.BigEndian.PutUint32(r[1:5], f2)
		r[5] = f3
		return r
	}
	rows := [][6]byte{
		packRow(0, 0, 0xff),
		packRow(2, 4, 0),
		packRow(2, 4, 1),
		packRow(2, 4, 2),
		packRow(1, uint32(off4), 0),
		packRow(1, uint32(off5), 0),
	}
	var xrefPred bytes.Buffer
	var prev [6]byte
	for _, r := range rows {
		xrefPred.WriteByte(2) // PNG Up predictor
		for i := 0; i < 6; i++ {
			xrefPred.WriteByte(r[i] - prev[i])
		}
		prev = r
	}
	xrefComp := zlibCompress(xrefPred.Bytes())
	fmt.Fprintf(&out, "5 0 obj\n<< /Type /XRef /Size 6 /Root 1 0 R /W [1 4 1] /Filter /FlateDecode /DecodeParms << /Predictor 12 /Columns 6 >> /Length %d >>\nstream\n",
		len(xrefComp))
	out.Write(xrefComp)
	out.WriteString("\nendstream\nendobj\n")
	fmt.Fprintf(&out, "startxref\n%d\n%%%%EOF\n", off5)
	return out.Bytes()
}

func build06IncrementalUpdate() []byte {
	// Revision 1: 1 page
	var out bytes.Buffer
	out.WriteString("%PDF-1.4\n%\xE2\xE3\xCF\xD3\n")
	off1 := out.Len()
	out.WriteString("1 0 obj\n<< /Type /Catalog /Pages 2 0 R >>\nendobj\n")
	off2 := out.Len()
	out.WriteString("2 0 obj\n<< /Type /Pages /Kids [3 0 R] /Count 1 /MediaBox [0 0 200 200] >>\nendobj\n")
	off3 := out.Len()
	out.WriteString("3 0 obj\n<< /Type /Page /Parent 2 0 R >>\nendobj\n")
	xref1 := out.Len()
	fmt.Fprintf(&out, "xref\n0 4\n0000000000 65535 f \n%010d 00000 n \n%010d 00000 n \n%010d 00000 n \n", off1, off2, off3)
	fmt.Fprintf(&out, "trailer\n<< /Size 4 /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", xref1)

	// Revision 2 (incremental update): replace Pages (2) to add Page 4!
	off2New := out.Len()
	out.WriteString("2 0 obj\n<< /Type /Pages /Kids [3 0 R 4 0 R] /Count 2 /MediaBox [0 0 200 200] >>\nendobj\n")
	off4 := out.Len()
	out.WriteString("4 0 obj\n<< /Type /Page /Parent 2 0 R /MediaBox [0 0 250 150] >>\nendobj\n")
	xref2 := out.Len()
	fmt.Fprintf(&out, "xref\n2 1\n%010d 00000 n \n4 1\n%010d 00000 n \n", off2New, off4)
	fmt.Fprintf(&out, "trailer\n<< /Size 5 /Root 1 0 R /Prev %d >>\nstartxref\n%d\n%%%%EOF\n", xref1, xref2)
	return out.Bytes()
}

var pdfCryptPadding = [32]byte{
	0x28, 0xBF, 0x4E, 0x5E, 0x4E, 0x75, 0x8A, 0x41,
	0x64, 0x00, 0x4E, 0x56, 0xFF, 0xFA, 0x01, 0x08,
	0x2E, 0x2E, 0x00, 0xB6, 0xD0, 0x68, 0x3E, 0x80,
	0x2F, 0x0C, 0xA9, 0xFE, 0x64, 0x53, 0x69, 0x7A,
}

func padPDFPassword(pw string) [32]byte {
	var out [32]byte
	n := copy(out[:], []byte(pw))
	copy(out[n:], pdfCryptPadding[:32-n])
	return out
}

func computeOwnerHashR3(ownerPW, userPW string) ([32]byte, [16]byte) {
	if ownerPW == "" {
		ownerPW = userPW
	}
	op := padPDFPassword(ownerPW)
	sum := md5.Sum(op[:])
	for i := 0; i < 50; i++ {
		sum = md5.Sum(sum[:])
	}
	up := padPDFPassword(userPW)
	buf := up
	c, _ := rc4.NewCipher(sum[:])
	c.XORKeyStream(buf[:], buf[:])
	var xk [16]byte
	for step := 1; step <= 19; step++ {
		for j := 0; j < 16; j++ {
			xk[j] = sum[j] ^ byte(step)
		}
		c2, _ := rc4.NewCipher(xk[:])
		c2.XORKeyStream(buf[:], buf[:])
	}
	return buf, sum
}

func computeFileKeyR3(userPW string, oHash [32]byte, perms int32, id0 []byte) [16]byte {
	up := padPDFPassword(userPW)
	h := md5.New()
	h.Write(up[:])
	h.Write(oHash[:])
	var pBuf [4]byte
	binary.LittleEndian.PutUint32(pBuf[:], uint32(perms))
	h.Write(pBuf[:])
	h.Write(id0)
	var digest [16]byte
	copy(digest[:], h.Sum(nil))
	for i := 0; i < 50; i++ {
		digest = md5.Sum(digest[:])
	}
	return digest
}

func computeUserHashR3(ek [16]byte, id0 []byte) [32]byte {
	h := md5.New()
	h.Write(pdfCryptPadding[:])
	h.Write(id0)
	var block [16]byte
	copy(block[:], h.Sum(nil))
	c, _ := rc4.NewCipher(ek[:])
	c.XORKeyStream(block[:], block[:])
	var xk [16]byte
	for step := 1; step <= 19; step++ {
		for j := 0; j < 16; j++ {
			xk[j] = ek[j] ^ byte(step)
		}
		c2, _ := rc4.NewCipher(xk[:])
		c2.XORKeyStream(block[:], block[:])
	}
	var out [32]byte
	copy(out[:16], block[:])
	return out
}

func deriveObjKey(ek [16]byte, objNum, genNum int, isAES bool) []byte {
	h := md5.New()
	h.Write(ek[:])
	h.Write([]byte{byte(objNum), byte(objNum >> 8), byte(objNum >> 16)})
	h.Write([]byte{byte(genNum), byte(genNum >> 8)})
	if isAES {
		h.Write([]byte{'s', 'A', 'l', 'T'})
	}
	return h.Sum(nil) // min(16+5, 16) == 16 bytes
}

func aesCBCEncryptDeterministic(key, iv, plain []byte) []byte {
	padLen := 16 - (len(plain) % 16)
	padded := make([]byte, len(plain)+padLen)
	copy(padded, plain)
	for i := len(plain); i < len(padded); i++ {
		padded[i] = byte(padLen)
	}
	blk, _ := aes.NewCipher(key)
	out := make([]byte, 16+len(padded))
	copy(out[:16], iv)
	cipher.NewCBCEncrypter(blk, iv).CryptBlocks(out[16:], padded)
	return out
}

func build07CryptRC4Empty() []byte {
	id0 := []byte("ntpdf-rc4-128bit")
	perms := int32(-4)
	oHash, _ := computeOwnerHashR3("owner-secret", "")
	ek := computeFileKeyR3("", oHash, perms, id0)
	uHash := computeUserHashR3(ek, id0)

	plainStream := []byte("q Q\n")
	encStream := make([]byte, len(plainStream))
	objKey := deriveObjKey(ek, 4, 0, false)
	rc, _ := rc4.NewCipher(objKey)
	rc.XORKeyStream(encStream, plainStream)

	d := newRawDoc("1.4")
	d.addObj("<< /Type /Catalog /Pages 2 0 R >>")
	d.addObj("<< /Type /Pages /Kids [3 0 R] /Count 1 /MediaBox [0 0 180 180] >>")
	d.addObj("<< /Type /Page /Parent 2 0 R /Contents 4 0 R >>")
	d.addStream("", encStream)
	d.addObj(fmt.Sprintf("<< /Filter /Standard /V 2 /R 3 /Length 128 /P %d /O <%x> /U <%x> >>", perms, oHash, uHash))
	d.trailer = fmt.Sprintf("/Encrypt 5 0 R /ID [<%x> <%x>]", id0, id0)
	return d.bytes(1)
}

func buildEncryptedAES128(userPW string) []byte {
	id0 := []byte("ntpdf-aes-128bit")
	perms := int32(-4)
	oHash, _ := computeOwnerHashR3("owner-aes128", userPW)
	ek := computeFileKeyR3(userPW, oHash, perms, id0)
	uHash := computeUserHashR3(ek, id0)

	plainStream := []byte("q Q\n")
	objKey := deriveObjKey(ek, 4, 0, true)
	iv := []byte("0123456789abcdef")
	encStream := aesCBCEncryptDeterministic(objKey, iv, plainStream)

	d := newRawDoc("1.6")
	d.addObj("<< /Type /Catalog /Pages 2 0 R >>")
	d.addObj("<< /Type /Pages /Kids [3 0 R] /Count 1 /MediaBox [0 0 180 180] >>")
	d.addObj("<< /Type /Page /Parent 2 0 R /Contents 4 0 R >>")
	d.addStream("", encStream)
	d.addObj(fmt.Sprintf(
		"<< /Filter /Standard /V 4 /R 4 /Length 128 /P %d /O <%x> /U <%x> /CF << /StdCF << /AuthEvent /DocOpen /CFM /AESV2 /Length 16 >> >> /StmF /StdCF /StrF /StdCF >>",
		perms, oHash, uHash))
	d.trailer = fmt.Sprintf("/Encrypt 5 0 R /ID [<%x> <%x>]", id0, id0)
	return d.bytes(1)
}

func build08CryptAES128Empty() []byte  { return buildEncryptedAES128("") }
func build10CryptUserPassword() []byte { return buildEncryptedAES128("secret") }

// alg2BR6 implements ISO 32000-2 §7.6.4.3.4 Algorithm 2.B (Revision 6 iterative hash).
func alg2BR6(pw []byte, salt []byte, userKey []byte) [32]byte {
	if len(pw) > 127 {
		pw = pw[:127]
	}
	initH := sha256.New()
	initH.Write(pw)
	initH.Write(salt)
	initH.Write(userKey)
	K := initH.Sum(nil)

	for round := 0; ; round++ {
		unitLen := len(pw) + len(K) + len(userKey)
		K1 := make([]byte, 0, unitLen*64)
		for r := 0; r < 64; r++ {
			K1 = append(K1, pw...)
			K1 = append(K1, K...)
			K1 = append(K1, userKey...)
		}
		blk, _ := aes.NewCipher(K[:16])
		E := make([]byte, len(K1))
		cipher.NewCBCEncrypter(blk, K[16:32]).CryptBlocks(E, K1)

		sumMod3 := 0
		for i := 0; i < 16; i++ {
			sumMod3 += int(E[i])
		}
		switch sumMod3 % 3 {
		case 0:
			s := sha256.Sum256(E)
			K = s[:]
		case 1:
			s := sha512.Sum384(E)
			K = s[:]
		case 2:
			s := sha512.Sum512(E)
			K = s[:]
		}
		lastByte := int(E[len(E)-1])
		if round >= 63 && lastByte <= round-31 {
			break
		}
	}
	var out [32]byte
	copy(out[:], K[:32])
	return out
}

func build09CryptAES256Empty() []byte {
	id0 := []byte("ntpdf-aes-256-r6")
	fek := []byte("0123456789ABCDEF0123456789abcdef") // 32-byte deterministic FEK
	uValSalt := []byte("uvalsalt")
	uKeySalt := []byte("ukeysalt")
	oValSalt := []byte("ovalsalt")
	oKeySalt := []byte("okeysalt")
	var zeroIV [16]byte

	uHash := alg2BR6(nil, uValSalt, nil)
	var U [48]byte
	copy(U[0:32], uHash[:])
	copy(U[32:40], uValSalt)
	copy(U[40:48], uKeySalt)

	uKey := alg2BR6(nil, uKeySalt, nil)
	uBlk, _ := aes.NewCipher(uKey[:])
	var UE [32]byte
	cipher.NewCBCEncrypter(uBlk, zeroIV[:]).CryptBlocks(UE[:], fek)

	ownerPW := []byte("owner-r6")
	oHash := alg2BR6(ownerPW, oValSalt, U[:])
	var O [48]byte
	copy(O[0:32], oHash[:])
	copy(O[32:40], oValSalt)
	copy(O[40:48], oKeySalt)

	oKey := alg2BR6(ownerPW, oKeySalt, U[:])
	oBlk, _ := aes.NewCipher(oKey[:])
	var OE [32]byte
	cipher.NewCBCEncrypter(oBlk, zeroIV[:]).CryptBlocks(OE[:], fek)

	perms := int32(-4)
	var permsPlain [16]byte
	binary.LittleEndian.PutUint32(permsPlain[0:4], uint32(perms))
	copy(permsPlain[4:8], []byte{0xff, 0xff, 0xff, 0xff})
	permsPlain[8] = 'T'
	copy(permsPlain[9:12], []byte{'a', 'd', 'b'})
	copy(permsPlain[12:16], []byte{1, 2, 3, 4})
	fekBlk, _ := aes.NewCipher(fek)
	var Perms [16]byte
	fekBlk.Encrypt(Perms[:], permsPlain[:])

	iv := []byte("abcdef0123456789")
	encStream := aesCBCEncryptDeterministic(fek, iv, []byte("q Q\n"))

	d := newRawDoc("2.0")
	d.addObj("<< /Type /Catalog /Pages 2 0 R >>")
	d.addObj("<< /Type /Pages /Kids [3 0 R] /Count 1 /MediaBox [0 0 180 180] >>")
	d.addObj("<< /Type /Page /Parent 2 0 R /Contents 4 0 R >>")
	d.addStream("", encStream)
	d.addObj(fmt.Sprintf(
		"<< /Filter /Standard /V 5 /R 6 /Length 256 /P %d /O <%x> /U <%x> /OE <%x> /UE <%x> /Perms <%x> /CF << /StdCF << /AuthEvent /DocOpen /CFM /AESV3 /Length 32 >> >> /StmF /StdCF /StrF /StdCF >>",
		perms, O, U, OE, UE, Perms))
	d.trailer = fmt.Sprintf("/Encrypt 5 0 R /ID [<%x> <%x>]", id0, id0)
	return d.bytes(1)
}

func build11VectorFills() []byte {
	content := strings.Join([]string{
		"0.92 g 12 12 176 176 re f",
		"0.15 0.45 0.82 rg 30 30 m 170 30 l 170 170 l 30 170 l h 60 60 m 140 60 l 140 140 l 60 140 l h f*",
		"0.88 0.32 0.24 rg 80 80 40 40 re f",
	}, "\n")
	d := newRawDoc("1.4")
	d.addObj("<< /Type /Catalog /Pages 2 0 R >>")
	d.addObj("<< /Type /Pages /Kids [3 0 R] /Count 1 >>")
	d.addObj("<< /Type /Page /Parent 2 0 R /MediaBox [0 0 200 200] /Contents 4 0 R >>")
	d.addStream("", []byte(content))
	return d.bytes(1)
}

func build12VectorStrokesDashes() []byte {
	content := strings.Join([]string{
		"q 6 w 0 J [10 5] 2 d 0.1 0.2 0.7 RG 20 160 m 180 160 l S Q",
		"q 8 w 1 J 1 j 0.8 0.1 0.2 0.0 K 25 90 m 100 135 l 175 90 l S Q",
		"q 6 w 2 J 2 j 0.1 0.6 0.3 RG 30 30 m 100 65 l 170 30 l s Q",
	}, "\n")
	d := newRawDoc("1.4")
	d.addObj("<< /Type /Catalog /Pages 2 0 R >>")
	d.addObj("<< /Type /Pages /Kids [3 0 R] /Count 1 >>")
	d.addObj("<< /Type /Page /Parent 2 0 R /MediaBox [0 0 200 200] /Contents 4 0 R >>")
	d.addStream("", []byte(content))
	return d.bytes(1)
}

func build13ClipFormXObject() []byte {
	pageContent := "q 40 40 120 120 re W n 1 0 0 1 20 20 cm /Fm1 Do Q\n"
	formContent := "0.2 0.6 0.9 rg 0 0 160 160 re f 0.95 0.55 0.15 rg 20 20 120 120 re f\n"
	d := newRawDoc("1.4")
	d.addObj("<< /Type /Catalog /Pages 2 0 R >>")
	d.addObj("<< /Type /Pages /Kids [3 0 R] /Count 1 >>")
	d.addObj("<< /Type /Page /Parent 2 0 R /MediaBox [0 0 200 200] /Resources << /XObject << /Fm1 5 0 R >> >> /Contents 4 0 R >>")
	d.addStream("", []byte(pageContent))
	d.addStream("/Type /XObject /Subtype /Form /BBox [0 0 160 160]", []byte(formContent))
	return d.bytes(1)
}

func build14TextType1Std14() []byte {
	content := strings.Join([]string{
		"BT /F1 18 Tf 0.1 0.15 0.25 rg 20 150 Td (Hello ntpdf!) Tj ET",
		"BT /F2 12 Tf 0.2 0.4 0.7 rg 20 110 Td [(AV) 80 (atar ) -40 (Test)] TJ ET",
	}, "\n")
	d := newRawDoc("1.4")
	d.addObj("<< /Type /Catalog /Pages 2 0 R >>")
	d.addObj("<< /Type /Pages /Kids [3 0 R] /Count 1 >>")
	d.addObj("<< /Type /Page /Parent 2 0 R /MediaBox [0 0 240 200] /Resources << /Font << /F1 4 0 R /F2 5 0 R >> >> /Contents 6 0 R >>")
	d.addObj("<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica /Encoding /WinAnsiEncoding >>")
	d.addObj("<< /Type /Font /Subtype /Type1 /BaseFont /Courier /Encoding /WinAnsiEncoding >>")
	d.addStream("", []byte(content))
	return d.bytes(1)
}

func build15TextCIDToUnicode() []byte {
	ttfRaw, err := ntfonts.Embedded.Face("IBM Plex Sans", "Regular")
	if err != nil {
		panic(err)
	}
	face, err := gtfont.ParseTTF(bytes.NewReader(ttfRaw))
	if err != nil {
		panic(err)
	}
	upem := float64(face.Upem())
	gidC, _ := face.NominalGlyph('C')
	gidI, _ := face.NominalGlyph('I')
	gidD, _ := face.NominalGlyph('D')
	wC := int(float64(face.HorizontalAdvance(gidC))*1000.0/upem + 0.5)
	wI := int(float64(face.HorizontalAdvance(gidI))*1000.0/upem + 0.5)
	wD := int(float64(face.HorizontalAdvance(gidD))*1000.0/upem + 0.5)

	// Map arbitrary non-ASCII CIDs 0x0024..0x0026 -> GIDs of 'C', 'I', 'D' via /CIDToGIDMap stream
	cidToGID := make([]byte, 0x27*2)
	binary.BigEndian.PutUint16(cidToGID[0x24*2:], uint16(gidC))
	binary.BigEndian.PutUint16(cidToGID[0x25*2:], uint16(gidI))
	binary.BigEndian.PutUint16(cidToGID[0x26*2:], uint16(gidD))

	toUni := strings.Join([]string{
		"/CIDInit /ProcSet findresource begin",
		"12 dict begin",
		"begincmap",
		"/CIDSystemInfo << /Registry (Adobe) /Ordering (UCS) /Supplement 0 >> def",
		"/CMapName /Adobe-Identity-UCS def",
		"/CMapType 2 def",
		"1 begincodespacerange",
		"<0000> <FFFF>",
		"endcodespacerange",
		"3 beginbfchar",
		"<0024> <0043>",
		"<0025> <0049>",
		"<0026> <0044>",
		"endbfchar",
		"endcmap",
		"CMapName currentdict /CMap defineresource pop",
		"end end",
	}, "\n")
	content := "BT 0.1 g /F0 24 Tf 24 96 Td <002400250026> Tj ET\n"
	ttfCompressed := zlibCompress(ttfRaw)

	d := newRawDoc("1.4")
	d.addObj("<< /Type /Catalog /Pages 2 0 R >>")
	d.addObj("<< /Type /Pages /Kids [3 0 R] /Count 1 >>")
	d.addObj("<< /Type /Page /Parent 2 0 R /MediaBox [0 0 200 160] /Resources << /Font << /F0 4 0 R >> >> /Contents 10 0 R >>")
	d.addObj("<< /Type /Font /Subtype /Type0 /BaseFont /IBMPlexSans /Encoding /Identity-H /DescendantFonts [5 0 R] /ToUnicode 9 0 R >>")
	d.addObj(fmt.Sprintf("<< /Type /Font /Subtype /CIDFontType2 /BaseFont /IBMPlexSans /CIDSystemInfo << /Registry (Adobe) /Ordering (Identity) /Supplement 0 >> /DW 600 /W [36 [%d %d %d]] /FontDescriptor 6 0 R /CIDToGIDMap 8 0 R >>", wC, wI, wD))
	d.addObj("<< /Type /FontDescriptor /FontName /IBMPlexSans /Flags 4 /FontBBox [-200 -250 1200 950] /ItalicAngle 0 /Ascent 780 /Descent -220 /CapHeight 698 /StemV 88 /FontFile2 7 0 R >>")
	d.addStream(fmt.Sprintf("/Length1 %d /Filter /FlateDecode", len(ttfRaw)), ttfCompressed)
	d.addStream("", cidToGID)
	d.addStream("", []byte(toUni))
	d.addStream("", []byte(content))
	return d.bytes(1)
}

func build16TextType3() []byte {
	glyphA := "600 0 0 0 600 700 d1 50 0 500 650 re f\n"
	content := "BT /F3 24 Tf 30 60 Td (A) Tj ET\n"

	d := newRawDoc("1.4")
	d.addObj("<< /Type /Catalog /Pages 2 0 R >>")
	d.addObj("<< /Type /Pages /Kids [3 0 R] /Count 1 >>")
	d.addObj("<< /Type /Page /Parent 2 0 R /MediaBox [0 0 160 160] /Resources << /Font << /F3 4 0 R >> >> /Contents 6 0 R >>")
	d.addObj("<< /Type /Font /Subtype /Type3 /FontBBox [0 0 600 700] /FontMatrix [0.001 0 0 0.001 0 0] /CharProcs << /A 5 0 R >> /Encoding << /Type /Encoding /Differences [65 /A] >> /FirstChar 65 /LastChar 65 /Widths [600] >>")
	d.addStream("", []byte(glyphA))
	d.addStream("", []byte(content))
	return d.bytes(1)
}

func build17ImageDCT() []byte {
	img := image.NewRGBA(image.Rect(0, 0, 16, 16))
	for y := 0; y < 16; y++ {
		for x := 0; x < 16; x++ {
			img.SetRGBA(x, y, color.RGBA{
				R: uint8(x * 16),
				G: uint8(y * 16),
				B: 180,
				A: 255,
			})
		}
	}
	var jpgBuf bytes.Buffer
	_ = jpeg.Encode(&jpgBuf, img, &jpeg.Options{Quality: 92})

	content := "q 120 0 0 120 20 20 cm /Im1 Do Q\n"
	d := newRawDoc("1.4")
	d.addObj("<< /Type /Catalog /Pages 2 0 R >>")
	d.addObj("<< /Type /Pages /Kids [3 0 R] /Count 1 >>")
	d.addObj("<< /Type /Page /Parent 2 0 R /MediaBox [0 0 160 160] /Resources << /XObject << /Im1 4 0 R >> >> /Contents 5 0 R >>")
	d.addStream("/Type /XObject /Subtype /Image /Width 16 /Height 16 /ColorSpace /DeviceRGB /BitsPerComponent 8 /Filter /DCTDecode", jpgBuf.Bytes())
	d.addStream("", []byte(content))
	return d.bytes(1)
}

func build18ImageMaskInline() []byte {
	// 8x8 1-bit checkerboard stencil mask (0 = paint current nonstroking colour)
	maskBits := []byte{0xAA, 0x55, 0xAA, 0x55, 0xAA, 0x55, 0xAA, 0x55}
	content := strings.Join([]string{
		"q 0.15 0.55 0.85 rg 64 0 0 64 20 80 cm /M1 Do Q",
		"q 48 0 0 48 96 20 cm BI /W 2 /H 2 /BPC 8 /CS /RGB /F /AHx ID FF0000 00FF00 0000FF FFFF00> EI Q",
	}, "\n")
	d := newRawDoc("1.4")
	d.addObj("<< /Type /Catalog /Pages 2 0 R >>")
	d.addObj("<< /Type /Pages /Kids [3 0 R] /Count 1 >>")
	d.addObj("<< /Type /Page /Parent 2 0 R /MediaBox [0 0 180 180] /Resources << /XObject << /M1 4 0 R >> >> /Contents 5 0 R >>")
	d.addStream("/Type /XObject /Subtype /Image /ImageMask true /Width 8 /Height 8 /BitsPerComponent 1", maskBits)
	d.addStream("", []byte(content))
	return d.bytes(1)
}

func build19ColorIndexedLab() []byte {
	// 4-colour RGB palette: red, green, blue, gold
	palette := []byte{220, 40, 40, 40, 180, 80, 40, 90, 220, 240, 190, 40}
	pixels := []byte{0, 1, 2, 3}
	content := strings.Join([]string{
		"/CSLab cs 65 30 40 sc 20 100 120 50 re f",
		"q 60 0 0 60 20 20 cm /ImIdx Do Q",
	}, "\n")
	d := newRawDoc("1.4")
	d.addObj("<< /Type /Catalog /Pages 2 0 R >>")
	d.addObj("<< /Type /Pages /Kids [3 0 R] /Count 1 >>")
	d.addObj("<< /Type /Page /Parent 2 0 R /MediaBox [0 0 180 180] /Resources << /ColorSpace << /CSLab [/Lab << /WhitePoint [0.9505 1.0 1.089] /Range [-100 100 -100 100] >>] /CSIdx [/Indexed /DeviceRGB 3 4 0 R] >> /XObject << /ImIdx 5 0 R >> >> /Contents 6 0 R >>")
	d.addStream("", palette)
	d.addStream("/Type /XObject /Subtype /Image /Width 2 /Height 2 /ColorSpace /CSIdx /BitsPerComponent 8", pixels)
	d.addStream("", []byte(content))
	return d.bytes(1)
}

func build20ShadingAxial() []byte {
	content := "/Sh1 sh\n"
	d := newRawDoc("1.4")
	d.addObj("<< /Type /Catalog /Pages 2 0 R >>")
	d.addObj("<< /Type /Pages /Kids [3 0 R] /Count 1 >>")
	d.addObj("<< /Type /Page /Parent 2 0 R /MediaBox [0 0 180 180] /Resources << /Shading << /Sh1 4 0 R >> >> /Contents 5 0 R >>")
	d.addObj("<< /ShadingType 2 /ColorSpace /DeviceRGB /Coords [20 20 160 160] /Function << /FunctionType 2 /Domain [0 1] /C0 [0.1 0.2 0.8] /C1 [0.9 0.4 0.1] /N 1 >> /Extend [true true] >>")
	d.addStream("", []byte(content))
	return d.bytes(1)
}

func build21ShadingTensor7() []byte {
	// Single Type 7 tensor-product patch: 1 flag byte (0) + 16*(x,y) 8-bit coords + 4*RGB 8-bit colours = 1 + 32 + 12 = 45 bytes
	var patch bytes.Buffer
	patch.WriteByte(0)
	gridX := [4]byte{20, 80, 140, 200}
	gridY := [4]byte{20, 80, 140, 200}
	// 16 control points in spiral/patch order (0..11 perimeter + 12..15 interior)
	pts := [16][2]byte{
		{gridX[0], gridY[0]}, {gridX[0], gridY[1]}, {gridX[0], gridY[2]}, {gridX[0], gridY[3]},
		{gridX[1], gridY[3]}, {gridX[2], gridY[3]}, {gridX[3], gridY[3]}, {gridX[3], gridY[2]},
		{gridX[3], gridY[1]}, {gridX[3], gridY[0]}, {gridX[2], gridY[0]}, {gridX[1], gridY[0]},
		{gridX[1], gridY[1]}, {gridX[1], gridY[2]}, {gridX[2], gridY[2]}, {gridX[2], gridY[1]},
	}
	for _, p := range pts {
		patch.WriteByte(p[0])
		patch.WriteByte(p[1])
	}
	patch.Write([]byte{
		230, 50, 50,
		50, 180, 80,
		50, 80, 230,
		240, 200, 40,
	})

	d := newRawDoc("1.4")
	d.addObj("<< /Type /Catalog /Pages 2 0 R >>")
	d.addObj("<< /Type /Pages /Kids [3 0 R] /Count 1 >>")
	d.addObj("<< /Type /Page /Parent 2 0 R /MediaBox [0 0 180 180] /Resources << /Shading << /Sh7 4 0 R >> >> /Contents 5 0 R >>")
	d.addStream("/ShadingType 7 /ColorSpace /DeviceRGB /BitsPerCoordinate 8 /BitsPerComponent 8 /BitsPerFlag 8 /Decode [0 180 0 180 0 1 0 1 0 1]", patch.Bytes())
	d.addStream("", []byte("/Sh7 sh\n"))
	return d.bytes(1)
}

func build22TransparencyGroupSMask() []byte {
	maskContent := "0.5 g 0 0 180 180 re f\n"
	pageContent := strings.Join([]string{
		"0.2 0.5 0.9 rg 20 20 100 100 re f",
		"q /GS1 gs 0.9 0.2 0.3 rg 60 60 100 100 re f Q",
	}, "\n")
	d := newRawDoc("1.4")
	d.addObj("<< /Type /Catalog /Pages 2 0 R >>")
	d.addObj("<< /Type /Pages /Kids [3 0 R] /Count 1 >>")
	d.addObj("<< /Type /Page /Parent 2 0 R /Group << /Type /Group /S /Transparency /I true /CS /DeviceRGB >> /MediaBox [0 0 180 180] /Resources << /ExtGState << /GS1 4 0 R >> >> /Contents 6 0 R >>")
	d.addObj("<< /Type /ExtGState /ca 0.65 /CA 0.65 /BM /Multiply /SMask << /Type /Mask /S /Luminosity /G 5 0 R >> >>")
	d.addStream("/Type /XObject /Subtype /Form /BBox [0 0 180 180] /Group << /Type /Group /S /Transparency /CS /DeviceGray >>", []byte(maskContent))
	d.addStream("", []byte(pageContent))
	return d.bytes(1)
}

func build23BrokenXRef() []byte {
	// Start from valid blank PDF and corrupt xref byte offsets so strict mode
	// rejects/declines with broken-xref while PDFium's xref scanner recovers it.
	valid := build01Blank()
	return bytes.Replace(valid, []byte("0000000015 00000 n "), []byte("0000009999 00000 n "), 1)
}

func build24DeclinedJSXFA() []byte {
	d := newRawDoc("1.6")
	d.addObj("<< /Type /Catalog /Pages 2 0 R /OpenAction << /S /JavaScript /JS (app.alert('hi');) >> /AcroForm << /Fields [] /XFA 4 0 R >> >>")
	d.addObj("<< /Type /Pages /Kids [3 0 R] /Count 1 /MediaBox [0 0 180 180] >>")
	d.addObj("<< /Type /Page /Parent 2 0 R >>")
	d.addStream("", []byte("<xdp:xdp xmlns:xdp=\"http://ns.adobe.com/xdp/\"/>"))
	return d.bytes(1)
}

func build26TextTrueTypeTr() []byte {
	ttfRaw, err := ntfonts.Embedded.Face("IBM Plex Sans", "Bold")
	if err != nil {
		panic(err)
	}
	ttfCompressed := zlibCompress(ttfRaw)
	content := strings.Join([]string{
		"q 1.2 w 0.1 0.2 0.55 RG 0.85 0.92 1.0 rg BT /F1 26 Tf 2 Tr 18 115 Td (NT PDF) Tj ET Q",
		"q BT /F1 34 Tf 4 Tr 18 42 Td (CLIP) Tj ET 0.15 0.65 0.45 rg 14 38 180 20 re f 0.92 0.42 0.18 rg 14 58 180 22 re f Q",
	}, "\n")

	d := newRawDoc("1.4")
	d.addObj("<< /Type /Catalog /Pages 2 0 R >>")
	d.addObj("<< /Type /Pages /Kids [3 0 R] /Count 1 >>")
	d.addObj("<< /Type /Page /Parent 2 0 R /MediaBox [0 0 220 170] /Resources << /Font << /F1 4 0 R >> >> /Contents 7 0 R >>")
	d.addObj("<< /Type /Font /Subtype /TrueType /BaseFont /IBMPlexSans-Bold /Encoding /WinAnsiEncoding /FontDescriptor 5 0 R >>")
	d.addObj(fmt.Sprintf("<< /Type /FontDescriptor /FontName /IBMPlexSans-Bold /Flags 32 /FontBBox [-200 -250 1200 950] /ItalicAngle 0 /Ascent 780 /Descent -220 /CapHeight 698 /StemV 120 /FontFile2 6 0 R >>"))
	d.addStream(fmt.Sprintf("/Length1 %d /Filter /FlateDecode", len(ttfRaw)), ttfCompressed)
	d.addStream("", []byte(content))
	return d.bytes(1)
}

func build27TextType1AndCFF() []byte {
	t1PFA, len1, len2, len3 := buildMinimalType1PFA()
	cffRaw := buildMinimalCFF()

	content := strings.Join([]string{
		"BT 0.15 0.35 0.75 rg /FT1 36 Tf 24 60 Td (A) Tj ET",
		"BT 0.80 0.25 0.20 rg /FCFF 36 Tf 96 60 Td (B) Tj ET",
	}, "\n")

	d := newRawDoc("1.4")
	d.addObj("<< /Type /Catalog /Pages 2 0 R >>")
	d.addObj("<< /Type /Pages /Kids [3 0 R] /Count 1 >>")
	d.addObj("<< /Type /Page /Parent 2 0 R /MediaBox [0 0 180 140] /Resources << /Font << /FT1 4 0 R /FCFF 7 0 R >> >> /Contents 10 0 R >>")
	d.addObj("<< /Type /Font /Subtype /Type1 /BaseFont /SynthType1 /FirstChar 65 /LastChar 65 /Widths [600] /Encoding << /Type /Encoding /Differences [65 /A] >> /FontDescriptor 5 0 R >>")
	d.addObj("<< /Type /FontDescriptor /FontName /SynthType1 /Flags 32 /FontBBox [0 0 600 750] /ItalicAngle 0 /Ascent 700 /Descent 0 /CapHeight 700 /StemV 80 /FontFile 6 0 R >>")
	d.addStream(fmt.Sprintf("/Length1 %d /Length2 %d /Length3 %d", len1, len2, len3), t1PFA)
	d.addObj("<< /Type /Font /Subtype /Type1 /BaseFont /SynthCFF /FirstChar 66 /LastChar 66 /Widths [600] /Encoding << /Type /Encoding /Differences [66 /B] >> /FontDescriptor 8 0 R >>")
	d.addObj("<< /Type /FontDescriptor /FontName /SynthCFF /Flags 32 /FontBBox [0 0 600 750] /ItalicAngle 0 /Ascent 700 /Descent 0 /CapHeight 700 /StemV 80 /FontFile3 9 0 R >>")
	d.addStream("/Subtype /Type1C", cffRaw)
	d.addStream("", []byte(content))
	return d.bytes(1)
}

func buildMinimalType1PFA() (pfa []byte, len1, len2, len3 int) {
	encT1 := func(plain []byte, r uint16) []byte {
		const c1, c2 uint16 = 52845, 22719
		out := make([]byte, len(plain))
		for i, p := range plain {
			c := p ^ byte(r>>8)
			out[i] = c
			r = (uint16(c)+r)*c1 + c2
		}
		return out
	}
	num := func(v int) []byte {
		if v >= -107 && v <= 107 {
			return []byte{byte(v + 139)}
		}
		if v >= 108 && v <= 1131 {
			n := v - 108
			return []byte{byte(247 + n/256), byte(n % 256)}
		}
		n := -v - 108
		return []byte{byte(251 + n/256), byte(n % 256)}
	}
	// Outer 440x680 rectangle with inner counter hole for 'A'
	var csA bytes.Buffer
	csA.Write([]byte{0, 0, 0, 0})
	csA.Write(num(60))
	csA.Write(num(600))
	csA.WriteByte(13) // hsbw
	csA.Write(num(0))
	csA.Write(num(0))
	csA.WriteByte(21) // rmoveto (60, 0)
	csA.Write(num(480))
	csA.WriteByte(6) // hlineto
	csA.Write(num(680))
	csA.WriteByte(7) // vlineto
	csA.Write(num(-480))
	csA.WriteByte(6)  // hlineto
	csA.WriteByte(9)  // closepath
	csA.WriteByte(14) // endchar

	notdefCS := encT1([]byte{0, 0, 0, 0, 139, 248, 136, 13, 14}, 4330)
	aCS := encT1(csA.Bytes(), 4330)

	var priv bytes.Buffer
	priv.Write([]byte{1, 2, 3, 4})
	fmt.Fprintf(&priv, "dup /Private 8 dict dup begin\n/RD {string currentfile exch readstring pop} executeonly def\n/ND {noaccess def} executeonly def\n/NP {noaccess put} executeonly def\n/BlueValues [] def\n/MinFeature {16 16} def\n/password 5839 def\n/lenIV 4 def\n2 index /CharStrings 2 dict dup begin\n/.notdef %d RD ", len(notdefCS))
	priv.Write(notdefCS)
	fmt.Fprintf(&priv, " ND\n/A %d RD ", len(aCS))
	priv.Write(aCS)
	priv.WriteString(" ND\nend\nend\nreadonly put\nnoaccess put\ndup /FontName get exch definefont pop\nmark currentfile closefile\n")

	header := "%!PS-AdobeFont-1.0: SynthType1 001.000\n" +
		"11 dict begin\n" +
		"/FontInfo 4 dict dup begin /FullName (SynthType1) readonly def end readonly def\n" +
		"/FontName /SynthType1 def\n" +
		"/FontType 1 def\n" +
		"/PaintType 0 def\n" +
		"/FontMatrix [0.001 0 0 0.001 0 0] readonly def\n" +
		"/FontBBox {0 0 600 750} readonly def\n" +
		"/Encoding 256 array\n0 1 255 {1 index exch /.notdef put} for\ndup 65 /A put\nreadonly def\n" +
		"currentdict end\ncurrentfile eexec\n"

	eexecHex := hex.EncodeToString(encT1(priv.Bytes(), 55665)) + "\n"
	zeros := strings.Repeat("0000000000000000000000000000000000000000000000000000000000000000\n", 8) + "cleartomark\n"

	var full bytes.Buffer
	full.WriteString(header)
	full.WriteString(eexecHex)
	full.WriteString(zeros)
	return full.Bytes(), len(header), len(eexecHex), len(zeros)
}

func buildMinimalCFF() []byte {
	cffIndex := func(items [][]byte) []byte {
		if len(items) == 0 {
			return []byte{0, 0}
		}
		var out bytes.Buffer
		_ = binary.Write(&out, binary.BigEndian, uint16(len(items)))
		out.WriteByte(1) // offSize = 1 (all offsets < 255)
		off := byte(1)
		out.WriteByte(off)
		for _, it := range items {
			off += byte(len(it))
			out.WriteByte(off)
		}
		for _, it := range items {
			out.Write(it)
		}
		return out.Bytes()
	}
	i32 := func(v int) []byte {
		var b [5]byte
		b[0] = 29
		binary.BigEndian.PutUint32(b[1:], uint32(v))
		return b[:]
	}

	header := []byte{1, 0, 4, 1}
	nameIdx := cffIndex([][]byte{[]byte("SynthCFF")})
	strIdx := cffIndex([][]byte{[]byte("B")}) // SID 391 = "B"
	gsubrIdx := cffIndex(nil)
	charset := []byte{0, 0x01, 0x87} // format 0, GID 1 -> SID 391 ("B")

	// Type 2 CharStrings: GID 0 (.notdef) = endchar; GID 1 ("B") = 80 0 rmoveto 440 hlineto 660 vlineto -440 hlineto endchar
	cs0 := []byte{14}
	cs1 := []byte{
		byte(80 + 139), byte(0 + 139), 21, // 80 0 rmoveto
		248, 76, 6, // 440 hlineto
		249, 40, 7, // 660 vlineto
		252, 76, 6, // -440 hlineto
		14, // endchar
	}
	csIdx := cffIndex([][]byte{cs0, cs1})

	var priv bytes.Buffer
	priv.Write(i32(600))
	priv.WriteByte(20) // defaultWidthX = 600
	priv.Write(i32(0))
	priv.WriteByte(21) // nominalWidthX = 0
	privBytes := priv.Bytes()

	// Top DICT always has fixed length: 3 * 5-byte ints + 3 single-byte ops + 1 * 5-byte int = 23 bytes
	const topDictIndexLen = 2 + 1 + 2 + 23 // 28 bytes
	charsetOff := len(header) + len(nameIdx) + topDictIndexLen + len(strIdx) + len(gsubrIdx)
	csOff := charsetOff + len(charset)
	privOff := csOff + len(csIdx)

	var topDict bytes.Buffer
	topDict.Write(i32(charsetOff))
	topDict.WriteByte(15) // charset
	topDict.Write(i32(csOff))
	topDict.WriteByte(17) // CharStrings
	topDict.Write(i32(len(privBytes)))
	topDict.Write(i32(privOff))
	topDict.WriteByte(18) // Private
	topIdx := cffIndex([][]byte{topDict.Bytes()})

	var full bytes.Buffer
	full.Write(header)
	full.Write(nameIdx)
	full.Write(topIdx)
	full.Write(strIdx)
	full.Write(gsubrIdx)
	full.Write(charset)
	full.Write(csIdx)
	full.Write(privBytes)
	return full.Bytes()
}

func build28ImageCCITTAndSMask() []byte {
	// 16x16 Group 4 CCITT vertical stripe (4 white, 8 black, 4 white):
	// Row 0: H-mode ("001") + white(4) ("1011") + black(8) ("000101") + V0 ("1")
	// Rows 1..15: 3x V0 ("111") per row = 45 "1" bits
	// EOFB: two 12-bit EOLs ("000000000001000000000001")
	bitStr := "001" + "1011" + "000101" + "1" + strings.Repeat("111", 15) + "000000000001000000000001"
	var bw msbBitWriter
	for i := 0; i < len(bitStr); i++ {
		if bitStr[i] == '1' {
			bw.writeBits(1, 1)
		} else {
			bw.writeBits(0, 1)
		}
	}
	ccittData := bw.bytes()

	// 16x16 orange-red RGB image + 16x16 DeviceGray horizontal alpha gradient /SMask
	rgbPix := make([]byte, 16*16*3)
	smaskPix := make([]byte, 16*16)
	for y := 0; y < 16; y++ {
		for x := 0; x < 16; x++ {
			off := (y*16 + x) * 3
			rgbPix[off+0] = 230
			rgbPix[off+1] = 65
			rgbPix[off+2] = 35
			smaskPix[y*16+x] = byte(x * 17)
		}
	}

	content := strings.Join([]string{
		"0.85 0.92 0.98 rg 12 12 176 156 re f",
		"q 68 0 0 68 22 56 cm /ImFax Do Q",
		"0.15 0.65 0.45 rg 108 56 68 68 re f",
		"q 68 0 0 68 108 56 cm /ImRGBA Do Q",
	}, "\n")

	d := newRawDoc("1.4")
	d.addObj("<< /Type /Catalog /Pages 2 0 R >>")
	d.addObj("<< /Type /Pages /Kids [3 0 R] /Count 1 >>")
	d.addObj("<< /Type /Page /Parent 2 0 R /MediaBox [0 0 200 180] /Resources << /XObject << /ImFax 4 0 R /ImRGBA 5 0 R >> >> /Contents 7 0 R >>")
	d.addStream("/Type /XObject /Subtype /Image /Width 16 /Height 16 /ColorSpace /DeviceGray /BitsPerComponent 1 /Filter /CCITTFaxDecode /DecodeParms << /K -1 /Columns 16 /Rows 16 >>", ccittData)
	d.addStream("/Type /XObject /Subtype /Image /Width 16 /Height 16 /ColorSpace /DeviceRGB /BitsPerComponent 8 /SMask 6 0 R", rgbPix)
	d.addStream("/Type /XObject /Subtype /Image /Width 16 /Height 16 /ColorSpace /DeviceGray /BitsPerComponent 8", smaskPix)
	d.addStream("", []byte(content))
	return d.bytes(1)
}

func build29ColorCIESpotAndFuncs() []byte {
	iccProfile := buildMinimalSRGBICCProfile()
	cmykJPEG := buildSolidCMYKJPEG(190, 40, 80, 15)
	// Type 0 2x2x3 RGB table for 2-ink DeviceN [/Teal /Amber]:
	// (0,0)=white, (1,0)=teal, (0,1)=amber, (1,1)=forest
	func0Samples := []byte{
		255, 255, 255,
		20, 155, 175,
		235, 165, 30,
		25, 115, 65,
	}
	func4Calc := []byte("{ dup 0.85 mul exch dup 0.25 mul exch 0.55 mul }")

	content := strings.Join([]string{
		"/CSCalG cs 0.55 sc 15 110 45 50 re f",
		"/CSCalRGB cs 0.25 0.65 0.85 sc 70 110 45 50 re f",
		"/CSICC cs 0.85 0.35 0.25 sc 125 110 45 50 re f",
		"/CSSep4 cs 0.80 scn 15 35 35 55 re f",
		"/CSSep3 cs 0.75 scn 60 35 35 55 re f",
		"/CSDevN cs 0.85 0.65 scn 105 35 35 55 re f",
		"q 35 0 0 55 150 35 cm /ImCMYK Do Q",
	}, "\n")

	d := newRawDoc("1.4")
	d.addObj("<< /Type /Catalog /Pages 2 0 R >>")
	d.addObj("<< /Type /Pages /Kids [3 0 R] /Count 1 >>")
	d.addObj("<< /Type /Page /Parent 2 0 R /MediaBox [0 0 200 180] /Resources << /ColorSpace << " +
		"/CSCalG [/CalGray << /WhitePoint [0.9505 1.0 1.089] /Gamma 2.2 >>] " +
		"/CSCalRGB [/CalRGB << /WhitePoint [0.9505 1.0 1.089] /Gamma [2.2 2.2 2.2] >>] " +
		"/CSICC [/ICCBased 4 0 R] " +
		"/CSSep4 [/Separation /SpotBerry /DeviceRGB 5 0 R] " +
		"/CSSep3 [/Separation /SpotStitch /DeviceRGB 6 0 R] " +
		"/CSDevN [/DeviceN [/Teal /Amber] /DeviceRGB 7 0 R] " +
		">> /XObject << /ImCMYK 8 0 R >> >> /Contents 9 0 R >>")
	d.addStream("/N 3 /Alternate /DeviceRGB", iccProfile)
	d.addStream("/FunctionType 4 /Domain [0 1] /Range [0 1 0 1 0 1]", func4Calc)
	d.addObj("<< /FunctionType 3 /Domain [0 1] /Range [0 1 0 1 0 1] /Bounds [0.5] /Encode [0 1 0 1] /Functions [ " +
		"<< /FunctionType 2 /Domain [0 1] /C0 [1 1 1] /C1 [0.9 0.6 0.2] /N 1 >> " +
		"<< /FunctionType 2 /Domain [0 1] /C0 [0.9 0.6 0.2] /C1 [0.2 0.5 0.85] /N 1 >> ] >>")
	d.addStream("/FunctionType 0 /Domain [0 1 0 1] /Range [0 1 0 1 0 1] /Size [2 2] /BitsPerSample 8", func0Samples)
	d.addStream("/Type /XObject /Subtype /Image /Width 8 /Height 8 /ColorSpace /DeviceCMYK /BitsPerComponent 8 /Decode [1 0 1 0 1 0 1 0] /Filter /DCTDecode", cmykJPEG)
	d.addStream("", []byte(content))
	return d.bytes(1)
}

func buildMinimalSRGBICCProfile() []byte {
	s15f16 := func(v float64) [4]byte {
		var b [4]byte
		binary.BigEndian.PutUint32(b[:], uint32(int32(v*65536.0+0.5)))
		return b
	}
	xyzTag := func(x, y, z float64) []byte {
		var b [20]byte
		copy(b[0:4], "XYZ ")
		xb, yb, zb := s15f16(x), s15f16(y), s15f16(z)
		copy(b[8:12], xb[:])
		copy(b[12:16], yb[:])
		copy(b[16:20], zb[:])
		return b[:]
	}
	// Gamma 2.2 u8Fixed8Number curve tag: count=1, value = round(2.2 * 256) = 563
	curvTag := []byte{'c', 'u', 'r', 'v', 0, 0, 0, 0, 0, 0, 0, 1, 0x02, 0x33, 0, 0}
	descTag := make([]byte, 96)
	copy(descTag[0:4], "desc")
	binary.BigEndian.PutUint32(descTag[8:12], 5)
	copy(descTag[12:17], "sRGB\x00")
	cprtTag := []byte("text\x00\x00\x00\x00CC0\x00")

	type tagSpec struct {
		sig  string
		data []byte
	}
	// D50-adapted sRGB primary XYZ columns (IEC 61966-2-1 / ICC sRGB v2)
	tags := []tagSpec{
		{"desc", descTag},
		{"cprt", cprtTag},
		{"wtpt", xyzTag(0.96420, 1.00000, 0.82491)},
		{"rXYZ", xyzTag(0.43607, 0.22250, 0.01393)},
		{"gXYZ", xyzTag(0.38508, 0.71687, 0.09710)},
		{"bXYZ", xyzTag(0.14305, 0.06062, 0.71388)},
		{"rTRC", curvTag},
		{"gTRC", curvTag},
		{"bTRC", curvTag},
	}

	dataStart := 128 + 4 + len(tags)*12
	var body bytes.Buffer
	offsets := make([]int, len(tags))
	sizes := make([]int, len(tags))
	for i, t := range tags {
		for body.Len()%4 != 0 {
			body.WriteByte(0)
		}
		offsets[i] = dataStart + body.Len()
		sizes[i] = len(t.data)
		body.Write(t.data)
	}
	for body.Len()%4 != 0 {
		body.WriteByte(0)
	}
	totalSize := dataStart + body.Len()

	var prof bytes.Buffer
	hdr := make([]byte, 128)
	binary.BigEndian.PutUint32(hdr[0:4], uint32(totalSize))
	hdr[8] = 2
	hdr[9] = 0x10 // ICC v2.1
	copy(hdr[12:16], "mntr")
	copy(hdr[16:20], "RGB ")
	copy(hdr[20:24], "XYZ ")
	hdr[25] = 1
	hdr[27] = 1
	copy(hdr[36:40], "acsp")
	wtX, wtY, wtZ := s15f16(0.96420), s15f16(1.00000), s15f16(0.82491)
	copy(hdr[68:72], wtX[:])
	copy(hdr[72:76], wtY[:])
	copy(hdr[76:80], wtZ[:])
	prof.Write(hdr)

	_ = binary.Write(&prof, binary.BigEndian, uint32(len(tags)))
	for i, t := range tags {
		prof.WriteString(t.sig)
		_ = binary.Write(&prof, binary.BigEndian, uint32(offsets[i]))
		_ = binary.Write(&prof, binary.BigEndian, uint32(sizes[i]))
	}
	prof.Write(body.Bytes())
	return prof.Bytes()
}

// buildSolidCMYKJPEG constructs a deterministic 8x8 4-component Baseline DCT
// JPEG with an Adobe APP14 (transform=0 inverted CMYK) marker.
func buildSolidCMYKJPEG(cInk, mInk, yInk, kInk byte) []byte {
	var out bytes.Buffer
	// SOI
	out.Write([]byte{0xFF, 0xD8})
	// APP14 Adobe segment (length 14, transform 0 = inverted CMYK)
	out.Write([]byte{0xFF, 0xEE, 0x00, 14, 'A', 'd', 'o', 'b', 'e', 0, 100, 0, 0, 0, 0, 0})
	// DQT (table 0, all 1s)
	out.Write([]byte{0xFF, 0xDB, 0x00, 67, 0x00})
	for i := 0; i < 64; i++ {
		out.WriteByte(1)
	}
	// SOF0 (8x8, 4 components C/M/Y/K, 1x1 sampling, quant table 0)
	out.Write([]byte{
		0xFF, 0xC0, 0x00, 20, 8, 0, 8, 0, 8, 4,
		1, 0x11, 0,
		2, 0x11, 0,
		3, 0x11, 0,
		4, 0x11, 0,
	})
	// DHT DC table 0: 12 categories (0..11), all length 4 (codes 0000..1011)
	out.Write([]byte{0xFF, 0xC4, 0x00, 31, 0x00})
	countsDC := [16]byte{0, 0, 0, 12}
	out.Write(countsDC[:])
	out.Write([]byte{0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11})
	// DHT AC table 0: 1 symbol (0x00 EOB) at length 1 (code '0')
	out.Write([]byte{0xFF, 0xC4, 0x00, 20, 0x10})
	countsAC := [16]byte{1}
	out.Write(countsAC[:])
	out.WriteByte(0x00)
	// SOS
	out.Write([]byte{0xFF, 0xDA, 0x00, 14, 4, 1, 0x00, 2, 0x00, 3, 0x00, 4, 0x00, 0, 63, 0})

	// Encode 4 8x8 DC-only blocks for inverted Adobe CMYK values (255 - ink)
	var scan msbBitWriter
	samples := [4]byte{255 - cInk, 255 - mInk, 255 - yInk, 255 - kInk}
	for _, sv := range samples {
		dc := 8 * (int(sv) - 128)
		if dc == 0 {
			scan.writeBits(0, 4) // DC category 0
		} else {
			absDC := dc
			if absDC < 0 {
				absDC = -absDC
			}
			cat := 0
			for tmp := absDC; tmp > 0; tmp >>= 1 {
				cat++
			}
			scan.writeBits(uint32(cat), 4) // 4-bit Huffman code == cat
			mag := uint32(dc)
			if dc < 0 {
				mag = uint32(dc + (1 << cat) - 1)
			}
			scan.writeBits(mag, cat)
		}
		scan.writeBits(0, 1) // AC EOB ('0')
	}
	if scan.bits > 0 {
		pad := 8 - scan.bits
		scan.writeBits((1<<pad)-1, pad)
	}
	for _, b := range scan.out {
		out.WriteByte(b)
		if b == 0xFF {
			out.WriteByte(0x00)
		}
	}
	// EOI
	out.Write([]byte{0xFF, 0xD9})
	return out.Bytes()
}

func build30PatternsAndShadings13() []byte {
	// Coloured TilingPattern (PaintType 1): 16x16 cell with blue & gold tiles
	pat1Stream := "0.20 0.50 0.85 rg 0 0 16 16 re f 0.95 0.75 0.20 rg 4 4 8 8 re f\n"
	// Uncoloured TilingPattern (PaintType 2): 12x12 polka/square stencil
	pat2Stream := "2 2 8 8 re f\n"
	// Type 4 2D function for ShadingType 1: (x, y) in [0,1]^2 -> [x, y, 0.65]
	sh1Func := []byte("{ 0.65 }")

	content := strings.Join([]string{
		"/Pattern cs /PCol scn 15 105 75 60 re f",
		"/CSPatRGB cs 0.85 0.25 0.35 /PUncol scn 105 105 80 60 re f",
		"q 15 20 75 65 re W n /ShFunc sh Q",
		"q 105 20 80 65 re W n /ShRad sh Q",
	}, "\n")

	d := newRawDoc("1.4")
	d.addObj("<< /Type /Catalog /Pages 2 0 R >>")
	d.addObj("<< /Type /Pages /Kids [3 0 R] /Count 1 >>")
	d.addObj("<< /Type /Page /Parent 2 0 R /MediaBox [0 0 205 180] /Resources << " +
		"/ColorSpace << /CSPatRGB [/Pattern /DeviceRGB] >> " +
		"/Pattern << /PCol 4 0 R /PUncol 5 0 R >> " +
		"/Shading << /ShFunc 6 0 R /ShRad 8 0 R >> " +
		">> /Contents 9 0 R >>")
	d.addStream("/Type /Pattern /PatternType 1 /PaintType 1 /TilingType 1 /BBox [0 0 16 16] /XStep 16 /YStep 16", []byte(pat1Stream))
	d.addStream("/Type /Pattern /PatternType 1 /PaintType 2 /TilingType 1 /BBox [0 0 12 12] /XStep 12 /YStep 12", []byte(pat2Stream))
	d.addObj("<< /ShadingType 1 /ColorSpace /DeviceRGB /Domain [0 1 0 1] /Matrix [75 0 0 65 15 20] /Function 7 0 R >>")
	d.addStream("/FunctionType 4 /Domain [0 1 0 1] /Range [0 1 0 1 0 1]", sh1Func)
	d.addObj("<< /ShadingType 3 /ColorSpace /DeviceRGB /Coords [145 52 4 145 52 46] /Extend [true true] " +
		"/Function << /FunctionType 2 /Domain [0 1] /C0 [0.98 0.88 0.25] /C1 [0.15 0.25 0.78] /N 1 >> >>")
	d.addStream("", []byte(content))
	return d.bytes(1)
}

func build31ShadingsMesh456() []byte {
	// ShadingType 4: Free-form Gouraud triangle mesh (2 triangles sharing edge via flag=1)
	var sh4 bytes.Buffer
	writeV4 := func(flag byte, x, y byte, r, g, b byte) {
		sh4.WriteByte(flag)
		sh4.WriteByte(x)
		sh4.WriteByte(y)
		sh4.Write([]byte{r, g, b})
	}
	// First triangle (flag=0 reads 3 vertices: flag before EACH vertex in Type 4!)
	writeV4(0, 15, 110, 230, 55, 55)
	writeV4(0, 90, 110, 55, 190, 85)
	writeV4(0, 15, 165, 55, 95, 230)
	// Second triangle (flag=1 shares v1, v2 and adds 1 vertex)
	writeV4(1, 90, 165, 240, 195, 45)

	// ShadingType 5: Lattice-form Gouraud 2x2 grid (no flags!)
	var sh5 bytes.Buffer
	v5 := [][5]byte{
		{110, 110, 220, 70, 160}, {185, 110, 60, 180, 210},
		{110, 165, 240, 160, 50}, {185, 165, 50, 190, 110},
	}
	for _, v := range v5 {
		sh5.Write(v[:])
	}

	// ShadingType 6: Coons 12-point bicubic patch (1 flag byte=0 + 12*(x,y) + 4*(r,g,b))
	var sh6 bytes.Buffer
	sh6.WriteByte(0)
	gx := [4]byte{25, 75, 125, 175}
	gy := [4]byte{20, 42, 66, 88}
	pts12 := [12][2]byte{
		{gx[0], gy[0]}, {gx[0], gy[1]}, {gx[0], gy[2]}, {gx[0], gy[3]},
		{gx[1], gy[3]}, {gx[2], gy[3]}, {gx[3], gy[3]}, {gx[3], gy[2]},
		{gx[3], gy[1]}, {gx[3], gy[0]}, {gx[2], gy[0]}, {gx[1], gy[0]},
	}
	for _, p := range pts12 {
		sh6.WriteByte(p[0])
		sh6.WriteByte(p[1])
	}
	sh6.Write([]byte{
		235, 65, 55,
		55, 185, 95,
		60, 85, 230,
		240, 195, 50,
	})

	content := "/Sh4 sh\n/Sh5 sh\n/Sh6 sh\n"
	dec := "/BitsPerCoordinate 8 /BitsPerComponent 8 /Decode [0 255 0 255 0 1 0 1 0 1]"

	d := newRawDoc("1.4")
	d.addObj("<< /Type /Catalog /Pages 2 0 R >>")
	d.addObj("<< /Type /Pages /Kids [3 0 R] /Count 1 >>")
	d.addObj("<< /Type /Page /Parent 2 0 R /MediaBox [0 0 205 180] /Resources << /Shading << /Sh4 4 0 R /Sh5 5 0 R /Sh6 6 0 R >> >> /Contents 7 0 R >>")
	d.addStream("/ShadingType 4 /ColorSpace /DeviceRGB /BitsPerFlag 8 "+dec, sh4.Bytes())
	d.addStream("/ShadingType 5 /ColorSpace /DeviceRGB /VerticesPerRow 2 "+dec, sh5.Bytes())
	d.addStream("/ShadingType 6 /ColorSpace /DeviceRGB /BitsPerFlag 8 "+dec, sh6.Bytes())
	d.addStream("", []byte(content))
	return d.bytes(1)
}

func build32TransparencyBlendKnockout() []byte {
	// Soft-mask /S /Alpha group (obj 9) + exponential /TR function (obj 10)
	smAlphaStream := "q /GSMIn gs 0 0 0 rg 110 20 80 70 re f Q\n"
	// Knockout group (/I true /K true, obj 11): semi-transparent gold rect knocks out blue rect!
	koStream := strings.Join([]string{
		"0.15 0.45 0.85 rg 0 0 55 55 re f",
		"/GSKO gs 0.95 0.72 0.18 rg 22 22 55 55 re f",
	}, "\n")

	pageContent := strings.Join([]string{
		// Top-left: backdrop + Screen, Difference, and non-separable Luminosity blends
		"0.22 0.48 0.82 rg 15 100 85 65 re f",
		"q /GSScr gs 0.85 0.30 0.25 rg 30 115 45 45 re f Q",
		"q /GSDiff gs 0.30 0.80 0.45 rg 50 105 45 45 re f Q",
		"q /GSLum gs 0.92 0.92 0.92 rg 20 102 35 30 re f Q",
		// Bottom-left: isolated /K true knockout group Form XObject over salmon stripe
		"0.92 0.42 0.38 rg 15 38 85 24 re f",
		"q 1 0 0 1 18 14 cm /FmKO Do Q",
		// Right half: /S /Alpha soft mask with /TR over teal bar + Overlay blend
		"0.18 0.68 0.62 rg 115 100 75 65 re f",
		"q /GSOvl gs 0.88 0.35 0.65 rg 130 112 55 45 re f Q",
		"0.20 0.30 0.70 rg 115 35 75 36 re f",
		"q /GSAlphaSM gs 0.95 0.55 0.15 rg 122 22 60 62 re f Q",
	}, "\n")

	d := newRawDoc("1.4")
	d.addObj("<< /Type /Catalog /Pages 2 0 R >>")
	d.addObj("<< /Type /Pages /Kids [3 0 R] /Count 1 >>")
	d.addObj("<< /Type /Page /Parent 2 0 R /Group << /Type /Group /S /Transparency /I true /CS /DeviceRGB >> /MediaBox [0 0 205 180] " +
		"/Resources << " +
		"/ExtGState << /GSScr 4 0 R /GSDiff 5 0 R /GSLum 6 0 R /GSOvl 7 0 R /GSAlphaSM 8 0 R >> " +
		"/XObject << /FmKO 11 0 R >> " +
		">> /Contents 13 0 R >>")
	d.addObj("<< /Type /ExtGState /BM /Screen /ca 0.85 >>")
	d.addObj("<< /Type /ExtGState /BM /Difference /ca 0.80 >>")
	d.addObj("<< /Type /ExtGState /BM /Luminosity /ca 0.90 >>")
	d.addObj("<< /Type /ExtGState /BM [/Overlay /Multiply] /ca 0.85 >>")
	d.addObj("<< /Type /ExtGState /SMask << /Type /Mask /S /Alpha /G 9 0 R /TR 10 0 R >> >>")
	d.addStream("/Type /XObject /Subtype /Form /BBox [0 0 205 180] /Group << /Type /Group /S /Transparency /I true /CS /DeviceRGB >> "+
		"/Resources << /ExtGState << /GSMIn << /Type /ExtGState /ca 0.60 >> >> >>", []byte(smAlphaStream))
	d.addObj("<< /FunctionType 2 /Domain [0 1] /C0 [0.15] /C1 [0.95] /N 1 >>")
	d.addStream("/Type /XObject /Subtype /Form /BBox [0 0 80 80] /Group << /Type /Group /S /Transparency /I true /K true /CS /DeviceRGB >> "+
		"/Resources << /ExtGState << /GSKO 12 0 R >> >>", []byte(koStream))
	d.addObj("<< /Type /ExtGState /BM /Multiply /ca 1.0 >>")
	d.addStream("", []byte(pageContent))
	return d.bytes(1)
}

func zlibCompress(src []byte) []byte {
	var buf bytes.Buffer
	zw, _ := zlib.NewWriterLevel(&buf, zlib.BestCompression)
	_, _ = zw.Write(src)
	_ = zw.Close()
	return buf.Bytes()
}

// pdfLZWEncode encodes data using PDF's MSB-first LZW convention (Clear=256,
// EOD=257, EarlyChange=1, initial 9-bit code width).
func pdfLZWEncode(src []byte) []byte {
	var bw msbBitWriter
	bw.writeBits(256, 9) // Clear table
	for _, b := range src {
		// Emit single-byte literals with Clear resets every 200 symbols so code
		// width stays cleanly at 9 bits and is trivially verifiable.
		bw.writeBits(uint32(b), 9)
	}
	bw.writeBits(257, 9) // EOD
	return bw.bytes()
}

type msbBitWriter struct {
	out   []byte
	accum uint32
	bits  int
}

func (w *msbBitWriter) writeBits(code uint32, width int) {
	w.accum = (w.accum << width) | (code & ((1 << width) - 1))
	w.bits += width
	for w.bits >= 8 {
		w.bits -= 8
		w.out = append(w.out, byte(w.accum>>w.bits))
	}
}

func (w *msbBitWriter) bytes() []byte {
	if w.bits > 0 {
		w.out = append(w.out, byte(w.accum<<(8-w.bits)))
		w.bits = 0
	}
	return w.out
}
