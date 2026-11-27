// Copyright (c) 2026 Neomantra Corp
// SPDX-License-Identifier: MIT

package conformance

import (
	"fmt"
	"strings"
)

// FormatMarkdown renders a human-readable conformance scoreboard for REPORT.md.
func FormatMarkdown(r *Report) string {
	var b strings.Builder
	b.WriteString("# ntpdf Native Renderer Conformance Report\n\n")

	pct := func(n, total int) string {
		if total == 0 {
			return "0.0%"
		}
		return fmt.Sprintf("%.1f%%", 100*float64(n)/float64(total))
	}

	fmt.Fprintf(&b, "- **Oracle:** `%s` (`72` and `150` DPI, `#FFFFFF` paper backdrop)\n", r.PDFiumVersion)
	fmt.Fprintf(&b, "- **Profile:** `%s`\n", r.Profile)
	fmt.Fprintf(&b, "- **Perceptual thresholds:** Oklab ΔE ≤ `%.3f`, bad-pixel fraction ≤ `%.3f%%`, max 8-connected diff cluster ≤ `%d px`\n\n",
		r.Thresholds.PixelDeltaOKLab, r.Thresholds.MaxBadFraction*100, r.Thresholds.MaxClusterPixels)

	b.WriteString("## Scoreboard Totals\n\n")
	b.WriteString("| Metric | Count | Share |\n")
	b.WriteString("| --- | ---: | ---: |\n")
	fmt.Fprintf(&b, "| **Total Pages Evaluated** | **%d** | 100.0%% |\n", r.TotalPages)
	fmt.Fprintf(&b, "| `PASS` | %d | %s |\n", r.Pass, pct(r.Pass, r.TotalPages))
	fmt.Fprintf(&b, "| `DECLINED` | %d | %s |\n", r.Declined, pct(r.Declined, r.TotalPages))
	fmt.Fprintf(&b, "| `DIFF` | %d | %s |\n", r.Diff, pct(r.Diff, r.TotalPages))
	fmt.Fprintf(&b, "| `ERROR` | %d | %s |\n", r.Error, pct(r.Error, r.TotalPages))
	fmt.Fprintf(&b, "| `PANIC` | %d | %s |\n", r.Panic, pct(r.Panic, r.TotalPages))
	fmt.Fprintf(&b, "| `TIMEOUT` | %d | %s |\n\n", r.Timeout, pct(r.Timeout, r.TotalPages))

	b.WriteString("### Document Structure & Inventory Preflight\n\n")
	b.WriteString("| Check | Files | Notes |\n")
	b.WriteString("| --- | ---: | --- |\n")
	fmt.Fprintf(&b, "| Files evaluated | %d | %d unfetched public files skipped |\n", r.TotalFiles, r.SkippedFiles)
	fmt.Fprintf(&b, "| Structure exact match | %d | Page count, MediaBox, CropBox, rotation, outlines, links |\n", r.StructureMatched)
	fmt.Fprintf(&b, "| Structure cleanly declined | %d | e.g. `broken-xref` in strict mode or user-password required |\n", r.StructureDecline)
	fmt.Fprintf(&b, "| Structure mismatch / error | %d | Must be 0 for strict-valid files |\n", r.StructureFailed)
	fmt.Fprintf(&b, "| Inventory tag coverage | %d / %d | Corpus feature tags reported by `native/inventory` |\n\n", r.InventoryMatched, r.TotalFiles)

	if len(r.Regressions) > 0 {
		b.WriteString("## Baseline Regressions\n\n")
		for _, reg := range r.Regressions {
			fmt.Fprintf(&b, "- `%s` stopped passing\n", reg)
		}
		b.WriteByte('\n')
	}

	b.WriteString("## Breakdown by Corpus Tier\n\n")
	b.WriteString("| Tier | Files | Pages | PASS | DECLINED | DIFF | ERROR | PANIC | TIMEOUT |\n")
	b.WriteString("| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |\n")
	for _, ts := range r.ByTier {
		fmt.Fprintf(&b, "| `%s` | %d | %d | %d (%s) | %d | %d | %d | %d | %d |\n",
			ts.Tier, ts.Files, ts.Pages, ts.Pass, pct(ts.Pass, ts.Pages),
			ts.Declined, ts.Diff, ts.Error, ts.Panic, ts.Timeout)
	}
	b.WriteByte('\n')

	b.WriteString("## Top Declined Features (Work Queue Ranked by Pages Blocked)\n\n")
	if len(r.TopBlockers) == 0 {
		b.WriteString("_No declined features recorded._\n\n")
	} else {
		b.WriteString("| Rank | Feature | Stage | Spec Clause | Pages Blocked | Sole Blocker |\n")
		b.WriteString("| ---: | --- | ---: | --- | ---: | ---: |\n")
		for i, rk := range r.TopBlockers {
			stageLabel := fmt.Sprintf("%d", rk.Stage)
			if rk.Stage == 0 {
				stageLabel = "out-of-scope"
			}
			fmt.Fprintf(&b, "| %d | `%s` | %s | %s | %d | %d |\n",
				i+1, rk.Feature, stageLabel, rk.Clause, rk.PagesBlocked, rk.SoleBlocker)
		}
		b.WriteByte('\n')
	}

	b.WriteString("## Breakdown by Feature Tag\n\n")
	b.WriteString("| Feature Tag | Files | Pages | PASS | DECLINED | DIFF | ERROR |\n")
	b.WriteString("| --- | ---: | ---: | ---: | ---: | ---: | ---: |\n")
	for _, tg := range r.ByTag {
		fmt.Fprintf(&b, "| `%s` | %d | %d | %d | %d | %d | %d |\n",
			tg.Tag, tg.Files, tg.Pages, tg.Pass, tg.Declined, tg.Diff, tg.Error)
	}
	b.WriteByte('\n')

	b.WriteString("## Per-File Outcomes\n\n")
	b.WriteString("| File | Tier | Structure | Inventory | Page Outcomes |\n")
	b.WriteString("| --- | --- | --- | --- | --- |\n")
	for _, f := range r.Files {
		if f.SkippedUnfetched {
			fmt.Fprintf(&b, "| `%s` | `%s` | skipped | skipped | _(unfetched)_ |\n", f.ID, f.Tier)
			continue
		}
		stStatus := "PASS"
		if !f.StructurePass {
			if f.StructureDecline != "" {
				stStatus = f.StructureDecline
			} else {
				stStatus = "FAIL"
			}
		}
		invStatus := "PASS"
		if !f.InventoryPass {
			invStatus = fmt.Sprintf("MISSING(%v)", f.MissingTags)
		}
		var pageLabels []string
		for _, p := range f.Pages {
			pageLabels = append(pageLabels, fmt.Sprintf("p%d:%s", p.PageNum, p.Label))
		}
		fmt.Fprintf(&b, "| `%s` | `%s` | `%s` | `%s` | %s |\n",
			f.ID, f.Tier, stStatus, invStatus, strings.Join(pageLabels, ", "))
	}
	return b.String()
}
