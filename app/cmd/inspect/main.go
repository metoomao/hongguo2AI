package main

import (
	"encoding/binary"
	"encoding/hex"
	"flag"
	"fmt"
	"os"
)

var data []byte

func box(off, end, depth int) {
	for off+8 <= end {
		size := int(binary.BigEndian.Uint32(data[off:]))
		typ := string(data[off+4 : off+8])
		hdr := 8
		if size == 1 {
			size = int(binary.BigEndian.Uint64(data[off+8:]))
			hdr = 16
		} else if size == 0 {
			size = end - off
		}
		if size < hdr || off+size > end {
			fmt.Printf("%s!%s size=%d (bad, extends past %d)\n", ind(depth), typ, size, end)
			return
		}
		extra := ""
		switch typ {
		case "ftyp":
			extra = " brand=" + string(data[off+8:off+12])
		case "mdat":
			extra = fmt.Sprintf(" data=%d", size-hdr)
		case "stsz":
			ss := binary.BigEndian.Uint32(data[off+12:])
			cnt := binary.BigEndian.Uint32(data[off+16:])
			extra = fmt.Sprintf(" sample_size=%d count=%d", ss, cnt)
		case "stco":
			cnt := binary.BigEndian.Uint32(data[off+12:])
			extra = fmt.Sprintf(" entries=%d first=%d", cnt, binary.BigEndian.Uint32(data[off+16:]))
		case "stsc":
			cnt := binary.BigEndian.Uint32(data[off+12:])
			extra = fmt.Sprintf(" entries=%d", cnt)
		case "stts":
			cnt := binary.BigEndian.Uint32(data[off+12:])
			extra = fmt.Sprintf(" entries=%d", cnt)
		case "stss":
			cnt := binary.BigEndian.Uint32(data[off+12:])
			extra = fmt.Sprintf(" sync=%d", cnt)
		case "senc":
			flags := binary.BigEndian.Uint32(data[off+8:])
			cnt := binary.BigEndian.Uint32(data[off+12:])
			extra = fmt.Sprintf(" flags=%x entries=%d first_iv=%s", flags&0xffffff, cnt, hex.EncodeToString(peekIV(off+16, int(cnt))))
		case "tenc":
			ver := data[off+8]
			info := binary.BigEndian.Uint32(data[off+12:]) >> 8 & 0xff
			ivsize := data[off+19]
			kid := data[off+24 : off+40]
			extra = fmt.Sprintf(" ver=%d protected=%d ivsize=%d kid=%s", ver, info, ivsize, hex.EncodeToString(kid))
		case "hvcC", "avcC", "esds":
			extra = fmt.Sprintf(" conf=%s", hex.EncodeToString(data[off+8:min(off+24, off+size)]))
		case "elst":
			cnt := binary.BigEndian.Uint32(data[off+12:])
			extra = fmt.Sprintf(" entries=%d", cnt)
		case "mdhd":
			ts := binary.BigEndian.Uint32(data[off+20:])
			dur := binary.BigEndian.Uint32(data[off+24:])
			extra = fmt.Sprintf(" timescale=%d dur=%d (%.1fs)", ts, dur, float64(dur)/float64(ts))
		case "hdlr":
			extra = " handler=" + string(data[off+16:off+20])
		}
		fmt.Printf("%s%s size=%d%s\n", ind(depth), typ, size, extra)
		switch typ {
		case "moov", "trak", "mdia", "minf", "stbl", "moof", "traf", "sinf", "schi", "mvex":
			box(off+hdr, off+size, depth+1)
		}
		off += size
	}
}

func peekIV(off, cnt int) []byte {
	if cnt == 0 || off+8 > len(data) {
		return nil
	}
	return data[off : off+8]
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}
func ind(d int) string {
	s := ""
	for i := 0; i < d; i++ {
		s += "  "
	}
	return s
}

func main() {
	p := flag.String("f", "sample_head.mp4", "file")
	flag.Parse()
	b, err := os.ReadFile(*p)
	if err != nil {
		panic(err)
	}
	data = b
	fmt.Println("file size:", len(b))
	box(0, len(b), 0)
}
