// Copyright (c) 2026 Neomantra Corp
// SPDX-License-Identifier: MIT

package color

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"slices"

	"nimbleterminal.dev/ntpdf/native"
	"nimbleterminal.dev/ntpdf/native/cos"
	"nimbleterminal.dev/ntpdf/native/displaylist"
)

// DecodeSpace is implemented by colour spaces with non-[0,1] default image
// /Decode intervals (such as Lab, ICCBased, and Indexed; ISO 32000-2 Table 90).
type DecodeSpace interface {
	Space
	DefaultDecode(bpc int) [][2]float64
}

// DefaultImageDecode returns the default /Decode array for sp at bits-per-component bpc.
func DefaultImageDecode(sp Space, bpc int) [][2]float64 {
	if ds, ok := sp.(DecodeSpace); ok {
		return ds.DefaultDecode(bpc)
	}
	n := sp.NumComponents()
	out := make([][2]float64, n)
	for i := 0; i < n; i++ {
		out[i] = [2]float64{0, 1}
	}
	return out
}

// ResolveSpace resolves a PDF ColorSpace value (Name or Array) from COS, checking
// optional resource dictionaries and profile gates.
func ResolveSpace(ctx context.Context, f *cos.File, val cos.Value, resources cos.Dict, profile native.Profile, depth int) (Space, error) {
	if depth > 12 {
		return nil, errors.New("native/color: ColorSpace nesting depth exceeded")
	}
	rv, err := f.Resolve(ctx, val)
	if err != nil {
		return nil, err
	}
	switch cv := rv.(type) {
	case cos.Name:
		return resolveNamedSpace(ctx, f, string(cv), resources, profile, depth)

	case cos.Array:
		if len(cv) == 0 {
			return nil, errors.New("native/color: empty ColorSpace array")
		}
		head, err := f.Resolve(ctx, cv[0])
		if err != nil {
			return nil, err
		}
		nm, _ := head.(cos.Name)
		switch string(nm) {
		case "DeviceGray", "G":
			return resolveNamedSpace(ctx, f, "DeviceGray", cos.Dict{}, profile, depth+1)
		case "DeviceRGB", "RGB":
			return resolveNamedSpace(ctx, f, "DeviceRGB", cos.Dict{}, profile, depth+1)
		case "DeviceCMYK", "CMYK":
			return resolveNamedSpace(ctx, f, "DeviceCMYK", cos.Dict{}, profile, depth+1)
		case "CalGray":
			if !profile.SupportsAndAllows(native.FeatureCalGray) {
				return nil, native.Decline("CalGray", native.FeatureCalGray)
			}
			return parseCalGray(ctx, f, cv)
		case "CalRGB":
			if !profile.SupportsAndAllows(native.FeatureCalRGB) {
				return nil, native.Decline("CalRGB", native.FeatureCalRGB)
			}
			return parseCalRGB(ctx, f, cv)
		case "Lab":
			if !profile.SupportsAndAllows(native.FeatureLab) {
				return nil, native.Decline("Lab", native.FeatureLab)
			}
			return parseLab(ctx, f, cv)
		case "ICCBased":
			if !profile.SupportsAndAllows(native.FeatureICC) {
				return nil, native.Decline("ICCBased", native.FeatureICC)
			}
			return parseICCBased(ctx, f, cv, resources, profile, depth)
		case "Indexed", "I":
			if !profile.SupportsAndAllows(native.FeatureIndexed) {
				return nil, native.Decline("Indexed", native.FeatureIndexed)
			}
			return parseIndexed(ctx, f, cv, resources, profile, depth)
		case "Separation":
			if !profile.SupportsAndAllows(native.FeatureSeparation) {
				return nil, native.Decline("Separation", native.FeatureSeparation)
			}
			return parseSeparation(ctx, f, cv, resources, profile, depth)
		case "DeviceN":
			if !profile.SupportsAndAllows(native.FeatureDeviceN) {
				return nil, native.Decline("DeviceN", native.FeatureDeviceN)
			}
			return parseDeviceN(ctx, f, cv, resources, profile, depth)
		case "Pattern":
			return nil, native.Decline("Pattern colour space", native.FeatureTilingPattern)
		default:
			return nil, fmt.Errorf("native/color: unsupported ColorSpace %q", nm)
		}

	default:
		return nil, errors.New("native/color: invalid ColorSpace value")
	}
}

func resolveNamedSpace(ctx context.Context, f *cos.File, name string, resources cos.Dict, profile native.Profile, depth int) (Space, error) {
	switch name {
	case "DeviceGray", "G":
		if !profile.SupportsAndAllows(native.FeatureDeviceGray) {
			return nil, native.Decline("DeviceGray", native.FeatureDeviceGray)
		}
		return DeviceGray(), nil
	case "DeviceRGB", "RGB":
		if !profile.SupportsAndAllows(native.FeatureDeviceRGB) {
			return nil, native.Decline("DeviceRGB", native.FeatureDeviceRGB)
		}
		return DeviceRGB(), nil
	case "DeviceCMYK", "CMYK":
		if !profile.SupportsAndAllows(native.FeatureDeviceCMYK) {
			return nil, native.Decline("DeviceCMYK", native.FeatureDeviceCMYK)
		}
		return DeviceCMYK(), nil
	case "Pattern":
		return nil, native.Decline("Pattern colour space", native.FeatureTilingPattern)
	}
	if csDictVal, ok := resources.Get("ColorSpace"); ok {
		if rv, err := f.Resolve(ctx, csDictVal); err == nil {
			if d, ok := rv.(cos.Dict); ok {
				if entry, ok := d.Get(name); ok {
					return ResolveSpace(ctx, f, entry, cos.Dict{}, profile, depth+1)
				}
			}
		}
	}
	return nil, fmt.Errorf("native/color: unknown ColorSpace %q", name)
}

// --- CIE XYZ -> D65 sRGB (Bradford Chromatic Adaptation) ---

var d65White = [3]float64{0.95047, 1.00000, 1.08883}

func xyzToSRGBAdapted(x, y, z float64, wp [3]float64) (float32, float32, float32) {
	if wp[1] <= 0 {
		wp = d65White
	}
	// Bradford cone-response matrix M_A
	toCone := func(X, Y, Z float64) [3]float64 {
		return [3]float64{
			0.8951*X + 0.2664*Y - 0.1614*Z,
			-0.7502*X + 1.7135*Y + 0.0367*Z,
			0.0389*X - 0.0685*Y + 1.0296*Z,
		}
	}
	srcW := toCone(wp[0], wp[1], wp[2])
	dstW := toCone(d65White[0], d65White[1], d65White[2])
	c := toCone(x, y, z)
	for i := 0; i < 3; i++ {
		if math.Abs(srcW[i]) > 1e-6 {
			c[i] *= dstW[i] / srcW[i]
		}
	}
	// Inverse Bradford M_A^-1 -> XYZ_D65
	xd := 0.9869929*c[0] - 0.1470543*c[1] + 0.1599627*c[2]
	yd := 0.4323053*c[0] + 0.5183603*c[1] + 0.0492912*c[2]
	zd := -0.0085287*c[0] + 0.0400428*c[1] + 0.9684867*c[2]

	// IEC 61966-2-1 XYZ_D65 -> linear sRGB
	rl := 3.2404542*xd - 1.5371385*yd - 0.4985314*zd
	gl := -0.9692660*xd + 1.8760108*yd + 0.0415560*zd
	bl := 0.0556434*xd - 0.2040259*yd + 1.0572252*zd

	return linearToSRGB(rl), linearToSRGB(gl), linearToSRGB(bl)
}

var srgbPrimaryInv = func() [9]float64 {
	// Rec.709 / sRGB chromaticity primaries:
	// R=(0.64, 0.33), G=(0.30, 0.60), B=(0.15, 0.06), normalized to Y=1.
	a, b, c := 0.64/0.33, 0.30/0.60, 0.15/0.06
	d, e, f := 1.0, 1.0, 1.0
	g, h, i := 0.03/0.33, 0.10/0.60, 0.79/0.06
	det := a*(e*i-f*h) - b*(d*i-f*g) + c*(d*h-e*g)
	return [9]float64{
		(e*i - f*h) / det, (c*h - b*i) / det, (b*f - c*e) / det,
		(f*g - d*i) / det, (a*i - c*g) / det, (c*d - a*f) / det,
		(d*h - e*g) / det, (b*g - a*h) / det, (a*e - b*d) / det,
	}
}()

// xyzToSRGBWhitePoint maps CIE XYZ tristimulus values defined relative to diffuse
// white point wp into sRGB using Rec.709/sRGB primaries adapted to wp (matching
// PDFium / LittleCMS CalRGB & CalGray white-point adaptation).
func xyzToSRGBWhitePoint(x, y, z float64, wp [3]float64) (float32, float32, float32) {
	if wp[0] <= 0 || wp[1] <= 0 || wp[2] <= 0 {
		wp = d65White
	}
	m := &srgbPrimaryInv
	sw0 := m[0]*wp[0] + m[1]*wp[1] + m[2]*wp[2]
	sw1 := m[3]*wp[0] + m[4]*wp[1] + m[5]*wp[2]
	sw2 := m[6]*wp[0] + m[7]*wp[1] + m[8]*wp[2]
	v0 := m[0]*x + m[1]*y + m[2]*z
	v1 := m[3]*x + m[4]*y + m[5]*z
	v2 := m[6]*x + m[7]*y + m[8]*z
	var rl, gl, bl float64
	if math.Abs(sw0) > 1e-9 {
		rl = v0 / sw0
	}
	if math.Abs(sw1) > 1e-9 {
		gl = v1 / sw1
	}
	if math.Abs(sw2) > 1e-9 {
		bl = v2 / sw2
	}
	return linearToSRGB(rl), linearToSRGB(gl), linearToSRGB(bl)
}

func linearToSRGB(v float64) float32 {
	if v <= 0 {
		return 0
	}
	if v >= 1 {
		return 1
	}
	if v <= 0.0031308 {
		return float32(12.92 * v)
	}
	return float32(1.055*math.Pow(v, 1.0/2.4) - 0.055)
}

func parseWhitePoint(ctx context.Context, f *cos.File, d cos.Dict) [3]float64 {
	wp, err := parseFloatSlice(ctx, f, d, "WhitePoint")
	if err != nil || len(wp) != 3 || wp[1] <= 0 {
		return d65White
	}
	return [3]float64{wp[0], wp[1], wp[2]}
}

// --- CalGray (ISO 32000-2 §8.6.5.2) ---

type calGraySpace struct {
	wp    [3]float64
	gamma float64
}

func parseCalGray(ctx context.Context, f *cos.File, arr cos.Array) (Space, error) {
	if len(arr) < 2 {
		return nil, errors.New("native/color: CalGray missing parameter dictionary")
	}
	rv, err := f.Resolve(ctx, arr[1])
	if err != nil {
		return nil, err
	}
	d, ok := rv.(cos.Dict)
	if !ok {
		return nil, errors.New("native/color: CalGray parameter is not a dict")
	}
	gamma := 1.0
	if gv, ok := d.Get("Gamma"); ok {
		if gr, err := f.Resolve(ctx, gv); err == nil {
			if fv, ok := cos.AsFloat(gr); ok && fv > 0 {
				gamma = fv
			}
		}
	}
	return &calGraySpace{wp: parseWhitePoint(ctx, f, d), gamma: gamma}, nil
}

func (s *calGraySpace) Name() string                 { return "CalGray" }
func (s *calGraySpace) NumComponents() int           { return 1 }
func (s *calGraySpace) DefaultComponents() []float32 { return []float32{0} }
func (s *calGraySpace) ToSRGB(comps []float32) displaylist.Color {
	a := 0.0
	if len(comps) >= 1 {
		a = clampF64(float64(comps[0]), 0, 1)
	}
	ag := math.Pow(a, s.gamma)
	r, g, b := xyzToSRGBWhitePoint(s.wp[0]*ag, s.wp[1]*ag, s.wp[2]*ag, s.wp)
	return displaylist.Color{R: r, G: g, B: b, Space: "CalGray", OrigComponents: slices.Clone(comps)}
}

// --- CalRGB (ISO 32000-2 §8.6.5.3) ---

type calRGBSpace struct {
	wp    [3]float64
	gamma [3]float64
	mat   [9]float64
}

func parseCalRGB(ctx context.Context, f *cos.File, arr cos.Array) (Space, error) {
	if len(arr) < 2 {
		return nil, errors.New("native/color: CalRGB missing parameter dictionary")
	}
	rv, err := f.Resolve(ctx, arr[1])
	if err != nil {
		return nil, err
	}
	d, ok := rv.(cos.Dict)
	if !ok {
		return nil, errors.New("native/color: CalRGB parameter is not a dict")
	}
	gamma := [3]float64{1, 1, 1}
	if gs, err := parseFloatSlice(ctx, f, d, "Gamma"); err == nil && len(gs) == 3 {
		if gs[0] > 0 && gs[1] > 0 && gs[2] > 0 {
			gamma = [3]float64{gs[0], gs[1], gs[2]}
		}
	}
	mat := [9]float64{1, 0, 0, 0, 1, 0, 0, 0, 1}
	if ms, err := parseFloatSlice(ctx, f, d, "Matrix"); err == nil && len(ms) == 9 {
		copy(mat[:], ms)
	}
	return &calRGBSpace{wp: parseWhitePoint(ctx, f, d), gamma: gamma, mat: mat}, nil
}

func (s *calRGBSpace) Name() string                 { return "CalRGB" }
func (s *calRGBSpace) NumComponents() int           { return 3 }
func (s *calRGBSpace) DefaultComponents() []float32 { return []float32{0, 0, 0} }
func (s *calRGBSpace) ToSRGB(comps []float32) displaylist.Color {
	var a, b, c float64
	if len(comps) >= 3 {
		a = math.Pow(clampF64(float64(comps[0]), 0, 1), s.gamma[0])
		b = math.Pow(clampF64(float64(comps[1]), 0, 1), s.gamma[1])
		c = math.Pow(clampF64(float64(comps[2]), 0, 1), s.gamma[2])
	}
	x := s.mat[0]*a + s.mat[3]*b + s.mat[6]*c
	y := s.mat[1]*a + s.mat[4]*b + s.mat[7]*c
	z := s.mat[2]*a + s.mat[5]*b + s.mat[8]*c
	sr, sg, sb := xyzToSRGBWhitePoint(x, y, z, s.wp)
	return displaylist.Color{R: sr, G: sg, B: sb, Space: "CalRGB", OrigComponents: slices.Clone(comps)}
}

// --- CIE 1976 Lab (ISO 32000-2 §8.6.5.4) ---

type labSpace struct {
	wp  [3]float64
	rng [4]float64 // [amin amax bmin bmax]
}

func parseLab(ctx context.Context, f *cos.File, arr cos.Array) (Space, error) {
	if len(arr) < 2 {
		return nil, errors.New("native/color: Lab missing parameter dictionary")
	}
	rv, err := f.Resolve(ctx, arr[1])
	if err != nil {
		return nil, err
	}
	d, ok := rv.(cos.Dict)
	if !ok {
		return nil, errors.New("native/color: Lab parameter is not a dict")
	}
	rng := [4]float64{-100, 100, -100, 100}
	if rs, err := parseFloatSlice(ctx, f, d, "Range"); err == nil && len(rs) == 4 {
		copy(rng[:], rs)
	}
	return &labSpace{wp: parseWhitePoint(ctx, f, d), rng: rng}, nil
}

func (s *labSpace) Name() string       { return "Lab" }
func (s *labSpace) NumComponents() int { return 3 }
func (s *labSpace) DefaultComponents() []float32 {
	a := clampF64(0, s.rng[0], s.rng[1])
	b := clampF64(0, s.rng[2], s.rng[3])
	return []float32{0, float32(a), float32(b)}
}
func (s *labSpace) DefaultDecode(_ int) [][2]float64 {
	return [][2]float64{
		{0, 100},
		{s.rng[0], s.rng[1]},
		{s.rng[2], s.rng[3]},
	}
}
func (s *labSpace) ToSRGB(comps []float32) displaylist.Color {
	var L, a, b float64
	if len(comps) >= 3 {
		L = clampF64(float64(comps[0]), 0, 100)
		a = clampF64(float64(comps[1]), s.rng[0], s.rng[1])
		b = clampF64(float64(comps[2]), s.rng[2], s.rng[3])
	}
	m := (L + 16.0) / 116.0
	l := m + a/500.0
	n := m - b/200.0
	gFn := func(t float64) float64 {
		if t >= 6.0/29.0 {
			return t * t * t
		}
		return (108.0 / 841.0) * (t - 4.0/29.0)
	}
	x := s.wp[0] * gFn(l)
	y := s.wp[1] * gFn(m)
	z := s.wp[2] * gFn(n)
	sr, sg, sb := xyzToSRGBAdapted(x, y, z, s.wp)
	return displaylist.Color{R: sr, G: sg, B: sb, Space: "Lab", OrigComponents: slices.Clone(comps)}
}

// --- ICCBased (ISO 32000-2 §8.6.5.5) ---

type iccSpace struct {
	n        int
	rng      [][2]float64
	fallback Space
	// Optional parsed ICC v2/v4 Matrix+TRC or Gray TRC model
	hasGrayTRC bool
	kTRC       iccCurve
	hasMatrix  bool
	rXYZ       [3]float64
	gXYZ       [3]float64
	bXYZ       [3]float64
	rTRC       iccCurve
	gTRC       iccCurve
	bTRC       iccCurve
}

type iccCurve struct {
	gamma float64
	table []uint16
	para  []float64
	pType uint16
}

func (c iccCurve) eval(x float64) float64 {
	x = clampF64(x, 0, 1)
	if len(c.table) == 1 {
		g := float64(c.table[0]) / 256.0
		return math.Pow(x, g)
	}
	if len(c.table) > 1 {
		pos := x * float64(len(c.table)-1)
		i0 := int(math.Floor(pos))
		i1 := min(len(c.table)-1, i0+1)
		f := pos - float64(i0)
		v0 := float64(c.table[i0]) / 65535.0
		v1 := float64(c.table[i1]) / 65535.0
		return v0 + f*(v1-v0)
	}
	if len(c.para) > 0 {
		g := c.para[0]
		switch c.pType {
		case 0:
			return math.Pow(x, g)
		case 1:
			if len(c.para) >= 3 && x >= -c.para[2]/c.para[1] {
				return math.Pow(c.para[1]*x+c.para[2], g)
			}
			return 0
		case 2:
			if len(c.para) >= 4 && x >= -c.para[2]/c.para[1] {
				return math.Pow(c.para[1]*x+c.para[2], g) + c.para[3]
			}
			return c.para[3]
		case 3:
			if len(c.para) >= 5 {
				if x >= c.para[4] {
					return math.Pow(c.para[1]*x+c.para[2], g)
				}
				return c.para[3] * x
			}
		case 4:
			if len(c.para) >= 7 {
				if x >= c.para[4] {
					return math.Pow(c.para[1]*x+c.para[2], g) + c.para[5]
				}
				return c.para[3]*x + c.para[6]
			}
		}
	}
	if c.gamma > 0 {
		return math.Pow(x, c.gamma)
	}
	return x
}

func parseICCBased(ctx context.Context, f *cos.File, arr cos.Array, resources cos.Dict, profile native.Profile, depth int) (Space, error) {
	if len(arr) < 2 {
		return nil, errors.New("native/color: ICCBased missing profile stream")
	}
	rv, err := f.Resolve(ctx, arr[1])
	if err != nil {
		return nil, err
	}
	st, ok := rv.(*cos.Stream)
	if !ok {
		return nil, errors.New("native/color: ICCBased argument is not a stream")
	}
	nInt, ok := st.Dict.IntValue("N")
	if !ok || (nInt != 1 && nInt != 3 && nInt != 4) {
		return nil, fmt.Errorf("native/color: invalid ICCBased /N=%d", nInt)
	}
	n := int(nInt)

	var fallback Space
	if altVal, hasAlt := st.Dict.Get("Alternate"); hasAlt {
		if altSp, err := ResolveSpace(ctx, f, altVal, resources, profile, depth+1); err == nil && altSp.NumComponents() == n {
			fallback = altSp
		}
	}
	if fallback == nil {
		switch n {
		case 1:
			fallback = DeviceGray()
		case 3:
			fallback = DeviceRGB()
		case 4:
			fallback = DeviceCMYK()
		}
	}

	rng, err := parseFloatPairs(ctx, f, st.Dict, "Range")
	if err != nil || len(rng) != n {
		rng = make([][2]float64, n)
		for i := 0; i < n; i++ {
			rng[i] = [2]float64{0, 1}
		}
	}

	out := &iccSpace{
		n:        n,
		rng:      rng,
		fallback: fallback,
	}

	if raw, derr := f.DecodeStream(ctx, st); derr == nil && len(raw) >= 132 {
		ParseICCProfileData(raw, out)
	}
	return out, nil
}

// ParseICCProfileData extracts matrix+TRC or gray-TRC tags from raw ICC bytes into dst.
func ParseICCProfileData(raw []byte, dst *iccSpace) {
	if len(raw) < 132 || dst == nil {
		return
	}
	csSig := string(raw[16:20])
	pcsSig := string(raw[20:24])
	if pcsSig != "XYZ " {
		return
	}

	tagCount := int(binary.BigEndian.Uint32(raw[128:132]))
	if tagCount <= 0 || tagCount > 256 || 132+tagCount*12 > len(raw) {
		return
	}

	tags := make(map[string][]byte, tagCount)
	for i := 0; i < tagCount; i++ {
		base := 132 + i*12
		sig := string(raw[base : base+4])
		off := int(binary.BigEndian.Uint32(raw[base+4 : base+8]))
		sz := int(binary.BigEndian.Uint32(raw[base+8 : base+12]))
		if off >= 128 && sz >= 8 && off+sz <= len(raw) {
			tags[sig] = raw[off : off+sz]
		}
	}

	// If an A2B0 LUT overrides simple matrix+TRC, let fallback/sRGB handle it unless absent
	if _, hasLUT := tags["A2B0"]; hasLUT {
		return
	}

	if csSig == "GRAY" && dst.n == 1 {
		if kTag, ok := tags["kTRC"]; ok {
			if c, ok := parseICCCurveTag(kTag); ok {
				dst.hasGrayTRC = true
				dst.kTRC = c
			}
		}
		return
	}

	if csSig == "RGB " && dst.n == 3 {
		rXYZ, ok1 := parseICCXYZTag(tags["rXYZ"])
		gXYZ, ok2 := parseICCXYZTag(tags["gXYZ"])
		bXYZ, ok3 := parseICCXYZTag(tags["bXYZ"])
		rTRC, ok4 := parseICCCurveTag(tags["rTRC"])
		gTRC, ok5 := parseICCCurveTag(tags["gTRC"])
		bTRC, ok6 := parseICCCurveTag(tags["bTRC"])
		if ok1 && ok2 && ok3 && ok4 && ok5 && ok6 {
			dst.hasMatrix = true
			dst.rXYZ, dst.gXYZ, dst.bXYZ = rXYZ, gXYZ, bXYZ
			dst.rTRC, dst.gTRC, dst.bTRC = rTRC, gTRC, bTRC
		}
	}
}

func parseICCXYZTag(b []byte) ([3]float64, bool) {
	if len(b) < 20 || string(b[0:4]) != "XYZ " {
		return [3]float64{}, false
	}
	s15f16 := func(off int) float64 {
		v := int32(binary.BigEndian.Uint32(b[off : off+4]))
		return float64(v) / 65536.0
	}
	return [3]float64{s15f16(8), s15f16(12), s15f16(16)}, true
}

func parseICCCurveTag(b []byte) (iccCurve, bool) {
	if len(b) < 12 {
		return iccCurve{}, false
	}
	sig := string(b[0:4])
	switch sig {
	case "curv":
		cnt := int(binary.BigEndian.Uint32(b[8:12]))
		if cnt == 0 {
			return iccCurve{gamma: 1.0}, true
		}
		if cnt < 0 || cnt > 65536 || 12+cnt*2 > len(b) {
			return iccCurve{}, false
		}
		tbl := make([]uint16, cnt)
		for i := 0; i < cnt; i++ {
			tbl[i] = binary.BigEndian.Uint16(b[12+2*i : 14+2*i])
		}
		return iccCurve{table: tbl}, true

	case "para":
		fnType := binary.BigEndian.Uint16(b[8:10])
		need := map[uint16]int{0: 1, 1: 3, 2: 4, 3: 5, 4: 7}[fnType]
		if need == 0 || 12+need*4 > len(b) {
			return iccCurve{}, false
		}
		ps := make([]float64, need)
		for i := 0; i < need; i++ {
			v := int32(binary.BigEndian.Uint32(b[12+4*i : 16+4*i]))
			ps[i] = float64(v) / 65536.0
		}
		return iccCurve{pType: fnType, para: ps}, true
	}
	return iccCurve{}, false
}

var d50PCSWhite = [3]float64{0.96420, 1.00000, 0.82491}

func (s *iccSpace) Name() string       { return "ICCBased" }
func (s *iccSpace) NumComponents() int { return s.n }
func (s *iccSpace) DefaultComponents() []float32 {
	return s.fallback.DefaultComponents()
}
func (s *iccSpace) DefaultDecode(_ int) [][2]float64 {
	return slices.Clone(s.rng)
}
func (s *iccSpace) ToSRGB(comps []float32) displaylist.Color {
	if s.hasGrayTRC && len(comps) >= 1 {
		y := s.kTRC.eval(float64(comps[0]))
		sr, sg, sb := xyzToSRGBAdapted(d50PCSWhite[0]*y, d50PCSWhite[1]*y, d50PCSWhite[2]*y, d50PCSWhite)
		return displaylist.Color{R: sr, G: sg, B: sb, Space: "ICCBased", OrigComponents: slices.Clone(comps)}
	}
	if s.hasMatrix && len(comps) >= 3 {
		rl := s.rTRC.eval(float64(comps[0]))
		gl := s.gTRC.eval(float64(comps[1]))
		bl := s.bTRC.eval(float64(comps[2]))
		x := s.rXYZ[0]*rl + s.gXYZ[0]*gl + s.bXYZ[0]*bl
		y := s.rXYZ[1]*rl + s.gXYZ[1]*gl + s.bXYZ[1]*bl
		z := s.rXYZ[2]*rl + s.gXYZ[2]*gl + s.bXYZ[2]*bl
		sr, sg, sb := xyzToSRGBAdapted(x, y, z, d50PCSWhite)
		return displaylist.Color{R: sr, G: sg, B: sb, Space: "ICCBased", OrigComponents: slices.Clone(comps)}
	}
	col := s.fallback.ToSRGB(comps)
	col.Space = "ICCBased"
	col.OrigComponents = slices.Clone(comps)
	return col
}

// --- Indexed Palette Space (ISO 32000-2 §8.6.6.3) ---

type indexedSpace struct {
	base    Space
	hival   int
	palette []displaylist.Color
}

func parseIndexed(ctx context.Context, f *cos.File, arr cos.Array, resources cos.Dict, profile native.Profile, depth int) (Space, error) {
	if len(arr) < 4 {
		return nil, errors.New("native/color: Indexed array expects 4 elements")
	}
	base, err := ResolveSpace(ctx, f, arr[1], resources, profile, depth+1)
	if err != nil {
		return nil, err
	}
	hvResolved, err := f.Resolve(ctx, arr[2])
	if err != nil {
		return nil, err
	}
	hival64, ok := cos.AsInt(hvResolved)
	if !ok || hival64 < 0 || hival64 > 255 {
		return nil, fmt.Errorf("native/color: invalid Indexed hival=%d", hival64)
	}
	hival := int(hival64)

	lutResolved, err := f.Resolve(ctx, arr[3])
	if err != nil {
		return nil, err
	}
	var rawLUT []byte
	switch lv := lutResolved.(type) {
	case cos.String:
		rawLUT = lv.Raw
	case *cos.Stream:
		rawLUT, err = f.DecodeStream(ctx, lv)
		if err != nil {
			return nil, err
		}
	default:
		return nil, errors.New("native/color: Indexed lookup must be string or stream")
	}

	m := base.NumComponents()
	baseRange := DefaultImageDecode(base, 8)
	palette := make([]displaylist.Color, hival+1)
	compBuf := make([]float32, m)

	for idx := 0; idx <= hival; idx++ {
		for c := 0; c < m; c++ {
			pos := idx*m + c
			var b byte
			if pos < len(rawLUT) {
				b = rawLUT[pos]
			}
			lo, hi := 0.0, 1.0
			if c < len(baseRange) {
				lo, hi = baseRange[c][0], baseRange[c][1]
			}
			compBuf[c] = float32(lo + (float64(b)/255.0)*(hi-lo))
		}
		col := base.ToSRGB(compBuf)
		col.Space = "Indexed"
		palette[idx] = col
	}

	return &indexedSpace{
		base:    base,
		hival:   hival,
		palette: palette,
	}, nil
}

func (s *indexedSpace) Name() string                 { return "Indexed" }
func (s *indexedSpace) NumComponents() int           { return 1 }
func (s *indexedSpace) DefaultComponents() []float32 { return []float32{0} }
func (s *indexedSpace) DefaultDecode(bpc int) [][2]float64 {
	// ISO 32000-2 Table 90: default /Decode for Indexed is [0, 2^N - 1]
	return [][2]float64{{0, float64((int(1) << max(1, bpc)) - 1)}}
}
func (s *indexedSpace) ToSRGB(comps []float32) displaylist.Color {
	idx := 0
	if len(comps) >= 1 {
		idx = int(math.Round(float64(comps[0])))
	}
	idx = max(0, min(s.hival, idx))
	col := s.palette[idx]
	col.OrigComponents = slices.Clone(comps)
	return col
}

// --- Separation & DeviceN (ISO 32000-2 §8.6.6.4–8.6.6.5) ---

type separationSpace struct {
	colorant string
	alt      Space
	tintFn   Function
}

func parseSeparation(ctx context.Context, f *cos.File, arr cos.Array, resources cos.Dict, profile native.Profile, depth int) (Space, error) {
	if len(arr) < 4 {
		return nil, errors.New("native/color: Separation expects 4 elements")
	}
	nmResolved, err := f.Resolve(ctx, arr[1])
	if err != nil {
		return nil, err
	}
	nm, _ := nmResolved.(cos.Name)
	alt, err := ResolveSpace(ctx, f, arr[2], resources, profile, depth+1)
	if err != nil {
		return nil, err
	}
	fn, err := ParseFunction(ctx, f, arr[3], profile, depth+1)
	if err != nil {
		return nil, err
	}
	return &separationSpace{
		colorant: string(nm),
		alt:      alt,
		tintFn:   fn,
	}, nil
}

func (s *separationSpace) Name() string                 { return "Separation" }
func (s *separationSpace) NumComponents() int           { return 1 }
func (s *separationSpace) DefaultComponents() []float32 { return []float32{1} }
func (s *separationSpace) ToSRGB(comps []float32) displaylist.Color {
	tint := 1.0
	if len(comps) >= 1 {
		tint = clampF64(float64(comps[0]), 0, 1)
	}
	if s.colorant == "None" {
		return displaylist.Color{R: 1, G: 1, B: 1, Space: "Separation", OrigComponents: slices.Clone(comps)}
	}
	if s.colorant == "All" {
		g := float32(1.0 - tint)
		return displaylist.Color{R: g, G: g, B: g, Space: "Separation", OrigComponents: slices.Clone(comps)}
	}
	m := s.alt.NumComponents()
	out64 := make([]float64, m)
	s.tintFn.Eval([]float64{tint}, out64)
	out32 := make([]float32, m)
	for i := range out64 {
		out32[i] = float32(out64[i])
	}
	col := s.alt.ToSRGB(out32)
	col.Space = "Separation"
	col.OrigComponents = slices.Clone(comps)
	return col
}

type deviceNSpace struct {
	names  []string
	alt    Space
	tintFn Function
}

func parseDeviceN(ctx context.Context, f *cos.File, arr cos.Array, resources cos.Dict, profile native.Profile, depth int) (Space, error) {
	if len(arr) < 4 {
		return nil, errors.New("native/color: DeviceN expects at least 4 elements")
	}
	nv, err := f.Resolve(ctx, arr[1])
	if err != nil {
		return nil, err
	}
	nArr, ok := nv.(cos.Array)
	if !ok || len(nArr) == 0 || len(nArr) > 32 {
		return nil, errors.New("native/color: invalid DeviceN names array")
	}
	names := make([]string, len(nArr))
	for i, elem := range nArr {
		if er, err := f.Resolve(ctx, elem); err == nil {
			if nm, ok := er.(cos.Name); ok {
				names[i] = string(nm)
			}
		}
	}
	alt, err := ResolveSpace(ctx, f, arr[2], resources, profile, depth+1)
	if err != nil {
		return nil, err
	}
	fn, err := ParseFunction(ctx, f, arr[3], profile, depth+1)
	if err != nil {
		return nil, err
	}
	return &deviceNSpace{
		names:  names,
		alt:    alt,
		tintFn: fn,
	}, nil
}

func (s *deviceNSpace) Name() string       { return "DeviceN" }
func (s *deviceNSpace) NumComponents() int { return len(s.names) }
func (s *deviceNSpace) DefaultComponents() []float32 {
	out := make([]float32, len(s.names))
	for i := range out {
		out[i] = 1
	}
	return out
}
func (s *deviceNSpace) ToSRGB(comps []float32) displaylist.Color {
	in64 := make([]float64, len(s.names))
	for i := range in64 {
		if i < len(comps) {
			in64[i] = clampF64(float64(comps[i]), 0, 1)
		}
	}
	m := s.alt.NumComponents()
	out64 := make([]float64, m)
	s.tintFn.Eval(in64, out64)
	out32 := make([]float32, m)
	for i := range out64 {
		out32[i] = float32(out64[i])
	}
	col := s.alt.ToSRGB(out32)
	col.Space = "DeviceN"
	col.OrigComponents = slices.Clone(comps)
	return col
}
