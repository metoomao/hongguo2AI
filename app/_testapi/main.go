package main

import (
	"context"
	"fmt"

	"hongguo-pc/internal/hg"
)

func main() {
	c, err := hg.New("C:/Users/14552/AppData/Roaming/HongguoTheatre/anonymous.json")
	if err != nil {
		fmt.Println("new:", err)
		return
	}
	ctx := context.Background()
	const sid = "7675400266065136665"
	d, err := c.Detail(ctx, sid)
	if err != nil {
		fmt.Println("detail:", err)
		return
	}
	fmt.Println("series:", d.Title, "eps:", len(d.Episodes))
	if len(d.Episodes) == 0 {
		return
	}
	eid := d.Episodes[0].ID
	fmt.Println("episode:", eid, "comments:", d.Episodes[0].CommentCount)
	cp, err := c.Comments(ctx, sid, eid, "")
	fmt.Printf("comments err=%v total=%d items=%d more=%v cursor=%s\n", err, cpTotal(cp), cpLen(cp), cpMore(cp), cpCursor(cp))
	if cp != nil && len(cp.Items) > 0 {
		fmt.Printf("first: %+v\n", cp.Items[0])
	}
	dp, err := c.Danmaku(ctx, sid, eid, "", 0)
	if dp != nil {
		fmt.Printf("danmaku err=%v total=%d items=%d more=%v\n", err, dp.Total, len(dp.Items), dp.HasMore)
		if len(dp.Items) > 0 {
			fmt.Printf("first: %+v\n", dp.Items[0])
		}
	} else {
		fmt.Println("danmaku err:", err)
	}
}

func cpTotal(p *hg.CommentPage) int64 { if p == nil { return 0 }; return p.Total }
func cpLen(p *hg.CommentPage) int { if p == nil { return 0 }; return len(p.Items) }
func cpMore(p *hg.CommentPage) bool { return p != nil && p.HasMore }
func cpCursor(p *hg.CommentPage) string { if p == nil { return "" }; return p.Cursor }
