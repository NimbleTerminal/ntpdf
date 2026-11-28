// Copyright (c) 2026 Neomantra Corp
// SPDX-License-Identifier: MIT

package conformance

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"nimbleterminal.dev/ntpdf/native"
	"nimbleterminal.dev/ntpdf/render"
)

var (
	reIndirectObj = regexp.MustCompile(`(?ms)(\d+)\s+(\d+)\s+obj\b(.*?)\bendobj\b`)
	reStreamBlock = regexp.MustCompile(`(?ms)^(.*?<<.*?>>\s*)stream\r?\n(.*?)\r?\nendstream\s*$`)
	reLengthEntry = regexp.MustCompile(`/Length\s+\d+`)
	reRootRef     = regexp.MustCompile(`/Root\s+(\d+)\s+\d+\s+R`)
)

type rawPDFObj struct {
	id   int
	gen  int
	body []byte
}

// ReduceResult reports the outcome of `ntpdf-conform reduce <file> <page>`.
type ReduceResult struct {
	OriginalBytes int
	ReducedBytes  int
	SavedPath     string
	Signature     string
}

// ReduceFailingPDF shrinks a failing or diffing PDF by deleting removable
// indirect objects and bisecting uncompressed content-stream lines while
// preserving the failure outcome signature on 1-indexed pageNum, then writes
// the minimized reproducer to outDir (default conformance/regress/).
func ReduceFailingPDF(ctx context.Context, pdfPath string, pageNum int, outDir string, oracle *Oracle, profile native.Profile) (*ReduceResult, error) {
	if profile.Name == "" && len(profile.Gates) == 0 {
		profile = native.StrictProfile()
	}
	orig, err := os.ReadFile(pdfPath)
	if err != nil {
		return nil, err
	}

	sig := failureSignature(ctx, orig, pageNum, oracle, profile)
	if sig == "" || sig == "PASS" {
		return nil, fmt.Errorf("%s page %d currently evaluates as %q (nothing to reduce)", pdfPath, pageNum, sig)
	}

	best := orig
	objs, rootID, ok := parseRawObjects(orig)
	if ok && len(objs) > 1 {
		// Pass 1: greedily remove whole indirect objects (except Catalog root)
		// whenever the rebuilt PDF keeps the exact same failure signature.
		for i := len(objs) - 1; i >= 0; i-- {
			if objs[i].id == rootID {
				continue
			}
			candObjs := append([]rawPDFObj{}, objs[:i]...)
			candObjs = append(candObjs, objs[i+1:]...)
			candBytes := rebuildSimplePDF(candObjs, rootID)
			if len(candBytes) < len(best) && failureSignature(ctx, candBytes, pageNum, oracle, profile) == sig {
				objs = candObjs
				best = candBytes
			}
		}

		// Pass 2: line-by-line delta reduction inside uncompressed stream bodies
		// (shrinks content streams to the minimal operator sequence).
		for idx := range objs {
			m := reStreamBlock.FindSubmatch(objs[idx].body)
			if m == nil || bytes.Contains(m[1], []byte("/Filter")) {
				continue
			}
			dictPart, streamData := m[1], m[2]
			lines := bytes.Split(streamData, []byte("\n"))
			if len(lines) <= 1 {
				continue
			}
			changed := true
			for changed && len(lines) > 1 {
				changed = false
				for li := len(lines) - 1; li >= 0; li-- {
					trialLines := append([][]byte{}, lines[:li]...)
					trialLines = append(trialLines, lines[li+1:]...)
					trialStream := bytes.Join(trialLines, []byte("\n"))
					newDict := reLengthEntry.ReplaceAll(dictPart, []byte(fmt.Sprintf("/Length %d", len(trialStream))))
					newBody := bytes.Join([][]byte{newDict, []byte("stream\n"), trialStream, []byte("\nendstream")}, nil)

					savedBody := objs[idx].body
					objs[idx].body = newBody
					candBytes := rebuildSimplePDF(objs, rootID)
					if len(candBytes) < len(best) && failureSignature(ctx, candBytes, pageNum, oracle, profile) == sig {
						lines = trialLines
						best = candBytes
						changed = true
					} else {
						objs[idx].body = savedBody
					}
				}
			}
		}
	}

	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return nil, err
	}
	sum := sha256.Sum256(best)
	short := hex.EncodeToString(sum[:6])
	base := strings.TrimSuffix(filepath.Base(pdfPath), filepath.Ext(pdfPath))
	outPath := filepath.Join(outDir, fmt.Sprintf("regress-%s-p%d-%s.pdf", base, pageNum, short))
	if err := os.WriteFile(outPath, best, 0o644); err != nil {
		return nil, err
	}
	return &ReduceResult{
		OriginalBytes: len(orig),
		ReducedBytes:  len(best),
		SavedPath:     outPath,
		Signature:     sig,
	}, nil
}

func failureSignature(ctx context.Context, data []byte, pageNum int, _ *Oracle, profile native.Profile) string {
	pctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	var (
		nr       render.Renderer
		openErr  error
		panicked any
	)
	func() {
		defer func() { panicked = recover() }()
		nr, openErr = render.OpenNative("reduce-probe", data, profile)
	}()
	var perr *native.PanicError
	if panicked != nil || errors.As(openErr, &perr) {
		return "PANIC"
	}
	if nr != nil {
		defer nr.Close()
	}
	if openErr != nil {
		return classifyReduceError(openErr)
	}
	_, rerr := nr.RenderPage(pctx, pageNum, render.Options{DPI: 72})
	if rerr != nil {
		return classifyReduceError(rerr)
	}
	return "PASS"
}

func classifyReduceError(err error) string {
	var perr *native.PanicError
	if errors.As(err, &perr) {
		return "PANIC"
	}
	var dec *native.DeclinedError
	if errors.As(err, &dec) {
		return dec.Label()
	}
	head := err.Error()
	if len(head) > 32 {
		head = head[:32]
	}
	return "ERROR:" + head
}

func parseRawObjects(data []byte) ([]rawPDFObj, int, bool) {
	rm := reRootRef.FindSubmatch(data)
	if rm == nil {
		return nil, 0, false
	}
	rootID, err := strconv.Atoi(string(rm[1]))
	if err != nil || rootID <= 0 {
		return nil, 0, false
	}
	matches := reIndirectObj.FindAllSubmatch(data, -1)
	if len(matches) == 0 {
		return nil, 0, false
	}
	var out []rawPDFObj
	seen := map[int]bool{}
	for _, m := range matches {
		id, e1 := strconv.Atoi(string(m[1]))
		gen, e2 := strconv.Atoi(string(m[2]))
		if e1 != nil || e2 != nil || id <= 0 || seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, rawPDFObj{id: id, gen: gen, body: bytes.TrimSpace(m[3])})
	}
	if !seen[rootID] {
		return nil, 0, false
	}
	return out, rootID, true
}

func rebuildSimplePDF(objs []rawPDFObj, rootID int) []byte {
	var buf bytes.Buffer
	buf.WriteString("%PDF-1.4\n")
	maxID := rootID
	for _, o := range objs {
		if o.id > maxID {
			maxID = o.id
		}
	}
	offsets := make(map[int]int, len(objs))
	for _, o := range objs {
		offsets[o.id] = buf.Len()
		fmt.Fprintf(&buf, "%d %d obj\n", o.id, o.gen)
		buf.Write(o.body)
		buf.WriteString("\nendobj\n")
	}
	xrefOff := buf.Len()
	fmt.Fprintf(&buf, "xref\n0 %d\n0000000000 65535 f \n", maxID+1)
	for id := 1; id <= maxID; id++ {
		if off, ok := offsets[id]; ok {
			fmt.Fprintf(&buf, "%010d 00000 n \n", off)
		} else {
			buf.WriteString("0000000000 65535 f \n")
		}
	}
	fmt.Fprintf(&buf, "trailer\n<< /Size %d /Root %d 0 R >>\nstartxref\n%d\n%%%%EOF\n",
		maxID+1, rootID, xrefOff)
	return buf.Bytes()
}
