// Copyright (c) 2026 Neomantra Corp
// SPDX-License-Identifier: MIT

package conformance_test

import (
	"context"
	"image"
	"image/color"
	"image/draw"
	"os"
	"path/filepath"
	"testing"

	"nimbleterminal.dev/ntpdf/conformance"
	"nimbleterminal.dev/ntpdf/native"
)

func TestComparePixelsPerceptual(t *testing.T) {
	w, h := 200, 200
	a := image.NewRGBA(image.Rect(0, 0, w, h))
	b := image.NewRGBA(image.Rect(0, 0, w, h))
	white := color.RGBA{255, 255, 255, 255}
	draw.Draw(a, a.Bounds(), image.NewUniform(white), image.Point{}, draw.Src)
	draw.Draw(b, b.Bounds(), image.NewUniform(white), image.Point{}, draw.Src)

	// Identical solid rectangle with a slight 1px AA fringe difference -> should PASS.
	navy := color.RGBA{30, 60, 140, 255}
	draw.Draw(a, image.Rect(40, 40, 160, 160), image.NewUniform(navy), image.Point{}, draw.Src)
	draw.Draw(b, image.Rect(40, 40, 160, 160), image.NewUniform(navy), image.Point{}, draw.Src)
	for x := 40; x < 160; x++ {
		b.SetRGBA(x, 39, color.RGBA{242, 244, 250, 255})
	}
	resPass := conformance.ComparePixels(150, a, b, conformance.DefaultThresholds(), true)
	if !resPass.Pass {
		t.Fatalf("expected minor AA fringe to pass, got: %s", resPass.Reason)
	}
	if resPass.Heatmap == nil {
		t.Fatal("expected non-nil heatmap")
	}

	// Missing 12x12 glyph/shape -> eroded connected cluster = 100+ px > 64 px -> must FAIL even though fraction < 0.5%!
	draw.Draw(b, image.Rect(90, 90, 102, 102), image.NewUniform(white), image.Point{}, draw.Src)
	resFail := conformance.ComparePixels(150, a, b, conformance.DefaultThresholds(), false)
	if resFail.Pass {
		t.Fatalf("expected 12x12 missing region to fail cluster threshold, but passed (cluster=%d, frac=%.5f)",
			resFail.WorstConnectedRegion, resFail.BadPixelFraction)
	}
}

func TestManifestRoundTripAndRatchet(t *testing.T) {
	orig := &conformance.Manifest{
		Entries: []conformance.CorpusEntry{
			{
				ID:        "micro/01-blank",
				Path:      "conformance/testdata/micro/01-blank.pdf",
				Tier:      conformance.TierMicro,
				SHA256:    "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
				SourceURL: "generated://test",
				License:   "MIT",
				Tags:      []native.Feature{native.FeatureXRefTable, native.FeatureFlate},
				Notes:     "test fixture",
			},
		},
	}
	tomlText := conformance.FormatManifestTOML(orig)
	parsed, err := conformance.ParseManifestTOML(tomlText)
	if err != nil {
		t.Fatalf("ParseManifestTOML: %v", err)
	}
	if len(parsed.Entries) != 1 || parsed.Entries[0].ID != "micro/01-blank" || len(parsed.Entries[0].Tags) != 2 {
		t.Fatalf("unexpected parsed manifest: %+v", parsed)
	}

	rep := &conformance.Report{
		Pass: 1,
		Files: []conformance.FileResult{
			{
				ID:   "micro/01-blank",
				Tier: conformance.TierMicro,
				Pages: []conformance.PageResult{
					{FileID: "micro/01-blank", PageNum: 1, Outcome: conformance.OutcomeDeclined},
				},
			},
			{
				ID:               "public/unfetched-doc",
				Tier:             conformance.TierPublic,
				SkippedUnfetched: true,
			},
		},
	}
	reg := rep.CheckRatchet(conformance.Baseline{PassingPages: []string{"micro/01-blank#1", "public/unfetched-doc#1"}})
	if len(reg) != 1 || reg[0] != "micro/01-blank#1" {
		t.Fatalf("expected regression only on micro/01-blank#1 (skipping unfetched public file), got %v", reg)
	}

	// Updating baseline when optional public files are unfetched must preserve their baseline keys.
	repPass := &conformance.Report{
		Pass: 1,
		Files: []conformance.FileResult{
			{
				ID:   "micro/01-blank",
				Tier: conformance.TierMicro,
				Pages: []conformance.PageResult{
					{FileID: "micro/01-blank", PageNum: 1, Outcome: conformance.OutcomePass},
				},
			},
			{
				ID:               "public/unfetched-doc",
				Tier:             conformance.TierPublic,
				SkippedUnfetched: true,
			},
		},
	}
	merged := repPass.MergedBaselineKeys(conformance.Baseline{
		PassingPages: []string{"micro/01-blank#1", "public/unfetched-doc#1", "public/unfetched-doc#2"},
	})
	if len(merged) != 3 || merged[0] != "micro/01-blank#1" || merged[1] != "public/unfetched-doc#1" || merged[2] != "public/unfetched-doc#2" {
		t.Fatalf("MergedBaselineKeys dropped unfetched public entries: got %v", merged)
	}
}

func TestEndToEndCorpusRun(t *testing.T) {
	root := filepath.Join("..")
	manifestPath := filepath.Join(root, "conformance", "corpus.toml")
	if _, err := os.Stat(manifestPath); err != nil {
		t.Skip("corpus.toml not yet generated")
	}
	m, err := conformance.LoadManifest(manifestPath)
	if err != nil {
		t.Fatalf("LoadManifest: %v", err)
	}
	oracle := &conformance.Oracle{
		CacheDir:    filepath.Join(root, "conformance", ".cache"),
		ExpectedDir: filepath.Join(root, "conformance", "expected"),
	}
	rep, err := conformance.Run(context.Background(), m, conformance.RunConfig{
		RepoRoot: root,
		Profile:  native.StrictProfile(),
		Oracle:   oracle,
	})
	if err != nil {
		t.Fatalf("conformance.Run: %v", err)
	}
	if rep.TotalPages == 0 {
		t.Fatal("expected non-zero pages in corpus")
	}
	if rep.Diff != 0 || rep.Error != 0 || rep.Panic != 0 || rep.Timeout != 0 {
		t.Fatalf("unexpected failures: DIFF=%d ERROR=%d PANIC=%d TIMEOUT=%d",
			rep.Diff, rep.Error, rep.Panic, rep.Timeout)
	}

	baselinePath := filepath.Join(root, "conformance", "baseline.json")
	baseline, err := conformance.LoadBaseline(baselinePath)
	if err != nil {
		t.Fatalf("LoadBaseline(%s): %v", baselinePath, err)
	}
	if len(baseline.PassingPages) == 0 {
		t.Fatalf("expected non-empty PassingPages in %s", baselinePath)
	}
	if regressions := rep.CheckRatchet(baseline); len(regressions) > 0 {
		t.Fatalf("ratchet regression (%d previously passing pages regressed): %v", len(regressions), regressions)
	}
}
