// Copyright (c) 2026 Neomantra Corp
// SPDX-License-Identifier: MIT

// Package content implements the PDF content-stream interpreter (ISO 32000-2
// §8-§9), translating graphics state, paths, device colours, clipping scopes,
// and Form XObjects into resolution-independent displaylist.Page items.
package content

import (
	"context"
	"errors"
	"fmt"
	"math"
	"slices"

	"nimbleterminal.dev/ntpdf/native"
	"nimbleterminal.dev/ntpdf/native/color"
	"nimbleterminal.dev/ntpdf/native/cos"
	"nimbleterminal.dev/ntpdf/native/displaylist"
	"nimbleterminal.dev/ntpdf/native/doc"
	"nimbleterminal.dev/ntpdf/native/font"
)

type graphicsState struct {
	ctm                displaylist.Matrix
	stroke             displaylist.StrokeStyle
	fillSpace          color.Space
	strokeSpace        color.Space
	fillColor          displaylist.Color
	strokeColor        displaylist.Color
	fillPatternPaint   *displaylist.Paint
	strokePatternPaint *displaylist.Paint
	fillAlpha          float32
	strokeAlpha        float32
	blend              displaylist.BlendMode
	ais                bool
	softMask           *displaylist.SoftMaskSpec
	clipDepth          int
	scopeHasClip       bool
	text               textState
}

func (g graphicsState) currentFillPaint() displaylist.Paint {
	if g.fillPatternPaint != nil {
		p := *g.fillPatternPaint
		p.Alpha = g.fillAlpha
		return p
	}
	return displaylist.Paint{
		Kind:  displaylist.PaintSolid,
		Color: g.fillColor,
		Alpha: g.fillAlpha,
	}
}

func (g graphicsState) currentStrokePaint() displaylist.Paint {
	if g.strokePatternPaint != nil {
		p := *g.strokePatternPaint
		p.Alpha = g.strokeAlpha
		return p
	}
	return displaylist.Paint{
		Kind:  displaylist.PaintSolid,
		Color: g.strokeColor,
		Alpha: g.strokeAlpha,
	}
}

func defaultGraphicsState() graphicsState {
	gray := color.DeviceGray()
	black := gray.ToSRGB([]float32{0})
	return graphicsState{
		ctm: displaylist.Identity(),
		stroke: displaylist.StrokeStyle{
			Width:      1.0,
			Cap:        displaylist.CapButt,
			Join:       displaylist.JoinMiter,
			MiterLimit: 10.0,
		},
		fillSpace:   gray,
		strokeSpace: gray,
		fillColor:   black,
		strokeColor: black,
		fillAlpha:   1.0,
		strokeAlpha: 1.0,
		blend:       displaylist.BlendNormal,
		text:        defaultTextState(),
	}
}

func (g graphicsState) clone() graphicsState {
	cp := g
	cp.stroke.DashArray = slices.Clone(g.stroke.DashArray)
	cp.text.clipPath = clonePath(g.text.clipPath)
	return cp
}

type interpreter struct {
	ctx               context.Context
	file              *cos.File
	doc               *doc.Document
	profile           native.Profile
	budget            native.Budget
	opCount           int
	curDepth          int
	ocHiddenDepth     int
	inType3Uncoloured bool
	metadataOnly      bool
	streamMetadata    bool
	onMetadataRun     func(TextGlyph) error
	drewForm          bool
	metadataImages    int
	maxMetadataImages int
	hasMaxFormDepth   bool
	maxFormDepth      int
	activeForms       map[int]bool
	xobjectStack      []string
	fontCache         map[string]*font.Font
}

// InterpretPage interprets 1-indexed pageNum of d under profile and emits a
// resolution-independent displaylist.Page.
func InterpretPage(ctx context.Context, d *doc.Document, pageNum int, profile native.Profile) (displaylist.Page, error) {
	if d == nil {
		return displaylist.Page{}, errors.New("native/content: nil doc.Document")
	}
	budget := profile.Budget.Effective()
	ctx = cos.WithStreamTracker(ctx, budget)

	st := d.Structure()
	if pageNum < 1 || pageNum > len(st.Pages) {
		return displaylist.Page{}, fmt.Errorf("native/content: page %d out of range 1..%d", pageNum, len(st.Pages))
	}
	pgInfo := st.Pages[pageNum-1]
	pageDict, resources, pageObjID, _ := d.PageDict(pageNum)

	// Check page-level transparency group
	hasPageGroup := false
	pageKnockout := false
	pageGroupCS := ""
	if grpVal, ok := pageDict.Get("Group"); ok {
		if rv, err := d.COS().Resolve(ctx, grpVal); err == nil {
			if gd, ok := rv.(cos.Dict); ok && gd.NameValue("S") == "Transparency" {
				if !profile.SupportsAndAllows(native.FeatureTransparencyGroup) {
					return displaylist.Page{}, native.Decline("page transparency group", native.FeatureTransparencyGroup)
				}
				hasPageGroup = true
				if k, ok := gd.BoolValue("K"); ok && k {
					if !profile.SupportsAndAllows(native.FeatureKnockoutGroup) {
						return displaylist.Page{}, native.Decline("page knockout transparency group", native.FeatureKnockoutGroup)
					}
					pageKnockout = true
				}
				pageGroupCS = gd.NameValue("CS")
			}
		}
	}

	streams, err := d.PageContentStreams(ctx, pageNum)
	if err != nil {
		return displaylist.Page{}, err
	}

	out := displaylist.Page{
		PageNum:  pageNum,
		MediaBox: pgInfo.MediaBox,
		CropBox:  pgInfo.CropBox,
		Rotation: pgInfo.Rotation,
	}

	var combined []byte
	streamObj := pageObjID
	for i, s := range streams {
		if i == 0 && s.ObjID > 0 {
			streamObj = s.ObjID
		}
		dec, err := d.COS().DecodeStream(ctx, s)
		if err != nil {
			return displaylist.Page{}, err
		}
		if len(combined) > 0 {
			combined = append(combined, '\n')
		}
		combined = append(combined, dec...)
	}

	it := &interpreter{
		ctx:         ctx,
		file:        d.COS(),
		doc:         d,
		profile:     profile,
		budget:      profile.Budget.Effective(),
		activeForms: make(map[int]bool),
		fontCache:   make(map[string]*font.Font),
	}

	var items []displaylist.Item
	if len(combined) > 0 {
		gs := defaultGraphicsState()
		var err error
		items, err = it.runStream(streamObj, combined, resources, gs, 0)
		if err != nil {
			return displaylist.Page{}, err
		}
	}

	annotItems, err := it.interpretPageAnnotations(pageDict, resources)
	if err != nil {
		return displaylist.Page{}, err
	}
	if len(items) == 0 && len(annotItems) == 0 {
		return out, nil
	}

	if hasPageGroup {
		grp := displaylist.Item{
			Kind:   displaylist.ItemGroup,
			Source: displaylist.SourceSpan{StreamObj: pageObjID, Operator: "PageGroup"},
			Group: &displaylist.Group{
				BBox:       out.EffectiveBox(),
				CTM:        displaylist.Identity(),
				Isolated:   true,
				Knockout:   pageKnockout,
				ColorSpace: pageGroupCS,
				Alpha:      1.0,
				Blend:      displaylist.BlendNormal,
				Items:      items,
			},
		}
		out.Items = append([]displaylist.Item{grp}, annotItems...)
	} else {
		out.Items = append(items, annotItems...)
	}
	return out, nil
}

// InterpretPageMetadata extracts positioned glyph runs and drawn image counts
// for 1-indexed pageNum under profile's stream, operator, depth, and text/font
// budgets without declining non-text vector/shading/clipping drawing operators.
// Stream corruption, resource-budget errors, and disallowed text/font features
// are surfaced to the caller.
func InterpretPageMetadata(ctx context.Context, d *doc.Document, pageNum int, profile native.Profile) (displaylist.Page, error) {
	if d == nil {
		return displaylist.Page{}, errors.New("native/content: nil doc.Document")
	}
	if !profile.SupportsAndAllows(native.FeatureText) {
		return displaylist.Page{}, native.Decline("text feature disallowed by profile", native.FeatureText)
	}
	budget := profile.Budget.Effective()
	ctx = cos.WithStreamTracker(ctx, budget)

	st := d.Structure()
	if pageNum < 1 || pageNum > len(st.Pages) {
		return displaylist.Page{}, fmt.Errorf("native/content: page %d out of range 1..%d", pageNum, len(st.Pages))
	}
	pgInfo := st.Pages[pageNum-1]
	_, resources, pageObjID, _ := d.PageDict(pageNum)

	streams, err := d.PageContentStreams(ctx, pageNum)
	if err != nil {
		return displaylist.Page{}, err
	}

	out := displaylist.Page{
		PageNum:  pageNum,
		MediaBox: pgInfo.MediaBox,
		CropBox:  pgInfo.CropBox,
		Rotation: pgInfo.Rotation,
	}

	var combined []byte
	streamObj := pageObjID
	for i, s := range streams {
		if i == 0 && s.ObjID > 0 {
			streamObj = s.ObjID
		}
		dec, err := d.COS().DecodeStream(ctx, s)
		if err != nil {
			return displaylist.Page{}, err
		}
		if len(combined) > 0 {
			combined = append(combined, '\n')
		}
		combined = append(combined, dec...)
	}
	if len(combined) == 0 {
		return out, nil
	}

	it := &interpreter{
		ctx:          ctx,
		file:         d.COS(),
		doc:          d,
		profile:      profile,
		budget:       budget,
		metadataOnly: true,
		activeForms:  make(map[int]bool),
		fontCache:    make(map[string]*font.Font),
	}
	items, err := it.runStream(streamObj, combined, resources, defaultGraphicsState(), 0)
	if err != nil {
		return displaylist.Page{}, err
	}
	out.Items = items
	return out, nil
}

// TextGlyph describes a Unicode glyph, its baseline writing unit vector Dir,
// and its displacement Advance in page space.
type TextGlyph struct {
	Font                 string
	FontSize             float64
	Text                 string
	Origin, Advance, Dir displaylist.Point
}

// Width returns the glyph advance magnitude in page space used by positioned
// metadata callbacks.
func (g TextGlyph) Width() float64 {
	return math.Hypot(g.Advance.X, g.Advance.Y)
}

// StreamPageText emits positioned glyphs and reports whether a Form XObject
// was traversed while interpreting the page.
func StreamPageText(ctx context.Context, d *doc.Document, pageNum int, profile native.Profile, onGlyph func(TextGlyph) error) (bool, error) {
	_, drewForm, err := streamPageMetadata(ctx, d, pageNum, profile, 0, -1, onGlyph)
	return drewForm, err
}

// StreamPageMetadata streams positioned Unicode glyph runs directly to onRun as
// each glyph is decoded without building a display list or retaining glyph
// slices in memory, and returns the non-annotation drawn image count (capped at
// maxImages when > 0). Non-text vector/shading/clipping operators do not
// trigger declines, while stream, resource-budget, text/font feature, and onRun
// budget errors abort immediately.
func StreamPageMetadata(
	ctx context.Context,
	d *doc.Document,
	pageNum int,
	profile native.Profile,
	maxImages int,
	onRun func(fontName string, fontSize, x, y, w float64, unicode string) error,
) (int, error) {
	return StreamPageMetadataWithFormDepth(ctx, d, pageNum, profile, maxImages, -1, onRun)
}

// StreamPageMetadataWithFormDepth behaves like StreamPageMetadata, additionally
// skipping nested Form XObjects deeper than maxFormDepth when maxFormDepth >= 0.
func StreamPageMetadataWithFormDepth(
	ctx context.Context,
	d *doc.Document,
	pageNum int,
	profile native.Profile,
	maxImages int,
	maxFormDepth int,
	onRun func(fontName string, fontSize, x, y, w float64, unicode string) error,
) (int, error) {
	var onGlyph func(TextGlyph) error
	if onRun != nil {
		onGlyph = func(g TextGlyph) error {
			return onRun(g.Font, g.FontSize, g.Origin.X, g.Origin.Y, g.Width(), g.Text)
		}
	}
	images, _, err := streamPageMetadata(ctx, d, pageNum, profile, maxImages, maxFormDepth, onGlyph)
	return images, err
}

func streamPageMetadata(ctx context.Context, d *doc.Document, pageNum int, profile native.Profile, maxImages, maxFormDepth int, onGlyph func(TextGlyph) error) (int, bool, error) {
	if d == nil {
		return 0, false, errors.New("native/content: nil doc.Document")
	}
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return 0, false, err
		}
	}
	budget := profile.Budget.Effective()
	ctx = cos.WithStreamTracker(ctx, budget)

	st := d.Structure()
	if pageNum < 1 || pageNum > len(st.Pages) {
		return 0, false, fmt.Errorf("native/content: page %d out of range 1..%d", pageNum, len(st.Pages))
	}
	_, resources, pageObjID, _ := d.PageDict(pageNum)

	streams, err := d.PageContentStreams(ctx, pageNum)
	if err != nil {
		return 0, false, err
	}

	var combined []byte
	streamObj := pageObjID
	for i, s := range streams {
		if i == 0 && s.ObjID > 0 {
			streamObj = s.ObjID
		}
		dec, err := d.COS().DecodeStream(ctx, s)
		if err != nil {
			return 0, false, err
		}
		if len(combined) > 0 {
			combined = append(combined, '\n')
		}
		combined = append(combined, dec...)
	}
	if len(combined) == 0 {
		if err := ctx.Err(); err != nil {
			return 0, false, err
		}
		return 0, false, nil
	}

	it := &interpreter{
		ctx:               ctx,
		file:              d.COS(),
		doc:               d,
		profile:           profile,
		budget:            budget,
		metadataOnly:      true,
		streamMetadata:    true,
		onMetadataRun:     onGlyph,
		maxMetadataImages: maxImages,
		hasMaxFormDepth:   maxFormDepth >= 0,
		maxFormDepth:      maxFormDepth,
		activeForms:       make(map[int]bool),
		fontCache:         make(map[string]*font.Font),
	}
	if _, err := it.runStream(streamObj, combined, resources, defaultGraphicsState(), 0); err != nil {
		return 0, false, err
	}
	if err := ctx.Err(); err != nil {
		return 0, false, err
	}
	return it.metadataImages, it.drewForm, nil
}

type operand struct {
	tok   cos.Token
	array []operand
	dict  cos.Dict
}

func (o operand) asFloat() (float64, bool) {
	switch o.tok.Kind {
	case cos.TokInt:
		return float64(o.tok.Int), true
	case cos.TokReal:
		return o.tok.Real, true
	default:
		return 0, false
	}
}

func (o operand) asInt() (int64, bool) {
	if o.tok.Kind == cos.TokInt {
		return o.tok.Int, true
	}
	if o.tok.Kind == cos.TokReal && float64(int64(o.tok.Real)) == o.tok.Real {
		return int64(o.tok.Real), true
	}
	return 0, false
}

func (it *interpreter) requireFeature(f native.Feature) error {
	if !it.profile.SupportsAndAllows(f) {
		return native.Decline("unsupported or disallowed feature", f)
	}
	return nil
}

func (it *interpreter) runStream(streamObj int, src []byte, resources cos.Dict, initGS graphicsState, depth int) ([]displaylist.Item, error) {
	if depth > it.budget.MaxDepth {
		return nil, fmt.Errorf("native/content: nesting depth exceeds MaxDepth=%d", it.budget.MaxDepth)
	}
	prevDepth := it.curDepth
	it.curDepth = depth
	defer func() { it.curDepth = prevDepth }()

	lex := cos.NewLexer(src, int(it.budget.LimitStreamBytes()))
	var items []displaylist.Item
	var stack []graphicsState
	gs := initGS.clone()
	gs.clipDepth = 0
	gs.scopeHasClip = false

	var curPath displaylist.Path
	var curPt, subpathStart displaylist.Point
	hasCurPt := false
	pendingClip := false
	pendingClipRule := displaylist.FillNonZero
	compatDepth := 0
	var mcOCStack []bool
	defer func() {
		for _, hidden := range mcOCStack {
			if hidden {
				it.ocHiddenDepth--
			}
		}
	}()

	var ops []operand
	localOpIdx := 0

	popClipsTo := func(target int, span displaylist.SourceSpan) {
		for gs.clipDepth > target {
			items = append(items, displaylist.Item{
				Kind:   displaylist.ItemPopClip,
				Source: span,
			})
			gs.clipDepth--
		}
	}

	finishPath := func(span displaylist.SourceSpan) error {
		if pendingClip {
			if err := it.requireFeature(native.FeatureClip); err != nil {
				return err
			}
			if len(curPath.Verbs) > 0 {
				inPlace := gs.scopeHasClip
				items = append(items, displaylist.Item{
					Kind:   displaylist.ItemPushClip,
					Source: span,
					Clip: &displaylist.ClipScope{
						Path:    clonePath(curPath),
						Rule:    pendingClipRule,
						CTM:     gs.ctm,
						InPlace: inPlace,
					},
				})
				if !inPlace {
					gs.scopeHasClip = true
					gs.clipDepth++
				}
			}
			pendingClip = false
		}
		curPath = displaylist.Path{}
		hasCurPt = false
		return nil
	}

	emitFill := func(rule displaylist.FillRule, span displaylist.SourceSpan) error {
		if err := it.requireFeature(native.FeaturePathFill); err != nil {
			return err
		}
		if rule == displaylist.FillEvenOdd {
			if err := it.requireFeature(native.FeaturePathEvenOdd); err != nil {
				return err
			}
		}
		if len(curPath.Verbs) == 0 || it.ocHiddenDepth > 0 {
			return nil
		}
		items = append(items, displaylist.Item{
			Kind:   displaylist.ItemFillPath,
			Source: span,
			Fill: &displaylist.FillPath{
				Path:     clonePath(curPath),
				Rule:     rule,
				CTM:      gs.ctm,
				Paint:    gs.currentFillPaint(),
				Blend:    gs.blend,
				AIS:      gs.ais,
				SoftMask: gs.softMask,
			},
		})
		return nil
	}

	emitStroke := func(span displaylist.SourceSpan) error {
		if err := it.requireFeature(native.FeaturePathStroke); err != nil {
			return err
		}
		if len(curPath.Verbs) == 0 || it.ocHiddenDepth > 0 {
			return nil
		}
		items = append(items, displaylist.Item{
			Kind:   displaylist.ItemStrokePath,
			Source: span,
			Stroke: &displaylist.StrokePath{
				Path:     clonePath(curPath),
				Stroke:   gs.stroke,
				CTM:      gs.ctm,
				Paint:    gs.currentStrokePaint(),
				Blend:    gs.blend,
				AIS:      gs.ais,
				SoftMask: gs.softMask,
			},
		})
		return nil
	}

	// ISO 32000-2 §11.7.4.4: Combined fill-and-stroke operators (B, B*, b, b*)
	// act as an implicit non-isolated knockout group so semi-transparent strokes
	// knock out the fill along the border rather than double-blending over it.
	emitFillAndStroke := func(rule displaylist.FillRule, span displaylist.SourceSpan) error {
		if gs.strokeAlpha >= 0.999 && (gs.blend == "" || gs.blend == displaylist.BlendNormal) && gs.softMask == nil {
			if err := emitFill(rule, span); err != nil {
				return err
			}
			return emitStroke(span)
		}
		if err := it.requireFeature(native.FeaturePathFill); err != nil {
			return err
		}
		if rule == displaylist.FillEvenOdd {
			if err := it.requireFeature(native.FeaturePathEvenOdd); err != nil {
				return err
			}
		}
		if err := it.requireFeature(native.FeaturePathStroke); err != nil {
			return err
		}
		if len(curPath.Verbs) == 0 || it.ocHiddenDepth > 0 {
			return nil
		}
		sub := []displaylist.Item{
			{
				Kind:   displaylist.ItemFillPath,
				Source: span,
				Fill: &displaylist.FillPath{
					Path:  clonePath(curPath),
					Rule:  rule,
					CTM:   gs.ctm,
					Paint: gs.currentFillPaint(),
					Blend: displaylist.BlendNormal,
					AIS:   gs.ais,
				},
			},
			{
				Kind:   displaylist.ItemStrokePath,
				Source: span,
				Stroke: &displaylist.StrokePath{
					Path:   clonePath(curPath),
					Stroke: gs.stroke,
					CTM:    gs.ctm,
					Paint:  gs.currentStrokePaint(),
					Blend:  displaylist.BlendNormal,
					AIS:    gs.ais,
				},
			},
		}
		items = append(items, displaylist.Item{
			Kind:   displaylist.ItemGroup,
			Source: span,
			Group: &displaylist.Group{
				Isolated: false,
				Knockout: true,
				Alpha:    1.0,
				Blend:    gs.blend,
				AIS:      gs.ais,
				SoftMask: gs.softMask,
				Items:    sub,
			},
		})
		return nil
	}

	for {
		if it.opCount&4095 == 0 && it.ctx != nil {
			if err := it.ctx.Err(); err != nil {
				return nil, err
			}
		}
		tok, err := lex.Next()
		if err != nil {
			return nil, err
		}
		if tok.Kind == cos.TokEOF {
			break
		}

		if tok.Kind == cos.TokArrayStart {
			arr, err := readOperandArray(lex, it.budget.MaxDepth)
			if err != nil {
				return nil, err
			}
			ops = append(ops, operand{tok: tok, array: arr})
			continue
		}
		if tok.Kind == cos.TokDictStart {
			if err := skipInlineDict(lex, it.budget.MaxDepth); err != nil {
				return nil, err
			}
			ops = append(ops, operand{tok: tok})
			continue
		}
		if tok.Kind != cos.TokKeyword || tok.Str == "true" || tok.Str == "false" || tok.Str == "null" {
			if len(ops) < 256 {
				ops = append(ops, operand{tok: tok})
			}
			continue
		}

		op := tok.Str
		it.opCount++
		if it.opCount&63 == 0 && it.ctx != nil {
			if err := it.ctx.Err(); err != nil {
				return nil, err
			}
		}
		if it.budget.MaxOperators > 0 && it.opCount > it.budget.MaxOperators {
			return nil, fmt.Errorf("native/content: exceeded MaxOperators=%d", it.budget.MaxOperators)
		}

		if it.metadataOnly {
			switch op {
			case "w", "J", "j", "M", "d", "ri", "i", "MP", "DP", "d0", "d1",
				"m", "l", "c", "v", "y", "h", "re", "W", "W*",
				"n", "f", "F", "f*", "S", "s", "B", "B*", "b", "b*",
				"g", "G", "rg", "RG", "k", "K", "cs", "CS", "sc", "scn", "SC", "SCN",
				"sh":
				curPath = displaylist.Path{}
				hasCurPt = false
				pendingClip = false
				localOpIdx++
				ops = ops[:0]
				continue
			case "gs", "BT", "ET", "Tc", "Tw", "Tz", "TL", "Tf", "Tr", "Ts",
				"Td", "TD", "Tm", "T*", "Tj", "TJ", "'", "\"":
				if it.streamMetadata && it.onMetadataRun == nil {
					localOpIdx++
					ops = ops[:0]
					continue
				}
			}
		}

		span := displaylist.SourceSpan{
			StreamObj:    streamObj,
			OpIndex:      localOpIdx,
			ByteOffset:   int64(tok.Offset),
			Operator:     op,
			XObjectStack: slices.Clone(it.xobjectStack),
		}
		localOpIdx++

		if op == "BI" {
			imgItem, ierr := it.parseAndEmitInlineImage(lex, src, resources, gs, span)
			ops = ops[:0]
			if ierr != nil {
				return nil, ierr
			}
			if imgItem != nil && it.ocHiddenDepth == 0 {
				items = append(items, *imgItem)
			}
			continue
		}

		err = func() error {
			switch op {
			case "BX":
				compatDepth++
				return nil
			case "EX":
				if compatDepth > 0 {
					compatDepth--
				}
				return nil

			case "q":
				if len(stack) >= it.budget.MaxDepth {
					return fmt.Errorf("native/content: graphics state stack exceeds MaxDepth=%d", it.budget.MaxDepth)
				}
				stack = append(stack, gs.clone())
				gs.scopeHasClip = false
				return nil

			case "Q":
				if len(stack) > 0 {
					saved := stack[len(stack)-1]
					stack = stack[:len(stack)-1]
					popClipsTo(saved.clipDepth, span)
					gs = saved
				}
				return nil

			case "cm":
				if len(ops) < 6 {
					return errors.New("native/content: cm expects 6 numbers")
				}
				var m displaylist.Matrix
				for i := 0; i < 6; i++ {
					v, ok := ops[len(ops)-6+i].asFloat()
					if !ok {
						return errors.New("native/content: non-numeric cm operand")
					}
					m[i] = v
				}
				gs.ctm = gs.ctm.Mul(m)
				return nil

			case "w":
				if len(ops) >= 1 {
					if v, ok := ops[len(ops)-1].asFloat(); ok && v >= 0 {
						gs.stroke.Width = v
					}
				}
				return nil

			case "J":
				if len(ops) >= 1 {
					if v, ok := ops[len(ops)-1].asInt(); ok && v >= 0 && v <= 2 {
						gs.stroke.Cap = displaylist.LineCap(v)
					}
				}
				return nil

			case "j":
				if len(ops) >= 1 {
					if v, ok := ops[len(ops)-1].asInt(); ok && v >= 0 && v <= 2 {
						gs.stroke.Join = displaylist.LineJoin(v)
					}
				}
				return nil

			case "M":
				if len(ops) >= 1 {
					if v, ok := ops[len(ops)-1].asFloat(); ok && v >= 1.0 {
						gs.stroke.MiterLimit = v
					}
				}
				return nil

			case "d":
				if len(ops) >= 2 && ops[len(ops)-2].tok.Kind == cos.TokArrayStart {
					arrOp := ops[len(ops)-2]
					phase, ok := ops[len(ops)-1].asFloat()
					if !ok {
						return errors.New("native/content: invalid dash phase")
					}
					var dashes []float64
					for _, elem := range arrOp.array {
						if dv, ok := elem.asFloat(); ok && dv >= 0 {
							dashes = append(dashes, dv)
						}
					}
					if len(dashes) > 0 {
						if err := it.requireFeature(native.FeatureDash); err != nil {
							return err
						}
					}
					gs.stroke.DashArray = dashes
					gs.stroke.DashPhase = phase
				}
				return nil

			case "ri", "i", "MP", "DP", "d0":
				return nil

			case "EMC":
				if len(mcOCStack) > 0 {
					hidden := mcOCStack[len(mcOCStack)-1]
					mcOCStack = mcOCStack[:len(mcOCStack)-1]
					if hidden {
						it.ocHiddenDepth--
					}
				}
				return nil

			case "d1":
				it.inType3Uncoloured = true
				return nil

			case "BMC":
				mcOCStack = append(mcOCStack, false)
				return nil

			case "BDC":
				hidden := false
				if len(ops) > 0 && ops[0].tok.Kind == cos.TokName && ops[0].tok.Str == "OC" {
					if !it.metadataOnly {
						if err := it.requireFeature(native.FeatureOptionalContent); err != nil {
							return err
						}
					}
					if len(ops) >= 2 && ops[1].tok.Kind == cos.TokName {
						propVal := it.lookupPropertyResource(ops[1].tok.Str, resources)
						if propVal != nil && !it.doc.OCVisible(it.ctx, propVal) {
							hidden = true
							it.ocHiddenDepth++
						}
					}
				}
				mcOCStack = append(mcOCStack, hidden)
				return nil

			case "gs":
				if !it.metadataOnly {
					if err := it.requireFeature(native.FeatureExtGState); err != nil {
						return err
					}
				}
				if len(ops) >= 1 && ops[len(ops)-1].tok.Kind == cos.TokName {
					return it.applyExtGState(ops[len(ops)-1].tok.Str, resources, &gs)
				}
				return nil

			// Path construction
			case "m":
				if len(ops) >= 2 {
					x, ok1 := ops[len(ops)-2].asFloat()
					y, ok2 := ops[len(ops)-1].asFloat()
					if ok1 && ok2 {
						pt := displaylist.Point{X: x, Y: y}
						curPath.MoveTo(pt)
						curPt = pt
						subpathStart = pt
						hasCurPt = true
					}
				}
				return nil

			case "l":
				if len(ops) >= 2 && hasCurPt {
					x, ok1 := ops[len(ops)-2].asFloat()
					y, ok2 := ops[len(ops)-1].asFloat()
					if ok1 && ok2 {
						pt := displaylist.Point{X: x, Y: y}
						curPath.LineTo(pt)
						curPt = pt
					}
				}
				return nil

			case "c":
				if len(ops) >= 6 && hasCurPt {
					x1, ok1 := ops[len(ops)-6].asFloat()
					y1, ok2 := ops[len(ops)-5].asFloat()
					x2, ok3 := ops[len(ops)-4].asFloat()
					y2, ok4 := ops[len(ops)-3].asFloat()
					x3, ok5 := ops[len(ops)-2].asFloat()
					y3, ok6 := ops[len(ops)-1].asFloat()
					if ok1 && ok2 && ok3 && ok4 && ok5 && ok6 {
						end := displaylist.Point{X: x3, Y: y3}
						curPath.CubicTo(displaylist.Point{X: x1, Y: y1}, displaylist.Point{X: x2, Y: y2}, end)
						curPt = end
					}
				}
				return nil

			case "v":
				if len(ops) >= 4 && hasCurPt {
					x2, ok1 := ops[len(ops)-4].asFloat()
					y2, ok2 := ops[len(ops)-3].asFloat()
					x3, ok3 := ops[len(ops)-2].asFloat()
					y3, ok4 := ops[len(ops)-1].asFloat()
					if ok1 && ok2 && ok3 && ok4 {
						end := displaylist.Point{X: x3, Y: y3}
						curPath.CubicTo(curPt, displaylist.Point{X: x2, Y: y2}, end)
						curPt = end
					}
				}
				return nil

			case "y":
				if len(ops) >= 4 && hasCurPt {
					x1, ok1 := ops[len(ops)-4].asFloat()
					y1, ok2 := ops[len(ops)-3].asFloat()
					x3, ok3 := ops[len(ops)-2].asFloat()
					y3, ok4 := ops[len(ops)-1].asFloat()
					if ok1 && ok2 && ok3 && ok4 {
						end := displaylist.Point{X: x3, Y: y3}
						curPath.CubicTo(displaylist.Point{X: x1, Y: y1}, end, end)
						curPt = end
					}
				}
				return nil

			case "h":
				if hasCurPt {
					curPath.Close()
					curPt = subpathStart
				}
				return nil

			case "re":
				if len(ops) >= 4 {
					x, ok1 := ops[len(ops)-4].asFloat()
					y, ok2 := ops[len(ops)-3].asFloat()
					w, ok3 := ops[len(ops)-2].asFloat()
					h, ok4 := ops[len(ops)-1].asFloat()
					if ok1 && ok2 && ok3 && ok4 {
						curPath.AddRect(x, y, w, h)
						curPt = displaylist.Point{X: x, Y: y}
						subpathStart = curPt
						hasCurPt = true
					}
				}
				return nil

			// Clipping operators
			case "W":
				pendingClip = true
				pendingClipRule = displaylist.FillNonZero
				return nil
			case "W*":
				pendingClip = true
				pendingClipRule = displaylist.FillEvenOdd
				return nil

			// Path-painting & ending operators
			case "n":
				return finishPath(span)

			case "f", "F":
				if err := emitFill(displaylist.FillNonZero, span); err != nil {
					return err
				}
				return finishPath(span)

			case "f*":
				if err := emitFill(displaylist.FillEvenOdd, span); err != nil {
					return err
				}
				return finishPath(span)

			case "S":
				if err := emitStroke(span); err != nil {
					return err
				}
				return finishPath(span)

			case "s":
				if hasCurPt {
					curPath.Close()
				}
				if err := emitStroke(span); err != nil {
					return err
				}
				return finishPath(span)

			case "B":
				if err := emitFillAndStroke(displaylist.FillNonZero, span); err != nil {
					return err
				}
				return finishPath(span)

			case "B*":
				if err := emitFillAndStroke(displaylist.FillEvenOdd, span); err != nil {
					return err
				}
				return finishPath(span)

			case "b":
				if hasCurPt {
					curPath.Close()
				}
				if err := emitFillAndStroke(displaylist.FillNonZero, span); err != nil {
					return err
				}
				return finishPath(span)

			case "b*":
				if hasCurPt {
					curPath.Close()
				}
				if err := emitFillAndStroke(displaylist.FillEvenOdd, span); err != nil {
					return err
				}
				return finishPath(span)

			// Device colour operators (ignored inside uncoloured Type 3 d1 glyphs per ISO 32000-2 §9.6.5)
			case "g":
				if it.inType3Uncoloured {
					return nil
				}
				if err := it.requireFeature(native.FeatureDeviceGray); err != nil {
					return err
				}
				if len(ops) >= 1 {
					if v, ok := ops[len(ops)-1].asFloat(); ok {
						gs.fillSpace = color.DeviceGray()
						gs.fillColor = gs.fillSpace.ToSRGB([]float32{float32(v)})
						gs.fillPatternPaint = nil
					}
				}
				return nil

			case "G":
				if it.inType3Uncoloured {
					return nil
				}
				if err := it.requireFeature(native.FeatureDeviceGray); err != nil {
					return err
				}
				if len(ops) >= 1 {
					if v, ok := ops[len(ops)-1].asFloat(); ok {
						gs.strokeSpace = color.DeviceGray()
						gs.strokeColor = gs.strokeSpace.ToSRGB([]float32{float32(v)})
						gs.strokePatternPaint = nil
					}
				}
				return nil

			case "rg":
				if it.inType3Uncoloured {
					return nil
				}
				if err := it.requireFeature(native.FeatureDeviceRGB); err != nil {
					return err
				}
				if len(ops) >= 3 {
					r, ok1 := ops[len(ops)-3].asFloat()
					g, ok2 := ops[len(ops)-2].asFloat()
					b, ok3 := ops[len(ops)-1].asFloat()
					if ok1 && ok2 && ok3 {
						gs.fillSpace = color.DeviceRGB()
						gs.fillColor = gs.fillSpace.ToSRGB([]float32{float32(r), float32(g), float32(b)})
						gs.fillPatternPaint = nil
					}
				}
				return nil

			case "RG":
				if it.inType3Uncoloured {
					return nil
				}
				if err := it.requireFeature(native.FeatureDeviceRGB); err != nil {
					return err
				}
				if len(ops) >= 3 {
					r, ok1 := ops[len(ops)-3].asFloat()
					g, ok2 := ops[len(ops)-2].asFloat()
					b, ok3 := ops[len(ops)-1].asFloat()
					if ok1 && ok2 && ok3 {
						gs.strokeSpace = color.DeviceRGB()
						gs.strokeColor = gs.strokeSpace.ToSRGB([]float32{float32(r), float32(g), float32(b)})
						gs.strokePatternPaint = nil
					}
				}
				return nil

			case "k":
				if it.inType3Uncoloured {
					return nil
				}
				if err := it.requireFeature(native.FeatureDeviceCMYK); err != nil {
					return err
				}
				if len(ops) >= 4 {
					c, ok1 := ops[len(ops)-4].asFloat()
					m, ok2 := ops[len(ops)-3].asFloat()
					y, ok3 := ops[len(ops)-2].asFloat()
					k, ok4 := ops[len(ops)-1].asFloat()
					if ok1 && ok2 && ok3 && ok4 {
						gs.fillSpace = color.DeviceCMYK()
						gs.fillColor = gs.fillSpace.ToSRGB([]float32{float32(c), float32(m), float32(y), float32(k)})
						gs.fillPatternPaint = nil
					}
				}
				return nil

			case "K":
				if it.inType3Uncoloured {
					return nil
				}
				if err := it.requireFeature(native.FeatureDeviceCMYK); err != nil {
					return err
				}
				if len(ops) >= 4 {
					c, ok1 := ops[len(ops)-4].asFloat()
					m, ok2 := ops[len(ops)-3].asFloat()
					y, ok3 := ops[len(ops)-2].asFloat()
					k, ok4 := ops[len(ops)-1].asFloat()
					if ok1 && ok2 && ok3 && ok4 {
						gs.strokeSpace = color.DeviceCMYK()
						gs.strokeColor = gs.strokeSpace.ToSRGB([]float32{float32(c), float32(m), float32(y), float32(k)})
						gs.strokePatternPaint = nil
					}
				}
				return nil

			case "cs", "CS":
				if it.inType3Uncoloured {
					return nil
				}
				if len(ops) < 1 || ops[len(ops)-1].tok.Kind != cos.TokName {
					return nil
				}
				csName := ops[len(ops)-1].tok.Str
				var csVal cos.Value = cos.Name(csName)
				if csDictVal, ok := resources.Get("ColorSpace"); ok {
					if rv, err := it.file.Resolve(it.ctx, csDictVal); err == nil {
						if d, ok := rv.(cos.Dict); ok {
							if entry, ok := d.Get(csName); ok {
								csVal = entry
							}
						}
					}
				}
				patSp, perr := it.resolvePatternSpace(csVal, resources)
				if perr != nil {
					return perr
				}
				var sp color.Space
				if patSp != nil {
					sp = patSp
				} else {
					var err error
					sp, err = it.resolveColorSpaceByName(csName, resources)
					if err != nil {
						return err
					}
				}
				if op == "cs" {
					gs.fillSpace = sp
					gs.fillColor = sp.ToSRGB(sp.DefaultComponents())
					gs.fillPatternPaint = nil
				} else {
					gs.strokeSpace = sp
					gs.strokeColor = sp.ToSRGB(sp.DefaultComponents())
					gs.strokePatternPaint = nil
				}
				return nil

			case "sc", "scn", "SC", "SCN":
				if it.inType3Uncoloured {
					return nil
				}
				isFill := op == "sc" || op == "scn"
				sp := gs.strokeSpace
				alpha := gs.strokeAlpha
				if isFill {
					sp = gs.fillSpace
					alpha = gs.fillAlpha
				}
				// Pattern name trailing operand (`scn` / `SCN`)
				if len(ops) > 0 && ops[len(ops)-1].tok.Kind == cos.TokName {
					patName := ops[len(ops)-1].tok.Str
					nUnder := sp.NumComponents()
					var underComps []float32
					if nUnder > 0 && len(ops)-1 >= nUnder {
						underComps = make([]float32, nUnder)
						for i := 0; i < nUnder; i++ {
							if fv, ok := ops[len(ops)-1-nUnder+i].asFloat(); ok {
								underComps[i] = float32(fv)
							}
						}
					}
					paint, perr := it.resolvePatternPaint(patName, underComps, sp, resources, initGS.ctm, alpha, depth)
					if perr != nil {
						return perr
					}
					if isFill {
						gs.fillPatternPaint = &paint
					} else {
						gs.strokePatternPaint = &paint
					}
					return nil
				}
				n := sp.NumComponents()
				if n > 0 && len(ops) >= n {
					comps := make([]float32, n)
					for i := 0; i < n; i++ {
						if fv, ok := ops[len(ops)-n+i].asFloat(); ok {
							comps[i] = float32(fv)
						}
					}
					col := sp.ToSRGB(comps)
					if isFill {
						gs.fillColor = col
						gs.fillPatternPaint = nil
					} else {
						gs.strokeColor = col
						gs.strokePatternPaint = nil
					}
				}
				return nil

			// XObject invocation
			case "Do":
				if len(ops) < 1 || ops[len(ops)-1].tok.Kind != cos.TokName || it.ocHiddenDepth > 0 {
					return nil
				}
				name := ops[len(ops)-1].tok.Str
				subItems, err := it.invokeXObject(name, resources, gs, depth)
				if err != nil {
					return err
				}
				items = append(items, subItems...)
				return nil

			// Text operators -> Stage 3
			case "BT", "ET", "Tc", "Tw", "Tz", "TL", "Tf", "Tr", "Ts", "Td", "TD", "Tm", "T*", "Tj", "TJ", "'", "\"":
				tItems, terr := it.handleTextOp(op, ops, resources, &gs, span)
				if terr != nil {
					return terr
				}
				items = append(items, tItems...)
				return nil

			// Shading operator -> Stage 5
			case "sh":
				if len(ops) < 1 || ops[len(ops)-1].tok.Kind != cos.TokName || it.ocHiddenDepth > 0 {
					return nil
				}
				shItem, serr := it.invokeShadingOp(ops[len(ops)-1].tok.Str, resources, gs, span)
				if serr != nil {
					return serr
				}
				if shItem != nil {
					items = append(items, *shItem)
				}
				return nil

			default:
				if compatDepth > 0 {
					return nil
				}
				return native.Decline(fmt.Sprintf("unknown operator %q", op), native.FeatureUnknownOperator)
			}
		}()
		ops = ops[:0]
		if err != nil {
			return nil, err
		}
	}

	// Ensure any unclosed clip scopes opened at this stream level are balanced
	if gs.clipDepth > 0 {
		popClipsTo(0, displaylist.SourceSpan{StreamObj: streamObj, Operator: "EOF"})
	}
	if it.ctx != nil {
		if err := it.ctx.Err(); err != nil {
			return nil, err
		}
	}
	return items, nil
}

func (it *interpreter) applyExtGState(name string, resources cos.Dict, gs *graphicsState) error {
	gsDictVal, ok := resources.Get("ExtGState")
	if !ok {
		return nil
	}
	rv, err := it.file.Resolve(it.ctx, gsDictVal)
	if err != nil {
		return err
	}
	gsMap, ok := rv.(cos.Dict)
	if !ok {
		return nil
	}
	entryVal, ok := gsMap.Get(name)
	if !ok {
		return nil
	}
	ev, err := it.file.Resolve(it.ctx, entryVal)
	if err != nil {
		return err
	}
	d, ok := ev.(cos.Dict)
	if !ok {
		return nil
	}

	if v, ok := d.Get("Font"); ok {
		value, err := it.file.Resolve(it.ctx, v)
		if err != nil {
			return err
		}
		if _, isNull := value.(cos.Null); !isNull {
			arr, ok := value.(cos.Array)
			if !ok || len(arr) != 2 {
				return errors.New("native/content: invalid ExtGState Font array")
			}
			size, ok := it.resolveFloat(arr[1])
			if !ok {
				return errors.New("native/content: invalid ExtGState font size")
			}
			fn, err := it.loadFont(arr[0], "")
			if err != nil {
				return err
			}
			gs.text.font = fn
			gs.text.fontSize = size
		}
	}
	if it.metadataOnly {
		return nil
	}

	if v, ok := d.Get("LW"); ok {
		if fv, ok := it.resolveFloat(v); ok && fv >= 0 {
			gs.stroke.Width = fv
		}
	}
	if v, ok := d.Get("LC"); ok {
		if iv, ok := it.resolveInt(v); ok && iv >= 0 && iv <= 2 {
			gs.stroke.Cap = displaylist.LineCap(iv)
		}
	}
	if v, ok := d.Get("LJ"); ok {
		if iv, ok := it.resolveInt(v); ok && iv >= 0 && iv <= 2 {
			gs.stroke.Join = displaylist.LineJoin(iv)
		}
	}
	if v, ok := d.Get("ML"); ok {
		if fv, ok := it.resolveFloat(v); ok && fv >= 1.0 {
			gs.stroke.MiterLimit = fv
		}
	}
	if v, ok := d.Get("D"); ok {
		if dv, err := it.file.Resolve(it.ctx, v); err == nil {
			if arr, ok := dv.(cos.Array); ok && len(arr) >= 2 {
				if da, ok := arr[0].(cos.Array); ok {
					var dashes []float64
					for _, e := range da {
						if fv, ok := it.resolveFloat(e); ok && fv >= 0 {
							dashes = append(dashes, fv)
						}
					}
					if len(dashes) > 0 {
						if err := it.requireFeature(native.FeatureDash); err != nil {
							return err
						}
					}
					if ph, ok := it.resolveFloat(arr[1]); ok {
						gs.stroke.DashArray = dashes
						gs.stroke.DashPhase = ph
					}
				}
			}
		}
	}

	if v, ok := d.Get("CA"); ok {
		if fv, ok := it.resolveFloat(v); ok {
			if fv < 0.9999 {
				if err := it.requireFeature(native.FeatureTransparency); err != nil {
					return err
				}
			}
			gs.strokeAlpha = color.Clamp01(float32(fv))
		}
	}
	if v, ok := d.Get("ca"); ok {
		if fv, ok := it.resolveFloat(v); ok {
			if fv < 0.9999 {
				if err := it.requireFeature(native.FeatureTransparency); err != nil {
					return err
				}
			}
			gs.fillAlpha = color.Clamp01(float32(fv))
		}
	}
	if v, ok := d.Get("AIS"); ok {
		if bv, err := it.file.Resolve(it.ctx, v); err == nil {
			if b, ok := bv.(cos.Bool); ok {
				gs.ais = bool(b)
			}
		}
	}
	if v, ok := d.Get("BM"); ok {
		bm, err := it.resolveBlendMode(v)
		if err != nil {
			return err
		}
		gs.blend = bm
	}
	if v, ok := d.Get("SMask"); ok {
		sm, err := it.parseSoftMask(v, resources, gs.ctm, it.curDepth+1)
		if err != nil {
			return err
		}
		gs.softMask = sm
	}
	return nil
}

func (it *interpreter) resolveColorSpaceByName(name string, resources cos.Dict) (color.Space, error) {
	return color.ResolveSpace(it.ctx, it.file, cos.Name(name), resources, it.profile, 0)
}

func (it *interpreter) resolveColorSpaceValue(v cos.Value, resources cos.Dict) (color.Space, error) {
	return color.ResolveSpace(it.ctx, it.file, v, resources, it.profile, 0)
}

func (it *interpreter) invokeXObject(name string, resources cos.Dict, parentGS graphicsState, depth int) ([]displaylist.Item, error) {
	xoDictVal, ok := resources.Get("XObject")
	if !ok {
		return nil, native.Decline("missing /XObject dictionary", native.FeatureUnknownOperator)
	}
	rv, err := it.file.Resolve(it.ctx, xoDictVal)
	if err != nil {
		return nil, err
	}
	xoDict, ok := rv.(cos.Dict)
	if !ok {
		return nil, errors.New("native/content: /XObject is not a dictionary")
	}
	targetVal, ok := xoDict.Get(name)
	if !ok {
		return nil, native.Decline(fmt.Sprintf("unknown XObject %q", name), native.FeatureUnknownOperator)
	}
	tv, err := it.file.Resolve(it.ctx, targetVal)
	if err != nil {
		return nil, err
	}
	st, ok := tv.(*cos.Stream)
	if !ok {
		return nil, errors.New("native/content: XObject is not a stream")
	}

	if ocVal, hasOC := st.Dict.Get("OC"); hasOC {
		if !it.metadataOnly {
			if err := it.requireFeature(native.FeatureOptionalContent); err != nil {
				return nil, err
			}
		}
		if !it.doc.OCVisible(it.ctx, ocVal) {
			return nil, nil
		}
	}

	subtype := st.Dict.NameValue("Subtype")
	switch subtype {
	case "Form":
		if it.hasMaxFormDepth && depth+1 > it.maxFormDepth {
			return nil, nil
		}
		it.drewForm = true
		if err := it.requireFeature(native.FeatureFormXObject); err != nil {
			return nil, err
		}
		if st.ObjID > 0 {
			if it.activeForms[st.ObjID] {
				return nil, fmt.Errorf("native/content: cycle detected in Form XObject %d", st.ObjID)
			}
			it.activeForms[st.ObjID] = true
			defer delete(it.activeForms, st.ObjID)
		}
		if !it.metadataOnly {
			if grpVal, hasGrp := st.Dict.Get("Group"); hasGrp {
				if gr, err := it.file.Resolve(it.ctx, grpVal); err == nil {
					if gd, ok := gr.(cos.Dict); ok && gd.NameValue("S") == "Transparency" {
						return it.buildTransparencyGroupForm(name, st, gd, resources, parentGS, depth)
					}
				}
			}
		}

		formGS := parentGS.clone()
		if matVal, ok := st.Dict.Get("Matrix"); ok {
			if m, ok := it.resolveMatrix(matVal); ok {
				formGS.ctm = formGS.ctm.Mul(m)
			}
		}

		formRes := resources
		if rVal, ok := st.Dict.Get("Resources"); ok {
			if rr, err := it.file.Resolve(it.ctx, rVal); err == nil {
				if rd, ok := rr.(cos.Dict); ok {
					formRes = rd
				}
			}
		}

		var out []displaylist.Item
		hasBBoxClip := false
		span := displaylist.SourceSpan{
			StreamObj:    st.ObjID,
			Operator:     "Do",
			XObjectStack: append(slices.Clone(it.xobjectStack), name),
		}
		if !it.metadataOnly {
			if bbVal, ok := st.Dict.Get("BBox"); ok {
				if bb, ok := it.resolveRect(bbVal); ok && !bb.Empty() {
					var clipPath displaylist.Path
					nb := bb.Normalize()
					clipPath.AddRect(nb.X0, nb.Y0, nb.Width(), nb.Height())
					out = append(out, displaylist.Item{
						Kind:   displaylist.ItemPushClip,
						Source: span,
						Clip: &displaylist.ClipScope{
							Path: clipPath,
							Rule: displaylist.FillNonZero,
							CTM:  formGS.ctm,
						},
					})
					hasBBoxClip = true
				}
			}
		}

		raw, err := it.file.DecodeStream(it.ctx, st)
		if err != nil {
			return nil, err
		}
		it.xobjectStack = append(it.xobjectStack, name)
		subItems, err := it.runStream(st.ObjID, raw, formRes, formGS, depth+1)
		it.xobjectStack = it.xobjectStack[:len(it.xobjectStack)-1]
		if err != nil {
			return nil, err
		}
		out = append(out, subItems...)
		if hasBBoxClip {
			out = append(out, displaylist.Item{
				Kind:   displaylist.ItemPopClip,
				Source: span,
			})
		}
		return out, nil

	case "Image":
		if it.metadataOnly {
			if it.streamMetadata {
				if it.ocHiddenDepth == 0 && (!it.hasMaxFormDepth || depth <= it.maxFormDepth) && (it.maxMetadataImages <= 0 || it.metadataImages < it.maxMetadataImages) {
					it.metadataImages++
				}
				return nil, nil
			}
			return []displaylist.Item{{
				Kind: displaylist.ItemImage,
				Source: displaylist.SourceSpan{
					StreamObj:    st.ObjID,
					Operator:     "Do",
					XObjectStack: slices.Clone(it.xobjectStack),
				},
			}}, nil
		}
		imgItem, err := it.invokeImageXObject(name, st, resources, parentGS, depth)
		if err != nil {
			return nil, err
		}
		if imgItem == nil {
			return nil, nil
		}
		return []displaylist.Item{*imgItem}, nil

	default:
		if it.metadataOnly {
			return nil, nil
		}
		return nil, native.Decline(fmt.Sprintf("XObject subtype %q", subtype), native.FeatureUnknownOperator)
	}
}

func (it *interpreter) lookupPropertyResource(name string, resources cos.Dict) cos.Value {
	pVal, ok := resources.Get("Properties")
	if !ok {
		return nil
	}
	rv, err := it.file.Resolve(it.ctx, pVal)
	if err != nil {
		return nil
	}
	pd, ok := rv.(cos.Dict)
	if !ok {
		return nil
	}
	entry, ok := pd.Get(name)
	if !ok {
		return nil
	}
	return entry
}

func (it *interpreter) resolveFloat(v cos.Value) (float64, bool) {
	rv, err := it.file.Resolve(it.ctx, v)
	if err != nil {
		return 0, false
	}
	return cos.AsFloat(rv)
}

func (it *interpreter) resolveInt(v cos.Value) (int64, bool) {
	rv, err := it.file.Resolve(it.ctx, v)
	if err != nil {
		return 0, false
	}
	return cos.AsInt(rv)
}

func (it *interpreter) resolveMatrix(v cos.Value) (displaylist.Matrix, bool) {
	rv, err := it.file.Resolve(it.ctx, v)
	if err != nil {
		return displaylist.Identity(), false
	}
	arr, ok := rv.(cos.Array)
	if !ok || len(arr) != 6 {
		return displaylist.Identity(), false
	}
	var m displaylist.Matrix
	for i := 0; i < 6; i++ {
		fv, ok := it.resolveFloat(arr[i])
		if !ok {
			return displaylist.Identity(), false
		}
		m[i] = fv
	}
	return m, true
}

func (it *interpreter) resolveRect(v cos.Value) (displaylist.Rect, bool) {
	rv, err := it.file.Resolve(it.ctx, v)
	if err != nil {
		return displaylist.Rect{}, false
	}
	arr, ok := rv.(cos.Array)
	if !ok || len(arr) != 4 {
		return displaylist.Rect{}, false
	}
	var c [4]float64
	for i := 0; i < 4; i++ {
		fv, ok := it.resolveFloat(arr[i])
		if !ok {
			return displaylist.Rect{}, false
		}
		c[i] = fv
	}
	return displaylist.Rect{X0: c[0], Y0: c[1], X1: c[2], Y1: c[3]}, true
}

func clonePath(p displaylist.Path) displaylist.Path {
	return displaylist.Path{
		Verbs:  slices.Clone(p.Verbs),
		Points: slices.Clone(p.Points),
	}
}

func readOperandArray(lex *cos.Lexer, maxDepth int) ([]operand, error) {
	if maxDepth <= 0 {
		return nil, errors.New("native/content: operand array exceeds MaxDepth")
	}
	var out []operand
	for {
		t, err := lex.Next()
		if err != nil {
			return nil, err
		}
		if t.Kind == cos.TokEOF {
			return nil, errors.New("native/content: unterminated operand array")
		}
		if t.Kind == cos.TokArrayEnd {
			return out, nil
		}
		if t.Kind == cos.TokArrayStart {
			sub, err := readOperandArray(lex, maxDepth-1)
			if err != nil {
				return nil, err
			}
			out = append(out, operand{tok: t, array: sub})
			continue
		}
		if t.Kind == cos.TokDictStart {
			if err := skipInlineDict(lex, maxDepth-1); err != nil {
				return nil, err
			}
			continue
		}
		if len(out) < 4096 {
			out = append(out, operand{tok: t})
		}
	}
}

func skipInlineDict(lex *cos.Lexer, maxDepth int) error {
	depth := 1
	for depth > 0 {
		t, err := lex.Next()
		if err != nil {
			return err
		}
		if t.Kind == cos.TokEOF {
			return errors.New("native/content: unterminated inline dict")
		}
		if t.Kind == cos.TokDictStart {
			depth++
			if depth > maxDepth+1 {
				return errors.New("native/content: inline dict exceeds MaxDepth")
			}
		} else if t.Kind == cos.TokDictEnd {
			depth--
		}
	}
	return nil
}
