// Copyright (c) 2026 Neomantra Corp
// SPDX-License-Identifier: MIT

package cos_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"nimbleterminal.dev/ntpdf/native"
	"nimbleterminal.dev/ntpdf/native/cos"
)

func TestLexerStringsNamesAndUTF16(t *testing.T) {
	src := []byte("/Name#20With#23Esc (Hello \\(World\\) \\101\\n\\\\\\\r\nCont) <48656c6c6f> << /A [1 -2.5 true null] >>")
	lex := cos.NewLexer(src, 4096)

	t1, err := lex.Next()
	if err != nil || t1.Kind != cos.TokName || t1.Str != "Name With#Esc" {
		t.Fatalf("t1 = %+v, err=%v", t1, err)
	}
	t2, err := lex.Next()
	if err != nil || t2.Kind != cos.TokLiteralString || string(t2.Bytes) != "Hello (World) A\n\\Cont" {
		t.Fatalf("t2 = %q, err=%v", t2.Bytes, err)
	}
	t3, err := lex.Next()
	if err != nil || t3.Kind != cos.TokHexString || string(t3.Bytes) != "Hello" {
		t.Fatalf("t3 = %q, err=%v", t3.Bytes, err)
	}

	// UTF-16BE BOM text decode
	utf16Bytes := []byte{0xFE, 0xFF, 0x00, 'P', 0x00, 'D', 0x00, 'F', 0x20, 0x14, 0x00, '2'}
	if got := cos.DecodePDFText(utf16Bytes); got != "PDF—2" {
		t.Fatalf("DecodePDFText(UTF-16BE) = %q, want PDF—2", got)
	}
}

func TestIndirectStreamLengthAndBrokenXRef(t *testing.T) {
	ctx := context.Background()
	strict := native.StrictProfile()

	// Build a minimal PDF whose stream /Length is an indirect reference `5 0 R`
	var buf bytes.Buffer
	buf.WriteString("%PDF-1.4\n")
	o1 := buf.Len()
	buf.WriteString("1 0 obj\n<< /Type /Catalog /Pages 2 0 R >>\nendobj\n")
	o2 := buf.Len()
	buf.WriteString("2 0 obj\n<< /Type /Pages /Kids [3 0 R] /Count 1 /MediaBox [0 0 100 100] >>\nendobj\n")
	o3 := buf.Len()
	buf.WriteString("3 0 obj\n<< /Type /Page /Parent 2 0 R /Contents 4 0 R >>\nendobj\n")
	o4 := buf.Len()
	buf.WriteString("4 0 obj\n<< /Length 5 0 R >>\nstream\nq Q\n\nendstream\nendobj\n")
	o5 := buf.Len()
	buf.WriteString("5 0 obj\n4\nendobj\n")
	xref := buf.Len()
	fmt.Fprintf(&buf, "xref\n0 6\n0000000000 65535 f \n%010d 00000 n \n%010d 00000 n \n%010d 00000 n \n%010d 00000 n \n%010d 00000 n \n", o1, o2, o3, o4, o5)
	fmt.Fprintf(&buf, "trailer\n<< /Size 6 /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", xref)

	f, err := cos.Open(ctx, buf.Bytes(), strict)
	if err != nil {
		t.Fatalf("cos.Open indirect /Length: %v", err)
	}
	v, err := f.Resolve(ctx, cos.Ref{Obj: 4, Gen: 0})
	if err != nil {
		t.Fatalf("Resolve stream: %v", err)
	}
	decoded, err := f.DecodeStream(ctx, v.(*cos.Stream))
	if err != nil || string(decoded) != "q Q\n" {
		t.Fatalf("DecodeStream = %q, err=%v", decoded, err)
	}

	// Broken xref fixture declines with FeatureBrokenXRef under strict,
	// and recovers with audit entries under DefaultProfile (GateRepair open).
	broken, err := os.ReadFile(filepath.Join("..", "..", "conformance", "testdata", "micro", "23-broken-xref.pdf"))
	if err != nil {
		t.Fatalf("read 23-broken-xref.pdf: %v", err)
	}
	_, berr := cos.Open(ctx, broken, strict)
	var dec *native.DeclinedError
	if !errors.As(berr, &dec) || len(dec.Features) != 1 || dec.Features[0] != native.FeatureBrokenXRef {
		t.Fatalf("expected DECLINED(broken-xref), got %v", berr)
	}

	repairProf := native.DefaultProfile()
	rf, rerr := cos.Open(ctx, broken, repairProf)
	if rerr != nil {
		t.Fatalf("expected DefaultProfile to repair 23-broken-xref.pdf, got %v", rerr)
	}
	if len(rf.Repairs()) == 0 {
		t.Fatalf("expected non-empty Repairs() audit log on repaired xref")
	}

	// Wrong stream /Length + missing endobj declines under strict and repairs under DefaultProfile
	malformed := []byte("%PDF-1.4\n1 0 obj\n<< /Type /Catalog /Pages 2 0 R >>\n2 0 obj\n<< /Type /Pages /Kids [3 0 R] /Count 1 /MediaBox [0 0 100 100] >>\nendobj\n3 0 obj\n<< /Type /Page /Parent 2 0 R /Contents 4 0 R >>\nendobj\n4 0 obj\n<< /Length 999 >>\nstream\nq Q\nendstream\ntrailer\n<< /Root 1 0 R >>\n%%EOF\n")
	if _, serr := cos.Open(ctx, malformed, strict); !errors.As(serr, &dec) {
		t.Fatalf("expected strict profile to decline malformed PDF, got %v", serr)
	}
	mf, merr := cos.Open(ctx, malformed, repairProf)
	if merr != nil {
		t.Fatalf("expected repair profile to recover malformed PDF, got %v", merr)
	}
	mv, merr := mf.Resolve(ctx, cos.Ref{Obj: 4, Gen: 0})
	if merr != nil {
		t.Fatalf("Resolve repaired stream: %v", merr)
	}
	mdec, merr := mf.DecodeStream(ctx, mv.(*cos.Stream))
	if merr != nil || string(mdec) != "q Q" {
		t.Fatalf("repaired stream = %q, err=%v", mdec, merr)
	}
	if len(mf.Repairs()) < 2 {
		t.Fatalf("expected multiple repair log entries, got %v", mf.Repairs())
	}

	// Non-PDF garbage fails immediately with syntax error (not DeclinedError)
	if _, gerr := cos.Open(ctx, []byte("not a pdf document at all"), strict); gerr == nil || errors.As(gerr, &dec) {
		t.Fatalf("expected non-PDF input to return hard error, got %v", gerr)
	}
}

func FuzzCOSOpen(f *testing.F) {
	microDir := filepath.Join("..", "..", "conformance", "testdata", "micro")
	if entries, err := os.ReadDir(microDir); err == nil {
		for _, e := range entries {
			if filepath.Ext(e.Name()) == ".pdf" {
				if raw, rerr := os.ReadFile(filepath.Join(microDir, e.Name())); rerr == nil {
					f.Add(raw)
				}
			}
		}
	}

	f.Fuzz(func(t *testing.T, data []byte) {
		prof := native.StrictProfile()
		if len(data)%2 == 1 {
			prof = native.DefaultProfile()
		}
		prof.Budget.MaxFileBytes = 1 << 20
		prof.Budget.MaxObjects = 2000
		prof.Budget.MaxStreamBytes = 64 << 10
		prof.Budget.MaxInflatedBytes = 256 << 10
		prof.Budget.MaxDepth = 16

		ctx := context.Background()
		cf, err := cos.Open(ctx, data, prof)
		if err != nil || cf == nil {
			return
		}
		for _, id := range cf.ObjectIDs() {
			val, rerr := cf.Resolve(ctx, cos.Ref{Obj: id, Gen: 0})
			if rerr == nil {
				if st, ok := val.(*cos.Stream); ok {
					_, _ = cf.DecodeStream(ctx, st)
				}
			}
		}
	})
}

func TestJBIG2GlobalsCycleDepthAndErrorsRejected(t *testing.T) {
	ctx := context.Background()
	buildPDF := func(objects ...string) []byte {
		var b []byte
		b = append(b, "%PDF-1.5\n"...)
		offsets := make([]int, len(objects))
		for i, body := range objects {
			offsets[i] = len(b)
			b = append(b, []byte(fmt.Sprintf("%d 0 obj\n%s\nendobj\n", i+1, body))...)
		}
		xref := len(b)
		b = append(b, []byte(fmt.Sprintf("xref\n0 %d\n0000000000 65535 f \n", len(objects)+1))...)
		for _, off := range offsets {
			b = append(b, []byte(fmt.Sprintf("%010d 00000 n \n", off))...)
		}
		b = append(b, []byte(fmt.Sprintf("trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", len(objects)+1, xref))...)
		return b
	}

	// 1. Direct self-cycle (object 4 JBIG2Globals -> 4 0 R) must fail closed without stack overflow.
	selfCycle := buildPDF(
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 72 72] >>",
		"<< /Type /XObject /Subtype /Image /Width 1 /Height 1 /Filter /JBIG2Decode /DecodeParms << /JBIG2Globals 4 0 R >> /Length 4 >>\nstream\n\x00\x00\x00\x00\nendstream",
	)
	cf, err := cos.Open(ctx, selfCycle, native.DefaultProfile())
	if err != nil {
		t.Fatalf("cos.Open(selfCycle): %v", err)
	}
	v4, err := cf.Resolve(ctx, cos.Ref{Obj: 4, Gen: 0})
	if err != nil {
		t.Fatalf("Resolve(4): %v", err)
	}
	st4 := v4.(*cos.Stream)
	if _, err := cf.DecodeStream(ctx, st4); err == nil {
		t.Fatal("expected DecodeStream on self-cyclic JBIG2Globals to fail")
	}
	if _, _, _, err := cf.DecodeImageStream(ctx, st4, native.DefaultProfile()); err == nil {
		t.Fatal("expected DecodeImageStream on self-cyclic JBIG2Globals to fail")
	}
	if _, _, err := cf.ExtractFilterSteps(ctx, st4.Dict); err == nil {
		t.Fatal("expected ExtractFilterSteps on self-cyclic JBIG2Globals to fail")
	}

	// 2. Mutual cycle (4 -> 5 -> 4) must fail closed.
	mutualCycle := buildPDF(
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 72 72] >>",
		"<< /Filter /JBIG2Decode /DecodeParms << /JBIG2Globals 5 0 R >> /Length 4 >>\nstream\n\x00\x00\x00\x00\nendstream",
		"<< /Filter /JBIG2Decode /DecodeParms << /JBIG2Globals 4 0 R >> /Length 4 >>\nstream\n\x00\x00\x00\x00\nendstream",
	)
	cf2, err := cos.Open(ctx, mutualCycle, native.DefaultProfile())
	if err != nil {
		t.Fatalf("cos.Open(mutualCycle): %v", err)
	}
	mv4, _ := cf2.Resolve(ctx, cos.Ref{Obj: 4, Gen: 0})
	if _, _, _, err := cf2.DecodeImageStream(ctx, mv4.(*cos.Stream), native.DefaultProfile()); err == nil {
		t.Fatal("expected DecodeImageStream on mutual JBIG2Globals cycle to fail")
	}

	// 3. Chain exceeding MaxDepth=2 must fail closed.
	prof := native.DefaultProfile()
	prof.Budget.MaxDepth = 2
	deepChain := buildPDF(
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 72 72] >>",
		"<< /Filter /JBIG2Decode /DecodeParms << /JBIG2Globals 5 0 R >> /Length 4 >>\nstream\n\x00\x00\x00\x00\nendstream",
		"<< /Filter /JBIG2Decode /DecodeParms << /JBIG2Globals 6 0 R >> /Length 4 >>\nstream\n\x00\x00\x00\x00\nendstream",
		"<< /Filter /FlateDecode /Length 4 >>\nstream\nbad!\nendstream",
	)
	cf3, err := cos.Open(ctx, deepChain, prof)
	if err != nil {
		t.Fatalf("cos.Open(deepChain): %v", err)
	}
	dv4, _ := cf3.Resolve(ctx, cos.Ref{Obj: 4, Gen: 0})
	if _, _, _, err := cf3.DecodeImageStream(ctx, dv4.(*cos.Stream), prof); err == nil {
		t.Fatal("expected JBIG2Globals chain exceeding MaxDepth to fail")
	}

	// 4. Corrupt JBIG2Globals stream error must propagate (even within MaxDepth).
	prof4 := native.DefaultProfile()
	cf4, err := cos.Open(ctx, deepChain, prof4)
	if err != nil {
		t.Fatalf("cos.Open(corruptGlobals): %v", err)
	}
	cv4, _ := cf4.Resolve(ctx, cos.Ref{Obj: 4, Gen: 0})
	if _, _, _, err := cf4.DecodeImageStream(ctx, cv4.(*cos.Stream), prof4); err == nil {
		t.Fatal("expected corrupt JBIG2Globals Flate stream error to propagate")
	}
}

func TestFaxKPreservesCodingScheme(t *testing.T) {
	for _, k := range []int64{1 << 32, -(1 << 32), 4, 0} {
		d := cos.Dict{Entries: []cos.DictEntry{{Key: "K", Val: cos.Int(k)}}}
		got := cos.ExtractSingleFilterParams(d).K
		if (got > 0) != (k > 0) || (got < 0) != (k < 0) {
			t.Fatalf("K=%d selected the coding scheme for %d", k, got)
		}
	}
}
