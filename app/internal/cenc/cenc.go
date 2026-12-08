// Package cenc 实现红果短剧（Hongguo）CENC-AES-CTR 分集解密。
//
// 红果的分集是普通（非分片）MP4，加密信息放在每个 trak 的 stbl/senc 里，
// 每条样本一个 8 或 16 字节 IV，全样本加密（无 subsample）。密钥由
// openhongguo 的 ContentKey 在本地推导，这里只做字节流层面的还原。
package cenc

import (
	"crypto/aes"
	"crypto/cipher"
	"encoding/binary"
	"errors"
	"fmt"
)

type trakInfo struct {
	sizes   []int64
	offsets []int64
	ivs     [][]byte
	ivSize  int
}

// Decrypt 就地解密一个完整分集文件。
func Decrypt(data []byte, key []byte) error {
	if len(key) != 16 && len(key) != 32 {
		return fmt.Errorf("unexpected key length %d", len(key))
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return err
	}
	traks, err := parseMovie(data)
	if err != nil {
		return err
	}
	total := 0
	for _, t := range traks {
		if len(t.ivs) == 0 {
			continue
		}
		for i := range t.sizes {
			if i >= len(t.ivs) {
				break
			}
			off := t.offsets[i]
			size := t.sizes[i]
			if size <= 0 || off < 0 || off+size > int64(len(data)) {
				continue
			}
			iv := t.ivs[i]
			ctr := make([]byte, 16)
			copy(ctr, iv)
			stream := cipher.NewCTR(block, ctr)
			stream.XORKeyStream(data[off:off+size], data[off:off+size])
			total++
		}
	}
	if total == 0 {
		return errors.New("no encrypted samples found")
	}
	return nil
}

// IsEncrypted 判断文件是否带 sample encryption 信息。
func IsEncrypted(data []byte) bool {
	traks, err := parseMovie(data)
	if err != nil {
		return false
	}
	for _, t := range traks {
		if len(t.ivs) > 0 {
			return true
		}
	}
	return false
}

type boxRef struct {
	typ        string
	start, end int
}

func walk(data []byte, pos, end int) []boxRef {
	var out []boxRef
	for pos+8 <= end {
		size := int(binary.BigEndian.Uint32(data[pos:]))
		typ := string(data[pos+4 : pos+8])
		hdr := 8
		if size == 1 {
			if pos+16 > end {
				break
			}
			size = int(binary.BigEndian.Uint64(data[pos+8:]))
			hdr = 16
		} else if size == 0 {
			size = end - pos
		}
		if size < hdr || pos+size > end {
			break
		}
		out = append(out, boxRef{typ: typ, start: pos, end: pos + size})
		pos += size
	}
	return out
}

func child(data []byte, b boxRef, typ string) (boxRef, bool) {
	hdr := 8
	if b.end-b.start > 0 && binary.BigEndian.Uint32(data[b.start:]) == 1 {
		hdr = 16
	}
	for _, c := range walk(data, b.start+hdr, b.end) {
		if c.typ == typ {
			return c, true
		}
	}
	return boxRef{}, false
}

func children(data []byte, b boxRef, typ string) []boxRef {
	hdr := 8
	if b.end-b.start > 0 && binary.BigEndian.Uint32(data[b.start:]) == 1 {
		hdr = 16
	}
	var out []boxRef
	for _, c := range walk(data, b.start+hdr, b.end) {
		if c.typ == typ {
			out = append(out, c)
		}
	}
	return out
}

func payloadStart(data []byte, b boxRef) int {
	if binary.BigEndian.Uint32(data[b.start:]) == 1 {
		return b.start + 16
	}
	return b.start + 8
}

func parseMovie(data []byte) ([]trakInfo, error) {
	var moov boxRef
	found := false
	for _, b := range walk(data, 0, len(data)) {
		if b.typ == "moov" {
			moov, found = b, true
			break
		}
	}
	if !found {
		return nil, errors.New("moov box not found")
	}
	var out []trakInfo
	for _, trak := range children(data, moov, "trak") {
		stbl, ok := child(data, trak, "mdia")
		if !ok {
			continue
		}
		if minf, ok2 := child(data, stbl, "minf"); ok2 {
			if st, ok3 := child(data, minf, "stbl"); ok3 {
				t, err := parseStbl(data, st)
				if err != nil {
					return nil, err
				}
				out = append(out, t)
			}
		}
	}
	return out, nil
}

func parseStbl(data []byte, stbl boxRef) (trakInfo, error) {
	var t trakInfo

	stsz, ok := child(data, stbl, "stsz")
	if !ok {
		return t, nil
	}
	ps := payloadStart(data, stsz)
	constSize := int64(binary.BigEndian.Uint32(data[ps+4:]))
	count := int(binary.BigEndian.Uint32(data[ps+8:]))
	t.sizes = make([]int64, count)
	if constSize != 0 {
		for i := range t.sizes {
			t.sizes[i] = constSize
		}
	} else {
		for i := 0; i < count; i++ {
			o := ps + 12 + i*4
			if o+4 > stbl.end {
				return t, errors.New("stsz truncated")
			}
			t.sizes[i] = int64(binary.BigEndian.Uint32(data[o:]))
		}
	}

	// 块偏移
	var chunkOffsets []int64
	if stco, ok := child(data, stbl, "stco"); ok {
		p := payloadStart(data, stco)
		n := int(binary.BigEndian.Uint32(data[p+4:]))
		for i := 0; i < n; i++ {
			chunkOffsets = append(chunkOffsets, int64(binary.BigEndian.Uint32(data[p+8+i*4:])))
		}
	} else if co64, ok := child(data, stbl, "co64"); ok {
		p := payloadStart(data, co64)
		n := int(binary.BigEndian.Uint32(data[p+4:]))
		for i := 0; i < n; i++ {
			chunkOffsets = append(chunkOffsets, int64(binary.BigEndian.Uint64(data[p+8+i*8:])))
		}
	}

	// stsc: first_chunk / samples_per_chunk
	var stsc []struct{ first, spc int }
	if b, ok := child(data, stbl, "stsc"); ok {
		p := payloadStart(data, b)
		n := int(binary.BigEndian.Uint32(data[p+4:]))
		for i := 0; i < n; i++ {
			o := p + 8 + i*12
			stsc = append(stsc, struct{ first, spc int }{
				first: int(binary.BigEndian.Uint32(data[o:])),
				spc:   int(binary.BigEndian.Uint32(data[o+4:])),
			})
		}
	}

	// 由 chunk 偏移 + 每块样本数推出每个样本的文件偏移
	t.offsets = make([]int64, count)
	sample := 0
	for ci, off := range chunkOffsets {
		spc := 0
		chunkNo := ci + 1
		for i := len(stsc) - 1; i >= 0; i-- {
			if chunkNo >= stsc[i].first {
				spc = stsc[i].spc
				break
			}
		}
		cur := off
		for k := 0; k < spc && sample < count; k++ {
			t.offsets[sample] = cur
			cur += t.sizes[sample]
			sample++
		}
		if sample >= count {
			break
		}
	}

	// senc: 每条样本的 IV
	if senc, ok := child(data, stbl, "senc"); ok {
		p := payloadStart(data, senc)
		flags := binary.BigEndian.Uint32(data[p:])
		n := int(binary.BigEndian.Uint32(data[p+4:]))
		ivSize := 0
		// 优先从 saiz 读每条 entry 的长度（减去 subsample 计数 2 字节）
		if saiz, ok2 := child(data, stbl, "saiz"); ok2 {
			q := payloadStart(data, saiz)
			def := int(data[q+4]) // version/flags(4) 之后是 default_sample_info_size
			if flags&0x02 != 0 && def >= 2 {
				ivSize = def - 2
			} else {
				ivSize = def
			}
		}
		if ivSize == 0 {
			// 回退：按总长度均分
			rest := senc.end - (p + 8)
			if n > 0 {
				ivSize = rest / n
			}
			if ivSize > 16 {
				ivSize = 16
			}
		}
		if ivSize < 8 || ivSize > 16 || flags&0x02 != 0 {
			t.ivs = nil
			return t, nil
		}
		pos := p + 8
		t.ivs = make([][]byte, 0, n)
		for i := 0; i < n; i++ {
			if pos+ivSize > senc.end {
				break
			}
			iv := make([]byte, ivSize)
			copy(iv, data[pos:pos+ivSize])
			t.ivs = append(t.ivs, iv)
			pos += ivSize
		}
		t.ivSize = ivSize
	}
	return t, nil
}

// Normalize 解密后把样本描述从 encv/enca 还原成原始编码（hvc1/avc1/mp4a），
// 并把 sinf / senc / saiz / saio / pssh 等加密相关盒子改写成 free。
//
// 这里刻意保持盒子总长度不变（改类型而不是删除），这样 stco/co64 里的
// 文件偏移不用重算，处理可以完全就地完成。
func Normalize(data []byte) error {
	var moov boxRef
	found := false
	for _, b := range walk(data, 0, len(data)) {
		if b.typ == "moov" {
			moov, found = b, true
			break
		}
	}
	if !found {
		return errors.New("moov box not found")
	}
	for _, trak := range children(data, moov, "trak") {
		mdia, ok := child(data, trak, "mdia")
		if !ok {
			continue
		}
		minf, ok := child(data, mdia, "minf")
		if !ok {
			continue
		}
		stbl, ok := child(data, minf, "stbl")
		if !ok {
			continue
		}
		// 加密辅助盒子统一抹成 free
		for _, typ := range []string{"senc", "saiz", "saio", "pssh"} {
			for _, b := range children(data, stbl, typ) {
				copy(data[b.start+4:b.start+8], "free")
			}
		}
		stsd, ok := child(data, stbl, "stsd")
		if !ok {
			continue
		}
		p := payloadStart(data, stsd) + 8 // version/flags + entry_count
		for p+8 <= stsd.end {
			size := int(binary.BigEndian.Uint32(data[p:]))
			typ := string(data[p+4 : p+8])
			if size < 8 || p+size > stsd.end {
				break
			}
			if typ == "encv" || typ == "enca" {
				entry := boxRef{typ: typ, start: p, end: p + size}
				if err := fixEntry(data, entry); err != nil {
					return err
				}
			}
			p += size
		}
	}
	return nil
}

// fixEntry 把一条加密样本描述改写为明文描述。
func fixEntry(data []byte, entry boxRef) error {
	// VisualSampleEntry 固定字段 78 字节，AudioSampleEntry 28 字节。
	off := entry.start + 8
	if entry.typ == "encv" {
		off += 78
	} else {
		off += 28
	}
	var sinf boxRef
	foundSinf := false
	for _, c := range walk(data, off, entry.end) {
		switch c.typ {
		case "sinf":
			sinf, foundSinf = c, true
		case "wave": // QuickTime 风格，sinf 嵌在 wave 里
			for _, cc := range walk(data, c.start+8, c.end) {
				if cc.typ == "sinf" {
					sinf, foundSinf = cc, true
				}
			}
		}
	}
	if !foundSinf {
		return nil
	}
	frma, ok := child(data, sinf, "frma")
	if !ok {
		return errors.New("sinf without frma")
	}
	fs := payloadStart(data, frma)
	if fs+4 > frma.end {
		return errors.New("frma truncated")
	}
	orig := string(data[fs : fs+4])
	copy(data[entry.start+4:entry.start+8], orig)
	copy(data[sinf.start+4:sinf.start+8], "free")
	return nil
}
