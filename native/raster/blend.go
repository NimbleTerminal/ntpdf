// Copyright (c) 2026 Neomantra Corp
// SPDX-License-Identifier: MIT

package raster

import (
	"image"
	"math"
	"slices"

	"nimbleterminal.dev/ntpdf/native/displaylist"
)

// evalBlendRGB evaluates all 16 PDF separable and non-separable blend modes
// (ISO 32000-2 §11.3.5) on unpremultiplied sRGB triples in [0, 1].
func evalBlendRGB(mode displaylist.BlendMode, br, bg, bb, sr, sg, sb float64) (float64, float64, float64) {
	switch mode {
	case "", displaylist.BlendNormal, "Compatible":
		return sr, sg, sb
	case displaylist.BlendMultiply:
		return br * sr, bg * sg, bb * sb
	case displaylist.BlendScreen:
		return br + sr - br*sr, bg + sg - bg*sg, bb + sb - bb*sb
	case displaylist.BlendOverlay:
		return hardLight1(sr, br), hardLight1(sg, bg), hardLight1(sb, bb)
	case displaylist.BlendDarken:
		return min(br, sr), min(bg, sg), min(bb, sb)
	case displaylist.BlendLighten:
		return max(br, sr), max(bg, sg), max(bb, sb)
	case displaylist.BlendColorDodge:
		return colorDodge1(br, sr), colorDodge1(bg, sg), colorDodge1(bb, sb)
	case displaylist.BlendColorBurn:
		return colorBurn1(br, sr), colorBurn1(bg, sg), colorBurn1(bb, sb)
	case displaylist.BlendHardLight:
		return hardLight1(br, sr), hardLight1(bg, sg), hardLight1(bb, sb)
	case displaylist.BlendSoftLight:
		return softLight1(br, sr), softLight1(bg, sg), softLight1(bb, sb)
	case displaylist.BlendDifference:
		return math.Abs(br - sr), math.Abs(bg - sg), math.Abs(bb - sb)
	case displaylist.BlendExclusion:
		return br + sr - 2*br*sr, bg + sg - 2*bg*sg, bb + sb - 2*bb*sb
	case displaylist.BlendHue:
		tr, tg, tb := setSatRGB(sr, sg, sb, satRGB(br, bg, bb))
		return setLumRGB(tr, tg, tb, lumRGB(br, bg, bb))
	case displaylist.BlendSaturation:
		tr, tg, tb := setSatRGB(br, bg, bb, satRGB(sr, sg, sb))
		return setLumRGB(tr, tg, tb, lumRGB(br, bg, bb))
	case displaylist.BlendColor:
		return setLumRGB(sr, sg, sb, lumRGB(br, bg, bb))
	case displaylist.BlendLuminosity:
		return setLumRGB(br, bg, bb, lumRGB(sr, sg, sb))
	default:
		return sr, sg, sb
	}
}

func hardLight1(cb, cs float64) float64 {
	if cs <= 0.5 {
		return 2.0 * cb * cs
	}
	return 1.0 - 2.0*(1.0-cb)*(1.0-cs)
}

func colorDodge1(cb, cs float64) float64 {
	if cb <= 0 {
		return 0
	}
	if cs >= 1.0 {
		return 1.0
	}
	return min(1.0, cb/(1.0-cs))
}

func colorBurn1(cb, cs float64) float64 {
	if cb >= 1.0 {
		return 1.0
	}
	if cs <= 0 {
		return 0
	}
	return 1.0 - min(1.0, (1.0-cb)/cs)
}

func softLight1(cb, cs float64) float64 {
	if cs <= 0.5 {
		return cb - (1.0-2.0*cs)*cb*(1.0-cb)
	}
	var d float64
	if cb <= 0.25 {
		d = ((16.0*cb-12.0)*cb + 4.0) * cb
	} else {
		d = math.Sqrt(cb)
	}
	return cb + (2.0*cs-1.0)*(d-cb)
}

func lumRGB(r, g, b float64) float64 {
	return 0.30*r + 0.59*g + 0.11*b
}

func satRGB(r, g, b float64) float64 {
	return max(r, g, b) - min(r, g, b)
}

func clipColorRGB(r, g, b float64) (float64, float64, float64) {
	l := lumRGB(r, g, b)
	n := min(r, g, b)
	x := max(r, g, b)
	if n < 0.0 && l > n {
		f := l / (l - n)
		r = l + (r-l)*f
		g = l + (g-l)*f
		b = l + (b-l)*f
	}
	if x > 1.0 && x > l {
		f := (1.0 - l) / (x - l)
		r = l + (r-l)*f
		g = l + (g-l)*f
		b = l + (b-l)*f
	}
	return max(0, min(1, r)), max(0, min(1, g)), max(0, min(1, b))
}

func setLumRGB(r, g, b, l float64) (float64, float64, float64) {
	d := l - lumRGB(r, g, b)
	return clipColorRGB(r+d, g+d, b+d)
}

func setSatRGB(r, g, b, s float64) (float64, float64, float64) {
	c := [3]float64{r, g, b}
	idx := [3]int{0, 1, 2}
	if c[idx[0]] > c[idx[1]] {
		idx[0], idx[1] = idx[1], idx[0]
	}
	if c[idx[1]] > c[idx[2]] {
		idx[1], idx[2] = idx[2], idx[1]
	}
	if c[idx[0]] > c[idx[1]] {
		idx[0], idx[1] = idx[1], idx[0]
	}
	cMin, cMid, cMax := c[idx[0]], c[idx[1]], c[idx[2]]
	if cMax > cMin {
		c[idx[1]] = ((cMid - cMin) * s) / (cMax - cMin)
		c[idx[2]] = s
	} else {
		c[idx[1]] = 0
		c[idx[2]] = 0
	}
	c[idx[0]] = 0
	return c[0], c[1], c[2]
}

// compositePremulPixel composites a premultiplied source pixel (srP, sgP, sbP, sa)
// in [0..255] onto premultiplied dstPix[po..po+3] using PDF basic compositing
// (ISO 32000-2 §11.3.3).
func compositePremulPixel(
	dstPix []byte,
	po int,
	srP, sgP, sbP, sa uint32,
	blend displaylist.BlendMode,
	groupAlpha []uint8,
	pixIdx int,
) {
	if sa == 0 {
		return
	}
	if groupAlpha != nil {
		ga := uint32(groupAlpha[pixIdx])
		groupAlpha[pixIdx] = uint8(min(255, ga+sa-(ga*sa+127)/255))
	}

	if blend == "" || blend == displaylist.BlendNormal || blend == "Compatible" {
		if sa == 255 {
			dstPix[po+0] = uint8(min(255, srP))
			dstPix[po+1] = uint8(min(255, sgP))
			dstPix[po+2] = uint8(min(255, sbP))
			dstPix[po+3] = 255
			return
		}
		inv := 255 - sa
		dstPix[po+0] = uint8(min(255, srP+(uint32(dstPix[po+0])*inv+127)/255))
		dstPix[po+1] = uint8(min(255, sgP+(uint32(dstPix[po+1])*inv+127)/255))
		dstPix[po+2] = uint8(min(255, sbP+(uint32(dstPix[po+2])*inv+127)/255))
		dstPix[po+3] = uint8(min(255, sa+(uint32(dstPix[po+3])*inv+127)/255))
		return
	}

	ba := uint32(dstPix[po+3])
	if ba == 0 {
		dstPix[po+0] = uint8(min(255, srP))
		dstPix[po+1] = uint8(min(255, sgP))
		dstPix[po+2] = uint8(min(255, sbP))
		dstPix[po+3] = uint8(min(255, sa))
		return
	}

	ab := float64(ba) / 255.0
	as := float64(sa) / 255.0
	br := min(1.0, float64(dstPix[po+0])/float64(ba))
	bg := min(1.0, float64(dstPix[po+1])/float64(ba))
	bb := min(1.0, float64(dstPix[po+2])/float64(ba))
	sr := min(1.0, float64(srP)/float64(sa))
	sg := min(1.0, float64(sgP)/float64(sa))
	sb := min(1.0, float64(sbP)/float64(sa))

	mr, mg, mb := evalBlendRGB(blend, br, bg, bb, sr, sg, sb)

	ar := ab + as - ab*as
	pr := (1.0-ab)*(float64(srP)/255.0) + (1.0-as)*(float64(dstPix[po+0])/255.0) + ab*as*mr
	pg := (1.0-ab)*(float64(sgP)/255.0) + (1.0-as)*(float64(dstPix[po+1])/255.0) + ab*as*mg
	pb := (1.0-ab)*(float64(sbP)/255.0) + (1.0-as)*(float64(dstPix[po+2])/255.0) + ab*as*mb

	dstPix[po+0] = uint8(max(0.0, min(ar, pr))*255.0 + 0.5)
	dstPix[po+1] = uint8(max(0.0, min(ar, pg))*255.0 + 0.5)
	dstPix[po+2] = uint8(max(0.0, min(ar, pb))*255.0 + 0.5)
	dstPix[po+3] = uint8(max(0.0, min(1.0, ar))*255.0 + 0.5)
}

// compositePremulLayerBlend composites a premultiplied RGBA layer onto dst
// applying alphaScale, clip mask, soft mask, blend mode, and optional groupAlpha tracking.
func compositePremulLayerBlend(
	dst, src *image.RGBA,
	alphaScale float32,
	blend displaylist.BlendMode,
	clip, smask *image.Alpha,
	x0, y0, x1, y1 int,
	groupAlpha []uint8,
) {
	a255 := uint32(clamp01(alphaScale)*255 + 0.5)
	if a255 == 0 {
		return
	}
	w := dst.Bounds().Dx()
	for y := y0; y < y1; y++ {
		for x := x0; x < x1; x++ {
			idx := y*w + x
			po := idx * 4
			pa := uint32(src.Pix[po+3])
			if pa == 0 {
				continue
			}
			scale := a255
			if clip != nil {
				ca := uint32(clip.Pix[idx])
				if ca == 0 {
					continue
				}
				scale = (scale*ca + 127) / 255
			}
			if smask != nil {
				sma := uint32(smask.Pix[idx])
				if sma == 0 {
					continue
				}
				scale = (scale*sma + 127) / 255
			}
			if scale == 0 {
				continue
			}
			sa := (pa*scale + 127) / 255
			if sa == 0 {
				continue
			}
			srP := (uint32(src.Pix[po+0])*scale + 127) / 255
			sgP := (uint32(src.Pix[po+1])*scale + 127) / 255
			sbP := (uint32(src.Pix[po+2])*scale + 127) / 255
			compositePremulPixel(dst.Pix, po, srP, sgP, sbP, sa, blend, groupAlpha, idx)
		}
	}
}

func (s *surfaceState) evalSoftMask(sm *displaylist.SoftMaskSpec) (*image.Alpha, func(), error) {
	if sm == nil || sm.Group == nil {
		return nil, func() {}, nil
	}
	smBuf, releaseSMBuf, err := s.allocRGBABuf(s.w, s.h)
	if err != nil {
		return nil, func() {}, err
	}
	defer releaseSMBuf()

	if sm.Subtype == "Luminosity" {
		var bgR, bgG, bgB uint8
		if sm.Backdrop != nil {
			bgR = uint8(clamp01(sm.Backdrop.R)*255 + 0.5)
			bgG = uint8(clamp01(sm.Backdrop.G)*255 + 0.5)
			bgB = uint8(clamp01(sm.Backdrop.B)*255 + 0.5)
		}
		for i := 0; i < len(smBuf.Pix); i += 4 {
			smBuf.Pix[i+0] = bgR
			smBuf.Pix[i+1] = bgG
			smBuf.Pix[i+2] = bgB
			smBuf.Pix[i+3] = 255
		}
	}

	grpState := &surfaceState{
		ctx:    s.ctx,
		w:      s.w,
		h:      s.h,
		devMat: s.devMat,
		mem:    s.mem,
	}
	defer grpState.releaseScratch()

	if sm.Group.Knockout {
		initBg, releaseInitBg, err := s.allocRGBABuf(s.w, s.h)
		if err != nil {
			return nil, func() {}, err
		}
		defer releaseInitBg()
		copy(initBg.Pix, smBuf.Pix)
		if err := grpState.drawKnockoutItems(smBuf, initBg, sm.Group.Items, nil); err != nil {
			return nil, func() {}, err
		}
		releaseInitBg()
	} else {
		if err := grpState.drawItems(smBuf, sm.Group.Items); err != nil {
			return nil, func() {}, err
		}
	}
	grpState.releaseScratch()

	out, releaseOut, err := s.allocAlphaBuf(s.w, s.h)
	if err != nil {
		return nil, func() {}, err
	}
	isLum := sm.Subtype == "Luminosity"
	for i := 0; i < len(out.Pix); i++ {
		po := i * 4
		var v uint8
		if isLum {
			// smBuf has opaque A=255 everywhere because it started on opaque Backdrop
			lum := 0.30*float64(smBuf.Pix[po+0]) + 0.59*float64(smBuf.Pix[po+1]) + 0.11*float64(smBuf.Pix[po+2])
			v = uint8(max(0.0, min(255.0, lum)) + 0.5)
		} else {
			v = smBuf.Pix[po+3]
		}
		if len(sm.TRLut) == 256 {
			v = sm.TRLut[v]
		}
		out.Pix[i] = v
	}
	return out, releaseOut, nil
}

func (s *surfaceState) drawGroup(dst *image.RGBA, grp displaylist.Group) error {
	return s.drawGroupWithShape(dst, grp, nil)
}

func unionAlphaSlice(dst, src []uint8) {
	for i, sv := range src {
		if sv == 0 {
			continue
		}
		dv := uint32(dst[i])
		if dv == 0 {
			dst[i] = sv
			continue
		}
		s32 := uint32(sv)
		dst[i] = uint8(min(255, dv+s32-(dv*s32+127)/255))
	}
}

func (s *surfaceState) drawGroupWithShape(dst *image.RGBA, grp displaylist.Group, outShape []uint8) error {
	aScale := clamp01(grp.Alpha)
	if aScale <= 0 && !grp.Knockout && (outShape == nil || grp.AIS) {
		return nil
	}

	smAlpha, releaseSM, err := s.evalSoftMask(grp.SoftMask)
	if err != nil {
		return err
	}
	defer releaseSM()

	grpBuf, releaseGrpBuf, err := s.allocRGBABuf(s.w, s.h)
	if err != nil {
		return err
	}
	defer releaseGrpBuf()

	var initBackdrop *image.RGBA
	var localGroupAlpha []uint8

	if !grp.Isolated {
		var releaseBackdrop, releaseGroupAlpha func()
		initBackdrop, releaseBackdrop, err = s.allocRGBABuf(s.w, s.h)
		if err != nil {
			return err
		}
		defer releaseBackdrop()
		localGroupAlpha, releaseGroupAlpha, err = s.allocByteSlice(s.w * s.h)
		if err != nil {
			return err
		}
		defer releaseGroupAlpha()
		copy(initBackdrop.Pix, dst.Pix)
		copy(grpBuf.Pix, dst.Pix)
	} else if grp.Knockout {
		var releaseBackdrop func()
		initBackdrop, releaseBackdrop, err = s.allocRGBABuf(s.w, s.h)
		if err != nil {
			return err
		}
		defer releaseBackdrop()
	}

	var childUnionShape []uint8
	if outShape != nil {
		var releaseUnionShape func()
		childUnionShape, releaseUnionShape, err = s.allocByteSlice(s.w * s.h)
		if err != nil {
			return err
		}
		defer releaseUnionShape()
	}

	subState := &surfaceState{
		ctx:        s.ctx,
		w:          s.w,
		h:          s.h,
		devMat:     s.devMat,
		groupAlpha: localGroupAlpha,
		mem:        s.mem,
	}
	if !grp.Knockout {
		subState.shapeAlpha = childUnionShape
	}
	defer subState.releaseScratch()

	if grp.Knockout {
		if err := subState.drawKnockoutItemsWithShape(grpBuf, initBackdrop, grp.Items, localGroupAlpha, childUnionShape); err != nil {
			return err
		}
	} else {
		if err := subState.drawItems(grpBuf, grp.Items); err != nil {
			return err
		}
	}
	subState.releaseScratch()

	clip := s.activeClip()

	if !grp.Isolated {
		// Non-isolated group (ISO 32000-2 §11.4.4):
		// Remove initial backdrop contribution (1 - α_g) * P_0 from grpBuf in-place
		// to obtain the group's intrinsic premultiplied RGBA, then composite onto dst.
		for i, ga8 := range localGroupAlpha {
			po := i * 4
			if ga8 == 0 {
				grpBuf.Pix[po+0] = 0
				grpBuf.Pix[po+1] = 0
				grpBuf.Pix[po+2] = 0
				grpBuf.Pix[po+3] = 0
				continue
			}
			ag := float64(ga8) / 255.0
			oneMinus := 1.0 - ag
			for c := 0; c < 3; c++ {
				pn := float64(grpBuf.Pix[po+c])
				p0 := float64(initBackdrop.Pix[po+c])
				pi := max(0.0, min(float64(ga8), pn-oneMinus*p0))
				grpBuf.Pix[po+c] = uint8(pi + 0.5)
			}
			grpBuf.Pix[po+3] = ga8
		}
	}

	if outShape != nil {
		if grp.AIS {
			// ISO 32000-2 §11.3.7.2 & Table 57: When AIS is true, the group's
			// constant alpha and soft mask act as additional shape factors on the
			// constituent shape union (rather than re-reading composited opacity).
			shapeScale := uint32(aScale*255 + 0.5)
			for idx, f := range childUnionShape {
				if f == 0 {
					continue
				}
				sc := shapeScale
				if clip != nil {
					ca := uint32(clip.Pix[idx])
					if ca == 0 {
						continue
					}
					sc = (sc*ca + 127) / 255
				}
				if smAlpha != nil {
					sma := uint32(smAlpha.Pix[idx])
					if sma == 0 {
						continue
					}
					sc = (sc*sma + 127) / 255
				}
				outShape[idx] = uint8((uint32(f)*sc + 127) / 255)
			}
		} else {
			// ISO 32000-2 §11.4.3 & §11.4.6: When AIS is false, the group's
			// geometric shape is the union of its children's geometric shapes
			// clipped to the group's active clip (independent of constant
			// opacity grp.Alpha and soft mask smAlpha).
			if clip == nil {
				copy(outShape, childUnionShape)
			} else {
				for idx, f := range childUnionShape {
					if f == 0 {
						continue
					}
					ca := uint32(clip.Pix[idx])
					if ca == 0 {
						continue
					}
					outShape[idx] = uint8((uint32(f)*ca + 127) / 255)
				}
			}
		}
	}

	compositePremulLayerBlend(dst, grpBuf, aScale, grp.Blend, clip, smAlpha, 0, 0, s.w, s.h, s.groupAlpha)
	return nil
}

func (s *surfaceState) drawKnockoutItems(
	grpBuf *image.RGBA,
	initBackdrop *image.RGBA,
	items []displaylist.Item,
	grpAlpha []uint8,
) error {
	return s.drawKnockoutItemsWithShape(grpBuf, initBackdrop, items, grpAlpha, nil)
}

// drawKnockoutItemsWithShape implements ISO 32000-2 §11.4.6 knockout compositing: each
// direct child element composites against initBackdrop and replaces preceding
// group siblings weighted by its geometric shape mask f_j (honoring AIS), while
// optionally accumulating the union of constituent shapes into outUnionShape.
func (s *surfaceState) drawKnockoutItemsWithShape(
	grpBuf *image.RGBA,
	initBackdrop *image.RGBA,
	items []displaylist.Item,
	grpAlpha []uint8,
	outUnionShape []uint8,
) error {
	elemBuf, releaseElemBuf, err := s.allocRGBABuf(s.w, s.h)
	if err != nil {
		return err
	}
	defer releaseElemBuf()

	var shapeBuf *image.RGBA
	var releaseShapeBuf func()
	defer func() {
		if releaseShapeBuf != nil {
			releaseShapeBuf()
		}
	}()

	var groupShape []uint8
	var releaseGroupShape func()
	defer func() {
		if releaseGroupShape != nil {
			releaseGroupShape()
		}
	}()

	var elemAlpha []uint8
	if grpAlpha != nil {
		var releaseElemAlpha func()
		elemAlpha, releaseElemAlpha, err = s.allocByteSlice(s.w * s.h)
		if err != nil {
			return err
		}
		defer releaseElemAlpha()
	}

	baseClipLen := len(s.clipStack)
	defer s.popClipsTo(baseClipLen)

	for _, it := range items {
		if s.ctx != nil {
			if err := s.ctx.Err(); err != nil {
				return err
			}
		}
		if err := s.mem.chargeOp(); err != nil {
			return err
		}
		switch it.Kind {
		case displaylist.ItemPushClip:
			if it.Clip != nil {
				if err := s.pushClip(*it.Clip, baseClipLen); err != nil {
					return err
				}
			}
			continue
		case displaylist.ItemPopClip:
			s.popOneClip(baseClipLen)
			continue
		}

		copy(elemBuf.Pix, initBackdrop.Pix)
		if elemAlpha != nil {
			clear(elemAlpha)
		}
		elemState := &surfaceState{
			ctx:        s.ctx,
			w:          s.w,
			h:          s.h,
			devMat:     s.devMat,
			clipStack:  slices.Clone(s.clipStack),
			groupAlpha: elemAlpha,
			mem:        s.mem,
		}

		fromGroupShape := false
		if it.Kind == displaylist.ItemGroup && it.Group != nil {
			if groupShape == nil {
				groupShape, releaseGroupShape, err = s.allocByteSlice(s.w * s.h)
				if err != nil {
					return err
				}
			} else {
				clear(groupShape)
			}
			elemErr := elemState.drawGroupWithShape(elemBuf, *it.Group, groupShape)
			elemState.releaseScratch()
			if elemErr != nil {
				return elemErr
			}
			fromGroupShape = true
		} else {
			if shapeBuf == nil {
				shapeBuf, releaseShapeBuf, err = s.allocRGBABuf(s.w, s.h)
				if err != nil {
					return err
				}
			} else {
				clear(shapeBuf.Pix)
			}
			shapeItem := itemForKnockoutShape(it)
			shapeState := &surfaceState{
				ctx:       s.ctx,
				w:         s.w,
				h:         s.h,
				devMat:    s.devMat,
				clipStack: slices.Clone(s.clipStack),
				mem:       s.mem,
			}
			shapeErr := shapeState.drawItems(shapeBuf, []displaylist.Item{shapeItem})
			shapeState.releaseScratch()
			if shapeErr != nil {
				return shapeErr
			}
			elemErr := elemState.drawItems(elemBuf, []displaylist.Item{it})
			elemState.releaseScratch()
			if elemErr != nil {
				return elemErr
			}
		}

		nPx := s.w * s.h
		for idx := 0; idx < nPx; idx++ {
			po := idx * 4
			var fj uint32
			if fromGroupShape {
				fj = uint32(groupShape[idx])
			} else {
				fj = uint32(shapeBuf.Pix[po+3])
			}
			if fj == 0 {
				continue
			}
			if outUnionShape != nil {
				prevS := uint32(outUnionShape[idx])
				outUnionShape[idx] = uint8(min(255, prevS+fj-(prevS*fj+127)/255))
			}
			inv := 255 - fj
			if fj == 255 {
				grpBuf.Pix[po+0] = elemBuf.Pix[po+0]
				grpBuf.Pix[po+1] = elemBuf.Pix[po+1]
				grpBuf.Pix[po+2] = elemBuf.Pix[po+2]
				grpBuf.Pix[po+3] = elemBuf.Pix[po+3]
				if grpAlpha != nil {
					grpAlpha[idx] = elemAlpha[idx]
				}
			} else {
				// ISO 32000-2 §11.4.6: elemBuf was already composited onto
				// initBackdrop with element alpha f_j * q_j, so it equals
				// (1 - f_j) * P_0 + f_j * P_unit. Interpolating between P_{j-1}
				// and P_unit therefore equals elemBuf + (1 - f_j) * (P_{j-1} - P_0)
				// without scaling elemBuf's opacity a second time by f_j.
				for c := 0; c < 4; c++ {
					diff := int32(grpBuf.Pix[po+c]) - int32(initBackdrop.Pix[po+c])
					adj := diff * int32(inv)
					if adj >= 0 {
						adj = (adj + 127) / 255
					} else {
						adj = -((-adj + 127) / 255)
					}
					v := int32(elemBuf.Pix[po+c]) + adj
					grpBuf.Pix[po+c] = uint8(max(int32(0), min(int32(255), v)))
				}
				if grpAlpha != nil {
					v := uint32(elemAlpha[idx]) + (uint32(grpAlpha[idx])*inv+127)/255
					grpAlpha[idx] = uint8(min(255, v))
				}
			}
		}
	}
	return nil
}

func itemForKnockoutShape(it displaylist.Item) displaylist.Item {
	cp := it
	switch it.Kind {
	case displaylist.ItemFillPath:
		if it.Fill != nil {
			f := *it.Fill
			f.Blend = displaylist.BlendNormal
			if !f.AIS {
				f.Paint.Alpha = 1.0
				f.SoftMask = nil
			}
			cp.Fill = &f
		}
	case displaylist.ItemStrokePath:
		if it.Stroke != nil {
			st := *it.Stroke
			st.Blend = displaylist.BlendNormal
			if !st.AIS {
				st.Paint.Alpha = 1.0
				st.SoftMask = nil
			}
			cp.Stroke = &st
		}
	case displaylist.ItemGlyphRun:
		if it.Glyphs != nil {
			gr := *it.Glyphs
			gr.Blend = displaylist.BlendNormal
			if !gr.AIS {
				gr.Fill.Alpha = 1.0
				gr.Stroke.Alpha = 1.0
				gr.SoftMask = nil
			}
			cp.Glyphs = &gr
		}
	case displaylist.ItemImage:
		if it.Image != nil {
			id := *it.Image
			id.Blend = displaylist.BlendNormal
			if !id.AIS {
				id.Alpha = 1.0
				id.MaskFill.Alpha = 1.0
				id.GStateSMask = nil
			}
			cp.Image = &id
		}
	case displaylist.ItemShading:
		if it.Shade != nil {
			sd := *it.Shade
			sd.Blend = displaylist.BlendNormal
			if !sd.AIS {
				sd.Alpha = 1.0
				sd.SoftMask = nil
			}
			cp.Shade = &sd
		}
	case displaylist.ItemGroup:
		if it.Group != nil {
			g := *it.Group
			g.Blend = displaylist.BlendNormal
			if !g.AIS {
				g.Alpha = 1.0
				g.SoftMask = nil
			}
			cp.Group = &g
		}
	}
	return cp
}
