// Copyright (c) 2026 Neomantra Corp
// SPDX-License-Identifier: MIT

package content

import (
	"fmt"
	"math"
	"slices"
	"strings"

	"nimbleterminal.dev/ntpdf/native"
	"nimbleterminal.dev/ntpdf/native/color"
	"nimbleterminal.dev/ntpdf/native/cos"
	"nimbleterminal.dev/ntpdf/native/displaylist"
)

// interpretPageAnnotations appends visible annotation and AcroForm widget
// appearances onto the page display list per ISO 32000-2 §12.5.5 & §12.7.
func (it *interpreter) interpretPageAnnotations(pageDict, pageResources cos.Dict) ([]displaylist.Item, error) {
	annotsVal, ok := pageDict.Get("Annots")
	if !ok {
		return nil, nil
	}
	rv, err := it.file.Resolve(it.ctx, annotsVal)
	if err != nil {
		return nil, err
	}
	arr, ok := rv.(cos.Array)
	if !ok || len(arr) == 0 {
		return nil, nil
	}

	var out []displaylist.Item
	for idx, elem := range arr {
		ev, err := it.file.Resolve(it.ctx, elem)
		if err != nil {
			continue
		}
		ad, ok := ev.(cos.Dict)
		if !ok {
			continue
		}

		// ISO 32000-2 §12.5.3 Table 167: skip Hidden (bit 2 = 2) and NoView (bit 6 = 32)
		flags, _ := ad.IntValue("F")
		if flags&(2|32) != 0 {
			continue
		}
		if ocVal, hasOC := ad.Get("OC"); hasOC {
			if err := it.requireFeature(native.FeatureOptionalContent); err != nil {
				return nil, err
			}
			if !it.doc.OCVisible(it.ctx, ocVal) {
				continue
			}
		}

		subtype := ad.NameValue("Subtype")
		if subtype == "Popup" {
			continue
		}
		if subtype == "Widget" {
			if err := it.requireFeature(native.FeatureAcroForm); err != nil {
				return nil, err
			}
		}

		rect, okR := it.resolveRectFromDict(ad, "Rect")
		if !okR || rect.Empty() {
			continue
		}
		rect = rect.Normalize()

		apStream, err := it.resolveNormalAppearanceStream(ad)
		if err != nil {
			return nil, err
		}

		if apStream != nil {
			if err := it.requireFeature(native.FeatureAnnotAppearance); err != nil {
				return nil, err
			}
			apItems, err := it.renderAppearanceStream(fmt.Sprintf("Annot:%d", idx), apStream, rect, pageResources, 0)
			if err != nil {
				return nil, err
			}
			out = append(out, apItems...)
			continue
		}

		// Fallback visible border stroke for Link / Square annotations without /AP
		if subtype == "Link" || subtype == "Square" {
			if bw := it.annotBorderWidth(ad); bw > 0 {
				if err := it.requireFeature(native.FeatureAnnotAppearance); err != nil {
					return nil, err
				}
				col := it.annotColor(ad)
				var bp displaylist.Path
				half := 0.5 * bw
				bp.AddRect(rect.X0+half, rect.Y0+half, max(0, rect.Width()-bw), max(0, rect.Height()-bw))
				out = append(out, displaylist.Item{
					Kind:   displaylist.ItemStrokePath,
					Source: displaylist.SourceSpan{Operator: "AnnotBorder"},
					Stroke: &displaylist.StrokePath{
						Path: bp,
						Stroke: displaylist.StrokeStyle{
							Width:      bw,
							Cap:        displaylist.CapButt,
							Join:       displaylist.JoinMiter,
							MiterLimit: 10.0,
						},
						CTM: displaylist.Identity(),
						Paint: displaylist.Paint{
							Kind:  displaylist.PaintSolid,
							Color: col,
							Alpha: 1.0,
						},
						Blend: displaylist.BlendNormal,
					},
				})
			}
		}

		// Synthesize simple AcroForm text field appearance when /AP is omitted (/NeedAppearances)
		if subtype == "Widget" {
			synthItems, err := it.synthesizeWidgetAppearance(ad, rect, pageResources)
			if err != nil {
				return nil, err
			}
			out = append(out, synthItems...)
		}
	}
	return out, nil
}

func (it *interpreter) resolveNormalAppearanceStream(ad cos.Dict) (*cos.Stream, error) {
	apVal, ok := ad.Get("AP")
	if !ok {
		return nil, nil
	}
	apRes, err := it.file.Resolve(it.ctx, apVal)
	if err != nil {
		return nil, err
	}
	apDict, ok := apRes.(cos.Dict)
	if !ok {
		return nil, nil
	}
	nVal, ok := apDict.Get("N")
	if !ok {
		return nil, nil
	}
	nRes, err := it.file.Resolve(it.ctx, nVal)
	if err != nil {
		return nil, err
	}
	switch x := nRes.(type) {
	case *cos.Stream:
		return x, nil
	case cos.Dict:
		asState := ad.NameValue("AS")
		if asState != "" {
			if subVal, ok := x.Get(asState); ok {
				sv, err := it.file.Resolve(it.ctx, subVal)
				if err != nil {
					return nil, err
				}
				if st, ok := sv.(*cos.Stream); ok {
					return st, nil
				}
			}
		}
		return nil, nil
	}
	return nil, nil
}

// renderAppearanceStream implements ISO 32000-2 §12.5.5 Algorithm: Appearance
// to map the appearance Form XObject's transformed /BBox onto the annotation /Rect.
func (it *interpreter) renderAppearanceStream(
	label string,
	st *cos.Stream,
	annotRect displaylist.Rect,
	fallbackRes cos.Dict,
	depth int,
) ([]displaylist.Item, error) {
	if st.ObjID > 0 {
		if it.activeForms[st.ObjID] {
			return nil, fmt.Errorf("native/content: cycle in annotation appearance %d", st.ObjID)
		}
		it.activeForms[st.ObjID] = true
		defer delete(it.activeForms, st.ObjID)
	}

	bbox, okB := it.resolveRectFromDict(st.Dict, "BBox")
	if !okB || bbox.Empty() {
		bbox = displaylist.Rect{X0: 0, Y0: 0, X1: annotRect.Width(), Y1: annotRect.Height()}
	}
	bbox = bbox.Normalize()

	formMat := displaylist.Identity()
	if mVal, ok := st.Dict.Get("Matrix"); ok {
		if m, ok := it.resolveMatrix(mVal); ok {
			formMat = m
		}
	}

	// Step 1: Transform the 4 corners of BBox by formMat to obtain Transformed Appearance Box T
	tc := [4]displaylist.Point{
		formMat.Transform(displaylist.Point{X: bbox.X0, Y: bbox.Y0}),
		formMat.Transform(displaylist.Point{X: bbox.X1, Y: bbox.Y0}),
		formMat.Transform(displaylist.Point{X: bbox.X1, Y: bbox.Y1}),
		formMat.Transform(displaylist.Point{X: bbox.X0, Y: bbox.Y1}),
	}
	tMinX, tMaxX := tc[0].X, tc[0].X
	tMinY, tMaxY := tc[0].Y, tc[0].Y
	for _, p := range tc[1:] {
		tMinX = min(tMinX, p.X)
		tMaxX = max(tMaxX, p.X)
		tMinY = min(tMinY, p.Y)
		tMaxY = max(tMaxY, p.Y)
	}
	tw := tMaxX - tMinX
	th := tMaxY - tMinY
	if tw <= 1e-9 || th <= 1e-9 {
		return nil, nil
	}

	// Step 2: Matrix A mapping T [tMinX..tMaxX]x[tMinY..tMaxY] onto annotRect
	sx := annotRect.Width() / tw
	sy := annotRect.Height() / th
	matA := displaylist.Matrix{
		sx, 0,
		0, sy,
		annotRect.X0 - tMinX*sx,
		annotRect.Y0 - tMinY*sy,
	}
	aaMat := matA.Mul(formMat)

	apRes := fallbackRes
	if rVal, ok := st.Dict.Get("Resources"); ok {
		if rr, err := it.file.Resolve(it.ctx, rVal); err == nil {
			if rd, ok := rr.(cos.Dict); ok {
				apRes = rd
			}
		}
	}

	// Check if appearance stream carries a transparency /Group
	if grpVal, hasGrp := st.Dict.Get("Group"); hasGrp {
		if gr, err := it.file.Resolve(it.ctx, grpVal); err == nil {
			if gd, ok := gr.(cos.Dict); ok && gd.NameValue("S") == "Transparency" {
				baseGS := defaultGraphicsState()
				baseGS.ctm = matA
				return it.buildTransparencyGroupForm(label, st, gd, fallbackRes, baseGS, depth)
			}
		}
	}

	apGS := defaultGraphicsState()
	apGS.ctm = aaMat

	span := displaylist.SourceSpan{
		StreamObj:    st.ObjID,
		Operator:     "AP",
		XObjectStack: append(slices.Clone(it.xobjectStack), label),
	}

	var out []displaylist.Item
	var rectClip displaylist.Path
	rectClip.AddRect(annotRect.X0, annotRect.Y0, annotRect.Width(), annotRect.Height())
	out = append(out, displaylist.Item{
		Kind:   displaylist.ItemPushClip,
		Source: span,
		Clip: &displaylist.ClipScope{
			Path: rectClip,
			Rule: displaylist.FillNonZero,
			CTM:  displaylist.Identity(),
		},
	})

	raw, err := it.file.DecodeStream(it.ctx, st)
	if err != nil {
		return nil, err
	}
	it.xobjectStack = append(it.xobjectStack, label)
	subItems, err := it.runStream(st.ObjID, raw, apRes, apGS, depth+1)
	it.xobjectStack = it.xobjectStack[:len(it.xobjectStack)-1]
	if err != nil {
		return nil, err
	}
	out = append(out, subItems...)
	out = append(out, displaylist.Item{
		Kind:   displaylist.ItemPopClip,
		Source: span,
	})
	return out, nil
}

func (it *interpreter) annotBorderWidth(ad cos.Dict) float64 {
	if bsVal, ok := ad.Get("BS"); ok {
		if rv, err := it.file.Resolve(it.ctx, bsVal); err == nil {
			if bd, ok := rv.(cos.Dict); ok {
				if w, ok := it.dictFloat(bd, "W"); ok {
					return max(0, w)
				}
			}
		}
	}
	if bVal, ok := ad.Get("Border"); ok {
		if fs, ok := it.resolveFloatSlice(bVal); ok && len(fs) >= 3 {
			return max(0, fs[2])
		}
	}
	return 0
}

func (it *interpreter) annotColor(ad cos.Dict) displaylist.Color {
	if cVal, ok := ad.Get("C"); ok {
		if fs, ok := it.resolveFloatSlice(cVal); ok {
			switch len(fs) {
			case 1:
				return color.DeviceGray().ToSRGB([]float32{float32(fs[0])})
			case 3:
				return color.DeviceRGB().ToSRGB([]float32{float32(fs[0]), float32(fs[1]), float32(fs[2])})
			case 4:
				return color.DeviceCMYK().ToSRGB([]float32{float32(fs[0]), float32(fs[1]), float32(fs[2]), float32(fs[3])})
			}
		}
	}
	return displaylist.Color{R: 0, G: 0, B: 0, Space: "DeviceRGB"}
}

func (it *interpreter) synthesizeWidgetAppearance(ad cos.Dict, rect displaylist.Rect, pageRes cos.Dict) ([]displaylist.Item, error) {
	ft := it.inheritedFieldName(ad, "FT", 0)
	if ft != "Tx" {
		return nil, nil
	}
	valStr := it.inheritedFieldText(ad, "V", 0)
	if strings.TrimSpace(valStr) == "" {
		return nil, nil
	}

	// Merge AcroForm /DR default resources with page resources
	drRes := pageRes
	if afVal, ok := it.doc.Catalog().Get("AcroForm"); ok {
		if afr, err := it.file.Resolve(it.ctx, afVal); err == nil {
			if afd, ok := afr.(cos.Dict); ok {
				if drVal, ok := afd.Get("DR"); ok {
					if drr, err := it.file.Resolve(it.ctx, drVal); err == nil {
						if drd, ok := drr.(cos.Dict); ok {
							drRes = drd
						}
					}
				}
			}
		}
	}

	daStr := it.inheritedFieldText(ad, "DA", 0)
	if daStr == "" {
		daStr = "/Helv 12 Tf 0 g"
	}

	// Build a minimal synthetic content stream clipped to rect
	fontSz := 12.0
	fields := strings.Fields(daStr)
	for i := 0; i+1 < len(fields); i++ {
		if fields[i+1] == "Tf" {
			if v, err := parseSimpleFloat(fields[i]); err == nil && v > 0 {
				fontSz = v
			}
		}
	}
	if fontSz <= 0 {
		fontSz = max(8, min(14, rect.Height()*0.65))
	}
	baselineY := rect.Y0 + max(2.0, 0.5*(rect.Height()-fontSz*0.75))
	escaped := escapePDFLiteral(valStr)
	synth := fmt.Sprintf("q %.3f %.3f %.3f %.3f re W n BT %s %.3f %.3f Td (%s) Tj ET Q\n",
		rect.X0, rect.Y0, rect.Width(), rect.Height(),
		daStr, rect.X0+2.0, baselineY, escaped)

	gs := defaultGraphicsState()
	it.xobjectStack = append(it.xobjectStack, "Annot:WidgetTx")
	defer func() {
		it.xobjectStack = it.xobjectStack[:len(it.xobjectStack)-1]
	}()
	return it.runStream(0, []byte(synth), drRes, gs, 1)
}

func (it *interpreter) inheritedFieldName(d cos.Dict, key string, depth int) string {
	if depth > 16 {
		return ""
	}
	if v := d.NameValue(key); v != "" {
		return v
	}
	if pVal, ok := d.Get("Parent"); ok {
		if pv, err := it.file.Resolve(it.ctx, pVal); err == nil {
			if pd, ok := pv.(cos.Dict); ok {
				return it.inheritedFieldName(pd, key, depth+1)
			}
		}
	}
	return ""
}

func (it *interpreter) inheritedFieldText(d cos.Dict, key string, depth int) string {
	if depth > 16 {
		return ""
	}
	if v, ok := d.Get(key); ok {
		if rv, err := it.file.Resolve(it.ctx, v); err == nil {
			switch s := rv.(type) {
			case cos.String:
				return cos.DecodePDFText(s.Raw)
			case cos.Name:
				return string(s)
			}
		}
	}
	if pVal, ok := d.Get("Parent"); ok {
		if pv, err := it.file.Resolve(it.ctx, pVal); err == nil {
			if pd, ok := pv.(cos.Dict); ok {
				return it.inheritedFieldText(pd, key, depth+1)
			}
		}
	}
	return ""
}

func parseSimpleFloat(s string) (float64, error) {
	var v float64
	_, err := fmt.Sscanf(s, "%f", &v)
	return v, err
}

func escapePDFLiteral(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c == '(' || c == ')' || c == '\\' {
			b.WriteByte('\\')
		}
		b.WriteByte(c)
	}
	return b.String()
}

var _ = math.Abs
