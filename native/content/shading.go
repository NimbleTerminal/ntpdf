// Copyright (c) 2026 Neomantra Corp
// SPDX-License-Identifier: MIT

package content

import (
	"errors"
	"fmt"
	"math"
	"slices"

	"nimbleterminal.dev/ntpdf/native"
	"nimbleterminal.dev/ntpdf/native/color"
	"nimbleterminal.dev/ntpdf/native/cos"
	"nimbleterminal.dev/ntpdf/native/displaylist"
)

// patternColorSpace represents `/Pattern` or `[/Pattern underlyingSpace]` in gs.
type patternColorSpace struct {
	under color.Space // Non-nil for uncoloured tiling patterns
}

func (p *patternColorSpace) Name() string { return "Pattern" }
func (p *patternColorSpace) NumComponents() int {
	if p.under != nil {
		return p.under.NumComponents()
	}
	return 0
}
func (p *patternColorSpace) DefaultComponents() []float32 {
	if p.under != nil {
		return p.under.DefaultComponents()
	}
	return nil
}
func (p *patternColorSpace) ToSRGB(comps []float32) displaylist.Color {
	if p.under != nil {
		return p.under.ToSRGB(comps)
	}
	return displaylist.Color{Space: "Pattern"}
}

func (it *interpreter) resolvePatternSpace(val cos.Value, resources cos.Dict) (color.Space, error) {
	rv, err := it.file.Resolve(it.ctx, val)
	if err != nil {
		return nil, err
	}
	switch x := rv.(type) {
	case cos.Name:
		if x == "Pattern" {
			return &patternColorSpace{}, nil
		}
	case cos.Array:
		if len(x) >= 1 {
			h, err := it.file.Resolve(it.ctx, x[0])
			if err != nil {
				return nil, err
			}
			if nm, ok := h.(cos.Name); ok && nm == "Pattern" {
				if len(x) >= 2 {
					under, err := color.ResolveSpace(it.ctx, it.file, x[1], resources, it.profile, 1)
					if err != nil {
						return nil, err
					}
					return &patternColorSpace{under: under}, nil
				}
				return &patternColorSpace{}, nil
			}
		}
	}
	return nil, nil
}

func (it *interpreter) resolvePatternPaint(
	patName string,
	underComps []float32,
	patSpace color.Space,
	resources cos.Dict,
	baseMatrix displaylist.Matrix,
	alpha float32,
	depth int,
) (displaylist.Paint, error) {
	patDictVal, ok := resources.Get("Pattern")
	if !ok {
		return displaylist.Paint{}, fmt.Errorf("native/content: missing /Pattern dictionary for %q", patName)
	}
	rv, err := it.file.Resolve(it.ctx, patDictVal)
	if err != nil {
		return displaylist.Paint{}, err
	}
	pm, ok := rv.(cos.Dict)
	if !ok {
		return displaylist.Paint{}, errors.New("native/content: /Pattern is not a dictionary")
	}
	entryVal, ok := pm.Get(patName)
	if !ok {
		return displaylist.Paint{}, fmt.Errorf("native/content: unknown Pattern %q", patName)
	}
	pv, err := it.file.Resolve(it.ctx, entryVal)
	if err != nil {
		return displaylist.Paint{}, err
	}

	var d cos.Dict
	var st *cos.Stream
	switch v := pv.(type) {
	case *cos.Stream:
		st = v
		d = v.Dict
	case cos.Dict:
		d = v
	default:
		return displaylist.Paint{}, errors.New("native/content: invalid Pattern object")
	}

	pt, _ := d.IntValue("PatternType")
	patMat := displaylist.Identity()
	if mVal, ok := d.Get("Matrix"); ok {
		if m, ok := it.resolveMatrix(mVal); ok {
			patMat = m
		}
	}
	// Pattern /Matrix maps pattern space to initial page/enclosing-stream space (baseMatrix)
	effectiveMat := baseMatrix.Mul(patMat)

	switch pt {
	case 1:
		if err := it.requireFeature(native.FeatureTilingPattern); err != nil {
			return displaylist.Paint{}, err
		}
		if st == nil {
			return displaylist.Paint{}, errors.New("native/content: PatternType 1 must be a stream")
		}
		if st.ObjID > 0 {
			if it.activeForms[st.ObjID] {
				return displaylist.Paint{}, fmt.Errorf("native/content: cycle in TilingPattern %d", st.ObjID)
			}
			it.activeForms[st.ObjID] = true
			defer delete(it.activeForms, st.ObjID)
		}
		paintType, _ := d.IntValue("PaintType")
		coloured := paintType != 2
		bbox, okBB := it.resolveRectFromDict(d, "BBox")
		if !okBB || bbox.Empty() {
			return displaylist.Paint{}, errors.New("native/content: TilingPattern missing /BBox")
		}
		xStep, okX := it.dictFloat(d, "XStep")
		yStep, okY := it.dictFloat(d, "YStep")
		if !okX || xStep == 0 {
			xStep = bbox.Width()
		}
		if !okY || yStep == 0 {
			yStep = bbox.Height()
		}

		var cellRes cos.Dict
		if rVal, ok := d.Get("Resources"); ok {
			if rr, err := it.file.Resolve(it.ctx, rVal); err == nil {
				if rd, ok := rr.(cos.Dict); ok {
					cellRes = rd
				}
			}
		}

		var underCol displaylist.Color
		if !coloured {
			if pcs, ok := patSpace.(*patternColorSpace); ok && pcs.under != nil {
				underCol = pcs.under.ToSRGB(underComps)
			}
		}

		cellGS := defaultGraphicsState()
		if !coloured {
			cellGS.fillColor = underCol
			cellGS.strokeColor = underCol
		}
		raw, err := it.file.DecodeStream(it.ctx, st)
		if err != nil {
			return displaylist.Paint{}, err
		}
		savedUncol := it.inType3Uncoloured
		if !coloured {
			it.inType3Uncoloured = true
		}
		cellItems, err := it.runStream(st.ObjID, raw, cellRes, cellGS, depth+1)
		it.inType3Uncoloured = savedUncol
		if err != nil {
			return displaylist.Paint{}, err
		}

		return displaylist.Paint{
			Kind:  displaylist.PaintPattern,
			Color: underCol,
			Alpha: alpha,
			Pattern: &displaylist.TilingPattern{
				ID:        fmt.Sprintf("pat:%d:%s", st.ObjID, patName),
				Coloured:  coloured,
				BBox:      bbox.Normalize(),
				XStep:     math.Abs(xStep),
				YStep:     math.Abs(yStep),
				Matrix:    effectiveMat,
				CellItems: cellItems,
			},
		}, nil

	case 2:
		shVal, ok := d.Get("Shading")
		if !ok {
			return displaylist.Paint{}, errors.New("native/content: PatternType 2 missing /Shading")
		}
		sh, err := it.parseShading(shVal, resources, true, effectiveMat, true)
		if err != nil {
			return displaylist.Paint{}, err
		}
		return displaylist.Paint{
			Kind:    displaylist.PaintShading,
			Alpha:   alpha,
			Shading: sh,
		}, nil

	default:
		return displaylist.Paint{}, fmt.Errorf("native/content: unsupported /PatternType %d", pt)
	}
}

func (it *interpreter) invokeShadingOp(name string, resources cos.Dict, gs graphicsState, span displaylist.SourceSpan) (*displaylist.Item, error) {
	shDictVal, ok := resources.Get("Shading")
	if !ok {
		return nil, fmt.Errorf("native/content: missing /Shading resources for %q", name)
	}
	rv, err := it.file.Resolve(it.ctx, shDictVal)
	if err != nil {
		return nil, err
	}
	sm, ok := rv.(cos.Dict)
	if !ok {
		return nil, errors.New("native/content: /Shading is not a dictionary")
	}
	entryVal, ok := sm.Get(name)
	if !ok {
		return nil, fmt.Errorf("native/content: unknown Shading %q", name)
	}

	// ISO 32000-2 §8.7.4.3 Table 77: /Background is ignored by the `sh` operator!
	sh, err := it.parseShading(entryVal, resources, false, displaylist.Identity(), false)
	if err != nil {
		return nil, err
	}
	return &displaylist.Item{
		Kind:   displaylist.ItemShading,
		Source: span,
		Shade: &displaylist.ShadingDraw{
			Shading:  sh,
			CTM:      gs.ctm,
			Alpha:    gs.fillAlpha,
			Blend:    gs.blend,
			AIS:      gs.ais,
			SoftMask: gs.softMask,
		},
	}, nil
}

func shadingFeatureForType(st int) (native.Feature, bool) {
	switch st {
	case 1:
		return native.FeatureShading1, true
	case 2:
		return native.FeatureShading2, true
	case 3:
		return native.FeatureShading3, true
	case 4:
		return native.FeatureShading4, true
	case 5:
		return native.FeatureShading5, true
	case 6:
		return native.FeatureShading6, true
	case 7:
		return native.FeatureShading7, true
	default:
		return "", false
	}
}

func (it *interpreter) parseShading(
	shVal cos.Value,
	resources cos.Dict,
	allowBackground bool,
	patternMatrix displaylist.Matrix,
	usePatternMat bool,
) (*displaylist.Shading, error) {
	rv, err := it.file.Resolve(it.ctx, shVal)
	if err != nil {
		return nil, err
	}
	var d cos.Dict
	var st *cos.Stream
	switch x := rv.(type) {
	case cos.Dict:
		d = x
	case *cos.Stream:
		st = x
		d = x.Dict
	default:
		return nil, errors.New("native/content: invalid Shading object")
	}

	shType64, ok := d.IntValue("ShadingType")
	if !ok {
		return nil, errors.New("native/content: Shading missing /ShadingType")
	}
	shType := int(shType64)
	feat, ok := shadingFeatureForType(shType)
	if !ok {
		return nil, fmt.Errorf("native/content: unsupported /ShadingType %d", shType)
	}
	if err := it.requireFeature(feat); err != nil {
		return nil, err
	}

	csVal, ok := d.Get("ColorSpace")
	if !ok {
		return nil, errors.New("native/content: Shading missing /ColorSpace")
	}
	sp, err := color.ResolveSpace(it.ctx, it.file, csVal, resources, it.profile, 0)
	if err != nil {
		return nil, err
	}

	out := &displaylist.Shading{
		ShadingType: shType,
		ColorSpace:  sp.Name(),
		AntiAlias:   it.dictBool(d, "AntiAlias"),
		Matrix:      patternMatrix,
		UsePatternM: usePatternMat,
		Domain:      [4]float64{0, 1, 0, 1},
	}

	if allowBackground {
		if bgVal, ok := d.Get("Background"); ok {
			if bgFloats, ok := it.resolveFloatSlice(bgVal); ok && len(bgFloats) >= sp.NumComponents() {
				comps := make([]float32, sp.NumComponents())
				for i := range comps {
					comps[i] = float32(bgFloats[i])
				}
				c := sp.ToSRGB(comps)
				out.Background = &c
			}
		}
	}
	if bb, ok := it.resolveRectFromDict(d, "BBox"); ok && !bb.Empty() {
		nb := bb.Normalize()
		out.BBox = &nb
	}

	fn, err := it.parseOptionalShadingFunctions(d)
	if err != nil {
		return nil, err
	}

	switch shType {
	case 1:
		if fn == nil {
			return nil, errors.New("native/content: ShadingType 1 missing /Function")
		}
		if dom, ok := it.resolveFloatSliceFromDict(d, "Domain"); ok && len(dom) >= 4 {
			out.Domain = [4]float64{dom[0], dom[1], dom[2], dom[3]}
		}
		fnMat := displaylist.Identity()
		if mVal, ok := d.Get("Matrix"); ok {
			if m, ok := it.resolveMatrix(mVal); ok {
				fnMat = m
			}
		}
		// Total mapping from Type 1 domain space (x,y) -> target coordinate space:
		out.Matrix = out.Matrix.Mul(fnMat)
		const gridN = 97
		out.GridW = gridN
		out.GridH = gridN
		out.GridColors = make([]displaylist.Color, gridN*gridN)
		nComp := sp.NumComponents()
		fOut := make([]float64, nComp)
		c32 := make([]float32, nComp)
		for gy := 0; gy < gridN; gy++ {
			yv := out.Domain[2] + (float64(gy)/float64(gridN-1))*(out.Domain[3]-out.Domain[2])
			for gx := 0; gx < gridN; gx++ {
				xv := out.Domain[0] + (float64(gx)/float64(gridN-1))*(out.Domain[1]-out.Domain[0])
				fn.Eval([]float64{xv, yv}, fOut)
				for k := 0; k < nComp; k++ {
					c32[k] = float32(fOut[k])
				}
				out.GridColors[gy*gridN+gx] = sp.ToSRGB(c32)
			}
		}
		return out, nil

	case 2, 3:
		if fn == nil {
			return nil, fmt.Errorf("native/content: ShadingType %d missing /Function", shType)
		}
		coords, ok := it.resolveFloatSliceFromDict(d, "Coords")
		need := 4
		if shType == 3 {
			need = 6
		}
		if !ok || len(coords) < need {
			return nil, fmt.Errorf("native/content: ShadingType %d invalid /Coords", shType)
		}
		out.Coords = coords[:need]
		if dom, ok := it.resolveFloatSliceFromDict(d, "Domain"); ok && len(dom) >= 2 {
			out.Domain[0], out.Domain[1] = dom[0], dom[1]
		}
		if extVal, ok := d.Get("Extend"); ok {
			if er, err := it.file.Resolve(it.ctx, extVal); err == nil {
				if arr, ok := er.(cos.Array); ok && len(arr) >= 2 {
					if b0, err := it.file.Resolve(it.ctx, arr[0]); err == nil {
						if bv, ok := b0.(cos.Bool); ok {
							out.Extend[0] = bool(bv)
						}
					}
					if b1, err := it.file.Resolve(it.ctx, arr[1]); err == nil {
						if bv, ok := b1.(cos.Bool); ok {
							out.Extend[1] = bool(bv)
						}
					}
				}
			}
		}
		const nStops = 256
		out.Stops = make([]displaylist.Color, nStops)
		nComp := sp.NumComponents()
		fOut := make([]float64, nComp)
		c32 := make([]float32, nComp)
		for i := 0; i < nStops; i++ {
			t := out.Domain[0] + (float64(i)/float64(nStops-1))*(out.Domain[1]-out.Domain[0])
			fn.Eval([]float64{t}, fOut)
			for k := 0; k < nComp; k++ {
				c32[k] = float32(fOut[k])
			}
			out.Stops[i] = sp.ToSRGB(c32)
		}
		return out, nil

	case 4, 5, 6, 7:
		if st == nil {
			return nil, fmt.Errorf("native/content: ShadingType %d must be a stream", shType)
		}
		tris, err := it.decodeMeshShading(shType, st, sp, fn)
		if err != nil {
			return nil, err
		}
		out.Triangles = tris
		return out, nil
	}
	return out, nil
}

type multiFunc struct {
	funcs []color.Function
}

func (mf *multiFunc) DomainLen() int {
	if len(mf.funcs) > 0 {
		return mf.funcs[0].DomainLen()
	}
	return 1
}
func (mf *multiFunc) RangeLen() int { return len(mf.funcs) }
func (mf *multiFunc) Eval(in []float64, out []float64) {
	var single [4]float64
	for i, fn := range mf.funcs {
		if i >= len(out) {
			break
		}
		fn.Eval(in, single[:1])
		out[i] = single[0]
	}
}

func (it *interpreter) parseOptionalShadingFunctions(d cos.Dict) (color.Function, error) {
	fVal, ok := d.Get("Function")
	if !ok {
		return nil, nil
	}
	rv, err := it.file.Resolve(it.ctx, fVal)
	if err != nil {
		return nil, err
	}
	if arr, isArr := rv.(cos.Array); isArr {
		subs := make([]color.Function, len(arr))
		for i, elem := range arr {
			sf, err := color.ParseFunction(it.ctx, it.file, elem, it.profile, 0)
			if err != nil {
				return nil, err
			}
			subs[i] = sf
		}
		return &multiFunc{funcs: subs}, nil
	}
	return color.ParseFunction(it.ctx, it.file, rv, it.profile, 0)
}

// --- Mesh Shading Unpackers (ShadingType 4, 5, 6, 7) ---

type meshBitReader struct {
	data   []byte
	bitPos int64
}

func (br *meshBitReader) hasBits(n int) bool {
	return br.bitPos+int64(n) <= int64(len(br.data))*8
}

func (br *meshBitReader) alignByte() {
	if rem := br.bitPos & 7; rem != 0 {
		br.bitPos += 8 - rem
	}
}

func (br *meshBitReader) readBits(n int) (uint64, bool) {
	if n <= 0 || !br.hasBits(n) {
		return 0, false
	}
	var v uint64
	for i := int64(0); i < int64(n); i++ {
		bi := int((br.bitPos + i) >> 3)
		shift := 7 - ((br.bitPos + i) & 7)
		v = (v << 1) | uint64((br.data[bi]>>shift)&1)
	}
	br.bitPos += int64(n)
	return v, true
}

type meshVertex struct {
	pt    displaylist.Point
	comps []float64
}

func (it *interpreter) decodeMeshShading(
	shType int,
	st *cos.Stream,
	sp color.Space,
	fn color.Function,
) ([]displaylist.ShadingTriangle, error) {
	d := st.Dict
	bpCoord64, ok1 := it.dictInt(d, "BitsPerCoordinate")
	bpComp64, ok2 := it.dictInt(d, "BitsPerComponent")
	if !ok1 || !ok2 || bpCoord64 < 1 || bpCoord64 > 32 || bpComp64 < 1 || bpComp64 > 32 {
		return nil, errors.New("native/content: invalid mesh BitsPerCoordinate / BitsPerComponent")
	}
	bpCoord := int(bpCoord64)
	bpComp := int(bpComp64)

	bpFlag := 0
	if shType != 5 {
		bf64, okF := it.dictInt(d, "BitsPerFlag")
		if !okF || (bf64 != 2 && bf64 != 4 && bf64 != 8) {
			return nil, errors.New("native/content: invalid mesh BitsPerFlag")
		}
		bpFlag = int(bf64)
	}

	nValComps := sp.NumComponents()
	if fn != nil {
		nValComps = 1
	}

	decSlice, okD := it.resolveFloatSliceFromDict(d, "Decode")
	if !okD || len(decSlice) < 4+2*nValComps {
		return nil, errors.New("native/content: invalid mesh /Decode array")
	}
	raw, err := it.file.DecodeStream(it.ctx, st)
	if err != nil {
		return nil, err
	}
	vpr := 0
	if shType == 5 {
		vpr64, okV := it.dictInt(d, "VerticesPerRow")
		if !okV || vpr64 < 2 || vpr64 > 4096 {
			return nil, errors.New("native/content: invalid VerticesPerRow")
		}
		vpr = int(vpr64)
	}
	return decodeMeshShadingRaw(shType, bpCoord, bpComp, bpFlag, vpr, decSlice, raw, sp, fn)
}

func decodeMeshShadingRaw(
	shType, bpCoord, bpComp, bpFlag, vpr int,
	decSlice []float64,
	raw []byte,
	sp color.Space,
	fn color.Function,
) ([]displaylist.ShadingTriangle, error) {
	nValComps := sp.NumComponents()
	if fn != nil {
		nValComps = 1
	}
	if len(decSlice) < 4+2*nValComps {
		return nil, errors.New("native/content: invalid mesh /Decode array")
	}
	xmin, xmax := decSlice[0], decSlice[1]
	ymin, ymax := decSlice[2], decSlice[3]
	cRanges := make([][2]float64, nValComps)
	for c := 0; c < nValComps; c++ {
		cRanges[c] = [2]float64{decSlice[4+2*c], decSlice[4+2*c+1]}
	}
	br := &meshBitReader{data: raw}

	maxCoord := float64((uint64(1) << bpCoord) - 1)
	maxComp := float64((uint64(1) << bpComp) - 1)

	readPoint := func() (displaylist.Point, bool) {
		rx, ok1 := br.readBits(bpCoord)
		ry, ok2 := br.readBits(bpCoord)
		if !ok1 || !ok2 {
			return displaylist.Point{}, false
		}
		x := xmin + (float64(rx)/maxCoord)*(xmax-xmin)
		y := ymin + (float64(ry)/maxCoord)*(ymax-ymin)
		return displaylist.Point{X: x, Y: y}, true
	}

	readComps := func() ([]float64, bool) {
		cs := make([]float64, nValComps)
		for c := 0; c < nValComps; c++ {
			rv, ok := br.readBits(bpComp)
			if !ok {
				return nil, false
			}
			cs[c] = cRanges[c][0] + (float64(rv)/maxComp)*(cRanges[c][1]-cRanges[c][0])
		}
		return cs, true
	}

	evalColor := func(comps []float64) displaylist.Color {
		nSp := sp.NumComponents()
		c32 := make([]float32, nSp)
		if fn != nil {
			fOut := make([]float64, nSp)
			fn.Eval(comps[:1], fOut)
			for i := 0; i < nSp; i++ {
				c32[i] = float32(fOut[i])
			}
		} else {
			for i := 0; i < nSp && i < len(comps); i++ {
				c32[i] = float32(comps[i])
			}
		}
		return sp.ToSRGB(c32)
	}

	makeTri := func(a, b, c meshVertex) []displaylist.ShadingTriangle {
		if fn != nil {
			// Subdivide parametric triangles slightly so non-linear /Function ramps smoothly
			return subdivideParametricTri(a, b, c, evalColor, 2)
		}
		return []displaylist.ShadingTriangle{{
			Pts:    [3]displaylist.Point{a.pt, b.pt, c.pt},
			Colors: [3]displaylist.Color{evalColor(a.comps), evalColor(b.comps), evalColor(c.comps)},
		}}
	}

	var tris []displaylist.ShadingTriangle
	const maxTris = 200_000

	switch shType {
	case 4: // Free-form Gouraud triangle mesh
		var prev [3]meshVertex
		hasTri := false
		for len(tris) < maxTris {
			f, ok := br.readBits(bpFlag)
			if !ok {
				break
			}
			switch f {
			case 0:
				p0, ok0 := readPoint()
				c0, okC0 := readComps()
				_, okF1 := br.readBits(bpFlag)
				p1, ok1 := readPoint()
				c1, okC1 := readComps()
				_, okF2 := br.readBits(bpFlag)
				p2, ok2 := readPoint()
				c2, okC2 := readComps()
				if !ok0 || !okC0 || !okF1 || !ok1 || !okC1 || !okF2 || !ok2 || !okC2 {
					return tris, nil
				}
				prev = [3]meshVertex{{p0, c0}, {p1, c1}, {p2, c2}}
				hasTri = true
				tris = append(tris, makeTri(prev[0], prev[1], prev[2])...)
			case 1, 2:
				if !hasTri {
					return tris, nil
				}
				pn, okP := readPoint()
				cn, okC := readComps()
				if !okP || !okC {
					return tris, nil
				}
				vn := meshVertex{pn, cn}
				if f == 1 {
					prev = [3]meshVertex{prev[1], prev[2], vn}
				} else {
					prev = [3]meshVertex{prev[0], prev[2], vn}
				}
				tris = append(tris, makeTri(prev[0], prev[1], prev[2])...)
			default:
				return tris, nil
			}
		}

	case 5: // Lattice-form Gouraud triangle mesh
		if vpr < 2 || vpr > 4096 {
			return nil, errors.New("native/content: invalid VerticesPerRow")
		}
		var rows [][]meshVertex
		for len(rows)*vpr < 100_000 {
			row := make([]meshVertex, 0, vpr)
			for x := 0; x < vpr; x++ {
				pt, okP := readPoint()
				cs, okC := readComps()
				if !okP || !okC {
					break
				}
				row = append(row, meshVertex{pt, cs})
			}
			if len(row) < vpr {
				break
			}
			rows = append(rows, row)
		}
		for r := 0; r+1 < len(rows) && len(tris) < maxTris; r++ {
			for c := 0; c+1 < vpr; c++ {
				v00 := rows[r][c]
				v10 := rows[r][c+1]
				v11 := rows[r+1][c+1]
				v01 := rows[r+1][c]
				tris = append(tris, makeTri(v00, v10, v01)...)
				tris = append(tris, makeTri(v10, v11, v01)...)
			}
		}

	case 6, 7: // Coons (Type 6, 12 pts) and Tensor-product (Type 7, 16 pts) bicubic patches
		var prevGrid [4][4]displaylist.Point
		var prevCols [4][]float64
		hasPatch := false
		for len(tris) < maxTris {
			f, ok := br.readBits(bpFlag)
			if !ok {
				break
			}
			var curGrid [4][4]displaylist.Point
			var curCols [4][]float64

			if shType == 6 {
				var cPts [12]displaylist.Point
				needPts := 12
				startPt := 0
				if f != 0 {
					if !hasPatch || f > 3 {
						return tris, nil
					}
					needPts = 8
					startPt = 4
					copySharedEdge12(&cPts, &curCols, prevGrid, prevCols, int(f))
				}
				for i := 0; i < needPts; i++ {
					pt, okP := readPoint()
					if !okP {
						return tris, nil
					}
					cPts[startPt+i] = pt
				}
				needCols := 4
				startCol := 0
				if f != 0 {
					needCols = 2
					startCol = 2
				}
				for i := 0; i < needCols; i++ {
					cs, okC := readComps()
					if !okC {
						return tris, nil
					}
					curCols[startCol+i] = cs
				}
				curGrid = coonsToTensor16(cPts)
			} else {
				var tPts [16]displaylist.Point
				startPt := 0
				if f != 0 {
					if !hasPatch || f > 3 {
						return tris, nil
					}
					startPt = 4
					copySharedEdge16(&tPts, &curCols, prevGrid, prevCols, int(f))
				}
				for i := startPt; i < 16; i++ {
					pt, okP := readPoint()
					if !okP {
						return tris, nil
					}
					tPts[i] = pt
				}
				startCol := 0
				if f != 0 {
					startCol = 2
				}
				for i := startCol; i < 4; i++ {
					cs, okC := readComps()
					if !okC {
						return tris, nil
					}
					curCols[i] = cs
				}
				curGrid = spiral16ToTensorGrid(tPts)
			}

			prevGrid = curGrid
			prevCols = curCols
			hasPatch = true
			tris = append(tris, tessellateTensorPatch(curGrid, curCols, evalColor, 16)...)
		}
	}
	return tris, nil
}

func subdivideParametricTri(
	a, b, c meshVertex,
	evalColor func([]float64) displaylist.Color,
	depth int,
) []displaylist.ShadingTriangle {
	if depth <= 0 {
		return []displaylist.ShadingTriangle{{
			Pts:    [3]displaylist.Point{a.pt, b.pt, c.pt},
			Colors: [3]displaylist.Color{evalColor(a.comps), evalColor(b.comps), evalColor(c.comps)},
		}}
	}
	mid := func(u, v meshVertex) meshVertex {
		mc := make([]float64, len(u.comps))
		for i := range mc {
			mc[i] = 0.5 * (u.comps[i] + v.comps[i])
		}
		return meshVertex{
			pt:    displaylist.Point{X: 0.5 * (u.pt.X + v.pt.X), Y: 0.5 * (u.pt.Y + v.pt.Y)},
			comps: mc,
		}
	}
	ab := mid(a, b)
	bc := mid(b, c)
	ca := mid(c, a)
	var out []displaylist.ShadingTriangle
	out = append(out, subdivideParametricTri(a, ab, ca, evalColor, depth-1)...)
	out = append(out, subdivideParametricTri(ab, b, bc, evalColor, depth-1)...)
	out = append(out, subdivideParametricTri(ca, bc, c, evalColor, depth-1)...)
	out = append(out, subdivideParametricTri(ab, bc, ca, evalColor, depth-1)...)
	return out
}

// spiral16ToTensorGrid maps PDF's 16 control points p0..p15 (ISO 32000-2 §8.7.4.5.8)
// onto tensor grid P[u_idx][v_idx] where c0=(0,0), c1=(0,3), c2=(3,3), c3=(3,0).
func spiral16ToTensorGrid(p [16]displaylist.Point) [4][4]displaylist.Point {
	var g [4][4]displaylist.Point
	g[0][0], g[0][1], g[0][2], g[0][3] = p[0], p[1], p[2], p[3]
	g[1][3], g[2][3], g[3][3] = p[4], p[5], p[6]
	g[3][2], g[3][1], g[3][0] = p[7], p[8], p[9]
	g[2][0], g[1][0] = p[10], p[11]
	g[1][1], g[1][2], g[2][2], g[2][1] = p[12], p[13], p[14], p[15]
	return g
}

// coonsToTensor16 converts a 12-point Coons patch into its exact 16-point
// tensor-product bicubic patch per ISO 32000-2 §8.7.4.5.8.
func coonsToTensor16(p [12]displaylist.Point) [4][4]displaylist.Point {
	var t [16]displaylist.Point
	copy(t[:12], p[:12])
	g := spiral16ToTensorGrid(t)
	formula := func(p00, p01, p10, p03, p30, p31, p13, p33 displaylist.Point) displaylist.Point {
		return displaylist.Point{
			X: (-4*p00.X + 6*(p01.X+p10.X) - 2*(p03.X+p30.X) + 3*(p31.X+p13.X) - p33.X) / 9.0,
			Y: (-4*p00.Y + 6*(p01.Y+p10.Y) - 2*(p03.Y+p30.Y) + 3*(p31.Y+p13.Y) - p33.Y) / 9.0,
		}
	}
	g[1][1] = formula(g[0][0], g[0][1], g[1][0], g[0][3], g[3][0], g[3][1], g[1][3], g[3][3])
	g[1][2] = formula(g[0][3], g[0][2], g[1][3], g[0][0], g[3][3], g[3][2], g[1][0], g[3][0])
	g[2][2] = formula(g[3][3], g[3][2], g[2][3], g[3][0], g[0][3], g[0][2], g[2][0], g[0][0])
	g[2][1] = formula(g[3][0], g[3][1], g[2][0], g[3][3], g[0][0], g[0][1], g[2][3], g[0][3])
	return g
}

func copySharedEdge12(dst *[12]displaylist.Point, dstC *[4][]float64, prev [4][4]displaylist.Point, prevC [4][]float64, flag int) {
	switch flag {
	case 1:
		dst[0], dst[1], dst[2], dst[3] = prev[0][3], prev[1][3], prev[2][3], prev[3][3]
		dstC[0], dstC[1] = slices.Clone(prevC[1]), slices.Clone(prevC[2])
	case 2:
		dst[0], dst[1], dst[2], dst[3] = prev[3][3], prev[3][2], prev[3][1], prev[3][0]
		dstC[0], dstC[1] = slices.Clone(prevC[2]), slices.Clone(prevC[3])
	case 3:
		dst[0], dst[1], dst[2], dst[3] = prev[3][0], prev[2][0], prev[1][0], prev[0][0]
		dstC[0], dstC[1] = slices.Clone(prevC[3]), slices.Clone(prevC[0])
	}
}

func copySharedEdge16(dst *[16]displaylist.Point, dstC *[4][]float64, prev [4][4]displaylist.Point, prevC [4][]float64, flag int) {
	switch flag {
	case 1:
		dst[0], dst[1], dst[2], dst[3] = prev[0][3], prev[1][3], prev[2][3], prev[3][3]
		dstC[0], dstC[1] = slices.Clone(prevC[1]), slices.Clone(prevC[2])
	case 2:
		dst[0], dst[1], dst[2], dst[3] = prev[3][3], prev[3][2], prev[3][1], prev[3][0]
		dstC[0], dstC[1] = slices.Clone(prevC[2]), slices.Clone(prevC[3])
	case 3:
		dst[0], dst[1], dst[2], dst[3] = prev[3][0], prev[2][0], prev[1][0], prev[0][0]
		dstC[0], dstC[1] = slices.Clone(prevC[3]), slices.Clone(prevC[0])
	}
}

func tessellateTensorPatch(
	g [4][4]displaylist.Point,
	cols [4][]float64,
	evalColor func([]float64) displaylist.Color,
	steps int,
) []displaylist.ShadingTriangle {
	bern := func(t float64) [4]float64 {
		it := 1.0 - t
		return [4]float64{
			it * it * it,
			3 * t * it * it,
			3 * t * t * it,
			t * t * t,
		}
	}
	nC := len(cols[0])
	pts := make([][]displaylist.Point, steps+1)
	vcols := make([][]displaylist.Color, steps+1)
	compBuf := make([]float64, nC)

	for ui := 0; ui <= steps; ui++ {
		u := float64(ui) / float64(steps)
		bu := bern(u)
		pts[ui] = make([]displaylist.Point, steps+1)
		vcols[ui] = make([]displaylist.Color, steps+1)
		for vi := 0; vi <= steps; vi++ {
			v := float64(vi) / float64(steps)
			bv := bern(v)
			var px, py float64
			for i := 0; i < 4; i++ {
				for j := 0; j < 4; j++ {
					w := bu[i] * bv[j]
					px += w * g[i][j].X
					py += w * g[i][j].Y
				}
			}
			pts[ui][vi] = displaylist.Point{X: px, Y: py}
			for k := 0; k < nC; k++ {
				compBuf[k] = (1-u)*(1-v)*cols[0][k] +
					(1-u)*v*cols[1][k] +
					u*v*cols[2][k] +
					u*(1-v)*cols[3][k]
			}
			vcols[ui][vi] = evalColor(compBuf)
		}
	}

	tris := make([]displaylist.ShadingTriangle, 0, steps*steps*2)
	for ui := 0; ui < steps; ui++ {
		for vi := 0; vi < steps; vi++ {
			p00, p10, p11, p01 := pts[ui][vi], pts[ui+1][vi], pts[ui+1][vi+1], pts[ui][vi+1]
			c00, c10, c11, c01 := vcols[ui][vi], vcols[ui+1][vi], vcols[ui+1][vi+1], vcols[ui][vi+1]
			tris = append(tris,
				displaylist.ShadingTriangle{Pts: [3]displaylist.Point{p00, p10, p11}, Colors: [3]displaylist.Color{c00, c10, c11}},
				displaylist.ShadingTriangle{Pts: [3]displaylist.Point{p00, p11, p01}, Colors: [3]displaylist.Color{c00, c11, c01}},
			)
		}
	}
	return tris
}

func (it *interpreter) dictFloat(d cos.Dict, key string) (float64, bool) {
	v, ok := d.Get(key)
	if !ok {
		return 0, false
	}
	return it.resolveFloat(v)
}

func (it *interpreter) resolveRectFromDict(d cos.Dict, key string) (displaylist.Rect, bool) {
	v, ok := d.Get(key)
	if !ok {
		return displaylist.Rect{}, false
	}
	return it.resolveRect(v)
}

func (it *interpreter) resolveFloatSliceFromDict(d cos.Dict, key string) ([]float64, bool) {
	v, ok := d.Get(key)
	if !ok {
		return nil, false
	}
	return it.resolveFloatSlice(v)
}

func (it *interpreter) resolveFloatSlice(v cos.Value) ([]float64, bool) {
	rv, err := it.file.Resolve(it.ctx, v)
	if err != nil {
		return nil, false
	}
	arr, ok := rv.(cos.Array)
	if !ok {
		return nil, false
	}
	out := make([]float64, 0, len(arr))
	for _, elem := range arr {
		fv, ok := it.resolveFloat(elem)
		if !ok {
			return nil, false
		}
		out = append(out, fv)
	}
	return out, true
}
