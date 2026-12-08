package main

import (
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"time"

	"github.com/beilunyang/openhongguo/adapters"
	"github.com/beilunyang/openhongguo/sdk"
)

func main() {
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	cl, err := adapters.NewClient("./anonymous.json", sdk.Options{RetryAttempts: 3})
	if err != nil {
		log.Fatal(err)
	}
	page, err := cl.Discover(ctx, sdk.DiscoverOptions{})
	if err != nil {
		fmt.Println("discover err:", err)
	} else {
		fmt.Printf("discover: %d items\n", len(page.Items))
		for i, it := range page.Items {
			if i > 5 {
				break
			}
			fmt.Printf("  [%s] %s eps=%d cover=%s\n", it.ID, it.Title, it.EpisodeCount, trunc(it.CoverURL, 80))
		}
	}

	if len(page.Items) == 0 {
		return
	}
	sid := page.Items[0].ID
	det, err := cl.GetSeries(ctx, sid)
	if err != nil {
		fmt.Println("series err:", err)
	} else {
		fmt.Printf("series: %s heat=%d type=%v\n", det.Title, det.Heat, det.ContentType)
	}
	eps, err := cl.ListEpisodes(ctx, sid, sdk.EpisodeOptions{})
	if err != nil {
		fmt.Println("episodes err:", err)
		return
	}
	fmt.Printf("episodes: %d\n", len(eps.Items))
	if len(eps.Items) == 0 {
		return
	}
	eid := eps.Items[0].ID
	pb, err := cl.ResolvePlayback(ctx, eid, sdk.PlaybackOptions{})
	fmt.Println("playback err:", err)
	if pb == nil {
		return
	}
	fmt.Printf("protected=%v streams=%d audio=%v dur=%d\n", pb.Protected, len(pb.Streams), pb.AudioURL != "", pb.DurationSeconds)
	for _, s := range pb.Streams {
		fmt.Printf("  %s %s %dx%d %s size=%d url=%s\n", s.Definition, s.Codec, s.Width, s.Height, s.Encryption, s.Size, trunc(s.URL, 90))
	}
	if len(pb.Streams) == 0 {
		return
	}
	key, kerr := sdk.ContentKey(pb)
	if kerr != nil {
		fmt.Println("contentkey err:", kerr)
	} else {
		fmt.Println("contentkey:", key.Hex, key.Version)
	}
	// 下载头部，检查 box 结构
	st := pb.Streams[0]
	req, _ := http.NewRequest("GET", st.URL, nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		fmt.Println("dl err:", err)
		return
	}
	defer resp.Body.Close()
	fmt.Println("http status:", resp.StatusCode, "len:", resp.ContentLength, "ct:", resp.Header.Get("Content-Type"))
	head := make([]byte, 3<<20)
	n, _ := io.ReadFull(resp.Body, head)
	head = head[:n]
	os.WriteFile("sample_head.mp4", head, 0644)
	fmt.Println("saved head bytes:", n)
	scanBoxes(head, 0, 0)
}

func scanBoxes(b []byte, off, depth int) {
	for off+8 <= len(b) {
		size := int(binary.BigEndian.Uint32(b[off:]))
		typ := string(b[off+4 : off+8])
		hdr := 8
		if size == 1 && off+16 <= len(b) {
			size = int(binary.BigEndian.Uint64(b[off+8:]) )
			hdr = 16
		}
		if size < hdr || off+size > len(b) {
			fmt.Printf("%sbox %s size=%d (truncated/extends)\n", indent(depth), typ, size)
			if typ == "moov" || typ == "trak" || typ == "mdia" || typ == "minf" || typ == "stbl" || typ == "moof" || typ == "traf" {
				scanBoxes(b[off+hdr:], 0, depth+1)
			}
			return
		}
		fmt.Printf("%sbox %s size=%d\n", indent(depth), typ, size)
		if typ == "moov" || typ == "trak" || typ == "mdia" || typ == "minf" || typ == "stbl" || typ == "moof" || typ == "traf" || typ == "sinf" || typ == "schm" {
			scanBoxes(b[off+hdr:off+size], off+hdr, depth+1)
		}
		off += size
	}
}

func indent(d int) string {
	s := ""
	for i := 0; i < d; i++ {
		s += "  "
	}
	return s
}

func trunc(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "..."
}
