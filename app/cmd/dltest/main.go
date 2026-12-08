package main

import (
	"context"
	"encoding/hex"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"time"

	"hongguo-pc/internal/cenc"

	"github.com/beilunyang/openhongguo/adapters"
	"github.com/beilunyang/openhongguo/sdk"
)

func main() {
	ctx, cancel := context.WithTimeout(context.Background(), 180*time.Second)
	defer cancel()
	cl, err := adapters.NewClient("./anonymous.json", sdk.Options{RetryAttempts: 3})
	if err != nil {
		log.Fatal(err)
	}
	page, err := cl.Discover(ctx, sdk.DiscoverOptions{})
	if err != nil {
		log.Fatal(err)
	}
	// 选一部真人短剧
	sid := page.Items[0].ID
	for _, it := range page.Items {
		sid = it.ID
		break
	}
	eps, err := cl.ListEpisodes(ctx, sid, sdk.EpisodeOptions{})
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println("series", sid, "episodes", len(eps.Items))
	eid := eps.Items[1].ID
	pb, err := cl.ResolvePlayback(ctx, eid, sdk.PlaybackOptions{})
	fmt.Println("playback:", err, "protected:", pb != nil && pb.Protected)
	if pb == nil || len(pb.Streams) == 0 {
		return
	}
	var st sdkStream
	for _, s := range pb.Streams {
		if s.Definition == "360p" {
			st = sdkStream{s.URL, s.Size}
		}
	}
	if st.url == "" {
		st = sdkStream{pb.Streams[0].URL, pb.Streams[0].Size}
	}
	resp, err := http.Get(st.url)
	if err != nil {
		log.Fatal(err)
	}
	data, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println("downloaded:", len(data), "expected:", st.size)

	key, err := sdk.ContentKey(pb)
	if err != nil {
		log.Fatal(err)
	}
	kb, _ := hex.DecodeString(key.Hex)
	fmt.Println("key:", key.Hex, "encrypted:", cenc.IsEncrypted(data))
	os.WriteFile("raw.mp4", data, 0644)
	t0 := time.Now()
	if err := cenc.Decrypt(data, kb); err != nil {
		log.Fatal("decrypt: ", err)
	}
	fmt.Println("decrypt took:", time.Since(t0))
	os.WriteFile("plain.mp4", data, 0644)
	// 打印 mdat 前若干字节，HEVC NAL 头应是 40 01 / 42 01 / 44 01
	idx := bytesIndex(data, []byte("mdat"))
	fmt.Printf("mdat at %d, next 48 bytes: % x\n", idx, data[idx+4:idx+52])
	fmt.Println("first sample scan:")
	for i := idx + 4; i < idx+4+200 && i+3 < len(data); i++ {
		if data[i] == 0 && data[i+1] == 0 && data[i+2] == 1 {
			nt := (data[i+3] >> 1) & 0x3f
			fmt.Printf("  nal @%d type=%d\n", i, nt)
		}
	}
}

type sdkStream struct {
	url  string
	size int64
}

func bytesIndex(b, sub []byte) int {
	for i := 0; i+len(sub) <= len(b); i++ {
		match := true
		for j := range sub {
			if b[i+j] != sub[j] {
				match = false
				break
			}
		}
		if match {
			return i
		}
	}
	return -1
}
