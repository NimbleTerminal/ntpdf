// Copyright (c) 2026 Neomantra Corp
// SPDX-License-Identifier: MIT
//
// Command gen_cjk_cmaps compiles Adobe's BSD-3-Clause CMap resources
// (https://github.com/adobe-type-tools/cmap-resources) for all ISO 32000-2
// §9.7.5.2 Table 116 predefined PDF CMaps (plus referenced usecmap bases) into
// native/text/cjk_cmaps.bin.gz.
//
//go:build ignore

package main

import (
	"bytes"
	"compress/gzip"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

var table116CMaps = []string{
	// Chinese Simplified (Adobe-GB1)
	"GB-EUC-H", "GB-EUC-V", "GBpc-EUC-H", "GBpc-EUC-V",
	"GBK-EUC-H", "GBK-EUC-V", "GBKp-EUC-H", "GBKp-EUC-V",
	"GBK2K-H", "GBK2K-V",
	"UniGB-UCS2-H", "UniGB-UCS2-V", "UniGB-UTF16-H", "UniGB-UTF16-V",
	// Chinese Traditional (Adobe-CNS1)
	"B5pc-H", "B5pc-V", "HKscs-B5-H", "HKscs-B5-V",
	"ETen-B5-H", "ETen-B5-V", "ETenms-B5-H", "ETenms-B5-V",
	"CNS-EUC-H", "CNS-EUC-V",
	"UniCNS-UCS2-H", "UniCNS-UCS2-V", "UniCNS-UTF16-H", "UniCNS-UTF16-V",
	// Japanese (Adobe-Japan1)
	"83pv-RKSJ-H", "90ms-RKSJ-H", "90ms-RKSJ-V", "90msp-RKSJ-H", "90msp-RKSJ-V",
	"90pv-RKSJ-H", "90pv-RKSJ-V", "78-EUC-H", "78-EUC-V", "78-H", "78-V",
	"78-RKSJ-H", "78-RKSJ-V", "78ms-RKSJ-H", "78ms-RKSJ-V",
	"Add-H", "Add-V", "Add-RKSJ-H", "Add-RKSJ-V", "EUC-H", "EUC-V",
	"Ext-H", "Ext-V", "Ext-RKSJ-H", "Ext-RKSJ-V", "H", "V",
	"NWP-H", "NWP-V", "RKSJ-H", "RKSJ-V", "Roman", "WP-Symbol", "Hankaku", "Hiragana", "Katakana",
	"UniJIS-UCS2-H", "UniJIS-UCS2-V", "UniJIS-UCS2-HW-H", "UniJIS-UCS2-HW-V",
	"UniJIS-UTF16-H", "UniJIS-UTF16-V", "UniJIS2004-UTF16-H", "UniJIS2004-UTF16-V",
	// Korean (Adobe-Korea1)
	"KSC-EUC-H", "KSC-EUC-V", "KSC-H", "KSC-V", "KSC-Johab-H", "KSC-Johab-V",
	"KSCms-UHC-H", "KSCms-UHC-V", "KSCms-UHC-HW-H", "KSCms-UHC-HW-V",
	"KSCpc-EUC-H", "KSCpc-EUC-V",
	"UniKS-UCS2-H", "UniKS-UCS2-V", "UniKS-UTF16-H", "UniKS-UTF16-V",
}

type csEntry struct {
	bl     uint8
	lo, hi uint32
}

type rngEntry struct {
	bl     uint8
	lo, hi uint32
	cid    uint32
}

type parsedFile struct {
	name   string
	base   string
	wmode  uint8
	cs     []csEntry
	ranges []rngEntry
}

var (
	reWMode   = regexp.MustCompile(`/WMode\s+1\s+def`)
	reUseCMap = regexp.MustCompile(`/(\S+)\s+usecmap`)
	reCSBlock = regexp.MustCompile(`(?s)begincodespacerange(.*?)endcodespacerange`)
	reCSPair  = regexp.MustCompile(`<([0-9A-Fa-f]+)>\s*<([0-9A-Fa-f]+)>`)
	reRgBlock = regexp.MustCompile(`(?s)begincidrange(.*?)endcidrange`)
	reRgRow   = regexp.MustCompile(`<([0-9A-Fa-f]+)>\s*<([0-9A-Fa-f]+)>\s*(\d+)`)
	reChBlock = regexp.MustCompile(`(?s)begincidchar(.*?)endcidchar`)
	reChRow   = regexp.MustCompile(`<([0-9A-Fa-f]+)>\s*(\d+)`)
)

func parseHexU32(h string) (uint8, uint32) {
	b, err := hex.DecodeString(h)
	if err != nil || len(b) == 0 || len(b) > 4 {
		return 0, 0
	}
	var v uint32
	for _, c := range b {
		v = (v << 8) | uint32(c)
	}
	return uint8(len(b)), v
}

func main() {
	srcRoot := "/tmp/cmap-resources-master"
	if len(os.Args) > 1 {
		srcRoot = os.Args[1]
	}
	matches, err := filepath.Glob(filepath.Join(srcRoot, "*", "CMap", "*"))
	if err != nil || len(matches) == 0 {
		panic("no CMap files found under " + srcRoot)
	}
	byName := make(map[string]string, len(matches))
	for _, m := range matches {
		byName[filepath.Base(m)] = m
	}

	needed := make(map[string]bool)
	var queue []string
	for _, nm := range table116CMaps {
		needed[nm] = true
		queue = append(queue, nm)
	}
	for len(queue) > 0 {
		nm := queue[len(queue)-1]
		queue = queue[:len(queue)-1]
		p, ok := byName[nm]
		if !ok {
			panic("missing CMap: " + nm)
		}
		raw, err := os.ReadFile(p)
		if err != nil {
			panic(err)
		}
		for _, m := range reUseCMap.FindAllStringSubmatch(string(raw), -1) {
			if !needed[m[1]] {
				needed[m[1]] = true
				queue = append(queue, m[1])
			}
		}
	}

	names := make([]string, 0, len(needed))
	for nm := range needed {
		names = append(names, nm)
	}
	sort.Strings(names)

	var out bytes.Buffer
	out.WriteString("NTCJ") // magic
	_ = binary.Write(&out, binary.BigEndian, uint16(len(names)))

	totalRanges := 0
	for _, nm := range names {
		raw, _ := os.ReadFile(byName[nm])
		txt := string(raw)
		pf := parsedFile{name: nm}
		if reWMode.MatchString(txt) {
			pf.wmode = 1
		}
		if m := reUseCMap.FindStringSubmatch(txt); len(m) == 2 {
			pf.base = m[1]
		}
		for _, blk := range reCSBlock.FindAllStringSubmatch(txt, -1) {
			for _, pr := range reCSPair.FindAllStringSubmatch(blk[1], -1) {
				bl1, lo := parseHexU32(pr[1])
				bl2, hi := parseHexU32(pr[2])
				if bl1 > 0 && bl1 == bl2 {
					pf.cs = append(pf.cs, csEntry{bl: bl1, lo: lo, hi: hi})
				}
			}
		}
		for _, blk := range reRgBlock.FindAllStringSubmatch(txt, -1) {
			for _, row := range reRgRow.FindAllStringSubmatch(blk[1], -1) {
				bl1, lo := parseHexU32(row[1])
				bl2, hi := parseHexU32(row[2])
				cid, _ := strconv.ParseUint(row[3], 10, 32)
				if bl1 > 0 && bl1 == bl2 && hi >= lo {
					pf.ranges = append(pf.ranges, rngEntry{bl: bl1, lo: lo, hi: hi, cid: uint32(cid)})
				}
			}
		}
		for _, blk := range reChBlock.FindAllStringSubmatch(txt, -1) {
			for _, row := range reChRow.FindAllStringSubmatch(blk[1], -1) {
				bl1, lo := parseHexU32(row[1])
				cid, _ := strconv.ParseUint(row[2], 10, 32)
				if bl1 > 0 {
					pf.ranges = append(pf.ranges, rngEntry{bl: bl1, lo: lo, hi: lo, cid: uint32(cid)})
				}
			}
		}
		// Coalesce adjacent singletons/ranges to minimize table size!
		sort.Slice(pf.ranges, func(i, j int) bool {
			if pf.ranges[i].bl != pf.ranges[j].bl {
				return pf.ranges[i].bl < pf.ranges[j].bl
			}
			return pf.ranges[i].lo < pf.ranges[j].lo
		})
		var merged []rngEntry
		for _, r := range pf.ranges {
			if len(merged) > 0 {
				last := &merged[len(merged)-1]
				if last.bl == r.bl && last.hi+1 == r.lo && last.cid+(last.hi-last.lo)+1 == r.cid {
					last.hi = r.hi
					continue
				}
			}
			merged = append(merged, r)
		}
		pf.ranges = merged
		totalRanges += len(pf.ranges)

		out.WriteByte(byte(len(pf.name)))
		out.WriteByte(byte(len(pf.base)))
		out.WriteByte(pf.wmode)
		out.WriteString(pf.name)
		out.WriteString(pf.base)
		_ = binary.Write(&out, binary.BigEndian, uint16(len(pf.cs)))
		for _, c := range pf.cs {
			out.WriteByte(c.bl)
			_ = binary.Write(&out, binary.BigEndian, c.lo)
			_ = binary.Write(&out, binary.BigEndian, c.hi)
		}
		_ = binary.Write(&out, binary.BigEndian, uint32(len(pf.ranges)))
		var prevLo, prevCID int64
		for _, r := range pf.ranges {
			out.WriteByte(r.bl)
			putVarint(&out, int64(r.lo)-prevLo)
			putUvarint(&out, uint64(r.hi-r.lo))
			putVarint(&out, int64(r.cid)-prevCID)
			prevLo = int64(r.lo)
			prevCID = int64(r.cid)
		}
	}

	var gzBuf bytes.Buffer
	gz, _ := gzip.NewWriterLevel(&gzBuf, gzip.BestCompression)
	_, _ = gz.Write(out.Bytes())
	_ = gz.Close()

	dst := filepath.Join("native", "text", "cjk_cmaps.bin.gz")
	if err := os.WriteFile(dst, gzBuf.Bytes(), 0o644); err != nil {
		panic(err)
	}
	fmt.Printf("Wrote %s: %d CMaps (%s), %d coalesced ranges, raw=%d B, gzip=%d B (%.1f KB)\n",
		dst, len(names), strings.Join(names[:5], ",")+"...", totalRanges, out.Len(), gzBuf.Len(), float64(gzBuf.Len())/1024.0)
}

func putUvarint(b *bytes.Buffer, v uint64) {
	var tmp [binary.MaxVarintLen64]byte
	n := binary.PutUvarint(tmp[:], v)
	b.Write(tmp[:n])
}

func putVarint(b *bytes.Buffer, v int64) {
	var tmp [binary.MaxVarintLen64]byte
	n := binary.PutVarint(tmp[:], v)
	b.Write(tmp[:n])
}
