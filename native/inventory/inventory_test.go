// Copyright (c) 2026 Neomantra Corp
// SPDX-License-Identifier: MIT

package inventory_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"nimbleterminal.dev/ntpdf/native"
	"nimbleterminal.dev/ntpdf/native/inventory"
)

func TestInspectDeterminismAndActiveContentGate(t *testing.T) {
	ctx := context.Background()
	jsPDF, err := os.ReadFile(filepath.Join("..", "..", "conformance", "testdata", "micro", "24-declined-js-xfa.pdf"))
	if err != nil {
		t.Fatalf("read 24-declined-js-xfa.pdf: %v", err)
	}

	// Under strict (RefuseActiveContent=false), Inspect succeeds and reports javascript + xfa + acroform,
	// while DeclinedForPage(1) declines on xfa/acroform.
	rep1, err := inventory.Inspect(ctx, jsPDF, native.StrictProfile())
	if err != nil {
		t.Fatalf("Inspect strict: %v", err)
	}
	rep2, err := inventory.Inspect(ctx, jsPDF, native.StrictProfile())
	if err != nil {
		t.Fatalf("Inspect strict 2: %v", err)
	}
	b1, _ := json.Marshal(rep1)
	b2, _ := json.Marshal(rep2)
	if !bytes.Equal(b1, b2) {
		t.Fatal("inventory.Inspect output is not deterministic")
	}
	if !rep1.Has(native.FeatureJavaScript) || !rep1.Has(native.FeatureXFA) {
		t.Fatalf("expected javascript and xfa in inventory, got %v", rep1.FeatureNames())
	}

	// Under locked (RefuseActiveContent=true), Inspect declines upfront at document level with javascript & xfa!
	locked, _ := native.BuiltinProfile("locked")
	_, lerr := inventory.Inspect(ctx, jsPDF, locked)
	var dec *native.DeclinedError
	if !errors.As(lerr, &dec) {
		t.Fatalf("expected DeclinedError under locked profile, got %v", lerr)
	}
}

func FuzzInventoryInspect(f *testing.F) {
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
		prof.Budget.MaxPages = 64
		prof.Budget.MaxStreamBytes = 64 << 10
		prof.Budget.MaxInflatedBytes = 256 << 10
		prof.Budget.MaxDepth = 16
		prof.Budget.MaxOperators = 5000

		rep, _ := inventory.Inspect(context.Background(), data, prof)
		if rep != nil {
			_ = rep.DeclinedForPage(1, prof)
		}
	})
}
