// 流式解密代理与整文件解密的字节级对比测试。
// 用法: streamtest <episode_id> [quality]
// 同一集分别走 ① 整文件下载+cenc.Decrypt/Normalize 和
// ② 流式代理（FetchAll 全量取回），逐字节对比。
package main

import (
	"context"
	"encoding/hex"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"strings"
	"time"

	"hongguo-pc/internal/cenc"
	"hongguo-pc/internal/hg"
	"hongguo-pc/internal/media"
)

func main() {
	if len(os.Args) < 2 {
		log.Fatal("用法: streamtest <episode_id> [quality]")
	}
	eid := os.Args[1]
	quality := "360p"
	if len(os.Args) > 2 && os.Args[2] != "" && !strings.HasPrefix(os.Args[2], "-") {
		quality = os.Args[2]
	}
	fresh := false
	for _, a := range os.Args {
		if a == "--fresh" {
			fresh = true
		}
	}
	if fresh {
		os.RemoveAll("_streamtest")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Second)
	defer cancel()

	hc, err := hg.New("./anonymous.json")
	if err != nil {
		log.Fatal(err)
	}
	if eid == "auto" {
		items, _, _, derr := hc.Home(ctx, "recommend", "")
		if derr != nil || len(items) == 0 {
			log.Fatal("discover:", derr)
		}
		var d *hg.Detail
		for _, it := range items {
			dd, err := hc.Detail(ctx, it.ID)
			if err == nil && len(dd.Episodes) >= 2 {
				d = dd
				break
			}
		}
		if d == nil {
			log.Fatal("首页没有找到多集剧集")
		}
		eid = d.Episodes[1].ID
		fmt.Println("auto episode:", eid, "series:", d.Title)
	}
	pb, err := hc.Resolve(ctx, eid)
	if err != nil {
		log.Fatal(err)
	}
	st, ok := media.PickStream(pb.Streams, quality)
	if !ok {
		log.Fatal("no stream")
	}
	keyShow := "-"
	if pb.KeyHex != "" {
		keyShow = pb.KeyHex[:8] + "…"
	}
	fmt.Printf("protected=%v key=%s size=%d\nurl=%s\n", pb.Protected, keyShow, st.Size, st.URL)

	// ① 参考答案：整文件下载 → Decrypt → Normalize
	t0 := time.Now()
	req, _ := http.NewRequestWithContext(ctx, "GET", st.URL, nil)
	req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 Chrome/124 Safari/537.36")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		log.Fatal(err)
	}
	raw, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println("[参考] 整文件下载:", len(raw), "bytes, 耗时", time.Since(t0))
	ref := append([]byte(nil), raw...)
	if pb.Protected && pb.KeyHex != "" {
		kb, _ := hex.DecodeString(pb.KeyHex)
		if cenc.IsEncrypted(ref) {
			if err := cenc.Decrypt(ref, kb); err != nil {
				log.Fatal("decrypt:", err)
			}
		}
		if err := cenc.Normalize(ref); err != nil {
			log.Fatal("normalize:", err)
		}
	}

	// ② 流式代理
	m := media.New("_streamtest", hc, 0)
	t1 := time.Now()
	job := m.Prepare(eid, quality)
	for {
		j := m.Get(job.ID)
		if j == nil {
			log.Fatal("job missing")
		}
		if j.State == "error" {
			log.Fatal("prepare:", j.Message)
		}
		if j.State == "ready" {
			break
		}
		if time.Since(t1) > 90*time.Second {
			log.Fatal("prepare timeout")
		}
		time.Sleep(200 * time.Millisecond)
	}
	fmt.Println("[流式] 建计划(可开播)耗时:", time.Since(t1), "size:", job.Size)
	t2 := time.Now()
	var got []byte
	if p, ok := m.Cached(job.ID); ok {
		// 缓存已完整：生产上 ServeMedia 走文件服务，这里同样直接读
		got, err = os.ReadFile(p)
		fmt.Println("[流式] 完整缓存命中，直接读文件")
	} else {
		got, err = m.FetchAll(ctx, job.ID)
	}
	if err != nil {
		log.Fatal("fetchall:", err)
	}
	fmt.Println("[流式] 全量取回:", len(got), "bytes, 耗时", time.Since(t2))

	// ③ 逐字节对比
	if len(got) != len(ref) {
		log.Fatalf("SIZE MISMATCH got=%d ref=%d", len(got), len(ref))
	}
	diff, n := -1, 0
	for i := range got {
		if got[i] != ref[i] {
			if diff < 0 {
				diff = i
			}
			n++
		}
	}
	if diff >= 0 {
		end := diff + 16
		if end > len(got) {
			end = len(got)
		}
		log.Fatalf("BYTE MISMATCH first@%d total=%d\n got=% x\n ref=% x", diff, n, got[diff:end], ref[diff:end])
	}
	fmt.Println("PASS: 流式代理与整文件解密完全一致")
}
