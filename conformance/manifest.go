// Copyright (c) 2026 Neomantra Corp
// SPDX-License-Identifier: MIT

// Package conformance implements the differential conformance harness,
// perceptual pixel comparison, oracle cache, baseline ratchet, and triage tools
// proving ntpdf's pure-Go native renderer against PDFium.
package conformance

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"nimbleterminal.dev/ntpdf/native"
)

// Tier classifies where a corpus PDF comes from.
type Tier string

const (
	TierMicro   Tier = "micro"
	TierPublic  Tier = "public"
	TierRegress Tier = "regress"
	TierPrivate Tier = "private"
)

// CorpusEntry describes one PDF fixture in conformance/corpus.toml (or a
// runtime-discovered private fixture from NTPDF_PRIVATE_CORPUS).
type CorpusEntry struct {
	ID             string           `json:"id"`
	Path           string           `json:"path"` // Relative to repository root (except TierPrivate)
	Tier           Tier             `json:"tier"`
	SHA256         string           `json:"sha256"`
	SourceURL      string           `json:"source_url"`
	License        string           `json:"license"`
	Tags           []native.Feature `json:"tags"`
	OracleOverride bool             `json:"oracle_override,omitempty"`
	Notes          string           `json:"notes,omitempty"`
}

// Manifest holds the ordered list of corpus entries.
type Manifest struct {
	Entries []CorpusEntry `json:"entries"`
}

// LoadManifest parses a corpus.toml file using a strict, zero-dependency parser
// supporting [[file]] tables with string, boolean, and string-array fields.
// If NTPDF_PRIVATE_CORPUS is set to a directory path, *.pdf files in that
// directory are appended under TierPrivate without ever writing them to disk.
func LoadManifest(manifestPath string) (*Manifest, error) {
	raw, err := os.ReadFile(manifestPath)
	if err != nil {
		return nil, err
	}
	m, err := ParseManifestTOML(string(raw))
	if err != nil {
		return nil, fmt.Errorf("%s: %w", manifestPath, err)
	}
	if privDir := strings.TrimSpace(os.Getenv("NTPDF_PRIVATE_CORPUS")); privDir != "" {
		privEntries, err := discoverPrivateCorpus(privDir)
		if err != nil {
			return nil, fmt.Errorf("NTPDF_PRIVATE_CORPUS (%s): %w", privDir, err)
		}
		m.Entries = append(m.Entries, privEntries...)
	}
	return m, nil
}

func discoverPrivateCorpus(dir string) ([]CorpusEntry, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var out []CorpusEntry
	for _, de := range entries {
		if de.IsDir() || !strings.HasSuffix(strings.ToLower(de.Name()), ".pdf") {
			continue
		}
		full := filepath.Join(dir, de.Name())
		data, err := os.ReadFile(full)
		if err != nil {
			return nil, err
		}
		sum := sha256.Sum256(data)
		out = append(out, CorpusEntry{
			ID:        "private/" + strings.TrimSuffix(de.Name(), filepath.Ext(de.Name())),
			Path:      full,
			Tier:      TierPrivate,
			SHA256:    hex.EncodeToString(sum[:]),
			SourceURL: "local://NTPDF_PRIVATE_CORPUS",
			License:   "Proprietary",
		})
	}
	return out, nil
}

// ParseManifestTOML parses conformance/corpus.toml.
func ParseManifestTOML(src string) (*Manifest, error) {
	var m Manifest
	var cur *CorpusEntry
	flush := func() error {
		if cur == nil {
			return nil
		}
		if cur.ID == "" || cur.Path == "" || cur.SHA256 == "" || cur.License == "" {
			return fmt.Errorf("incomplete [[file]] entry %q (id, path, sha256, and license are required)", cur.ID)
		}
		if cur.Tier == "" {
			cur.Tier = TierMicro
		}
		m.Entries = append(m.Entries, *cur)
		cur = nil
		return nil
	}

	sc := bufio.NewScanner(strings.NewReader(src))
	lineNo := 0
	for sc.Scan() {
		lineNo++
		line := stripTOMLComment(sc.Text())
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if line == "[[file]]" {
			if err := flush(); err != nil {
				return nil, fmt.Errorf("line %d: %w", lineNo, err)
			}
			cur = &CorpusEntry{}
			continue
		}
		if cur == nil {
			return nil, fmt.Errorf("line %d: unexpected key outside [[file]] table: %s", lineNo, line)
		}
		key, val, ok := strings.Cut(line, "=")
		if !ok {
			return nil, fmt.Errorf("line %d: expected key = value", lineNo)
		}
		key = strings.TrimSpace(key)
		val = strings.TrimSpace(val)
		switch key {
		case "id":
			s, err := strconv.Unquote(val)
			if err != nil {
				return nil, fmt.Errorf("line %d: invalid string for id: %w", lineNo, err)
			}
			cur.ID = s
		case "path":
			s, err := strconv.Unquote(val)
			if err != nil {
				return nil, fmt.Errorf("line %d: invalid string for path: %w", lineNo, err)
			}
			cur.Path = s
		case "tier":
			s, err := strconv.Unquote(val)
			if err != nil {
				return nil, fmt.Errorf("line %d: invalid string for tier: %w", lineNo, err)
			}
			cur.Tier = Tier(s)
		case "sha256":
			s, err := strconv.Unquote(val)
			if err != nil {
				return nil, fmt.Errorf("line %d: invalid string for sha256: %w", lineNo, err)
			}
			cur.SHA256 = strings.ToLower(s)
		case "source_url":
			s, err := strconv.Unquote(val)
			if err != nil {
				return nil, fmt.Errorf("line %d: invalid string for source_url: %w", lineNo, err)
			}
			cur.SourceURL = s
		case "license", "licence":
			s, err := strconv.Unquote(val)
			if err != nil {
				return nil, fmt.Errorf("line %d: invalid string for %s: %w", lineNo, key, err)
			}
			cur.License = s
		case "notes":
			s, err := strconv.Unquote(val)
			if err != nil {
				return nil, fmt.Errorf("line %d: invalid string for notes: %w", lineNo, err)
			}
			cur.Notes = s
		case "oracle_override":
			b, err := strconv.ParseBool(val)
			if err != nil {
				return nil, fmt.Errorf("line %d: invalid bool for oracle_override: %w", lineNo, err)
			}
			cur.OracleOverride = b
		case "tags":
			tags, err := parseTOMLStringArray(val)
			if err != nil {
				return nil, fmt.Errorf("line %d: invalid tags array: %w", lineNo, err)
			}
			for _, t := range tags {
				cur.Tags = append(cur.Tags, native.Feature(t))
			}
			cur.Tags = native.NormalizeFeatures(cur.Tags)
		default:
			return nil, fmt.Errorf("line %d: unknown [[file]] key %q", lineNo, key)
		}
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	if err := flush(); err != nil {
		return nil, err
	}
	return &m, nil
}

func stripTOMLComment(s string) string {
	inQuotes := false
	escaped := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		if escaped {
			escaped = false
			continue
		}
		if c == '\\' && inQuotes {
			escaped = true
			continue
		}
		if c == '"' {
			inQuotes = !inQuotes
			continue
		}
		if c == '#' && !inQuotes {
			return s[:i]
		}
	}
	return s
}

func parseTOMLStringArray(val string) ([]string, error) {
	if !strings.HasPrefix(val, "[") || !strings.HasSuffix(val, "]") {
		return nil, errors.New("expected [...]")
	}
	body := strings.TrimSpace(val[1 : len(val)-1])
	if body == "" {
		return nil, nil
	}
	var out []string
	for len(body) > 0 {
		body = strings.TrimSpace(body)
		if body == "" {
			break
		}
		if body[0] != '"' {
			return nil, fmt.Errorf("expected quoted string at %q", body)
		}
		end := 1
		escaped := false
		for end < len(body) {
			if escaped {
				escaped = false
				end++
				continue
			}
			if body[end] == '\\' {
				escaped = true
				end++
				continue
			}
			if body[end] == '"' {
				break
			}
			end++
		}
		if end >= len(body) {
			return nil, errors.New("unterminated string in array")
		}
		s, err := strconv.Unquote(body[:end+1])
		if err != nil {
			return nil, err
		}
		out = append(out, s)
		body = strings.TrimSpace(body[end+1:])
		if strings.HasPrefix(body, ",") {
			body = strings.TrimSpace(body[1:])
		} else if body != "" {
			return nil, fmt.Errorf("expected comma in array before %q", body)
		}
	}
	return out, nil
}

// FormatManifestTOML renders Manifest deterministically as corpus.toml content
// (excluding runtime TierPrivate entries, which must never be committed).
func FormatManifestTOML(m *Manifest) string {
	var b strings.Builder
	b.WriteString("# ntpdf conformance corpus manifest.\n")
	b.WriteString("# Every entry records its exact SHA-256, provenance URL, licence, and feature tags.\n")
	b.WriteString("# Tier 'public' files live in conformance/.corpora/ (fetched by script, not committed).\n")
	b.WriteString("# Tier 'private' files are discovered at runtime via NTPDF_PRIVATE_CORPUS and never written here.\n\n")

	for _, e := range m.Entries {
		if e.Tier == TierPrivate {
			continue
		}
		b.WriteString("[[file]]\n")
		fmt.Fprintf(&b, "id = %s\n", strconv.Quote(e.ID))
		fmt.Fprintf(&b, "path = %s\n", strconv.Quote(filepath.ToSlash(e.Path)))
		fmt.Fprintf(&b, "tier = %s\n", strconv.Quote(string(e.Tier)))
		fmt.Fprintf(&b, "sha256 = %s\n", strconv.Quote(strings.ToLower(e.SHA256)))
		fmt.Fprintf(&b, "source_url = %s\n", strconv.Quote(e.SourceURL))
		fmt.Fprintf(&b, "license = %s\n", strconv.Quote(e.License))
		tags := slices.Clone(e.Tags)
		slices.Sort(tags)
		quotedTags := make([]string, len(tags))
		for i, t := range tags {
			quotedTags[i] = strconv.Quote(string(t))
		}
		fmt.Fprintf(&b, "tags = [%s]\n", strings.Join(quotedTags, ", "))
		if e.OracleOverride {
			b.WriteString("oracle_override = true\n")
		}
		if e.Notes != "" {
			fmt.Fprintf(&b, "notes = %s\n", strconv.Quote(e.Notes))
		}
		b.WriteByte('\n')
	}
	return b.String()
}

// ReadEntryBytes resolves Path relative to repoRoot (unless already absolute),
// reads the file, and verifies its SHA-256 digest matches e.SHA256.
// For non-committed TierPublic entries that have not been fetched locally,
// os.ErrNotExist is returned so the runner can report them as skipped-unfetched
// unless --require-public is set.
func ReadEntryBytes(repoRoot string, e CorpusEntry) ([]byte, error) {
	full := e.Path
	if !filepath.IsAbs(full) {
		full = filepath.Join(repoRoot, filepath.FromSlash(e.Path))
	}
	data, err := os.ReadFile(full)
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(data)
	got := hex.EncodeToString(sum[:])
	if !strings.EqualFold(got, e.SHA256) {
		return nil, fmt.Errorf("SHA-256 mismatch for %s: got %s, want %s", e.ID, got, e.SHA256)
	}
	return data, nil
}
