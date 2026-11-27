// Copyright (c) 2026 Neomantra Corp
// SPDX-License-Identifier: MIT

// Package color implements PDF colour spaces (ISO 32000-2 §8.6) and conversions
// to sRGB displaylist.Color values.
package color

import (
	"slices"

	"nimbleterminal.dev/ntpdf/native/displaylist"
)

// Space represents a resolved PDF colour space capable of converting component
// arrays into sRGB displaylist.Color values.
type Space interface {
	Name() string
	NumComponents() int
	DefaultComponents() []float32
	ToSRGB(comps []float32) displaylist.Color
}

type deviceGray struct{}
type deviceRGB struct{}
type deviceCMYK struct{}

// DeviceGray returns the singleton /DeviceGray colour space.
func DeviceGray() Space { return deviceGray{} }

// DeviceRGB returns the singleton /DeviceRGB colour space.
func DeviceRGB() Space { return deviceRGB{} }

// DeviceCMYK returns the singleton /DeviceCMYK colour space.
func DeviceCMYK() Space { return deviceCMYK{} }

func (deviceGray) Name() string                 { return "DeviceGray" }
func (deviceGray) NumComponents() int           { return 1 }
func (deviceGray) DefaultComponents() []float32 { return []float32{0} }
func (deviceGray) ToSRGB(comps []float32) displaylist.Color {
	var g float32
	if len(comps) >= 1 {
		g = Clamp01(comps[0])
	}
	return displaylist.Color{
		R:              g,
		G:              g,
		B:              g,
		Space:          "DeviceGray",
		OrigComponents: slices.Clone(comps),
	}
}

func (deviceRGB) Name() string                 { return "DeviceRGB" }
func (deviceRGB) NumComponents() int           { return 3 }
func (deviceRGB) DefaultComponents() []float32 { return []float32{0, 0, 0} }
func (deviceRGB) ToSRGB(comps []float32) displaylist.Color {
	var r, g, b float32
	if len(comps) >= 3 {
		r = Clamp01(comps[0])
		g = Clamp01(comps[1])
		b = Clamp01(comps[2])
	}
	return displaylist.Color{
		R:              r,
		G:              g,
		B:              b,
		Space:          "DeviceRGB",
		OrigComponents: slices.Clone(comps),
	}
}

func (deviceCMYK) Name() string                 { return "DeviceCMYK" }
func (deviceCMYK) NumComponents() int           { return 4 }
func (deviceCMYK) DefaultComponents() []float32 { return []float32{0, 0, 0, 1} }
func (deviceCMYK) ToSRGB(comps []float32) displaylist.Color {
	var c, m, y, k float32
	if len(comps) >= 4 {
		c = Clamp01(comps[0])
		m = Clamp01(comps[1])
		y = Clamp01(comps[2])
		k = Clamp01(comps[3])
	}
	r, g, b := CMYKToSRGB(c, m, y, k)
	return displaylist.Color{
		R:              r,
		G:              g,
		B:              b,
		Space:          "DeviceCMYK",
		OrigComponents: slices.Clone(comps),
	}
}

// Clamp01 clamps v to [0, 1].
func Clamp01(v float32) float32 {
	if v <= 0 {
		return 0
	}
	if v >= 1 {
		return 1
	}
	return v
}
