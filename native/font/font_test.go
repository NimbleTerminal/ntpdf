// Copyright (c) 2026 Neomantra Corp
// SPDX-License-Identifier: MIT

package font_test

import (
	"bytes"
	"context"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"nimbleterminal.dev/ntpdf/native"
	"nimbleterminal.dev/ntpdf/native/cos"
	"nimbleterminal.dev/ntpdf/native/doc"
	"nimbleterminal.dev/ntpdf/native/font"
)

func TestParseType1PFAAndStandard14(t *testing.T) {
	// Construct a minimal valid PFA Type 1 font with encrypted eexec + CharStrings
	pfa := buildSyntheticType1PFA()
	parsed, err := font.ParseType1(pfa)
	if err != nil {
		t.Fatalf("ParseType1: %v", err)
	}
	gid, ok := parsed.GIDByName("A")
	if !ok {
		t.Fatal("missing glyph 'A' in synthetic Type 1 font")
	}
	path, width, err := parsed.OutlineByGID(gid)
	if err != nil {
		t.Fatalf("OutlineByGID: %v", err)
	}
	if width != 600 || len(path.Verbs) == 0 {
		t.Fatalf("unexpected Type 1 glyph A: width=%v verbs=%d", width, len(path.Verbs))
	}

	canon, face, wFn, ok := font.LookupStandard14("Arial-BoldMT")
	if !ok || canon != "Helvetica-Bold" || face == nil {
		t.Fatalf("LookupStandard14(Arial-BoldMT) = %q, %v", canon, ok)
	}
	if got := wFn("A", 'A'); got != 722 {
		t.Fatalf("Helvetica-Bold 'A' width = %v, want 722", got)
	}
}

func TestDecodeEachPreservesGIDWithoutOutlines(t *testing.T) {
	ctx := context.Background()
	prof := native.StrictProfile()

	for _, fixture := range []struct {
		file      string
		sample    []byte
		wantType1 bool
	}{
		{file: "27-text-type1-cff.pdf", sample: []byte("AB"), wantType1: true},
		{file: "26-text-truetype-tr.pdf", sample: []byte("AB"), wantType1: false},
	} {
		raw, err := os.ReadFile(filepath.Join("..", "..", "conformance", "testdata", "micro", fixture.file))
		if err != nil {
			t.Fatalf("read %s: %v", fixture.file, err)
		}
		d, err := doc.Open(ctx, raw, prof)
		if err != nil {
			t.Fatalf("doc.Open(%s): %v", fixture.file, err)
		}
		_, resources, _, ok := d.PageDict(1)
		if !ok {
			t.Fatalf("PageDict(%s) not found", fixture.file)
		}
		fVal, ok := resources.Get("Font")
		if !ok {
			t.Fatalf("missing /Font resources in %s", fixture.file)
		}
		rv, err := d.COS().Resolve(ctx, fVal)
		if err != nil {
			t.Fatalf("Resolve(/Font): %v", err)
		}
		fontDict := rv.(cos.Dict)
		sawType1 := false
		for _, entry := range fontDict.Entries {
			fn, err := font.Load(ctx, d.COS(), entry.Val, prof)
			if err != nil {
				t.Fatalf("font.Load(%s/%s): %v", fixture.file, entry.Key, err)
			}
			if fn.Kind == font.KindType1 {
				sawType1 = true
			}
			var withOutline, withoutOutline []font.DecodedGlyph
			if err := fn.DecodeEach(fixture.sample, true, func(dg font.DecodedGlyph) error {
				withOutline = append(withOutline, dg)
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			if err := fn.DecodeEach(fixture.sample, false, func(dg font.DecodedGlyph) error {
				withoutOutline = append(withoutOutline, dg)
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			if len(withOutline) != len(withoutOutline) || len(withOutline) == 0 {
				t.Fatalf("%s/%s glyph count mismatch: %d vs %d", fixture.file, entry.Key, len(withOutline), len(withoutOutline))
			}
			for i := range withOutline {
				a, b := withOutline[i], withoutOutline[i]
				if b.Outline != nil {
					t.Fatalf("%s/%s[%d]: expected nil outline when needOutline=false", fixture.file, entry.Key, i)
				}
				if a.GID != b.GID || a.CharCode != b.CharCode || a.ByteLen != b.ByteLen ||
					a.CID != b.CID || a.GlyphName != b.GlyphName || a.Unicode != b.Unicode ||
					a.Width1000 != b.Width1000 || a.VisualScale != b.VisualScale || a.Upem != b.Upem {
					t.Fatalf("%s/%s[%d] mismatch:\n withOutline=%+v\n withoutOutline=%+v", fixture.file, entry.Key, i, a, b)
				}
				if fn.Kind == font.KindType1 && a.CharCode == 'A' && b.GID != 1 {
					t.Fatalf("%s/%s Type1 'A' GID = %d, want 1", fixture.file, entry.Key, b.GID)
				}
			}
		}
		if fixture.wantType1 && !sawType1 {
			t.Fatalf("expected embedded Type1 font in %s", fixture.file)
		}
	}
}

func FuzzType1Font(f *testing.F) {
	f.Add(buildSyntheticType1PFA())
	f.Fuzz(func(t *testing.T, data []byte) {
		p, err := font.ParseType1(data)
		if err != nil || p == nil {
			return
		}
		for gid := uint32(0); gid < uint32(min(8, len(p.GlyphOrder))); gid++ {
			_, _, _ = p.OutlineByGID(gid)
		}
	})
}

func FuzzEmbeddedFontPrograms(f *testing.F) {
	f.Add(uint8(0), []byte{0, 1, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0})
	f.Add(uint8(1), []byte{1, 0, 4, 1})
	f.Add(uint8(2), []byte("OTTO\x00\x00\x00\x00\x00\x00\x00\x00"))
	f.Fuzz(func(t *testing.T, mode uint8, prog []byte) {
		if len(prog) > 128<<10 {
			return
		}
		subtype := "TrueType"
		ffKey := "FontFile2"
		if mode%2 == 1 {
			subtype = "Type1C"
			ffKey = "FontFile3"
		}
		var buf bytes.Buffer
		buf.WriteString("%PDF-1.4\n")
		o1 := buf.Len()
		buf.WriteString("1 0 obj\n<< /Type /Catalog /Pages 2 0 R >>\nendobj\n")
		o2 := buf.Len()
		buf.WriteString("2 0 obj\n<< /Type /Pages /Kids [3 0 R] /Count 1 /MediaBox [0 0 100 100] >>\nendobj\n")
		o3 := buf.Len()
		buf.WriteString("3 0 obj\n<< /Type /Page /Parent 2 0 R >>\nendobj\n")
		o4 := buf.Len()
		fmt.Fprintf(&buf, "4 0 obj\n<< /Type /Font /Subtype /%s /BaseFont /FuzzFont /Encoding /WinAnsiEncoding /FontDescriptor 5 0 R >>\nendobj\n", subtype)
		o5 := buf.Len()
		fmt.Fprintf(&buf, "5 0 obj\n<< /Type /FontDescriptor /FontName /FuzzFont /%s 6 0 R >>\nendobj\n", ffKey)
		o6 := buf.Len()
		fmt.Fprintf(&buf, "6 0 obj\n<< /Length %d >>\nstream\n", len(prog))
		buf.Write(prog)
		buf.WriteString("\nendstream\nendobj\n")
		xref := buf.Len()
		fmt.Fprintf(&buf, "xref\n0 7\n0000000000 65535 f \n%010d 00000 n \n%010d 00000 n \n%010d 00000 n \n%010d 00000 n \n%010d 00000 n \n%010d 00000 n \n", o1, o2, o3, o4, o5, o6)
		fmt.Fprintf(&buf, "trailer\n<< /Size 7 /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", xref)

		ctx := context.Background()
		prof := native.StrictProfile()
		cf, err := cos.Open(ctx, buf.Bytes(), prof)
		if err != nil {
			return
		}
		fn, err := font.Load(ctx, cf, cos.Ref{Obj: 4, Gen: 0}, prof)
		if err != nil || fn == nil {
			return
		}
		_ = fn.DecodeString([]byte("ABC012"))
	})
}

func buildSyntheticType1PFA() []byte {
	// CharString for 'A': 50 600 hsbw (13), 100 0 rmoveto (21), 400 hlineto (6), 700 vlineto (7), -400 hlineto (6), closepath (9), endchar (14)
	encNum := func(v int) []byte {
		if v >= -107 && v <= 107 {
			return []byte{byte(v + 139)}
		}
		if v >= 108 && v <= 1131 {
			n := v - 108
			return []byte{byte(247 + n/256), byte(n % 256)}
		}
		n := -v - 108
		return []byte{byte(251 + n/256), byte(n % 256)}
	}
	var csPlain bytes.Buffer
	csPlain.Write([]byte{0, 0, 0, 0}) // 4 lenIV random bytes
	csPlain.Write(encNum(50))
	csPlain.Write(encNum(600))
	csPlain.WriteByte(13) // hsbw
	csPlain.Write(encNum(100))
	csPlain.Write(encNum(0))
	csPlain.WriteByte(21) // rmoveto
	csPlain.Write(encNum(400))
	csPlain.WriteByte(6) // hlineto
	csPlain.Write(encNum(700))
	csPlain.WriteByte(7) // vlineto
	csPlain.Write(encNum(-400))
	csPlain.WriteByte(6)  // hlineto
	csPlain.WriteByte(9)  // closepath
	csPlain.WriteByte(14) // endchar

	csCipher := encryptType1(csPlain.Bytes(), 4330)
	notdefCipher := encryptType1([]byte{0, 0, 0, 0, 139, 248, 136, 13, 14}, 4330)

	var priv bytes.Buffer
	priv.Write([]byte{1, 2, 3, 4}) // 4 eexec seed bytes
	fmt.Fprintf(&priv, "dup /Private 8 dict dup begin\n/lenIV 4 def\n/CharStrings 2 dict dup begin\n/.notdef %d RD ", len(notdefCipher))
	priv.Write(notdefCipher)
	fmt.Fprintf(&priv, " ND\n/A %d RD ", len(csCipher))
	priv.Write(csCipher)
	priv.WriteString(" ND\nend\nend\n")

	eexecHex := hex.EncodeToString(encryptType1(priv.Bytes(), 55665))
	return []byte("%!PS-AdobeFont-1.0: SynthT1 001.000\n" +
		"/FontMatrix [0.001 0 0 0.001 0 0] readonly def\n" +
		"/Encoding 256 array\ndup 65 /A put\nreadonly def\n" +
		"currentfile eexec\n" + eexecHex + "\ncleartomark\n")
}

func encryptType1(plain []byte, r uint16) []byte {
	const (
		c1 uint16 = 52845
		c2 uint16 = 22719
	)
	out := make([]byte, len(plain))
	for i, p := range plain {
		cipher := p ^ byte(r>>8)
		out[i] = cipher
		r = (uint16(cipher)+r)*c1 + c2
	}
	return out
}
