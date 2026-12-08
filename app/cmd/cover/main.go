package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/beilunyang/openhongguo/adapters"
	"github.com/beilunyang/openhongguo/sdk"
)

func main() {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	cl, err := adapters.NewClient("./anonymous.json", sdk.Options{RetryAttempts: 2})
	if err != nil {
		panic(err)
	}
	page, err := cl.Discover(ctx, sdk.DiscoverOptions{})
	if err != nil {
		panic(err)
	}
	for i, it := range page.Items {
		if i > 2 {
			break
		}
		fmt.Printf("cover_url: %s\n", it.CoverURL)
		resp, err := http.Get(it.CoverURL)
		if err != nil {
			fmt.Println("  dl err:", err)
			continue
		}
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 32))
		resp.Body.Close()
		fmt.Printf("  status=%d ct=%s len=%d magic=% x\n", resp.StatusCode, resp.Header.Get("Content-Type"), resp.ContentLength, b[:16])
	}
	// 联想词 / 热搜
	if sug, err := cl.Suggest(ctx, "总裁"); err == nil && len(sug) > 0 {
		for _, s := range sug[:min(5, len(sug))] {
			fmt.Printf("suggest: %+v\n", s)
		}
	}
	if hot, err := cl.HotSearch(ctx); err == nil {
		fmt.Printf("hot: %+v\n", hot)
	}
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}
