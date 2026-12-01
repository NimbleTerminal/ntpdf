// Copyright (c) 2026 Neomantra Corp
// SPDX-License-Identifier: MIT

package color

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strconv"

	"nimbleterminal.dev/ntpdf/native"
	"nimbleterminal.dev/ntpdf/native/cos"
)

// Function evaluates an m-input, n-output PDF function (ISO 32000-2 §7.10).
type Function interface {
	DomainLen() int
	RangeLen() int
	Eval(in []float64, out []float64)
}

// IdentityFunc passes inputs through unchanged (used when /TR or /Function is /Identity).
type IdentityFunc struct {
	N int
}

func (id IdentityFunc) DomainLen() int { return id.N }
func (id IdentityFunc) RangeLen() int  { return id.N }
func (id IdentityFunc) Eval(in []float64, out []float64) {
	for i := 0; i < len(out) && i < len(in); i++ {
		out[i] = in[i]
	}
}

// ParseFunction resolves and constructs a PDF Function (Types 0, 2, 3, or 4)
// under profile.
func ParseFunction(ctx context.Context, f *cos.File, val cos.Value, profile native.Profile, depth int) (Function, error) {
	if depth > 16 {
		return nil, errors.New("native/color: function nesting depth exceeded")
	}
	rv, err := f.Resolve(ctx, val)
	if err != nil {
		return nil, err
	}
	if nm, ok := rv.(cos.Name); ok && nm == "Identity" {
		return IdentityFunc{N: 1}, nil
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
		return nil, errors.New("native/color: invalid PDF Function object")
	}

	ft, ok := d.IntValue("FunctionType")
	if !ok {
		return nil, errors.New("native/color: Function missing /FunctionType")
	}

	domain, err := parseFloatPairs(ctx, f, d, "Domain")
	if err != nil || len(domain) == 0 {
		return nil, errors.New("native/color: Function missing or invalid /Domain")
	}
	rng, _ := parseFloatPairs(ctx, f, d, "Range")

	switch ft {
	case 0:
		if !profile.SupportsAndAllows(native.FeatureFunc0) {
			return nil, native.Decline("Type 0 sampled function", native.FeatureFunc0)
		}
		if st == nil {
			return nil, errors.New("native/color: Type 0 function must be a stream")
		}
		return parseFunc0(ctx, f, st, domain, rng)

	case 2:
		if !profile.SupportsAndAllows(native.FeatureFunc2) {
			return nil, native.Decline("Type 2 exponential function", native.FeatureFunc2)
		}
		return parseFunc2(ctx, f, d, domain, rng)

	case 3:
		if !profile.SupportsAndAllows(native.FeatureFunc3) {
			return nil, native.Decline("Type 3 stitching function", native.FeatureFunc3)
		}
		return parseFunc3(ctx, f, d, domain, rng, profile, depth)

	case 4:
		if !profile.SupportsAndAllows(native.FeatureFunc4) {
			return nil, native.Decline("Type 4 PostScript calculator function", native.FeatureFunc4)
		}
		if st == nil {
			return nil, errors.New("native/color: Type 4 function must be a stream")
		}
		raw, err := f.DecodeStream(ctx, st)
		if err != nil {
			return nil, err
		}
		return ParseType4Function(raw, domain, rng)

	default:
		return nil, fmt.Errorf("native/color: unsupported /FunctionType %d", ft)
	}
}

// --- Type 0: Sampled Function (ISO 32000-2 §7.10.2) ---

type func0 struct {
	domain [][2]float64
	rng    [][2]float64
	size   []int
	encode [][2]float64
	decode [][2]float64
	table  []float64 // unpacked normalized [0,1] samples: totalGridPoints * nOut
	strides []int
}

func parseFunc0(ctx context.Context, f *cos.File, st *cos.Stream, domain, rng [][2]float64) (Function, error) {
	if len(rng) == 0 {
		return nil, errors.New("native/color: Type 0 function requires /Range")
	}
	m := len(domain)
	n := len(rng)
	if m > 8 {
		return nil, errors.New("native/color: Type 0 function dimension > 8")
	}

	sizeFloats, err := parseFloatSlice(ctx, f, st.Dict, "Size")
	if err != nil || len(sizeFloats) != m {
		return nil, errors.New("native/color: Type 0 invalid /Size")
	}
	size := make([]int, m)
	strides := make([]int, m)
	totalPts := 1
	for i, sv := range sizeFloats {
		si := int(sv)
		if si < 1 || si > 65536 || int64(totalPts)*int64(si) > 4_000_000 {
			return nil, errors.New("native/color: Type 0 sample grid exceeds limit")
		}
		size[i] = si
		strides[i] = totalPts
		totalPts *= si
	}

	bps, ok := st.Dict.IntValue("BitsPerSample")
	if !ok {
		return nil, errors.New("native/color: Type 0 missing /BitsPerSample")
	}
	switch bps {
	case 1, 2, 4, 8, 12, 16, 24, 32:
	default:
		return nil, fmt.Errorf("native/color: unsupported BitsPerSample %d", bps)
	}

	encode, err := parseFloatPairs(ctx, f, st.Dict, "Encode")
	if err != nil || len(encode) != m {
		encode = make([][2]float64, m)
		for i := 0; i < m; i++ {
			encode[i] = [2]float64{0, float64(size[i] - 1)}
		}
	}

	decode, err := parseFloatPairs(ctx, f, st.Dict, "Decode")
	if err != nil || len(decode) != n {
		decode = make([][2]float64, n)
		copy(decode, rng)
	}

	raw, err := f.DecodeStream(ctx, st)
	if err != nil {
		return nil, err
	}

	totalSamples := totalPts * n
	table := unpackNormalizedSamples(raw, int(bps), totalSamples)

	return &func0{
		domain:  domain,
		rng:     rng,
		size:    size,
		encode:  encode,
		decode:  decode,
		table:   table,
		strides: strides,
	}, nil
}

func unpackNormalizedSamples(raw []byte, bps, count int) []float64 {
	out := make([]float64, count)
	maxVal := float64((uint64(1) << bps) - 1)
	if maxVal <= 0 {
		maxVal = 1
	}
	var bitPos int64
	bps64 := int64(bps)
	totalBits := int64(len(raw)) * 8
	for i := 0; i < count; i++ {
		if bitPos+bps64 > totalBits {
			break
		}
		var v uint64
		for b := int64(0); b < bps64; b++ {
			byteIdx := int((bitPos + b) >> 3)
			bitIdx := 7 - ((bitPos + b) & 7)
			if (raw[byteIdx]>>bitIdx)&1 != 0 {
				v = (v << 1) | 1
			} else {
				v <<= 1
			}
		}
		bitPos += bps64
		out[i] = float64(v) / maxVal
	}
	return out
}

func (fn *func0) DomainLen() int { return len(fn.domain) }
func (fn *func0) RangeLen() int  { return len(fn.rng) }

func (fn *func0) Eval(in []float64, out []float64) {
	m := len(fn.domain)
	n := len(fn.rng)
	var idx0 [8]int
	var idx1 [8]int
	var frac [8]float64

	for i := 0; i < m; i++ {
		x := 0.0
		if i < len(in) {
			x = in[i]
		}
		x = clampF64(x, fn.domain[i][0], fn.domain[i][1])
		e := interpLinear(x, fn.domain[i][0], fn.domain[i][1], fn.encode[i][0], fn.encode[i][1])
		e = clampF64(e, 0, float64(fn.size[i]-1))
		fl := math.Floor(e)
		i0 := int(fl)
		i1 := min(fn.size[i]-1, i0+1)
		idx0[i] = i0
		idx1[i] = i1
		frac[i] = e - fl
	}

	corners := 1 << m
	for j := 0; j < n && j < len(out); j++ {
		acc := 0.0
		for mask := 0; mask < corners; mask++ {
			w := 1.0
			flat := 0
			for d := 0; d < m; d++ {
				if (mask>>d)&1 != 0 {
					w *= frac[d]
					flat += idx1[d] * fn.strides[d]
				} else {
					w *= (1.0 - frac[d])
					flat += idx0[d] * fn.strides[d]
				}
			}
			sampleIdx := flat*n + j
			if sampleIdx >= 0 && sampleIdx < len(fn.table) {
				acc += w * fn.table[sampleIdx]
			}
		}
		y := fn.decode[j][0] + acc*(fn.decode[j][1]-fn.decode[j][0])
		out[j] = clampF64(y, fn.rng[j][0], fn.rng[j][1])
	}
}

// --- Type 2: Exponential Interpolation Function (ISO 32000-2 §7.10.3) ---

type func2 struct {
	domain [2]float64
	rng    [][2]float64
	c0     []float64
	c1     []float64
	exp    float64
}

func parseFunc2(ctx context.Context, f *cos.File, d cos.Dict, domain, rng [][2]float64) (Function, error) {
	nVal, ok := d.Get("N")
	if !ok {
		return nil, errors.New("native/color: Type 2 function missing /N")
	}
	nv, err := f.Resolve(ctx, nVal)
	if err != nil {
		return nil, err
	}
	expN, ok := cos.AsFloat(nv)
	if !ok {
		return nil, errors.New("native/color: Type 2 invalid /N")
	}

	c0, err := parseFloatSlice(ctx, f, d, "C0")
	if err != nil || len(c0) == 0 {
		c0 = []float64{0.0}
	}
	c1, err := parseFloatSlice(ctx, f, d, "C1")
	if err != nil || len(c1) == 0 {
		c1 = []float64{1.0}
	}
	nOut := max(len(c0), len(c1))
	for len(c0) < nOut {
		c0 = append(c0, 0)
	}
	for len(c1) < nOut {
		c1 = append(c1, 1)
	}
	if len(rng) > 0 && len(rng) < nOut {
		nOut = len(rng)
		c0 = c0[:nOut]
		c1 = c1[:nOut]
	}

	return &func2{
		domain: domain[0],
		rng:    rng,
		c0:     c0,
		c1:     c1,
		exp:    expN,
	}, nil
}

func (fn *func2) DomainLen() int { return 1 }
func (fn *func2) RangeLen() int  { return len(fn.c0) }

func (fn *func2) Eval(in []float64, out []float64) {
	x := 0.0
	if len(in) > 0 {
		x = in[0]
	}
	x = clampF64(x, fn.domain[0], fn.domain[1])
	var t float64
	if fn.exp == 1.0 {
		t = x
	} else if x <= 0 && fn.exp != math.Trunc(fn.exp) {
		t = 0
	} else {
		t = math.Pow(x, fn.exp)
	}
	if math.IsNaN(t) || math.IsInf(t, 0) {
		t = 0
	}
	for j := 0; j < len(fn.c0) && j < len(out); j++ {
		y := fn.c0[j] + t*(fn.c1[j]-fn.c0[j])
		if j < len(fn.rng) {
			y = clampF64(y, fn.rng[j][0], fn.rng[j][1])
		}
		out[j] = y
	}
}

// --- Type 3: Stitching Function (ISO 32000-2 §7.10.4) ---

type func3 struct {
	domain [2]float64
	rng    [][2]float64
	subs   []Function
	bounds []float64
	encode [][2]float64
	nOut   int
}

func parseFunc3(ctx context.Context, f *cos.File, d cos.Dict, domain, rng [][2]float64, profile native.Profile, depth int) (Function, error) {
	fVal, ok := d.Get("Functions")
	if !ok {
		return nil, errors.New("native/color: Type 3 missing /Functions")
	}
	fr, err := f.Resolve(ctx, fVal)
	if err != nil {
		return nil, err
	}
	fArr, ok := fr.(cos.Array)
	if !ok || len(fArr) == 0 {
		return nil, errors.New("native/color: Type 3 empty /Functions")
	}
	subs := make([]Function, len(fArr))
	nOut := 0
	for i, elem := range fArr {
		sf, err := ParseFunction(ctx, f, elem, profile, depth+1)
		if err != nil {
			return nil, err
		}
		subs[i] = sf
		if sf.RangeLen() > nOut {
			nOut = sf.RangeLen()
		}
	}
	bounds, _ := parseFloatSlice(ctx, f, d, "Bounds")
	encode, err := parseFloatPairs(ctx, f, d, "Encode")
	if err != nil || len(encode) != len(subs) {
		return nil, errors.New("native/color: Type 3 invalid /Encode")
	}
	if len(bounds) != len(subs)-1 {
		return nil, errors.New("native/color: Type 3 /Bounds length mismatch")
	}
	return &func3{
		domain: domain[0],
		rng:    rng,
		subs:   subs,
		bounds: bounds,
		encode: encode,
		nOut:   nOut,
	}, nil
}

func (fn *func3) DomainLen() int { return 1 }
func (fn *func3) RangeLen() int  { return fn.nOut }

func (fn *func3) Eval(in []float64, out []float64) {
	x := 0.0
	if len(in) > 0 {
		x = in[0]
	}
	x = clampF64(x, fn.domain[0], fn.domain[1])
	k := len(fn.subs) - 1
	for i, b := range fn.bounds {
		if x < b {
			k = i
			break
		}
	}
	a0 := fn.domain[0]
	if k > 0 {
		a0 = fn.bounds[k-1]
	}
	a1 := fn.domain[1]
	if k < len(fn.bounds) {
		a1 = fn.bounds[k]
	}
	xp := interpLinear(x, a0, a1, fn.encode[k][0], fn.encode[k][1])
	fn.subs[k].Eval([]float64{xp}, out)
	for j := 0; j < len(fn.rng) && j < len(out); j++ {
		out[j] = clampF64(out[j], fn.rng[j][0], fn.rng[j][1])
	}
}

// --- Type 4: PostScript Calculator Function (ISO 32000-2 §7.10.5) ---

type psNodeKind uint8

const (
	psNum psNodeKind = iota
	psBool
	psOp
	psBlock
)

type psNode struct {
	kind  psNodeKind
	num   float64
	isInt bool
	bval  bool
	op    string
	block []psNode
}

type psVal struct {
	num   float64
	isInt bool
	isB   bool
	bval  bool
	isBlk bool
	blk   []psNode
}

type func4 struct {
	domain [][2]float64
	rng    [][2]float64
	prog   []psNode
}

// ParseType4Function parses a Type 4 PostScript calculator stream `{ ... }` into
// a bounded AST ready for stack-safe evaluation.
func ParseType4Function(raw []byte, domain, rng [][2]float64) (Function, error) {
	if len(rng) == 0 {
		return nil, errors.New("native/color: Type 4 function requires /Range")
	}
	tokens, err := tokenizePSCalc(raw)
	if err != nil {
		return nil, err
	}
	pos := 0
	if len(tokens) == 0 || tokens[0] != "{" {
		return nil, errors.New("native/color: Type 4 stream must start with '{'")
	}
	pos++
	prog, err := parsePSBlock(tokens, &pos, 0)
	if err != nil {
		return nil, err
	}
	return &func4{
		domain: domain,
		rng:    rng,
		prog:   prog,
	}, nil
}

func tokenizePSCalc(src []byte) ([]string, error) {
	var out []string
	i := 0
	for i < len(src) {
		c := src[i]
		if c == ' ' || c == '\t' || c == '\r' || c == '\n' || c == '\f' || c == 0 {
			i++
			continue
		}
		if c == '%' {
			for i < len(src) && src[i] != '\n' && src[i] != '\r' {
				i++
			}
			continue
		}
		if c == '{' || c == '}' {
			out = append(out, string(c))
			i++
			if len(out) > 8192 {
				return nil, errors.New("native/color: Type 4 token count exceeded")
			}
			continue
		}
		start := i
		for i < len(src) {
			b := src[i]
			if b == ' ' || b == '\t' || b == '\r' || b == '\n' || b == '\f' || b == 0 || b == '{' || b == '}' || b == '%' {
				break
			}
			i++
		}
		out = append(out, string(src[start:i]))
		if len(out) > 8192 {
			return nil, errors.New("native/color: Type 4 token count exceeded")
		}
	}
	return out, nil
}

func parsePSBlock(tokens []string, pos *int, depth int) ([]psNode, error) {
	if depth > 16 {
		return nil, errors.New("native/color: Type 4 block nesting exceeded")
	}
	var nodes []psNode
	for *pos < len(tokens) {
		tok := tokens[*pos]
		*pos++
		if tok == "}" {
			return nodes, nil
		}
		if tok == "{" {
			sub, err := parsePSBlock(tokens, pos, depth+1)
			if err != nil {
				return nil, err
			}
			nodes = append(nodes, psNode{kind: psBlock, block: sub})
			continue
		}
		if tok == "true" {
			nodes = append(nodes, psNode{kind: psBool, bval: true})
			continue
		}
		if tok == "false" {
			nodes = append(nodes, psNode{kind: psBool, bval: false})
			continue
		}
		if iv, err := strconv.ParseInt(tok, 10, 64); err == nil {
			nodes = append(nodes, psNode{kind: psNum, num: float64(iv), isInt: true})
			continue
		}
		if fv, err := strconv.ParseFloat(tok, 64); err == nil && !math.IsNaN(fv) && !math.IsInf(fv, 0) {
			nodes = append(nodes, psNode{kind: psNum, num: fv})
			continue
		}
		if !allowedType4Ops[tok] {
			return nil, fmt.Errorf("native/color: disallowed Type 4 operator %q", tok)
		}
		nodes = append(nodes, psNode{kind: psOp, op: tok})
	}
	return nil, errors.New("native/color: unterminated '{' in Type 4 function")
}

var allowedType4Ops = map[string]bool{
	"abs": true, "add": true, "atan": true, "ceiling": true, "cos": true,
	"cvi": true, "cvr": true, "div": true, "exp": true, "floor": true,
	"idiv": true, "ln": true, "log": true, "mod": true, "mul": true,
	"neg": true, "round": true, "sin": true, "sqrt": true, "sub": true,
	"truncate": true, "and": true, "bitshift": true, "eq": true, "ge": true,
	"gt": true, "le": true, "lt": true, "ne": true, "not": true, "or": true,
	"xor": true, "if": true, "ifelse": true, "copy": true, "dup": true,
	"exch": true, "index": true, "pop": true, "roll": true,
}

func (fn *func4) DomainLen() int { return len(fn.domain) }
func (fn *func4) RangeLen() int  { return len(fn.rng) }

func (fn *func4) Eval(in []float64, out []float64) {
	var stackBuf [128]psVal
	vm := psVM{stack: stackBuf[:0]}
	for i := 0; i < len(fn.domain); i++ {
		x := 0.0
		if i < len(in) {
			x = in[i]
		}
		x = clampF64(x, fn.domain[i][0], fn.domain[i][1])
		vm.pushNum(x, false)
	}
	vm.run(fn.prog, 0)

	// Outputs are popped from the stack in reverse order (top of stack = out[n-1])
	n := len(fn.rng)
	start := max(0, len(vm.stack)-n)
	for j := 0; j < n && j < len(out); j++ {
		v := 0.0
		si := start + j
		if si < len(vm.stack) {
			v = vm.stack[si].num
		}
		if math.IsNaN(v) || math.IsInf(v, 0) {
			v = 0
		}
		out[j] = clampF64(v, fn.rng[j][0], fn.rng[j][1])
	}
}

type psVM struct {
	stack []psVal
	steps int
}

func (vm *psVM) push(v psVal) {
	if len(vm.stack) < 128 {
		vm.stack = append(vm.stack, v)
	}
}

func (vm *psVM) pushNum(v float64, isInt bool) {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		v = 0
	}
	vm.push(psVal{num: v, isInt: isInt})
}

func (vm *psVM) pushBool(b bool) {
	vm.push(psVal{isB: true, bval: b})
}

func (vm *psVM) pop() (psVal, bool) {
	if len(vm.stack) == 0 {
		return psVal{}, false
	}
	v := vm.stack[len(vm.stack)-1]
	vm.stack = vm.stack[:len(vm.stack)-1]
	return v, true
}

func (vm *psVM) run(nodes []psNode, depth int) {
	if depth > 16 {
		return
	}
	for _, nd := range nodes {
		vm.steps++
		if vm.steps > 4096 {
			return
		}
		switch nd.kind {
		case psNum:
			vm.pushNum(nd.num, nd.isInt)
		case psBool:
			vm.pushBool(nd.bval)
		case psBlock:
			vm.push(psVal{isBlk: true, blk: nd.block})
		case psOp:
			vm.execOp(nd.op, depth)
		}
	}
}

func (vm *psVM) execOp(op string, depth int) {
	switch op {
	case "add":
		b, ok2 := vm.pop()
		a, ok1 := vm.pop()
		if ok1 && ok2 {
			vm.pushNum(a.num+b.num, a.isInt && b.isInt)
		}
	case "sub":
		b, ok2 := vm.pop()
		a, ok1 := vm.pop()
		if ok1 && ok2 {
			vm.pushNum(a.num-b.num, a.isInt && b.isInt)
		}
	case "mul":
		b, ok2 := vm.pop()
		a, ok1 := vm.pop()
		if ok1 && ok2 {
			vm.pushNum(a.num*b.num, a.isInt && b.isInt)
		}
	case "div":
		b, ok2 := vm.pop()
		a, ok1 := vm.pop()
		if ok1 && ok2 {
			if b.num != 0 {
				vm.pushNum(a.num/b.num, false)
			} else {
				vm.pushNum(0, false)
			}
		}
	case "idiv":
		b, ok2 := vm.pop()
		a, ok1 := vm.pop()
		if ok1 && ok2 {
			bi := int64(b.num)
			if bi != 0 {
				vm.pushNum(float64(int64(a.num)/bi), true)
			} else {
				vm.pushNum(0, true)
			}
		}
	case "mod":
		b, ok2 := vm.pop()
		a, ok1 := vm.pop()
		if ok1 && ok2 {
			bi := int64(b.num)
			if bi != 0 {
				vm.pushNum(float64(int64(a.num)%bi), true)
			} else {
				vm.pushNum(0, true)
			}
		}
	case "neg":
		if a, ok := vm.pop(); ok {
			vm.pushNum(-a.num, a.isInt)
		}
	case "abs":
		if a, ok := vm.pop(); ok {
			vm.pushNum(math.Abs(a.num), a.isInt)
		}
	case "ceiling":
		if a, ok := vm.pop(); ok {
			vm.pushNum(math.Ceil(a.num), a.isInt)
		}
	case "floor":
		if a, ok := vm.pop(); ok {
			vm.pushNum(math.Floor(a.num), a.isInt)
		}
	case "round":
		if a, ok := vm.pop(); ok {
			vm.pushNum(math.Floor(a.num+0.5), a.isInt)
		}
	case "truncate":
		if a, ok := vm.pop(); ok {
			vm.pushNum(math.Trunc(a.num), a.isInt)
		}
	case "sqrt":
		if a, ok := vm.pop(); ok {
			vm.pushNum(math.Sqrt(max(0, a.num)), false)
		}
	case "sin":
		if a, ok := vm.pop(); ok {
			vm.pushNum(math.Sin(a.num*math.Pi/180.0), false)
		}
	case "cos":
		if a, ok := vm.pop(); ok {
			vm.pushNum(math.Cos(a.num*math.Pi/180.0), false)
		}
	case "atan":
		den, ok2 := vm.pop()
		num, ok1 := vm.pop()
		if ok1 && ok2 {
			deg := math.Atan2(num.num, den.num) * 180.0 / math.Pi
			if deg < 0 {
				deg += 360.0
			}
			vm.pushNum(deg, false)
		}
	case "exp":
		e, ok2 := vm.pop()
		base, ok1 := vm.pop()
		if ok1 && ok2 {
			vm.pushNum(math.Pow(base.num, e.num), false)
		}
	case "ln":
		if a, ok := vm.pop(); ok && a.num > 0 {
			vm.pushNum(math.Log(a.num), false)
		} else {
			vm.pushNum(0, false)
		}
	case "log":
		if a, ok := vm.pop(); ok && a.num > 0 {
			vm.pushNum(math.Log10(a.num), false)
		} else {
			vm.pushNum(0, false)
		}
	case "cvi":
		if a, ok := vm.pop(); ok {
			vm.pushNum(math.Trunc(a.num), true)
		}
	case "cvr":
		if a, ok := vm.pop(); ok {
			vm.pushNum(a.num, false)
		}
	case "eq":
		b, ok2 := vm.pop()
		a, ok1 := vm.pop()
		if ok1 && ok2 {
			if a.isB && b.isB {
				vm.pushBool(a.bval == b.bval)
			} else {
				vm.pushBool(a.num == b.num)
			}
		}
	case "ne":
		b, ok2 := vm.pop()
		a, ok1 := vm.pop()
		if ok1 && ok2 {
			if a.isB && b.isB {
				vm.pushBool(a.bval != b.bval)
			} else {
				vm.pushBool(a.num != b.num)
			}
		}
	case "gt":
		b, ok2 := vm.pop()
		a, ok1 := vm.pop()
		if ok1 && ok2 {
			vm.pushBool(a.num > b.num)
		}
	case "ge":
		b, ok2 := vm.pop()
		a, ok1 := vm.pop()
		if ok1 && ok2 {
			vm.pushBool(a.num >= b.num)
		}
	case "lt":
		b, ok2 := vm.pop()
		a, ok1 := vm.pop()
		if ok1 && ok2 {
			vm.pushBool(a.num < b.num)
		}
	case "le":
		b, ok2 := vm.pop()
		a, ok1 := vm.pop()
		if ok1 && ok2 {
			vm.pushBool(a.num <= b.num)
		}
	case "and":
		b, ok2 := vm.pop()
		a, ok1 := vm.pop()
		if ok1 && ok2 {
			if a.isB && b.isB {
				vm.pushBool(a.bval && b.bval)
			} else {
				vm.pushNum(float64(int64(a.num)&int64(b.num)), true)
			}
		}
	case "or":
		b, ok2 := vm.pop()
		a, ok1 := vm.pop()
		if ok1 && ok2 {
			if a.isB && b.isB {
				vm.pushBool(a.bval || b.bval)
			} else {
				vm.pushNum(float64(int64(a.num)|int64(b.num)), true)
			}
		}
	case "xor":
		b, ok2 := vm.pop()
		a, ok1 := vm.pop()
		if ok1 && ok2 {
			if a.isB && b.isB {
				vm.pushBool(a.bval != b.bval)
			} else {
				vm.pushNum(float64(int64(a.num)^int64(b.num)), true)
			}
		}
	case "not":
		if a, ok := vm.pop(); ok {
			if a.isB {
				vm.pushBool(!a.bval)
			} else {
				vm.pushNum(float64(^int64(a.num)), true)
			}
		}
	case "bitshift":
		shift, ok2 := vm.pop()
		val, ok1 := vm.pop()
		if ok1 && ok2 {
			sh := int(shift.num)
			u := uint64(int64(val.num))
			if sh >= 0 && sh < 64 {
				vm.pushNum(float64(int64(u<<sh)), true)
			} else if sh < 0 && -sh < 64 {
				vm.pushNum(float64(int64(u>>(-sh))), true)
			} else {
				vm.pushNum(0, true)
			}
		}
	case "if":
		proc, ok2 := vm.pop()
		cond, ok1 := vm.pop()
		if ok1 && ok2 && cond.isB && cond.bval && proc.isBlk {
			vm.run(proc.blk, depth+1)
		}
	case "ifelse":
		procF, ok3 := vm.pop()
		procT, ok2 := vm.pop()
		cond, ok1 := vm.pop()
		if ok1 && ok2 && ok3 && cond.isB {
			if cond.bval && procT.isBlk {
				vm.run(procT.blk, depth+1)
			} else if !cond.bval && procF.isBlk {
				vm.run(procF.blk, depth+1)
			}
		}
	case "pop":
		_, _ = vm.pop()
	case "exch":
		if len(vm.stack) >= 2 {
			n := len(vm.stack)
			vm.stack[n-1], vm.stack[n-2] = vm.stack[n-2], vm.stack[n-1]
		}
	case "dup":
		if len(vm.stack) >= 1 {
			vm.push(vm.stack[len(vm.stack)-1])
		}
	case "copy":
		if cntV, ok := vm.pop(); ok {
			k := int(cntV.num)
			if k > 0 && k <= len(vm.stack) && len(vm.stack)+k <= 128 {
				base := len(vm.stack) - k
				for i := 0; i < k; i++ {
					vm.push(vm.stack[base+i])
				}
			}
		}
	case "index":
		if idxV, ok := vm.pop(); ok {
			k := int(idxV.num)
			pos := len(vm.stack) - 1 - k
			if k >= 0 && pos >= 0 && pos < len(vm.stack) {
				vm.push(vm.stack[pos])
			}
		}
	case "roll":
		jV, ok2 := vm.pop()
		nV, ok1 := vm.pop()
		if ok1 && ok2 {
			n := int(nV.num)
			j := int(jV.num)
			if n > 1 && n <= len(vm.stack) {
				sub := vm.stack[len(vm.stack)-n:]
				shift := ((j % n) + n) % n
				if shift != 0 {
					var tmp [128]psVal
					for i := 0; i < n; i++ {
						tmp[(i+shift)%n] = sub[i]
					}
					copy(sub, tmp[:n])
				}
			}
		}
	}
}

func parseFloatPairs(ctx context.Context, f *cos.File, d cos.Dict, key string) ([][2]float64, error) {
	vals, err := parseFloatSlice(ctx, f, d, key)
	if err != nil {
		return nil, err
	}
	if len(vals)%2 != 0 {
		return nil, errors.New("native/color: odd-length pair array")
	}
	out := make([][2]float64, len(vals)/2)
	for i := range out {
		out[i] = [2]float64{vals[2*i], vals[2*i+1]}
	}
	return out, nil
}

func parseFloatSlice(ctx context.Context, f *cos.File, d cos.Dict, key string) ([]float64, error) {
	v, ok := d.Get(key)
	if !ok {
		return nil, errors.New("missing key")
	}
	rv, err := f.Resolve(ctx, v)
	if err != nil {
		return nil, err
	}
	arr, ok := rv.(cos.Array)
	if !ok {
		return nil, errors.New("not an array")
	}
	out := make([]float64, 0, len(arr))
	for _, elem := range arr {
		er, err := f.Resolve(ctx, elem)
		if err != nil {
			return nil, err
		}
		fv, ok := cos.AsFloat(er)
		if !ok {
			return nil, errors.New("non-numeric array element")
		}
		out = append(out, fv)
	}
	return out, nil
}

func clampF64(v, lo, hi float64) float64 {
	if lo > hi {
		lo, hi = hi, lo
	}
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

func interpLinear(x, x0, x1, y0, y1 float64) float64 {
	if x1 == x0 {
		return y0
	}
	return y0 + (x-x0)*(y1-y0)/(x1-x0)
}
