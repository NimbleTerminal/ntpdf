// Copyright (c) 2026 Neomantra Corp
// SPDX-License-Identifier: MIT

package native

import (
	"fmt"
	"runtime/debug"
	"slices"
	"strings"
	"unicode"
)

// DeclinedError is returned whenever the native renderer encounters one or more
// PDF features that are either not yet implemented (StatusDeclined /
// StatusPermanentlyDeclined) or disabled by the caller's Profile.
//
// Per ntpdf's core rule ("decline, never misrender"), the native renderer never
// draws a partial guess when DeclinedError applies.
type DeclinedError struct {
	Features []Feature `json:"features"`
	Detail   string    `json:"detail,omitempty"`
}

// Decline constructs a canonical DeclinedError with deduplicated, sorted features.
func Decline(detail string, features ...Feature) *DeclinedError {
	clean := NormalizeFeatures(features)
	if len(clean) == 0 {
		clean = []Feature{FeatureUnknownOperator}
	}
	return &DeclinedError{
		Features: clean,
		Detail:   detail,
	}
}

// Error formats the decline as "DECLINED(f1, f2): detail" (or "DECLINED(f1, f2)").
func (e *DeclinedError) Error() string {
	if e == nil {
		return "DECLINED()"
	}
	names := make([]string, len(e.Features))
	for i, f := range e.Features {
		names[i] = string(f)
	}
	head := fmt.Sprintf("DECLINED(%s)", strings.Join(names, ", "))
	if e.Detail != "" {
		return head + ": " + e.Detail
	}
	return head
}

// Label returns the compact scoreboard outcome string, e.g. "DECLINED(type1, cid)".
func (e *DeclinedError) Label() string {
	if e == nil {
		return "DECLINED()"
	}
	names := make([]string, len(e.Features))
	for i, f := range e.Features {
		names[i] = string(f)
	}
	return fmt.Sprintf("DECLINED(%s)", strings.Join(names, ", "))
}

// NormalizeFeatures deduplicates and sorts a slice of Feature values.
func NormalizeFeatures(in []Feature) []Feature {
	if len(in) == 0 {
		return nil
	}
	out := make([]Feature, 0, len(in))
	seen := make(map[Feature]struct{}, len(in))
	for _, f := range in {
		if f == "" {
			continue
		}
		if _, ok := seen[f]; !ok {
			seen[f] = struct{}{}
			out = append(out, f)
		}
	}
	slices.Sort(out)
	return out
}

// PanicError wraps an unexpected runtime panic recovered at a public native/render
// entry point so host processes and confined workers fail closed with an ordinary
// error rather than crashing, while conformance and fuzz harnesses can still
// distinguish panics (OutcomePanic) from ordinary parse errors.
type PanicError struct {
	Where string
	Value any
	Stack []byte
}

func (e *PanicError) Error() string {
	if e == nil {
		return "native pdf panic"
	}
	return fmt.Sprintf("native pdf panic in %s: %v", e.Where, e.Value)
}

// RecoverPanic wraps a non-nil recover() value into a *PanicError with stack trace.
func RecoverPanic(where string, rec any) error {
	if rec == nil {
		return nil
	}
	return &PanicError{
		Where: where,
		Value: rec,
		Stack: debug.Stack(),
	}
}

// SanitizeForTerminal removes C0/C1 control codes, DEL, ANSI escape introducers,
// and Unicode format/bidi override characters (Trojan Source LRE/RLO/PDI, etc.),
// replacing line breaks and tabs with single spaces to match ntpdf.SanitizeForTerminal.
func SanitizeForTerminal(s string) string {
	if s == "" {
		return ""
	}
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		switch r {
		case '\n', '\r', '\t', '\v', '\f':
			b.WriteByte(' ')
			continue
		}
		if !unicode.IsPrint(r) {
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}
