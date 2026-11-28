// Copyright (c) 2026 Neomantra Corp
// SPDX-License-Identifier: MIT

package doc

import (
	"context"

	"nimbleterminal.dev/ntpdf/native/cos"
)

type ocState struct {
	configured bool
	baseState  bool
	intents    map[string]bool
	ocgOn      map[int]bool
}

func (d *Document) loadOCProperties(ctx context.Context) {
	ocpVal, ok := d.catalog.Get("OCProperties")
	if !ok {
		return
	}
	rv, err := d.file.Resolve(ctx, ocpVal)
	if err != nil {
		return
	}
	ocp, ok := rv.(cos.Dict)
	if !ok {
		return
	}

	st := ocState{
		configured: true,
		baseState:  true,
		intents:    map[string]bool{"View": true},
		ocgOn:      make(map[int]bool),
	}

	var allOCGs []int
	if ocgsVal, ok := ocp.Get("OCGs"); ok {
		if gr, err := d.file.Resolve(ctx, ocgsVal); err == nil {
			if arr, ok := gr.(cos.Array); ok {
				for _, elem := range arr {
					if ref, ok := elem.(cos.Ref); ok && ref.Obj > 0 {
						allOCGs = append(allOCGs, ref.Obj)
					}
				}
			}
		}
	}

	if dVal, ok := ocp.Get("D"); ok {
		if dr, err := d.file.Resolve(ctx, dVal); err == nil {
			if cfg, ok := dr.(cos.Dict); ok {
				if bs := cfg.NameValue("BaseState"); bs == "OFF" {
					st.baseState = false
				}
				for _, oid := range allOCGs {
					st.ocgOn[oid] = st.baseState
				}
				if intVal, ok := cfg.Get("Intent"); ok {
					parsed := d.resolveNameSet(ctx, intVal)
					if len(parsed) > 0 {
						st.intents = parsed
					}
				}
				if onVal, ok := cfg.Get("ON"); ok {
					for _, oid := range d.resolveRefList(ctx, onVal) {
						st.ocgOn[oid] = true
					}
				}
				if offVal, ok := cfg.Get("OFF"); ok {
					for _, oid := range d.resolveRefList(ctx, offVal) {
						st.ocgOn[oid] = false
					}
				}
				// ISO 32000-2 §8.11.4.4: Usage Application Dictionaries (/AS) for /Event /View
				if asVal, ok := cfg.Get("AS"); ok {
					if asr, err := d.file.Resolve(ctx, asVal); err == nil {
						if asArr, ok := asr.(cos.Array); ok {
							for _, item := range asArr {
								if ir, err := d.file.Resolve(ctx, item); err == nil {
									if ad, ok := ir.(cos.Dict); ok && ad.NameValue("Event") == "View" {
										cats := map[string]bool{}
										if cVal, ok := ad.Get("Category"); ok {
											cats = d.resolveNameSet(ctx, cVal)
										}
										if cats["View"] {
											if gVal, ok := ad.Get("OCGs"); ok {
												for _, oid := range d.resolveRefList(ctx, gVal) {
													if vs, hasVS := d.ocgViewUsageState(ctx, oid); hasVS {
														st.ocgOn[oid] = vs
													}
												}
											}
										}
									}
								}
							}
						}
					}
				}
			}
		}
	} else {
		for _, oid := range allOCGs {
			st.ocgOn[oid] = true
		}
	}

	d.oc = st
}

func (d *Document) ocgViewUsageState(ctx context.Context, objID int) (on bool, ok bool) {
	rv, err := d.file.Resolve(ctx, cos.Ref{Obj: objID})
	if err != nil {
		return false, false
	}
	od, isDict := rv.(cos.Dict)
	if !isDict {
		return false, false
	}
	uVal, hasU := od.Get("Usage")
	if !hasU {
		return false, false
	}
	ur, err := d.file.Resolve(ctx, uVal)
	if err != nil {
		return false, false
	}
	ud, isDict := ur.(cos.Dict)
	if !isDict {
		return false, false
	}
	vVal, hasV := ud.Get("View")
	if !hasV {
		return false, false
	}
	vr, err := d.file.Resolve(ctx, vVal)
	if err != nil {
		return false, false
	}
	vd, isDict := vr.(cos.Dict)
	if !isDict {
		return false, false
	}
	switch vd.NameValue("ViewState") {
	case "ON":
		return true, true
	case "OFF":
		return false, true
	default:
		return false, false
	}
}

func (d *Document) resolveRefList(ctx context.Context, v cos.Value) []int {
	if ref, ok := v.(cos.Ref); ok && ref.Obj > 0 {
		if rv, err := d.file.Resolve(ctx, v); err == nil {
			if arr, isArr := rv.(cos.Array); isArr {
				var out []int
				for _, elem := range arr {
					if er, ok := elem.(cos.Ref); ok && er.Obj > 0 {
						out = append(out, er.Obj)
					}
				}
				return out
			}
		}
		return []int{ref.Obj}
	}
	rv, err := d.file.Resolve(ctx, v)
	if err != nil {
		return nil
	}
	arr, ok := rv.(cos.Array)
	if !ok {
		return nil
	}
	var out []int
	for _, elem := range arr {
		if er, ok := elem.(cos.Ref); ok && er.Obj > 0 {
			out = append(out, er.Obj)
		}
	}
	return out
}

func (d *Document) resolveNameSet(ctx context.Context, v cos.Value) map[string]bool {
	rv, err := d.file.Resolve(ctx, v)
	if err != nil {
		return nil
	}
	out := make(map[string]bool)
	switch x := rv.(type) {
	case cos.Name:
		if x != "" {
			out[string(x)] = true
		}
	case cos.Array:
		for _, elem := range x {
			if er, err := d.file.Resolve(ctx, elem); err == nil {
				if nm, ok := er.(cos.Name); ok && nm != "" {
					out[string(nm)] = true
				}
			}
		}
	}
	return out
}

// OCVisible evaluates whether an Optional Content Group (/Type /OCG) or Optional
// Content Membership Dictionary (/Type /OCMD) referenced by val is visible under
// the document's default viewing configuration (ISO 32000-2 §8.11.2).
func (d *Document) OCVisible(ctx context.Context, val cos.Value) bool {
	if d == nil || !d.oc.configured {
		return true
	}
	return d.evalOCValue(ctx, val, 0)
}

func (d *Document) evalOCValue(ctx context.Context, val cos.Value, depth int) bool {
	if depth > 16 || val == nil {
		return true
	}
	objID := 0
	if ref, ok := val.(cos.Ref); ok {
		objID = ref.Obj
	}
	rv, err := d.file.Resolve(ctx, val)
	if err != nil {
		return true
	}
	dict, ok := rv.(cos.Dict)
	if !ok {
		return true
	}

	switch dict.NameValue("Type") {
	case "OCG":
		return d.isOCGOn(ctx, objID, dict)

	case "OCMD":
		// Visibility Expression (/VE) takes precedence over /OCGs + /P (ISO 32000-2 Table 97).
		if veVal, hasVE := dict.Get("VE"); hasVE {
			if ver, err := d.file.Resolve(ctx, veVal); err == nil {
				if veArr, ok := ver.(cos.Array); ok {
					return d.evalVisibilityExpr(ctx, veArr, depth+1)
				}
			}
		}
		policy := dict.NameValue("P")
		if policy == "" {
			policy = "AnyOn"
		}
		ocgsVal, hasOCGs := dict.Get("OCGs")
		if !hasOCGs {
			return true
		}
		var states []bool
		if ref, isRef := ocgsVal.(cos.Ref); isRef {
			if gr, err := d.file.Resolve(ctx, ocgsVal); err == nil {
				switch gx := gr.(type) {
				case cos.Dict:
					if gx.NameValue("Type") == "OCG" {
						states = append(states, d.isOCGOn(ctx, ref.Obj, gx))
					}
				case cos.Array:
					states = d.collectOCGStates(ctx, gx)
				}
			}
		} else if gr, err := d.file.Resolve(ctx, ocgsVal); err == nil {
			switch gx := gr.(type) {
			case cos.Dict:
				if gx.NameValue("Type") == "OCG" {
					states = append(states, d.isOCGOn(ctx, 0, gx))
				}
			case cos.Array:
				states = d.collectOCGStates(ctx, gx)
			}
		}
		if len(states) == 0 {
			return true
		}
		switch policy {
		case "AllOn":
			for _, s := range states {
				if !s {
					return false
				}
			}
			return true
		case "AnyOff":
			for _, s := range states {
				if !s {
					return true
				}
			}
			return false
		case "AllOff":
			for _, s := range states {
				if s {
					return false
				}
			}
			return true
		default: // "AnyOn"
			for _, s := range states {
				if s {
					return true
				}
			}
			return false
		}
	}
	return true
}

func (d *Document) collectOCGStates(ctx context.Context, arr cos.Array) []bool {
	var states []bool
	for _, elem := range arr {
		oid := 0
		if ref, ok := elem.(cos.Ref); ok {
			oid = ref.Obj
		}
		ev, err := d.file.Resolve(ctx, elem)
		if err != nil {
			continue
		}
		ed, ok := ev.(cos.Dict)
		if !ok || ed.NameValue("Type") != "OCG" {
			continue
		}
		states = append(states, d.isOCGOn(ctx, oid, ed))
	}
	return states
}

func (d *Document) isOCGOn(ctx context.Context, objID int, dict cos.Dict) bool {
	// ISO 32000-2 §8.11.2.1: If the OCG's /Intent has no elements in common with
	// the configuration's /Intent (unless "All" is set), it does not participate
	// in hiding and is treated as visible.
	if !d.oc.intents["All"] {
		ocgIntents := map[string]bool{"View": true}
		if intVal, ok := dict.Get("Intent"); ok {
			if parsed := d.resolveNameSet(ctx, intVal); len(parsed) > 0 {
				ocgIntents = parsed
			}
		}
		if !ocgIntents["All"] {
			matched := false
			for k := range ocgIntents {
				if d.oc.intents[k] {
					matched = true
					break
				}
			}
			if !matched {
				return true
			}
		}
	}
	if objID > 0 {
		if st, exists := d.oc.ocgOn[objID]; exists {
			return st
		}
	}
	return d.oc.baseState
}

func (d *Document) evalVisibilityExpr(ctx context.Context, arr cos.Array, depth int) bool {
	if depth > 16 || len(arr) == 0 {
		return true
	}
	opRes, err := d.file.Resolve(ctx, arr[0])
	if err != nil {
		return true
	}
	op, ok := opRes.(cos.Name)
	if !ok {
		return true
	}
	evalElem := func(v cos.Value) bool {
		if subRef, isRef := v.(cos.Ref); isRef {
			if sv, err := d.file.Resolve(ctx, v); err == nil {
				if subArr, ok := sv.(cos.Array); ok {
					return d.evalVisibilityExpr(ctx, subArr, depth+1)
				}
				if subDict, ok := sv.(cos.Dict); ok {
					return d.isOCGOn(ctx, subRef.Obj, subDict)
				}
			}
			return d.oc.baseState
		}
		if sv, err := d.file.Resolve(ctx, v); err == nil {
			if subArr, ok := sv.(cos.Array); ok {
				return d.evalVisibilityExpr(ctx, subArr, depth+1)
			}
			if subDict, ok := sv.(cos.Dict); ok {
				return d.isOCGOn(ctx, 0, subDict)
			}
		}
		return true
	}

	switch string(op) {
	case "Not":
		if len(arr) >= 2 {
			return !evalElem(arr[1])
		}
		return true
	case "And":
		for _, elem := range arr[1:] {
			if !evalElem(elem) {
				return false
			}
		}
		return true
	case "Or":
		if len(arr) == 1 {
			return true
		}
		for _, elem := range arr[1:] {
			if evalElem(elem) {
				return true
			}
		}
		return false
	default:
		return true
	}
}
