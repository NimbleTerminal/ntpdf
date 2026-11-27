// Copyright (c) 2026 Neomantra Corp
// SPDX-License-Identifier: MIT

package native

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"time"
)

// Default resource budgets applied when a Budget field is zero.
const (
	DefaultMaxFileBytes     int64         = 256 << 20        // 256 MiB input file size
	DefaultMaxObjects       int           = 250_000          // maximum indirect objects in xref/body
	DefaultMaxPages         int           = 10_000           // maximum pages in page tree
	DefaultMaxStreamBytes   int64         = 64 << 20         // 64 MiB per decoded stream
	DefaultMaxInflatedBytes int64         = 512 << 20        // 512 MiB total decoded stream bytes
	DefaultMaxDepth         int           = 64               // maximum nesting depth (containers, page tree, Form XObjects, patterns)
	DefaultMaxImagePixels   int64         = 100_000_000      // 100 MP per image or rasterized page
	DefaultMaxOperators     int           = 1_000_000        // maximum content-stream operators per page
	DefaultTimeout          time.Duration = 15 * time.Second // wall-clock budget per operation
)

// Budget bounds every file-controlled loop and allocation in the native parser,
// filter pipeline, inventory walker, content interpreter, and rasterizer.
//
// Zero-valued fields resolve to the conservative defaults above; negative
// values disable that individual cap (only for trusted local callers; worker
// sessions clamp against serving limits).
type Budget struct {
	MaxFileBytes     int64         `json:"max-file-bytes,omitempty"`
	MaxObjects       int           `json:"max-objects,omitempty"`
	MaxPages         int           `json:"max-pages,omitempty"`
	MaxStreamBytes   int64         `json:"max-stream-bytes,omitempty"`
	MaxInflatedBytes int64         `json:"max-inflated-bytes,omitempty"`
	MaxDepth         int           `json:"max-depth,omitempty"`
	MaxImagePixels   int64         `json:"max-image-pixels,omitempty"`
	MaxOperators     int           `json:"max-operators,omitempty"`
	Timeout          time.Duration `json:"timeout,omitempty"`
}

// Effective returns a copy of b with zero fields filled from package defaults.
func (b Budget) Effective() Budget {
	if b.MaxFileBytes == 0 {
		b.MaxFileBytes = DefaultMaxFileBytes
	}
	if b.MaxObjects == 0 {
		b.MaxObjects = DefaultMaxObjects
	}
	if b.MaxPages == 0 {
		b.MaxPages = DefaultMaxPages
	}
	if b.MaxStreamBytes == 0 {
		b.MaxStreamBytes = DefaultMaxStreamBytes
	}
	if b.MaxInflatedBytes == 0 {
		b.MaxInflatedBytes = DefaultMaxInflatedBytes
	}
	if b.MaxDepth == 0 {
		b.MaxDepth = DefaultMaxDepth
	}
	if b.MaxImagePixels == 0 {
		b.MaxImagePixels = DefaultMaxImagePixels
	}
	if b.MaxOperators == 0 {
		b.MaxOperators = DefaultMaxOperators
	}
	if b.Timeout == 0 {
		b.Timeout = DefaultTimeout
	}
	return b
}

// Tighter combines two budgets by taking the stricter positive bound for each
// field, matching ntpdf's worker tighterWorkerLimits contract so an untrusted
// peer or per-request Meta payload can never relax a worker's configured caps.
func TighterBudget(base, req Budget) Budget {
	base = base.Effective()
	tInt := func(a, b int) int {
		if b > 0 && (a <= 0 || b < a) {
			return b
		}
		return a
	}
	tInt64 := func(a, b int64) int64 {
		if b > 0 && (a <= 0 || b < a) {
			return b
		}
		return a
	}
	base.MaxFileBytes = tInt64(base.MaxFileBytes, req.MaxFileBytes)
	base.MaxObjects = tInt(base.MaxObjects, req.MaxObjects)
	base.MaxPages = tInt(base.MaxPages, req.MaxPages)
	base.MaxStreamBytes = tInt64(base.MaxStreamBytes, req.MaxStreamBytes)
	base.MaxInflatedBytes = tInt64(base.MaxInflatedBytes, req.MaxInflatedBytes)
	base.MaxDepth = tInt(base.MaxDepth, req.MaxDepth)
	base.MaxImagePixels = tInt64(base.MaxImagePixels, req.MaxImagePixels)
	base.MaxOperators = tInt(base.MaxOperators, req.MaxOperators)
	if req.Timeout > 0 && (base.Timeout <= 0 || req.Timeout < base.Timeout) {
		base.Timeout = req.Timeout
	}
	return base
}

func (b Budget) LimitStreamBytes() int64 {
	b = b.Effective()
	if b.MaxStreamBytes < 0 {
		return math.MaxInt64
	}
	return b.MaxStreamBytes
}

func (b Budget) LimitInflatedBytes() int64 {
	b = b.Effective()
	if b.MaxInflatedBytes < 0 {
		return math.MaxInt64
	}
	return b.MaxInflatedBytes
}

// Profile expresses capability gates, fallback rules, and resource budgets
// following the same closed-by-default value semantics as ntbrowser/profile and
// ntmediabox/ntconfine policies:
//
//   - The zero Profile has every gate closed (AllowPDFiumFallback = false,
//     Repair = false, Gates = empty, RefusedOnPresence = empty).
//   - Built-in presets ("locked", "safe", "strict", "default") open explicit
//     sets of Gate capabilities.
//   - Individual features can be explicitly denied via DenyFeatures or allowed
//     (when their gate is open and native supports them) via AllowFeatures.
//   - Permanently declined features (GateForbidden: JavaScript, XFA, Launch,
//     3D, Multimedia, PubKey crypt) are ALWAYS refused regardless of Profile.
type Profile struct {
	Name                string          `json:"name,omitempty"`
	AllowPDFiumFallback bool            `json:"allow-pdfium-fallback,omitempty"`
	RefuseActiveContent bool            `json:"refuse-active-content,omitempty"` // Decline entire document if JavaScript/Launch/XFA is present even as an unused catalog action
	Gates               map[Gate]bool   `json:"gates,omitempty"`
	AllowFeatures       []Feature       `json:"allow-features,omitempty"`
	DenyFeatures        []Feature       `json:"deny-features,omitempty"`
	Budget              Budget          `json:"budget,omitempty"`
}

// BuiltinProfile returns a named preset Profile:
//   - "locked": core + vector + text + images (excluding heavy codecs/repair/PDFium fallback), refuses documents carrying active content (JS/Launch).
//   - "strict": all standard rendering gates open (except repair and PDFium fallback); strict syntax only; native-only.
//   - "safe":   same as strict, plus PDFium fallback allowed in confined workers when native declines non-forbidden features.
//   - "default": standard rendering + repair (when Stage 7 enables it) + PDFium fallback allowed.
func BuiltinProfile(name string) (Profile, bool) {
	switch name {
	case "locked":
		return Profile{
			Name:                "locked",
			AllowPDFiumFallback: false,
			RefuseActiveContent: true,
			Gates: map[Gate]bool{
				GateCore:       true,
				GateNavigation: true,
				GateVector:     true,
				GateText:       true,
				GateImages:     true,
				GateColor:      true,
			},
			Budget: Budget{
				MaxFileBytes:     64 << 20,
				MaxObjects:       100_000,
				MaxPages:         2_000,
				MaxStreamBytes:   16 << 20,
				MaxInflatedBytes: 128 << 20,
				MaxDepth:         32,
				MaxImagePixels:   25_000_000,
				MaxOperators:     250_000,
				Timeout:          5 * time.Second,
			},
		}, true

	case "strict":
		return Profile{
			Name:                "strict",
			AllowPDFiumFallback: false,
			RefuseActiveContent: false,
			Gates: map[Gate]bool{
				GateCore:         true,
				GateLegacyFilter: true,
				GateEncryption:   true,
				GateNavigation:   true,
				GateVector:       true,
				GateText:         true,
				GateImages:       true,
				GateColor:        true,
				GateShading:      true,
				GateTransparency: true,
				GateAnnotations:  true,
				GateHeavyCodec:   true,
			},
			Budget: Budget{}.Effective(),
		}, true

	case "safe":
		p, _ := BuiltinProfile("strict")
		p.Name = "safe"
		p.AllowPDFiumFallback = true
		p.RefuseActiveContent = true
		return p, true

	case "default":
		p, _ := BuiltinProfile("strict")
		p.Name = "default"
		p.AllowPDFiumFallback = true
		p.Gates[GateRepair] = true
		return p, true
	}
	return Profile{}, false
}

// StrictProfile is a convenience helper returning BuiltinProfile("strict").
func StrictProfile() Profile {
	p, _ := BuiltinProfile("strict")
	return p
}

// DefaultProfile is a convenience helper returning BuiltinProfile("default").
func DefaultProfile() Profile {
	p, _ := BuiltinProfile("default")
	return p
}

// ParseProfile parses a JSON profile definition with an optional "base" preset
// name. Unknown JSON fields fail closed with an error, matching
// ntbrowser/profile.Parse and ntconfine.DecodeStageSpec.
func ParseProfile(data []byte) (Profile, error) {
	var head struct {
		Base string `json:"base"`
	}
	if err := json.Unmarshal(data, &head); err != nil {
		return Profile{}, fmt.Errorf("native profile: %w", err)
	}
	var p Profile
	if head.Base != "" {
		var ok bool
		p, ok = BuiltinProfile(head.Base)
		if !ok {
			return Profile{}, fmt.Errorf("native profile: unknown base %q", head.Base)
		}
	}
	wrapper := struct {
		Base string `json:"base"`
		*Profile
	}{Profile: &p}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&wrapper); err != nil {
		return Profile{}, fmt.Errorf("native profile: %w", err)
	}
	if err := p.Validate(); err != nil {
		return Profile{}, err
	}
	return p, nil
}

// Validate verifies that all referenced gates and features exist and that
// GateForbidden is never opened.
func (p Profile) Validate() error {
	if p.Gates[GateForbidden] {
		return errors.New("native profile: forbidden gate cannot be opened")
	}
	for _, f := range p.AllowFeatures {
		info, ok := Lookup(f)
		if !ok {
			return fmt.Errorf("native profile: unknown feature %q in allow-features", f)
		}
		if info.Status == StatusPermanentlyDeclined || info.Gate == GateForbidden {
			return fmt.Errorf("native profile: permanently declined feature %q cannot be allowed", f)
		}
	}
	for _, f := range p.DenyFeatures {
		if _, ok := Lookup(f); !ok {
			return fmt.Errorf("native profile: unknown feature %q in deny-features", f)
		}
	}
	return nil
}

// AllowsFeature reports whether Profile p permits feature f to be used (ignoring
// whether the native renderer has implemented f yet).
func (p Profile) AllowsFeature(f Feature) bool {
	info, ok := Lookup(f)
	if !ok || info.Status == StatusPermanentlyDeclined || info.Gate == GateForbidden {
		return false
	}
	for _, denied := range p.DenyFeatures {
		if denied == f {
			return false
		}
	}
	for _, allowed := range p.AllowFeatures {
		if allowed == f {
			return true
		}
	}
	return p.Gates[info.Gate]
}

// SupportsAndAllows reports whether f is BOTH implemented by the native
// renderer (StatusSupported) AND permitted by Profile p.
func (p Profile) SupportsAndAllows(f Feature) bool {
	info, ok := Lookup(f)
	if !ok || info.Status != StatusSupported {
		return false
	}
	return p.AllowsFeature(f)
}

// IntersectProfiles returns the monotonic intersection of a serving/worker
// profile and a caller-requested profile: a feature or gate is enabled only if
// enabled in both, budgets use TighterBudget (never allowing negative values in
// requested to disable serving caps), RefuseActiveContent is monotonic OR, and
// AllowPDFiumFallback requires both to permit it.
func IntersectProfiles(serving, requested Profile) Profile {
	out := Profile{
		Name:                serving.Name,
		AllowPDFiumFallback: serving.AllowPDFiumFallback && requested.AllowPDFiumFallback,
		RefuseActiveContent: serving.RefuseActiveContent || requested.RefuseActiveContent,
		Gates:               make(map[Gate]bool),
		Budget:              TighterBudget(serving.Budget, requested.Budget),
	}
	for g, on := range serving.Gates {
		if on && requested.Gates[g] && g != GateForbidden {
			out.Gates[g] = true
		}
	}
	var allow []Feature
	candidates := append([]Feature{}, serving.AllowFeatures...)
	candidates = append(candidates, requested.AllowFeatures...)
	for _, f := range NormalizeFeatures(candidates) {
		info, ok := Lookup(f)
		if !ok || info.Gate == GateForbidden || info.Status == StatusPermanentlyDeclined {
			continue
		}
		if serving.AllowsFeature(f) && requested.AllowsFeature(f) && !out.Gates[info.Gate] {
			allow = append(allow, f)
		}
	}
	out.AllowFeatures = allow

	deny := append([]Feature{}, serving.DenyFeatures...)
	deny = append(deny, requested.DenyFeatures...)
	out.DenyFeatures = NormalizeFeatures(deny)
	return out
}
