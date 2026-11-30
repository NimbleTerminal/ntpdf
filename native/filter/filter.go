// Copyright (c) 2026 Neomantra Corp
// SPDX-License-Identifier: MIT

// Package filter implements bounded, pure-Go PDF stream filters and predictors
// (ISO 32000-2 §7.4).
//
// Stage 1 supports all lossless syntax/content filters (FlateDecode, LZWDecode,
// ASCII85Decode, ASCIIHexDecode, RunLengthDecode, Identity Crypt) and TIFF 2 /
// PNG 10-15 predictors, enforcing per-stream (MaxStreamBytes) and per-document
// (MaxInflatedBytes) decompression-bomb budgets. Image codecs not yet enabled
// decline cleanly with their exact native.Feature.
package filter

import (
	"bytes"
	"compress/zlib"
	"context"
	"errors"
	"fmt"
	"io"
	"sync/atomic"

	"nimbleterminal.dev/ntpdf/native"
)

// ErrBudgetExceeded is returned when decoding a stream exceeds MaxStreamBytes
// or cumulative MaxInflatedBytes.
var ErrBudgetExceeded = errors.New("native/filter: decompression budget exceeded")

// Params holds decoded /DecodeParms entries for a single stream filter step.
type Params struct {
	Predictor        int    // 1 (none), 2 (TIFF), 10..15 (PNG)
	Columns          int    // Pixels per row (default 1 for predictors, 1728 for CCITT)
	HasColumns       bool   // True if /Columns was explicitly present
	Colors           int    // Components per pixel (default 1)
	BitsPerComponent int    // Bits per component (default 8)
	EarlyChange      int    // LZW code-width transition offset: 1 (default) or 0
	HasEarlyChange   bool   // True if /EarlyChange was explicitly present
	CryptName        string // /Name for /Crypt filter (default "Identity")

	// CCITTFaxDecode parameters (ISO 32000-2 Table 11)
	K                      int
	EndOfLine              bool
	EncodedByteAlign       bool
	EndOfBlock             bool
	HasEndOfBlock          bool
	BlackIs1               bool
	Rows                   int
	DamagedRowsBeforeError int
	// BoundedStream reports that the input reader contains only this single
	// CCITT stream (such as a PDF stream object bounded by /Length), allowing
	// EOF lookahead to resolve prefix-overlapping end-of-block markers without
	// consuming bytes from a subsequent frame.
	BoundedStream bool

	// DCTDecode parameters (ISO 32000-2 Table 12)
	ColorTransform    int
	HasColorTransform bool

	// JBIG2Decode parameters (ISO 32000-2 Table 13)
	JBIG2Globals []byte
}

// Effective fills PDF default values per ISO 32000-2 Table 8, Table 9 & Table 11.
func (p Params) Effective() Params {
	if p.Predictor == 0 {
		p.Predictor = 1
	}
	if !p.HasColumns && p.Columns == 0 {
		p.Columns = 1
	}
	if p.Colors == 0 {
		p.Colors = 1
	}
	if p.BitsPerComponent == 0 {
		p.BitsPerComponent = 8
	}
	if !p.HasEarlyChange {
		p.EarlyChange = 1
	}
	if !p.HasEndOfBlock {
		p.EndOfBlock = true
	}
	if p.CryptName == "" {
		p.CryptName = "Identity"
	}
	return p
}

// Step pairs a canonical or abbreviated PDF filter name with its /DecodeParms.
type Step struct {
	Name   string
	Params Params
}

// Tracker enforces per-stream and document-wide inflated byte caps across lazy
// object/stream loads. Safe for concurrent readers.
type Tracker struct {
	maxStream   int64
	maxInflated int64
	inflated    atomic.Int64
}

// NewTracker constructs a decompression tracker from budget.
func NewTracker(budget native.Budget) *Tracker {
	return &Tracker{
		maxStream:   budget.LimitStreamBytes(),
		maxInflated: budget.LimitInflatedBytes(),
	}
}

// InflatedBytes returns the total decoded bytes accounted against t so far.
func (t *Tracker) InflatedBytes() int64 {
	if t == nil {
		return 0
	}
	return t.inflated.Load()
}

func (t *Tracker) charge(n int64) error {
	if t == nil || n <= 0 {
		return nil
	}
	if n > t.maxStream {
		return fmt.Errorf("%w: stream %d bytes > MaxStreamBytes=%d", ErrBudgetExceeded, n, t.maxStream)
	}
	tot := t.inflated.Add(n)
	if tot > t.maxInflated {
		return fmt.Errorf("%w: cumulative %d bytes > MaxInflatedBytes=%d", ErrBudgetExceeded, tot, t.maxInflated)
	}
	return nil
}

// FeatureForFilter maps a PDF filter name (including inline-image abbreviations)
// to its registered native.Feature. The second return value is false when the
// filter is a pass-through (/Crypt /Identity) that maps to no extra feature.
func FeatureForFilter(name string, parms Params) (native.Feature, bool) {
	switch name {
	case "FlateDecode", "Fl":
		return native.FeatureFlate, true
	case "LZWDecode", "LZW":
		return native.FeatureLZW, true
	case "ASCII85Decode", "A85":
		return native.FeatureASCII85, true
	case "ASCIIHexDecode", "AHx":
		return native.FeatureASCIIHex, true
	case "RunLengthDecode", "RL":
		return native.FeatureRunLength, true
	case "DCTDecode", "DCT":
		return native.FeatureDCT, true
	case "CCITTFaxDecode", "CCF":
		return native.FeatureCCITT, true
	case "JBIG2Decode":
		return native.FeatureJBIG2, true
	case "JPXDecode":
		return native.FeatureJPX, true
	case "Crypt":
		p := parms.Effective()
		if p.CryptName == "Identity" {
			return "", false
		}
		return native.FeatureEncrypted, true
	default:
		return native.FeatureUnknownFilter, true
	}
}

// FeatureForPredictor returns the predictor feature (if any) used by parms.
func FeatureForPredictor(parms Params) (native.Feature, bool) {
	p := parms.Effective()
	switch {
	case p.Predictor <= 1:
		return "", false
	case p.Predictor == 2:
		return native.FeaturePredictorTIFF, true
	case p.Predictor >= 10 && p.Predictor <= 15:
		return native.FeaturePredictorPNG, true
	default:
		return native.FeatureUnknownFilter, true
	}
}

// DecodePipeline applies a sequence of PDF stream filters in order, enforcing
// profile capability gates, context cancellation, and tracker byte budgets.
func DecodePipeline(ctx context.Context, raw []byte, steps []Step, profile native.Profile, tracker *Tracker) ([]byte, error) {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
	}
	maxStream := profile.Budget.LimitStreamBytes()
	if tracker != nil && tracker.maxStream < maxStream {
		maxStream = tracker.maxStream
	}
	if len(steps) == 0 {
		if int64(len(raw)) > maxStream {
			return nil, fmt.Errorf("%w: raw stream %d bytes > MaxStreamBytes=%d", ErrBudgetExceeded, len(raw), maxStream)
		}
		if err := tracker.charge(int64(len(raw))); err != nil {
			return nil, err
		}
		out := make([]byte, len(raw))
		copy(out, raw)
		return out, nil
	}
	if len(steps) > 8 {
		return nil, errors.New("native/filter: too many stream filters")
	}

	// Pre-check all filter/predictor capability gates and filter chain orderings
	// up front before decoding any stage.
	var declined []native.Feature
	for _, st := range steps {
		if feat, has := FeatureForFilter(st.Name, st.Params); has {
			if !profile.SupportsAndAllows(feat) {
				declined = append(declined, feat)
			}
		}
		if pfeat, has := FeatureForPredictor(st.Params); has {
			if !profile.SupportsAndAllows(pfeat) {
				declined = append(declined, pfeat)
			}
		}
	}
	if len(declined) > 0 {
		return nil, native.Decline("unsupported or disallowed stream filter", declined...)
	}
	for i, st := range steps {
		parms := st.Params.Effective()
		switch st.Name {
		case "FlateDecode", "Fl":
			if parms.Predictor > 1 {
				if _, err := predictorRowBytes(parms, maxStream); err != nil {
					return nil, err
				}
			}
		case "LZWDecode", "LZW":
			if parms.EarlyChange != 0 && parms.EarlyChange != 1 {
				return nil, fmt.Errorf("native/filter LZWDecode: invalid EarlyChange=%d", parms.EarlyChange)
			}
			if parms.Predictor > 1 {
				if _, err := predictorRowBytes(parms, maxStream); err != nil {
					return nil, err
				}
			}
		case "ASCII85Decode", "A85", "ASCIIHexDecode", "AHx", "RunLengthDecode", "RL":
			if parms.Predictor > 1 {
				return nil, fmt.Errorf("native/filter: predictor unsupported on %s", st.Name)
			}
		case "CCITTFaxDecode", "CCF":
			if parms.Predictor > 1 {
				return nil, errors.New("native/filter: predictor unsupported on CCITTFaxDecode")
			}
			if i != len(steps)-1 {
				return nil, errors.New("native/filter: CCITTFaxDecode must be the final filter in chain")
			}
		case "Crypt":
			if parms.CryptName != "Identity" {
				return nil, native.Decline("non-Identity Crypt stream filter", native.FeatureEncrypted)
			}
			if parms.Predictor > 1 {
				return nil, errors.New("native/filter: predictor unsupported on Crypt")
			}
			if i != 0 {
				return nil, errors.New("native/filter: Crypt filter must be the first filter in chain")
			}
		default:
			feat, _ := FeatureForFilter(st.Name, parms)
			return nil, native.Decline(fmt.Sprintf("stream filter %q", st.Name), feat)
		}
	}

	cur := raw
	for i, st := range steps {
		if ctx != nil {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
		}
		parms := st.Params.Effective()
		// Bound each intermediate stage independently by maxStream so acceptance
		// never depends on stream order; bound the final stage (including when a
		// TIFF or PNG predictor is active) by the remaining tracker allowance,
		// then charge the final output once at the end.
		stepMax := maxStream
		outMax := maxStream
		if i == len(steps)-1 && tracker != nil {
			rem := tracker.maxInflated - tracker.inflated.Load()
			if rem < 0 {
				return nil, fmt.Errorf("%w: cumulative %d bytes > MaxInflatedBytes=%d", ErrBudgetExceeded, tracker.inflated.Load(), tracker.maxInflated)
			}
			if rem < outMax {
				outMax = rem
			}
			if parms.Predictor > 1 {
				rb, rerr := predictorRowBytes(parms, maxStream)
				if rerr != nil {
					return nil, rerr
				}
				rawAllow := predictorInputAllowance(parms, rb, outMax)
				if rawAllow < stepMax {
					stepMax = rawAllow
				}
			} else {
				stepMax = outMax
			}
		}
		var (
			next []byte
			err  error
		)
		switch st.Name {
		case "FlateDecode", "Fl":
			next, err = decodeFlate(ctx, cur, stepMax, nil)
			if err == nil && parms.Predictor > 1 {
				next, err = applyPredictor(next, parms, outMax, maxStream)
			}
		case "LZWDecode", "LZW":
			next, err = decodeLZW(ctx, cur, parms.EarlyChange, stepMax, nil)
			if err == nil && parms.Predictor > 1 {
				next, err = applyPredictor(next, parms, outMax, maxStream)
			}
		case "ASCII85Decode", "A85":
			next, err = decodeASCII85(ctx, cur, stepMax, nil)
		case "ASCIIHexDecode", "AHx":
			next, err = decodeASCIIHex(ctx, cur, stepMax, nil)
		case "RunLengthDecode", "RL":
			next, err = decodeRunLength(ctx, cur, stepMax, nil)
		case "CCITTFaxDecode", "CCF":
			var decoded bytes.Buffer
			ccittParms := st.Params
			ccittParms.BoundedStream = true
			err = DecodeCCITTTo(ctx, &decoded, bytes.NewReader(cur), ccittParms, stepMax, profile.Budget.Effective().MaxImagePixels)
			next = decoded.Bytes()
		case "Crypt":
			if int64(len(cur)) > stepMax {
				return nil, fmt.Errorf("%w: Crypt stream %d bytes > budget %d", ErrBudgetExceeded, len(cur), stepMax)
			}
			next = make([]byte, len(cur))
			copy(next, cur)
		}
		if err != nil {
			return nil, err
		}
		cur = next
	}
	if int64(len(cur)) > maxStream {
		return nil, fmt.Errorf("%w: stream %d bytes > MaxStreamBytes=%d", ErrBudgetExceeded, len(cur), maxStream)
	}
	if err := tracker.charge(int64(len(cur))); err != nil {
		return nil, err
	}
	return cur, nil
}

func decodeFlate(ctx context.Context, src []byte, maxStream int64, tracker *Tracker) ([]byte, error) {
	zr, err := zlib.NewReader(bytes.NewReader(src))
	if err != nil {
		return nil, fmt.Errorf("native/filter FlateDecode: %w", err)
	}
	defer zr.Close()
	return readBounded(ctx, zr, maxStream, tracker, "FlateDecode")
}

func readBounded(ctx context.Context, r io.Reader, maxStream int64, tracker *Tracker, label string) ([]byte, error) {
	var out bytes.Buffer
	var scratch [32 * 1024]byte
	var total int64
	for {
		if ctx != nil {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
		}
		buf := scratch[:]
		if rem := maxStream - total; rem < 0 {
			return nil, fmt.Errorf("%w: %s exceeded MaxStreamBytes=%d", ErrBudgetExceeded, label, maxStream)
		} else if rem < int64(len(buf))-1 {
			buf = buf[:rem+1]
		}
		n, err := r.Read(buf)
		if n > 0 {
			total += int64(n)
			if total > maxStream {
				return nil, fmt.Errorf("%w: %s exceeded MaxStreamBytes=%d", ErrBudgetExceeded, label, maxStream)
			}
			if cerr := tracker.charge(int64(n)); cerr != nil {
				return nil, cerr
			}
			out.Write(scratch[:n])
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("native/filter %s: %w", label, err)
		}
	}
	return out.Bytes(), nil
}

func isPDFSpace(b byte) bool {
	switch b {
	case 0x00, 0x09, 0x0A, 0x0C, 0x0D, 0x20:
		return true
	default:
		return false
	}
}

func decodeASCIIHex(ctx context.Context, src []byte, maxStream int64, tracker *Tracker) ([]byte, error) {
	out := make([]byte, 0, len(src)/2)
	high := -1
	eod := false
	for i := 0; i < len(src); i++ {
		if i&4095 == 0 && ctx != nil {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
		}
		b := src[i]
		if isPDFSpace(b) {
			continue
		}
		if b == '>' {
			eod = true
			break
		}
		nib := hexVal(b)
		if nib < 0 {
			return nil, fmt.Errorf("native/filter ASCIIHexDecode: invalid byte 0x%02x at offset %d", b, i)
		}
		if high < 0 {
			high = nib
		} else {
			if int64(len(out)+1) > maxStream {
				return nil, fmt.Errorf("%w: ASCIIHexDecode exceeded MaxStreamBytes=%d", ErrBudgetExceeded, maxStream)
			}
			out = append(out, byte((high<<4)|nib))
			high = -1
		}
	}
	if !eod {
		return nil, errors.New("native/filter ASCIIHexDecode: missing '>' EOD marker")
	}
	if high >= 0 {
		if int64(len(out)+1) > maxStream {
			return nil, fmt.Errorf("%w: ASCIIHexDecode exceeded MaxStreamBytes=%d", ErrBudgetExceeded, maxStream)
		}
		out = append(out, byte(high<<4))
	}
	if err := tracker.charge(int64(len(out))); err != nil {
		return nil, err
	}
	return out, nil
}

func hexVal(b byte) int {
	switch {
	case b >= '0' && b <= '9':
		return int(b - '0')
	case b >= 'A' && b <= 'F':
		return int(b - 'A' + 10)
	case b >= 'a' && b <= 'f':
		return int(b - 'a' + 10)
	default:
		return -1
	}
}

func decodeASCII85(ctx context.Context, src []byte, maxStream int64, tracker *Tracker) ([]byte, error) {
	out := make([]byte, 0, (len(src)*4)/5+4)
	var tuple [5]uint32
	count := 0
	eod := false

	for i := 0; i < len(src); i++ {
		if i&4095 == 0 && ctx != nil {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
		}
		b := src[i]
		if isPDFSpace(b) {
			continue
		}
		if b == '~' {
			// Skip optional whitespace? No, ISO 32000-2 §7.4.4 specifies the two-character EOD `~>`.
			if i+1 < len(src) && src[i+1] == '>' {
				eod = true
				break
			}
			return nil, fmt.Errorf("native/filter ASCII85Decode: malformed '~' at offset %d", i)
		}
		if b == 'z' {
			if count != 0 {
				return nil, fmt.Errorf("native/filter ASCII85Decode: 'z' inside partial group at offset %d", i)
			}
			if int64(len(out)+4) > maxStream {
				return nil, fmt.Errorf("%w: ASCII85Decode exceeded MaxStreamBytes=%d", ErrBudgetExceeded, maxStream)
			}
			if err := tracker.charge(4); err != nil {
				return nil, err
			}
			out = append(out, 0, 0, 0, 0)
			continue
		}
		if b < '!' || b > 'u' {
			return nil, fmt.Errorf("native/filter ASCII85Decode: invalid byte 0x%02x at offset %d", b, i)
		}
		tuple[count] = uint32(b - '!')
		count++
		if count == 5 {
			val := uint64(tuple[0])*85*85*85*85 +
				uint64(tuple[1])*85*85*85 +
				uint64(tuple[2])*85*85 +
				uint64(tuple[3])*85 +
				uint64(tuple[4])
			if val > 0xFFFFFFFF {
				return nil, errors.New("native/filter ASCII85Decode: 5-tuple overflow > 2^32-1")
			}
			if int64(len(out)+4) > maxStream {
				return nil, fmt.Errorf("%w: ASCII85Decode exceeded MaxStreamBytes=%d", ErrBudgetExceeded, maxStream)
			}
			if err := tracker.charge(4); err != nil {
				return nil, err
			}
			v := uint32(val)
			out = append(out, byte(v>>24), byte(v>>16), byte(v>>8), byte(v))
			count = 0
		}
	}

	if !eod {
		return nil, errors.New("native/filter ASCII85Decode: missing '~>' EOD marker")
	}
	if count == 1 {
		return nil, errors.New("native/filter ASCII85Decode: invalid trailing 1-byte final group")
	}
	if count > 1 {
		for k := count; k < 5; k++ {
			tuple[k] = 84 // Pad with 'u' (84) per ISO 32000-2 §7.4.4
		}
		val := uint64(tuple[0])*85*85*85*85 +
			uint64(tuple[1])*85*85*85 +
			uint64(tuple[2])*85*85 +
			uint64(tuple[3])*85 +
			uint64(tuple[4])
		if val > 0xFFFFFFFF {
			return nil, errors.New("native/filter ASCII85Decode: final group overflow > 2^32-1")
		}
		nBytes := count - 1
		if int64(len(out)+nBytes) > maxStream {
			return nil, fmt.Errorf("%w: ASCII85Decode exceeded MaxStreamBytes=%d", ErrBudgetExceeded, maxStream)
		}
		if err := tracker.charge(int64(nBytes)); err != nil {
			return nil, err
		}
		v := uint32(val)
		var last [4]byte
		last[0], last[1], last[2], last[3] = byte(v>>24), byte(v>>16), byte(v>>8), byte(v)
		out = append(out, last[:nBytes]...)
	}
	return out, nil
}

func decodeRunLength(ctx context.Context, src []byte, maxStream int64, tracker *Tracker) ([]byte, error) {
	out := make([]byte, 0, len(src))
	i := 0
	for i < len(src) {
		if i&4095 == 0 && ctx != nil {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
		}
		length := int(src[i])
		i++
		if length == 128 {
			return out, nil
		}
		if length < 128 {
			n := length + 1
			if i+n > len(src) {
				return nil, io.ErrUnexpectedEOF
			}
			if int64(len(out)+n) > maxStream {
				return nil, fmt.Errorf("%w: RunLengthDecode exceeded MaxStreamBytes=%d", ErrBudgetExceeded, maxStream)
			}
			if err := tracker.charge(int64(n)); err != nil {
				return nil, err
			}
			out = append(out, src[i:i+n]...)
			i += n
		} else {
			if i >= len(src) {
				return nil, io.ErrUnexpectedEOF
			}
			rep := 257 - length
			b := src[i]
			i++
			if int64(len(out)+rep) > maxStream {
				return nil, fmt.Errorf("%w: RunLengthDecode exceeded MaxStreamBytes=%d", ErrBudgetExceeded, maxStream)
			}
			if err := tracker.charge(int64(rep)); err != nil {
				return nil, err
			}
			for k := 0; k < rep; k++ {
				out = append(out, b)
			}
		}
	}
	return nil, errors.New("native/filter RunLengthDecode: missing EOD (128) byte")
}

// DecodeCCITTTo writes complete packed scanlines, bounded by the decoded byte
// and pixel limits. Passing io.Discard validates the same rows without storing
// the image. Streams with EndOfBlock set run to the Group 3 RTC or Group 4
// EOFB marker. A stream omitting that marker must still supply its declared rows.
func DecodeCCITTTo(ctx context.Context, dst io.Writer, src io.Reader, parms Params, maxStream, maxPixels int64) error {
	p := parms.Effective()
	if !parms.HasColumns && parms.Columns <= 1 {
		p.Columns = 1728
	}
	if p.Columns <= 0 || p.Columns > 65536 || p.Rows < 0 || p.Rows > 1_000_000 {
		return fmt.Errorf("native/filter CCITTFaxDecode: invalid dimensions %dx%d", p.Columns, p.Rows)
	}
	rowBytes := (p.Columns + 7) / 8
	limit := min(maxStream/int64(rowBytes), int64(1_000_000))
	if maxPixels > 0 {
		limit = min(limit, maxPixels/int64(p.Columns))
	}
	readToEOB := p.EndOfBlock
	if !readToEOB && int64(p.Rows) > limit {
		return fmt.Errorf("%w: CCITTFaxDecode %dx%d exceeds decode limits", ErrBudgetExceeded, p.Columns, p.Rows)
	}

	dec := newCCITTDecoder(src, p)
	row := make([]byte, rowBytes)
	for y := 0; readToEOB || p.Rows == 0 || y < p.Rows; y++ {
		if ctx != nil {
			if err := ctx.Err(); err != nil {
				return err
			}
		}
		if err := dec.readRow(ctx, row); err != nil {
			if err == errFaxRTC && readToEOB {
				return dec.finishErr()
			}
			if err == io.EOF || err == errFaxRTC {
				if y >= p.Rows {
					if err == io.EOF {
						return dec.eofErr()
					}
					return dec.finishErr()
				}
				if err == io.EOF {
					if srcErr := dec.eofErr(); srcErr != nil {
						return srcErr
					}
				}
				return io.ErrUnexpectedEOF
			}
			if errors.Is(err, io.ErrUnexpectedEOF) {
				if srcErr := dec.eofErr(); srcErr != nil {
					return srcErr
				}
			}
			return err
		}
		if int64(y) >= limit {
			return fmt.Errorf("%w: CCITTFaxDecode exceeds decode limits", ErrBudgetExceeded)
		}
		n, err := dst.Write(row)
		if err != nil {
			return err
		}
		if n != len(row) {
			return io.ErrShortWrite
		}
	}
	return dec.finishErr()
}
