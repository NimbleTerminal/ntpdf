// Copyright (c) 2026 Neomantra Corp
// SPDX-License-Identifier: MIT

package cos

import (
	"bytes"
	"errors"
	"fmt"
	"strconv"
)

// TokenKind classifies a lexical token produced by Lexer.
type TokenKind uint8

const (
	TokEOF TokenKind = iota
	TokInt
	TokReal
	TokName
	TokLiteralString
	TokHexString
	TokArrayStart // [
	TokArrayEnd   // ]
	TokDictStart  // <<
	TokDictEnd    // >>
	TokKeyword    // true, false, null, obj, endobj, stream, R, or content operator
)

// Token is a single PDF lexical token along with its starting byte offset.
type Token struct {
	Kind   TokenKind
	Offset int
	Int    int64
	Real   float64
	Str    string // Name or Keyword
	Bytes  []byte // Decoded LiteralString or HexString bytes
}

// Lexer tokenizes raw PDF object or content-stream bytes without copying the
// underlying slice.
type Lexer struct {
	src            []byte
	pos            int
	maxStringBytes int
}

// NewLexer constructs a Lexer over src, capping any single literal or hex
// string allocation at maxStringBytes.
func NewLexer(src []byte, maxStringBytes int) *Lexer {
	if maxStringBytes <= 0 {
		maxStringBytes = 64 << 20
	}
	return &Lexer{
		src:            src,
		maxStringBytes: maxStringBytes,
	}
}

// Pos returns the current byte offset in src.
func (l *Lexer) Pos() int { return l.pos }

// SetPos moves the lexer cursor to pos (clamped to [0, len(src)]).
func (l *Lexer) SetPos(pos int) {
	if pos < 0 {
		pos = 0
	}
	if pos > len(l.src) {
		pos = len(l.src)
	}
	l.pos = pos
}

// IsWhite reports whether b is a PDF whitespace character (ISO 32000-2 Table 1).
func IsWhite(b byte) bool {
	switch b {
	case 0x00, 0x09, 0x0A, 0x0C, 0x0D, 0x20:
		return true
	default:
		return false
	}
}

// IsDelim reports whether b is a PDF delimiter character (ISO 32000-2 Table 2).
func IsDelim(b byte) bool {
	switch b {
	case '(', ')', '<', '>', '[', ']', '{', '}', '/', '%':
		return true
	default:
		return false
	}
}

// SkipWhiteAndComments advances past any PDF whitespace and `%...\n` comments.
func (l *Lexer) SkipWhiteAndComments() {
	for l.pos < len(l.src) {
		b := l.src[l.pos]
		if IsWhite(b) {
			l.pos++
			continue
		}
		if b == '%' {
			l.pos++
			for l.pos < len(l.src) && l.src[l.pos] != '\n' && l.src[l.pos] != '\r' {
				l.pos++
			}
			continue
		}
		break
	}
}

// Next reads and returns the next PDF lexical token.
func (l *Lexer) Next() (Token, error) {
	l.SkipWhiteAndComments()
	if l.pos >= len(l.src) {
		return Token{Kind: TokEOF, Offset: l.pos}, nil
	}

	start := l.pos
	b := l.src[l.pos]

	switch b {
	case '[':
		l.pos++
		return Token{Kind: TokArrayStart, Offset: start}, nil
	case ']':
		l.pos++
		return Token{Kind: TokArrayEnd, Offset: start}, nil
	case '(':
		raw, err := l.readLiteralString()
		if err != nil {
			return Token{}, err
		}
		return Token{Kind: TokLiteralString, Offset: start, Bytes: raw}, nil
	case '<':
		if l.pos+1 < len(l.src) && l.src[l.pos+1] == '<' {
			l.pos += 2
			return Token{Kind: TokDictStart, Offset: start}, nil
		}
		raw, err := l.readHexString()
		if err != nil {
			return Token{}, err
		}
		return Token{Kind: TokHexString, Offset: start, Bytes: raw}, nil
	case '>':
		if l.pos+1 < len(l.src) && l.src[l.pos+1] == '>' {
			l.pos += 2
			return Token{Kind: TokDictEnd, Offset: start}, nil
		}
		return Token{}, fmt.Errorf("native/cos: unexpected '>' at offset %d", start)
	case '/':
		name, err := l.readName()
		if err != nil {
			return Token{}, err
		}
		return Token{Kind: TokName, Offset: start, Str: name}, nil
	case ')', '{', '}':
		// Note: `{` and `}` only appear inside Type 4 PostScript functions (parsed separately).
		l.pos++
		return Token{Kind: TokKeyword, Offset: start, Str: string(b)}, nil
	}

	// Regular token (number or keyword/operator)
	for l.pos < len(l.src) && !IsWhite(l.src[l.pos]) && !IsDelim(l.src[l.pos]) {
		l.pos++
	}
	raw := l.src[start:l.pos]
	if kind, iv, fv, ok := classifyNumberBytes(raw); ok {
		if kind == TokInt {
			return Token{Kind: TokInt, Offset: start, Int: iv}, nil
		}
		return Token{Kind: TokReal, Offset: start, Real: fv}, nil
	}
	return Token{Kind: TokKeyword, Offset: start, Str: string(raw)}, nil
}

func classifyNumberBytes(s []byte) (TokenKind, int64, float64, bool) {
	if len(s) == 0 {
		return 0, 0, 0, false
	}
	i := 0
	neg := false
	if s[i] == '+' || s[i] == '-' {
		neg = s[i] == '-'
		i++
		if i == len(s) {
			return 0, 0, 0, false
		}
	}
	digitStart := i
	hasDot := false
	hasDigit := false
	var acc int64
	for ; i < len(s); i++ {
		c := s[i]
		if c >= '0' && c <= '9' {
			hasDigit = true
			if !hasDot && i-digitStart < 18 {
				acc = acc*10 + int64(c-'0')
			}
		} else if c == '.' && !hasDot {
			hasDot = true
		} else {
			return 0, 0, 0, false
		}
	}
	if !hasDigit {
		return 0, 0, 0, false
	}
	if !hasDot {
		if len(s)-digitStart <= 18 {
			if neg {
				acc = -acc
			}
			return TokInt, acc, 0, true
		}
		if iv, err := strconv.ParseInt(string(s), 10, 64); err == nil {
			return TokInt, iv, 0, true
		}
	}
	fv, err := strconv.ParseFloat(string(s), 64)
	if err != nil {
		return 0, 0, 0, false
	}
	return TokReal, 0, fv, true
}

func (l *Lexer) readName() (string, error) {
	start := l.pos
	l.pos++ // skip '/'
	var out []byte
	for l.pos < len(l.src) {
		b := l.src[l.pos]
		if IsWhite(b) || IsDelim(b) {
			break
		}
		if b == '#' {
			if l.pos+2 >= len(l.src) {
				return "", fmt.Errorf("native/cos: truncated #xx in name at offset %d", start)
			}
			hi := hexNibble(l.src[l.pos+1])
			lo := hexNibble(l.src[l.pos+2])
			if hi < 0 || lo < 0 {
				return "", fmt.Errorf("native/cos: invalid #xx escape in name at offset %d", l.pos)
			}
			code := byte((hi << 4) | lo)
			if code == 0 {
				return "", fmt.Errorf("native/cos: null byte #00 forbidden in name at offset %d", l.pos)
			}
			out = append(out, code)
			l.pos += 3
			continue
		}
		out = append(out, b)
		l.pos++
		if len(out) > 4096 {
			return "", fmt.Errorf("native/cos: name exceeds maximum length at offset %d", start)
		}
	}
	return string(out), nil
}

func (l *Lexer) readLiteralString() ([]byte, error) {
	start := l.pos
	l.pos++ // skip '('
	depth := 1
	var out []byte
	for l.pos < len(l.src) {
		if len(out) > l.maxStringBytes {
			return nil, fmt.Errorf("native/cos: literal string exceeds max bytes (%d)", l.maxStringBytes)
		}
		b := l.src[l.pos]
		l.pos++
		switch b {
		case '(':
			depth++
			out = append(out, '(')
		case ')':
			depth--
			if depth == 0 {
				return out, nil
			}
			out = append(out, ')')
		case '\r':
			// Unescaped CR or CRLF inside literal string normalizes to LF (ISO 32000-2 §7.3.4.2).
			if l.pos < len(l.src) && l.src[l.pos] == '\n' {
				l.pos++
			}
			out = append(out, '\n')
		case '\\':
			if l.pos >= len(l.src) {
				return nil, fmt.Errorf("native/cos: unterminated escape in string starting at %d", start)
			}
			esc := l.src[l.pos]
			l.pos++
			switch esc {
			case 'n':
				out = append(out, '\n')
			case 'r':
				out = append(out, '\r')
			case 't':
				out = append(out, '\t')
			case 'b':
				out = append(out, '\b')
			case 'f':
				out = append(out, '\f')
			case '(', ')', '\\':
				out = append(out, esc)
			case '\r':
				// Backslash-EOL continuation: ignore both \ and EOL
				if l.pos < len(l.src) && l.src[l.pos] == '\n' {
					l.pos++
				}
			case '\n':
				// Backslash-LF continuation: ignore
			default:
				if esc >= '0' && esc <= '7' {
					val := int(esc - '0')
					for k := 0; k < 2 && l.pos < len(l.src); k++ {
						c := l.src[l.pos]
						if c < '0' || c > '7' {
							break
						}
						val = (val << 3) | int(c-'0')
						l.pos++
					}
					out = append(out, byte(val))
				} else {
					out = append(out, esc)
				}
			}
		default:
			out = append(out, b)
		}
	}
	return nil, fmt.Errorf("native/cos: unterminated literal string starting at offset %d", start)
}

func (l *Lexer) readHexString() ([]byte, error) {
	start := l.pos
	l.pos++ // skip '<'
	var out []byte
	high := -1
	for l.pos < len(l.src) {
		b := l.src[l.pos]
		l.pos++
		if b == '>' {
			if high >= 0 {
				out = append(out, byte(high<<4))
			}
			return out, nil
		}
		if IsWhite(b) {
			continue
		}
		nib := hexNibble(b)
		if nib < 0 {
			return nil, fmt.Errorf("native/cos: invalid hex string byte 0x%02x near offset %d", b, l.pos-1)
		}
		if high < 0 {
			high = nib
		} else {
			if len(out)+1 > l.maxStringBytes {
				return nil, fmt.Errorf("native/cos: hex string exceeds max bytes (%d)", l.maxStringBytes)
			}
			out = append(out, byte((high<<4)|nib))
			high = -1
		}
	}
	return nil, fmt.Errorf("native/cos: unterminated hex string starting at offset %d", start)
}

// SkipInlineImagePayload advances a content-stream lexer immediately after the
// `ID` keyword of an inline image (`BI ... ID <data> EI`) to the matching `EI`
// operator, returning the raw inline image payload bytes.
func (l *Lexer) SkipInlineImagePayload() ([]byte, error) {
	// Per ISO 32000-2 §8.9.7, exactly one whitespace byte follows `ID` unless the
	// image uses an ASCII filter starting with whitespace.
	if l.pos >= len(l.src) {
		return nil, errors.New("native/cos: unexpected EOF after inline image ID")
	}
	if l.src[l.pos] == '\r' && l.pos+1 < len(l.src) && l.src[l.pos+1] == '\n' {
		l.pos += 2
	} else if IsWhite(l.src[l.pos]) {
		l.pos++
	}
	dataStart := l.pos
	for i := dataStart; i+2 <= len(l.src); i++ {
		if !IsWhite(l.src[i]) {
			continue
		}
		if i+3 <= len(l.src) && l.src[i+1] == 'E' && l.src[i+2] == 'I' {
			after := i + 3
			if after == len(l.src) || IsWhite(l.src[after]) || IsDelim(l.src[after]) {
				// Heuristic guard: ensure bytes following EI look like printable ASCII tokens or EOF.
				if looksLikePostEI(l.src[after:]) {
					payload := l.src[dataStart:i]
					l.pos = after
					return payload, nil
				}
			}
		}
	}
	// Check if stream begins directly with EI (0-byte inline image)
	if bytes.HasPrefix(l.src[dataStart:], []byte("EI")) {
		after := dataStart + 2
		if after == len(l.src) || IsWhite(l.src[after]) || IsDelim(l.src[after]) {
			l.pos = after
			return nil, nil
		}
	}
	return nil, errors.New("native/cos: unterminated inline image (missing EI)")
}

func looksLikePostEI(rem []byte) bool {
	limit := min(len(rem), 16)
	for i := 0; i < limit; i++ {
		b := rem[i]
		if b == 0 {
			return false
		}
		if b < 0x20 && !IsWhite(b) {
			return false
		}
		if b > 0x7E {
			return false
		}
	}
	return true
}

func hexNibble(b byte) int {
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
