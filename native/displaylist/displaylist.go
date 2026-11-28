// Copyright (c) 2026 Neomantra Corp
// SPDX-License-Identifier: MIT

// Package displaylist defines the resolution-independent, plain-data output of
// ntpdf's content-stream interpreter.
//
// A Page display list captures every vector fill, stroke, clip scope, placed
// glyph run, sampled image, shading, and transparency group in PDF page-space
// points (1/72 inch), annotated with exact content-stream source provenance so
// rasterization, text extraction, TTY cell projection, NT3D panels, and
// `ntpdf-conform trace` all consume the same immutable data structure.
package displaylist

import (
	"fmt"
	"io"
	"math"
	"strings"
)

// Point is a 2D coordinate in PDF user/page space (points, 1/72 inch).
type Point struct {
	X float64 `json:"x"`
	Y float64 `json:"y"`
}

// Rect is an axis-aligned rectangle [X0, Y0, X1, Y1] in PDF points.
type Rect struct {
	X0 float64 `json:"x0"`
	Y0 float64 `json:"y0"`
	X1 float64 `json:"x1"`
	Y1 float64 `json:"y1"`
}

// Normalize returns r with X0 <= X1 and Y0 <= Y1.
func (r Rect) Normalize() Rect {
	if r.X0 > r.X1 {
		r.X0, r.X1 = r.X1, r.X0
	}
	if r.Y0 > r.Y1 {
		r.Y0, r.Y1 = r.Y1, r.Y0
	}
	return r
}

func (r Rect) Width() float64  { return math.Abs(r.X1 - r.X0) }
func (r Rect) Height() float64 { return math.Abs(r.Y1 - r.Y0) }
func (r Rect) Empty() bool     { return r.Width() <= 0 || r.Height() <= 0 }

// Intersect returns the normalized intersection of r and o, or a zero Rect if disjoint.
func (r Rect) Intersect(o Rect) Rect {
	a, b := r.Normalize(), o.Normalize()
	x0 := max(a.X0, b.X0)
	y0 := max(a.Y0, b.Y0)
	x1 := min(a.X1, b.X1)
	y1 := min(a.Y1, b.Y1)
	if x1 <= x0 || y1 <= y0 {
		return Rect{}
	}
	return Rect{X0: x0, Y0: y0, X1: x1, Y1: y1}
}

// Matrix is a 2D affine transformation [a, b, c, d, e, f] mapping
// (x, y) -> (a*x + c*y + e, b*x + d*y + f), matching ISO 32000-2 §8.3.3.
type Matrix [6]float64

// Identity returns the identity affine matrix [1, 0, 0, 1, 0, 0].
func Identity() Matrix { return Matrix{1, 0, 0, 1, 0, 0} }

// Mul returns pre * m (pre-concatenating pre onto m, as PDF `cm` does).
func (m Matrix) Mul(pre Matrix) Matrix {
	return Matrix{
		pre[0]*m[0] + pre[1]*m[2],
		pre[0]*m[1] + pre[1]*m[3],
		pre[2]*m[0] + pre[3]*m[2],
		pre[2]*m[1] + pre[3]*m[3],
		pre[4]*m[0] + pre[5]*m[2] + m[4],
		pre[4]*m[1] + pre[5]*m[3] + m[5],
	}
}

// Transform applies m to point p.
func (m Matrix) Transform(p Point) Point {
	return Point{
		X: m[0]*p.X + m[2]*p.Y + m[4],
		Y: m[1]*p.X + m[3]*p.Y + m[5],
	}
}

// SourceSpan records the content-stream provenance of a display-list Item.
type SourceSpan struct {
	StreamObj    int      `json:"stream_obj"`              // Indirect object ID of the stream (0 if inline/synthetic)
	OpIndex      int      `json:"op_index"`                // 0-based operator index within StreamObj
	ByteOffset   int64    `json:"byte_offset"`             // Byte offset inside the decoded stream
	Operator     string   `json:"operator"`                // PDF content-stream operator name (e.g. "f", "S", "Tj", "Do")
	XObjectStack []string `json:"xobject_stack,omitempty"` // Enclosing Form/Pattern resource chain, outer-first
}

func (s SourceSpan) String() string {
	loc := fmt.Sprintf("obj:%d+%d#%d", s.StreamObj, s.ByteOffset, s.OpIndex)
	if len(s.XObjectStack) > 0 {
		loc = strings.Join(s.XObjectStack, "/") + "@" + loc
	}
	if s.Operator != "" {
		return loc + " " + s.Operator
	}
	return loc
}

// Color holds a resolved sRGB triple in [0, 1] alongside the original PDF
// colour-space name and components for colour-managed or spot-aware surfaces.
type Color struct {
	R              float32   `json:"r"`
	G              float32   `json:"g"`
	B              float32   `json:"b"`
	Space          string    `json:"space,omitempty"`
	OrigComponents []float32 `json:"orig_components,omitempty"`
}

// PaintKind distinguishes solid colour fills/strokes from pattern and shading paints.
type PaintKind string

const (
	PaintSolid   PaintKind = "solid"
	PaintPattern PaintKind = "pattern"
	PaintShading PaintKind = "shading"
)

// Paint describes how a filled path, stroke, or glyph is coloured.
type Paint struct {
	Kind    PaintKind      `json:"kind"`
	Color   Color          `json:"color"`
	Alpha   float32        `json:"alpha"` // Constant alpha (ca / CA) in [0, 1]
	Pattern *TilingPattern `json:"pattern,omitempty"`
	Shading *Shading       `json:"shading,omitempty"`
}

// FillRule selects the winding rule for path fills and clips (ISO 32000-2 §8.5.3.3).
type FillRule uint8

const (
	FillNonZero FillRule = iota
	FillEvenOdd
)

func (r FillRule) String() string {
	if r == FillEvenOdd {
		return "evenodd"
	}
	return "nonzero"
}

// LineCap specifies stroke endpoint caps (ISO 32000-2 §8.4.3.3).
type LineCap uint8

const (
	CapButt   LineCap = 0
	CapRound  LineCap = 1
	CapSquare LineCap = 2
)

// LineJoin specifies stroke corner joins (ISO 32000-2 §8.4.3.4).
type LineJoin uint8

const (
	JoinMiter LineJoin = 0
	JoinRound LineJoin = 1
	JoinBevel LineJoin = 2
)

// StrokeStyle captures PDF stroke state parameters (ISO 32000-2 §8.4.3).
type StrokeStyle struct {
	Width      float64   `json:"width"`
	Cap        LineCap   `json:"cap"`
	Join       LineJoin  `json:"join"`
	MiterLimit float64   `json:"miter_limit"`
	DashArray  []float64 `json:"dash_array,omitempty"`
	DashPhase  float64   `json:"dash_phase,omitempty"`
}

// BlendMode enumerates ISO 32000-2 §11.3.5 separable and non-separable blend modes.
type BlendMode string

const (
	BlendNormal     BlendMode = "Normal"
	BlendMultiply   BlendMode = "Multiply"
	BlendScreen     BlendMode = "Screen"
	BlendOverlay    BlendMode = "Overlay"
	BlendDarken     BlendMode = "Darken"
	BlendLighten    BlendMode = "Lighten"
	BlendColorDodge BlendMode = "ColorDodge"
	BlendColorBurn  BlendMode = "ColorBurn"
	BlendHardLight  BlendMode = "HardLight"
	BlendSoftLight  BlendMode = "SoftLight"
	BlendDifference BlendMode = "Difference"
	BlendExclusion  BlendMode = "Exclusion"
	BlendHue        BlendMode = "Hue"
	BlendSaturation BlendMode = "Saturation"
	BlendColor      BlendMode = "Color"
	BlendLuminosity BlendMode = "Luminosity"
)

// PathVerb encodes a vector path segment command.
type PathVerb uint8

const (
	VerbMoveTo  PathVerb = iota // Consumes 1 Point
	VerbLineTo                  // Consumes 1 Point
	VerbQuadTo                  // Consumes 2 Points (ctrl, end)
	VerbCubicTo                 // Consumes 3 Points (ctrl1, ctrl2, end)
	VerbClose                   // Consumes 0 Points
)

// Path is a flat, allocation-friendly sequence of vector subpaths.
type Path struct {
	Verbs  []PathVerb `json:"verbs"`
	Points []Point    `json:"points"`
}

func (p *Path) MoveTo(pt Point) {
	p.Verbs = append(p.Verbs, VerbMoveTo)
	p.Points = append(p.Points, pt)
}

func (p *Path) LineTo(pt Point) {
	p.Verbs = append(p.Verbs, VerbLineTo)
	p.Points = append(p.Points, pt)
}

func (p *Path) QuadTo(ctrl, end Point) {
	p.Verbs = append(p.Verbs, VerbQuadTo)
	p.Points = append(p.Points, ctrl, end)
}

func (p *Path) CubicTo(c1, c2, end Point) {
	p.Verbs = append(p.Verbs, VerbCubicTo)
	p.Points = append(p.Points, c1, c2, end)
}

func (p *Path) Close() {
	p.Verbs = append(p.Verbs, VerbClose)
}

func (p *Path) AddRect(x, y, w, h float64) {
	p.MoveTo(Point{X: x, Y: y})
	p.LineTo(Point{X: x + w, Y: y})
	p.LineTo(Point{X: x + w, Y: y + h})
	p.LineTo(Point{X: x, Y: y + h})
	p.Close()
}

// TextRenderMode corresponds to PDF operator `Tr` (ISO 32000-2 §9.3.6).
type TextRenderMode uint8

const (
	TextFill           TextRenderMode = 0
	TextStroke         TextRenderMode = 1
	TextFillStroke     TextRenderMode = 2
	TextInvisible      TextRenderMode = 3
	TextFillClip       TextRenderMode = 4
	TextStrokeClip     TextRenderMode = 5
	TextFillStrokeClip TextRenderMode = 6
	TextClipOnly       TextRenderMode = 7
)

// FontRef identifies a parsed font program used by a GlyphRun so backends can
// cache glyph masks keyed by (FontID, GID, subpixel) without duplicating font bytes.
type FontRef struct {
	ID         string `json:"id"`          // Stable per-document font key (e.g. "obj:12" or "std14:Helvetica")
	BaseFont   string `json:"base_font"`   // PDF /BaseFont name
	Subtype    string `json:"subtype"`     // "TrueType", "Type1", "Type1C", "CIDFontType0", "CIDFontType2", "Type3"
	Standard14 string `json:"standard_14"` // Canonical Standard-14 name when substituted, else ""
	UnitsPerEm uint16 `json:"upem"`
}

// PlacedGlyph is a single positioned glyph within a GlyphRun.
type PlacedGlyph struct {
	GID      uint32 `json:"gid"`                 // Font glyph index (never rune)
	CharCode uint32 `json:"char_code"`           // Raw PDF character code or CID
	Unicode  string `json:"unicode,omitempty"`   // Resolved Unicode string (via ToUnicode / Encoding)
	Origin   Point  `json:"origin"`              // Baseline origin in page space
	Advance  Point  `json:"advance"`             // Displacement vector in page space
	BBox     Rect   `json:"bbox"`                // Tight or metric glyph box in page space
	Outline  *Path  `json:"outline,omitempty"`   // Glyph outline in font units (or user units for Type 3)
	Type3Ops []Item `json:"type3_ops,omitempty"` // Sub-display-list when Subtype == "Type3"
}

// FillPath paints the interior of Path.
type FillPath struct {
	Path     Path          `json:"path"`
	Rule     FillRule      `json:"rule"`
	CTM      Matrix        `json:"ctm"`
	Paint    Paint         `json:"paint"`
	Blend    BlendMode     `json:"blend"`
	AIS      bool          `json:"ais,omitempty"`
	SoftMask *SoftMaskSpec `json:"soft_mask,omitempty"`
}

// StrokePath strokes Path with Stroke parameters.
type StrokePath struct {
	Path     Path          `json:"path"`
	Stroke   StrokeStyle   `json:"stroke"`
	CTM      Matrix        `json:"ctm"`
	Paint    Paint         `json:"paint"`
	Blend    BlendMode     `json:"blend"`
	AIS      bool          `json:"ais,omitempty"`
	SoftMask *SoftMaskSpec `json:"soft_mask,omitempty"`
}

// ClipScope pushes an intersected clipping path onto the active clip stack until
// a matching ItemPopClip, or updates the current scope's clip mask in-place when
// InPlace is true (because an earlier clip was already pushed in the same q/Q scope).
type ClipScope struct {
	Path    Path     `json:"path"`
	Rule    FillRule `json:"rule"`
	CTM     Matrix   `json:"ctm"`
	InPlace bool     `json:"in_place,omitempty"`
}

// GlyphRun is a contiguous positioned run of glyphs sharing font and paint state.
type GlyphRun struct {
	Font        FontRef        `json:"font"`
	FontSize    float64        `json:"font_size"`
	RenderMode  TextRenderMode `json:"render_mode"`
	CTM         Matrix         `json:"ctm"`
	TextMatrix  Matrix         `json:"text_matrix"`
	Fill        Paint          `json:"fill"`
	Stroke      Paint          `json:"stroke"`
	StrokeStyle StrokeStyle    `json:"stroke_style"`
	Blend       BlendMode      `json:"blend"`
	AIS         bool           `json:"ais,omitempty"`
	SoftMask    *SoftMaskSpec  `json:"soft_mask,omitempty"`
	Glyphs      []PlacedGlyph  `json:"glyphs"`
	Unicode     string         `json:"unicode"`
	BBox        Rect           `json:"bbox"` // Union bounding box in page space
}

// SampledImage holds decoded sRGB/RGBA pixels (or 1-channel stencil/alpha mask)
// prior to device-resolution affine resampling.
type SampledImage struct {
	ID          string `json:"id"`
	Width       int    `json:"width"`
	Height      int    `json:"height"`
	Pix         []byte `json:"-"` // Packed 4-byte non-premultiplied RGBA (or 1-byte Alpha when IsMask)
	Stride      int    `json:"stride"`
	Interpolate bool   `json:"interpolate"`
	IsMask      bool   `json:"is_mask"`
}

// ImageDraw paints a sampled image or stencil mask mapped from unit square [0,1]^2 by CTM.
type ImageDraw struct {
	Image       *SampledImage `json:"image"`
	SoftMask    *SampledImage `json:"soft_mask,omitempty"`
	GStateSMask *SoftMaskSpec `json:"gstate_smask,omitempty"`
	CTM         Matrix        `json:"ctm"`
	MaskFill    Paint         `json:"mask_fill"` // Used when Image.IsMask is true
	Alpha       float32       `json:"alpha"`
	Blend       BlendMode     `json:"blend"`
	AIS         bool          `json:"ais,omitempty"`
}

// TilingPattern describes a PDF /PatternType 1 cell display list.
type TilingPattern struct {
	ID        string  `json:"id"`
	Coloured  bool    `json:"coloured"` // PaintType 1 (coloured) vs 2 (uncoloured)
	BBox      Rect    `json:"bbox"`
	XStep     float64 `json:"x_step"`
	YStep     float64 `json:"y_step"`
	Matrix    Matrix  `json:"matrix"` // Maps pattern space to page space
	CellItems []Item  `json:"cell_items"`
}

// ShadingTriangle is a single Gouraud-interpolated triangle in shading space
// emitted for mesh shadings (ShadingType 4, 5, 6, and subdivided 7).
type ShadingTriangle struct {
	Pts    [3]Point `json:"pts"`
	Colors [3]Color `json:"colors"`
}

// Shading describes a PDF /PatternType 2 / `sh` procedural gradient or mesh.
type Shading struct {
	ShadingType int               `json:"shading_type"` // 1..7
	ColorSpace  string            `json:"color_space"`
	Background  *Color            `json:"background,omitempty"`
	BBox        *Rect             `json:"bbox,omitempty"`
	AntiAlias   bool              `json:"anti_alias"`
	Matrix      Matrix            `json:"matrix"`           // Type 1 domain->target matrix or Pattern /Matrix
	UsePatternM bool              `json:"use_pattern_mat"`  // True when painted via PatternType 2 (Matrix maps to page space)
	Coords      []float64         `json:"coords,omitempty"` // Axial [x0 y0 x1 y1] or Radial [x0 y0 r0 x1 y1 r1]
	Domain      [4]float64        `json:"domain"`           // [t0, t1] for Types 2/3; [xmin, xmax, ymin, ymax] for Type 1
	Extend      [2]bool           `json:"extend"`
	Stops       []Color           `json:"stops,omitempty"` // Pre-sampled 1D colour ramp (Types 2 & 3)
	GridW       int               `json:"grid_w,omitempty"`
	GridH       int               `json:"grid_h,omitempty"`
	GridColors  []Color           `json:"grid_colors,omitempty"` // Pre-sampled 2D grid (Type 1)
	Triangles   []ShadingTriangle `json:"triangles,omitempty"`   // Gouraud triangles (Types 4, 5, 6, 7)
}

// ShadingDraw paints a Shading clipped to the current clip stack.
type ShadingDraw struct {
	Shading  *Shading      `json:"shading"`
	CTM      Matrix        `json:"ctm"`
	Alpha    float32       `json:"alpha"`
	Blend    BlendMode     `json:"blend"`
	AIS      bool          `json:"ais,omitempty"`
	SoftMask *SoftMaskSpec `json:"soft_mask,omitempty"`
}

// SoftMaskSpec describes a graphics-state /SMask (/Alpha or /Luminosity) group.
type SoftMaskSpec struct {
	Subtype  string  `json:"subtype"` // "Alpha" or "Luminosity"
	Backdrop *Color  `json:"backdrop,omitempty"`
	TRLut    []uint8 `json:"-"` // Optional 256-entry transfer function LUT
	Group    *Group  `json:"group"`
}

// Group represents a transparency group (/S /Transparency) containing nested Items.
type Group struct {
	BBox       Rect          `json:"bbox"`
	CTM        Matrix        `json:"ctm"`
	Isolated   bool          `json:"isolated"`
	Knockout   bool          `json:"knockout"`
	ColorSpace string        `json:"color_space,omitempty"`
	Alpha      float32       `json:"alpha"`
	Blend      BlendMode     `json:"blend"`
	AIS        bool          `json:"ais,omitempty"`
	SoftMask   *SoftMaskSpec `json:"soft_mask,omitempty"`
	Items      []Item        `json:"items"`
}

// ItemKind identifies the concrete payload stored in an Item.
type ItemKind string

const (
	ItemFillPath   ItemKind = "fill-path"
	ItemStrokePath ItemKind = "stroke-path"
	ItemPushClip   ItemKind = "push-clip"
	ItemPopClip    ItemKind = "pop-clip"
	ItemGlyphRun   ItemKind = "glyph-run"
	ItemImage      ItemKind = "image"
	ItemShading    ItemKind = "shading"
	ItemGroup      ItemKind = "transparency-group"
)

// Item is one tagged instruction in a Page display list. Exactly one pointer
// field (matching Kind) is non-nil, except for ItemPopClip which carries no payload.
type Item struct {
	Kind   ItemKind    `json:"kind"`
	Source SourceSpan  `json:"source"`
	Fill   *FillPath   `json:"fill,omitempty"`
	Stroke *StrokePath `json:"stroke,omitempty"`
	Clip   *ClipScope  `json:"clip,omitempty"`
	Glyphs *GlyphRun   `json:"glyphs,omitempty"`
	Image  *ImageDraw  `json:"image,omitempty"`
	Shade  *ShadingDraw `json:"shade,omitempty"`
	Group  *Group      `json:"group,omitempty"`
}

// Page is the complete resolution-independent display list for a single 1-indexed PDF page.
type Page struct {
	PageNum  int    `json:"page_num"`
	MediaBox Rect   `json:"media_box"`
	CropBox  Rect   `json:"crop_box"`
	Rotation int    `json:"rotation"` // Clockwise degrees: 0, 90, 180, or 270
	Items    []Item `json:"items"`
}

// EffectiveBox returns the visible page box prior to /Rotate (CropBox intersected
// with MediaBox when CropBox is non-empty, otherwise MediaBox).
func (p Page) EffectiveBox() Rect {
	mb := p.MediaBox.Normalize()
	if p.CropBox.Empty() {
		return mb
	}
	inter := mb.Intersect(p.CropBox)
	if inter.Empty() {
		return mb
	}
	return inter
}

// RotatedSizePoints returns the post-rotation width and height of the page in PDF points.
func (p Page) RotatedSizePoints() (wPt, hPt float64) {
	eb := p.EffectiveBox()
	wPt, hPt = eb.Width(), eb.Height()
	if ((p.Rotation%360)+360)%360 == 90 || ((p.Rotation%360)+360)%360 == 270 {
		wPt, hPt = hPt, wPt
	}
	return wPt, hPt
}

// FormatTrace writes a deterministic, human-readable trace of the display list
// and each item's content-stream operator provenance to w (used by `ntpdf-conform trace`).
func (p Page) FormatTrace(w io.Writer) error {
	eb := p.EffectiveBox()
	if _, err := fmt.Fprintf(w, "Page %d  MediaBox=[%.2f %.2f %.2f %.2f]  EffectiveBox=[%.2f %.2f %.2f %.2f]  Rotate=%d  Items=%d\n",
		p.PageNum, p.MediaBox.X0, p.MediaBox.Y0, p.MediaBox.X1, p.MediaBox.Y1,
		eb.X0, eb.Y0, eb.X1, eb.Y1, p.Rotation, len(p.Items)); err != nil {
		return err
	}
	return formatItems(w, p.Items, 1)
}

func formatItems(w io.Writer, items []Item, indent int) error {
	pad := strings.Repeat("  ", indent)
	for i, it := range items {
		prefix := fmt.Sprintf("%s[%04d] %-18s (%s)", pad, i, it.Kind, it.Source.String())
		var detail string
		switch it.Kind {
		case ItemFillPath:
			if it.Fill != nil {
				detail = fmt.Sprintf("rule=%s verbs=%d alpha=%.2f rgb=(%.3f,%.3f,%.3f)",
					it.Fill.Rule, len(it.Fill.Path.Verbs), it.Fill.Paint.Alpha,
					it.Fill.Paint.Color.R, it.Fill.Paint.Color.G, it.Fill.Paint.Color.B)
			}
		case ItemStrokePath:
			if it.Stroke != nil {
				detail = fmt.Sprintf("w=%.2f verbs=%d dashes=%v alpha=%.2f rgb=(%.3f,%.3f,%.3f)",
					it.Stroke.Stroke.Width, len(it.Stroke.Path.Verbs), it.Stroke.Stroke.DashArray,
					it.Stroke.Paint.Alpha, it.Stroke.Paint.Color.R, it.Stroke.Paint.Color.G, it.Stroke.Paint.Color.B)
			}
		case ItemPushClip:
			if it.Clip != nil {
				detail = fmt.Sprintf("rule=%s verbs=%d", it.Clip.Rule, len(it.Clip.Path.Verbs))
			}
		case ItemPopClip:
			detail = "restore clip"
		case ItemGlyphRun:
			if it.Glyphs != nil {
				detail = fmt.Sprintf("font=%q size=%.2f glyphs=%d text=%q bbox=[%.2f %.2f %.2f %.2f]",
					it.Glyphs.Font.BaseFont, it.Glyphs.FontSize, len(it.Glyphs.Glyphs),
					it.Glyphs.Unicode, it.Glyphs.BBox.X0, it.Glyphs.BBox.Y0, it.Glyphs.BBox.X1, it.Glyphs.BBox.Y1)
			}
		case ItemImage:
			if it.Image != nil && it.Image.Image != nil {
				detail = fmt.Sprintf("%dx%d mask=%v smask=%v alpha=%.2f",
					it.Image.Image.Width, it.Image.Image.Height, it.Image.Image.IsMask,
					it.Image.SoftMask != nil, it.Image.Alpha)
			}
		case ItemShading:
			if it.Shade != nil && it.Shade.Shading != nil {
				detail = fmt.Sprintf("type=%d space=%s", it.Shade.Shading.ShadingType, it.Shade.Shading.ColorSpace)
			}
		case ItemGroup:
			if it.Group != nil {
				detail = fmt.Sprintf("isolated=%v knockout=%v blend=%s items=%d",
					it.Group.Isolated, it.Group.Knockout, it.Group.Blend, len(it.Group.Items))
			}
		}
		if detail != "" {
			if _, err := fmt.Fprintf(w, "%s  %s\n", prefix, detail); err != nil {
				return err
			}
		} else {
			if _, err := fmt.Fprintf(w, "%s\n", prefix); err != nil {
				return err
			}
		}
		if it.Kind == ItemGroup && it.Group != nil && len(it.Group.Items) > 0 {
			if err := formatItems(w, it.Group.Items, indent+1); err != nil {
				return err
			}
		}
	}
	return nil
}
