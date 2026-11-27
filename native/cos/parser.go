// Copyright (c) 2026 Neomantra Corp
// SPDX-License-Identifier: MIT

package cos

import (
	"errors"
	"fmt"
)

type objParser struct {
	lex        *Lexer
	peeked     bool
	peekTok    Token
	maxDepth   int
	maxObjects int
	decryptStr func([]byte) ([]byte, error)
}

func newObjParser(lex *Lexer, maxDepth, maxObjects int, decryptStr func([]byte) ([]byte, error)) *objParser {
	if maxDepth <= 0 {
		maxDepth = 64
	}
	if maxObjects <= 0 {
		maxObjects = 250_000
	}
	return &objParser{
		lex:        lex,
		maxDepth:   maxDepth,
		maxObjects: maxObjects,
		decryptStr: decryptStr,
	}
}

func (p *objParser) nextToken() (Token, error) {
	if p.peeked {
		p.peeked = false
		return p.peekTok, nil
	}
	return p.lex.Next()
}

func (p *objParser) peekToken() (Token, error) {
	if !p.peeked {
		tok, err := p.lex.Next()
		if err != nil {
			return Token{}, err
		}
		p.peekTok = tok
		p.peeked = true
	}
	return p.peekTok, nil
}

func (p *objParser) parseValue(depth int) (Value, error) {
	if depth > p.maxDepth {
		return nil, fmt.Errorf("native/cos: container nesting depth exceeds MaxDepth=%d", p.maxDepth)
	}
	tok, err := p.nextToken()
	if err != nil {
		return nil, err
	}
	return p.parseFromToken(tok, depth)
}

func (p *objParser) parseFromToken(tok Token, depth int) (Value, error) {
	switch tok.Kind {
	case TokEOF:
		return nil, errors.New("native/cos: unexpected EOF while reading object")

	case TokInt:
		// Look ahead for `Obj Gen R` indirect reference
		if tok.Int > 0 {
			savedPos := p.lex.Pos()
			savedPeek := p.peeked
			savedTok := p.peekTok

			t2, err2 := p.nextToken()
			if err2 == nil && t2.Kind == TokInt && t2.Int >= 0 {
				t3, err3 := p.nextToken()
				if err3 == nil && t3.Kind == TokKeyword && t3.Str == "R" {
					return Ref{Obj: int(tok.Int), Gen: int(t2.Int)}, nil
				}
			}
			p.lex.SetPos(savedPos)
			p.peeked = savedPeek
			p.peekTok = savedTok
		}
		return Int(tok.Int), nil

	case TokReal:
		return Real(tok.Real), nil

	case TokName:
		return Name(tok.Str), nil

	case TokLiteralString:
		raw := tok.Bytes
		if p.decryptStr != nil {
			var err error
			raw, err = p.decryptStr(raw)
			if err != nil {
				return nil, err
			}
		}
		return String{Raw: raw, Hex: false}, nil

	case TokHexString:
		raw := tok.Bytes
		if p.decryptStr != nil {
			var err error
			raw, err = p.decryptStr(raw)
			if err != nil {
				return nil, err
			}
		}
		return String{Raw: raw, Hex: true}, nil

	case TokArrayStart:
		var arr Array
		for {
			if len(arr) >= p.maxObjects {
				return nil, fmt.Errorf("native/cos: array length exceeds MaxObjects=%d", p.maxObjects)
			}
			nt, err := p.peekToken()
			if err != nil {
				return nil, err
			}
			if nt.Kind == TokArrayEnd {
				_, _ = p.nextToken()
				return arr, nil
			}
			elem, err := p.parseValue(depth + 1)
			if err != nil {
				return nil, err
			}
			arr = append(arr, elem)
		}

	case TokDictStart:
		var entries []DictEntry
		for {
			if len(entries) >= p.maxObjects {
				return nil, fmt.Errorf("native/cos: dict entry count exceeds MaxObjects=%d", p.maxObjects)
			}
			nt, err := p.peekToken()
			if err != nil {
				return nil, err
			}
			if nt.Kind == TokDictEnd {
				_, _ = p.nextToken()
				return Dict{Entries: entries}, nil
			}
			keyTok, err := p.nextToken()
			if err != nil {
				return nil, err
			}
			if keyTok.Kind != TokName {
				return nil, fmt.Errorf("native/cos: expected /Name key in dictionary at offset %d, got %v", keyTok.Offset, keyTok.Kind)
			}
			val, err := p.parseValue(depth + 1)
			if err != nil {
				return nil, err
			}
			entries = append(entries, DictEntry{Key: Name(keyTok.Str), Val: val})
		}

	case TokKeyword:
		switch tok.Str {
		case "true":
			return Bool(true), nil
		case "false":
			return Bool(false), nil
		case "null":
			return Null{}, nil
		default:
			return nil, fmt.Errorf("native/cos: unexpected keyword %q at offset %d", tok.Str, tok.Offset)
		}

	default:
		return nil, fmt.Errorf("native/cos: unexpected token kind %d at offset %d", tok.Kind, tok.Offset)
	}
}
