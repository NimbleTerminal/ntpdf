// Copyright (c) 2026 Neomantra Corp
// SPDX-License-Identifier: MIT

package content

import (
	"testing"

	"nimbleterminal.dev/ntpdf/native/color"
)

func FuzzMeshShading(f *testing.F) {
	f.Add(uint8(4), uint8(8), uint8(8), uint8(8), make([]byte, 32))
	f.Add(uint8(5), uint8(8), uint8(8), uint8(0), make([]byte, 32))
	f.Add(uint8(6), uint8(16), uint8(8), uint8(8), make([]byte, 80))
	f.Add(uint8(7), uint8(16), uint8(8), uint8(8), make([]byte, 96))

	rgb := color.DeviceRGB()
	dec := []float64{0, 200, 0, 200, 0, 1, 0, 1, 0, 1}

	f.Fuzz(func(t *testing.T, shTypeRaw, bpCoordRaw, bpCompRaw, bpFlagRaw uint8, raw []byte) {
		shType := 4 + int(shTypeRaw%4)
		bpCoord := 1 + int(bpCoordRaw%32)
		bpComp := 1 + int(bpCompRaw%32)
		flags := [3]int{2, 4, 8}
		bpFlag := flags[int(bpFlagRaw)%3]
		vpr := 2 + int(bpFlagRaw%8)
		_, _ = decodeMeshShadingRaw(shType, bpCoord, bpComp, bpFlag, vpr, dec, raw, rgb, nil)
	})
}
