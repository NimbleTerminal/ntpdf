// Copyright (c) 2026 Neomantra Corp
// SPDX-License-Identifier: MIT

// Command ntpdf-conform runs the ntpdf native renderer conformance harness,
// maintains the baseline ratchet, generates deterministic micro-fixtures, and
// provides interactive triage subcommands (`show`, `reduce`, `trace`, `calibrate`).
package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"nimbleterminal.dev/ntpdf/conformance"
	"nimbleterminal.dev/ntpdf/conformance/gen"
	"nimbleterminal.dev/ntpdf/native"
)

func main() {
	if err := runMain(os.Args[1:]); err != nil {
		fmt.Fprintf(os.Stderr, "ntpdf-conform: %v\n", err)
		os.Exit(1)
	}
}

func runMain(args []string) error {
	sub := "run"
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		sub = args[0]
		args = args[1:]
	}
	switch sub {
	case "run":
		return cmdRun(args)
	case "gen":
		return cmdGen(args)
	case "show":
		return cmdShow(args)
	case "reduce":
		return cmdReduce(args)
	case "trace":
		return cmdTrace(args)
	case "calibrate":
		return cmdCalibrate(args)
	case "fetch":
		return cmdFetch(args)
	default:
		return fmt.Errorf("unknown subcommand %q (expected run, gen, show, reduce, trace, calibrate, or fetch)", sub)
	}
}

func findRepoRoot() (string, error) {
	wd, err := os.Getwd()
	if err != nil {
		return "", err
	}
	cur := wd
	for {
		if _, err := os.Stat(filepath.Join(cur, "go.mod")); err == nil {
			if _, err2 := os.Stat(filepath.Join(cur, "pdfview.go")); err2 == nil {
				return cur, nil
			}
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return wd, nil
		}
		cur = parent
	}
}

func cmdGen(args []string) error {
	fs := flag.NewFlagSet("gen", flag.ContinueOnError)
	rootFlag := fs.String("root", "", "repository root directory")
	if err := fs.Parse(args); err != nil {
		return err
	}
	root := *rootFlag
	if root == "" {
		var err error
		root, err = findRepoRoot()
		if err != nil {
			return err
		}
	}
	m, err := gen.GenerateAll(root)
	if err != nil {
		return err
	}
	fmt.Printf("Generated %d corpus entries in %s\n", len(m.Entries), filepath.Join(root, "conformance", "corpus.toml"))
	return nil
}

func cmdRun(args []string) error {
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	rootFlag := fs.String("root", "", "repository root")
	profileName := fs.String("profile", "strict", "profile preset (strict, safe, locked, default)")
	cacheOnly := fs.Bool("cache-only", false, "require oracle cache hits without invoking PDFium")
	updateBaseline := fs.Bool("update-baseline", false, "write passing pages to conformance/baseline.json")
	allowRegression := fs.Bool("allow-regression", false, "permit downward baseline update (requires DECISIONS.md note)")
	reportJSON := fs.String("json", "", "output JSON path (default conformance/report.json)")
	reportMD := fs.String("md", "", "output Markdown path (default conformance/REPORT.md)")
	if err := fs.Parse(args); err != nil {
		return err
	}

	root := *rootFlag
	if root == "" {
		var err error
		root, err = findRepoRoot()
		if err != nil {
			return err
		}
	}
	prof, ok := native.BuiltinProfile(*profileName)
	if !ok {
		return fmt.Errorf("unknown profile %q", *profileName)
	}

	manifestPath := filepath.Join(root, "conformance", "corpus.toml")
	manifest, err := conformance.LoadManifest(manifestPath)
	if err != nil {
		return err
	}

	oracle := &conformance.Oracle{
		CacheDir:    filepath.Join(root, "conformance", ".cache"),
		ExpectedDir: filepath.Join(root, "conformance", "expected"),
		CacheOnly:   *cacheOnly,
	}

	ctx := context.Background()
	rep, err := conformance.Run(ctx, manifest, conformance.RunConfig{
		RepoRoot:   root,
		Profile:    prof,
		Thresholds: conformance.DefaultThresholds(),
		Oracle:     oracle,
	})
	if err != nil {
		return err
	}

	baselinePath := filepath.Join(root, "conformance", "baseline.json")
	baseline, err := conformance.LoadBaseline(baselinePath)
	if err != nil {
		return err
	}
	regressions := rep.CheckRatchet(baseline)

	jsonOut := *reportJSON
	if jsonOut == "" {
		jsonOut = filepath.Join(root, "conformance", "report.json")
	}
	mdOut := *reportMD
	if mdOut == "" {
		mdOut = filepath.Join(root, "conformance", "REPORT.md")
	}

	rawJSON, err := json.MarshalIndent(rep, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(jsonOut, append(rawJSON, '\n'), 0o644); err != nil {
		return err
	}
	if err := os.WriteFile(mdOut, []byte(conformance.FormatMarkdown(rep)), 0o644); err != nil {
		return err
	}

	fmt.Printf("Scoreboard (%s): %d pages — PASS=%d  DECLINED=%d  DIFF=%d  ERROR=%d  PANIC=%d  TIMEOUT=%d\n",
		prof.Name, rep.TotalPages, rep.Pass, rep.Declined, rep.Diff, rep.Error, rep.Panic, rep.Timeout)
	fmt.Printf("Structure: %d matched, %d declined, %d failed | Inventory tags matched: %d/%d\n",
		rep.StructureMatched, rep.StructureDecline, rep.StructureFailed, rep.InventoryMatched, rep.TotalFiles)
	fmt.Printf("Wrote %s and %s\n", jsonOut, mdOut)

	if len(regressions) > 0 && !*allowRegression {
		return fmt.Errorf("baseline regression on %d page(s): %v", len(regressions), regressions)
	}
	if *updateBaseline {
		if err := conformance.SaveBaseline(baselinePath, rep.PassingPageKeys()); err != nil {
			return err
		}
		fmt.Printf("Updated baseline (%d passing pages) in %s\n", rep.Pass, baselinePath)
	}
	if rep.Panic > 0 || rep.Timeout > 0 || rep.Diff > 0 {
		return fmt.Errorf("conformance check failed: DIFF=%d PANIC=%d TIMEOUT=%d", rep.Diff, rep.Panic, rep.Timeout)
	}
	return nil
}

func cmdShow(args []string) error {
	fs := flag.NewFlagSet("show", flag.ContinueOnError)
	dpi := fs.Int("dpi", 150, "render DPI")
	htmlOut := fs.String("html", "", "output HTML report path")
	noTTY := fs.Bool("no-tty", false, "skip terminal image preview")
	if err := fs.Parse(args); err != nil {
		return err
	}
	rest := fs.Args()
	if len(rest) < 2 {
		return fmt.Errorf("usage: ntpdf-conform show [--dpi 150] [--html out.html] <file.pdf> <page>")
	}
	pageNum, err := strconv.Atoi(rest[1])
	if err != nil || pageNum < 1 {
		return fmt.Errorf("invalid 1-indexed page %q", rest[1])
	}
	var out io.Writer = os.Stdout
	if *noTTY {
		out = nil
	}
	res, err := conformance.ShowPage(context.Background(), conformance.ShowOptions{
		FilePath: rest[0],
		PageNum:  pageNum,
		DPI:      *dpi,
		HTMLPath: *htmlOut,
		Profile:  native.StrictProfile(),
		Stdout:   out,
	})
	if err != nil {
		return err
	}
	fmt.Printf("\nOutcome: %s | Bad px: %d/%d (%.4f%%) | Worst cluster: %d px | HTML report: %s\n",
		res.NativeOutcome, res.Diff.BadPixels, res.Diff.TotalPixels, res.Diff.BadPixelFraction*100,
		res.Diff.WorstConnectedRegion, res.HTMLPath)
	return nil
}

func cmdReduce(args []string) error {
	fs := flag.NewFlagSet("reduce", flag.ContinueOnError)
	outDir := fs.String("out", "", "output regression directory (default conformance/regress)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	rest := fs.Args()
	if len(rest) < 2 {
		return fmt.Errorf("usage: ntpdf-conform reduce [--out conformance/regress] <file.pdf> <page>")
	}
	pageNum, err := strconv.Atoi(rest[1])
	if err != nil || pageNum < 1 {
		return fmt.Errorf("invalid 1-indexed page %q", rest[1])
	}
	dest := *outDir
	if dest == "" {
		root, rerr := findRepoRoot()
		if rerr != nil {
			return rerr
		}
		dest = filepath.Join(root, "conformance", "regress")
	}
	res, err := conformance.ReduceFailingPDF(context.Background(), rest[0], pageNum, dest, &conformance.Oracle{}, native.StrictProfile())
	if err != nil {
		return err
	}
	fmt.Printf("Reduced %s (page %d, signature=%s): %d B -> %d B -> %s\n",
		rest[0], pageNum, res.Signature, res.OriginalBytes, res.ReducedBytes, res.SavedPath)
	return nil
}

func cmdTrace(args []string) error {
	if len(args) < 2 {
		return fmt.Errorf("usage: ntpdf-conform trace <file.pdf> <page>")
	}
	pageNum, err := strconv.Atoi(args[1])
	if err != nil || pageNum < 1 {
		return fmt.Errorf("invalid 1-indexed page %q", args[1])
	}
	return conformance.TracePage(context.Background(), os.Stdout, args[0], pageNum, native.StrictProfile())
}

func cmdCalibrate(_ []string) error {
	root, err := findRepoRoot()
	if err != nil {
		return err
	}
	samples := []string{
		filepath.Join(root, "conformance", "testdata", "micro", "11-vector-fills.pdf"),
		filepath.Join(root, "conformance", "testdata", "micro", "12-vector-strokes-dashes.pdf"),
		filepath.Join(root, "conformance", "testdata", "micro", "14-text-type1-std14.pdf"),
		filepath.Join(root, "examples", "pdfview", "testdata", "Example.pdf"),
	}
	th := conformance.DefaultThresholds()
	ctx := context.Background()
	fmt.Printf("PDFium self-perturbation calibration (threshold ΔE_ok=%.3f):\n", th.PixelDeltaOKLab)
	for _, path := range samples {
		data, rerr := os.ReadFile(path)
		if rerr != nil {
			continue
		}
		base150, err1 := conformance.RenderSingleDPI(ctx, path, data, 1, 150)
		pert151, err2 := conformance.RenderSingleDPI(ctx, path, data, 1, 151)
		if err1 != nil || err2 != nil {
			continue
		}
		resampled := conformance.ResampleBilinear(pert151, base150.Bounds().Dx(), base150.Bounds().Dy())
		diff := conformance.ComparePixels(150, resampled, base150, th, false)
		fmt.Printf("  %-32s 150 vs 151 DPI -> bad=%.5f (%d px)  worst_cluster=%d px  max_ΔE_ok=%.4f\n",
			filepath.Base(path), diff.BadPixelFraction, diff.BadPixels, diff.WorstConnectedRegion, diff.MaxDeltaOKLab)
	}
	return nil
}

func cmdFetch(_ []string) error {
	root, err := findRepoRoot()
	if err != nil {
		return err
	}
	manifest, err := conformance.LoadManifest(filepath.Join(root, "conformance", "corpus.toml"))
	if err != nil {
		return err
	}
	client := &http.Client{Timeout: 30 * time.Second}
	fetched := 0
	for _, e := range manifest.Entries {
		if e.Tier != conformance.TierPublic || !strings.HasPrefix(e.SourceURL, "https://") {
			continue
		}
		dest := filepath.Join(root, filepath.FromSlash(e.Path))
		if _, err := conformance.ReadEntryBytes(root, e); err == nil {
			continue
		}
		resp, err := client.Get(e.SourceURL)
		if err != nil {
			return fmt.Errorf("fetch %s: %w", e.ID, err)
		}
		body, rerr := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
		resp.Body.Close()
		if rerr != nil {
			return rerr
		}
		if resp.StatusCode != http.StatusOK {
			return fmt.Errorf("fetch %s: HTTP %d", e.ID, resp.StatusCode)
		}
		sum := sha256.Sum256(body)
		got := hex.EncodeToString(sum[:])
		if !strings.EqualFold(got, e.SHA256) {
			return fmt.Errorf("fetch %s: SHA-256 mismatch (got %s, want %s)", e.ID, got, e.SHA256)
		}
		if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(dest, body, 0o644); err != nil {
			return err
		}
		fetched++
		fmt.Printf("Fetched & verified %s (%d bytes)\n", e.ID, len(body))
	}
	fmt.Printf("Fetch complete (%d new public files downloaded)\n", fetched)
	return nil
}
