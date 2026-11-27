// Copyright (c) 2026 Neomantra Corp
// SPDX-License-Identifier: MIT

package font_test

import (
	"bytes"
	"encoding/hex"
	"fmt"
	"testing"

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
