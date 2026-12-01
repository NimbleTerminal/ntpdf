// Copyright (c) 2026 Neomantra Corp
// SPDX-License-Identifier: MIT

package main

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"nimbleterminal.dev/ntpdf/conformance"
	"nimbleterminal.dev/ntpdf/native"
)

func TestCLIFailsAndPreservesBaselineOnOracleError(t *testing.T) {
	tmpRoot := t.TempDir()
	confDir := filepath.Join(tmpRoot, "conformance")
	microDir := filepath.Join(confDir, "testdata", "micro")
	if err := os.MkdirAll(microDir, 0o755); err != nil {
		t.Fatal(err)
	}

	srcPDF, err := os.ReadFile(filepath.Join("..", "..", "testdata", "micro", "24-declined-js-xfa.pdf"))
	if err != nil {
		t.Fatalf("read fixture: %v", err)
	}
	if err := os.WriteFile(filepath.Join(microDir, "24-declined-js-xfa.pdf"), srcPDF, 0o644); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(srcPDF)

	manifest := &conformance.Manifest{
		Entries: []conformance.CorpusEntry{{
			ID:        "micro/24-declined-js-xfa",
			Path:      "conformance/testdata/micro/24-declined-js-xfa.pdf",
			Tier:      conformance.TierMicro,
			SHA256:    hex.EncodeToString(sum[:]),
			SourceURL: "generated://test",
			License:   "MIT",
			Tags:      []native.Feature{native.FeatureJavaScript, native.FeatureXFA},
		}},
	}
	if err := os.WriteFile(filepath.Join(confDir, "corpus.toml"), []byte(conformance.FormatManifestTOML(manifest)), 0o644); err != nil {
		t.Fatal(err)
	}

	baselinePath := filepath.Join(confDir, "baseline.json")

	// Omit conformance/expected and conformance/.cache for a declined fixture
	// (not present in baseline.json, so CheckRatchet has 0 regressions) so
	// --cache-only records ERROR=1. CLI must fail and must NOT write baseline.json.
	err = runMain([]string{"-root", tmpRoot, "-cache-only", "-update-baseline"})
	if err == nil || !strings.Contains(err.Error(), "ERROR=1") {
		t.Fatalf("expected runMain to fail with ERROR=1, got %v", err)
	}

	if _, statErr := os.Stat(baselinePath); !os.IsNotExist(statErr) {
		t.Fatalf("expected baseline.json not to be written when ERROR=1, statErr=%v", statErr)
	}
}

func TestCLIPreservesTrackedReportWhenPublicUnfetchedAndHonorsFlags(t *testing.T) {
	tmpRoot := t.TempDir()
	confDir := filepath.Join(tmpRoot, "conformance")
	microDir := filepath.Join(confDir, "testdata", "micro")
	expDir := filepath.Join(confDir, "expected", "micro", "01-blank")
	if err := os.MkdirAll(microDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(expDir, 0o755); err != nil {
		t.Fatal(err)
	}

	srcPDF, err := os.ReadFile(filepath.Join("..", "..", "testdata", "micro", "01-blank.pdf"))
	if err != nil {
		t.Fatalf("read fixture: %v", err)
	}
	if err := os.WriteFile(filepath.Join(microDir, "01-blank.pdf"), srcPDF, 0o644); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"oracle.json", "oracle-p1-72dpi.png", "oracle-p1-150dpi.png"} {
		raw, rerr := os.ReadFile(filepath.Join("..", "..", "expected", "micro", "01-blank", name))
		if rerr != nil {
			t.Fatalf("read expected %s: %v", name, rerr)
		}
		if err := os.WriteFile(filepath.Join(expDir, name), raw, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	sum := sha256.Sum256(srcPDF)

	manifest := &conformance.Manifest{
		Entries: []conformance.CorpusEntry{
			{
				ID:        "micro/01-blank",
				Path:      "conformance/testdata/micro/01-blank.pdf",
				Tier:      conformance.TierMicro,
				SHA256:    hex.EncodeToString(sum[:]),
				SourceURL: "generated://test",
				License:   "MIT",
				Tags:      []native.Feature{native.FeatureXRefTable},
			},
			{
				ID:        "public/missing-doc",
				Path:      "conformance/.corpora/public/missing-doc.pdf",
				Tier:      conformance.TierPublic,
				SHA256:    "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
				SourceURL: "https://example.invalid/missing-doc.pdf",
				License:   "Apache-2.0",
				Tags:      []native.Feature{native.FeatureXRefTable},
			},
		},
	}
	if err := os.WriteFile(filepath.Join(confDir, "corpus.toml"), []byte(conformance.FormatManifestTOML(manifest)), 0o644); err != nil {
		t.Fatal(err)
	}

	reportMDPath := filepath.Join(confDir, "REPORT.md")
	const trackedSentinel = "# Committed 76-file report sentinel\n"
	if err := os.WriteFile(reportMDPath, []byte(trackedSentinel), 0o644); err != nil {
		t.Fatal(err)
	}

	// 1. --no-write neither writes report.json nor touches REPORT.md.
	if err := runMain([]string{"-root", tmpRoot, "-cache-only", "-no-write"}); err != nil {
		t.Fatalf("runMain(-no-write) failed: %v", err)
	}
	if _, statErr := os.Stat(filepath.Join(confDir, "report.json")); !os.IsNotExist(statErr) {
		t.Fatalf("expected report.json not to be written under -no-write, got %v", statErr)
	}

	// 2. Default run with unfetched public file writes report.json but preserves tracked REPORT.md.
	if err := runMain([]string{"-root", tmpRoot, "-cache-only"}); err != nil {
		t.Fatalf("runMain(-cache-only) failed: %v", err)
	}
	gotMD, err := os.ReadFile(reportMDPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(gotMD) != trackedSentinel {
		t.Fatalf("REPORT.md was overwritten on partial run: got %q, want %q", string(gotMD), trackedSentinel)
	}

	// 3. --require-public fails closed when the public entry is unfetched.
	if err := runMain([]string{"-root", tmpRoot, "-cache-only", "-require-public", "-no-write"}); err == nil {
		t.Fatal("expected -require-public to fail when public corpus file is missing")
	}
}
