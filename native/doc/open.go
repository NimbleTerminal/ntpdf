// Copyright (c) 2026 Neomantra Corp
// SPDX-License-Identifier: MIT

package doc

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"nimbleterminal.dev/ntpdf/native"
	"nimbleterminal.dev/ntpdf/native/cos"
	"nimbleterminal.dev/ntpdf/native/displaylist"
)

type resolvedPage struct {
	info      PageInfo
	pageDict  cos.Dict
	resources cos.Dict
}

type fontCacheKey struct {
	objID       int
	profileMask uint32
}

// Document is an open, read-only PDF document resolved by native/doc.
type Document struct {
	file        *cos.File
	profile     native.Profile
	budget      native.Budget
	catalog     cos.Dict
	pages       []resolvedPage
	pageByObjID map[int]int // indirect object ID -> 1-indexed page number
	namedDests  map[string]cos.Value
	oc          ocState
	structure   Structure
	fontCache   sync.Map
}

type inheritedAttrs struct {
	mediaBox  *displaylist.Rect
	cropBox   *displaylist.Rect
	rotation  *int
	resources cos.Dict
}

// Open parses and resolves a PDF document's Catalog, Page Tree, inherited
// attributes, Metadata, Named Destinations, Outlines, and Link annotations
// under profile in strict mode.
func Open(ctx context.Context, data []byte, profile native.Profile) (*Document, error) {
	f, err := cos.Open(ctx, data, profile)
	if err != nil {
		return nil, err
	}
	return OpenFromCOS(ctx, f, profile)
}

// OpenFromCOS resolves a Document from an already-opened *cos.File.
func OpenFromCOS(ctx context.Context, f *cos.File, profile native.Profile) (*Document, error) {
	if f == nil {
		return nil, errors.New("native/doc: nil cos.File")
	}
	budget := profile.Budget.Effective()
	trailer := f.Trailer()
	rootRef, ok := trailer.Get("Root")
	if !ok {
		return nil, native.Decline("trailer missing /Root", native.FeatureBrokenXRef)
	}
	rootVal, err := f.Resolve(ctx, rootRef)
	if err != nil {
		return nil, err
	}
	catalog, ok := rootVal.(cos.Dict)
	if !ok {
		return nil, errors.New("native/doc: /Root Catalog is not a dictionary")
	}

	d := &Document{
		file:        f,
		profile:     profile,
		budget:      budget,
		catalog:     catalog,
		pageByObjID: make(map[int]int),
		namedDests:  make(map[string]cos.Value),
	}

	pagesRef, ok := catalog.Get("Pages")
	if !ok {
		return nil, errors.New("native/doc: Catalog missing /Pages")
	}
	visitedPages := make(map[int]bool)
	if err := d.walkPageTree(ctx, pagesRef, inheritedAttrs{}, visitedPages, 0); err != nil {
		return nil, err
	}
	if len(d.pages) == 0 {
		return nil, errors.New("native/doc: page tree contains 0 pages")
	}

	if err := d.loadNamedDestinations(ctx); err != nil {
		return nil, err
	}
	d.loadOCProperties(ctx)

	// Resolve per-page Link annotations now that pageByObjID and namedDests are populated.
	structPages := make([]PageInfo, len(d.pages))
	for i := range d.pages {
		links, err := d.extractPageLinks(ctx, d.pages[i].pageDict)
		if err != nil {
			return nil, err
		}
		if len(links) > 0 && !profile.SupportsAndAllows(native.FeatureLinks) {
			return nil, native.Decline("link annotations disallowed by profile", native.FeatureLinks)
		}
		d.pages[i].info.Links = links
		structPages[i] = d.pages[i].info
	}

	outlines, err := d.extractOutlines(ctx)
	if err != nil {
		return nil, err
	}
	if len(outlines) > 0 && !profile.SupportsAndAllows(native.FeatureOutlines) {
		return nil, native.Decline("document outlines disallowed by profile", native.FeatureOutlines)
	}

	meta := d.extractInfoMetadata(ctx)
	ver := cos.NormalizeVersion(f.Version(), catalog.NameValue("Version"))

	d.structure = Structure{
		Version:   ver,
		PageCount: len(d.pages),
		Info:      meta,
		Pages:     structPages,
		Outlines:  outlines,
		Repairs:   f.Repairs(),
	}
	return d, nil
}

// COS returns the underlying *cos.File.
func (d *Document) COS() *cos.File {
	if d == nil {
		return nil
	}
	return d.file
}

// LoadCachedFont returns a previously loaded font instance for indirect object
// objID and font-feature profileMask, allowing multi-page documents to share
// parsed font tables across pages without re-inflating font streams.
func (d *Document) LoadCachedFont(objID int, profileMask uint32) (any, bool) {
	if d == nil || objID <= 0 {
		return nil, false
	}
	return d.fontCache.Load(fontCacheKey{objID: objID, profileMask: profileMask})
}

// StoreCachedFont caches a loaded font instance for indirect object objID and
// font-feature profileMask.
func (d *Document) StoreCachedFont(objID int, profileMask uint32, fn any) {
	if d == nil || objID <= 0 || fn == nil {
		return
	}
	d.fontCache.Store(fontCacheKey{objID: objID, profileMask: profileMask}, fn)
}

// Catalog returns the resolved root `/Catalog` dictionary.
func (d *Document) Catalog() cos.Dict {
	if d == nil {
		return cos.Dict{}
	}
	return d.catalog
}

// Structure returns the resolved document structure (including any lazy stream
// repairs recorded since Open).
func (d *Document) Structure() Structure {
	if d == nil {
		return Structure{}
	}
	st := d.structure
	if d.file != nil {
		st.Repairs = d.file.Repairs()
	}
	return st
}

// NumPages returns the number of pages in d.
func (d *Document) NumPages() int {
	if d == nil {
		return 0
	}
	return d.structure.PageCount
}

// PageDict returns the resolved `/Page` dictionary and effective `/Resources`
// dictionary for 1-indexed pageNum.
func (d *Document) PageDict(pageNum int) (pageDict cos.Dict, resources cos.Dict, objID int, ok bool) {
	if d == nil || pageNum < 1 || pageNum > len(d.pages) {
		return cos.Dict{}, cos.Dict{}, 0, false
	}
	p := d.pages[pageNum-1]
	return p.pageDict, p.resources, p.info.ObjectID, true
}

// PageContentStreams returns the ordered `*cos.Stream` objects making up
// 1-indexed pageNum's `/Contents` entry.
func (d *Document) PageContentStreams(ctx context.Context, pageNum int) ([]*cos.Stream, error) {
	if d == nil || pageNum < 1 || pageNum > len(d.pages) {
		return nil, fmt.Errorf("native/doc: page %d out of range", pageNum)
	}
	cVal, ok := d.pages[pageNum-1].pageDict.Get("Contents")
	if !ok {
		return nil, nil
	}
	resolved, err := d.file.Resolve(ctx, cVal)
	if err != nil {
		return nil, err
	}
	switch cv := resolved.(type) {
	case cos.Null:
		return nil, nil
	case *cos.Stream:
		return []*cos.Stream{cv}, nil
	case cos.Array:
		out := make([]*cos.Stream, 0, len(cv))
		for _, elem := range cv {
			ev, err := d.file.Resolve(ctx, elem)
			if err != nil {
				return nil, err
			}
			if _, isNull := ev.(cos.Null); isNull {
				continue
			}
			st, ok := ev.(*cos.Stream)
			if !ok {
				return nil, errors.New("native/doc: /Contents array element is not a stream")
			}
			out = append(out, st)
		}
		return out, nil
	default:
		return nil, errors.New("native/doc: /Contents must be a stream or array of streams")
	}
}

func (d *Document) walkPageTree(ctx context.Context, nodeVal cos.Value, inherited inheritedAttrs, visited map[int]bool, depth int) error {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return err
		}
	}
	if depth > d.budget.MaxDepth {
		return fmt.Errorf("native/doc: page tree depth exceeds MaxDepth=%d", d.budget.MaxDepth)
	}
	var objID int
	if ref, isRef := nodeVal.(cos.Ref); isRef {
		objID = ref.Obj
		if visited[objID] {
			return fmt.Errorf("native/doc: cycle detected in page tree at object %d", objID)
		}
		visited[objID] = true
		defer delete(visited, objID)
	}

	resolved, err := d.file.Resolve(ctx, nodeVal)
	if err != nil {
		return err
	}
	dict, ok := resolved.(cos.Dict)
	if !ok {
		return errors.New("native/doc: page tree node is not a dictionary")
	}

	cur := inherited
	if mbVal, ok := dict.Get("MediaBox"); ok {
		rv, err := d.file.Resolve(ctx, mbVal)
		if err != nil {
			return err
		}
		if _, isNull := rv.(cos.Null); !isNull {
			r, err := d.parseRect(ctx, rv)
			if err != nil {
				return err
			}
			rn := r.Normalize()
			if !rn.Empty() {
				cur.mediaBox = &rn
			}
		}
	}
	if cbVal, ok := dict.Get("CropBox"); ok {
		rv, err := d.file.Resolve(ctx, cbVal)
		if err != nil {
			return err
		}
		if _, isNull := rv.(cos.Null); !isNull {
			r, err := d.parseRect(ctx, rv)
			if err != nil {
				return err
			}
			rn := r.Normalize()
			if !rn.Empty() {
				cur.cropBox = &rn
			}
		}
	}
	if rotVal, ok := dict.Get("Rotate"); ok {
		rv, err := d.file.Resolve(ctx, rotVal)
		if err != nil {
			return err
		}
		if _, isNull := rv.(cos.Null); !isNull {
			ri, ok := cos.AsInt(rv)
			if !ok || ri%90 != 0 {
				return fmt.Errorf("native/doc: invalid /Rotate value %v", rv)
			}
			normRot := int(((ri % 360) + 360) % 360)
			cur.rotation = &normRot
		}
	}
	if resVal, ok := dict.Get("Resources"); ok {
		rv, err := d.file.Resolve(ctx, resVal)
		if err != nil {
			return err
		}
		if rDict, ok := rv.(cos.Dict); ok {
			cur.resources = rDict
		}
	}

	nodeType := dict.NameValue("Type")
	hasKids := dict.Has("Kids")

	if nodeType == "Pages" || (nodeType == "" && hasKids) {
		kidsVal, ok := dict.Get("Kids")
		if !ok {
			return errors.New("native/doc: /Pages node missing /Kids")
		}
		kidsResolved, err := d.file.Resolve(ctx, kidsVal)
		if err != nil {
			return err
		}
		kidsArr, ok := kidsResolved.(cos.Array)
		if !ok {
			return errors.New("native/doc: /Kids is not an array")
		}
		for _, kid := range kidsArr {
			if err := d.walkPageTree(ctx, kid, cur, visited, depth+1); err != nil {
				return err
			}
		}
		return nil
	}

	if nodeType != "Page" && nodeType != "" {
		return fmt.Errorf("native/doc: unexpected page tree node /Type /%s", nodeType)
	}
	if d.budget.MaxPages > 0 && len(d.pages) >= d.budget.MaxPages {
		return fmt.Errorf("native/doc: page count exceeds MaxPages=%d", d.budget.MaxPages)
	}

	mb := displaylist.Rect{X0: 0, Y0: 0, X1: 612, Y1: 792}
	if cur.mediaBox != nil {
		mb = *cur.mediaBox
	}
	cb := mb
	if cur.cropBox != nil {
		if inter := mb.Intersect(*cur.cropBox); !inter.Empty() {
			cb = inter
		}
	}
	rot := 0
	if cur.rotation != nil {
		rot = *cur.rotation
	}

	pageNum := len(d.pages) + 1
	if objID > 0 {
		d.pageByObjID[objID] = pageNum
	}
	d.pages = append(d.pages, resolvedPage{
		info: PageInfo{
			PageNum:  pageNum,
			ObjectID: objID,
			MediaBox: mb,
			CropBox:  cb,
			Rotation: rot,
		},
		pageDict:  dict,
		resources: cur.resources,
	})
	return nil
}

func (d *Document) parseRect(ctx context.Context, v cos.Value) (displaylist.Rect, error) {
	rv, err := d.file.Resolve(ctx, v)
	if err != nil {
		return displaylist.Rect{}, err
	}
	arr, ok := rv.(cos.Array)
	if !ok || len(arr) != 4 {
		return displaylist.Rect{}, errors.New("native/doc: rectangle must be a 4-element array")
	}
	var coords [4]float64
	for i := 0; i < 4; i++ {
		elem, err := d.file.Resolve(ctx, arr[i])
		if err != nil {
			return displaylist.Rect{}, err
		}
		fv, ok := cos.AsFloat(elem)
		if !ok {
			return displaylist.Rect{}, errors.New("native/doc: non-numeric rectangle coordinate")
		}
		coords[i] = fv
	}
	return displaylist.Rect{
		X0: coords[0],
		Y0: coords[1],
		X1: coords[2],
		Y1: coords[3],
	}, nil
}

func (d *Document) loadNamedDestinations(ctx context.Context) error {
	// 1. Legacy PDF 1.1 Catalog /Dests dictionary
	if destsVal, ok := d.catalog.Get("Dests"); ok {
		rv, err := d.file.Resolve(ctx, destsVal)
		if err != nil {
			return err
		}
		if dict, ok := rv.(cos.Dict); ok {
			for _, e := range dict.Entries {
				d.namedDests[string(e.Key)] = e.Val
			}
		}
	}

	// 2. PDF 1.2+ Catalog /Names -> /Dests name tree
	if namesVal, ok := d.catalog.Get("Names"); ok {
		rv, err := d.file.Resolve(ctx, namesVal)
		if err != nil {
			return err
		}
		if namesDict, ok := rv.(cos.Dict); ok {
			if destTreeVal, ok := namesDict.Get("Dests"); ok {
				visited := make(map[int]bool)
				if err := d.walkNameTree(ctx, destTreeVal, visited, 0); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func (d *Document) walkNameTree(ctx context.Context, nodeVal cos.Value, visited map[int]bool, depth int) error {
	if depth > d.budget.MaxDepth {
		return errors.New("native/doc: name tree exceeds MaxDepth")
	}
	if ref, isRef := nodeVal.(cos.Ref); isRef {
		if visited[ref.Obj] {
			return nil
		}
		visited[ref.Obj] = true
	}
	rv, err := d.file.Resolve(ctx, nodeVal)
	if err != nil {
		return err
	}
	dict, ok := rv.(cos.Dict)
	if !ok {
		return nil
	}
	if nVal, ok := dict.Get("Names"); ok {
		nResolved, err := d.file.Resolve(ctx, nVal)
		if err != nil {
			return err
		}
		if arr, ok := nResolved.(cos.Array); ok {
			for i := 0; i+1 < len(arr); i += 2 {
				if len(d.namedDests) >= d.budget.MaxObjects {
					break
				}
				kv, err := d.file.Resolve(ctx, arr[i])
				if err != nil {
					return err
				}
				switch ks := kv.(type) {
				case cos.String:
					d.namedDests[string(ks.Raw)] = arr[i+1]
					if txt := ks.Text(); txt != string(ks.Raw) {
						d.namedDests[txt] = arr[i+1]
					}
				case cos.Name:
					d.namedDests[string(ks)] = arr[i+1]
				}
			}
		}
	}
	if kidsVal, ok := dict.Get("Kids"); ok {
		kResolved, err := d.file.Resolve(ctx, kidsVal)
		if err != nil {
			return err
		}
		if arr, ok := kResolved.(cos.Array); ok {
			for _, kid := range arr {
				if err := d.walkNameTree(ctx, kid, visited, depth+1); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func (d *Document) resolveDestValue(ctx context.Context, v cos.Value, depth int) Dest {
	if depth > 8 || v == nil {
		return Dest{Kind: DestNone}
	}
	rv, err := d.file.Resolve(ctx, v)
	if err != nil {
		return Dest{Kind: DestNone}
	}
	switch dv := rv.(type) {
	case cos.Array:
		if len(dv) == 0 {
			return Dest{Kind: DestNone}
		}
		switch target := dv[0].(type) {
		case cos.Ref:
			if pnum, ok := d.pageByObjID[target.Obj]; ok {
				return Dest{Kind: DestPage, Page: pnum}
			}
		case cos.Int:
			idx := int(target)
			if idx >= 0 && idx < len(d.pages) {
				return Dest{Kind: DestPage, Page: idx + 1}
			}
		}
	case cos.Dict:
		if inner, ok := dv.Get("D"); ok {
			return d.resolveDestValue(ctx, inner, depth+1)
		}
	case cos.Name:
		if target, ok := d.namedDests[string(dv)]; ok {
			return d.resolveDestValue(ctx, target, depth+1)
		}
	case cos.String:
		if target, ok := d.namedDests[string(dv.Raw)]; ok {
			return d.resolveDestValue(ctx, target, depth+1)
		}
		if target, ok := d.namedDests[dv.Text()]; ok {
			return d.resolveDestValue(ctx, target, depth+1)
		}
	}
	return Dest{Kind: DestNone}
}

func (d *Document) resolveAction(ctx context.Context, actVal cos.Value) Dest {
	rv, err := d.file.Resolve(ctx, actVal)
	if err != nil {
		return Dest{Kind: DestNone}
	}
	act, ok := rv.(cos.Dict)
	if !ok {
		return Dest{Kind: DestNone}
	}
	switch act.NameValue("S") {
	case "GoTo":
		if destVal, ok := act.Get("D"); ok {
			return d.resolveDestValue(ctx, destVal, 0)
		}
	case "URI":
		if uriVal, ok := act.Get("URI"); ok {
			uv, err := d.file.Resolve(ctx, uriVal)
			if err == nil {
				if s, ok := uv.(cos.String); ok {
					return Dest{Kind: DestURI, URI: string(s.Raw)}
				}
			}
		}
	}
	return Dest{Kind: DestNone}
}

func (d *Document) extractPageLinks(ctx context.Context, pageDict cos.Dict) ([]Link, error) {
	annotsVal, ok := pageDict.Get("Annots")
	if !ok {
		return nil, nil
	}
	rv, err := d.file.Resolve(ctx, annotsVal)
	if err != nil {
		return nil, err
	}
	arr, ok := rv.(cos.Array)
	if !ok {
		return nil, nil
	}
	var links []Link
	for _, elem := range arr {
		if len(links) >= 2048 {
			break
		}
		ev, err := d.file.Resolve(ctx, elem)
		if err != nil {
			return nil, err
		}
		ad, ok := ev.(cos.Dict)
		if !ok || ad.NameValue("Subtype") != "Link" {
			continue
		}
		rectVal, ok := ad.Get("Rect")
		if !ok {
			continue
		}
		rect, err := d.parseRect(ctx, rectVal)
		if err != nil {
			continue
		}
		dest := Dest{Kind: DestNone}
		if dv, hasDest := ad.Get("Dest"); hasDest {
			dest = d.resolveDestValue(ctx, dv, 0)
		} else if av, hasAct := ad.Get("A"); hasAct {
			dest = d.resolveAction(ctx, av)
		}
		links = append(links, Link{
			Rect: rect.Normalize(),
			Dest: dest,
		})
	}
	return links, nil
}

func (d *Document) extractOutlines(ctx context.Context) ([]OutlineItem, error) {
	outVal, ok := d.catalog.Get("Outlines")
	if !ok {
		return nil, nil
	}
	rv, err := d.file.Resolve(ctx, outVal)
	if err != nil {
		return nil, err
	}
	rootDict, ok := rv.(cos.Dict)
	if !ok {
		return nil, nil
	}
	firstVal, ok := rootDict.Get("First")
	if !ok {
		return nil, nil
	}
	totalCount := 0
	return d.walkOutlineLevel(ctx, firstVal, 0, &totalCount)
}

func (d *Document) walkOutlineLevel(ctx context.Context, firstVal cos.Value, depth int, totalCount *int) ([]OutlineItem, error) {
	if depth > 32 {
		return nil, nil
	}
	var items []OutlineItem
	seen := make(map[int]bool)
	cur := firstVal

	for cur != nil && *totalCount < 4096 {
		if ctx != nil {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
		}
		if ref, isRef := cur.(cos.Ref); isRef {
			if seen[ref.Obj] {
				break
			}
			seen[ref.Obj] = true
		}
		rv, err := d.file.Resolve(ctx, cur)
		if err != nil {
			return nil, err
		}
		itemDict, ok := rv.(cos.Dict)
		if !ok {
			break
		}
		*totalCount++

		var title string
		if tVal, ok := itemDict.Get("Title"); ok {
			tv, err := d.file.Resolve(ctx, tVal)
			if err == nil {
				if s, ok := tv.(cos.String); ok {
					title = s.Text()
				}
			}
		}

		dest := Dest{Kind: DestNone}
		if dv, hasDest := itemDict.Get("Dest"); hasDest {
			dest = d.resolveDestValue(ctx, dv, 0)
		} else if av, hasAct := itemDict.Get("A"); hasAct {
			dest = d.resolveAction(ctx, av)
		}

		var children []OutlineItem
		if childFirst, hasChild := itemDict.Get("First"); hasChild {
			children, err = d.walkOutlineLevel(ctx, childFirst, depth+1, totalCount)
			if err != nil {
				return nil, err
			}
		}

		items = append(items, OutlineItem{
			Title:    title,
			Dest:     dest,
			Children: children,
		})

		nextVal, hasNext := itemDict.Get("Next")
		if !hasNext {
			break
		}
		cur = nextVal
	}
	return items, nil
}

func (d *Document) extractInfoMetadata(ctx context.Context) Metadata {
	infoVal, ok := d.file.Trailer().Get("Info")
	if !ok {
		return Metadata{}
	}
	rv, err := d.file.Resolve(ctx, infoVal)
	if err != nil {
		return Metadata{}
	}
	infoDict, ok := rv.(cos.Dict)
	if !ok {
		return Metadata{}
	}
	strField := func(key string) string {
		v, ok := infoDict.Get(key)
		if !ok {
			return ""
		}
		ev, err := d.file.Resolve(ctx, v)
		if err != nil {
			return ""
		}
		if s, ok := ev.(cos.String); ok {
			return s.Text()
		}
		return ""
	}
	return Metadata{
		Title:        strField("Title"),
		Author:       strField("Author"),
		Subject:      strField("Subject"),
		Keywords:     strField("Keywords"),
		Creator:      strField("Creator"),
		Producer:     strField("Producer"),
		CreationDate: strField("CreationDate"),
		ModDate:      strField("ModDate"),
	}
}

const maxMetadataStringBytes = 64 << 10

func clampAndSanitize(s string) string {
	if len(s) > maxMetadataStringBytes {
		s = s[:maxMetadataStringBytes]
	}
	return native.SanitizeForTerminal(s)
}

// Sanitized returns a deep copy of st with all untrusted PDF string fields
// (Info metadata, Outlines titles, Link/Outline URIs, and Repair log messages)
// scrubbed of C0/C1 control sequences, ANSI escapes, and Unicode Bidi overrides.
func (st Structure) Sanitized() Structure {
	out := Structure{
		Version:   clampAndSanitize(st.Version),
		PageCount: st.PageCount,
		Info: Metadata{
			Title:        clampAndSanitize(st.Info.Title),
			Author:       clampAndSanitize(st.Info.Author),
			Subject:      clampAndSanitize(st.Info.Subject),
			Keywords:     clampAndSanitize(st.Info.Keywords),
			Creator:      clampAndSanitize(st.Info.Creator),
			Producer:     clampAndSanitize(st.Info.Producer),
			CreationDate: clampAndSanitize(st.Info.CreationDate),
			ModDate:      clampAndSanitize(st.Info.ModDate),
		},
		Pages:    make([]PageInfo, len(st.Pages)),
		Outlines: sanitizeOutlines(st.Outlines),
	}
	if len(st.Repairs) > 0 {
		out.Repairs = make([]string, len(st.Repairs))
		for i, r := range st.Repairs {
			out.Repairs[i] = clampAndSanitize(r)
		}
	}
	for i, p := range st.Pages {
		cp := p
		if len(p.Links) > 0 {
			cp.Links = make([]Link, len(p.Links))
			for j, lk := range p.Links {
				cp.Links[j] = Link{
					Rect: lk.Rect,
					Dest: Dest{
						Kind: lk.Dest.Kind,
						Page: lk.Dest.Page,
						URI:  clampAndSanitize(lk.Dest.URI),
					},
				}
			}
		}
		out.Pages[i] = cp
	}
	return out
}

func sanitizeOutlines(in []OutlineItem) []OutlineItem {
	if len(in) == 0 {
		return nil
	}
	out := make([]OutlineItem, len(in))
	for i, it := range in {
		out[i] = OutlineItem{
			Title: clampAndSanitize(it.Title),
			Dest: Dest{
				Kind: it.Dest.Kind,
				Page: it.Dest.Page,
				URI:  clampAndSanitize(it.Dest.URI),
			},
			Children: sanitizeOutlines(it.Children),
		}
	}
	return out
}
