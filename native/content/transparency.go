// Copyright (c) 2026 Neomantra Corp
// SPDX-License-Identifier: MIT

package content

import (
	"errors"
	"fmt"
	"slices"

	"nimbleterminal.dev/ntpdf/native"
	"nimbleterminal.dev/ntpdf/native/color"
	"nimbleterminal.dev/ntpdf/native/cos"
	"nimbleterminal.dev/ntpdf/native/displaylist"
)

func canonicalBlendMode(name string) (displaylist.BlendMode, bool) {
	switch name {
	case "Normal", "Compatible":
		return displaylist.BlendNormal, true
	case "Multiply":
		return displaylist.BlendMultiply, true
	case "Screen":
		return displaylist.BlendScreen, true
	case "Overlay":
		return displaylist.BlendOverlay, true
	case "Darken":
		return displaylist.BlendDarken, true
	case "Lighten":
		return displaylist.BlendLighten, true
	case "ColorDodge":
		return displaylist.BlendColorDodge, true
	case "ColorBurn":
		return displaylist.BlendColorBurn, true
	case "HardLight":
		return displaylist.BlendHardLight, true
	case "SoftLight":
		return displaylist.BlendSoftLight, true
	case "Difference":
		return displaylist.BlendDifference, true
	case "Exclusion":
		return displaylist.BlendExclusion, true
	case "Hue":
		return displaylist.BlendHue, true
	case "Saturation":
		return displaylist.BlendSaturation, true
	case "Color":
		return displaylist.BlendColor, true
	case "Luminosity":
		return displaylist.BlendLuminosity, true
	default:
		return "", false
	}
}

func (it *interpreter) resolveBlendMode(v cos.Value) (displaylist.BlendMode, error) {
	rv, err := it.file.Resolve(it.ctx, v)
	if err != nil {
		return displaylist.BlendNormal, err
	}
	switch x := rv.(type) {
	case cos.Name:
		if bm, ok := canonicalBlendMode(string(x)); ok {
			if bm != displaylist.BlendNormal {
				if err := it.requireFeature(native.FeatureBlendMode); err != nil {
					return displaylist.BlendNormal, err
				}
			}
			return bm, nil
		}
	case cos.Array:
		// ISO 32000-2 §11.6.3: choose first recognized blend mode in array.
		for _, elem := range x {
			ev, err := it.file.Resolve(it.ctx, elem)
			if err != nil {
				continue
			}
			if nm, ok := ev.(cos.Name); ok {
				if bm, ok := canonicalBlendMode(string(nm)); ok {
					if bm != displaylist.BlendNormal {
						if err := it.requireFeature(native.FeatureBlendMode); err != nil {
							return displaylist.BlendNormal, err
						}
					}
					return bm, nil
				}
			}
		}
	}
	return displaylist.BlendNormal, nil
}

func (it *interpreter) parseSoftMask(
	v cos.Value,
	resources cos.Dict,
	parentCTM displaylist.Matrix,
	depth int,
) (*displaylist.SoftMaskSpec, error) {
	rv, err := it.file.Resolve(it.ctx, v)
	if err != nil {
		return nil, err
	}
	if nm, ok := rv.(cos.Name); ok {
		if nm == "None" {
			return nil, nil
		}
		return nil, nil
	}
	smDict, ok := rv.(cos.Dict)
	if !ok {
		return nil, nil
	}
	if err := it.requireFeature(native.FeatureSoftMask); err != nil {
		return nil, err
	}

	sub := smDict.NameValue("S")
	if sub != "Alpha" && sub != "Luminosity" {
		return nil, fmt.Errorf("native/content: unsupported /SMask subtype %q", sub)
	}

	gVal, ok := smDict.Get("G")
	if !ok {
		return nil, errors.New("native/content: /SMask missing /G group stream")
	}
	gv, err := it.file.Resolve(it.ctx, gVal)
	if err != nil {
		return nil, err
	}
	st, ok := gv.(*cos.Stream)
	if !ok {
		return nil, errors.New("native/content: /SMask /G is not a stream")
	}
	if st.ObjID > 0 {
		if it.activeForms[st.ObjID] {
			return nil, fmt.Errorf("native/content: cycle in /SMask /G stream %d", st.ObjID)
		}
		it.activeForms[st.ObjID] = true
		defer delete(it.activeForms, st.ObjID)
	}

	formRes := resources
	if rVal, ok := st.Dict.Get("Resources"); ok {
		if rr, err := it.file.Resolve(it.ctx, rVal); err == nil {
			if rd, ok := rr.(cos.Dict); ok {
				formRes = rd
			}
		}
	}

	// Resolve soft-mask group colour space (for /BC conversion and Luminosity)
	grpSpace := color.DeviceRGB()
	knockout := false
	if grpVal, ok := st.Dict.Get("Group"); ok {
		if gr, err := it.file.Resolve(it.ctx, grpVal); err == nil {
			if gd, ok := gr.(cos.Dict); ok {
				if k, ok := gd.BoolValue("K"); ok && k {
					if err := it.requireFeature(native.FeatureKnockoutGroup); err != nil {
						return nil, err
					}
					knockout = true
				}
				if csVal, ok := gd.Get("CS"); ok {
					if sp, err := color.ResolveSpace(it.ctx, it.file, csVal, formRes, it.profile, 0); err == nil && sp != nil {
						grpSpace = sp
					}
				}
			}
		}
	}

	var backdrop *displaylist.Color
	if sub == "Luminosity" {
		// Default backdrop for Luminosity soft mask is black in group colour space (ISO §11.6.5.1).
		bgCol := displaylist.Color{R: 0, G: 0, B: 0, Space: grpSpace.Name()}
		if bcVal, ok := smDict.Get("BC"); ok {
			if bcSlice, ok := it.resolveFloatSlice(bcVal); ok && len(bcSlice) >= grpSpace.NumComponents() {
				comps := make([]float32, grpSpace.NumComponents())
				for i := range comps {
					comps[i] = float32(bcSlice[i])
				}
				bgCol = grpSpace.ToSRGB(comps)
			}
		}
		backdrop = &bgCol
	}

	var trLut []uint8
	if trVal, ok := smDict.Get("TR"); ok {
		trRes, err := it.file.Resolve(it.ctx, trVal)
		if err != nil {
			return nil, err
		}
		if nm, isName := trRes.(cos.Name); !isName || (nm != "Identity" && nm != "Default") {
			fn, err := color.ParseFunction(it.ctx, it.file, trRes, it.profile, 0)
			if err != nil {
				return nil, err
			}
			trLut = make([]uint8, 256)
			var out [4]float64
			for i := 0; i < 256; i++ {
				fn.Eval([]float64{float64(i) / 255.0}, out[:1])
				v := color.Clamp01(float32(out[0]))
				trLut[i] = uint8(v*255 + 0.5)
			}
		}
	}

	// ISO 32000-2 §11.6.5.2: /SMask /G starts from default graphics state
	// except CTM inherited from the moment `gs` is evaluated!
	maskGS := defaultGraphicsState()
	maskGS.ctm = parentCTM
	if matVal, ok := st.Dict.Get("Matrix"); ok {
		if m, ok := it.resolveMatrix(matVal); ok {
			maskGS.ctm = maskGS.ctm.Mul(m)
		}
	}

	var grpItems []displaylist.Item
	var bbox displaylist.Rect
	span := displaylist.SourceSpan{
		StreamObj: st.ObjID,
		Operator:  "SMask",
	}
	hasClip := false
	if bbVal, ok := st.Dict.Get("BBox"); ok {
		if bb, ok := it.resolveRect(bbVal); ok && !bb.Empty() {
			bbox = bb.Normalize()
			var cp displaylist.Path
			cp.AddRect(bbox.X0, bbox.Y0, bbox.Width(), bbox.Height())
			grpItems = append(grpItems, displaylist.Item{
				Kind:   displaylist.ItemPushClip,
				Source: span,
				Clip: &displaylist.ClipScope{
					Path: cp,
					Rule: displaylist.FillNonZero,
					CTM:  maskGS.ctm,
				},
			})
			hasClip = true
		}
	}

	raw, err := it.file.DecodeStream(it.ctx, st)
	if err != nil {
		return nil, err
	}
	subItems, err := it.runStream(st.ObjID, raw, formRes, maskGS, depth+1)
	if err != nil {
		return nil, err
	}
	grpItems = append(grpItems, subItems...)
	if hasClip {
		grpItems = append(grpItems, displaylist.Item{
			Kind:   displaylist.ItemPopClip,
			Source: span,
		})
	}

	return &displaylist.SoftMaskSpec{
		Subtype:  sub,
		Backdrop: backdrop,
		TRLut:    trLut,
		Group: &displaylist.Group{
			BBox:       bbox,
			CTM:        maskGS.ctm,
			Isolated:   true,
			Knockout:   knockout,
			ColorSpace: grpSpace.Name(),
			Alpha:      1.0,
			Blend:      displaylist.BlendNormal,
			Items:      grpItems,
		},
	}, nil
}

func (it *interpreter) buildTransparencyGroupForm(
	name string,
	st *cos.Stream,
	gd cos.Dict,
	resources cos.Dict,
	parentGS graphicsState,
	depth int,
) ([]displaylist.Item, error) {
	if err := it.requireFeature(native.FeatureTransparencyGroup); err != nil {
		return nil, err
	}
	isolated, _ := gd.BoolValue("I")
	knockout, _ := gd.BoolValue("K")
	if knockout {
		if err := it.requireFeature(native.FeatureKnockoutGroup); err != nil {
			return nil, err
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

	csName := ""
	if csVal, ok := gd.Get("CS"); ok {
		sp, err := color.ResolveSpace(it.ctx, it.file, csVal, formRes, it.profile, 0)
		if err != nil {
			return nil, err
		}
		if sp != nil {
			csName = sp.Name()
		}
	}

	// ISO 32000-2 §11.4.8: parent alpha, blend mode, soft mask, and AIS apply
	// to the group as a whole; inside the group stream they reset to initial defaults!
	formGS := parentGS.clone()
	if matVal, ok := st.Dict.Get("Matrix"); ok {
		if m, ok := it.resolveMatrix(matVal); ok {
			formGS.ctm = formGS.ctm.Mul(m)
		}
	}
	formGS.fillAlpha = 1.0
	formGS.strokeAlpha = 1.0
	formGS.blend = displaylist.BlendNormal
	formGS.softMask = nil
	formGS.ais = false

	span := displaylist.SourceSpan{
		StreamObj:    st.ObjID,
		Operator:     "Do",
		XObjectStack: append(slices.Clone(it.xobjectStack), name),
	}

	var grpItems []displaylist.Item
	var bbox displaylist.Rect
	hasBBoxClip := false
	if bbVal, ok := st.Dict.Get("BBox"); ok {
		if bb, ok := it.resolveRect(bbVal); ok && !bb.Empty() {
			bbox = bb.Normalize()
			var clipPath displaylist.Path
			clipPath.AddRect(bbox.X0, bbox.Y0, bbox.Width(), bbox.Height())
			grpItems = append(grpItems, displaylist.Item{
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
	grpItems = append(grpItems, subItems...)
	if hasBBoxClip {
		grpItems = append(grpItems, displaylist.Item{
			Kind:   displaylist.ItemPopClip,
			Source: span,
		})
	}

	return []displaylist.Item{{
		Kind:   displaylist.ItemGroup,
		Source: span,
		Group: &displaylist.Group{
			BBox:       bbox,
			CTM:        formGS.ctm,
			Isolated:   isolated,
			Knockout:   knockout,
			ColorSpace: csName,
			Alpha:      parentGS.fillAlpha,
			Blend:      parentGS.blend,
			AIS:        parentGS.ais,
			SoftMask:   parentGS.softMask,
			Items:      grpItems,
		},
	}}, nil
}
