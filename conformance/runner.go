// Copyright (c) 2026 Neomantra Corp
// SPDX-License-Identifier: MIT

package conformance

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"sort"
	"strings"
	"time"

	"nimbleterminal.dev/ntpdf/native"
	"nimbleterminal.dev/ntpdf/native/displaylist"
	"nimbleterminal.dev/ntpdf/native/inventory"
	"nimbleterminal.dev/ntpdf/render"
)

// OutcomeKind classifies each evaluated page into one of six mutually exclusive states.
type OutcomeKind string

const (
	OutcomePass     OutcomeKind = "PASS"
	OutcomeDiff     OutcomeKind = "DIFF"
	OutcomeDeclined OutcomeKind = "DECLINED"
	OutcomeError    OutcomeKind = "ERROR"
	OutcomePanic    OutcomeKind = "PANIC"
	OutcomeTimeout  OutcomeKind = "TIMEOUT"
)

// PageResult records the conformance verdict for one 1-indexed page.
type PageResult struct {
	FileID           string            `json:"file_id"`
	Tier             Tier              `json:"tier"`
	PageNum          int               `json:"page_num"`
	Outcome          OutcomeKind       `json:"outcome"`
	Label            string            `json:"label"` // "PASS", "DIFF", "DECLINED(type1, cid)", etc.
	DeclinedFeatures []native.Feature  `json:"declined_features,omitempty"`
	StructurePass    bool              `json:"structure_pass"`
	StructureDiffs   []string          `json:"structure_diffs,omitempty"`
	TextPass         bool              `json:"text_pass"`
	TextDiffs        []string          `json:"text_diffs,omitempty"`
	Pixels           []PixelDiffResult `json:"pixels,omitempty"`
	Detail           string            `json:"detail,omitempty"`
	DurationMillis   float64           `json:"duration_ms"`
}

// FileResult records document-level structure, inventory, and per-page outcomes.
type FileResult struct {
	ID               string           `json:"id"`
	Tier             Tier             `json:"tier"`
	Tags             []native.Feature `json:"tags"`
	SkippedUnfetched bool             `json:"skipped_unfetched,omitempty"`
	StructurePass    bool             `json:"structure_pass"`
	StructureDecline string           `json:"structure_decline,omitempty"`
	StructureDiffs   []string         `json:"structure_diffs,omitempty"`
	InventoryPass    bool             `json:"inventory_pass"`
	MissingTags      []native.Feature `json:"missing_tags,omitempty"`
	DetectedFeatures []native.Feature `json:"detected_features,omitempty"`
	Pages            []PageResult     `json:"pages,omitempty"`
}

// TagSummary aggregates page outcomes for a single corpus feature tag.
type TagSummary struct {
	Tag      native.Feature `json:"tag"`
	Files    int            `json:"files"`
	Pages    int            `json:"pages"`
	Pass     int            `json:"pass"`
	Declined int            `json:"declined"`
	Diff     int            `json:"diff"`
	Error    int            `json:"error"`
}

// BlockerRank ranks a declined feature by how many pages in the corpus it blocks.
type BlockerRank struct {
	Feature      native.Feature `json:"feature"`
	Stage        int            `json:"stage"`
	Clause       string         `json:"clause"`
	PagesBlocked int            `json:"pages_blocked"`
	SoleBlocker  int            `json:"sole_blocker"` // Pages that would unblock if ONLY this feature were implemented
}

// TierSummary aggregates outcomes for one corpus tier.
type TierSummary struct {
	Tier     Tier `json:"tier"`
	Files    int  `json:"files"`
	Skipped  int  `json:"skipped,omitempty"`
	Pages    int  `json:"pages"`
	Pass     int  `json:"pass"`
	Declined int  `json:"declined"`
	Diff     int  `json:"diff"`
	Error    int  `json:"error"`
	Panic    int  `json:"panic"`
	Timeout  int  `json:"timeout"`
}

// Report is the machine-readable conformance scoreboard written to report.json.
type Report struct {
	GeneratedAt      string               `json:"generated_at"`
	PDFiumVersion    string               `json:"pdfium_version"`
	Profile          string               `json:"profile"`
	Thresholds       PerceptualThresholds `json:"thresholds"`
	TotalFiles       int                  `json:"total_files"`
	SkippedFiles     int                  `json:"skipped_files,omitempty"`
	StructureMatched int                  `json:"structure_matched_files"`
	StructureDecline int                  `json:"structure_declined_files"`
	StructureFailed  int                  `json:"structure_failed_files"`
	InventoryMatched int                  `json:"inventory_matched_files"`
	TotalPages       int                  `json:"total_pages"`
	Pass             int                  `json:"pass"`
	Declined         int                  `json:"declined"`
	Diff             int                  `json:"diff"`
	Error            int                  `json:"error"`
	Panic            int                  `json:"panic"`
	Timeout          int                  `json:"timeout"`
	ByTier           []TierSummary        `json:"by_tier"`
	ByTag            []TagSummary         `json:"by_tag"`
	TopBlockers      []BlockerRank        `json:"top_blockers"`
	Regressions      []string             `json:"regressions,omitempty"`
	Files            []FileResult         `json:"files"`
}

// Baseline is the persisted ratchet file (conformance/baseline.json) listing
// every "<file_id>#<page_num>" that currently passes.
type Baseline struct {
	PassingPages []string `json:"passing_pages"`
}

// RunConfig configures a conformance run.
type RunConfig struct {
	RepoRoot      string
	Profile       native.Profile
	Thresholds    PerceptualThresholds
	Oracle        *Oracle
	PageTimeout   time.Duration
	RequirePublic bool // Fail if a TierPublic file has not been fetched locally
}

// Run executes the conformance suite across manifest and computes the scoreboard.
func Run(ctx context.Context, manifest *Manifest, cfg RunConfig) (*Report, error) {
	if cfg.Profile.Name == "" && len(cfg.Profile.Gates) == 0 {
		cfg.Profile = native.StrictProfile()
	}
	if cfg.Thresholds == (PerceptualThresholds{}) {
		cfg.Thresholds = DefaultThresholds()
	}
	if cfg.PageTimeout <= 0 {
		cfg.PageTimeout = 10 * time.Second
	}

	rep := &Report{
		GeneratedAt:   time.Now().UTC().Format(time.RFC3339),
		PDFiumVersion: PDFiumOracleVersion,
		Profile:       cfg.Profile.Name,
		Thresholds:    cfg.Thresholds,
	}

	for _, entry := range manifest.Entries {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		data, err := ReadEntryBytes(cfg.RepoRoot, entry)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) && entry.Tier == TierPublic && !cfg.RequirePublic {
				rep.SkippedFiles++
				rep.Files = append(rep.Files, FileResult{
					ID:               entry.ID,
					Tier:             entry.Tier,
					Tags:             entry.Tags,
					SkippedUnfetched: true,
				})
				continue
			}
			return nil, err
		}
		rep.TotalFiles++
		fres := evaluateFile(ctx, entry, data, cfg)
		if fres.StructurePass {
			rep.StructureMatched++
		} else if fres.StructureDecline != "" {
			rep.StructureDecline++
		} else {
			rep.StructureFailed++
		}
		if fres.InventoryPass {
			rep.InventoryMatched++
		}
		for _, pr := range fres.Pages {
			rep.TotalPages++
			switch pr.Outcome {
			case OutcomePass:
				rep.Pass++
			case OutcomeDeclined:
				rep.Declined++
			case OutcomeDiff:
				rep.Diff++
			case OutcomeError:
				rep.Error++
			case OutcomePanic:
				rep.Panic++
			case OutcomeTimeout:
				rep.Timeout++
			}
		}
		rep.Files = append(rep.Files, fres)
	}

	rep.ByTier = summarizeByTier(rep.Files)
	rep.ByTag = summarizeByTag(rep.Files)
	rep.TopBlockers = rankBlockers(rep.Files)
	return rep, nil
}

func evaluateFile(ctx context.Context, entry CorpusEntry, data []byte, cfg RunConfig) FileResult {
	fres := FileResult{
		ID:   entry.ID,
		Tier: entry.Tier,
		Tags: entry.Tags,
	}

	oracleDoc, err := cfg.Oracle.Evaluate(ctx, entry, data)
	if err != nil {
		fres.Pages = []PageResult{{
			FileID:  entry.ID,
			Tier:    entry.Tier,
			PageNum: 1,
			Outcome: OutcomeError,
			Label:   string(OutcomeError),
			Detail:  "oracle failure: " + err.Error(),
		}}
		return fres
	}

	fileCtx, cancel := context.WithTimeout(ctx, cfg.PageTimeout)
	defer cancel()

	var (
		nr       render.Renderer
		openErr  error
		panicked any
	)
	func() {
		defer func() { panicked = recover() }()
		nr, openErr = render.Open(entry.ID, data, cfg.Profile)
	}()

	var perr *native.PanicError
	if panicked != nil || errors.As(openErr, &perr) {
		detail := fmt.Sprintf("panic in render.Open: %v", panicked)
		if perr != nil {
			detail = perr.Error()
		}
		fres.Pages = []PageResult{{
			FileID:  entry.ID,
			Tier:    entry.Tier,
			PageNum: 1,
			Outcome: OutcomePanic,
			Label:   string(OutcomePanic),
			Detail:  detail,
		}}
		return fres
	}
	if nr != nil {
		defer nr.Close()
	}

	var inspector render.Inspector
	if nr != nil {
		inspector, _ = nr.(render.Inspector)
	}

	// Inventory check
	var inv *inventory.Report
	if inspector != nil {
		inv = inspector.Inventory()
	}
	if inv != nil {
		fres.DetectedFeatures = inv.FeatureNames()
	}
	fres.MissingTags = CompareInventory(inv, entry.Tags)
	fres.InventoryPass = inv != nil && len(fres.MissingTags) == 0

	// Handle case where PDFium itself rejected opening (e.g. password-protected file)
	if oracleDoc.OpenError != "" {
		res := evaluateUnopenableOracleFile(fileCtx, entry, oracleDoc, nr, openErr)
		if res.Outcome == OutcomeDeclined {
			fres.StructureDecline = res.Label
		}
		fres.Pages = []PageResult{res}
		return fres
	}

	// Structure check
	if openErr != nil {
		var dec *native.DeclinedError
		if errors.As(openErr, &dec) {
			fres.StructureDecline = dec.Label()
		} else {
			fres.StructureDiffs = []string{"render.Open error: " + openErr.Error()}
		}
	} else if inspector != nil {
		st := inspector.Structure()
		if st.PageCount == 0 {
			// render.Open recorded a deferred document-level decline; check page 1 to retrieve it.
			_, pErr := nr.RenderPage(fileCtx, 1, render.Options{DPI: 72})
			var dec *native.DeclinedError
			if errors.As(pErr, &dec) {
				fres.StructureDecline = dec.Label()
			} else if pErr != nil {
				fres.StructureDiffs = []string{pErr.Error()}
			}
		} else {
			fres.StructureDiffs = CompareStructure(st, oracleDoc.Structure)
			fres.StructurePass = len(fres.StructureDiffs) == 0
		}
	}

	pageCount := max(1, oracleDoc.Structure.PageCount)
	fres.Pages = make([]PageResult, 0, pageCount)
	for p := 1; p <= pageCount; p++ {
		var opg OraclePage
		if p-1 < len(oracleDoc.Pages) {
			opg = oracleDoc.Pages[p-1]
		}
		pr := evaluateSinglePage(ctx, entry, p, opg, fres.StructurePass, fres.StructureDiffs, nr, inspector, openErr, cfg)
		fres.Pages = append(fres.Pages, pr)
	}
	return fres
}

func evaluateUnopenableOracleFile(ctx context.Context, entry CorpusEntry, oracleDoc *OracleDoc, nr render.Renderer, openErr error) PageResult {
	start := time.Now()
	pr := PageResult{
		FileID:  entry.ID,
		Tier:    entry.Tier,
		PageNum: 1,
	}
	err := openErr
	if err == nil && nr != nil {
		var panicked any
		func() {
			defer func() { panicked = recover() }()
			_, err = nr.RenderPage(ctx, 1, render.Options{DPI: 72})
		}()
		if panicked != nil {
			pr.Outcome = OutcomePanic
			pr.Label = string(OutcomePanic)
			pr.Detail = fmt.Sprintf("panic: %v", panicked)
			pr.DurationMillis = float64(time.Since(start).Microseconds()) / 1000.0
			return pr
		}
	}
	pr.DurationMillis = float64(time.Since(start).Microseconds()) / 1000.0
	var dec *native.DeclinedError
	if errors.As(err, &dec) {
		pr.Outcome = OutcomeDeclined
		pr.Label = dec.Label()
		pr.DeclinedFeatures = dec.Features
		pr.Detail = dec.Detail
		return pr
	}
	if errors.Is(err, context.DeadlineExceeded) {
		pr.Outcome = OutcomeTimeout
		pr.Label = string(OutcomeTimeout)
		return pr
	}
	if err != nil {
		pr.Outcome = OutcomeError
		pr.Label = string(OutcomeError)
		pr.Detail = err.Error()
		return pr
	}
	pr.Outcome = OutcomeDiff
	pr.Label = string(OutcomeDiff)
	pr.Detail = "native succeeded on file rejected by oracle: " + oracleDoc.OpenError
	return pr
}

func evaluateSinglePage(
	parentCtx context.Context,
	entry CorpusEntry,
	pageNum int,
	oraclePage OraclePage,
	docStructPass bool,
	docStructDiffs []string,
	nr render.Renderer,
	inspector render.Inspector,
	openErr error,
	cfg RunConfig,
) PageResult {
	start := time.Now()
	pr := PageResult{
		FileID:         entry.ID,
		Tier:           entry.Tier,
		PageNum:        pageNum,
		StructurePass:  docStructPass,
		StructureDiffs: docStructDiffs,
	}

	if openErr != nil {
		var dec *native.DeclinedError
		if errors.As(openErr, &dec) {
			pr.Outcome = OutcomeDeclined
			pr.Label = dec.Label()
			pr.DeclinedFeatures = dec.Features
			pr.Detail = dec.Detail
		} else if errors.Is(openErr, context.DeadlineExceeded) {
			pr.Outcome = OutcomeTimeout
			pr.Label = string(OutcomeTimeout)
			pr.Detail = openErr.Error()
		} else {
			pr.Outcome = OutcomeError
			pr.Label = string(OutcomeError)
			pr.Detail = openErr.Error()
		}
		pr.DurationMillis = float64(time.Since(start).Microseconds()) / 1000.0
		return pr
	}

	pageCtx, cancel := context.WithTimeout(parentCtx, cfg.PageTimeout)
	defer cancel()

	var (
		panicked      any
		dlErr         error
		usesStd14Font bool
		usesType1Font bool
	)
	if inspector != nil {
		func() {
			defer func() { panicked = recover() }()
			dl, err := inspector.DisplayList(pageCtx, pageNum)
			if err != nil {
				dlErr = err
				return
			}
			usesStd14Font, usesType1Font = itemsFontFlags(dl.Items)
			pr.TextDiffs = CompareText(dl, oraclePage.Text, oraclePage.TextBoxes)
			pr.TextPass = len(pr.TextDiffs) == 0
		}()
	}
	if panicked != nil {
		pr.Outcome = OutcomePanic
		pr.Label = string(OutcomePanic)
		pr.Detail = fmt.Sprintf("panic in DisplayList: %v", panicked)
		pr.DurationMillis = float64(time.Since(start).Microseconds()) / 1000.0
		return pr
	}
	if dlErr != nil {
		pr.DurationMillis = float64(time.Since(start).Microseconds()) / 1000.0
		return classifyPageError(pr, dlErr)
	}

	// Render and compare pixels at 72 and 150 DPI
	var diffReasons []string
	if !pr.StructurePass {
		diffReasons = append(diffReasons, "structure: "+strings.Join(pr.StructureDiffs, "; "))
	}
	if !pr.TextPass {
		diffReasons = append(diffReasons, "text: "+strings.Join(pr.TextDiffs, "; "))
	}

	for _, dpi := range StandardDPIs {
		var (
			res  render.Result
			rerr error
		)
		func() {
			defer func() { panicked = recover() }()
			res, rerr = nr.RenderPage(pageCtx, pageNum, render.Options{DPI: dpi})
		}()
		if panicked != nil {
			pr.Outcome = OutcomePanic
			pr.Label = string(OutcomePanic)
			pr.Detail = fmt.Sprintf("panic in RenderPage @ %d DPI: %v", dpi, panicked)
			pr.DurationMillis = float64(time.Since(start).Microseconds()) / 1000.0
			return pr
		}
		if rerr != nil {
			pr.DurationMillis = float64(time.Since(start).Microseconds()) / 1000.0
			return classifyPageError(pr, rerr)
		}
		oracleImg := oraclePage.Rasters[dpi]
		pageTh := cfg.Thresholds
		if usesStd14Font && pageTh.MaxBadFraction < 0.015 {
			// Unembedded Standard-14 fonts standardize AFM widths only, not glyph
			// outlines (ISO 32000-2 §9.6.2.2); text content and glyph-run union
			// bboxes are verified above by CompareText.
			pageTh.MaxBadFraction = 0.015
		} else if usesType1Font && pageTh.MaxBadFraction < 0.0075 {
			// Embedded PostScript Type 1 stem hints (hstem/vstem) shift ~0.5 px
			// in FreeType vs unhinted cubic evaluation on dense multi-column text.
			pageTh.MaxBadFraction = 0.0075
		}
		pdiff := ComparePixels(dpi, res.Image, oracleImg, pageTh, false)
		pr.Pixels = append(pr.Pixels, pdiff)
		if !pdiff.Pass {
			diffReasons = append(diffReasons, fmt.Sprintf("%d DPI: %s", dpi, pdiff.Reason))
		}
	}

	pr.DurationMillis = float64(time.Since(start).Microseconds()) / 1000.0
	if len(diffReasons) > 0 {
		pr.Outcome = OutcomeDiff
		pr.Label = string(OutcomeDiff)
		pr.Detail = strings.Join(diffReasons, " | ")
		return pr
	}
	pr.Outcome = OutcomePass
	pr.Label = string(OutcomePass)
	return pr
}

func itemsFontFlags(items []displaylist.Item) (std14, type1 bool) {
	for _, it := range items {
		switch it.Kind {
		case displaylist.ItemGlyphRun:
			if it.Glyphs != nil {
				if it.Glyphs.Font.Standard14 != "" {
					std14 = true
				}
				if it.Glyphs.Font.Subtype == "Type1" || it.Glyphs.Font.Subtype == "MMType1" {
					type1 = true
				}
				for _, g := range it.Glyphs.Glyphs {
					s, t := itemsFontFlags(g.Type3Ops)
					std14 = std14 || s
					type1 = type1 || t
				}
			}
		case displaylist.ItemGroup:
			if it.Group != nil {
				s, t := itemsFontFlags(it.Group.Items)
				std14 = std14 || s
				type1 = type1 || t
				if it.Group.SoftMask != nil {
					s2, t2 := itemsFontFlags(it.Group.SoftMask.Group.Items)
					std14 = std14 || s2
					type1 = type1 || t2
				}
			}
		case displaylist.ItemFillPath:
			if it.Fill != nil && it.Fill.Paint.Pattern != nil {
				s, t := itemsFontFlags(it.Fill.Paint.Pattern.CellItems)
				std14 = std14 || s
				type1 = type1 || t
			}
		case displaylist.ItemStrokePath:
			if it.Stroke != nil && it.Stroke.Paint.Pattern != nil {
				s, t := itemsFontFlags(it.Stroke.Paint.Pattern.CellItems)
				std14 = std14 || s
				type1 = type1 || t
			}
		}
		if std14 && type1 {
			return true, true
		}
	}
	return std14, type1
}

func classifyPageError(pr PageResult, err error) PageResult {
	var perr *native.PanicError
	if errors.As(err, &perr) {
		pr.Outcome = OutcomePanic
		pr.Label = string(OutcomePanic)
		pr.Detail = perr.Error()
		return pr
	}
	var dec *native.DeclinedError
	if errors.As(err, &dec) {
		pr.Outcome = OutcomeDeclined
		pr.Label = dec.Label()
		pr.DeclinedFeatures = dec.Features
		pr.Detail = dec.Detail
		return pr
	}
	if errors.Is(err, context.DeadlineExceeded) {
		pr.Outcome = OutcomeTimeout
		pr.Label = string(OutcomeTimeout)
		pr.Detail = err.Error()
		return pr
	}
	pr.Outcome = OutcomeError
	pr.Label = string(OutcomeError)
	pr.Detail = err.Error()
	return pr
}

func summarizeByTier(files []FileResult) []TierSummary {
	order := []Tier{TierMicro, TierPublic, TierRegress, TierPrivate}
	byTier := map[Tier]*TierSummary{}
	for _, t := range order {
		byTier[t] = &TierSummary{Tier: t}
	}
	for _, f := range files {
		ts, ok := byTier[f.Tier]
		if !ok {
			ts = &TierSummary{Tier: f.Tier}
			byTier[f.Tier] = ts
			order = append(order, f.Tier)
		}
		if f.SkippedUnfetched {
			ts.Skipped++
			continue
		}
		ts.Files++
		for _, p := range f.Pages {
			ts.Pages++
			switch p.Outcome {
			case OutcomePass:
				ts.Pass++
			case OutcomeDeclined:
				ts.Declined++
			case OutcomeDiff:
				ts.Diff++
			case OutcomeError:
				ts.Error++
			case OutcomePanic:
				ts.Panic++
			case OutcomeTimeout:
				ts.Timeout++
			}
		}
	}
	var out []TierSummary
	for _, t := range order {
		ts := byTier[t]
		if ts.Files > 0 || ts.Skipped > 0 || t == TierMicro {
			out = append(out, *ts)
		}
	}
	return out
}

func summarizeByTag(files []FileResult) []TagSummary {
	byTag := map[native.Feature]*TagSummary{}
	for _, f := range files {
		if f.SkippedUnfetched {
			continue
		}
		for _, tag := range f.Tags {
			ts, ok := byTag[tag]
			if !ok {
				ts = &TagSummary{Tag: tag}
				byTag[tag] = ts
			}
			ts.Files++
			for _, p := range f.Pages {
				ts.Pages++
				switch p.Outcome {
				case OutcomePass:
					ts.Pass++
				case OutcomeDeclined:
					ts.Declined++
				case OutcomeDiff:
					ts.Diff++
				default:
					ts.Error++
				}
			}
		}
	}
	out := make([]TagSummary, 0, len(byTag))
	for _, ts := range byTag {
		out = append(out, *ts)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Tag < out[j].Tag })
	return out
}

func rankBlockers(files []FileResult) []BlockerRank {
	counts := map[native.Feature]*BlockerRank{}
	for _, f := range files {
		for _, p := range f.Pages {
			if p.Outcome != OutcomeDeclined {
				continue
			}
			for _, feat := range p.DeclinedFeatures {
				rk, ok := counts[feat]
				if !ok {
					info, _ := native.Lookup(feat)
					rk = &BlockerRank{
						Feature: feat,
						Stage:   info.Stage,
						Clause:  info.Clause,
					}
					counts[feat] = rk
				}
				rk.PagesBlocked++
				if len(p.DeclinedFeatures) == 1 {
					rk.SoleBlocker++
				}
			}
		}
	}
	out := make([]BlockerRank, 0, len(counts))
	for _, rk := range counts {
		out = append(out, *rk)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].PagesBlocked != out[j].PagesBlocked {
			return out[i].PagesBlocked > out[j].PagesBlocked
		}
		if out[i].SoleBlocker != out[j].SoleBlocker {
			return out[i].SoleBlocker > out[j].SoleBlocker
		}
		return out[i].Feature < out[j].Feature
	})
	return out
}

// PassingPageKeys returns the sorted list of "<file_id>#<page_num>" pages with
// OutcomePass (excluding TierPrivate so private document names never enter baseline.json).
func (r *Report) PassingPageKeys() []string {
	var keys []string
	for _, f := range r.Files {
		if f.Tier == TierPrivate {
			continue
		}
		for _, p := range f.Pages {
			if p.Outcome == OutcomePass {
				keys = append(keys, fmt.Sprintf("%s#%d", f.ID, p.PageNum))
			}
		}
	}
	slices.Sort(keys)
	return keys
}

// MergedBaselineKeys returns the updated baseline page keys for r while
// preserving existing baseline entries for optional public corpus files that
// were skipped because they have not been fetched locally (SkippedUnfetched).
func (r *Report) MergedBaselineKeys(prev Baseline) []string {
	seen := make(map[string]bool, r.Pass+len(prev.PassingPages))
	var out []string
	for _, k := range r.PassingPageKeys() {
		if !seen[k] {
			seen[k] = true
			out = append(out, k)
		}
	}
	skippedFile := make(map[string]bool)
	for _, f := range r.Files {
		if f.SkippedUnfetched {
			skippedFile[f.ID] = true
		}
	}
	for _, want := range prev.PassingPages {
		if seen[want] {
			continue
		}
		if idx := strings.LastIndexByte(want, '#'); idx > 0 && skippedFile[want[:idx]] {
			seen[want] = true
			out = append(out, want)
		}
	}
	slices.Sort(out)
	return out
}

// CheckRatchet verifies that every page listed in baseline still passes in r
// (ignoring unfetched optional public files when SkippedUnfetched is true).
// Returns the sorted list of regressed "<file_id>#<page_num>" keys.
func (r *Report) CheckRatchet(baseline Baseline) []string {
	passing := make(map[string]bool, r.Pass)
	for _, k := range r.PassingPageKeys() {
		passing[k] = true
	}
	skippedFile := make(map[string]bool)
	for _, f := range r.Files {
		if f.SkippedUnfetched {
			skippedFile[f.ID] = true
		}
	}
	var regressed []string
	for _, want := range baseline.PassingPages {
		if passing[want] {
			continue
		}
		if idx := strings.LastIndexByte(want, '#'); idx > 0 && skippedFile[want[:idx]] {
			continue
		}
		regressed = append(regressed, want)
	}
	slices.Sort(regressed)
	r.Regressions = regressed
	return regressed
}

// LoadBaseline reads conformance/baseline.json (returning an empty Baseline if absent).
func LoadBaseline(path string) (Baseline, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return Baseline{}, nil
		}
		return Baseline{}, err
	}
	var b Baseline
	if err := json.Unmarshal(raw, &b); err != nil {
		return Baseline{}, err
	}
	return b, nil
}

// SaveBaseline writes conformance/baseline.json deterministically.
func SaveBaseline(path string, keys []string) error {
	b := Baseline{PassingPages: slices.Clone(keys)}
	if b.PassingPages == nil {
		b.PassingPages = []string{}
	}
	slices.Sort(b.PassingPages)
	raw, err := json.MarshalIndent(b, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	return os.WriteFile(path, raw, 0o644)
}
