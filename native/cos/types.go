// Copyright (c) 2026 Neomantra Corp
// SPDX-License-Identifier: MIT

// Package cos implements the PDF Carousel Object System (ISO 32000-2 §7.2-§7.5):
// lexical tokenization, direct and indirect objects, classic cross-reference
// tables, incremental updates (/Prev), cross-reference streams (/Type /XRef),
// compressed object streams (/Type /ObjStm), and lazy object resolution bounded
// by native.Budget.
package cos

import (
	"fmt"
	"unicode/utf16"
	"unicode/utf8"
)

// Value is a read-only PDF COS object value.
type Value interface {
	cosValue()
}

// Null represents the PDF `null` object.
type Null struct{}

func (Null) cosValue()      {}
func (Null) String() string { return "null" }

// Bool represents a PDF boolean (`true` or `false`).
type Bool bool

func (Bool) cosValue() {}

// Int represents a 64-bit signed PDF integer object.
type Int int64

func (Int) cosValue() {}

// Real represents an IEEE-754 floating-point PDF real number object.
type Real float64

func (Real) cosValue() {}

// Name represents a PDF `/Name` object (stored without the leading slash, with
// `#xx` hex escapes already decoded).
type Name string

func (Name) cosValue() {}

// String represents a PDF literal `(...)` or hexadecimal `<...>` byte string
// (already decrypted when loaded from an encrypted indirect object).
type String struct {
	Raw []byte
	Hex bool
}

func (String) cosValue() {}

// Text decodes the PDF string as a Unicode text string (UTF-16BE with BOM,
// UTF-8 with BOM, or PDFDocEncoding per ISO 32000-2 §7.9.2.2).
func (s String) Text() string {
	return DecodePDFText(s.Raw)
}

// Ref represents an indirect object reference (`Obj Gen R`).
type Ref struct {
	Obj int
	Gen int
}

func (Ref) cosValue() {}
func (r Ref) String() string {
	return fmt.Sprintf("%d %d R", r.Obj, r.Gen)
}

// Array represents an ordered PDF `[...]` array.
type Array []Value

func (Array) cosValue() {}

// DictEntry is a single key-value pair inside a PDF dictionary.
type DictEntry struct {
	Key Name
	Val Value
}

// Dict represents an ordered PDF `<< ... >>` dictionary. Per ISO 32000-2 §7.3.7,
// entries whose value is `null` are treated as absent.
type Dict struct {
	Entries []DictEntry
}

func (Dict) cosValue() {}

// Get returns the value associated with key (ignoring `null` entries).
func (d Dict) Get(key string) (Value, bool) {
	// Search from back so duplicate keys in malformed/updated dicts resolve consistently.
	for i := len(d.Entries) - 1; i >= 0; i-- {
		if string(d.Entries[i].Key) == key {
			if _, isNull := d.Entries[i].Val.(Null); isNull {
				return nil, false
			}
			return d.Entries[i].Val, true
		}
	}
	return nil, false
}

// Has reports whether key is present and non-null in d.
func (d Dict) Has(key string) bool {
	_, ok := d.Get(key)
	return ok
}

// NameValue returns the string value of a direct `/Name` entry, or "".
func (d Dict) NameValue(key string) string {
	v, ok := d.Get(key)
	if !ok {
		return ""
	}
	n, _ := v.(Name)
	return string(n)
}

// IntValue returns an integer entry if directly stored as Int.
func (d Dict) IntValue(key string) (int64, bool) {
	v, ok := d.Get(key)
	if !ok {
		return 0, false
	}
	return AsInt(v)
}

// BoolValue returns a boolean entry if directly stored as Bool.
func (d Dict) BoolValue(key string) (bool, bool) {
	v, ok := d.Get(key)
	if !ok {
		return false, false
	}
	b, ok := v.(Bool)
	return bool(b), ok
}

// Stream represents a PDF stream object (`<< ... >> stream ... endstream`).
// Raw holds the raw (still encrypted/compressed) bytes sliced from the input
// buffer; call File.DecodeStream to decrypt and run its filter pipeline.
type Stream struct {
	ObjID int
	Gen   int
	Dict  Dict
	Raw   []byte
}

func (*Stream) cosValue() {}

// AsInt extracts an int64 from an Int (or integral Real).
func AsInt(v Value) (int64, bool) {
	switch x := v.(type) {
	case Int:
		return int64(x), true
	case Real:
		if float64(int64(x)) == float64(x) {
			return int64(x), true
		}
		return 0, false
	default:
		return 0, false
	}
}

// AsFloat extracts a float64 from an Int or Real.
func AsFloat(v Value) (float64, bool) {
	switch x := v.(type) {
	case Int:
		return float64(x), true
	case Real:
		return float64(x), true
	default:
		return 0, false
	}
}

// DecodePDFText converts a PDF text string (UTF-16BE BOM, UTF-8 BOM, or
// PDFDocEncoding per ISO 32000-2 §7.9.2.2 & Table D.2) to UTF-8.
func DecodePDFText(b []byte) string {
	if len(b) >= 2 && b[0] == 0xFE && b[1] == 0xFF {
		payload := b[2:]
		u16 := make([]uint16, 0, len(payload)/2)
		for i := 0; i+1 < len(payload); i += 2 {
			u16 = append(u16, (uint16(payload[i])<<8)|uint16(payload[i+1]))
		}
		return string(utf16.Decode(u16))
	}
	if len(b) >= 3 && b[0] == 0xEF && b[1] == 0xBB && b[2] == 0xBF {
		if utf8.Valid(b[3:]) {
			return string(b[3:])
		}
	}
	runes := make([]rune, 0, len(b))
	for _, c := range b {
		r := pdfDocEncoding[c]
		if r != 0 || c == 0 {
			runes = append(runes, r)
		}
	}
	return string(runes)
}

// pdfDocEncoding maps byte [0..255] to Unicode code points per ISO 32000-2 Table D.2.
var pdfDocEncoding = [256]rune{
	0x0000, 0x0001, 0x0002, 0x0003, 0x0004, 0x0005, 0x0006, 0x0007,
	0x0008, 0x0009, 0x000A, 0x000B, 0x000C, 0x000D, 0x000E, 0x000F,
	0x0010, 0x0011, 0x0012, 0x0013, 0x0014, 0x0015, 0x0016, 0x0017,
	0x02D8, 0x02C7, 0x02C6, 0x02D9, 0x02DD, 0x02DB, 0x02DA, 0x02DC,
	0x0020, 0x0021, 0x0022, 0x0023, 0x0024, 0x0025, 0x0026, 0x0027,
	0x0028, 0x0029, 0x002A, 0x002B, 0x002C, 0x002D, 0x002E, 0x002F,
	0x0030, 0x0031, 0x0032, 0x0033, 0x0034, 0x0035, 0x0036, 0x0037,
	0x0038, 0x0039, 0x003A, 0x003B, 0x003C, 0x003D, 0x003E, 0x003F,
	0x0040, 0x0041, 0x0042, 0x0043, 0x0044, 0x0045, 0x0046, 0x0047,
	0x0048, 0x0049, 0x004A, 0x004B, 0x004C, 0x004D, 0x004E, 0x004F,
	0x0050, 0x0051, 0x0052, 0x0053, 0x0054, 0x0055, 0x0056, 0x0057,
	0x0058, 0x0059, 0x005A, 0x005B, 0x005C, 0x005D, 0x005E, 0x005F,
	0x0060, 0x0061, 0x0062, 0x0063, 0x0064, 0x0065, 0x0066, 0x0067,
	0x0068, 0x0069, 0x006A, 0x006B, 0x006C, 0x006D, 0x006E, 0x006F,
	0x0070, 0x0071, 0x0072, 0x0073, 0x0074, 0x0075, 0x0076, 0x0077,
	0x0078, 0x0079, 0x007A, 0x007B, 0x007C, 0x007D, 0x007E, 0x0000,
	0x2022, 0x2020, 0x2021, 0x2026, 0x2014, 0x2013, 0x0192, 0x2044,
	0x2039, 0x203A, 0x2212, 0x2030, 0x201E, 0x201C, 0x201D, 0x2018,
	0x2019, 0x201A, 0x2122, 0xFB01, 0xFB02, 0x0141, 0x0152, 0x0160,
	0x0178, 0x017D, 0x0131, 0x0142, 0x0153, 0x0161, 0x017E, 0x0000,
	0x20AC, 0x00A1, 0x00A2, 0x00A3, 0x00A4, 0x00A5, 0x00A6, 0x00A7,
	0x00A8, 0x00A9, 0x00AA, 0x00AB, 0x00AC, 0x0000, 0x00AE, 0x00AF,
	0x00B0, 0x00B1, 0x00B2, 0x00B3, 0x00B4, 0x00B5, 0x00B6, 0x00B7,
	0x00B8, 0x00B9, 0x00BA, 0x00BB, 0x00BC, 0x00BD, 0x00BE, 0x00BF,
	0x00C0, 0x00C1, 0x00C2, 0x00C3, 0x00C4, 0x00C5, 0x00C6, 0x00C7,
	0x00C8, 0x00C9, 0x00CA, 0x00CB, 0x00CC, 0x00CD, 0x00CE, 0x00CF,
	0x00D0, 0x00D1, 0x00D2, 0x00D3, 0x00D4, 0x00D5, 0x00D6, 0x00D7,
	0x00D8, 0x00D9, 0x00DA, 0x00DB, 0x00DC, 0x00DD, 0x00DE, 0x00DF,
	0x00E0, 0x00E1, 0x00E2, 0x00E3, 0x00E4, 0x00E5, 0x00E6, 0x00E7,
	0x00E8, 0x00E9, 0x00EA, 0x00EB, 0x00EC, 0x00ED, 0x00EE, 0x00EF,
	0x00F0, 0x00F1, 0x00F2, 0x00F3, 0x00F4, 0x00F5, 0x00F6, 0x00F7,
	0x00F8, 0x00F9, 0x00FA, 0x00FB, 0x00FC, 0x00FD, 0x00FE, 0x00FF,
}
