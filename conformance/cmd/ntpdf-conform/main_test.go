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
