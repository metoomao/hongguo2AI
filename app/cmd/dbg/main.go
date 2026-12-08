package main

import (
	"encoding/binary"
	"encoding/hex"
	"flag"
	"fmt"
	"os"
)

var d []byte

type box struct{ typ string; s, e int }

func walk(pos, end int) []box {
	var out []box
	for pos+8 <= end {
		size := int(binary.BigEndian.Uint32(d[pos:]))
		typ := string(d[pos+4 : pos+8])
		hdr := 8
		if size == 1 {
			size = int(binary.BigEndian.Uint64(d[pos+8:]))
			hdr = 16
		} else if size == 0 {
			size = end - pos
		}
		if size < hdr || pos+size > end {
			break
		}
		out = append(out, box{typ, pos, pos + size})
		pos += size
	}
	return out
}
func find(b box, typ string) (box, bool) {
	for _, c := range walk(pstart(b), b.e) {
		if c.typ == typ {
			return c, true
		}
	}
	return box{}, false
}
func pstart(b box) int {
	if binary.BigEndian.Uint32(d[b.s:]) == 1 {
		return b.s + 16
	}
	return b.s + 8
}

func main() {
	f := flag.String("f", "plain.mp4", "file")
	flag.Parse()
	b, _ := os.ReadFile(*f)
	d = b
	fmt.Println("size", len(b))
	var moov box
	for _, x := range walk(0, len(d)) {
		fmt.Println("top:", x.typ, x.s, x.e)
		if x.typ == "moov" {
			moov = x
		}
	}
	for i, trak := range walk(pstart(moov), moov.e) {
		if trak.typ != "trak" {
			continue
		}
		mdia, _ := find(trak, "mdia")
		minf, _ := find(mdia, "minf")
		stbl, _ := find(minf, "stbl")
		hdlr, _ := find(mdia, "hdlr")
		fmt.Printf("trak%d handler=%s\n", i, string(d[pstart(hdlr)+8:pstart(hdlr)+12]))
		printStbl(stbl)
	}
}

func printStbl(stbl box) {
	stsz, _ := find(stbl, "stsz")
	p := pstart(stsz)
	ss := int(binary.BigEndian.Uint32(d[p+4:]))
	cnt := int(binary.BigEndian.Uint32(d[p+8:]))
	fmt.Printf("  stsz const=%d count=%d\n", ss, cnt)
	sizes := make([]int, cnt)
	if ss != 0 {
		for i := range sizes {
			sizes[i] = ss
		}
	} else {
		for i := 0; i < cnt; i++ {
			sizes[i] = int(binary.BigEndian.Uint32(d[p+12+i*4:]))
		}
	}
	fmt.Printf("  first sizes: %v\n", sizes[:6])

	var chunks []int
	if stco, ok := find(stbl, "stco"); ok {
		q := pstart(stco)
		n := int(binary.BigEndian.Uint32(d[q+4:]))
		for i := 0; i < n; i++ {
			chunks = append(chunks, int(binary.BigEndian.Uint32(d[q+8+i*4:])))
		}
	}
	fmt.Printf("  chunks=%d first=%v\n", len(chunks), chunks[:min(4, len(chunks))])

	if stsc, ok := find(stbl, "stsc"); ok {
		q := pstart(stsc)
		n := int(binary.BigEndian.Uint32(d[q+4:]))
		fmt.Printf("  stsc entries=%d\n", n)
		for i := 0; i < min(4, n); i++ {
			o := q + 8 + i*12
			fmt.Printf("    first_chunk=%d spc=%d sdi=%d\n",
				binary.BigEndian.Uint32(d[o:]), binary.BigEndian.Uint32(d[o+4:]), binary.BigEndian.Uint32(d[o+8:]))
		}
	}
	if saiz, ok := find(stbl, "saiz"); ok {
		q := pstart(saiz)
		fmt.Printf("  saiz verflags=%x defsize=%d count=%d\n",
			binary.BigEndian.Uint32(d[q:]), d[q+4], binary.BigEndian.Uint32(d[q+5:]))
	}
	if senc, ok := find(stbl, "senc"); ok {
		q := pstart(senc)
		n := binary.BigEndian.Uint32(d[q+4:])
		fmt.Printf("  senc flags=%x count=%d size=%d entries_calc=%d first_iv=%s\n",
			binary.BigEndian.Uint32(d[q:]), n, senc.e-senc.s, (senc.e-q-8)/int(max(1, int(n))),
			hex.EncodeToString(d[q+8:q+16]))
	}
	// 用 chunk 偏移 + 大小推第一条样本
	if len(chunks) > 0 {
		off := chunks[0]
		fmt.Printf("  first sample @%d len=%d hex=% x\n", off, sizes[0], d[off:min(off+24, len(d))])
	}
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}
func max(a, b int) int {
	if a > b {
		return a
	}
	return b
}
