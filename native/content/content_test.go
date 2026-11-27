// Copyright (c) 2026 Neomantra Corp
// SPDX-License-Identifier: MIT

package content_test

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"nimbleterminal.dev/ntpdf/native"
	"nimbleterminal.dev/ntpdf/native/content"
	"nimbleterminal.dev/ntpdf/native/doc"
)

func TestVectorDisplayListAndSVGExport(t *testing.T) {
	ctx := context.Background()
	raw, err := os.ReadFile(filepath.Join("..", "..", "conformance", "testdata", "micro", "13-clip-form-xobject.pdf"))
	if err != nil {
		t.Fatalf("read 13-clip-form-xobject.pdf: %v", err)
	}
	d, err := doc.Open(ctx, raw, native.StrictProfile())
	if err != nil {
		t.Fatalf("doc.Open: %v", err)
	}
	dl, err := content.InterpretPage(ctx, d, 1, native.StrictProfile())
	if err != nil {
		t.Fatalf("InterpretPage: %v", err)
	}
	if len(dl.Items) == 0 {
		t.Fatal("expected non-empty display list")
	}
	svg := dl.SVGString()
	if !strings.Contains(svg, "<clipPath") || !strings.Contains(svg, "<path") {
		t.Fatalf("unexpected SVG output: %s", svg)
	}
}

func TestFormXObjectCycleGuard(t *testing.T) {
	var buf bytes.Buffer
	buf.WriteString("%PDF-1.4\n")
	o1 := buf.Len()
	buf.WriteString("1 0 obj\n<< /Type /Catalog /Pages 2 0 R >>\nendobj\n")
	o2 := buf.Len()
	buf.WriteString("2 0 obj\n<< /Type /Pages /Kids [3 0 R] /Count 1 >>\nendobj\n")
	o3 := buf.Len()
	buf.WriteString("3 0 obj\n<< /Type /Page /Parent 2 0 R /MediaBox [0 0 100 100] /Resources << /XObject << /Fm1 4 0 R >> >> /Contents 5 0 R >>\nendobj\n")
	o4 := buf.Len()
	buf.WriteString("4 0 obj\n<< /Type /XObject /Subtype /Form /BBox [0 0 100 100] /Resources << /XObject << /Fm1 4 0 R >> >> /Length 8 >>\nstream\n/Fm1 Do\n\nendstream\nendobj\n")
	o5 := buf.Len()
	buf.WriteString("5 0 obj\n<< /Length 8 >>\nstream\n/Fm1 Do\n\nendstream\nendobj\n")
	xr := buf.Len()
	fmt.Fprintf(&buf, "xref\n0 6\n0000000000 65535 f \n%010d 00000 n \n%010d 00000 n \n%010d 00000 n \n%010d 00000 n \n%010d 00000 n \ntrailer\n<< /Size 6 /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", o1, o2, o3, o4, o5, xr)

	d, err := doc.Open(context.Background(), buf.Bytes(), native.StrictProfile())
	if err != nil {
		t.Fatalf("doc.Open: %v", err)
	}
	if _, err := content.InterpretPage(context.Background(), d, 1, native.StrictProfile()); err == nil {
		t.Fatal("expected self-recursive Form XObject to return an error")
	}
}

func FuzzContentInterpret(f *testing.F) {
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
		prof.Budget.MaxFileBytes = 1 << 20
		prof.Budget.MaxObjects = 2000
		prof.Budget.MaxPages = 16
		prof.Budget.MaxStreamBytes = 64 << 10
		prof.Budget.MaxInflatedBytes = 256 << 10
		prof.Budget.MaxDepth = 16
		prof.Budget.MaxOperators = 5000

		ctx := context.Background()
		d, err := doc.Open(ctx, data, prof)
		if err != nil || d == nil {
			return
		}
		_, _ = content.InterpretPage(ctx, d, 1, prof)
	})
}
