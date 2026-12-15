// Copyright (c) 2026 Neomantra Corp
// SPDX-License-Identifier: MIT

package font

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"strings"
	"sync"

	gtfont "github.com/go-text/typesetting/font"
	"github.com/go-text/typesetting/font/cff"
	ot "github.com/go-text/typesetting/font/opentype"
	"github.com/go-text/typesetting/font/opentype/tables"

	"nimbleterminal.dev/ntpdf/native"
	"nimbleterminal.dev/ntpdf/native/cos"
	"nimbleterminal.dev/ntpdf/native/displaylist"
	"nimbleterminal.dev/ntpdf/native/text"
)

// FontKind distinguishes the underlying glyph-program representation.
type FontKind uint8

const (
	KindOutlineFace FontKind = iota // TrueType / OpenType / Standard-14 substitute (*gtfont.Face)
	KindRawCFF                      // Bare /FontFile3 CFF (*cff.CFF)
	KindType1                       // PostScript Type 1 (*Type1Font)
	KindType3                       // User-defined PDF Type 3 (/CharProcs)
)

// Type3Glyph holds a resolved Type 3 glyph stream and resources.
type Type3Glyph struct {
	Name   string
	Stream *cos.Stream
}

// Font is a resolved PDF font dictionary ready to decode character codes,
// compute glyph advances, extract Unicode, and produce vector outlines.
type Font struct {
	Ref         displaylist.FontRef
	Kind        FontKind
	IsComposite bool // True for /Subtype /Type0
	Vertical    bool // True when CMap WMode == 1

	// Simple-font encoding & widths (in 1/1000 em, or Type 3 glyph units)
	Encoding   Encoding
	HasEnc     bool
	Symbolic   bool
	FirstChar  int
	LastChar   int
	Widths     []float64
	HasWidths  bool
	MissingW   float64
	afmWidthFn func(name string, r rune) float64

	// Composite (Type 0 / CIDFont) CMap, widths, and CIDToGIDMap
	CMap            *text.CMap
	CIDOrdering     string
	DefaultCIDWidth float64
	CIDWidths       map[uint32]float64
	CIDToGID        []uint16 // Non-nil when /CIDToGIDMap is a stream
	Embedded        bool

	// ToUnicode CMap (optional on any font)
	ToUnicode *text.CMap

	// Concrete font programs
	face         *gtfont.Face
	sfntMap      *sfntCharMap
	rawCFF       *cff.CFF
	cffGuard     *cffProgramGuard
	cffNameToGID map[string]uint32
	cffCIDToGID  map[uint32]uint32
	type1        *Type1Font

	// Type 3 fields
	FontMatrix displaylist.Matrix
	FontBBox   displaylist.Rect
	Type3Res   cos.Dict
	CharProcs  map[string]*cos.Stream

	mu           sync.Mutex
	outlineCache map[uint32]cachedOutline
}

type cachedOutline struct {
	path *displaylist.Path
}

// DecodedGlyph represents a single positioned character code resolved against Font.
type DecodedGlyph struct {
	CharCode    uint32
	ByteLen     int
	CID         uint32
	GID         uint32
	GlyphName   string
	Unicode     string
	Width1000   float64 // Advance width in 1/1000 text-space units (already scaled by FontMatrix[0]*1000 for Type 3)
	VisualScale float64 // Horizontal glyph-outline scale factor for unembedded font substitution (default 1.0)
	Outline     *displaylist.Path
	Upem        float64
	Type3Stream *cos.Stream
}

// Load resolves a PDF `/Font` dictionary under profile.
func Load(ctx context.Context, f *cos.File, fontVal cos.Value, profile native.Profile) (*Font, error) {
	objID := 0
	if r, isRef := fontVal.(cos.Ref); isRef {
		objID = r.Obj
	}
	rv, err := f.Resolve(ctx, fontVal)
	if err != nil {
		return nil, err
	}
	fd, ok := rv.(cos.Dict)
	if !ok {
		return nil, errors.New("native/font: /Font entry is not a dictionary")
	}

	subtype := fd.NameValue("Subtype")
	rawBase := fd.NameValue("BaseFont")
	cleanBase := stripSubsetTag(rawBase)

	out := &Font{
		Ref: displaylist.FontRef{
			ID:         fmt.Sprintf("obj:%d", objID),
			BaseFont:   rawBase,
			Subtype:    subtype,
			UnitsPerEm: 1000,
		},
		DefaultCIDWidth: 1000,
		FontMatrix:      displaylist.Matrix{0.001, 0, 0, 0.001, 0, 0},
	}

	// Load optional /ToUnicode CMap
	if tuVal, ok := fd.Get("ToUnicode"); ok {
		if profile.SupportsAndAllows(native.FeatureToUnicode) {
			if tv, err := f.Resolve(ctx, tuVal); err == nil {
				if st, ok := tv.(*cos.Stream); ok {
					if raw, derr := f.DecodeStream(ctx, st); derr == nil {
						out.ToUnicode, _ = text.ParseCMap(raw)
					}
				}
			}
		}
	}

	switch subtype {
	case "Type0":
		if !profile.SupportsAndAllows(native.FeatureCID) {
			return nil, native.Decline("Type0 CIDFont", native.FeatureCID)
		}
		if err := loadType0(ctx, f, fd, out, profile); err != nil {
			return nil, err
		}
		return out, nil

	case "Type3":
		if !profile.SupportsAndAllows(native.FeatureType3) {
			return nil, native.Decline("Type3 font", native.FeatureType3)
		}
		if err := loadType3(ctx, f, fd, out); err != nil {
			return nil, err
		}
		return out, nil

	case "TrueType", "Type1", "MMType1", "Type1C":
		if err := loadSimpleFont(ctx, f, fd, subtype, cleanBase, out, profile); err != nil {
			return nil, err
		}
		return out, nil

	default:
		return nil, native.Decline(fmt.Sprintf("unsupported font subtype %q", subtype), native.FeatureText)
	}
}

func loadSimpleFont(ctx context.Context, f *cos.File, fd cos.Dict, subtype, cleanBase string, out *Font, profile native.Profile) error {
	switch subtype {
	case "TrueType":
		if !profile.SupportsAndAllows(native.FeatureTrueType) {
			return native.Decline("TrueType font", native.FeatureTrueType)
		}
	case "Type1", "MMType1":
		if !profile.SupportsAndAllows(native.FeatureType1) {
			return native.Decline("Type1 font", native.FeatureType1)
		}
	case "Type1C":
		if !profile.SupportsAndAllows(native.FeatureCFF) {
			return native.Decline("Type1C CFF font", native.FeatureCFF)
		}
	}

	// Parse /FirstChar, /LastChar, /Widths
	if fc, ok := fd.IntValue("FirstChar"); ok {
		out.FirstChar = int(fc)
	}
	if lc, ok := fd.IntValue("LastChar"); ok {
		out.LastChar = int(lc)
	}
	if wVal, ok := fd.Get("Widths"); ok {
		if wv, err := f.Resolve(ctx, wVal); err == nil {
			if arr, ok := wv.(cos.Array); ok {
				out.Widths = make([]float64, len(arr))
				out.HasWidths = true
				for i, elem := range arr {
					if er, err := f.Resolve(ctx, elem); err == nil {
						if fv, ok := cos.AsFloat(er); ok {
							out.Widths[i] = fv
						}
					}
				}
			}
		}
	}

	// Parse /Encoding
	defaultEnc := "StandardEncoding"
	if cleanBase == "Symbol" {
		defaultEnc = "SymbolEncoding"
	}
	enc, hasExplicitEnc, err := parseEncodingEntry(ctx, f, fd, defaultEnc)
	if err != nil {
		return err
	}
	out.Encoding = enc
	out.HasEnc = hasExplicitEnc

	// Inspect /FontDescriptor for Flags, MissingWidth, and embedded font streams
	if descVal, ok := fd.Get("FontDescriptor"); ok {
		if dv, err := f.Resolve(ctx, descVal); err == nil {
			if dd, ok := dv.(cos.Dict); ok {
				if flags, ok := dd.IntValue("Flags"); ok && (flags&4) != 0 {
					out.Symbolic = true
				}
				if mwVal, ok := dd.Get("MissingWidth"); ok {
					if mwr, err := f.Resolve(ctx, mwVal); err == nil {
						if fv, ok := cos.AsFloat(mwr); ok {
							out.MissingW = fv
						}
					}
				}
				if err := loadEmbeddedProgram(ctx, f, dd, out, profile); err != nil {
					return err
				}
			}
		}
	}

	// If Type 1 had its own internal encoding and PDF dictionary omitted /Encoding, adopt it
	if out.Kind == KindType1 && out.type1 != nil && out.type1.HasEncoding && !out.HasEnc {
		out.Encoding.Names = out.type1.Encoding
	}

	// If not embedded, substitute via Standard-14 / ntfonts
	if !out.Embedded {
		canon, subFace, afmFn, isStd14 := LookupStandard14(cleanBase)
		if isStd14 {
			if !profile.SupportsAndAllows(native.FeatureStandard14) {
				return native.Decline("Standard-14 font substitution", native.FeatureStandard14)
			}
			out.Ref.Standard14 = canon
			out.Kind = KindOutlineFace
			out.face = subFace
			out.Ref.UnitsPerEm = subFace.Upem()
			out.afmWidthFn = afmFn
			return nil
		}
		// Non-standard unembedded font fallback -> decline symbolic fonts so we never
		// misrender custom icon/dingbat glyphs; substitute IBM Plex Sans for Latin text.
		if out.Symbolic {
			return native.Decline(fmt.Sprintf("unembedded symbolic font %q", cleanBase), native.FeatureStandard14)
		}
		fallbackFace, ferr := loadNTFont("IBM Plex Sans", "Regular")
		if ferr != nil {
			return ferr
		}
		out.Kind = KindOutlineFace
		out.face = fallbackFace
		out.Ref.UnitsPerEm = fallbackFace.Upem()
	}
	return nil
}

func loadType0(ctx context.Context, f *cos.File, fd cos.Dict, out *Font, profile native.Profile) error {
	out.IsComposite = true

	// 1. Resolve /Encoding CMap
	encVal, ok := fd.Get("Encoding")
	if !ok {
		return errors.New("native/font: Type0 font missing /Encoding")
	}
	ev, err := f.Resolve(ctx, encVal)
	if err != nil {
		return err
	}
	switch x := ev.(type) {
	case cos.Name:
		if !profile.SupportsAndAllows(native.FeatureCMap) {
			return native.Decline("predefined CMap", native.FeatureCMap)
		}
		cm, ok := text.PredefinedCMap(string(x))
		if !ok {
			return native.Decline(fmt.Sprintf("unsupported predefined CMap %q", x), native.FeatureCMap)
		}
		out.CMap = cm
		out.Vertical = cm.WMode == 1
	case *cos.Stream:
		if !profile.SupportsAndAllows(native.FeatureCMap) {
			return native.Decline("embedded CMap stream", native.FeatureCMap)
		}
		raw, err := f.DecodeStream(ctx, x)
		if err != nil {
			return err
		}
		cm, err := text.ParseCMap(raw)
		if err != nil {
			return err
		}
		out.CMap = cm
		out.Vertical = cm.WMode == 1
	default:
		return errors.New("native/font: invalid Type0 /Encoding")
	}

	// 2. Resolve single /DescendantFonts CIDFont dictionary
	dfVal, ok := fd.Get("DescendantFonts")
	if !ok {
		return errors.New("native/font: Type0 missing /DescendantFonts")
	}
	dfResolved, err := f.Resolve(ctx, dfVal)
	if err != nil {
		return err
	}
	dfArr, ok := dfResolved.(cos.Array)
	if !ok || len(dfArr) == 0 {
		return errors.New("native/font: empty /DescendantFonts")
	}
	cidVal, err := f.Resolve(ctx, dfArr[0])
	if err != nil {
		return err
	}
	cidDict, ok := cidVal.(cos.Dict)
	if !ok {
		return errors.New("native/font: DescendantFont is not a dictionary")
	}

	cidSub := cidDict.NameValue("Subtype")
	cidBase := stripSubsetTag(cidDict.NameValue("BaseFont"))
	if cidBase == "" {
		cidBase = stripSubsetTag(out.Ref.BaseFont)
	}
	if csiVal, ok := cidDict.Get("CIDSystemInfo"); ok {
		if csir, err := f.Resolve(ctx, csiVal); err == nil {
			if csid, ok := csir.(cos.Dict); ok {
				if ordVal, ok := csid.Get("Ordering"); ok {
					if ov, err := f.Resolve(ctx, ordVal); err == nil {
						switch s := ov.(type) {
						case cos.String:
							out.CIDOrdering = string(s.Raw)
						case cos.Name:
							out.CIDOrdering = string(s)
						}
					}
				}
			}
		}
	}

	if dwVal, ok := cidDict.Get("DW"); ok {
		if dwr, err := f.Resolve(ctx, dwVal); err == nil {
			if fv, ok := cos.AsFloat(dwr); ok {
				out.DefaultCIDWidth = fv
			}
		}
	}
	if wVal, ok := cidDict.Get("W"); ok {
		out.CIDWidths = parseCIDWArray(ctx, f, wVal)
	}

	if cgVal, ok := cidDict.Get("CIDToGIDMap"); ok {
		if cgr, err := f.Resolve(ctx, cgVal); err == nil {
			if st, ok := cgr.(*cos.Stream); ok {
				if raw, derr := f.DecodeStream(ctx, st); derr == nil && len(raw) >= 2 {
					n := len(raw) / 2
					out.CIDToGID = make([]uint16, n)
					for i := 0; i < n; i++ {
						out.CIDToGID[i] = binary.BigEndian.Uint16(raw[2*i : 2*i+2])
					}
				}
			}
		}
	}

	if descVal, ok := cidDict.Get("FontDescriptor"); ok {
		if dv, err := f.Resolve(ctx, descVal); err == nil {
			if dd, ok := dv.(cos.Dict); ok {
				if err := loadEmbeddedProgram(ctx, f, dd, out, profile); err != nil {
					return err
				}
			}
		}
	}

	if !out.Embedded {
		if cidSub == "CIDFontType0" && !profile.SupportsAndAllows(native.FeatureCFF) {
			return native.Decline("CIDFontType0", native.FeatureCFF)
		}
		return native.Decline(fmt.Sprintf("unembedded CIDFont %q", cidBase), native.FeatureCID)
	}
	return nil
}

func loadType3(ctx context.Context, f *cos.File, fd cos.Dict, out *Font) error {
	out.Kind = KindType3
	out.Embedded = true
	if fmVal, ok := fd.Get("FontMatrix"); ok {
		if fm, err := f.Resolve(ctx, fmVal); err == nil {
			if arr, ok := fm.(cos.Array); ok && len(arr) == 6 {
				var m displaylist.Matrix
				valid := true
				for i := 0; i < 6; i++ {
					if er, err := f.Resolve(ctx, arr[i]); err == nil {
						if fv, ok := cos.AsFloat(er); ok {
							m[i] = fv
							continue
						}
					}
					valid = false
				}
				if valid {
					out.FontMatrix = m
				}
			}
		}
	}
	if bbVal, ok := fd.Get("FontBBox"); ok {
		if bb, err := f.Resolve(ctx, bbVal); err == nil {
			if arr, ok := bb.(cos.Array); ok && len(arr) == 4 {
				var c [4]float64
				for i := 0; i < 4; i++ {
					if er, err := f.Resolve(ctx, arr[i]); err == nil {
						c[i], _ = cos.AsFloat(er)
					}
				}
				out.FontBBox = displaylist.Rect{X0: c[0], Y0: c[1], X1: c[2], Y1: c[3]}
			}
		}
	}
	if fc, ok := fd.IntValue("FirstChar"); ok {
		out.FirstChar = int(fc)
	}
	if lc, ok := fd.IntValue("LastChar"); ok {
		out.LastChar = int(lc)
	}
	if wVal, ok := fd.Get("Widths"); ok {
		if wv, err := f.Resolve(ctx, wVal); err == nil {
			if arr, ok := wv.(cos.Array); ok {
				out.Widths = make([]float64, len(arr))
				out.HasWidths = true
				for i, elem := range arr {
					if er, err := f.Resolve(ctx, elem); err == nil {
						out.Widths[i], _ = cos.AsFloat(er)
					}
				}
			}
		}
	}
	enc, hasEnc, err := parseEncodingEntry(ctx, f, fd, "StandardEncoding")
	if err != nil {
		return err
	}
	out.Encoding = enc
	out.HasEnc = hasEnc

	if rVal, ok := fd.Get("Resources"); ok {
		if rr, err := f.Resolve(ctx, rVal); err == nil {
			if rd, ok := rr.(cos.Dict); ok {
				out.Type3Res = rd
			}
		}
	}

	out.CharProcs = make(map[string]*cos.Stream)
	if cpVal, ok := fd.Get("CharProcs"); ok {
		if cpv, err := f.Resolve(ctx, cpVal); err == nil {
			if cpd, ok := cpv.(cos.Dict); ok {
				for _, e := range cpd.Entries {
					if sv, err := f.Resolve(ctx, e.Val); err == nil {
						if st, ok := sv.(*cos.Stream); ok {
							out.CharProcs[string(e.Key)] = st
						}
					}
				}
			}
		}
	}
	return nil
}

func loadEmbeddedProgram(ctx context.Context, f *cos.File, dd cos.Dict, out *Font, profile native.Profile) error {
	// 1. TrueType (/FontFile2)
	if ff2, ok := dd.Get("FontFile2"); ok {
		if !profile.SupportsAndAllows(native.FeatureTrueType) {
			return native.Decline("embedded TrueType FontFile2", native.FeatureTrueType)
		}
		sv, err := f.Resolve(ctx, ff2)
		if err != nil {
			return err
		}
		st, ok := sv.(*cos.Stream)
		if !ok {
			return errors.New("native/font: /FontFile2 is not a stream")
		}
		raw, err := f.DecodeStream(ctx, st)
		if err != nil {
			return err
		}
		patched, cffGuard, err := prepareEmbeddedSFNT(raw)
		if err == nil {
			var face *gtfont.Face
			face, err = gtfont.ParseTTF(bytes.NewReader(patched))
			if err == nil {
				out.Kind = KindOutlineFace
				out.face = face
				out.cffGuard = cffGuard
				out.sfntMap = parseSFNTCharMap(raw)
				out.Embedded = true
				out.Ref.UnitsPerEm = face.Upem()
				return nil
			}
		}
		if !profile.SupportsAndAllows(native.FeatureBrokenXRef) {
			return native.Decline(fmt.Sprintf("corrupt /FontFile2 stream: %v", err), native.FeatureBrokenXRef)
		}
		return nil
	}

	// 2. CFF or OpenType (/FontFile3)
	if ff3, ok := dd.Get("FontFile3"); ok {
		if !profile.SupportsAndAllows(native.FeatureCFF) {
			return native.Decline("embedded CFF FontFile3", native.FeatureCFF)
		}
		sv, err := f.Resolve(ctx, ff3)
		if err != nil {
			return err
		}
		st, ok := sv.(*cos.Stream)
		if !ok {
			return errors.New("native/font: /FontFile3 is not a stream")
		}
		raw, err := f.DecodeStream(ctx, st)
		if err != nil {
			return err
		}
		// Try OpenType SFNT first (when /Subtype is /OpenType or starts with SFNT magic)
		if len(raw) >= 4 && (bytes.HasPrefix(raw, []byte("OTTO")) || bytes.HasPrefix(raw, []byte{0, 1, 0, 0}) || bytes.HasPrefix(raw, []byte("true")) || bytes.HasPrefix(raw, []byte("typ1"))) {
			patched, cffGuard, err := prepareEmbeddedSFNT(raw)
			if err == nil {
				var face *gtfont.Face
				face, err = gtfont.ParseTTF(bytes.NewReader(patched))
				if err == nil {
					out.Kind = KindOutlineFace
					out.face = face
					out.cffGuard = cffGuard
					out.sfntMap = parseSFNTCharMap(raw)
					out.Embedded = true
					out.Ref.UnitsPerEm = face.Upem()
					return nil
				}
			}
			if !profile.SupportsAndAllows(native.FeatureBrokenXRef) {
				return native.Decline(fmt.Sprintf("corrupt OpenType /FontFile3: %v", err), native.FeatureBrokenXRef)
			}
			return nil
		}
		// Raw CFF table (/Subtype /Type1C or /CIDFontType0C)
		cffGuard, err := parseAndValidateCFF1(raw)
		var parsedCFF *cff.CFF
		if err == nil {
			parsedCFF, err = cff.Parse(raw)
		}
		if err != nil {
			if !profile.SupportsAndAllows(native.FeatureBrokenXRef) {
				return native.Decline(fmt.Sprintf("corrupt CFF /FontFile3: %v", err), native.FeatureBrokenXRef)
			}
			return nil
		}
		nameMap := make(map[string]uint32, len(parsedCFF.Charstrings))
		for gid := range parsedCFF.Charstrings {
			nm := parsedCFF.GlyphName(ot.GID(gid))
			if nm != "" {
				if _, exists := nameMap[nm]; !exists {
					nameMap[nm] = uint32(gid)
				}
			}
		}
		cidMap, cffUpem := parseCFFCIDInfo(raw, len(parsedCFF.Charstrings))
		out.Kind = KindRawCFF
		out.rawCFF = parsedCFF
		out.cffGuard = cffGuard
		out.cffNameToGID = nameMap
		out.cffCIDToGID = cidMap
		out.Embedded = true
		out.Ref.UnitsPerEm = uint16(max(1, int(cffUpem)))
		return nil
	}

	// 3. PostScript Type 1 (/FontFile)
	if ff1, ok := dd.Get("FontFile"); ok {
		if !profile.SupportsAndAllows(native.FeatureType1) {
			return native.Decline("embedded Type 1 FontFile", native.FeatureType1)
		}
		sv, err := f.Resolve(ctx, ff1)
		if err != nil {
			return err
		}
		st, ok := sv.(*cos.Stream)
		if !ok {
			return errors.New("native/font: /FontFile is not a stream")
		}
		raw, err := f.DecodeStream(ctx, st)
		if err != nil {
			return err
		}
		t1, err := ParseType1(raw)
		if err != nil {
			return err
		}
		out.Kind = KindType1
		out.type1 = t1
		out.Embedded = true
		out.Ref.UnitsPerEm = 1000
		return nil
	}

	return nil
}

func parseEncodingEntry(ctx context.Context, f *cos.File, fd cos.Dict, defaultName string) (Encoding, bool, error) {
	encVal, ok := fd.Get("Encoding")
	if !ok {
		return NewEncoding(defaultName), false, nil
	}
	rv, err := f.Resolve(ctx, encVal)
	if err != nil {
		return NewEncoding(defaultName), false, err
	}
	switch ev := rv.(type) {
	case cos.Name:
		return NewEncoding(string(ev)), true, nil
	case cos.Dict:
		base := defaultName
		if bn := ev.NameValue("BaseEncoding"); bn != "" {
			base = bn
		}
		enc := NewEncoding(base)
		if diffVal, ok := ev.Get("Differences"); ok {
			if dr, err := f.Resolve(ctx, diffVal); err == nil {
				if arr, ok := dr.(cos.Array); ok {
					var diffs []DiffEntry
					for _, elem := range arr {
						er, err := f.Resolve(ctx, elem)
						if err != nil {
							continue
						}
						if iv, ok := cos.AsInt(er); ok {
							diffs = append(diffs, DiffEntry{IsCode: true, Code: int(iv)})
						} else if nm, ok := er.(cos.Name); ok {
							diffs = append(diffs, DiffEntry{Name: string(nm)})
						}
					}
					enc.ApplyDifferences(diffs)
				}
			}
		}
		return enc, true, nil
	default:
		return NewEncoding(defaultName), false, nil
	}
}

func parseCIDWArray(ctx context.Context, f *cos.File, wVal cos.Value) map[uint32]float64 {
	rv, err := f.Resolve(ctx, wVal)
	if err != nil {
		return nil
	}
	arr, ok := rv.(cos.Array)
	if !ok {
		return nil
	}
	widths := make(map[uint32]float64)
	i := 0
	for i+1 < len(arr) {
		firstV, e1 := f.Resolve(ctx, arr[i])
		secondV, e2 := f.Resolve(ctx, arr[i+1])
		if e1 != nil || e2 != nil {
			break
		}
		cFirst, ok := cos.AsInt(firstV)
		if !ok || cFirst < 0 {
			i++
			continue
		}
		if subArr, isArr := secondV.(cos.Array); isArr {
			for k, elem := range subArr {
				if er, err := f.Resolve(ctx, elem); err == nil {
					if w, ok := cos.AsFloat(er); ok {
						widths[uint32(int(cFirst)+k)] = w
					}
				}
			}
			i += 2
			continue
		}
		if i+2 >= len(arr) {
			break
		}
		cLast, ok2 := cos.AsInt(secondV)
		thirdV, e3 := f.Resolve(ctx, arr[i+2])
		if !ok2 || e3 != nil {
			i++
			continue
		}
		w, ok3 := cos.AsFloat(thirdV)
		if ok3 && cLast >= cFirst && cLast-cFirst <= 65536 {
			for c := cFirst; c <= cLast; c++ {
				widths[uint32(c)] = w
			}
		}
		i += 3
	}
	return widths
}

// DecodeString decodes raw PDF character bytes into positioned DecodedGlyphs.
func (fn *Font) DecodeString(raw []byte) []DecodedGlyph {
	if fn == nil || len(raw) == 0 {
		return nil
	}
	fn.mu.Lock()
	defer fn.mu.Unlock()
	if fn.IsComposite {
		units := fn.CMap.DecodeCodeUnits(raw, 2)
		out := make([]DecodedGlyph, 0, len(units))
		for _, cu := range units {
			out = append(out, fn.decodeCompositeUnit(cu, true))
		}
		return out
	}

	out := make([]DecodedGlyph, 0, len(raw))
	for _, b := range raw {
		out = append(out, fn.decodeSimpleByte(b, true))
	}
	return out
}

// DecodeEach decodes raw PDF character bytes one glyph at a time without
// allocating a slice of glyphs or outlines (when needOutline is false),
// stopping immediately if emit returns a non-nil error.
func (fn *Font) DecodeEach(raw []byte, needOutline bool, emit func(DecodedGlyph) error) error {
	if fn == nil || len(raw) == 0 {
		return nil
	}
	if fn.IsComposite {
		for i := 0; i < len(raw); {
			fn.mu.Lock()
			cu, n := fn.CMap.NextCodeUnit(raw[i:], 2)
			var dg DecodedGlyph
			if n > 0 {
				dg = fn.decodeCompositeUnit(cu, needOutline)
			}
			fn.mu.Unlock()
			if n <= 0 {
				break
			}
			i += n
			if err := emit(dg); err != nil {
				return err
			}
		}
		return nil
	}

	for _, b := range raw {
		fn.mu.Lock()
		dg := fn.decodeSimpleByte(b, needOutline)
		fn.mu.Unlock()
		if err := emit(dg); err != nil {
			return err
		}
	}
	return nil
}

func (fn *Font) decodeCompositeUnit(cu text.CodeUnit, needOutline bool) DecodedGlyph {
	cid, _ := fn.CMap.LookupCID(cu)
	dg := DecodedGlyph{
		CharCode: cu.Code,
		ByteLen:  cu.ByteLen,
		CID:      cid,
		Upem:     float64(max(1, int(fn.Ref.UnitsPerEm))),
	}

	if fn.ToUnicode != nil {
		if u, ok := fn.ToUnicode.LookupUnicode(cu); ok {
			dg.Unicode = u
		}
	}

	w := fn.DefaultCIDWidth
	if fn.CIDWidths != nil {
		if cw, ok := fn.CIDWidths[cid]; ok {
			w = cw
		}
	}
	dg.Width1000 = w

	gid := cid
	if fn.CIDToGID != nil {
		if int(cid) < len(fn.CIDToGID) {
			gid = uint32(fn.CIDToGID[cid])
		} else {
			gid = 0
		}
	}

	switch fn.Kind {
	case KindOutlineFace:
		if fn.Embedded {
			dg.GID = gid
			if needOutline {
				dg.Outline = fn.cachedFaceOutline(gtfont.GID(gid))
			}
		} else {
			// Substituted unembedded CIDFont: map via resolved Unicode rune when available
			var r rune
			for _, ch := range dg.Unicode {
				r = ch
				break
			}
			if r != 0 {
				if subGID, ok := fn.face.NominalGlyph(r); ok {
					dg.GID = uint32(subGID)
					if needOutline {
						dg.Outline = fn.cachedFaceOutline(subGID)
					}
					natAdv := float64(fn.face.HorizontalAdvance(subGID)) * 1000.0 / dg.Upem
					if fn.afmWidthFn != nil && natAdv > 1 {
						targetW := fn.afmWidthFn("", r)
						dg.VisualScale = clampGlyphScale(targetW / natAdv)
					}
				}
			}
		}

	case KindRawCFF:
		if fn.CIDToGID == nil && fn.cffCIDToGID != nil {
			gid = fn.cffCIDToGID[cid]
		}
		dg.GID = gid
		dg.Upem = float64(max(1, int(fn.Ref.UnitsPerEm)))
		if needOutline {
			dg.Outline = fn.cachedRawCFFOutline(gid)
		}
	}

	if dg.Unicode == "" && fn.CIDOrdering != "" {
		if u, ok := text.LookupAdobeCIDUnicode(fn.CIDOrdering, cid); ok {
			dg.Unicode = u
		}
	}
	if dg.Unicode == "" && cid >= 0x20 && cid <= 0x7E {
		dg.Unicode = string(rune(cid))
	}
	return dg
}

func (fn *Font) decodeSimpleByte(c byte, needOutline bool) DecodedGlyph {
	cu := text.CodeUnit{Code: uint32(c), ByteLen: 1}
	gname := fn.Encoding.Names[c]
	r, hasRune := GlyphToUnicode(gname)

	dg := DecodedGlyph{
		CharCode:  uint32(c),
		ByteLen:   1,
		GlyphName: gname,
		Upem:      float64(max(1, int(fn.Ref.UnitsPerEm))),
	}

	if fn.ToUnicode != nil {
		if u, ok := fn.ToUnicode.LookupUnicode(cu); ok {
			dg.Unicode = u
		}
	}
	if dg.Unicode == "" && hasRune {
		dg.Unicode = string(r)
	}

	hasPDFWidth := false
	if fn.HasWidths && int(c) >= fn.FirstChar && int(c) <= fn.LastChar && int(c)-fn.FirstChar < len(fn.Widths) {
		dg.Width1000 = fn.Widths[int(c)-fn.FirstChar]
		hasPDFWidth = true
	}

	switch fn.Kind {
	case KindType3:
		dg.Upem = 1000
		if !hasPDFWidth {
			dg.Width1000 = fn.MissingW
		}
		// Scale Type 3 width from glyph space into 1/1000 text space via FontMatrix[0]
		dg.Width1000 = dg.Width1000 * math.Abs(fn.FontMatrix[0]) * 1000.0
		if needOutline && gname != "" && fn.CharProcs != nil {
			dg.Type3Stream = fn.CharProcs[gname]
		}
		return dg

	case KindType1:
		dg.Upem = 1000
		if fn.type1 != nil {
			if gid, ok := fn.type1.GIDByName(gname); ok {
				dg.GID = gid
				if needOutline || !hasPDFWidth {
					p, t1w, err := fn.type1.OutlineByGID(gid)
					if needOutline && err == nil && len(p.Verbs) > 0 {
						dg.Outline = &p
					}
					if !hasPDFWidth {
						dg.Width1000 = t1w
					}
				}
			}
		}
		return dg

	case KindRawCFF:
		dg.Upem = 1000
		gid := uint32(c)
		if gname != "" && fn.cffNameToGID != nil {
			if mapped, ok := fn.cffNameToGID[gname]; ok {
				gid = mapped
			}
		}
		dg.GID = gid
		if needOutline {
			dg.Outline = fn.cachedRawCFFOutline(gid)
		}
		if !hasPDFWidth {
			dg.Width1000 = 600
		}
		return dg

	case KindOutlineFace:
		if fn.face == nil {
			return dg
		}
		var gid gtfont.GID
		found := false
		// ISO 32000-2 §9.6.5.4: symbolic TrueType or TrueType subsets lacking a
		// Unicode (3,1)/(0,*) cmap address glyphs via (3,0) Microsoft Symbol or
		// (1,0) Macintosh Roman byte cmaps directly from character code c.
		if fn.Embedded && ((fn.Symbolic && !fn.HasEnc) || (fn.sfntMap != nil && !fn.sfntMap.hasUnicode)) {
			if g, ok := fn.sfntMap.lookupSym30(0xF000 + uint16(c)); ok {
				gid, found = gtfont.GID(g), true
			} else if g, ok := fn.sfntMap.lookupSym30(uint16(c)); ok {
				gid, found = gtfont.GID(g), true
			} else if g, ok := fn.sfntMap.lookupMac10(c); ok {
				gid, found = gtfont.GID(g), true
			} else if g, ok := fn.face.NominalGlyph(rune(c)); ok && g != 0 {
				gid, found = g, true
			} else if g, ok := fn.face.NominalGlyph(rune(0xF000 + int(c))); ok && g != 0 {
				gid, found = g, true
			}
		}
		if !found && hasRune {
			if g, ok := fn.face.NominalGlyph(r); ok && g != 0 {
				gid, found = g, true
			}
		}
		if !found && dg.Unicode != "" {
			for _, ur := range dg.Unicode {
				if g, ok := fn.face.NominalGlyph(ur); ok && g != 0 {
					gid, found = g, true
					break
				}
			}
		}
		if !found && fn.Embedded && fn.sfntMap != nil {
			if g, ok := fn.sfntMap.lookupSym30(0xF000 + uint16(c)); ok {
				gid, found = gtfont.GID(g), true
			} else if g, ok := fn.sfntMap.lookupSym30(uint16(c)); ok {
				gid, found = gtfont.GID(g), true
			} else if g, ok := fn.sfntMap.lookupMac10(c); ok {
				gid, found = gtfont.GID(g), true
			}
		}
		if !found && fn.Embedded {
			gid = gtfont.GID(c)
			found = true
		}

		if found {
			dg.GID = uint32(gid)
			if needOutline {
				dg.Outline = fn.cachedFaceOutline(gid)
			}
			natAdv := float64(fn.face.HorizontalAdvance(gid)) * 1000.0 / dg.Upem
			if !hasPDFWidth {
				if fn.afmWidthFn != nil {
					dg.Width1000 = fn.afmWidthFn(gname, r)
				} else {
					dg.Width1000 = natAdv
				}
			}
			if !fn.Embedded && natAdv > 1 && dg.Width1000 > 1 {
				dg.VisualScale = clampGlyphScale(dg.Width1000 / natAdv)
			}
		} else if !hasPDFWidth {
			if fn.afmWidthFn != nil {
				dg.Width1000 = fn.afmWidthFn(gname, r)
			} else {
				dg.Width1000 = 500
			}
		}
	}
	return dg
}

func (fn *Font) cachedFaceOutline(gid gtfont.GID) *displaylist.Path {
	key := uint32(gid)
	if fn.outlineCache != nil {
		if c, ok := fn.outlineCache[key]; ok {
			return c.path
		}
	} else {
		fn.outlineCache = make(map[uint32]cachedOutline)
	}
	var p *displaylist.Path
	if fn.cffGuard == nil || fn.cffGuard.validateGlyph(key) {
		p = extractFaceOutline(fn.face, gid)
	}
	fn.outlineCache[key] = cachedOutline{path: p}
	return p
}

func (fn *Font) cachedRawCFFOutline(gid uint32) *displaylist.Path {
	if fn.outlineCache != nil {
		if c, ok := fn.outlineCache[gid]; ok {
			return c.path
		}
	} else {
		fn.outlineCache = make(map[uint32]cachedOutline)
	}
	var p *displaylist.Path
	if fn.cffGuard == nil || fn.cffGuard.validateGlyph(gid) {
		p = extractRawCFFOutline(fn.rawCFF, gid)
	}
	fn.outlineCache[gid] = cachedOutline{path: p}
	return p
}

func extractFaceOutline(face *gtfont.Face, gid gtfont.GID) *displaylist.Path {
	if face == nil {
		return nil
	}
	outline, ok := face.GlyphDataOutline(gid)
	if !ok || len(outline.Segments) == 0 {
		return nil
	}
	p := segmentsToPath(outline.Segments)
	if len(p.Verbs) == 0 {
		return nil
	}
	return &p
}

func extractRawCFFOutline(parsed *cff.CFF, gid uint32) *displaylist.Path {
	if parsed == nil || int(gid) >= len(parsed.Charstrings) {
		return nil
	}
	segs, _, err := parsed.LoadGlyph(tables.GlyphID(gid))
	if err != nil || len(segs) == 0 {
		return nil
	}
	p := segmentsToPath(segs)
	if len(p.Verbs) == 0 {
		return nil
	}
	return &p
}

func segmentsToPath(segs []ot.Segment) displaylist.Path {
	var p displaylist.Path
	var start displaylist.Point
	inSub := false
	for _, s := range segs {
		switch s.Op {
		case ot.SegmentOpMoveTo:
			if inSub {
				p.Close()
			}
			pt := displaylist.Point{X: float64(s.Args[0].X), Y: float64(s.Args[0].Y)}
			p.MoveTo(pt)
			start = pt
			inSub = true
		case ot.SegmentOpLineTo:
			pt := displaylist.Point{X: float64(s.Args[0].X), Y: float64(s.Args[0].Y)}
			p.LineTo(pt)
		case ot.SegmentOpQuadTo:
			c := displaylist.Point{X: float64(s.Args[0].X), Y: float64(s.Args[0].Y)}
			e := displaylist.Point{X: float64(s.Args[1].X), Y: float64(s.Args[1].Y)}
			p.QuadTo(c, e)
		case ot.SegmentOpCubeTo:
			c1 := displaylist.Point{X: float64(s.Args[0].X), Y: float64(s.Args[0].Y)}
			c2 := displaylist.Point{X: float64(s.Args[1].X), Y: float64(s.Args[1].Y)}
			e := displaylist.Point{X: float64(s.Args[2].X), Y: float64(s.Args[2].Y)}
			p.CubicTo(c1, c2, e)
		}
	}
	if inSub {
		_ = start
		p.Close()
	}
	return p
}

func clampGlyphScale(ratio float64) float64 {
	if ratio < 0.72 {
		return 0.72
	}
	if ratio > 1.28 {
		return 1.28
	}
	return ratio
}

func stripSubsetTag(name string) string {
	if len(name) > 7 && name[6] == '+' {
		ok := true
		for i := 0; i < 6; i++ {
			if name[i] < 'A' || name[i] > 'Z' {
				ok = false
				break
			}
		}
		if ok {
			return name[7:]
		}
	}
	return strings.TrimSpace(name)
}
