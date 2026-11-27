// Copyright (c) 2026 Neomantra Corp
// SPDX-License-Identifier: MIT

// Package native provides the shared feature registry, security/resource
// profile, and decline error types for ntpdf's pure-Go PDF renderer.
package native

import (
	"slices"
	"sync"
)

// Feature names a PDF syntax, filter, encryption, graphics, text, colour,
// shading, transparency, or interactive capability.
//
// The same canonical string is used in conformance/corpus.toml tags,
// native/inventory reports, Profile gates, and DeclinedError reasons.
type Feature string

const (
	// Stage 1: Syntax, lossless filters, standard encryption, document structure.
	FeatureXRefTable         Feature = "xref-table"
	FeatureXRefStream        Feature = "xref-stream"
	FeatureObjStm            Feature = "objstm"
	FeatureIncrementalUpdate Feature = "incremental-update"
	FeatureFlate             Feature = "flate"
	FeatureLZW               Feature = "lzw"
	FeatureASCII85           Feature = "ascii85"
	FeatureASCIIHex          Feature = "asciihex"
	FeatureRunLength         Feature = "runlength"
	FeaturePredictorTIFF     Feature = "predictor-tiff"
	FeaturePredictorPNG      Feature = "predictor-png"
	FeatureEncrypted         Feature = "encrypted"
	FeatureCryptRC4          Feature = "crypt-rc4"
	FeatureCryptAES128       Feature = "crypt-aes128"
	FeatureCryptAES256       Feature = "crypt-aes256"
	FeatureEncryptedPassword Feature = "encrypted-password"
	FeatureCryptPubKey       Feature = "crypt-pubkey"
	FeatureOutlines          Feature = "outlines"
	FeatureLinks             Feature = "links"

	// Stage 2: Vector graphics, device colour, clipping, Form XObjects.
	FeaturePathFill     Feature = "path-fill"
	FeaturePathEvenOdd  Feature = "path-evenodd"
	FeaturePathStroke   Feature = "path-stroke"
	FeatureDash         Feature = "dash"
	FeatureClip         Feature = "clip"
	FeatureDeviceGray   Feature = "device-gray"
	FeatureDeviceRGB    Feature = "device-rgb"
	FeatureDeviceCMYK   Feature = "device-cmyk"
	FeatureFormXObject  Feature = "form-xobject"
	FeatureExtGState    Feature = "extgstate"

	// Stage 3: Text & fonts.
	FeatureText         Feature = "text"
	FeatureTextClip     Feature = "text-clip"
	FeatureTrueType     Feature = "truetype"
	FeatureCFF          Feature = "cff"
	FeatureType1        Feature = "type1"
	FeatureStandard14   Feature = "standard14"
	FeatureCID          Feature = "cid"
	FeatureCMap         Feature = "cmap"
	FeatureType3        Feature = "type3"
	FeatureToUnicode    Feature = "tounicode"

	// Stage 4: Images, functions, and CIE / special colour spaces.
	FeatureImageRaw     Feature = "image-raw"
	FeatureDCT          Feature = "dct"
	FeatureDCTCMYK      Feature = "dct-cmyk"
	FeatureCCITT        Feature = "ccitt"
	FeatureInlineImage  Feature = "inline-image"
	FeatureImageMask    Feature = "image-mask"
	FeatureImageSMask   Feature = "image-smask"
	FeatureCalGray      Feature = "calgray"
	FeatureCalRGB       Feature = "calrgb"
	FeatureLab          Feature = "lab"
	FeatureICC          Feature = "icc"
	FeatureIndexed      Feature = "indexed"
	FeatureSeparation   Feature = "separation"
	FeatureDeviceN      Feature = "devicen"
	FeatureFunc0        Feature = "func-0"
	FeatureFunc2        Feature = "func-2"
	FeatureFunc3        Feature = "func-3"
	FeatureFunc4        Feature = "func-4"

	// Stage 5: Patterns and shadings.
	FeatureTilingPattern Feature = "tiling-pattern"
	FeatureShading1      Feature = "shading-1"
	FeatureShading2      Feature = "shading-2"
	FeatureShading3      Feature = "shading-3"
	FeatureShading4      Feature = "shading-4"
	FeatureShading5      Feature = "shading-5"
	FeatureShading6      Feature = "shading-6"
	FeatureShading7      Feature = "shading-7"

	// Stage 6: Transparency imaging model.
	FeatureTransparency      Feature = "transparency"
	FeatureBlendMode         Feature = "blend-mode"
	FeatureTransparencyGroup Feature = "transparency-group"
	FeatureKnockoutGroup     Feature = "knockout-group"
	FeatureSoftMask          Feature = "soft-mask"

	// Stage 7: Repair mode, annotation/AcroForm appearances, JBIG2, JPEG 2000.
	FeatureBrokenXRef      Feature = "broken-xref"
	FeatureRepair          Feature = "repair"
	FeatureAnnotAppearance Feature = "annot-appearance"
	FeatureAcroForm        Feature = "acroform"
	FeatureJBIG2           Feature = "jbig2"
	FeatureJPX             Feature = "jpx"

	// Permanently out-of-scope / declined by design (Stage 0).
	FeatureJavaScript      Feature = "javascript"
	FeatureXFA             Feature = "xfa"
	FeatureMultimedia      Feature = "multimedia"
	FeatureAnnot3D         Feature = "annot-3d"
	FeatureLaunchAction    Feature = "launch-action"
	FeatureOptionalContent Feature = "optional-content"

	// Fallback sentinel when an unrecognised filter, operator, or stub is met.
	FeatureUnknownOperator Feature = "unknown-operator"
	FeatureUnknownFilter   Feature = "unknown-filter"
)

// Status indicates whether the native renderer implements a feature.
type Status string

const (
	// StatusSupported means the native renderer implements this feature and passes
	// its conformance fixtures without introducing DIFFs.
	StatusSupported Status = "supported"

	// StatusDeclined means the native renderer does not yet implement this feature
	// and explicitly declines any page/document that requires it.
	StatusDeclined Status = "declined"

	// StatusPermanentlyDeclined means the feature is out of scope by security or
	// product design (e.g. JavaScript, XFA, Launch actions, 3D, multimedia) and
	// will never be enabled in the native renderer.
	StatusPermanentlyDeclined Status = "permanently-declined"
)

// Gate names the coarse capability gate on Profile that controls a family of
// features (in addition to per-feature overrides).
type Gate string

const (
	GateCore         Gate = "core"          // Core PDF syntax, page tree, lossless Flate/ASCII filters
	GateLegacyFilter Gate = "legacy-filter" // LZW, RunLength, TIFF predictors
	GateEncryption   Gate = "encryption"    // Standard Security Handler (RC4, AES-128, AES-256)
	GateNavigation   Gate = "navigation"    // Outlines and Link annotations
	GateVector       Gate = "vector"        // Paths, strokes, dashes, clips, Form XObjects, device colour
	GateText         Gate = "text"          // Text operators, fonts, CMaps, ToUnicode
	GateImages       Gate = "images"        // Sampled images, DCT, CCITT, masks
	GateColor        Gate = "color"         // CIE, ICC, Indexed, Separation, DeviceN, PDF functions
	GateShading      Gate = "shading"       // Tiling patterns and Shadings 1-7
	GateTransparency Gate = "transparency"  // Alpha, blend modes, transparency groups, soft masks
	GateAnnotations  Gate = "annotations"   // Annotation appearance streams and AcroForm appearances
	GateHeavyCodec   Gate = "heavy-codec"   // JBIG2 and JPEG 2000 (JPXDecode)
	GateRepair       Gate = "repair"        // Malformed xref / stream length reconstruction
	GateForbidden    Gate = "forbidden"     // Permanently declined active/unsafe content
)

// FeatureInfo describes a single entry in the native renderer's feature registry.
type FeatureInfo struct {
	Feature     Feature `json:"feature"`
	Stage       int     `json:"stage"`
	Clause      string  `json:"clause"`
	Gate        Gate    `json:"gate"`
	Status      Status  `json:"status"`
	AffectPage  bool    `json:"affect_page"` // True when presence on a page requires renderer support to draw pixels accurately
	Description string  `json:"description"`
}

var (
	registryMu sync.RWMutex
	// Day-one initial registry: every feature starts StatusDeclined (or
	// StatusPermanentlyDeclined) until its stage is implemented and verified.
	featureList = []FeatureInfo{
		// Stage 1
		{FeatureXRefTable, 1, "ISO 32000-2 §7.5.4", GateCore, StatusSupported, false, "Classic cross-reference table"},
		{FeatureXRefStream, 1, "ISO 32000-2 §7.5.8", GateCore, StatusSupported, false, "PDF 1.5+ cross-reference stream"},
		{FeatureObjStm, 1, "ISO 32000-2 §7.5.7", GateCore, StatusSupported, false, "Compressed object stream (/Type /ObjStm)"},
		{FeatureIncrementalUpdate, 1, "ISO 32000-2 §7.5.6", GateCore, StatusSupported, false, "Incremental updates (/Prev xref chain)"},
		{FeatureFlate, 1, "ISO 32000-2 §7.4.5", GateCore, StatusSupported, false, "FlateDecode (zlib/deflate) stream filter"},
		{FeatureLZW, 1, "ISO 32000-2 §7.4.5", GateLegacyFilter, StatusSupported, false, "LZWDecode stream filter"},
		{FeatureASCII85, 1, "ISO 32000-2 §7.4.4", GateCore, StatusSupported, false, "ASCII85Decode stream filter"},
		{FeatureASCIIHex, 1, "ISO 32000-2 §7.4.3", GateCore, StatusSupported, false, "ASCIIHexDecode stream filter"},
		{FeatureRunLength, 1, "ISO 32000-2 §7.4.6", GateLegacyFilter, StatusSupported, false, "RunLengthDecode stream filter"},
		{FeaturePredictorTIFF, 1, "ISO 32000-2 §7.4.5.4", GateLegacyFilter, StatusSupported, false, "TIFF Predictor 2 horizontal differencing"},
		{FeaturePredictorPNG, 1, "ISO 32000-2 §7.4.5.4", GateCore, StatusSupported, false, "PNG Predictors 10-15"},
		{FeatureEncrypted, 1, "ISO 32000-2 §7.6", GateEncryption, StatusSupported, false, "Encrypted document (Standard Security Handler)"},
		{FeatureCryptRC4, 1, "ISO 32000-2 §7.6.3", GateEncryption, StatusSupported, false, "RC4 40-128 bit stream/string encryption"},
		{FeatureCryptAES128, 1, "ISO 32000-2 §7.6.3", GateEncryption, StatusSupported, false, "AES-128 CBC stream/string encryption (AESV2)"},
		{FeatureCryptAES256, 1, "ISO 32000-2 §7.6.3", GateEncryption, StatusSupported, false, "AES-256 CBC stream/string encryption (AESV3 R5/R6)"},
		{FeatureEncryptedPassword, 1, "ISO 32000-2 §7.6.4", GateEncryption, StatusDeclined, true, "Non-empty user password required to decrypt"},
		{FeatureCryptPubKey, 1, "ISO 32000-2 §7.6.5", GateForbidden, StatusPermanentlyDeclined, true, "Public-key security handler"},
		{FeatureOutlines, 1, "ISO 32000-2 §12.3.3", GateNavigation, StatusSupported, false, "Document outline (bookmarks) tree"},
		{FeatureLinks, 1, "ISO 32000-2 §12.5.6.5", GateNavigation, StatusSupported, false, "Hyperlink and destination annotations (/Subtype /Link)"},

		// Stage 2
		{FeaturePathFill, 2, "ISO 32000-2 §8.5.3.3.2", GateVector, StatusSupported, true, "Non-zero winding path fill"},
		{FeaturePathEvenOdd, 2, "ISO 32000-2 §8.5.3.3.3", GateVector, StatusSupported, true, "Even-odd rule path fill"},
		{FeaturePathStroke, 2, "ISO 32000-2 §8.5.3.2", GateVector, StatusSupported, true, "Path stroking with line width, caps, and joins"},
		{FeatureDash, 2, "ISO 32000-2 §8.4.3.6", GateVector, StatusSupported, true, "Dashed stroke patterns"},
		{FeatureClip, 2, "ISO 32000-2 §8.5.4", GateVector, StatusSupported, true, "Non-zero and even-odd clipping paths (W, W*)"},
		{FeatureDeviceGray, 2, "ISO 32000-2 §8.6.4.2", GateVector, StatusSupported, true, "DeviceGray colour space"},
		{FeatureDeviceRGB, 2, "ISO 32000-2 §8.6.4.3", GateVector, StatusSupported, true, "DeviceRGB colour space"},
		{FeatureDeviceCMYK, 2, "ISO 32000-2 §8.6.4.4", GateVector, StatusSupported, true, "DeviceCMYK colour space"},
		{FeatureFormXObject, 2, "ISO 32000-2 §8.10", GateVector, StatusSupported, true, "Form XObjects (/Subtype /Form)"},
		{FeatureExtGState, 2, "ISO 32000-2 §8.4.5", GateVector, StatusSupported, true, "Extended graphics state parameter dictionaries (gs)"},

		// Stage 3
		{FeatureText, 3, "ISO 32000-2 §9.2-9.4", GateText, StatusSupported, true, "Text objects, positioning, and glyph showing"},
		{FeatureTextClip, 3, "ISO 32000-2 §9.3.6", GateText, StatusSupported, true, "Clipping text rendering modes (Tr 4-7)"},
		{FeatureTrueType, 3, "ISO 32000-2 §9.6.3", GateText, StatusSupported, true, "TrueType embedded and system-substituted fonts"},
		{FeatureCFF, 3, "ISO 32000-2 §9.6.2", GateText, StatusSupported, true, "Compact Font Format (Type1C / CIDFontType0C / OpenType CFF)"},
		{FeatureType1, 3, "ISO 32000-2 §9.6.2", GateText, StatusSupported, true, "PostScript Type 1 fonts"},
		{FeatureStandard14, 3, "ISO 32000-2 §9.6.2.2", GateText, StatusSupported, true, "Standard 14 base fonts with metric-compatible substitution"},
		{FeatureCID, 3, "ISO 32000-2 §9.7", GateText, StatusSupported, true, "Composite Type 0 / CIDFontType0 / CIDFontType2 fonts"},
		{FeatureCMap, 3, "ISO 32000-2 §9.7.5", GateText, StatusSupported, true, "Predefined and embedded character maps (CMaps)"},
		{FeatureType3, 3, "ISO 32000-2 §9.6.5", GateText, StatusSupported, true, "Type 3 user-defined glyph procedure fonts"},
		{FeatureToUnicode, 3, "ISO 32000-2 §9.10.3", GateText, StatusSupported, false, "ToUnicode CMap for Unicode text extraction"},

		// Stage 4
		{FeatureImageRaw, 4, "ISO 32000-2 §8.9", GateImages, StatusSupported, true, "Uncompressed/Flate sampled Image XObjects"},
		{FeatureDCT, 4, "ISO 32000-2 §7.4.8", GateImages, StatusSupported, true, "DCTDecode (JPEG) images"},
		{FeatureDCTCMYK, 4, "ISO 32000-2 §7.4.8", GateImages, StatusSupported, true, "CMYK / YCCK Adobe APP14 DCTDecode images"},
		{FeatureCCITT, 4, "ISO 32000-2 §7.4.9", GateImages, StatusSupported, true, "CCITTFaxDecode Group 3 / Group 4 bi-level images"},
		{FeatureInlineImage, 4, "ISO 32000-2 §8.9.7", GateImages, StatusSupported, true, "Inline content-stream images (BI/ID/EI)"},
		{FeatureImageMask, 4, "ISO 32000-2 §8.9.6", GateImages, StatusSupported, true, "Stencil image masks (/ImageMask) and colour-key /Mask"},
		{FeatureImageSMask, 4, "ISO 32000-2 §11.6.5.3", GateImages, StatusSupported, true, "Soft-mask alpha channels on Image XObjects (/SMask)"},
		{FeatureCalGray, 4, "ISO 32000-2 §8.6.5.2", GateColor, StatusSupported, true, "CIE CalGray colour space"},
		{FeatureCalRGB, 4, "ISO 32000-2 §8.6.5.3", GateColor, StatusSupported, true, "CIE CalRGB colour space"},
		{FeatureLab, 4, "ISO 32000-2 §8.6.5.4", GateColor, StatusSupported, true, "CIE 1976 Lab colour space"},
		{FeatureICC, 4, "ISO 32000-2 §8.6.5.5", GateColor, StatusSupported, true, "ICCBased colour profiles"},
		{FeatureIndexed, 4, "ISO 32000-2 §8.6.6.3", GateColor, StatusSupported, true, "Indexed palette colour space"},
		{FeatureSeparation, 4, "ISO 32000-2 §8.6.6.4", GateColor, StatusSupported, true, "Separation spot colour space"},
		{FeatureDeviceN, 4, "ISO 32000-2 §8.6.6.5", GateColor, StatusSupported, true, "DeviceN multi-ink colour space"},
		{FeatureFunc0, 4, "ISO 32000-2 §7.10.2", GateColor, StatusSupported, true, "Type 0 sampled functions"},
		{FeatureFunc2, 4, "ISO 32000-2 §7.10.3", GateColor, StatusSupported, true, "Type 2 exponential interpolation functions"},
		{FeatureFunc3, 4, "ISO 32000-2 §7.10.4", GateColor, StatusSupported, true, "Type 3 stitching functions"},
		{FeatureFunc4, 4, "ISO 32000-2 §7.10.5", GateColor, StatusSupported, true, "Type 4 PostScript calculator functions"},

		// Stage 5
		{FeatureTilingPattern, 5, "ISO 32000-2 §8.7.3", GateShading, StatusSupported, true, "Coloured and uncoloured tiling patterns (/PatternType 1)"},
		{FeatureShading1, 5, "ISO 32000-2 §8.7.4.5.2", GateShading, StatusSupported, true, "Function-based shadings (ShadingType 1)"},
		{FeatureShading2, 5, "ISO 32000-2 §8.7.4.5.3", GateShading, StatusSupported, true, "Axial gradient shadings (ShadingType 2)"},
		{FeatureShading3, 5, "ISO 32000-2 §8.7.4.5.4", GateShading, StatusSupported, true, "Radial gradient shadings (ShadingType 3)"},
		{FeatureShading4, 5, "ISO 32000-2 §8.7.4.5.5", GateShading, StatusSupported, true, "Free-form Gouraud triangle mesh shadings (ShadingType 4)"},
		{FeatureShading5, 5, "ISO 32000-2 §8.7.4.5.6", GateShading, StatusSupported, true, "Lattice-form Gouraud mesh shadings (ShadingType 5)"},
		{FeatureShading6, 5, "ISO 32000-2 §8.7.4.5.7", GateShading, StatusSupported, true, "Coons patch mesh shadings (ShadingType 6)"},
		{FeatureShading7, 5, "ISO 32000-2 §8.7.4.5.8", GateShading, StatusSupported, true, "Tensor-product patch mesh shadings (ShadingType 7)"},

		// Stage 6
		{FeatureTransparency, 6, "ISO 32000-2 §11.6.4", GateTransparency, StatusSupported, true, "Non-unit constant alpha (/CA, /ca)"},
		{FeatureBlendMode, 6, "ISO 32000-2 §11.3.5", GateTransparency, StatusSupported, true, "Non-Normal transparency blend modes (/BM)"},
		{FeatureTransparencyGroup, 6, "ISO 32000-2 §11.4", GateTransparency, StatusSupported, true, "Transparency groups (/Group /S /Transparency)"},
		{FeatureKnockoutGroup, 6, "ISO 32000-2 §11.4.6", GateTransparency, StatusSupported, true, "Knockout transparency groups (/K true)"},
		{FeatureSoftMask, 6, "ISO 32000-2 §11.6.5", GateTransparency, StatusSupported, true, "Graphics state soft masks (/SMask /Alpha or /Luminosity)"},

		// Stage 7
		{FeatureBrokenXRef, 7, "ISO 32000-2 §7.5.4", GateRepair, StatusSupported, true, "Damaged or offset-shifted cross-reference table"},
		{FeatureRepair, 7, "ISO 32000-2 §7.3.8", GateRepair, StatusSupported, true, "Malformed object/stream syntax requiring repair"},
		{FeatureAnnotAppearance, 7, "ISO 32000-2 §12.5.5", GateAnnotations, StatusSupported, true, "Visible annotation appearance streams (/AP)"},
		{FeatureAcroForm, 7, "ISO 32000-2 §12.7", GateAnnotations, StatusSupported, true, "Interactive AcroForm widget fields"},
		{FeatureJBIG2, 7, "ISO 32000-2 §7.4.7", GateHeavyCodec, StatusSupported, true, "JBIG2Decode bi-level image compression"},
		{FeatureJPX, 7, "ISO 32000-2 §7.4.9", GateHeavyCodec, StatusSupported, true, "JPXDecode (JPEG 2000) image compression"},

		// Permanently out-of-scope (Stage 0)
		{FeatureJavaScript, 0, "ISO 32000-2 §12.6.4.17", GateForbidden, StatusPermanentlyDeclined, false, "Embedded JavaScript actions"},
		{FeatureXFA, 0, "ISO 32000-2 Annex K", GateForbidden, StatusPermanentlyDeclined, true, "XML Forms Architecture (XFA)"},
		{FeatureMultimedia, 0, "ISO 32000-2 §13", GateForbidden, StatusPermanentlyDeclined, true, "Embedded Sound, Movie, or RichMedia annotations"},
		{FeatureAnnot3D, 0, "ISO 32000-2 §13.6", GateForbidden, StatusPermanentlyDeclined, true, "3D annotations (U3D / PRC)"},
		{FeatureLaunchAction, 0, "ISO 32000-2 §12.6.4.5", GateForbidden, StatusPermanentlyDeclined, false, "External application Launch actions"},
		{FeatureOptionalContent, 0, "ISO 32000-2 §8.11", GateForbidden, StatusDeclined, true, "Optional content groups (OCG / layers)"},

		// Unrecognised constructs
		{FeatureUnknownOperator, 0, "ISO 32000-2 §8.2", GateForbidden, StatusDeclined, true, "Unrecognised content-stream operator"},
		{FeatureUnknownFilter, 0, "ISO 32000-2 §7.4", GateForbidden, StatusDeclined, true, "Unrecognised stream filter"},
	}
	featureIndex map[Feature]int
)

func init() {
	rebuildIndex()
}

func rebuildIndex() {
	featureIndex = make(map[Feature]int, len(featureList))
	for i, info := range featureList {
		featureIndex[info.Feature] = i
	}
}

// Registry returns a snapshot copy of all registered features in canonical order.
func Registry() []FeatureInfo {
	registryMu.RLock()
	defer registryMu.RUnlock()
	return slices.Clone(featureList)
}

// Lookup returns the FeatureInfo for f, and whether f is a known registered feature.
func Lookup(f Feature) (FeatureInfo, bool) {
	registryMu.RLock()
	defer registryMu.RUnlock()
	idx, ok := featureIndex[f]
	if !ok {
		return FeatureInfo{}, false
	}
	return featureList[idx], true
}

// IsSupported reports whether the native renderer implements f.
func IsSupported(f Feature) bool {
	info, ok := Lookup(f)
	return ok && info.Status == StatusSupported
}
