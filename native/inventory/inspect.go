// Copyright (c) 2026 Neomantra Corp
// SPDX-License-Identifier: MIT

package inventory

import (
	"context"
	"errors"
	"sort"
	"strings"
	"sync"

	"nimbleterminal.dev/ntpdf/native"
	"nimbleterminal.dev/ntpdf/native/cos"
	"nimbleterminal.dev/ntpdf/native/doc"
)

// MaxLocationsPerFeature bounds retained diagnostic locations per feature so
// large documents have predictable memory footprints.
const MaxLocationsPerFeature = 16

type accumulator struct {
	docUsages  map[native.Feature]*FeatureUsage
	pageUsages []map[native.Feature]*FeatureUsage
}

func newAccumulator(pageCount int) *accumulator {
	pages := make([]map[native.Feature]*FeatureUsage, pageCount)
	for i := range pages {
		pages[i] = make(map[native.Feature]*FeatureUsage)
	}
	return &accumulator{
		docUsages:  make(map[native.Feature]*FeatureUsage),
		pageUsages: pages,
	}
}

func (a *accumulator) add(pageNum, objID int, contextLabel string, feats ...native.Feature) {
	loc := Location{Page: pageNum, ObjectID: objID, Context: contextLabel}
	for _, f := range feats {
		if f == "" {
			continue
		}
		u, ok := a.docUsages[f]
		if !ok {
			u = &FeatureUsage{Feature: f}
			a.docUsages[f] = u
		}
		u.Count++
		if len(u.Locations) < MaxLocationsPerFeature {
			u.Locations = append(u.Locations, loc)
		}

		if pageNum >= 1 && pageNum <= len(a.pageUsages) {
			pu, ok := a.pageUsages[pageNum-1][f]
			if !ok {
				pu = &FeatureUsage{Feature: f}
				a.pageUsages[pageNum-1][f] = pu
			}
			pu.Count++
			if len(pu.Locations) < MaxLocationsPerFeature {
				pu.Locations = append(pu.Locations, loc)
			}
		}
	}
}

func (a *accumulator) buildReport() *Report {
	rep := &Report{
		PageCount: len(a.pageUsages),
		Document:  sortedUsages(a.docUsages),
		Pages:     make([]PageReport, len(a.pageUsages)),
	}
	for i, pm := range a.pageUsages {
		rep.Pages[i] = PageReport{
			PageNum:  i + 1,
			Features: sortedUsages(pm),
		}
	}
	return rep
}

func sortedUsages(m map[native.Feature]*FeatureUsage) []FeatureUsage {
	if len(m) == 0 {
		return nil
	}
	out := make([]FeatureUsage, 0, len(m))
	for _, u := range m {
		out = append(out, *u)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Feature < out[j].Feature })
	return out
}

// Inspect analyzes raw PDF bytes without rendering and returns a complete
// feature Report.
//
// Inventory opens the COS object graph using a permissive inspection profile
// (preserving the caller's Budget limits) so that even features disallowed by
// the caller's Profile are accurately discovered and reported before
// DeclinedForPage or render.Open enforces policy gates. If opening the COS layer
// itself declines (e.g. broken-xref or encrypted-password), Inspect still
// returns the partial Report alongside the DeclinedError.
func Inspect(ctx context.Context, data []byte, profile native.Profile) (_ *Report, err error) {
	defer func() {
		if rec := recover(); rec != nil {
			err = native.RecoverPanic("inventory.Inspect", rec)
		}
	}()
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
	}
	inspectProf := native.StrictProfile()
	inspectProf.Budget = profile.Budget
	if profile.SupportsAndAllows(native.FeatureBrokenXRef) {
		inspectProf.Gates[native.GateRepair] = true
	}

	openRes, err := cos.OpenDetailed(ctx, data, inspectProf)
	if err != nil {
		acc := newAccumulator(0)
		acc.add(0, 0, "Syntax", openRes.SyntaxFeats...)
		acc.add(0, 0, "Encrypt", openRes.CryptFeats...)
		return acc.buildReport(), err
	}

	f := openRes.File
	d, docErr := doc.OpenFromCOS(ctx, f, inspectProf)
	if docErr != nil {
		acc := newAccumulator(0)
		acc.add(0, 0, "Syntax", f.SyntaxFeatures()...)
		acc.add(0, 0, "Encrypt", f.CryptFeatures()...)
		return acc.buildReport(), docErr
	}

	st := d.Structure()
	acc := newAccumulator(st.PageCount)
	acc.add(0, 0, "Syntax", f.SyntaxFeatures()...)
	acc.add(0, 0, "Encrypt", f.CryptFeatures()...)

	// Inspect ObjStm stream filters if compressed objects are present
	s := &scanner{
		ctx:          ctx,
		file:         f,
		doc:          d,
		budget:       profile.Budget.Effective(),
		acc:          acc,
		scannedObjs:  make(map[pageObjKey]bool),
		standard14s:  standard14Set(),
	}

	if err := s.scanCatalog(d.Catalog()); err != nil {
		return acc.buildReport(), err
	}
	if len(st.Outlines) > 0 {
		acc.add(0, 0, "Catalog/Outlines", native.FeatureOutlines)
	}

	for pageNum := 1; pageNum <= st.PageCount; pageNum++ {
		if ctx != nil {
			if err := ctx.Err(); err != nil {
				return acc.buildReport(), err
			}
		}
		if err := s.scanPage(pageNum); err != nil {
			var dec *native.DeclinedError
			if errors.As(err, &dec) {
				acc.add(pageNum, 0, "Declined", dec.Features...)
				continue
			}
			return acc.buildReport(), err
		}
	}

	rep := acc.buildReport()

	// Enforce document-level profile gates on syntax/encryption/active content
	var docDeclined []native.Feature
	for _, u := range rep.Document {
		info, ok := native.Lookup(u.Feature)
		if !ok {
			continue
		}
		if profile.RefuseActiveContent && info.Gate == native.GateForbidden {
			docDeclined = append(docDeclined, u.Feature)
		}
	}
	for _, sf := range f.SyntaxFeatures() {
		if !profile.SupportsAndAllows(sf) {
			docDeclined = append(docDeclined, sf)
		}
	}
	for _, cf := range f.CryptFeatures() {
		if !profile.SupportsAndAllows(cf) {
			docDeclined = append(docDeclined, cf)
		}
	}
	if len(docDeclined) > 0 {
		return rep, native.Decline("document feature unsupported or disallowed by profile", docDeclined...)
	}

	return rep, nil
}

// PageScanner performs lazy per-page feature inspection. At construction time
// it validates document-level syntax, encryption, and Catalog features without
// decoding or scanning page content streams; individual pages are scanned on
// demand via CheckPage and cached by page number.
type PageScanner struct {
	mu          sync.Mutex
	file        *cos.File
	doc         *doc.Document
	profile     native.Profile
	budget      native.Budget
	standard14s map[string]bool
	checked     map[int]error
}

// NewPageScanner opens data for lazy per-page policy enforcement under profile.
// Document-level policy declines (syntax, encryption, or forbidden Catalog
// actions when RefuseActiveContent is set) are returned immediately.
func NewPageScanner(ctx context.Context, data []byte, profile native.Profile) (_ *PageScanner, err error) {
	defer func() {
		if rec := recover(); rec != nil {
			err = native.RecoverPanic("inventory.NewPageScanner", rec)
		}
	}()
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
	}
	inspectProf := native.StrictProfile()
	inspectProf.Budget = profile.Budget
	if profile.SupportsAndAllows(native.FeatureBrokenXRef) {
		inspectProf.Gates[native.GateRepair] = true
	}

	openRes, err := cos.OpenDetailed(ctx, data, inspectProf)
	if err != nil {
		return nil, err
	}
	f := openRes.File
	d, docErr := doc.OpenFromCOS(ctx, f, inspectProf)
	if docErr != nil {
		return nil, docErr
	}

	st := d.Structure()
	acc := newAccumulator(0)
	acc.add(0, 0, "Syntax", f.SyntaxFeatures()...)
	acc.add(0, 0, "Encrypt", f.CryptFeatures()...)

	std14 := standard14Set()
	s := &scanner{
		ctx:         ctx,
		file:        f,
		doc:         d,
		budget:      profile.Budget.Effective(),
		acc:         acc,
		scannedObjs: make(map[pageObjKey]bool),
		standard14s: std14,
	}
	if err := s.scanCatalog(d.Catalog()); err != nil {
		return nil, err
	}
	if len(st.Outlines) > 0 {
		acc.add(0, 0, "Catalog/Outlines", native.FeatureOutlines)
	}

	var docDeclined []native.Feature
	for feat := range acc.docUsages {
		info, ok := native.Lookup(feat)
		if !ok {
			docDeclined = append(docDeclined, feat)
			continue
		}
		if profile.RefuseActiveContent && info.Gate == native.GateForbidden {
			docDeclined = append(docDeclined, feat)
			continue
		}
		if info.Stage == 1 || feat == native.FeatureBrokenXRef || feat == native.FeatureRepair || feat == native.FeatureCryptPubKey || feat == native.FeatureXFA {
			if !profile.SupportsAndAllows(feat) {
				docDeclined = append(docDeclined, feat)
			}
		}
	}
	for _, sf := range f.SyntaxFeatures() {
		if !profile.SupportsAndAllows(sf) {
			docDeclined = append(docDeclined, sf)
		}
	}
	for _, cf := range f.CryptFeatures() {
		if !profile.SupportsAndAllows(cf) {
			docDeclined = append(docDeclined, cf)
		}
	}
	if dec := native.NormalizeFeatures(docDeclined); len(dec) > 0 {
		return nil, native.Decline("document feature unsupported or disallowed by profile", dec...)
	}

	return &PageScanner{
		file:        f,
		doc:         d,
		profile:     profile,
		budget:      profile.Budget.Effective(),
		standard14s: std14,
		checked:     make(map[int]error),
	}, nil
}

// CheckPage scans 1-indexed pageNum on first access and returns a
// *native.DeclinedError if the page requires any unsupported or
// profile-disallowed feature. Subsequent calls for the same pageNum return the
// cached verdict without re-scanning.
func (ps *PageScanner) CheckPage(ctx context.Context, pageNum int) (err error) {
	defer func() {
		if rec := recover(); rec != nil {
			err = native.RecoverPanic("inventory.CheckPage", rec)
		}
	}()
	if ps == nil {
		return nil
	}
	if ctx != nil {
		if cerr := ctx.Err(); cerr != nil {
			return cerr
		}
	}

	ps.mu.Lock()
	defer ps.mu.Unlock()

	if cached, ok := ps.checked[pageNum]; ok {
		return cached
	}

	scanCtx := cos.WithStreamTracker(ctx, ps.budget)
	acc := newAccumulator(0)
	s := &scanner{
		ctx:         scanCtx,
		file:        ps.file,
		doc:         ps.doc,
		budget:      ps.budget,
		acc:         acc,
		scannedObjs: make(map[pageObjKey]bool),
		standard14s: ps.standard14s,
	}
	if scanErr := s.scanPage(pageNum); scanErr != nil {
		var dec *native.DeclinedError
		if errors.As(scanErr, &dec) {
			acc.add(pageNum, 0, "Declined", dec.Features...)
		} else {
			if ctx != nil && ctx.Err() != nil {
				return scanErr
			}
			ps.checked[pageNum] = scanErr
			return scanErr
		}
	}

	var declined []native.Feature
	for feat := range acc.docUsages {
		info, ok := native.Lookup(feat)
		if !ok {
			declined = append(declined, feat)
			continue
		}
		if !ps.profile.AllowsFeature(feat) {
			declined = append(declined, feat)
			continue
		}
		if info.AffectPage && info.Status != native.StatusSupported {
			declined = append(declined, feat)
			continue
		}
		if info.Stage == 1 && !ps.profile.SupportsAndAllows(feat) {
			declined = append(declined, feat)
		}
	}

	var resErr error
	if dec := native.NormalizeFeatures(declined); len(dec) > 0 {
		resErr = native.Decline("unsupported or disallowed page features", dec...)
	}
	ps.checked[pageNum] = resErr
	return resErr
}

type pageObjKey struct {
	page  int
	objID int
}

type scanner struct {
	ctx         context.Context
	file        *cos.File
	doc         *doc.Document
	budget      native.Budget
	acc         *accumulator
	scannedObjs map[pageObjKey]bool
	standard14s map[string]bool
}

func standard14Set() map[string]bool {
	names := []string{
		"Courier", "Courier-Bold", "Courier-Oblique", "Courier-BoldOblique",
		"Helvetica", "Helvetica-Bold", "Helvetica-Oblique", "Helvetica-BoldOblique",
		"Times-Roman", "Times-Bold", "Times-Italic", "Times-BoldItalic",
		"Symbol", "ZapfDingbats",
		// PDF 1.0/Acrobat aliases
		"Arial", "Arial,Bold", "Arial,Italic", "Arial,BoldItalic",
		"ArialMT", "Arial-BoldMT", "Arial-ItalicMT", "Arial-BoldItalicMT",
		"TimesNewRoman", "TimesNewRomanPSMT", "TimesNewRomanPS-BoldMT",
		"CourierNew", "CourierNewPSMT",
	}
	m := make(map[string]bool, len(names))
	for _, n := range names {
		m[n] = true
	}
	return m
}

func (s *scanner) markVisited(page, objID int) bool {
	if objID <= 0 {
		return false
	}
	k := pageObjKey{page: page, objID: objID}
	if s.scannedObjs[k] {
		return true
	}
	s.scannedObjs[k] = true
	return false
}

func (s *scanner) scanStreamFilters(pageNum int, st *cos.Stream, contextLabel string) error {
	if st == nil {
		return nil
	}
	_, feats, err := s.file.ExtractFilterSteps(s.ctx, st.Dict)
	if err != nil {
		return err
	}
	s.acc.add(pageNum, st.ObjID, contextLabel, feats...)
	return nil
}

func (s *scanner) scanCatalog(cat cos.Dict) error {
	if oa, ok := cat.Get("OpenAction"); ok {
		s.scanAction(0, oa, "Catalog/OpenAction", 0)
	}
	if aa, ok := cat.Get("AA"); ok {
		s.scanAdditionalActions(0, aa, "Catalog/AA")
	}
	if namesVal, ok := cat.Get("Names"); ok {
		if rv, err := s.file.Resolve(s.ctx, namesVal); err == nil {
			if nd, ok := rv.(cos.Dict); ok {
				if nd.Has("JavaScript") {
					s.acc.add(0, 0, "Catalog/Names/JavaScript", native.FeatureJavaScript)
				}
				if nd.Has("EmbeddedFiles") {
					// EmbeddedFiles noted if multimedia/launch references them
				}
			}
		}
	}
	if cat.Has("OCProperties") {
		s.acc.add(0, 0, "Catalog/OCProperties", native.FeatureOptionalContent)
	}
	if afVal, ok := cat.Get("AcroForm"); ok {
		objID := refID(afVal)
		if rv, err := s.file.Resolve(s.ctx, afVal); err == nil {
			if af, ok := rv.(cos.Dict); ok {
				hasXFA := af.Has("XFA")
				hasFields := false
				if fVal, ok := af.Get("Fields"); ok {
					if fv, err := s.file.Resolve(s.ctx, fVal); err == nil {
						if arr, ok := fv.(cos.Array); ok && len(arr) > 0 {
							hasFields = true
						}
					}
				}
				if hasXFA || hasFields {
					s.acc.add(0, objID, "Catalog/AcroForm", native.FeatureAcroForm)
				}
				if xfaVal, ok := af.Get("XFA"); ok {
					s.acc.add(0, refID(xfaVal), "Catalog/AcroForm/XFA", native.FeatureXFA)
					if xv, err := s.file.Resolve(s.ctx, xfaVal); err == nil {
						if st, ok := xv.(*cos.Stream); ok {
							_ = s.scanStreamFilters(0, st, "XFA/Stream")
						}
					}
				}
			}
		}
	}
	return nil
}

func (s *scanner) scanAction(pageNum int, actVal cos.Value, ctxLabel string, depth int) {
	if depth > 16 {
		return
	}
	objID := refID(actVal)
	rv, err := s.file.Resolve(s.ctx, actVal)
	if err != nil {
		return
	}
	act, ok := rv.(cos.Dict)
	if !ok {
		return
	}
	sub := act.NameValue("S")
	switch sub {
	case "JavaScript":
		s.acc.add(pageNum, objID, ctxLabel, native.FeatureJavaScript)
	case "Launch":
		s.acc.add(pageNum, objID, ctxLabel, native.FeatureLaunchAction)
	case "Sound", "Movie", "Rendition", "RichMediaExecute":
		s.acc.add(pageNum, objID, ctxLabel, native.FeatureMultimedia)
	}
	if act.Has("JS") && sub != "JavaScript" {
		s.acc.add(pageNum, objID, ctxLabel, native.FeatureJavaScript)
	}
	if nextVal, ok := act.Get("Next"); ok {
		if nr, err := s.file.Resolve(s.ctx, nextVal); err == nil {
			if arr, isArr := nr.(cos.Array); isArr {
				for _, item := range arr {
					s.scanAction(pageNum, item, ctxLabel+"/Next", depth+1)
				}
			} else {
				s.scanAction(pageNum, nextVal, ctxLabel+"/Next", depth+1)
			}
		}
	}
}

func (s *scanner) scanAdditionalActions(pageNum int, aaVal cos.Value, ctxLabel string) {
	rv, err := s.file.Resolve(s.ctx, aaVal)
	if err != nil {
		return
	}
	d, ok := rv.(cos.Dict)
	if !ok {
		return
	}
	for _, e := range d.Entries {
		s.scanAction(pageNum, e.Val, ctxLabel+"/"+string(e.Key), 0)
	}
}

func (s *scanner) scanPage(pageNum int) error {
	pageDict, resources, pageObjID, ok := s.doc.PageDict(pageNum)
	if !ok {
		return nil
	}

	// 1. Page-level transparency /Group
	if grpVal, ok := pageDict.Get("Group"); ok {
		s.scanGroupDict(pageNum, grpVal, "Page/Group")
	}
	if aaVal, ok := pageDict.Get("AA"); ok {
		s.scanAdditionalActions(pageNum, aaVal, "Page/AA")
	}

	// 2. Page /Annots
	if annotsVal, ok := pageDict.Get("Annots"); ok {
		s.scanPageAnnots(pageNum, annotsVal)
	}

	// 3. Page /Resources
	if err := s.scanResources(pageNum, resources, 0); err != nil {
		return err
	}

	// 4. Page /Contents streams
	streams, err := s.doc.PageContentStreams(s.ctx, pageNum)
	if err != nil {
		return err
	}
	var combined []byte
	firstStreamObj := pageObjID
	for i, st := range streams {
		if i == 0 && st.ObjID > 0 {
			firstStreamObj = st.ObjID
		}
		if err := s.scanStreamFilters(pageNum, st, "Page/Contents"); err != nil {
			return err
		}
		dec, derr := s.file.DecodeStream(s.ctx, st)
		if derr != nil {
			var decErr *native.DeclinedError
			if errors.As(derr, &decErr) {
				s.acc.add(pageNum, st.ObjID, "Page/Contents", decErr.Features...)
				continue
			}
			return derr
		}
		if len(combined) > 0 {
			combined = append(combined, '\n')
		}
		combined = append(combined, dec...)
	}

	opCount := 0
	if len(combined) > 0 {
		if err := s.scanContentBytes(pageNum, firstStreamObj, combined, resources, 0, &opCount); err != nil {
			return err
		}
	}
	return nil
}

func (s *scanner) scanGroupDict(pageNum int, grpVal cos.Value, label string) {
	objID := refID(grpVal)
	rv, err := s.file.Resolve(s.ctx, grpVal)
	if err != nil {
		return
	}
	gd, ok := rv.(cos.Dict)
	if !ok {
		return
	}
	if gd.NameValue("S") == "Transparency" {
		s.acc.add(pageNum, objID, label, native.FeatureTransparencyGroup)
		if k, ok := gd.BoolValue("K"); ok && k {
			s.acc.add(pageNum, objID, label, native.FeatureKnockoutGroup)
		}
		if csVal, ok := gd.Get("CS"); ok {
			s.scanColorSpace(pageNum, csVal, label+"/CS", 0)
		}
	}
}

func (s *scanner) scanPageAnnots(pageNum int, annotsVal cos.Value) {
	rv, err := s.file.Resolve(s.ctx, annotsVal)
	if err != nil {
		return
	}
	arr, ok := rv.(cos.Array)
	if !ok {
		return
	}
	for _, elem := range arr {
		objID := refID(elem)
		ev, err := s.file.Resolve(s.ctx, elem)
		if err != nil {
			continue
		}
		ad, ok := ev.(cos.Dict)
		if !ok {
			continue
		}
		if aVal, ok := ad.Get("A"); ok {
			s.scanAction(pageNum, aVal, "Annot/A", 0)
		}
		if aaVal, ok := ad.Get("AA"); ok {
			s.scanAdditionalActions(pageNum, aaVal, "Annot/AA")
		}
		if ad.Has("OC") {
			s.acc.add(pageNum, objID, "Annot/OC", native.FeatureOptionalContent)
		}
		subtype := ad.NameValue("Subtype")
		switch subtype {
		case "Link":
			s.acc.add(pageNum, objID, "Annot/Link", native.FeatureLinks)
			if ad.Has("AP") || hasVisibleLinkBorder(s.ctx, s.file, ad) {
				s.acc.add(pageNum, objID, "Annot/Link/AP", native.FeatureAnnotAppearance)
			}
		case "3D":
			s.acc.add(pageNum, objID, "Annot/3D", native.FeatureAnnot3D)
		case "Sound", "Movie", "Screen", "RichMedia":
			s.acc.add(pageNum, objID, "Annot/"+subtype, native.FeatureMultimedia)
		case "Widget":
			s.acc.add(pageNum, objID, "Annot/Widget", native.FeatureAcroForm)
			if ad.Has("AP") {
				s.acc.add(pageNum, objID, "Annot/Widget/AP", native.FeatureAnnotAppearance)
			}
		case "Popup":
			// Non-visual popup window metadata
		default:
			if ad.Has("AP") {
				s.acc.add(pageNum, objID, "Annot/"+subtype+"/AP", native.FeatureAnnotAppearance)
			}
		}
		if apVal, hasAP := ad.Get("AP"); hasAP {
			s.scanAnnotAppearanceDict(pageNum, apVal, "Annot/"+subtype+"/AP")
		}
	}
}

func (s *scanner) scanAnnotAppearanceDict(pageNum int, apVal cos.Value, label string) {
	rv, err := s.file.Resolve(s.ctx, apVal)
	if err != nil {
		return
	}
	apDict, ok := rv.(cos.Dict)
	if !ok {
		return
	}
	for _, key := range []string{"N", "R", "D"} {
		subVal, ok := apDict.Get(key)
		if !ok {
			continue
		}
		sv, err := s.file.Resolve(s.ctx, subVal)
		if err != nil {
			continue
		}
		switch x := sv.(type) {
		case *cos.Stream:
			_ = s.scanXObject(pageNum, subVal, label+"/"+key, 1)
		case cos.Dict:
			for _, e := range x.Entries {
				_ = s.scanXObject(pageNum, e.Val, label+"/"+key+"/"+string(e.Key), 1)
			}
		}
	}
}

func hasVisibleLinkBorder(ctx context.Context, f *cos.File, ad cos.Dict) bool {
	if bVal, ok := ad.Get("Border"); ok {
		if rv, err := f.Resolve(ctx, bVal); err == nil {
			if arr, ok := rv.(cos.Array); ok && len(arr) >= 3 {
				if w, ok := cos.AsFloat(arr[2]); ok {
					return w > 0
				}
			}
		}
	}
	if bsVal, ok := ad.Get("BS"); ok {
		if rv, err := f.Resolve(ctx, bsVal); err == nil {
			if bd, ok := rv.(cos.Dict); ok {
				if wVal, ok := bd.Get("W"); ok {
					if w, ok := cos.AsFloat(wVal); ok {
						return w > 0
					}
				}
			}
		}
	}
	return false
}

func (s *scanner) scanResources(pageNum int, res cos.Dict, depth int) error {
	if depth > s.budget.MaxDepth {
		return nil
	}

	// ColorSpace
	if csDictVal, ok := res.Get("ColorSpace"); ok {
		if rv, err := s.file.Resolve(s.ctx, csDictVal); err == nil {
			if d, ok := rv.(cos.Dict); ok {
				for _, e := range d.Entries {
					s.scanColorSpace(pageNum, e.Val, "Resources/ColorSpace/"+string(e.Key), depth+1)
				}
			}
		}
	}

	// ExtGState
	if gsDictVal, ok := res.Get("ExtGState"); ok {
		if rv, err := s.file.Resolve(s.ctx, gsDictVal); err == nil {
			if d, ok := rv.(cos.Dict); ok {
				for _, e := range d.Entries {
					s.scanExtGState(pageNum, e.Val, "Resources/ExtGState/"+string(e.Key), depth+1)
				}
			}
		}
	}

	// Font
	if fontDictVal, ok := res.Get("Font"); ok {
		if rv, err := s.file.Resolve(s.ctx, fontDictVal); err == nil {
			if d, ok := rv.(cos.Dict); ok {
				for _, e := range d.Entries {
					if err := s.scanFont(pageNum, e.Val, "Resources/Font/"+string(e.Key), depth+1); err != nil {
						return err
					}
				}
			}
		}
	}

	// Shading
	if shDictVal, ok := res.Get("Shading"); ok {
		if rv, err := s.file.Resolve(s.ctx, shDictVal); err == nil {
			if d, ok := rv.(cos.Dict); ok {
				for _, e := range d.Entries {
					s.scanShading(pageNum, e.Val, "Resources/Shading/"+string(e.Key), depth+1)
				}
			}
		}
	}

	// Pattern
	if patDictVal, ok := res.Get("Pattern"); ok {
		if rv, err := s.file.Resolve(s.ctx, patDictVal); err == nil {
			if d, ok := rv.(cos.Dict); ok {
				for _, e := range d.Entries {
					if err := s.scanPattern(pageNum, e.Val, "Resources/Pattern/"+string(e.Key), depth+1); err != nil {
						return err
					}
				}
			}
		}
	}

	// XObject
	if xoDictVal, ok := res.Get("XObject"); ok {
		if rv, err := s.file.Resolve(s.ctx, xoDictVal); err == nil {
			if d, ok := rv.(cos.Dict); ok {
				for _, e := range d.Entries {
					if err := s.scanXObject(pageNum, e.Val, "Resources/XObject/"+string(e.Key), depth+1); err != nil {
						return err
					}
				}
			}
		}
	}

	// Properties (Optional Content / MCID)
	if propVal, ok := res.Get("Properties"); ok {
		if rv, err := s.file.Resolve(s.ctx, propVal); err == nil {
			if d, ok := rv.(cos.Dict); ok {
				for _, e := range d.Entries {
					if pv, err := s.file.Resolve(s.ctx, e.Val); err == nil {
						if pd, ok := pv.(cos.Dict); ok {
							t := pd.NameValue("Type")
							if t == "OCG" || t == "OCMD" {
								s.acc.add(pageNum, refID(e.Val), "Resources/Properties", native.FeatureOptionalContent)
							}
						}
					}
				}
			}
		}
	}

	return nil
}

func (s *scanner) scanColorSpace(pageNum int, csVal cos.Value, label string, depth int) string {
	if depth > s.budget.MaxDepth {
		return ""
	}
	objID := refID(csVal)
	rv, err := s.file.Resolve(s.ctx, csVal)
	if err != nil {
		return ""
	}
	switch cv := rv.(type) {
	case cos.Name:
		return s.recordColorSpaceName(pageNum, objID, string(cv), label)
	case cos.Array:
		if len(cv) == 0 {
			return ""
		}
		head, err := s.file.Resolve(s.ctx, cv[0])
		if err != nil {
			return ""
		}
		nm, ok := head.(cos.Name)
		if !ok {
			return ""
		}
		space := string(nm)
		s.recordColorSpaceName(pageNum, objID, space, label)
		switch space {
		case "ICCBased":
			if len(cv) >= 2 {
				if sv, err := s.file.Resolve(s.ctx, cv[1]); err == nil {
					if st, ok := sv.(*cos.Stream); ok {
						_ = s.scanStreamFilters(pageNum, st, label+"/ICC")
						if alt, ok := st.Dict.Get("Alternate"); ok {
							s.scanColorSpace(pageNum, alt, label+"/Alternate", depth+1)
						}
					}
				}
			}
		case "Indexed":
			if len(cv) >= 2 {
				s.scanColorSpace(pageNum, cv[1], label+"/Base", depth+1)
			}
			if len(cv) >= 4 {
				if lv, err := s.file.Resolve(s.ctx, cv[3]); err == nil {
					if st, ok := lv.(*cos.Stream); ok {
						_ = s.scanStreamFilters(pageNum, st, label+"/Lookup")
					}
				}
			}
		case "Separation", "DeviceN":
			if len(cv) >= 3 {
				s.scanColorSpace(pageNum, cv[2], label+"/Alt", depth+1)
			}
			if len(cv) >= 4 {
				s.scanFunction(pageNum, cv[3], label+"/TintTransform", depth+1)
			}
		case "Pattern":
			if len(cv) >= 2 {
				s.scanColorSpace(pageNum, cv[1], label+"/Under", depth+1)
			}
		}
		return space
	}
	return ""
}

func (s *scanner) recordColorSpaceName(pageNum, objID int, name, label string) string {
	switch name {
	case "DeviceGray", "G":
		s.acc.add(pageNum, objID, label, native.FeatureDeviceGray)
	case "DeviceRGB", "RGB":
		s.acc.add(pageNum, objID, label, native.FeatureDeviceRGB)
	case "DeviceCMYK", "CMYK":
		s.acc.add(pageNum, objID, label, native.FeatureDeviceCMYK)
	case "CalGray":
		s.acc.add(pageNum, objID, label, native.FeatureCalGray)
	case "CalRGB":
		s.acc.add(pageNum, objID, label, native.FeatureCalRGB)
	case "Lab":
		s.acc.add(pageNum, objID, label, native.FeatureLab)
	case "ICCBased":
		s.acc.add(pageNum, objID, label, native.FeatureICC)
	case "Indexed", "I":
		s.acc.add(pageNum, objID, label, native.FeatureIndexed)
	case "Separation":
		s.acc.add(pageNum, objID, label, native.FeatureSeparation)
	case "DeviceN":
		s.acc.add(pageNum, objID, label, native.FeatureDeviceN)
	}
	return name
}

func (s *scanner) scanFunction(pageNum int, fnVal cos.Value, label string, depth int) {
	if depth > s.budget.MaxDepth {
		return
	}
	objID := refID(fnVal)
	rv, err := s.file.Resolve(s.ctx, fnVal)
	if err != nil {
		return
	}
	if arr, ok := rv.(cos.Array); ok {
		for _, item := range arr {
			s.scanFunction(pageNum, item, label, depth+1)
		}
		return
	}
	var d cos.Dict
	switch fv := rv.(type) {
	case cos.Dict:
		d = fv
	case *cos.Stream:
		d = fv.Dict
		_ = s.scanStreamFilters(pageNum, fv, label)
	default:
		return
	}
	if ft, ok := d.IntValue("FunctionType"); ok {
		switch ft {
		case 0:
			s.acc.add(pageNum, objID, label, native.FeatureFunc0)
		case 2:
			s.acc.add(pageNum, objID, label, native.FeatureFunc2)
		case 3:
			s.acc.add(pageNum, objID, label, native.FeatureFunc3)
			if subs, ok := d.Get("Functions"); ok {
				s.scanFunction(pageNum, subs, label+"/Functions", depth+1)
			}
		case 4:
			s.acc.add(pageNum, objID, label, native.FeatureFunc4)
		}
	}
}

func (s *scanner) scanExtGState(pageNum int, gsVal cos.Value, label string, depth int) {
	if depth > s.budget.MaxDepth {
		return
	}
	objID := refID(gsVal)
	if s.markVisited(pageNum, objID) {
		return
	}
	rv, err := s.file.Resolve(s.ctx, gsVal)
	if err != nil {
		return
	}
	d, ok := rv.(cos.Dict)
	if !ok {
		return
	}
	s.acc.add(pageNum, objID, label, native.FeatureExtGState)

	checkAlpha := func(key string) {
		if v, ok := d.Get(key); ok {
			if ev, err := s.file.Resolve(s.ctx, v); err == nil {
				if a, ok := cos.AsFloat(ev); ok && a < 0.9999 {
					s.acc.add(pageNum, objID, label+"/"+key, native.FeatureTransparency)
				}
			}
		}
	}
	checkAlpha("CA")
	checkAlpha("ca")

	if bmVal, ok := d.Get("BM"); ok {
		if bv, err := s.file.Resolve(s.ctx, bmVal); err == nil {
			switch x := bv.(type) {
			case cos.Name:
				if x != "Normal" && x != "Compatible" {
					s.acc.add(pageNum, objID, label+"/BM", native.FeatureBlendMode)
				}
			case cos.Array:
				for _, elem := range x {
					if nm, ok := elem.(cos.Name); ok && nm != "Normal" && nm != "Compatible" {
						s.acc.add(pageNum, objID, label+"/BM", native.FeatureBlendMode)
					}
				}
			}
		}
	}

	if smVal, ok := d.Get("SMask"); ok {
		if sv, err := s.file.Resolve(s.ctx, smVal); err == nil {
			if smDict, ok := sv.(cos.Dict); ok {
				s.acc.add(pageNum, objID, label+"/SMask", native.FeatureSoftMask)
				if gVal, ok := smDict.Get("G"); ok {
					_ = s.scanXObject(pageNum, gVal, label+"/SMask/G", depth+1)
				}
				if trVal, ok := smDict.Get("TR"); ok {
					s.scanFunction(pageNum, trVal, label+"/SMask/TR", depth+1)
				}
			}
		}
	}

	if dVal, ok := d.Get("D"); ok {
		if dv, err := s.file.Resolve(s.ctx, dVal); err == nil {
			if arr, ok := dv.(cos.Array); ok && len(arr) >= 1 {
				if da, ok := arr[0].(cos.Array); ok && len(da) > 0 {
					s.acc.add(pageNum, objID, label+"/D", native.FeatureDash)
				}
			}
		}
	}

	if fVal, ok := d.Get("Font"); ok {
		if fv, err := s.file.Resolve(s.ctx, fVal); err == nil {
			if arr, ok := fv.(cos.Array); ok && len(arr) >= 1 {
				_ = s.scanFont(pageNum, arr[0], label+"/Font", depth+1)
			}
		}
	}
}

func (s *scanner) scanFont(pageNum int, fontVal cos.Value, label string, depth int) error {
	if depth > s.budget.MaxDepth {
		return nil
	}
	objID := refID(fontVal)
	if s.markVisited(pageNum, objID) {
		return nil
	}
	rv, err := s.file.Resolve(s.ctx, fontVal)
	if err != nil {
		return nil
	}
	fd, ok := rv.(cos.Dict)
	if !ok {
		return nil
	}

	if tuVal, ok := fd.Get("ToUnicode"); ok {
		s.acc.add(pageNum, objID, label+"/ToUnicode", native.FeatureToUnicode)
		if tv, err := s.file.Resolve(s.ctx, tuVal); err == nil {
			if st, ok := tv.(*cos.Stream); ok {
				_ = s.scanStreamFilters(pageNum, st, label+"/ToUnicode")
			}
		}
	}

	subtype := fd.NameValue("Subtype")
	baseFont := stripSubsetPrefix(fd.NameValue("BaseFont"))
	hasEmbedded := s.scanFontDescriptor(pageNum, fd, label)

	switch subtype {
	case "TrueType":
		s.acc.add(pageNum, objID, label, native.FeatureTrueType)
		if !hasEmbedded && s.standard14s[baseFont] {
			s.acc.add(pageNum, objID, label, native.FeatureStandard14)
		}

	case "Type1", "MMType1":
		s.acc.add(pageNum, objID, label, native.FeatureType1)
		if !hasEmbedded && s.standard14s[baseFont] {
			s.acc.add(pageNum, objID, label, native.FeatureStandard14)
		}

	case "Type1C":
		s.acc.add(pageNum, objID, label, native.FeatureCFF)

	case "Type0":
		s.acc.add(pageNum, objID, label, native.FeatureCID)
		if encVal, ok := fd.Get("Encoding"); ok {
			if ev, err := s.file.Resolve(s.ctx, encVal); err == nil {
				switch x := ev.(type) {
				case cos.Name:
					if x != "" {
						s.acc.add(pageNum, objID, label+"/Encoding", native.FeatureCMap)
					}
				case *cos.Stream:
					s.acc.add(pageNum, x.ObjID, label+"/Encoding", native.FeatureCMap)
					_ = s.scanStreamFilters(pageNum, x, label+"/CMap")
				}
			}
		}
		if dfVal, ok := fd.Get("DescendantFonts"); ok {
			if dv, err := s.file.Resolve(s.ctx, dfVal); err == nil {
				if arr, ok := dv.(cos.Array); ok {
					for _, child := range arr {
						if err := s.scanFont(pageNum, child, label+"/Descendant", depth+1); err != nil {
							return err
						}
					}
				}
			}
		}

	case "CIDFontType0":
		s.acc.add(pageNum, objID, label, native.FeatureCID)
		if !hasEmbedded {
			s.acc.add(pageNum, objID, label, native.FeatureCFF)
		}

	case "CIDFontType2":
		s.acc.add(pageNum, objID, label, native.FeatureCID)

	case "Type3":
		s.acc.add(pageNum, objID, label, native.FeatureType3)
		var t3Res cos.Dict
		if rVal, ok := fd.Get("Resources"); ok {
			if rv2, err := s.file.Resolve(s.ctx, rVal); err == nil {
				if rd, ok := rv2.(cos.Dict); ok {
					t3Res = rd
					_ = s.scanResources(pageNum, t3Res, depth+1)
				}
			}
		}
		if cpVal, ok := fd.Get("CharProcs"); ok {
			if cpv, err := s.file.Resolve(s.ctx, cpVal); err == nil {
				if cpd, ok := cpv.(cos.Dict); ok {
					opCount := 0
					for _, e := range cpd.Entries {
						if gv, err := s.file.Resolve(s.ctx, e.Val); err == nil {
							if gst, ok := gv.(*cos.Stream); ok {
								_ = s.scanStreamFilters(pageNum, gst, label+"/CharProc")
								if raw, derr := s.file.DecodeStream(s.ctx, gst); derr == nil {
									_ = s.scanContentBytes(pageNum, gst.ObjID, raw, t3Res, depth+1, &opCount)
								}
							}
						}
					}
				}
			}
		}
	}
	return nil
}

func (s *scanner) scanFontDescriptor(pageNum int, fontDict cos.Dict, label string) bool {
	descVal, ok := fontDict.Get("FontDescriptor")
	if !ok {
		return false
	}
	rv, err := s.file.Resolve(s.ctx, descVal)
	if err != nil {
		return false
	}
	dd, ok := rv.(cos.Dict)
	if !ok {
		return false
	}
	embedded := false
	if ff1, ok := dd.Get("FontFile"); ok {
		embedded = true
		s.acc.add(pageNum, refID(ff1), label+"/FontFile", native.FeatureType1)
		if sv, err := s.file.Resolve(s.ctx, ff1); err == nil {
			if st, ok := sv.(*cos.Stream); ok {
				_ = s.scanStreamFilters(pageNum, st, label+"/FontFile")
			}
		}
	}
	if ff2, ok := dd.Get("FontFile2"); ok {
		embedded = true
		s.acc.add(pageNum, refID(ff2), label+"/FontFile2", native.FeatureTrueType)
		if sv, err := s.file.Resolve(s.ctx, ff2); err == nil {
			if st, ok := sv.(*cos.Stream); ok {
				_ = s.scanStreamFilters(pageNum, st, label+"/FontFile2")
			}
		}
	}
	if ff3, ok := dd.Get("FontFile3"); ok {
		embedded = true
		if sv, err := s.file.Resolve(s.ctx, ff3); err == nil {
			if st, ok := sv.(*cos.Stream); ok {
				_ = s.scanStreamFilters(pageNum, st, label+"/FontFile3")
				sub := st.Dict.NameValue("Subtype")
				if sub == "OpenType" {
					s.acc.add(pageNum, st.ObjID, label+"/FontFile3", native.FeatureCFF)
				} else {
					s.acc.add(pageNum, st.ObjID, label+"/FontFile3", native.FeatureCFF)
				}
			}
		}
	}
	return embedded
}

func stripSubsetPrefix(name string) string {
	if len(name) > 7 && name[6] == '+' {
		allUpper := true
		for i := 0; i < 6; i++ {
			if name[i] < 'A' || name[i] > 'Z' {
				allUpper = false
				break
			}
		}
		if allUpper {
			return name[7:]
		}
	}
	return strings.TrimSpace(name)
}

func (s *scanner) scanShading(pageNum int, shVal cos.Value, label string, depth int) {
	if depth > s.budget.MaxDepth {
		return
	}
	objID := refID(shVal)
	if s.markVisited(pageNum, objID) {
		return
	}
	rv, err := s.file.Resolve(s.ctx, shVal)
	if err != nil {
		return
	}
	var d cos.Dict
	switch sv := rv.(type) {
	case cos.Dict:
		d = sv
	case *cos.Stream:
		d = sv.Dict
		_ = s.scanStreamFilters(pageNum, sv, label)
	default:
		return
	}
	if st, ok := d.IntValue("ShadingType"); ok {
		switch st {
		case 1:
			s.acc.add(pageNum, objID, label, native.FeatureShading1)
		case 2:
			s.acc.add(pageNum, objID, label, native.FeatureShading2)
		case 3:
			s.acc.add(pageNum, objID, label, native.FeatureShading3)
		case 4:
			s.acc.add(pageNum, objID, label, native.FeatureShading4)
		case 5:
			s.acc.add(pageNum, objID, label, native.FeatureShading5)
		case 6:
			s.acc.add(pageNum, objID, label, native.FeatureShading6)
		case 7:
			s.acc.add(pageNum, objID, label, native.FeatureShading7)
		}
	}
	if csVal, ok := d.Get("ColorSpace"); ok {
		s.scanColorSpace(pageNum, csVal, label+"/ColorSpace", depth+1)
	}
	if fnVal, ok := d.Get("Function"); ok {
		s.scanFunction(pageNum, fnVal, label+"/Function", depth+1)
	}
}

func (s *scanner) scanPattern(pageNum int, patVal cos.Value, label string, depth int) error {
	if depth > s.budget.MaxDepth {
		return nil
	}
	objID := refID(patVal)
	if s.markVisited(pageNum, objID) {
		return nil
	}
	rv, err := s.file.Resolve(s.ctx, patVal)
	if err != nil {
		return nil
	}
	switch pv := rv.(type) {
	case *cos.Stream:
		_ = s.scanStreamFilters(pageNum, pv, label)
		pt, _ := pv.Dict.IntValue("PatternType")
		if pt == 2 {
			if sh, ok := pv.Dict.Get("Shading"); ok {
				s.scanShading(pageNum, sh, label+"/Shading", depth+1)
			}
			return nil
		}
		s.acc.add(pageNum, objID, label, native.FeatureTilingPattern)
		var patRes cos.Dict
		if rVal, ok := pv.Dict.Get("Resources"); ok {
			if rr, err := s.file.Resolve(s.ctx, rVal); err == nil {
				if rd, ok := rr.(cos.Dict); ok {
					patRes = rd
					_ = s.scanResources(pageNum, patRes, depth+1)
				}
			}
		}
		if raw, derr := s.file.DecodeStream(s.ctx, pv); derr == nil {
			opCount := 0
			_ = s.scanContentBytes(pageNum, pv.ObjID, raw, patRes, depth+1, &opCount)
		}
	case cos.Dict:
		if pt, _ := pv.IntValue("PatternType"); pt == 2 {
			if sh, ok := pv.Get("Shading"); ok {
				s.scanShading(pageNum, sh, label+"/Shading", depth+1)
			}
		}
	}
	return nil
}

func (s *scanner) scanXObject(pageNum int, xoVal cos.Value, label string, depth int) error {
	if depth > s.budget.MaxDepth {
		return nil
	}
	objID := refID(xoVal)
	if s.markVisited(pageNum, objID) {
		return nil
	}
	rv, err := s.file.Resolve(s.ctx, xoVal)
	if err != nil {
		return nil
	}
	st, ok := rv.(*cos.Stream)
	if !ok {
		return nil
	}
	steps, ffeats, err := s.file.ExtractFilterSteps(s.ctx, st.Dict)
	if err != nil {
		return err
	}
	s.acc.add(pageNum, st.ObjID, label, ffeats...)

	subtype := st.Dict.NameValue("Subtype")
	switch subtype {
	case "Form":
		s.acc.add(pageNum, st.ObjID, label, native.FeatureFormXObject)
		if grpVal, ok := st.Dict.Get("Group"); ok {
			s.scanGroupDict(pageNum, grpVal, label+"/Group")
		}
		if st.Dict.Has("OC") {
			s.acc.add(pageNum, st.ObjID, label+"/OC", native.FeatureOptionalContent)
		}
		var formRes cos.Dict
		if rVal, ok := st.Dict.Get("Resources"); ok {
			if rr, err := s.file.Resolve(s.ctx, rVal); err == nil {
				if rd, ok := rr.(cos.Dict); ok {
					formRes = rd
					_ = s.scanResources(pageNum, formRes, depth+1)
				}
			}
		}
		if raw, derr := s.file.DecodeStream(s.ctx, st); derr == nil {
			opCount := 0
			_ = s.scanContentBytes(pageNum, st.ObjID, raw, formRes, depth+1, &opCount)
		}

	case "Image":
		var csName string
		if csVal, ok := st.Dict.Get("ColorSpace"); ok {
			csName = s.scanColorSpace(pageNum, csVal, label+"/ColorSpace", depth+1)
		}
		isMask := false
		if im, ok := st.Dict.BoolValue("ImageMask"); ok && im {
			isMask = true
			s.acc.add(pageNum, st.ObjID, label+"/ImageMask", native.FeatureImageMask)
		}
		if maskVal, ok := st.Dict.Get("Mask"); ok {
			s.acc.add(pageNum, st.ObjID, label+"/Mask", native.FeatureImageMask)
			if mv, err := s.file.Resolve(s.ctx, maskVal); err == nil {
				if mst, ok := mv.(*cos.Stream); ok {
					_ = s.scanXObject(pageNum, mst, label+"/MaskStream", depth+1)
				}
			}
		}
		if smVal, ok := st.Dict.Get("SMask"); ok {
			s.acc.add(pageNum, st.ObjID, label+"/SMask", native.FeatureImageSMask)
			_ = s.scanXObject(pageNum, smVal, label+"/SMaskStream", depth+1)
		}
		if smInData, ok := st.Dict.IntValue("SMaskInData"); ok && smInData > 0 {
			s.acc.add(pageNum, st.ObjID, label+"/SMaskInData", native.FeatureImageSMask)
		}
		if st.Dict.Has("OC") {
			s.acc.add(pageNum, st.ObjID, label+"/OC", native.FeatureOptionalContent)
		}

		if dpVal, ok := st.Dict.Get("DecodeParms"); ok {
			if dpr, err := s.file.Resolve(s.ctx, dpVal); err == nil {
				if dpd, ok := dpr.(cos.Dict); ok {
					if jbVal, ok := dpd.Get("JBIG2Globals"); ok {
						if jbv, err := s.file.Resolve(s.ctx, jbVal); err == nil {
							if jbst, ok := jbv.(*cos.Stream); ok {
								_ = s.scanStreamFilters(pageNum, jbst, label+"/JBIG2Globals")
							}
						}
					}
				}
			}
		}

		hasImageCodec := false
		for _, step := range steps {
			switch step.Name {
			case "DCTDecode", "DCT":
				hasImageCodec = true
				if csName == "DeviceCMYK" || csName == "CMYK" {
					s.acc.add(pageNum, st.ObjID, label+"/DCT-CMYK", native.FeatureDCTCMYK)
				}
			case "CCITTFaxDecode", "CCF", "JBIG2Decode", "JPXDecode":
				hasImageCodec = true
			}
		}
		if !isMask && !hasImageCodec {
			s.acc.add(pageNum, st.ObjID, label+"/Raw", native.FeatureImageRaw)
		}
	}
	return nil
}

func refID(v cos.Value) int {
	if r, ok := v.(cos.Ref); ok {
		return r.Obj
	}
	if s, ok := v.(*cos.Stream); ok {
		return s.ObjID
	}
	return 0
}
