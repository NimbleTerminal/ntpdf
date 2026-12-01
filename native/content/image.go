// Copyright (c) 2026 Neomantra Corp
// SPDX-License-Identifier: MIT

package content

import (
	"bytes"
	"errors"
	"fmt"
	"image"
	stdcolor "image/color"
	"image/jpeg"
	"math"
	"slices"

	"nimbleterminal.dev/ntpdf/native"
	"nimbleterminal.dev/ntpdf/native/color"
	"nimbleterminal.dev/ntpdf/native/cos"
	"nimbleterminal.dev/ntpdf/native/displaylist"
	"nimbleterminal.dev/ntpdf/native/filter"
)

func (it *interpreter) invokeImageXObject(
	name string,
	st *cos.Stream,
	resources cos.Dict,
	gs graphicsState,
	depth int,
) (*displaylist.Item, error) {
	if depth > it.budget.MaxDepth {
		return nil, errors.New("native/content: Image XObject nesting depth exceeded")
	}
	span := displaylist.SourceSpan{
		StreamObj:    st.ObjID,
		Operator:     "Do",
		XObjectStack: append(slices.Clone(it.xobjectStack), name),
	}
	drawOp, err := it.buildImageDraw(fmt.Sprintf("obj:%d", st.ObjID), st, resources, gs, depth)
	if err != nil {
		return nil, err
	}
	if drawOp == nil {
		return nil, nil
	}
	return &displaylist.Item{
		Kind:   displaylist.ItemImage,
		Source: span,
		Image:  drawOp,
	}, nil
}

func (it *interpreter) buildImageDraw(
	id string,
	st *cos.Stream,
	resources cos.Dict,
	gs graphicsState,
	depth int,
) (*displaylist.ImageDraw, error) {
	d := st.Dict
	w64, okW := it.dictInt(d, "Width", "W")
	h64, okH := it.dictInt(d, "Height", "H")
	if !okW || !okH || w64 <= 0 || h64 <= 0 || w64 > 1<<24 || h64 > 1<<24 {
		return nil, errors.New("native/content: Image missing positive /Width or /Height")
	}
	if it.budget.MaxImagePixels > 0 && w64 > it.budget.MaxImagePixels/h64 {
		return nil, fmt.Errorf("native/content: image %dx%d exceeds MaxImagePixels=%d", w64, h64, it.budget.MaxImagePixels)
	}
	w, h := int(w64), int(h64)

	isMask := it.dictBool(d, "ImageMask", "IM")
	interp := it.dictBool(d, "Interpolate", "I")

	// Pre-check Mask / SMask feature gates before decoding pixels
	hasMask := d.Has("Mask")
	hasSMask := d.Has("SMask")
	if isMask || hasMask {
		if err := it.requireFeature(native.FeatureImageMask); err != nil {
			return nil, err
		}
	}
	if hasSMask {
		if err := it.requireFeature(native.FeatureImageSMask); err != nil {
			return nil, err
		}
	}

	payload, codec, codecParms, err := it.file.DecodeImageStream(it.ctx, st, it.profile)
	if err != nil {
		return nil, err
	}
	wasJBIG2 := false
	if codec == "JBIG2Decode" {
		if err := it.requireFeature(native.FeatureJBIG2); err != nil {
			return nil, err
		}
		payload, err = filter.DecodeJBIG2(it.ctx, codecParms.JBIG2Globals, payload, w, h, it.budget.MaxImagePixels, it.file.StreamTracker(it.ctx))
		if err != nil {
			return nil, err
		}
		codec = ""
		wasJBIG2 = true
	}

	// If non-mask uncompressed/Flate/LZW raw image, enforce FeatureImageRaw unless CCITT/DCT/JBIG2/JPX
	if !isMask && codec == "" && !wasJBIG2 && !hasCCITTFilter(d, it) {
		if err := it.requireFeature(native.FeatureImageRaw); err != nil {
			return nil, err
		}
	}

	if isMask {
		dec := it.parseDecodePairs(d, [][2]float64{{0, 1}})
		maskImg, err := unpackStencilMask(id, w, h, interp, payload, dec[0])
		if err != nil {
			return nil, err
		}
		return &displaylist.ImageDraw{
			Image:       maskImg,
			GStateSMask: gs.softMask,
			CTM:         gs.ctm,
			MaskFill: displaylist.Paint{
				Kind:  displaylist.PaintSolid,
				Color: gs.fillColor,
				Alpha: gs.fillAlpha,
			},
			Alpha: gs.fillAlpha,
			Blend: gs.blend,
			AIS:   gs.ais,
		}, nil
	}

	bpc64, okBPC := it.dictInt(d, "BitsPerComponent", "BPC")
	if !okBPC || bpc64 <= 0 {
		if wasJBIG2 {
			bpc64 = 1
		} else {
			bpc64 = 8
		}
	}
	if bpc64 > 16 {
		return nil, fmt.Errorf("native/content: unsupported image BitsPerComponent=%d", bpc64)
	}
	bpc := int(bpc64)

	var jpxDecoded *filter.JPXImage
	if codec == "JPXDecode" {
		if err := it.requireFeature(native.FeatureJPX); err != nil {
			return nil, err
		}
		jpxDecoded, err = filter.DecodeJPX(it.ctx, payload, it.budget.MaxImagePixels, it.file.StreamTracker(it.ctx))
		if err != nil {
			return nil, err
		}
		w, h = jpxDecoded.Width, jpxDecoded.Height
		bpc = 8
	}

	var sp color.Space
	if jpxDecoded != nil && !d.Has("ColorSpace") && !d.Has("CS") {
		switch jpxDecoded.ColorSpace {
		case "DeviceGray":
			sp = color.DeviceGray()
		case "DeviceCMYK":
			sp = color.DeviceCMYK()
		default:
			sp = color.DeviceRGB()
		}
	} else {
		sp, err = it.resolveImageColorSpace(d, resources)
		if err != nil {
			return nil, err
		}
	}
	defaultDec := color.DefaultImageDecode(sp, bpc)
	dec := it.parseDecodePairs(d, defaultDec)

	var colorKey [][2]int
	var explicitMask *displaylist.SampledImage
	if maskVal, ok := d.Get("Mask"); ok {
		mr, err := it.file.Resolve(it.ctx, maskVal)
		if err != nil {
			return nil, err
		}
		switch mv := mr.(type) {
		case cos.Array:
			n := sp.NumComponents()
			if len(mv) >= 2*n {
				colorKey = make([][2]int, n)
				for c := 0; c < n; c++ {
					lo, _ := it.resolveInt(mv[2*c])
					hi, _ := it.resolveInt(mv[2*c+1])
					colorKey[c] = [2]int{int(lo), int(hi)}
				}
			}
		case *cos.Stream:
			mDraw, err := it.buildImageDraw(fmt.Sprintf("mask:%d", mv.ObjID), mv, resources, gs, depth+1)
			if err != nil {
				return nil, err
			}
			if mDraw != nil && mDraw.Image != nil {
				explicitMask = mDraw.Image
			}
		}
	}

	var sampled *displaylist.SampledImage
	switch codec {
	case "":
		sampled, err = decodeRawSampledImage(id, w, h, bpc, interp, payload, sp, dec, colorKey)
		if err != nil {
			return nil, err
		}
	case "DCTDecode", "DCT":
		sampled, err = it.decodeDCTImage(id, w, h, interp, payload, sp, dec, codecParms)
		if err != nil {
			return nil, err
		}
	case "JPXDecode":
		sampled, err = decodeRawSampledImage(id, w, h, 8, interp, jpxDecoded.Pix, sp, dec, colorKey)
		if err != nil {
			return nil, err
		}
		if smInData, ok := d.IntValue("SMaskInData"); ok && smInData > 0 && int64(len(jpxDecoded.Alpha)) == int64(w)*int64(h) {
			if err := it.requireFeature(native.FeatureImageSMask); err != nil {
				return nil, err
			}
			for i, a := range jpxDecoded.Alpha {
				po := i * 4
				if smInData == 2 && a > 0 && a < 255 {
					sampled.Pix[po+0] = uint8(min(255, (int(sampled.Pix[po+0])*255+int(a)/2)/int(a)))
					sampled.Pix[po+1] = uint8(min(255, (int(sampled.Pix[po+1])*255+int(a)/2)/int(a)))
					sampled.Pix[po+2] = uint8(min(255, (int(sampled.Pix[po+2])*255+int(a)/2)/int(a)))
				}
				sampled.Pix[po+3] = a
			}
		}
	default:
		return nil, native.Decline(fmt.Sprintf("image codec %q", codec), native.FeatureUnknownFilter)
	}

	if explicitMask != nil {
		applyExplicitMaskToRGBA(sampled, explicitMask)
	}

	var softMask *displaylist.SampledImage
	if smVal, ok := d.Get("SMask"); ok {
		sr, err := it.file.Resolve(it.ctx, smVal)
		if err != nil {
			return nil, err
		}
		if smSt, ok := sr.(*cos.Stream); ok {
			smImg, matte, err := it.decodeSMaskStream(smSt, depth+1)
			if err != nil {
				return nil, err
			}
			softMask = smImg
			if len(matte) > 0 && softMask != nil {
				matteSRGB := sp.ToSRGB(matte)
				unmatteRGBA(sampled, softMask, matteSRGB)
			}
		}
	}

	return &displaylist.ImageDraw{
		Image:       sampled,
		SoftMask:    softMask,
		GStateSMask: gs.softMask,
		CTM:         gs.ctm,
		Alpha:       gs.fillAlpha,
		Blend:       gs.blend,
		AIS:         gs.ais,
	}, nil
}

func hasCCITTFilter(d cos.Dict, it *interpreter) bool {
	steps, _, err := it.file.ExtractFilterSteps(it.ctx, d)
	if err != nil {
		return false
	}
	for _, s := range steps {
		if s.Name == "CCITTFaxDecode" || s.Name == "CCF" {
			return true
		}
	}
	return false
}

func (it *interpreter) resolveImageColorSpace(d cos.Dict, resources cos.Dict) (color.Space, error) {
	csVal, ok := d.Get("ColorSpace")
	if !ok {
		csVal, ok = d.Get("CS")
	}
	if !ok {
		if err := it.requireFeature(native.FeatureDeviceGray); err != nil {
			return nil, err
		}
		return color.DeviceGray(), nil
	}
	return color.ResolveSpace(it.ctx, it.file, expandInlineCSValue(csVal), resources, it.profile, 0)
}

func expandInlineCSValue(v cos.Value) cos.Value {
	switch x := v.(type) {
	case cos.Name:
		switch string(x) {
		case "G":
			return cos.Name("DeviceGray")
		case "RGB":
			return cos.Name("DeviceRGB")
		case "CMYK":
			return cos.Name("DeviceCMYK")
		case "I":
			return cos.Name("Indexed")
		}
		return x
	case cos.Array:
		if len(x) == 0 {
			return x
		}
		cp := slices.Clone(x)
		cp[0] = expandInlineCSValue(cp[0])
		if len(cp) >= 2 {
			cp[1] = expandInlineCSValue(cp[1])
		}
		return cp
	default:
		return v
	}
}

func unpackStencilMask(id string, w, h int, interp bool, raw []byte, dec [2]float64) (*displaylist.SampledImage, error) {
	if w <= 0 || h <= 0 || int64(w) > int64(math.MaxInt)/int64(h) {
		return nil, fmt.Errorf("native/content: stencil mask %dx%d overflows platform int", w, h)
	}
	rowStride := (int64(w) + 7) / 8
	if int64(h) > int64(math.MaxInt)/max(1, rowStride) {
		return nil, fmt.Errorf("native/content: stencil mask %dx%d row stride overflows platform int", w, h)
	}
	pix := make([]byte, w*h)
	for y := 0; y < h; y++ {
		rowOff := int64(y) * rowStride
		dstOff := y * w
		for x := 0; x < w; x++ {
			byteIdx := rowOff + (int64(x) >> 3)
			bitVal := 1 // Default unpainted if stream truncated
			if byteIdx >= 0 && byteIdx < int64(len(raw)) {
				bitVal = int((raw[int(byteIdx)] >> (7 - (x & 7))) & 1)
			}
			// Interpolate sample in [dec[0], dec[1]]: 0 = paint mask, 1 = transparent
			dVal := dec[0] + float64(bitVal)*(dec[1]-dec[0])
			if dVal < 0.5 {
				pix[dstOff+x] = 255
			} else {
				pix[dstOff+x] = 0
			}
		}
	}
	return &displaylist.SampledImage{
		ID:          id,
		Width:       w,
		Height:      h,
		Pix:         pix,
		Stride:      w,
		Interpolate: interp,
		IsMask:      true,
	}, nil
}

func checkedRawImageLayout(w, h, nComp, bpc int, maxInt int64) (rowBytes int64, pixBytes int, stride int, err error) {
	if w <= 0 || h <= 0 || maxInt <= 0 {
		return 0, 0, 0, fmt.Errorf("native/content: invalid image dimensions %dx%d", w, h)
	}
	bitsPerPixel := int64(nComp) * int64(bpc)
	if bitsPerPixel <= 0 || int64(w) > math.MaxInt64/bitsPerPixel {
		return 0, 0, 0, fmt.Errorf("native/content: image %dx%d (%dx%d-bit) row bits overflow", w, h, nComp, bpc)
	}
	rowBits := int64(w) * bitsPerPixel
	rowBytes = (rowBits + 7) / 8
	if rowBytes > maxInt || int64(h) > maxInt/max(1, rowBytes) {
		return 0, 0, 0, fmt.Errorf("native/content: image %dx%d (%dx%d-bit) byte stride overflows platform int", w, h, nComp, bpc)
	}
	stride64 := int64(w) * 4
	if stride64 > maxInt || int64(h) > maxInt/stride64 {
		return 0, 0, 0, fmt.Errorf("native/content: image %dx%d RGBA buffer overflows platform int", w, h)
	}
	return rowBytes, int(stride64 * int64(h)), int(stride64), nil
}

func readPackedSample(raw []byte, rowStart, bitPos int64, bpc int) int {
	rawLen := int64(len(raw))
	switch bpc {
	case 8:
		bi := rowStart + (bitPos >> 3)
		if bi >= 0 && bi < rawLen {
			return int(raw[int(bi)])
		}
	case 16:
		bi := rowStart + (bitPos >> 3)
		if bi >= 0 && bi+1 < rawLen {
			idx := int(bi)
			return (int(raw[idx]) << 8) | int(raw[idx+1])
		}
	default:
		var s int
		for b := int64(0); b < int64(bpc); b++ {
			bi := rowStart + ((bitPos + b) >> 3)
			shift := 7 - ((bitPos + b) & 7)
			if bi >= 0 && bi < rawLen && ((raw[int(bi)]>>shift)&1) != 0 {
				s = (s << 1) | 1
			} else {
				s <<= 1
			}
		}
		return s
	}
	return 0
}

func decodeRawSampledImage(
	id string,
	w, h, bpc int,
	interp bool,
	raw []byte,
	sp color.Space,
	dec [][2]float64,
	colorKey [][2]int,
) (*displaylist.SampledImage, error) {
	switch bpc {
	case 1, 2, 4, 8, 16:
	default:
		return nil, fmt.Errorf("native/content: unsupported image BitsPerComponent=%d", bpc)
	}
	nComp := sp.NumComponents()
	if nComp <= 0 || nComp > 32 {
		return nil, fmt.Errorf("native/content: invalid colour space component count %d", nComp)
	}
	rowBytes, pixBytes, stride, err := checkedRawImageLayout(w, h, nComp, bpc, int64(math.MaxInt))
	if err != nil {
		return nil, err
	}
	maxSample := float64((int(1) << bpc) - 1)

	pix := make([]byte, pixBytes)
	comps := make([]float32, nComp)
	rawSamples := make([]int, nComp)
	rawLen := int64(len(raw))

	// Fast path for 8-bpc DeviceRGB and DeviceGray with default [0,1] decode and no colour key
	if bpc == 8 && len(colorKey) == 0 && isUnitDecode(dec, nComp) {
		if sp.Name() == "DeviceRGB" && nComp == 3 {
			for y := 0; y < h; y++ {
				ro := int64(y) * rowBytes
				do := y * stride
				for x := 0; x < w; x++ {
					si := ro + int64(x)*3
					di := do + x*4
					if si >= 0 && si+2 < rawLen {
						idx := int(si)
						pix[di+0] = raw[idx+0]
						pix[di+1] = raw[idx+1]
						pix[di+2] = raw[idx+2]
					}
					pix[di+3] = 255
				}
			}
			return &displaylist.SampledImage{ID: id, Width: w, Height: h, Pix: pix, Stride: stride, Interpolate: interp}, nil
		}
		if sp.Name() == "DeviceGray" && nComp == 1 {
			for y := 0; y < h; y++ {
				ro := int64(y) * rowBytes
				do := y * stride
				for x := 0; x < w; x++ {
					si := ro + int64(x)
					di := do + x*4
					var g byte
					if si >= 0 && si < rawLen {
						g = raw[int(si)]
					}
					pix[di+0] = g
					pix[di+1] = g
					pix[di+2] = g
					pix[di+3] = 255
				}
			}
			return &displaylist.SampledImage{ID: id, Width: w, Height: h, Pix: pix, Stride: stride, Interpolate: interp}, nil
		}
	}

	for y := 0; y < h; y++ {
		rowStart := int64(y) * rowBytes
		var bitPos int64
		for x := 0; x < w; x++ {
			for c := 0; c < nComp; c++ {
				s := readPackedSample(raw, rowStart, bitPos, bpc)
				bitPos += int64(bpc)
				rawSamples[c] = s
				d0, d1 := 0.0, 1.0
				if c < len(dec) {
					d0, d1 = dec[c][0], dec[c][1]
				}
				comps[c] = float32(d0 + (float64(s)/maxSample)*(d1-d0))
			}

			alpha := byte(255)
			if len(colorKey) == nComp {
				matched := true
				for c := 0; c < nComp; c++ {
					if rawSamples[c] < colorKey[c][0] || rawSamples[c] > colorKey[c][1] {
						matched = false
						break
					}
				}
				if matched {
					alpha = 0
				}
			}

			col := sp.ToSRGB(comps)
			di := y*stride + x*4
			pix[di+0] = byte(color.Clamp01(col.R)*255 + 0.5)
			pix[di+1] = byte(color.Clamp01(col.G)*255 + 0.5)
			pix[di+2] = byte(color.Clamp01(col.B)*255 + 0.5)
			pix[di+3] = alpha
		}
	}

	return &displaylist.SampledImage{
		ID:          id,
		Width:       w,
		Height:      h,
		Pix:         pix,
		Stride:      stride,
		Interpolate: interp,
	}, nil
}

func isUnitDecode(dec [][2]float64, n int) bool {
	if len(dec) < n {
		return false
	}
	for i := 0; i < n; i++ {
		if dec[i][0] != 0 || dec[i][1] != 1 {
			return false
		}
	}
	return true
}

func (it *interpreter) decodeDCTImage(
	id string,
	wantW, wantH int,
	interp bool,
	jpegBytes []byte,
	sp color.Space,
	dec [][2]float64,
	dctParms filter.Params,
) (*displaylist.SampledImage, error) {
	cfg, err := jpeg.DecodeConfig(bytes.NewReader(jpegBytes))
	if err != nil {
		return nil, fmt.Errorf("native/content DCTDecode config: %w", err)
	}
	if cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width > 1<<24 || cfg.Height > 1<<24 {
		return nil, fmt.Errorf("native/content: invalid DCT image dimensions %dx%d", cfg.Width, cfg.Height)
	}
	if it.budget.MaxImagePixels > 0 && int64(cfg.Width) > it.budget.MaxImagePixels/int64(cfg.Height) {
		return nil, fmt.Errorf("native/content: DCT image %dx%d exceeds MaxImagePixels", cfg.Width, cfg.Height)
	}

	img, err := jpeg.Decode(bytes.NewReader(jpegBytes))
	if err != nil {
		return nil, fmt.Errorf("native/content DCTDecode: %w", err)
	}

	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	if w <= 0 || h <= 0 {
		w, h = wantW, wantH
	}
	if w <= 0 || h <= 0 || int64(w) > int64(math.MaxInt)/4 || int64(h) > int64(math.MaxInt)/(int64(w)*4) {
		return nil, fmt.Errorf("native/content: DCT image %dx%d RGBA buffer overflows platform int", w, h)
	}
	nComp := sp.NumComponents()
	pix := make([]byte, w*h*4)
	comps := make([]float32, max(4, nComp))

	switch src := img.(type) {
	case *image.CMYK:
		if err := it.requireFeature(native.FeatureDCTCMYK); err != nil {
			return nil, err
		}
		// Go's stdlib image/jpeg always inverts 4-channel CMYK/YCCK (`255 - v`) for
		// standalone JPEG viewers, whereas PDF's DCTDecode + PDFium pass libjpeg's
		// raw JCS_CMYK samples directly into the image's /Decode array (where Adobe
		// CMYK/YCCK PDFs specify `/Decode [1 0 1 0 1 0 1 0]`). Undo Go's inversion
		// so /Decode applies once rather than twice.
		for y := 0; y < h; y++ {
			for x := 0; x < w; x++ {
				off := (b.Min.Y+y-src.Rect.Min.Y)*src.Stride + (b.Min.X+x-src.Rect.Min.X)*4
				c := 255 - src.Pix[off+0]
				m := 255 - src.Pix[off+1]
				yv := 255 - src.Pix[off+2]
				k := 255 - src.Pix[off+3]
				raw4 := [4]byte{c, m, yv, k}
				for ch := 0; ch < min(4, nComp); ch++ {
					d0, d1 := 0.0, 1.0
					if ch < len(dec) {
						d0, d1 = dec[ch][0], dec[ch][1]
					}
					comps[ch] = float32(d0 + (float64(raw4[ch])/255.0)*(d1-d0))
				}
				col := sp.ToSRGB(comps[:nComp])
				di := (y*w + x) * 4
				pix[di+0] = byte(color.Clamp01(col.R)*255 + 0.5)
				pix[di+1] = byte(color.Clamp01(col.G)*255 + 0.5)
				pix[di+2] = byte(color.Clamp01(col.B)*255 + 0.5)
				pix[di+3] = 255
			}
		}

	case *image.YCbCr:
		// For CIE Lab colour space or explicit /ColorTransform 0, PDF omits YCbCr->RGB;
		// the 3 JPEG planes hold raw L*, a*, b* (or raw RGB) 8-bit samples directly!
		noColorTransform := sp.Name() == "Lab" || (dctParms.HasColorTransform && dctParms.ColorTransform == 0)
		for y := 0; y < h; y++ {
			for x := 0; x < w; x++ {
				yi := src.YOffset(b.Min.X+x, b.Min.Y+y)
				ySample := src.Y[yi]
				cbSample, crSample := sampleYCbCrChroma(src, b.Min.X+x, b.Min.Y+y)
				var c0, c1, c2 byte
				if noColorTransform {
					c0, c1, c2 = ySample, cbSample, crSample
				} else {
					c0, c1, c2 = stdcolor.YCbCrToRGB(ySample, cbSample, crSample)
				}
				if sp.Name() == "DeviceRGB" && isUnitDecode(dec, 3) {
					di := (y*w + x) * 4
					pix[di+0], pix[di+1], pix[di+2], pix[di+3] = c0, c1, c2, 255
					continue
				}
				raw3 := [3]byte{c0, c1, c2}
				for ch := 0; ch < min(3, nComp); ch++ {
					d0, d1 := 0.0, 1.0
					if ch < len(dec) {
						d0, d1 = dec[ch][0], dec[ch][1]
					}
					comps[ch] = float32(d0 + (float64(raw3[ch])/255.0)*(d1-d0))
				}
				col := sp.ToSRGB(comps[:nComp])
				di := (y*w + x) * 4
				pix[di+0] = byte(color.Clamp01(col.R)*255 + 0.5)
				pix[di+1] = byte(color.Clamp01(col.G)*255 + 0.5)
				pix[di+2] = byte(color.Clamp01(col.B)*255 + 0.5)
				pix[di+3] = 255
			}
		}

	case *image.Gray:
		for y := 0; y < h; y++ {
			for x := 0; x < w; x++ {
				gv := src.GrayAt(b.Min.X+x, b.Min.Y+y).Y
				d0, d1 := 0.0, 1.0
				if len(dec) >= 1 {
					d0, d1 = dec[0][0], dec[0][1]
				}
				comps[0] = float32(d0 + (float64(gv)/255.0)*(d1-d0))
				col := sp.ToSRGB(comps[:nComp])
				di := (y*w + x) * 4
				pix[di+0] = byte(color.Clamp01(col.R)*255 + 0.5)
				pix[di+1] = byte(color.Clamp01(col.G)*255 + 0.5)
				pix[di+2] = byte(color.Clamp01(col.B)*255 + 0.5)
				pix[di+3] = 255
			}
		}

	default:
		for y := 0; y < h; y++ {
			for x := 0; x < w; x++ {
				r16, g16, b16, _ := img.At(b.Min.X+x, b.Min.Y+y).RGBA()
				raw3 := [3]float64{float64(r16) / 65535.0, float64(g16) / 65535.0, float64(b16) / 65535.0}
				for ch := 0; ch < min(3, nComp); ch++ {
					d0, d1 := 0.0, 1.0
					if ch < len(dec) {
						d0, d1 = dec[ch][0], dec[ch][1]
					}
					comps[ch] = float32(d0 + raw3[ch]*(d1-d0))
				}
				col := sp.ToSRGB(comps[:nComp])
				di := (y*w + x) * 4
				pix[di+0] = byte(color.Clamp01(col.R)*255 + 0.5)
				pix[di+1] = byte(color.Clamp01(col.G)*255 + 0.5)
				pix[di+2] = byte(color.Clamp01(col.B)*255 + 0.5)
				pix[di+3] = 255
			}
		}
	}

	return &displaylist.SampledImage{
		ID:          id,
		Width:       w,
		Height:      h,
		Pix:         pix,
		Stride:      w * 4,
		Interpolate: interp,
	}, nil
}

func sampleYCbCrChroma(src *image.YCbCr, px, py int) (cb, cr byte) {
	rx := px - src.Rect.Min.X
	ry := py - src.Rect.Min.Y
	w := src.Rect.Dx()
	h := src.Rect.Dy()

	var divX, divY int
	switch src.SubsampleRatio {
	case image.YCbCrSubsampleRatio420:
		divX, divY = 2, 2
	case image.YCbCrSubsampleRatio422:
		divX, divY = 2, 1
	case image.YCbCrSubsampleRatio440:
		divX, divY = 1, 2
	default:
		ci := src.COffset(px, py)
		return src.Cb[ci], src.Cr[ci]
	}

	cw := (w + divX - 1) / divX
	ch := (h + divY - 1) / divY
	if cw <= 0 || ch <= 0 {
		ci := src.COffset(px, py)
		return src.Cb[ci], src.Cr[ci]
	}

	var fcx, fcy float64
	if divX == 2 {
		fcx = 0.5*float64(rx) - 0.25
	} else {
		fcx = float64(rx)
	}
	if divY == 2 {
		fcy = 0.5*float64(ry) - 0.25
	} else {
		fcy = float64(ry)
	}

	cx0 := max(0, min(cw-1, int(math.Floor(fcx))))
	cy0 := max(0, min(ch-1, int(math.Floor(fcy))))
	cx1 := min(cw-1, cx0+1)
	cy1 := min(ch-1, cy0+1)
	wx := max(0, min(1, fcx-float64(cx0)))
	wy := max(0, min(1, fcy-float64(cy0)))

	o00 := cy0*src.CStride + cx0
	o10 := cy0*src.CStride + cx1
	o01 := cy1*src.CStride + cx0
	o11 := cy1*src.CStride + cx1

	bilerp := func(plane []byte) byte {
		top := float64(plane[o00])*(1-wx) + float64(plane[o10])*wx
		bot := float64(plane[o01])*(1-wx) + float64(plane[o11])*wx
		return byte(math.Round(top*(1-wy) + bot*wy))
	}
	return bilerp(src.Cb), bilerp(src.Cr)
}

func hasAdobeAPP14(jpegBytes []byte) bool {
	i := 2
	for i+4 < len(jpegBytes) {
		if jpegBytes[i] != 0xFF {
			i++
			continue
		}
		for i < len(jpegBytes) && jpegBytes[i] == 0xFF {
			i++
		}
		if i >= len(jpegBytes) {
			break
		}
		marker := jpegBytes[i]
		i++
		if marker == 0xDA || marker == 0xD9 { // SOS or EOI
			break
		}
		if marker == 0x00 || (marker >= 0xD0 && marker <= 0xD8) {
			continue
		}
		if i+2 > len(jpegBytes) {
			break
		}
		segLen := (int(jpegBytes[i]) << 8) | int(jpegBytes[i+1])
		if segLen < 2 || i+segLen > len(jpegBytes) {
			break
		}
		if marker == 0xEE && segLen >= 14 && string(jpegBytes[i+2:i+7]) == "Adobe" {
			return true
		}
		i += segLen
	}
	return false
}

func (it *interpreter) decodeSMaskStream(smSt *cos.Stream, depth int) (*displaylist.SampledImage, []float32, error) {
	if depth > it.budget.MaxDepth {
		return nil, nil, errors.New("native/content: /SMask nesting depth exceeded")
	}
	d := smSt.Dict
	w64, okW := it.dictInt(d, "Width", "W")
	h64, okH := it.dictInt(d, "Height", "H")
	if !okW || !okH || w64 <= 0 || h64 <= 0 || w64 > 1<<24 || h64 > 1<<24 {
		return nil, nil, errors.New("native/content: /SMask missing dimensions")
	}
	if it.budget.MaxImagePixels > 0 && w64 > it.budget.MaxImagePixels/h64 {
		return nil, nil, errors.New("native/content: /SMask exceeds MaxImagePixels")
	}
	w, h := int(w64), int(h64)
	bpc64, okBPC := it.dictInt(d, "BitsPerComponent", "BPC")
	if !okBPC || bpc64 <= 0 {
		bpc64 = 8
	}
	if bpc64 > 16 {
		return nil, nil, fmt.Errorf("native/content: unsupported /SMask BitsPerComponent=%d", bpc64)
	}
	interp := it.dictBool(d, "Interpolate", "I")

	payload, codec, codecParms, err := it.file.DecodeImageStream(it.ctx, smSt, it.profile)
	if err != nil {
		return nil, nil, err
	}
	dec := it.parseDecodePairs(d, [][2]float64{{0, 1}})

	var rgbaImg *displaylist.SampledImage
	if codec == "DCTDecode" || codec == "DCT" {
		rgbaImg, err = it.decodeDCTImage(fmt.Sprintf("smask:%d", smSt.ObjID), w, h, interp, payload, color.DeviceGray(), dec, codecParms)
	} else {
		rgbaImg, err = decodeRawSampledImage(fmt.Sprintf("smask:%d", smSt.ObjID), w, h, int(bpc64), interp, payload, color.DeviceGray(), dec, nil)
	}
	if err != nil {
		return nil, nil, err
	}
	if int64(w) > int64(math.MaxInt)/int64(h) {
		return nil, nil, fmt.Errorf("native/content: /SMask %dx%d buffer overflows platform int", w, h)
	}

	alphaPix := make([]byte, w*h)
	for i := 0; i < w*h; i++ {
		alphaPix[i] = rgbaImg.Pix[i*4]
	}

	var matte []float32
	if mVal, ok := d.Get("Matte"); ok {
		if mr, err := it.file.Resolve(it.ctx, mVal); err == nil {
			if arr, ok := mr.(cos.Array); ok {
				for _, elem := range arr {
					if fv, ok := it.resolveFloat(elem); ok {
						matte = append(matte, float32(fv))
					}
				}
			}
		}
	}

	return &displaylist.SampledImage{
		ID:          rgbaImg.ID,
		Width:       w,
		Height:      h,
		Pix:         alphaPix,
		Stride:      w,
		Interpolate: interp,
		IsMask:      true,
	}, matte, nil
}

func applyExplicitMaskToRGBA(img, mask *displaylist.SampledImage) {
	if img == nil || mask == nil || img.Width <= 0 || img.Height <= 0 || mask.Width <= 0 || mask.Height <= 0 {
		return
	}
	for y := 0; y < img.Height; y++ {
		my := (y * mask.Height) / img.Height
		for x := 0; x < img.Width; x++ {
			mx := (x * mask.Width) / img.Width
			ma := mask.Pix[my*mask.Stride+mx]
			di := (y*img.Width + x) * 4
			img.Pix[di+3] = uint8((uint32(img.Pix[di+3])*uint32(ma) + 127) / 255)
		}
	}
}

func unmatteRGBA(img, smask *displaylist.SampledImage, matte displaylist.Color) {
	if img == nil || smask == nil || img.Width != smask.Width || img.Height != smask.Height {
		return
	}
	mr, mg, mb := float64(matte.R)*255.0, float64(matte.G)*255.0, float64(matte.B)*255.0
	for i := 0; i < img.Width*img.Height; i++ {
		a := float64(smask.Pix[i]) / 255.0
		if a <= 1.0/255.0 {
			continue
		}
		po := i * 4
		un := func(c float64, m float64) byte {
			v := (c-m)/a + m
			return byte(math.Max(0, math.Min(255, math.Round(v))))
		}
		img.Pix[po+0] = un(float64(img.Pix[po+0]), mr)
		img.Pix[po+1] = un(float64(img.Pix[po+1]), mg)
		img.Pix[po+2] = un(float64(img.Pix[po+2]), mb)
	}
}

// --- Inline Image Parser (BI ... ID <data> EI, ISO 32000-2 §8.9.7) ---

var inlineKeyAbbrev = map[string]string{
	"BPC": "BitsPerComponent",
	"CS":  "ColorSpace",
	"D":   "Decode",
	"DP":  "DecodeParms",
	"F":   "Filter",
	"H":   "Height",
	"IM":  "ImageMask",
	"I":   "Interpolate",
	"W":   "Width",
}

func (it *interpreter) parseAndEmitInlineImage(
	lex *cos.Lexer,
	streamBytes []byte,
	resources cos.Dict,
	gs graphicsState,
	span displaylist.SourceSpan,
) (*displaylist.Item, error) {
	if !it.metadataOnly {
		if err := it.requireFeature(native.FeatureInlineImage); err != nil {
			return nil, err
		}
	}

	var entries []cos.DictEntry
	for {
		kt, err := lex.Next()
		if err != nil {
			return nil, err
		}
		if kt.Kind == cos.TokEOF {
			return nil, errors.New("native/content: unterminated BI inline image header")
		}
		if kt.Kind == cos.TokKeyword && kt.Str == "ID" {
			break
		}
		if kt.Kind != cos.TokName {
			continue
		}
		key := kt.Str
		if full, ok := inlineKeyAbbrev[key]; ok {
			key = full
		}
		val, err := parseInlineValue(lex, 0)
		if err != nil {
			return nil, err
		}
		entries = append(entries, cos.DictEntry{Key: cos.Name(key), Val: val})
	}
	imgDict := cos.Dict{Entries: entries}

	// Per ISO 32000-2 §8.9.7, a single white-space byte follows `ID` before binary data.
	dataStart := lex.Pos()
	if dataStart < len(streamBytes) && isInlineSpace(streamBytes[dataStart]) {
		if streamBytes[dataStart] == '\r' && dataStart+1 < len(streamBytes) && streamBytes[dataStart+1] == '\n' {
			dataStart += 2
		} else {
			dataStart++
		}
	}

	rawPayload, endAfterEI, err := locateInlineImageEnd(streamBytes, dataStart, imgDict, it, resources)
	if err != nil {
		return nil, err
	}
	lex.SetPos(endAfterEI)
	if it.metadataOnly {
		if it.streamMetadata {
			if it.ocHiddenDepth == 0 && (!it.hasMaxFormDepth || it.curDepth <= it.maxFormDepth) && (it.maxMetadataImages <= 0 || it.metadataImages < it.maxMetadataImages) {
				it.metadataImages++
			}
			return nil, nil
		}
		return &displaylist.Item{
			Kind:   displaylist.ItemImage,
			Source: span,
		}, nil
	}

	st := &cos.Stream{
		ObjID: 0,
		Dict:  imgDict,
		Raw:   rawPayload,
	}
	drawOp, err := it.buildImageDraw(fmt.Sprintf("inline:%d+%d", span.StreamObj, span.ByteOffset), st, resources, gs, it.curDepth+1)
	if err != nil {
		return nil, err
	}
	if drawOp == nil {
		return nil, nil
	}
	return &displaylist.Item{
		Kind:   displaylist.ItemImage,
		Source: span,
		Image:  drawOp,
	}, nil
}

func parseInlineValue(lex *cos.Lexer, depth int) (cos.Value, error) {
	if depth > 8 {
		return nil, errors.New("native/content: inline image value nesting exceeded")
	}
	tok, err := lex.Next()
	if err != nil {
		return nil, err
	}
	switch tok.Kind {
	case cos.TokInt:
		return cos.Int(tok.Int), nil
	case cos.TokReal:
		return cos.Real(tok.Real), nil
	case cos.TokName:
		return cos.Name(tok.Str), nil
	case cos.TokLiteralString, cos.TokHexString:
		return cos.String{Raw: tok.Bytes, Hex: tok.Kind == cos.TokHexString}, nil
	case cos.TokKeyword:
		switch tok.Str {
		case "true":
			return cos.Bool(true), nil
		case "false":
			return cos.Bool(false), nil
		default:
			return cos.Null{}, nil
		}
	case cos.TokArrayStart:
		var arr cos.Array
		for {
			pk, err := peekToken(lex)
			if err != nil {
				return nil, err
			}
			if pk.Kind == cos.TokArrayEnd || pk.Kind == cos.TokEOF {
				_, _ = lex.Next()
				return arr, nil
			}
			elem, err := parseInlineValue(lex, depth+1)
			if err != nil {
				return nil, err
			}
			arr = append(arr, elem)
		}
	case cos.TokDictStart:
		var entries []cos.DictEntry
		for {
			kt, err := lex.Next()
			if err != nil {
				return nil, err
			}
			if kt.Kind == cos.TokDictEnd || kt.Kind == cos.TokEOF {
				return cos.Dict{Entries: entries}, nil
			}
			if kt.Kind != cos.TokName {
				continue
			}
			v, err := parseInlineValue(lex, depth+1)
			if err != nil {
				return nil, err
			}
			entries = append(entries, cos.DictEntry{Key: cos.Name(kt.Str), Val: v})
		}
	default:
		return cos.Null{}, nil
	}
}

func peekToken(lex *cos.Lexer) (cos.Token, error) {
	saved := lex.Pos()
	t, err := lex.Next()
	lex.SetPos(saved)
	return t, err
}

func locateInlineImageEnd(stream []byte, start int, d cos.Dict, it *interpreter, resources cos.Dict) ([]byte, int, error) {
	if start > len(stream) {
		return nil, len(stream), errors.New("native/content: truncated inline image")
	}
	steps, _, _ := it.file.ExtractInlineImageFilterSteps(it.ctx, d)
	minBytes := 0
	if len(steps) == 0 {
		w, _ := d.IntValue("Width")
		h, _ := d.IntValue("Height")
		bpc, ok := d.IntValue("BitsPerComponent")
		if !ok || bpc <= 0 {
			bpc = 8
		}
		if im, ok := d.BoolValue("ImageMask"); ok && im {
			bpc = 1
		}
		nComp := 1
		if !(func() bool { b, _ := d.BoolValue("ImageMask"); return b }()) {
			if sp, err := it.resolveImageColorSpace(d, resources); err == nil {
				nComp = sp.NumComponents()
			}
		}
		if w > 0 && h > 0 && w <= 1<<16 && h <= 1<<16 && bpc <= 16 && nComp > 0 && nComp <= 32 {
			rowBytes := (int(w)*nComp*int(bpc) + 7) / 8
			if int64(h)*int64(rowBytes) <= int64(len(stream)-start) {
				minBytes = int(h) * rowBytes
			}
		}
	}

	searchFrom := start + minBytes
	if searchFrom < start {
		searchFrom = start
	}

	for i := searchFrom; i+1 < len(stream); i++ {
		if stream[i] != 'E' || stream[i+1] != 'I' {
			continue
		}
		// Must be preceded by whitespace (or start of data when minBytes > 0 and exact fit)
		prevOK := i == start || isInlineSpace(stream[i-1]) || stream[i-1] == '>'
		nextOK := i+2 == len(stream) || isInlineSpace(stream[i+2]) || stream[i+2] == '/' || stream[i+2] == '[' || stream[i+2] == '<'
		if !prevOK || !nextOK {
			continue
		}
		endPayload := i
		if endPayload > start && isInlineSpace(stream[endPayload-1]) && endPayload-1 >= start+minBytes {
			endPayload--
			if endPayload > start && stream[endPayload-1] == '\r' && stream[endPayload] == '\n' && endPayload-1 >= start+minBytes {
				endPayload--
			}
		}
		return stream[start:endPayload], i + 2, nil
	}
	return nil, len(stream), errors.New("native/content: missing EI after inline image")
}

func isInlineSpace(b byte) bool {
	return b == 0 || b == '\t' || b == '\n' || b == '\f' || b == '\r' || b == ' '
}

func (it *interpreter) dictInt(d cos.Dict, keys ...string) (int64, bool) {
	for _, k := range keys {
		if v, ok := d.Get(k); ok {
			if iv, ok := it.resolveInt(v); ok {
				return iv, true
			}
		}
	}
	return 0, false
}

func (it *interpreter) dictBool(d cos.Dict, keys ...string) bool {
	for _, k := range keys {
		if v, ok := d.Get(k); ok {
			if rv, err := it.file.Resolve(it.ctx, v); err == nil {
				if bv, ok := rv.(cos.Bool); ok {
					return bool(bv)
				}
			}
		}
	}
	return false
}

func (it *interpreter) parseDecodePairs(d cos.Dict, def [][2]float64) [][2]float64 {
	v, ok := d.Get("Decode")
	if !ok {
		v, ok = d.Get("D")
	}
	if !ok {
		return def
	}
	rv, err := it.file.Resolve(it.ctx, v)
	if err != nil {
		return def
	}
	arr, ok := rv.(cos.Array)
	if !ok || len(arr) < 2*len(def) {
		return def
	}
	out := make([][2]float64, len(def))
	for i := range out {
		a, ok1 := it.resolveFloat(arr[2*i])
		b, ok2 := it.resolveFloat(arr[2*i+1])
		if !ok1 || !ok2 {
			return def
		}
		out[i] = [2]float64{a, b}
	}
	return out
}
