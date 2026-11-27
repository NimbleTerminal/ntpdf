// Copyright (c) 2026 Neomantra Corp
// SPDX-License-Identifier: MIT

package font

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"nimbleterminal.dev/ntpdf/native/displaylist"
)

// Type1Font represents a parsed PostScript Type 1 font program (.pfa or .pfb).
type Type1Font struct {
	FontMatrix  displaylist.Matrix
	Encoding    [256]string
	HasEncoding bool
	Subrs       [][]byte
	CharStrings map[string][]byte
	GlyphOrder  []string
	nameToGID   map[string]uint32
}

// ParseType1 parses a PDF /FontFile PostScript Type 1 stream (PFB or PFA),
// decrypts the eexec private dictionary and CharStrings, and prepares glyph
// outlines for evaluation.
func ParseType1(raw []byte) (*Type1Font, error) {
	if len(raw) < 16 {
		return nil, errors.New("native/font: Type 1 stream too short")
	}

	asciiPart, eexecRaw, err := splitType1Segments(raw)
	if err != nil {
		return nil, err
	}

	t1 := &Type1Font{
		FontMatrix:  displaylist.Matrix{0.001, 0, 0, 0.001, 0, 0},
		CharStrings: make(map[string][]byte),
		nameToGID:   make(map[string]uint32),
	}
	parseType1PublicHeader(asciiPart, t1)

	privPlain := decryptType1Eexec(eexecRaw)
	if err := parseType1Private(privPlain, t1); err != nil {
		return nil, err
	}
	if len(t1.CharStrings) == 0 {
		return nil, errors.New("native/font: Type 1 font contains no CharStrings")
	}
	return t1, nil
}

func splitType1Segments(raw []byte) (asciiPart, eexecPart []byte, err error) {
	// PFB format starts with 0x80 segment markers
	if raw[0] == 0x80 && len(raw) >= 6 && (raw[1] == 1 || raw[1] == 2) {
		pos := 0
		var asciiBuf, binBuf bytes.Buffer
		for pos+2 <= len(raw) && raw[pos] == 0x80 {
			segType := raw[pos+1]
			if segType == 3 {
				break
			}
			if pos+6 > len(raw) {
				return nil, nil, errors.New("native/font: truncated PFB segment header")
			}
			segLen := int(binary.LittleEndian.Uint32(raw[pos+2 : pos+6]))
			pos += 6
			if segLen < 0 || pos+segLen > len(raw) {
				return nil, nil, errors.New("native/font: PFB segment length out of bounds")
			}
			chunk := raw[pos : pos+segLen]
			pos += segLen
			if segType == 1 {
				if binBuf.Len() == 0 {
					asciiBuf.Write(chunk)
				}
			} else if segType == 2 {
				binBuf.Write(chunk)
			}
		}
		if binBuf.Len() > 0 {
			return asciiBuf.Bytes(), binBuf.Bytes(), nil
		}
	}

	// PFA format: locate `eexec` keyword
	idx := bytes.Index(raw, []byte("eexec"))
	if idx < 0 {
		return nil, nil, errors.New("native/font: Type 1 stream missing eexec")
	}
	head := raw[:idx]
	rest := raw[idx+len("eexec"):]
	for len(rest) > 0 && isPSWhite(rest[0]) {
		rest = rest[1:]
	}
	// Determine whether eexec body is ASCII hex or binary: check first 16 non-whitespace bytes
	isHex := true
	checked := 0
	for i := 0; i < len(rest) && checked < 16; i++ {
		if isPSWhite(rest[i]) {
			continue
		}
		if hexDigitVal(rest[i]) < 0 {
			isHex = false
			break
		}
		checked++
	}
	if checked < 8 {
		isHex = false
	}
	if !isHex {
		return head, rest, nil
	}

	var decoded []byte
	hi := -1
	for i := 0; i < len(rest); i++ {
		b := rest[i]
		if isPSWhite(b) {
			continue
		}
		n := hexDigitVal(b)
		if n < 0 {
			break
		}
		if hi < 0 {
			hi = n
		} else {
			decoded = append(decoded, byte((hi<<4)|n))
			hi = -1
		}
	}
	return head, decoded, nil
}

func decryptType1Eexec(cipher []byte) []byte {
	plain := decryptType1Bytes(cipher, 55665)
	if len(plain) <= 4 {
		return nil
	}
	return plain[4:]
}

func decryptType1Bytes(cipher []byte, r uint16) []byte {
	const (
		c1 uint16 = 52845
		c2 uint16 = 22719
	)
	out := make([]byte, len(cipher))
	for i, c := range cipher {
		out[i] = c ^ byte(r>>8)
		r = (uint16(c)+r)*c1 + c2
	}
	return out
}

func parseType1PublicHeader(src []byte, t1 *Type1Font) {
	text := string(src)
	if idx := strings.Index(text, "/FontMatrix"); idx >= 0 {
		rem := text[idx+len("/FontMatrix"):]
		if lb := strings.IndexByte(rem, '['); lb >= 0 {
			if rb := strings.IndexByte(rem[lb:], ']'); rb > 0 {
				fields := strings.Fields(rem[lb+1 : lb+rb])
				if len(fields) == 6 {
					var m displaylist.Matrix
					ok := true
					for i := 0; i < 6; i++ {
						v, err := strconv.ParseFloat(fields[i], 64)
						if err != nil {
							ok = false
							break
						}
						m[i] = v
					}
					if ok {
						t1.FontMatrix = m
					}
				}
			}
		}
	}
	if strings.Contains(text, "/Encoding StandardEncoding def") {
		std := NewEncoding("StandardEncoding")
		t1.Encoding = std.Names
		t1.HasEncoding = true
		return
	}
	// Parse `dup <code> /<name> put` entries
	tokens := strings.Fields(text)
	for i := 0; i+3 < len(tokens); i++ {
		if tokens[i] == "dup" && strings.HasPrefix(tokens[i+2], "/") && tokens[i+3] == "put" {
			if code, err := strconv.Atoi(tokens[i+1]); err == nil && code >= 0 && code < 256 {
				t1.Encoding[code] = tokens[i+2][1:]
				t1.HasEncoding = true
			}
		}
	}
}

func parseType1Private(src []byte, t1 *Type1Font) error {
	lenIV := 4
	if idx := bytes.Index(src, []byte("/lenIV")); idx >= 0 {
		tok, _ := nextPSToken(src, idx+len("/lenIV"))
		if v, err := strconv.Atoi(tok); err == nil && v >= -1 && v <= 32 {
			lenIV = v
		}
	}

	decryptCS := func(raw []byte) []byte {
		if lenIV < 0 {
			cp := make([]byte, len(raw))
			copy(cp, raw)
			return cp
		}
		dec := decryptType1Bytes(raw, 4330)
		if len(dec) <= lenIV {
			return nil
		}
		return dec[lenIV:]
	}

	// Parse /Subrs if present
	if idx := bytes.Index(src, []byte("/Subrs")); idx >= 0 {
		cntTok, pos := nextPSToken(src, idx+len("/Subrs"))
		if nSubrs, err := strconv.Atoi(cntTok); err == nil && nSubrs > 0 && nSubrs <= 65536 {
			t1.Subrs = make([][]byte, nSubrs)
			for pos < len(src) {
				tok, nextPos := nextPSToken(src, pos)
				pos = nextPos
				if tok == "" || tok == "/CharStrings" {
					break
				}
				if tok == "dup" {
					idxStr, p1 := nextPSToken(src, pos)
					lenStr, p2 := nextPSToken(src, p1)
					rdTok, p3 := nextPSToken(src, p2)
					pos = p3
					subIdx, e1 := strconv.Atoi(idxStr)
					byteLen, e2 := strconv.Atoi(lenStr)
					if e1 == nil && e2 == nil && subIdx >= 0 && subIdx < len(t1.Subrs) && byteLen >= 0 && isRDToken(rdTok) {
						// Exactly one whitespace byte follows RD / -|
						if pos < len(src) && isPSWhite(src[pos]) {
							pos++
						}
						if pos+byteLen <= len(src) {
							t1.Subrs[subIdx] = decryptCS(src[pos : pos+byteLen])
							pos += byteLen
						}
					}
				}
			}
		}
	}

	// Parse /CharStrings
	csIdx := bytes.Index(src, []byte("/CharStrings"))
	if csIdx < 0 {
		return errors.New("native/font: Type 1 private dict missing /CharStrings")
	}
	_, pos := nextPSToken(src, csIdx+len("/CharStrings"))
	// Ensure `.notdef` is GID 0 when encountered
	t1.GlyphOrder = append(t1.GlyphOrder, ".notdef")
	t1.nameToGID[".notdef"] = 0

	for pos < len(src) && len(t1.CharStrings) < 65536 {
		tok, nextPos := nextPSToken(src, pos)
		pos = nextPos
		if tok == "" || tok == "end" {
			break
		}
		if !strings.HasPrefix(tok, "/") {
			continue
		}
		gname := tok[1:]
		lenStr, p1 := nextPSToken(src, pos)
		rdTok, p2 := nextPSToken(src, p1)
		pos = p2
		byteLen, err := strconv.Atoi(lenStr)
		if err != nil || byteLen < 0 || !isRDToken(rdTok) {
			continue
		}
		if pos < len(src) && isPSWhite(src[pos]) {
			pos++
		}
		if pos+byteLen > len(src) {
			break
		}
		t1.CharStrings[gname] = decryptCS(src[pos : pos+byteLen])
		if _, exists := t1.nameToGID[gname]; !exists {
			gid := uint32(len(t1.GlyphOrder))
			t1.GlyphOrder = append(t1.GlyphOrder, gname)
			t1.nameToGID[gname] = gid
		}
		pos += byteLen
	}
	return nil
}

// GIDByName returns the internal glyph index for glyph name.
func (t1 *Type1Font) GIDByName(name string) (uint32, bool) {
	gid, ok := t1.nameToGID[name]
	return gid, ok
}

// OutlineByGID interprets the Type 1 CharString for gid and returns its vector
// displaylist.Path and horizontal advance width (in Type 1 font units, usually 1/1000 em).
func (t1 *Type1Font) OutlineByGID(gid uint32) (displaylist.Path, float64, error) {
	if int(gid) >= len(t1.GlyphOrder) {
		return displaylist.Path{}, 0, nil
	}
	name := t1.GlyphOrder[gid]
	return t1.OutlineByName(name, 0)
}

func (t1 *Type1Font) OutlineByName(name string, seacDepth int) (displaylist.Path, float64, error) {
	if seacDepth > 2 {
		return displaylist.Path{}, 0, nil
	}
	cs, ok := t1.CharStrings[name]
	if !ok {
		return displaylist.Path{}, 0, nil
	}
	vm := &t1VM{
		font:      t1,
		seacDepth: seacDepth,
	}
	if err := vm.exec(cs, 0); err != nil {
		return displaylist.Path{}, 0, err
	}
	return vm.path, vm.width, nil
}

type t1VM struct {
	font       *Type1Font
	stack      []float64
	psStack    []float64
	path       displaylist.Path
	curX, curY float64
	width      float64
	inSub      bool
	flexMode   bool
	flexPts    []displaylist.Point
	seacDepth  int
	ops        int
}

func (vm *t1VM) push(v float64) {
	if len(vm.stack) < 64 {
		vm.stack = append(vm.stack, v)
	}
}

func (vm *t1VM) clear() { vm.stack = vm.stack[:0] }

func (vm *t1VM) moveTo(x, y float64) {
	vm.curX, vm.curY = x, y
	if vm.flexMode {
		vm.flexPts = append(vm.flexPts, displaylist.Point{X: x, Y: y})
		return
	}
	vm.path.MoveTo(displaylist.Point{X: x, Y: y})
	vm.inSub = true
}

func (vm *t1VM) lineTo(x, y float64) {
	vm.curX, vm.curY = x, y
	vm.path.LineTo(displaylist.Point{X: x, Y: y})
}

func (vm *t1VM) curveTo(x1, y1, x2, y2, x3, y3 float64) {
	vm.curX, vm.curY = x3, y3
	vm.path.CubicTo(
		displaylist.Point{X: x1, Y: y1},
		displaylist.Point{X: x2, Y: y2},
		displaylist.Point{X: x3, Y: y3},
	)
}

func (vm *t1VM) exec(code []byte, depth int) error {
	if depth > 16 {
		return errors.New("native/font: Type 1 subroutine depth exceeded")
	}
	i := 0
	for i < len(code) {
		vm.ops++
		if vm.ops > 16384 {
			return errors.New("native/font: Type 1 charstring op budget exceeded")
		}
		b := code[i]
		i++
		switch {
		case b >= 32 && b <= 246:
			vm.push(float64(int(b) - 139))
		case b >= 247 && b <= 250:
			if i >= len(code) {
				return nil
			}
			b2 := code[i]
			i++
			vm.push(float64((int(b)-247)*256 + int(b2) + 108))
		case b >= 251 && b <= 254:
			if i >= len(code) {
				return nil
			}
			b2 := code[i]
			i++
			vm.push(float64(-(int(b)-251)*256 - int(b2) - 108))
		case b == 255:
			if i+4 > len(code) {
				return nil
			}
			iv := int32(binary.BigEndian.Uint32(code[i : i+4]))
			i += 4
			vm.push(float64(iv))

		case b == 1, b == 3: // hstem, vstem
			vm.clear()

		case b == 4: // vmoveto
			if len(vm.stack) >= 1 {
				vm.moveTo(vm.curX, vm.curY+vm.stack[0])
			}
			vm.clear()

		case b == 5: // rlineto
			for j := 0; j+1 < len(vm.stack); j += 2 {
				vm.lineTo(vm.curX+vm.stack[j], vm.curY+vm.stack[j+1])
			}
			vm.clear()

		case b == 6: // hlineto
			for j := 0; j < len(vm.stack); j++ {
				if j%2 == 0 {
					vm.lineTo(vm.curX+vm.stack[j], vm.curY)
				} else {
					vm.lineTo(vm.curX, vm.curY+vm.stack[j])
				}
			}
			vm.clear()

		case b == 7: // vlineto
			for j := 0; j < len(vm.stack); j++ {
				if j%2 == 0 {
					vm.lineTo(vm.curX, vm.curY+vm.stack[j])
				} else {
					vm.lineTo(vm.curX+vm.stack[j], vm.curY)
				}
			}
			vm.clear()

		case b == 8: // rrcurveto
			for j := 0; j+5 < len(vm.stack); j += 6 {
				x1 := vm.curX + vm.stack[j]
				y1 := vm.curY + vm.stack[j+1]
				x2 := x1 + vm.stack[j+2]
				y2 := y1 + vm.stack[j+3]
				x3 := x2 + vm.stack[j+4]
				y3 := y2 + vm.stack[j+5]
				vm.curveTo(x1, y1, x2, y2, x3, y3)
			}
			vm.clear()

		case b == 9: // closepath
			if vm.inSub {
				vm.path.Close()
			}
			vm.clear()

		case b == 10: // callsubr
			if len(vm.stack) >= 1 {
				subIdx := int(vm.stack[len(vm.stack)-1])
				vm.stack = vm.stack[:len(vm.stack)-1]
				if subIdx >= 0 && subIdx < len(vm.font.Subrs) && vm.font.Subrs[subIdx] != nil {
					if err := vm.exec(vm.font.Subrs[subIdx], depth+1); err != nil {
						return err
					}
				}
			}

		case b == 11: // return
			return nil

		case b == 13: // hsbw
			if len(vm.stack) >= 2 {
				vm.curX = vm.stack[0]
				vm.curY = 0
				vm.width = vm.stack[1]
			}
			vm.clear()

		case b == 14: // endchar
			vm.clear()
			return nil

		case b == 21: // rmoveto
			if len(vm.stack) >= 2 {
				vm.moveTo(vm.curX+vm.stack[0], vm.curY+vm.stack[1])
			}
			vm.clear()

		case b == 22: // hmoveto
			if len(vm.stack) >= 1 {
				vm.moveTo(vm.curX+vm.stack[0], vm.curY)
			}
			vm.clear()

		case b == 30: // vhcurveto
			if len(vm.stack) >= 4 {
				x1, y1 := vm.curX, vm.curY+vm.stack[0]
				x2, y2 := x1+vm.stack[1], y1+vm.stack[2]
				x3, y3 := x2+vm.stack[3], y2
				vm.curveTo(x1, y1, x2, y2, x3, y3)
			}
			vm.clear()

		case b == 31: // hvcurveto
			if len(vm.stack) >= 4 {
				x1, y1 := vm.curX+vm.stack[0], vm.curY
				x2, y2 := x1+vm.stack[1], y1+vm.stack[2]
				x3, y3 := x2, y2+vm.stack[3]
				vm.curveTo(x1, y1, x2, y2, x3, y3)
			}
			vm.clear()

		case b == 12: // two-byte escape command
			if i >= len(code) {
				return nil
			}
			b2 := code[i]
			i++
			switch b2 {
			case 0, 1, 2: // dotsection, vstem3, hstem3
				vm.clear()
			case 6: // seac: asb adx ady bchar achar
				if len(vm.stack) >= 5 {
					asb := vm.stack[0]
					adx := vm.stack[1]
					ady := vm.stack[2]
					bchar := byte(int(vm.stack[3]) & 0xFF)
					achar := byte(int(vm.stack[4]) & 0xFF)
					std := NewEncoding("StandardEncoding")
					if bName := std.Names[bchar]; bName != "" {
						bp, _, _ := vm.font.OutlineByName(bName, vm.seacDepth+1)
						appendTranslatedPath(&vm.path, bp, 0, 0)
					}
					if aName := std.Names[achar]; aName != "" {
						ap, _, _ := vm.font.OutlineByName(aName, vm.seacDepth+1)
						appendTranslatedPath(&vm.path, ap, adx-asb, ady)
					}
				}
				vm.clear()
				return nil
			case 7: // sbw: sbx sby wx wy
				if len(vm.stack) >= 4 {
					vm.curX = vm.stack[0]
					vm.curY = vm.stack[1]
					vm.width = vm.stack[2]
				}
				vm.clear()
			case 12: // div
				if len(vm.stack) >= 2 {
					den := vm.stack[len(vm.stack)-1]
					num := vm.stack[len(vm.stack)-2]
					vm.stack = vm.stack[:len(vm.stack)-2]
					if den != 0 {
						vm.push(num / den)
					} else {
						vm.push(0)
					}
				}
			case 16: // callothersubr (Flex support)
				if len(vm.stack) >= 2 {
					otherIdx := int(vm.stack[len(vm.stack)-1])
					nArgs := int(vm.stack[len(vm.stack)-2])
					vm.stack = vm.stack[:len(vm.stack)-2]
					switch otherIdx {
					case 1:
						vm.flexMode = true
						vm.flexPts = vm.flexPts[:0]
					case 0:
						vm.flexMode = false
						if len(vm.flexPts) >= 7 {
							p := vm.flexPts
							vm.curveTo(p[1].X, p[1].Y, p[2].X, p[2].Y, p[3].X, p[3].Y)
							vm.curveTo(p[4].X, p[4].Y, p[5].X, p[5].Y, p[6].X, p[6].Y)
						}
						if nArgs >= 2 && len(vm.stack) >= 2 {
							epY := vm.stack[len(vm.stack)-1]
							epX := vm.stack[len(vm.stack)-2]
							vm.psStack = append(vm.psStack, epY, epX)
						}
					case 3:
						vm.psStack = append(vm.psStack, 3)
					}
					if nArgs > 0 && nArgs <= len(vm.stack) {
						vm.stack = vm.stack[:len(vm.stack)-nArgs]
					}
				}
			case 17: // pop from PS stack
				if len(vm.psStack) > 0 {
					v := vm.psStack[len(vm.psStack)-1]
					vm.psStack = vm.psStack[:len(vm.psStack)-1]
					vm.push(v)
				} else {
					vm.push(0)
				}
			case 33: // setcurrentpoint
				if len(vm.stack) >= 2 {
					vm.curX = vm.stack[0]
					vm.curY = vm.stack[1]
				}
				vm.clear()
			default:
				vm.clear()
			}
		default:
			vm.clear()
		}
	}
	return nil
}

func appendTranslatedPath(dst *displaylist.Path, src displaylist.Path, dx, dy float64) {
	dst.Verbs = append(dst.Verbs, src.Verbs...)
	for _, p := range src.Points {
		dst.Points = append(dst.Points, displaylist.Point{X: p.X + dx, Y: p.Y + dy})
	}
}

func nextPSToken(src []byte, pos int) (string, int) {
	for pos < len(src) {
		if isPSWhite(src[pos]) {
			pos++
			continue
		}
		if src[pos] == '%' {
			for pos < len(src) && src[pos] != '\n' && src[pos] != '\r' {
				pos++
			}
			continue
		}
		break
	}
	if pos >= len(src) {
		return "", pos
	}
	start := pos
	if src[pos] == '/' {
		pos++
	}
	for pos < len(src) && !isPSWhite(src[pos]) && src[pos] != '/' && src[pos] != '[' && src[pos] != ']' && src[pos] != '{' && src[pos] != '}' {
		pos++
	}
	if pos == start {
		pos++
	}
	return fmt.Sprintf("%s", src[start:pos]), pos
}

func isRDToken(s string) bool {
	return s == "RD" || s == "-|"
}

func isPSWhite(b byte) bool {
	return b == ' ' || b == '\t' || b == '\r' || b == '\n' || b == '\f' || b == 0
}

func hexDigitVal(b byte) int {
	switch {
	case b >= '0' && b <= '9':
		return int(b - '0')
	case b >= 'A' && b <= 'F':
		return int(b - 'A' + 10)
	case b >= 'a' && b <= 'f':
		return int(b - 'a' + 10)
	default:
		return -1
	}
}
