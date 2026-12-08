package main

import (
	"crypto/aes"
	"crypto/cipher"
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
	f := flag.String("f", "raw.mp4", "file")
	keyHex := flag.String("k", "", "key hex")
	flag.Parse()
	d, _ = os.ReadFile(*f)
	key, _ := hex.DecodeString(*keyHex)
	block, _ := aes.NewCipher(key)

	var moov box
	for _, x := range walk(0, len(d)) {
		if x.typ == "moov" {
			moov = x
		}
	}
	trak, _ := find(moov, "trak")
	mdia, _ := find(trak, "mdia")
	minf, _ := find(mdia, "minf")
	stbl, _ := find(minf, "stbl")

	stsz, _ := find(stbl, "stsz")
	p := pstart(stsz)
	cnt := int(binary.BigEndian.Uint32(d[p+8:]))
	sizes := make([]int, cnt)
	for i := range sizes {
		sizes[i] = int(binary.BigEndian.Uint32(d[p+12+i*4:]))
	}
	senc, _ := find(stbl, "senc")
	q := pstart(senc)
	iv := d[q+8 : q+16]

	for _, c := range walk(pstart(moov), moov.e) {
		if c.typ == "stco" {
			break
		}
	}
	// 找到 mdat 起点，样本 0 紧跟其后
	var mdat box
	for _, x := range walk(0, len(d)) {
		if x.typ == "mdat" {
			mdat = x
		}
	}
	off := pstart(mdat)
	sz := sizes[0]
	src := d[off : off+sz]
	fmt.Printf("sample0 off=%d size=%d iv=%s\n", off, sz, hex.EncodeToString(iv))
	fmt.Printf("raw : %s\n", hex.EncodeToString(src[:24]))

	dec := func(name string, counter []byte, start int) {
		out := make([]byte, sz)
		copy(out, src)
		ctr := make([]byte, 16)
		copy(ctr, counter)
		// start 为块内起始偏移（按 16 字节块对齐的字节偏移）
		if start > 0 {
			// 跳过 start 字节的密钥流
			stream := cipher.NewCTR(block, ctr)
			skip := make([]byte, start)
			stream.XORKeyStream(skip, skip)
		}
		stream := cipher.NewCTR(block, ctr)
		skip := make([]byte, start)
		stream.XORKeyStream(skip, skip)
		stream.XORKeyStream(out, out)
		fmt.Printf("%-14s: %s\n", name, hex.EncodeToString(out[:24]))
	}

	c1 := make([]byte, 16)
	copy(c1, iv)
	dec("iv||0", c1, 0)

	c2 := make([]byte, 16)
	copy(c2, iv[0:8])
	// 16 字节 IV 情况
	if len(iv) == 8 {
		c3 := make([]byte, 16)
		copy(c3, iv)
		binary.BigEndian.PutUint32(c3[12:], 0)
		dec("iv||0 (u32)", c3, 0)
	}
	_ = c2
}
