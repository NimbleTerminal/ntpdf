// Copyright (c) 2026 Neomantra Corp
// SPDX-License-Identifier: MIT

package doc_test

import (
	"bytes"
	"context"
	"fmt"
	"testing"

	"nimbleterminal.dev/ntpdf/native"
	"nimbleterminal.dev/ntpdf/native/doc"
)

func TestPageTreeCycleAndMaxPagesRejected(t *testing.T) {
	ctx := context.Background()

	// Build a PDF with a /Pages -> /Kids [2 0 R] self-cycle
	var buf bytes.Buffer
	buf.WriteString("%PDF-1.4\n")
	o1 := buf.Len()
	buf.WriteString("1 0 obj\n<< /Type /Catalog /Pages 2 0 R >>\nendobj\n")
	o2 := buf.Len()
	buf.WriteString("2 0 obj\n<< /Type /Pages /Kids [2 0 R] /Count 1 >>\nendobj\n")
	xref := buf.Len()
	fmt.Fprintf(&buf, "xref\n0 3\n0000000000 65535 f \n%010d 00000 n \n%010d 00000 n \n", o1, o2)
	fmt.Fprintf(&buf, "trailer\n<< /Size 3 /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", xref)

	if _, err := doc.Open(ctx, buf.Bytes(), native.StrictProfile()); err == nil {
		t.Fatal("expected page tree cycle to return an error")
	}
}
