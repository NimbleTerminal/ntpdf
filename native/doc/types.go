// Copyright (c) 2026 Neomantra Corp
// SPDX-License-Identifier: MIT

// Package doc resolves the high-level PDF document structure (Catalog, Page
// Tree, inherited page attributes and resources, Document Outlines, named
// destinations, and Link annotations) on top of native/cos.
package doc

import (
	"nimbleterminal.dev/ntpdf/native/displaylist"
)

// DestKind identifies the target kind of an outline item or link annotation.
type DestKind string

const (
	DestNone DestKind = "none"
	DestPage DestKind = "page" // 1-indexed internal page target
	DestURI  DestKind = "uri"  // External URI action (/S /URI)
)

// Dest describes a resolved navigation target (ISO 32000-2 §12.3.2, §12.6.4).
type Dest struct {
	Kind DestKind `json:"kind"`
	Page int      `json:"page,omitempty"` // 1-indexed target page when Kind == DestPage
	URI  string   `json:"uri,omitempty"`  // Target URI when Kind == DestURI
}

// OutlineItem is a node in the hierarchical document outline tree (/Outlines,
// ISO 32000-2 §12.3.3).
type OutlineItem struct {
	Title    string        `json:"title"`
	Dest     Dest          `json:"dest"`
	Children []OutlineItem `json:"children,omitempty"`
}

// Link is a resolved /Subtype /Link annotation on a page (ISO 32000-2 §12.5.6.5).
type Link struct {
	Rect displaylist.Rect `json:"rect"` // Normalized [X0, Y0, X1, Y1] in page space
	Dest Dest             `json:"dest"`
}

// Metadata holds normalized trailer /Info strings.
type Metadata struct {
	Title        string `json:"title,omitempty"`
	Author       string `json:"author,omitempty"`
	Subject      string `json:"subject,omitempty"`
	Keywords     string `json:"keywords,omitempty"`
	Creator      string `json:"creator,omitempty"`
	Producer     string `json:"producer,omitempty"`
	CreationDate string `json:"creation_date,omitempty"`
	ModDate      string `json:"mod_date,omitempty"`
}

// PageInfo holds resolved structural attributes for a single 1-indexed page.
type PageInfo struct {
	PageNum       int              `json:"page_num"` // 1-indexed
	ObjectID      int              `json:"object_id"`
	MediaBox      displaylist.Rect `json:"media_box"`
	MediaBoxUnset bool             `json:"media_box_unset,omitempty"` // Set by PDFium oracle when leaf /MediaBox is inherited and masked by leaf /CropBox
	CropBox       displaylist.Rect `json:"crop_box"`                  // Effective CropBox (MediaBox ∩ CropBox)
	Rotation      int              `json:"rotation"`                  // Normalized to 0, 90, 180, or 270
	Links         []Link           `json:"links,omitempty"`
}

// Structure summarizes the document-level and per-page structural properties
// compared against the conformance oracle.
type Structure struct {
	Version   string        `json:"version"`
	PageCount int           `json:"page_count"`
	Info      Metadata      `json:"info"`
	Pages     []PageInfo    `json:"pages"`
	Outlines  []OutlineItem `json:"outlines,omitempty"`
	Repairs   []string      `json:"repairs,omitempty"`
}
