// Copyright (c) 2026 Neomantra Corp
// SPDX-License-Identifier: MIT

package filter

import (
	"encoding/binary"
	"errors"
	"fmt"
)

// applyPredictor reverses TIFF Predictor 2 or PNG Predictors 10..15 per
// ISO 32000-2 §7.4.5.4.
func applyPredictor(src []byte, parms Params, maxStream int64) ([]byte, error) {
	p := parms.Effective()
	if p.Predictor <= 1 {
		return src, nil
	}
	if p.Columns <= 0 || p.Colors <= 0 || p.Columns > 1_000_000 || p.Colors > 64 {
		return nil, fmt.Errorf("native/filter predictor: invalid Columns=%d Colors=%d", p.Columns, p.Colors)
	}
	switch p.BitsPerComponent {
	case 1, 2, 4, 8, 16:
	default:
		return nil, fmt.Errorf("native/filter predictor: invalid BitsPerComponent=%d", p.BitsPerComponent)
	}

	bitsPerPixel := int64(p.Colors) * int64(p.BitsPerComponent)
	bitsPerRow := int64(p.Columns) * bitsPerPixel
	rowBytes64 := (bitsPerRow + 7) / 8
	if rowBytes64 <= 0 || rowBytes64 > maxStream {
		return nil, fmt.Errorf("native/filter predictor: invalid row byte width %d", rowBytes64)
	}
	rowBytes := int(rowBytes64)
	bpp := max(1, int((bitsPerPixel+7)/8))

	switch {
	case p.Predictor == 2:
		return applyTIFFPredictor2(src, p.Columns, p.Colors, p.BitsPerComponent, rowBytes)
	case p.Predictor >= 10 && p.Predictor <= 15:
		return applyPNGPredictor(src, rowBytes, bpp, maxStream)
	default:
		return nil, fmt.Errorf("native/filter predictor: unsupported Predictor=%d", p.Predictor)
	}
}

func applyPNGPredictor(src []byte, rowBytes, bpp int, maxStream int64) ([]byte, error) {
	if len(src) == 0 {
		return []byte{}, nil
	}
	stride := rowBytes + 1
	rows := (len(src) + stride - 1) / stride
	if int64(rows)*int64(rowBytes) > maxStream {
		return nil, fmt.Errorf("%w: PNG predictor output exceeds MaxStreamBytes=%d", ErrBudgetExceeded, maxStream)
	}
	out := make([]byte, 0, rows*rowBytes)
	prev := make([]byte, rowBytes)
	cur := make([]byte, rowBytes)

	for off := 0; off < len(src); off += stride {
		rem := len(src) - off
		if rem < 1 {
			break
		}
		alg := src[off]
		dataLen := min(rowBytes, rem-1)
		clear(cur)
		raw := src[off+1 : off+1+dataLen]

		switch alg {
		case 0: // None
			copy(cur[:dataLen], raw)
		case 1: // Sub
			for i := 0; i < dataLen; i++ {
				var left byte
				if i >= bpp {
					left = cur[i-bpp]
				}
				cur[i] = raw[i] + left
			}
		case 2: // Up
			for i := 0; i < dataLen; i++ {
				cur[i] = raw[i] + prev[i]
			}
		case 3: // Average
			for i := 0; i < dataLen; i++ {
				var left int
				if i >= bpp {
					left = int(cur[i-bpp])
				}
				up := int(prev[i])
				cur[i] = raw[i] + byte((left+up)/2)
			}
		case 4: // Paeth
			for i := 0; i < dataLen; i++ {
				var a, c int
				b := int(prev[i])
				if i >= bpp {
					a = int(cur[i-bpp])
					c = int(prev[i-bpp])
				}
				cur[i] = raw[i] + paethPredictor(a, b, c)
			}
		default:
			return nil, fmt.Errorf("native/filter PNG predictor: invalid row filter byte %d", alg)
		}

		out = append(out, cur[:dataLen]...)
		copy(prev, cur)
	}
	return out, nil
}

func paethPredictor(a, b, c int) byte {
	p := a + b - c
	pa := absInt(p - a)
	pb := absInt(p - b)
	pc := absInt(p - c)
	if pa <= pb && pa <= pc {
		return byte(a)
	}
	if pb <= pc {
		return byte(b)
	}
	return byte(c)
}

func absInt(x int) int {
	if x < 0 {
		return -x
	}
	return x
}

func applyTIFFPredictor2(src []byte, columns, colors, bpc, rowBytes int) ([]byte, error) {
	if len(src)%rowBytes != 0 {
		return nil, errors.New("native/filter TIFF predictor 2: stream length is not a multiple of row width")
	}
	out := make([]byte, len(src))
	copy(out, src)

	switch bpc {
	case 8:
		for off := 0; off < len(out); off += rowBytes {
			row := out[off : off+rowBytes]
			for i := colors; i < rowBytes; i++ {
				row[i] += row[i-colors]
			}
		}
	case 16:
		stepBytes := colors * 2
		for off := 0; off < len(out); off += rowBytes {
			row := out[off : off+rowBytes]
			for i := stepBytes; i+1 < rowBytes; i += 2 {
				prev := binary.BigEndian.Uint16(row[i-stepBytes : i-stepBytes+2])
				cur := binary.BigEndian.Uint16(row[i : i+2])
				binary.BigEndian.PutUint16(row[i:i+2], cur+prev)
			}
		}
	case 1, 2, 4:
		mask := uint8((1 << bpc) - 1)
		totalSamples := columns * colors
		prevComp := make([]uint8, colors)
		for off := 0; off < len(out); off += rowBytes {
			row := out[off : off+rowBytes]
			clear(prevComp)
			for s := 0; s < totalSamples; s++ {
				bitPos := s * bpc
				byteIdx := bitPos / 8
				shift := 8 - bpc - (bitPos % 8)
				val := (row[byteIdx] >> shift) & mask
				comp := s % colors
				sum := (val + prevComp[comp]) & mask
				prevComp[comp] = sum
				row[byteIdx] = (row[byteIdx] &^ (mask << shift)) | (sum << shift)
			}
		}
	}
	return out, nil
}
