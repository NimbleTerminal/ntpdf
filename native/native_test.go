// Copyright (c) 2026 Neomantra Corp
// SPDX-License-Identifier: MIT

package native_test

import (
	"errors"
	"testing"
	"time"

	"nimbleterminal.dev/ntpdf/native"
)

func TestZeroProfileClosedByDefault(t *testing.T) {
	var zero native.Profile
	if zero.AllowPDFiumFallback {
		t.Fatal("zero Profile must not allow PDFium fallback")
	}
	for _, info := range native.Registry() {
		if zero.AllowsFeature(info.Feature) {
			t.Fatalf("zero Profile unexpectedly allowed feature %q", info.Feature)
		}
		if zero.SupportsAndAllows(info.Feature) {
			t.Fatalf("zero Profile unexpectedly supported+allowed feature %q", info.Feature)
		}
	}
}

func TestParseProfileFailsClosedOnUnknownAndForbidden(t *testing.T) {
	if _, err := native.ParseProfile([]byte(`{"base":"strict","unknown_key":true}`)); err == nil {
		t.Fatal("expected unknown JSON field to fail closed")
	}
	if _, err := native.ParseProfile([]byte(`{"base":"strict","allow-features":["javascript"]}`)); err == nil {
		t.Fatal("expected permanently declined feature in allow-features to fail")
	}
	if _, err := native.ParseProfile([]byte(`{"gates":{"forbidden":true}}`)); err == nil {
		t.Fatal("expected opening forbidden gate to fail")
	}

	p, err := native.ParseProfile([]byte(`{"base":"locked","deny-features":["links"]}`))
	if err != nil {
		t.Fatalf("valid ParseProfile failed: %v", err)
	}
	if p.AllowsFeature(native.FeatureLinks) {
		t.Fatal("expected DenyFeatures to block links")
	}
	if p.AllowsFeature(native.FeatureLZW) {
		t.Fatal("expected locked profile to keep legacy-filter gate closed")
	}
}

func TestIntersectProfilesAndTighterBudget(t *testing.T) {
	serving, _ := native.BuiltinProfile("safe")
	serving.Budget.MaxPages = 50
	serving.Budget.Timeout = 3 * time.Second

	req, _ := native.BuiltinProfile("default")
	req.Budget.MaxPages = 500 // Attempt to widen -> must be clamped to 50
	req.DenyFeatures = []native.Feature{native.FeatureLZW}

	eff := native.IntersectProfiles(serving, req)
	if eff.Budget.MaxPages != 50 {
		t.Fatalf("MaxPages = %d, want 50", eff.Budget.MaxPages)
	}
	if eff.Budget.Timeout != 3*time.Second {
		t.Fatalf("Timeout = %v, want 3s", eff.Budget.Timeout)
	}
	if eff.AllowsFeature(native.FeatureRepair) {
		t.Fatal("serving profile did not open repair gate, intersection must keep it closed")
	}
	if eff.AllowsFeature(native.FeatureLZW) {
		t.Fatal("requested DenyFeatures must be honoured in intersection")
	}
	if !eff.RefuseActiveContent {
		t.Fatal("RefuseActiveContent must remain true from serving profile")
	}
}

func TestDeclinedErrorFormatting(t *testing.T) {
	err := native.Decline("unsupported page ops", native.FeatureType1, native.FeatureCID, native.FeatureType1)
	var dec *native.DeclinedError
	if !errors.As(err, &dec) {
		t.Fatalf("expected *DeclinedError, got %T", err)
	}
	if got, want := dec.Label(), "DECLINED(cid, type1)"; got != want {
		t.Fatalf("Label() = %q, want %q", got, want)
	}
}
