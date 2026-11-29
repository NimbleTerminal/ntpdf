// Copyright (c) 2026 Neomantra Corp
// SPDX-License-Identifier: MIT

package inventory

import (
	"fmt"

	"nimbleterminal.dev/ntpdf/native"
	"nimbleterminal.dev/ntpdf/native/cos"
)

// scanContentBytes tokenizes a decoded PDF content stream without rendering,
// recording every operator-triggered feature and checking inline image dictionaries.
func (s *scanner) scanContentBytes(pageNum, streamObj int, src []byte, resources cos.Dict, depth int, opCount *int) error {
	if depth > s.budget.MaxDepth {
		return fmt.Errorf("native/inventory: content nesting exceeds MaxDepth=%d", s.budget.MaxDepth)
	}
	lex := cos.NewLexer(src, int(s.budget.LimitStreamBytes()))

	var operands []cos.Token
	compatDepth := 0 // BX ... EX compatibility section depth

	for {
		if *opCount&4095 == 0 && s.ctx != nil {
			if err := s.ctx.Err(); err != nil {
				return err
			}
		}
		tok, err := lex.Next()
		if err != nil {
			return err
		}
		if tok.Kind == cos.TokEOF {
			return nil
		}

		// Collect nested arrays (`[...]`, e.g. dash arrays or `TJ` kerning arrays)
		// and inline dicts (`<<...>>`, e.g. `BDC` properties) as single operand entries.
		if tok.Kind == cos.TokArrayStart {
			arrToks, err := skipBalancedArray(lex, s.budget.MaxDepth)
			if err != nil {
				return err
			}
			operands = append(operands, TokenSummary(cos.TokArrayStart, len(arrToks)))
			continue
		}
		if tok.Kind == cos.TokDictStart {
			if err := skipBalancedDict(lex, s.budget.MaxDepth); err != nil {
				return err
			}
			operands = append(operands, cos.Token{Kind: cos.TokDictStart, Offset: tok.Offset})
			continue
		}
		if tok.Kind != cos.TokKeyword || tok.Str == "true" || tok.Str == "false" || tok.Str == "null" {
			if len(operands) < 256 {
				operands = append(operands, tok)
			}
			continue
		}

		op := tok.Str
		*opCount++
		if s.budget.MaxOperators > 0 && *opCount > s.budget.MaxOperators {
			return fmt.Errorf("native/inventory: page %d exceeds MaxOperators=%d", pageNum, s.budget.MaxOperators)
		}

		if op == "BI" {
			s.acc.add(pageNum, streamObj, "Op:BI", native.FeatureInlineImage)
			if err := s.scanInlineImage(pageNum, streamObj, lex); err != nil {
				return err
			}
			operands = operands[:0]
			continue
		}

		s.recordOperator(pageNum, streamObj, op, operands, resources, &compatDepth)
		operands = operands[:0]
	}
}

func TokenSummary(kind cos.TokenKind, elemCount int) cos.Token {
	return cos.Token{Kind: kind, Int: int64(elemCount)}
}

func skipBalancedArray(lex *cos.Lexer, maxDepth int) ([]cos.Token, error) {
	var items []cos.Token
	depth := 1
	for depth > 0 {
		t, err := lex.Next()
		if err != nil {
			return nil, err
		}
		if t.Kind == cos.TokEOF {
			return nil, fmt.Errorf("native/inventory: unterminated array in content stream")
		}
		switch t.Kind {
		case cos.TokArrayStart:
			depth++
			if depth > maxDepth {
				return nil, fmt.Errorf("native/inventory: content array depth exceeds MaxDepth")
			}
		case cos.TokArrayEnd:
			depth--
		default:
			if depth == 1 && len(items) < 64 {
				items = append(items, t)
			}
		}
	}
	return items, nil
}

func skipBalancedDict(lex *cos.Lexer, maxDepth int) error {
	depth := 1
	for depth > 0 {
		t, err := lex.Next()
		if err != nil {
			return err
		}
		if t.Kind == cos.TokEOF {
			return fmt.Errorf("native/inventory: unterminated dict in content stream")
		}
		switch t.Kind {
		case cos.TokDictStart:
			depth++
			if depth > maxDepth {
				return fmt.Errorf("native/inventory: content dict depth exceeds MaxDepth")
			}
		case cos.TokDictEnd:
			depth--
		}
	}
	return nil
}

func (s *scanner) scanInlineImage(pageNum, streamObj int, lex *cos.Lexer) error {
	// Parse key/value pairs between BI and ID
	var entries []cos.DictEntry
	for {
		kt, err := lex.Next()
		if err != nil {
			return err
		}
		if kt.Kind == cos.TokEOF {
			return fmt.Errorf("native/inventory: unexpected EOF inside BI inline image")
		}
		if kt.Kind == cos.TokKeyword && kt.Str == "ID" {
			break
		}
		if kt.Kind != cos.TokName {
			continue
		}
		vt, err := lex.Next()
		if err != nil {
			return err
		}
		var val cos.Value
		switch vt.Kind {
		case cos.TokName:
			val = cos.Name(vt.Str)
		case cos.TokInt:
			val = cos.Int(vt.Int)
		case cos.TokReal:
			val = cos.Real(vt.Real)
		case cos.TokKeyword:
			if vt.Str == "true" {
				val = cos.Bool(true)
			} else if vt.Str == "false" {
				val = cos.Bool(false)
			}
		case cos.TokArrayStart:
			arrToks, err := skipBalancedArray(lex, s.budget.MaxDepth)
			if err != nil {
				return err
			}
			var arr cos.Array
			for _, at := range arrToks {
				if at.Kind == cos.TokName {
					arr = append(arr, cos.Name(at.Str))
				}
			}
			val = arr
		case cos.TokDictStart:
			_ = skipBalancedDict(lex, s.budget.MaxDepth)
			val = cos.Dict{}
		}
		if val != nil {
			entries = append(entries, cos.DictEntry{Key: cos.Name(kt.Str), Val: val})
		}
	}

	inlineDict := cos.Dict{Entries: entries}
	if im, ok := inlineDict.BoolValue("IM"); (ok && im) || func() bool { b, ok := inlineDict.BoolValue("ImageMask"); return ok && b }() {
		s.acc.add(pageNum, streamObj, "InlineImage/IM", native.FeatureImageMask)
	}
	if csVal, ok := inlineDict.Get("CS"); ok {
		s.scanColorSpace(pageNum, csVal, "InlineImage/CS", 0)
	} else if csVal, ok := inlineDict.Get("ColorSpace"); ok {
		s.scanColorSpace(pageNum, csVal, "InlineImage/ColorSpace", 0)
	}
	if _, ffeats, err := s.file.ExtractInlineImageFilterSteps(s.ctx, inlineDict); err == nil {
		s.acc.add(pageNum, streamObj, "InlineImage/Filter", ffeats...)
	}

	_, err := lex.SkipInlineImagePayload()
	return err
}

func (s *scanner) recordOperator(pageNum, streamObj int, op string, operands []cos.Token, resources cos.Dict, compatDepth *int) {
	loc := "Op:" + op
	switch op {
	// Graphics state & path construction (non-painting by themselves)
	case "q", "Q", "cm", "w", "J", "j", "M", "i", "ri",
		"m", "l", "c", "v", "y", "h", "re", "n",
		"SC", "sc", "SCN", "scn",
		"d0", "d1", "MP", "DP", "EMC":
		return

	case "BX":
		*compatDepth++
	case "EX":
		if *compatDepth > 0 {
			*compatDepth--
		}

	case "BMC", "BDC":
		if len(operands) > 0 && operands[0].Kind == cos.TokName && operands[0].Str == "OC" {
			s.acc.add(pageNum, streamObj, loc, native.FeatureOptionalContent)
		}

	case "d":
		// `dashArray dashPhase d`: Int > 0 on TokArrayStart summary means non-empty dash array
		if len(operands) >= 1 && operands[0].Kind == cos.TokArrayStart && operands[0].Int > 0 {
			s.acc.add(pageNum, streamObj, loc, native.FeatureDash)
		}

	case "gs":
		s.acc.add(pageNum, streamObj, loc, native.FeatureExtGState)

	// Path painting
	case "f", "F":
		s.acc.add(pageNum, streamObj, loc, native.FeaturePathFill)
	case "f*":
		s.acc.add(pageNum, streamObj, loc, native.FeaturePathFill, native.FeaturePathEvenOdd)
	case "S", "s":
		s.acc.add(pageNum, streamObj, loc, native.FeaturePathStroke)
	case "B", "b":
		s.acc.add(pageNum, streamObj, loc, native.FeaturePathFill, native.FeaturePathStroke)
	case "B*", "b*":
		s.acc.add(pageNum, streamObj, loc, native.FeaturePathFill, native.FeaturePathEvenOdd, native.FeaturePathStroke)

	// Clipping paths
	case "W", "W*":
		s.acc.add(pageNum, streamObj, loc, native.FeatureClip)

	// Device colour operators
	case "g", "G":
		s.acc.add(pageNum, streamObj, loc, native.FeatureDeviceGray)
	case "rg", "RG":
		s.acc.add(pageNum, streamObj, loc, native.FeatureDeviceRGB)
	case "k", "K":
		s.acc.add(pageNum, streamObj, loc, native.FeatureDeviceCMYK)
	case "cs", "CS":
		if len(operands) > 0 && operands[len(operands)-1].Kind == cos.TokName {
			nm := operands[len(operands)-1].Str
			s.recordColorSpaceName(pageNum, streamObj, nm, loc)
		}

	// Text state, positioning, and glyph showing
	case "BT", "Tj", "TJ", "'", "\"":
		s.acc.add(pageNum, streamObj, loc, native.FeatureText)
	case "ET", "Tc", "Tw", "Tz", "TL", "Tf", "Ts", "Td", "TD", "Tm", "T*":
		return
	case "Tr":
		if len(operands) > 0 && operands[len(operands)-1].Kind == cos.TokInt {
			mode := operands[len(operands)-1].Int
			if mode >= 4 && mode <= 7 {
				s.acc.add(pageNum, streamObj, loc, native.FeatureTextClip)
			}
			if mode == 1 || mode == 2 || mode == 5 || mode == 6 {
				s.acc.add(pageNum, streamObj, loc, native.FeaturePathStroke)
			}
		}

	// Shading & XObject invocation (targets already scanned via Resources; guard if inline/named)
	case "sh":
		if len(operands) > 0 && operands[len(operands)-1].Kind == cos.TokName {
			name := operands[len(operands)-1].Str
			if shDictVal, ok := resources.Get("Shading"); ok {
				if rv, err := s.file.Resolve(s.ctx, shDictVal); err == nil {
					if d, ok := rv.(cos.Dict); ok {
						if sh, ok := d.Get(name); ok {
							s.scanShading(pageNum, sh, loc+"/"+name, 0)
						}
					}
				}
			}
		}

	case "Do":
		if len(operands) > 0 && operands[len(operands)-1].Kind == cos.TokName {
			name := operands[len(operands)-1].Str
			if xoDictVal, ok := resources.Get("XObject"); ok {
				if rv, err := s.file.Resolve(s.ctx, xoDictVal); err == nil {
					if d, ok := rv.(cos.Dict); ok {
						if xo, ok := d.Get(name); ok {
							_ = s.scanXObject(pageNum, xo, loc+"/"+name, 0)
							return
						}
					}
				}
			}
			// Unknown XObject reference -> decline rather than ignore!
			s.acc.add(pageNum, streamObj, loc+"/"+name, native.FeatureUnknownOperator)
		}

	default:
		if *compatDepth == 0 {
			s.acc.add(pageNum, streamObj, loc, native.FeatureUnknownOperator)
		}
	}
}
