// Copyright (c) 2026 Neomantra Corp
// SPDX-License-Identifier: MIT

// Package inventory walks a PDF's COS object graph and content streams without
// rendering, reporting every PDF feature used along with counts and locations.
//
// It serves two roles:
//  1. Preflight sanity check (e.g. for ntmediabox / host policy inspection).
//  2. Upfront capability check consulted by the native renderer before drawing
//     a page, guaranteeing declines happen cleanly up front rather than mid-page.
package inventory

import "nimbleterminal.dev/ntpdf/native"

// Location pinpoints where a feature was observed inside a PDF document.
type Location struct {
	Page     int    `json:"page,omitempty"`      // 1-indexed page number (0 for document-wide objects)
	ObjectID int    `json:"object_id,omitempty"` // Indirect object number (0 for trailer/header/inline)
	Context  string `json:"context,omitempty"`   // Short diagnostic context (e.g. "Filter", "Op:Tj", "Annot/Link")
}

// FeatureUsage records occurrences of a single native.Feature.
type FeatureUsage struct {
	Feature   native.Feature `json:"feature"`
	Count     int            `json:"count"`
	Locations []Location     `json:"locations,omitempty"` // Bounded sample of locations (up to MaxLocationsPerFeature)
}

// PageReport summarizes features used by a single 1-indexed page.
type PageReport struct {
	PageNum  int            `json:"page_num"`
	Features []FeatureUsage `json:"features,omitempty"`
}

// FeatureNames returns the sorted list of distinct features on this page.
func (p PageReport) FeatureNames() []native.Feature {
	out := make([]native.Feature, 0, len(p.Features))
	for _, u := range p.Features {
		out = append(out, u.Feature)
	}
	return native.NormalizeFeatures(out)
}

// Report is the complete feature inventory for a PDF document.
type Report struct {
	PageCount int            `json:"page_count"`
	Document  []FeatureUsage `json:"document,omitempty"` // Union of document-wide + all per-page features
	Pages     []PageReport   `json:"pages,omitempty"`
	Repairs   []string       `json:"repairs,omitempty"`
}

// Has reports whether Report observed f anywhere in the document.
func (r *Report) Has(f native.Feature) bool {
	if r == nil {
		return false
	}
	for _, u := range r.Document {
		if u.Feature == f && u.Count > 0 {
			return true
		}
	}
	return false
}

// FeatureNames returns the sorted list of all distinct features observed in the document.
func (r *Report) FeatureNames() []native.Feature {
	if r == nil {
		return nil
	}
	out := make([]native.Feature, 0, len(r.Document))
	for _, u := range r.Document {
		if u.Count > 0 {
			out = append(out, u.Feature)
		}
	}
	return native.NormalizeFeatures(out)
}

// DeclinedForPage returns all features required to render 1-indexed pageNum that
// are either unsupported by the native renderer or disallowed by profile.
func (r *Report) DeclinedForPage(pageNum int, profile native.Profile) []native.Feature {
	if r == nil {
		return []native.Feature{native.FeatureXRefTable}
	}
	var declined []native.Feature

	// Check document-wide features that block loading/decryption or violate active-content policy.
	for _, u := range r.Document {
		info, ok := native.Lookup(u.Feature)
		if !ok {
			declined = append(declined, u.Feature)
			continue
		}
		if profile.RefuseActiveContent && info.Gate == native.GateForbidden {
			declined = append(declined, u.Feature)
			continue
		}
		// Document-level structural/filter/crypt features used to open the file must be supported & allowed.
		if info.Stage == 1 || u.Feature == native.FeatureBrokenXRef || u.Feature == native.FeatureRepair || u.Feature == native.FeatureCryptPubKey || u.Feature == native.FeatureXFA {
			if !profile.SupportsAndAllows(u.Feature) {
				declined = append(declined, u.Feature)
			}
		}
	}

	if pageNum >= 1 && pageNum <= len(r.Pages) {
		for _, u := range r.Pages[pageNum-1].Features {
			info, ok := native.Lookup(u.Feature)
			if !ok {
				declined = append(declined, u.Feature)
				continue
			}
			if !profile.AllowsFeature(u.Feature) {
				declined = append(declined, u.Feature)
				continue
			}
			if info.AffectPage && info.Status != native.StatusSupported {
				declined = append(declined, u.Feature)
			}
		}
	}
	return native.NormalizeFeatures(declined)
}
