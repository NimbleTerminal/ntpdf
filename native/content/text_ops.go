// Copyright (c) 2026 Neomantra Corp
// SPDX-License-Identifier: MIT

package content

import (
	"fmt"
	"math"
	"strings"

	"nimbleterminal.dev/ntpdf/native"
	"nimbleterminal.dev/ntpdf/native/cos"
	"nimbleterminal.dev/ntpdf/native/displaylist"
	"nimbleterminal.dev/ntpdf/native/font"
)

type textState struct {
	charSpace  float64
	wordSpace  float64
	horizScale float64 // percentage (default 100)
	leading    float64
	fontName   string
	font       *font.Font
	fontSize   float64
	renderMode displaylist.TextRenderMode
	rise       float64

	inBT     bool
	tm       displaylist.Matrix
	tlm      displaylist.Matrix
	clipPath displaylist.Path
}

func defaultTextState() textState {
	return textState{
		horizScale: 100.0,
		tm:         displaylist.Identity(),
		tlm:        displaylist.Identity(),
	}
}

func fontProfileMask(p native.Profile) uint32 {
	feats := [...]native.Feature{
		native.FeatureText,
		native.FeatureToUnicode,
		native.FeatureCID,
		native.FeatureType3,
		native.FeatureTrueType,
		native.FeatureType1,
		native.FeatureCFF,
		native.FeatureStandard14,
		native.FeatureCMap,
		native.FeatureBrokenXRef,
	}
	var mask uint32
	for i, f := range feats {
		if p.SupportsAndAllows(f) {
			mask |= 1 << uint(i)
		}
	}
	return mask
}

func (it *interpreter) resolveFont(name string, resources cos.Dict) (*font.Font, error) {
	fDictVal, ok := resources.Get("Font")
	if !ok {
		return nil, fmt.Errorf("native/content: missing /Font in resources for %q", name)
	}
	rv, err := it.file.Resolve(it.ctx, fDictVal)
	if err != nil {
		return nil, err
	}
	fMap, ok := rv.(cos.Dict)
	if !ok {
		return nil, fmt.Errorf("native/content: /Font is not a dictionary")
	}
	entryVal, ok := fMap.Get(name)
	if !ok {
		return nil, fmt.Errorf("native/content: font %q not found in /Font resources", name)
	}

	return it.loadFont(entryVal, name)
}

func (it *interpreter) loadFont(entryVal cos.Value, cacheKey string) (*font.Font, error) {
	var refObj int
	if ref, isRef := entryVal.(cos.Ref); isRef && ref.Obj > 0 {
		refObj = ref.Obj
		cacheKey = fmt.Sprintf("obj:%d", ref.Obj)
	}
	if cached, ok := it.fontCache[cacheKey]; ok && cacheKey != "" {
		return cached, nil
	}
	mask := fontProfileMask(it.profile)
	if refObj > 0 && it.doc != nil {
		if v, ok := it.doc.LoadCachedFont(refObj, mask); ok {
			if cached, ok := v.(*font.Font); ok && cached != nil {
				it.fontCache[cacheKey] = cached
				return cached, nil
			}
		}
	}
	loaded, err := font.Load(it.ctx, it.file, entryVal, it.profile)
	if err != nil {
		return nil, err
	}
	if cacheKey != "" {
		it.fontCache[cacheKey] = loaded
	}
	if refObj > 0 && it.doc != nil {
		it.doc.StoreCachedFont(refObj, mask, loaded)
	}
	return loaded, nil
}

func (it *interpreter) handleTextOp(
	op string,
	ops []operand,
	resources cos.Dict,
	gs *graphicsState,
	span displaylist.SourceSpan,
) ([]displaylist.Item, error) {
	switch op {
	case "BT":
		if err := it.requireFeature(native.FeatureText); err != nil {
			return nil, err
		}
		gs.text.inBT = true
		gs.text.tm = displaylist.Identity()
		gs.text.tlm = displaylist.Identity()
		gs.text.clipPath = displaylist.Path{}
		return nil, nil

	case "ET":
		var out []displaylist.Item
		if !it.metadataOnly && gs.text.renderMode >= displaylist.TextFillClip && len(gs.text.clipPath.Verbs) > 0 {
			if err := it.requireFeature(native.FeatureTextClip); err != nil {
				return nil, err
			}
			inPlace := gs.scopeHasClip
			out = append(out, displaylist.Item{
				Kind:   displaylist.ItemPushClip,
				Source: span,
				Clip: &displaylist.ClipScope{
					Path:    clonePath(gs.text.clipPath),
					Rule:    displaylist.FillNonZero,
					CTM:     displaylist.Identity(),
					InPlace: inPlace,
				},
			})
			if !inPlace {
				gs.scopeHasClip = true
				gs.clipDepth++
			}
		}
		gs.text.inBT = false
		gs.text.clipPath = displaylist.Path{}
		return out, nil

	case "Tc":
		if len(ops) >= 1 {
			if v, ok := ops[len(ops)-1].asFloat(); ok {
				gs.text.charSpace = v
			}
		}
		return nil, nil

	case "Tw":
		if len(ops) >= 1 {
			if v, ok := ops[len(ops)-1].asFloat(); ok {
				gs.text.wordSpace = v
			}
		}
		return nil, nil

	case "Tz":
		if len(ops) >= 1 {
			if v, ok := ops[len(ops)-1].asFloat(); ok && v != 0 {
				gs.text.horizScale = v
			}
		}
		return nil, nil

	case "TL":
		if len(ops) >= 1 {
			if v, ok := ops[len(ops)-1].asFloat(); ok {
				gs.text.leading = v
			}
		}
		return nil, nil

	case "Tf":
		if len(ops) >= 2 && ops[len(ops)-2].tok.Kind == cos.TokName {
			fname := ops[len(ops)-2].tok.Str
			fsize, ok := ops[len(ops)-1].asFloat()
			if ok {
				fn, err := it.resolveFont(fname, resources)
				if err != nil {
					return nil, err
				}
				gs.text.fontName = fname
				gs.text.font = fn
				gs.text.fontSize = fsize
			}
		}
		return nil, nil

	case "Tr":
		if len(ops) >= 1 {
			if v, ok := ops[len(ops)-1].asInt(); ok && v >= 0 && v <= 7 {
				mode := displaylist.TextRenderMode(v)
				if !it.metadataOnly {
					if mode >= displaylist.TextFillClip {
						if err := it.requireFeature(native.FeatureTextClip); err != nil {
							return nil, err
						}
					}
					if mode == displaylist.TextStroke || mode == displaylist.TextFillStroke ||
						mode == displaylist.TextStrokeClip || mode == displaylist.TextFillStrokeClip {
						if err := it.requireFeature(native.FeaturePathStroke); err != nil {
							return nil, err
						}
					}
				}
				gs.text.renderMode = mode
			}
		}
		return nil, nil

	case "Ts":
		if len(ops) >= 1 {
			if v, ok := ops[len(ops)-1].asFloat(); ok {
				gs.text.rise = v
			}
		}
		return nil, nil

	case "Td":
		if len(ops) >= 2 {
			tx, ok1 := ops[len(ops)-2].asFloat()
			ty, ok2 := ops[len(ops)-1].asFloat()
			if ok1 && ok2 {
				gs.text.tlm = gs.text.tlm.Mul(displaylist.Matrix{1, 0, 0, 1, tx, ty})
				gs.text.tm = gs.text.tlm
			}
		}
		return nil, nil

	case "TD":
		if len(ops) >= 2 {
			tx, ok1 := ops[len(ops)-2].asFloat()
			ty, ok2 := ops[len(ops)-1].asFloat()
			if ok1 && ok2 {
				gs.text.leading = -ty
				gs.text.tlm = gs.text.tlm.Mul(displaylist.Matrix{1, 0, 0, 1, tx, ty})
				gs.text.tm = gs.text.tlm
			}
		}
		return nil, nil

	case "Tm":
		if len(ops) >= 6 {
			var m displaylist.Matrix
			for i := 0; i < 6; i++ {
				v, ok := ops[len(ops)-6+i].asFloat()
				if !ok {
					return nil, nil
				}
				m[i] = v
			}
			gs.text.tm = m
			gs.text.tlm = m
		}
		return nil, nil

	case "T*":
		gs.text.tlm = gs.text.tlm.Mul(displaylist.Matrix{1, 0, 0, 1, 0, -gs.text.leading})
		gs.text.tm = gs.text.tlm
		return nil, nil

	case "Tj":
		if err := it.requireFeature(native.FeatureText); err != nil {
			return nil, err
		}
		if len(ops) >= 1 {
			raw, ok := operandBytes(ops[len(ops)-1])
			if ok {
				return it.showTextRun([]tjSegment{{isBytes: true, raw: raw}}, gs, span)
			}
		}
		return nil, nil

	case "'":
		if err := it.requireFeature(native.FeatureText); err != nil {
			return nil, err
		}
		gs.text.tlm = gs.text.tlm.Mul(displaylist.Matrix{1, 0, 0, 1, 0, -gs.text.leading})
		gs.text.tm = gs.text.tlm
		if len(ops) >= 1 {
			if raw, ok := operandBytes(ops[len(ops)-1]); ok {
				return it.showTextRun([]tjSegment{{isBytes: true, raw: raw}}, gs, span)
			}
		}
		return nil, nil

	case "\"":
		if err := it.requireFeature(native.FeatureText); err != nil {
			return nil, err
		}
		if len(ops) >= 3 {
			if aw, ok := ops[len(ops)-3].asFloat(); ok {
				gs.text.wordSpace = aw
			}
			if ac, ok := ops[len(ops)-2].asFloat(); ok {
				gs.text.charSpace = ac
			}
			gs.text.tlm = gs.text.tlm.Mul(displaylist.Matrix{1, 0, 0, 1, 0, -gs.text.leading})
			gs.text.tm = gs.text.tlm
			if raw, ok := operandBytes(ops[len(ops)-1]); ok {
				return it.showTextRun([]tjSegment{{isBytes: true, raw: raw}}, gs, span)
			}
		}
		return nil, nil

	case "TJ":
		if err := it.requireFeature(native.FeatureText); err != nil {
			return nil, err
		}
		if len(ops) >= 1 && ops[len(ops)-1].tok.Kind == cos.TokArrayStart {
			var segs []tjSegment
			for _, elem := range ops[len(ops)-1].array {
				if raw, ok := operandBytes(elem); ok {
					segs = append(segs, tjSegment{isBytes: true, raw: raw})
				} else if adj, ok := elem.asFloat(); ok {
					segs = append(segs, tjSegment{adj: adj})
				}
			}
			return it.showTextRun(segs, gs, span)
		}
		return nil, nil
	}
	return nil, nil
}

type tjSegment struct {
	isBytes bool
	raw     []byte
	adj     float64
}

func operandBytes(o operand) ([]byte, bool) {
	if o.tok.Kind == cos.TokLiteralString || o.tok.Kind == cos.TokHexString {
		return o.tok.Bytes, true
	}
	return nil, false
}

func (it *interpreter) showTextRun(segs []tjSegment, gs *graphicsState, span displaylist.SourceSpan) ([]displaylist.Item, error) {
	fn := gs.text.font
	if fn == nil {
		return nil, nil
	}
	tfs := gs.text.fontSize
	th := gs.text.horizScale / 100.0
	ts := gs.text.rise
	startTM := gs.text.tm

	if it.streamMetadata {
		m := gs.ctm.Mul(startTM)
		effSizePt := math.Hypot(gs.ctm[0], gs.ctm[1]) * math.Hypot(startTM[0], startTM[1]) * math.Abs(tfs)
		if effSizePt == 0 {
			effSizePt = math.Abs(tfs)
		}
		em := max(1.0, effSizePt)
		fontName := fn.Ref.BaseFont
		hidden := it.ocHiddenDepth > 0

		var runDir displaylist.Point
		if fn.Vertical {
			sy := -1.0
			if tfs < 0 {
				sy = 1.0
			}
			dx, dy := m[2]*sy, m[3]*sy
			if norm := math.Hypot(dx, dy); norm > 0 {
				runDir = displaylist.Point{X: dx / norm, Y: dy / norm}
			} else {
				runDir = displaylist.Point{X: 0, Y: -1}
			}
		} else {
			sx := 1.0
			if tfs*th < 0 {
				sx = -1.0
			}
			dx, dy := m[0]*sx, m[1]*sx
			if norm := math.Hypot(dx, dy); norm > 0 {
				runDir = displaylist.Point{X: dx / norm, Y: dy / norm}
			} else {
				runDir = displaylist.Point{X: 1, Y: 0}
			}
		}

		for _, seg := range segs {
			if it.ctx != nil {
				if err := it.ctx.Err(); err != nil {
					return nil, err
				}
			}
			if !seg.isBytes {
				if fn.Vertical {
					dy := -(seg.adj / 1000.0) * tfs
					gs.text.tm = gs.text.tm.Mul(displaylist.Matrix{1, 0, 0, 1, 0, dy})
				} else {
					dx := -(seg.adj / 1000.0) * tfs * th
					gs.text.tm = gs.text.tm.Mul(displaylist.Matrix{1, 0, 0, 1, dx, 0})
				}
				continue
			}
			if err := fn.DecodeEach(seg.raw, false, func(dg font.DecodedGlyph) error {
				if it.ctx != nil {
					if err := it.ctx.Err(); err != nil {
						return err
					}
				}
				pageBefore := gs.ctm.Mul(gs.text.tm).Transform(displaylist.Point{X: 0, Y: ts})
				tw := 0.0
				if dg.ByteLen == 1 && dg.CharCode == 0x20 {
					tw = gs.text.wordSpace
				}
				if fn.Vertical {
					ty := ((dg.Width1000 / 1000.0) * tfs) + gs.text.charSpace + tw
					gs.text.tm = gs.text.tm.Mul(displaylist.Matrix{1, 0, 0, 1, 0, ty})
				} else {
					tx := (((dg.Width1000 / 1000.0) * tfs) + gs.text.charSpace + tw) * th
					gs.text.tm = gs.text.tm.Mul(displaylist.Matrix{1, 0, 0, 1, tx, 0})
				}
				if hidden || dg.Unicode == "" || it.onMetadataRun == nil {
					return nil
				}
				pageAfter := gs.ctm.Mul(gs.text.tm).Transform(displaylist.Point{X: 0, Y: ts})
				glyph := TextGlyph{
					Font: fontName, FontSize: em, Text: dg.Unicode, Origin: pageBefore,
					Advance: displaylist.Point{X: pageAfter.X - pageBefore.X, Y: pageAfter.Y - pageBefore.Y},
					Dir:     runDir,
				}
				if err := it.onMetadataRun(glyph); err != nil {
					return err
				}
				if it.ctx != nil {
					if err := it.ctx.Err(); err != nil {
						return err
					}
				}
				return nil
			}); err != nil {
				return nil, err
			}
		}
		return nil, nil
	}

	var placed []displaylist.PlacedGlyph
	var uniBuf strings.Builder
	var runBBox displaylist.Rect
	firstBox := true

	for _, seg := range segs {
		if !seg.isBytes {
			// TJ adjustment in thousandths of text space (positive moves left/up)
			if fn.Vertical {
				dy := -(seg.adj / 1000.0) * tfs
				gs.text.tm = gs.text.tm.Mul(displaylist.Matrix{1, 0, 0, 1, 0, dy})
			} else {
				dx := -(seg.adj / 1000.0) * tfs * th
				gs.text.tm = gs.text.tm.Mul(displaylist.Matrix{1, 0, 0, 1, dx, 0})
			}
			continue
		}

		decoded := fn.DecodeString(seg.raw)
		for _, dg := range decoded {
			pageBefore := gs.ctm.Mul(gs.text.tm).Transform(displaylist.Point{X: 0, Y: ts})

			var pageOutline *displaylist.Path
			var type3Items []displaylist.Item
			var gBox displaylist.Rect

			if it.ocHiddenDepth == 0 && !it.metadataOnly {
				if fn.Kind == font.KindType3 && dg.Type3Stream != nil {
					raw, err := it.file.DecodeStream(it.ctx, dg.Type3Stream)
					if err != nil {
						return nil, err
					}
					charGS := gs.clone()
					charGS.ctm = gs.ctm.Mul(gs.text.tm).
						Mul(displaylist.Matrix{tfs * th, 0, 0, tfs, 0, ts}).
						Mul(fn.FontMatrix)
					savedT3 := it.inType3Uncoloured
					it.inType3Uncoloured = false
					t3Items, err := it.runStream(dg.Type3Stream.ObjID, raw, fn.Type3Res, charGS, it.curDepth+1)
					it.inType3Uncoloured = savedT3
					if err != nil {
						return nil, err
					}
					type3Items = t3Items
				} else if dg.Outline != nil && len(dg.Outline.Verbs) > 0 {
					xScale := 1.0
					if dg.VisualScale > 0 {
						xScale = dg.VisualScale
					}
					upem := max(1.0, dg.Upem)
					glyphMat := gs.ctm.Mul(gs.text.tm).Mul(displaylist.Matrix{
						(tfs * th / upem) * xScale, 0,
						0, tfs / upem,
						0, ts,
					})
					tp := transformPath(*dg.Outline, glyphMat)
					pageOutline = &tp
					gBox = pathBounds(tp)
					if gs.text.renderMode >= displaylist.TextFillClip {
						gs.text.clipPath.Verbs = append(gs.text.clipPath.Verbs, tp.Verbs...)
						gs.text.clipPath.Points = append(gs.text.clipPath.Points, tp.Points...)
					}
				}
			}

			// Advance text matrix per ISO 32000-2 §9.4.4
			tw := 0.0
			if dg.ByteLen == 1 && dg.CharCode == 0x20 {
				tw = gs.text.wordSpace
			}
			if fn.Vertical {
				ty := ((dg.Width1000 / 1000.0) * tfs) + gs.text.charSpace + tw
				gs.text.tm = gs.text.tm.Mul(displaylist.Matrix{1, 0, 0, 1, 0, ty})
			} else {
				tx := (((dg.Width1000 / 1000.0) * tfs) + gs.text.charSpace + tw) * th
				gs.text.tm = gs.text.tm.Mul(displaylist.Matrix{1, 0, 0, 1, tx, 0})
			}

			pageAfter := gs.ctm.Mul(gs.text.tm).Transform(displaylist.Point{X: 0, Y: ts})
			advVec := displaylist.Point{X: pageAfter.X - pageBefore.X, Y: pageAfter.Y - pageBefore.Y}

			if gBox.Empty() {
				// Metric fallback box for space / Type 3 glyphs
				topPt := gs.ctm.Mul(gs.text.tm).Transform(displaylist.Point{X: 0, Y: ts + 0.75*tfs})
				gBox = displaylist.Rect{
					X0: min(pageBefore.X, topPt.X),
					Y0: min(pageBefore.Y, topPt.Y),
					X1: max(pageAfter.X, topPt.X),
					Y1: max(pageAfter.Y, topPt.Y),
				}.Normalize()
			}
			uniBuf.WriteString(dg.Unicode)
			placed = append(placed, displaylist.PlacedGlyph{
				GID:      dg.GID,
				CharCode: dg.CharCode,
				Unicode:  dg.Unicode,
				Origin:   pageBefore,
				Advance:  advVec,
				BBox:     gBox,
				Outline:  pageOutline,
				Type3Ops: type3Items,
			})
		}
	}

	if len(placed) == 0 || it.ocHiddenDepth > 0 {
		return nil, nil
	}

	fullText := uniBuf.String()
	if strings.TrimSpace(fullText) != "" {
		for _, pg := range placed {
			if pg.BBox.Empty() {
				continue
			}
			if firstBox {
				runBBox = pg.BBox
				firstBox = false
			} else {
				runBBox.X0 = min(runBBox.X0, pg.BBox.X0)
				runBBox.Y0 = min(runBBox.Y0, pg.BBox.Y0)
				runBBox.X1 = max(runBBox.X1, pg.BBox.X1)
				runBBox.Y1 = max(runBBox.Y1, pg.BBox.Y1)
			}
		}
	}

	effSizePt := math.Hypot(gs.ctm[0], gs.ctm[1]) * math.Hypot(startTM[0], startTM[1]) * math.Abs(tfs)
	if effSizePt == 0 {
		effSizePt = math.Abs(tfs)
	}

	run := &displaylist.GlyphRun{
		Font:        fn.Ref,
		FontSize:    effSizePt,
		RenderMode:  gs.text.renderMode,
		CTM:         gs.ctm,
		TextMatrix:  startTM,
		Fill:        gs.currentFillPaint(),
		Stroke:      gs.currentStrokePaint(),
		StrokeStyle: gs.stroke,
		Blend:       gs.blend,
		AIS:         gs.ais,
		SoftMask:    gs.softMask,
		Glyphs:      placed,
		Unicode:     uniBuf.String(),
		BBox:        runBBox,
	}
	return []displaylist.Item{{
		Kind:   displaylist.ItemGlyphRun,
		Source: span,
		Glyphs: run,
	}}, nil
}

func transformPath(src displaylist.Path, m displaylist.Matrix) displaylist.Path {
	out := displaylist.Path{
		Verbs:  make([]displaylist.PathVerb, len(src.Verbs)),
		Points: make([]displaylist.Point, len(src.Points)),
	}
	copy(out.Verbs, src.Verbs)
	for i, pt := range src.Points {
		out.Points[i] = m.Transform(pt)
	}
	return out
}

func pathBounds(p displaylist.Path) displaylist.Rect {
	if len(p.Points) == 0 {
		return displaylist.Rect{}
	}
	r := displaylist.Rect{
		X0: p.Points[0].X,
		Y0: p.Points[0].Y,
		X1: p.Points[0].X,
		Y1: p.Points[0].Y,
	}
	for _, pt := range p.Points[1:] {
		if pt.X < r.X0 {
			r.X0 = pt.X
		}
		if pt.Y < r.Y0 {
			r.Y0 = pt.Y
		}
		if pt.X > r.X1 {
			r.X1 = pt.X
		}
		if pt.Y > r.Y1 {
			r.Y1 = pt.Y
		}
	}
	return r
}
