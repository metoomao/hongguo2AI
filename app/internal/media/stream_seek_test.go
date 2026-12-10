package media

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// 拖进度条时浏览器会先发起一次新位置的补块，而上一轮补块（对应已经废弃的
// 旧连接）往往还按老位置在拉。以前新补块只能排队等旧的那一轮，CDN 慢的
// 时候表现就是点了进度条半天不动甚至一直卡住。现在新补块要顶掉旧的。
func TestFillSpanNewRequestPreemptsOld(t *testing.T) {
	const total = 8 << 20
	m := New(t.TempDir(), nil, 0)
	key := "seek_720p"

	oldStarted := make(chan struct{}, 1)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var s, e int64
		fmt.Sscanf(strings.TrimPrefix(r.Header.Get("Range"), "bytes="), "%d-%d", &s, &e)
		if s < 4<<20 {
			// 旧位置：模拟 CDN 慢到夸张，只有被取消才不拖累新请求。
			select {
			case oldStarted <- struct{}{}:
			default:
			}
			time.Sleep(3 * time.Second)
		} else {
			time.Sleep(10 * time.Millisecond)
		}
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", s, e, total))
		w.WriteHeader(http.StatusPartialContent)
		w.Write(make([]byte, e-s+1))
	}))
	defer ts.Close()

	plan := &streamPlan{key: key, url: ts.URL, total: total}
	m.plans[key] = plan
	f, err := openCache(m.path(key))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()

	oldErr := make(chan error, 1)
	go func() {
		oldErr <- m.fillSpan(context.Background(), plan, f, 0, (1<<20)-1)
	}()

	select {
	case <-oldStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("旧补块没有开始拉取")
	}

	start := time.Now()
	err = m.fillSpan(context.Background(), plan, f, 4<<20, (5<<20)-1)
	wait := time.Since(start)
	if err != nil {
		t.Fatalf("新位置的补块失败: %v", err)
	}
	if wait > 1500*time.Millisecond {
		t.Fatalf("新位置的补块被旧的堵了 %v", wait.Round(time.Millisecond))
	}
	if meta := m.loadMeta(key, total); !meta.covered(4) {
		t.Fatal("新位置的块没有落盘")
	}

	select {
	case e := <-oldErr:
		if e == nil {
			t.Fatal("旧补块应该被取消，实际正常返回了")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("旧补块没有被取消，还在继续拉")
	}
}
