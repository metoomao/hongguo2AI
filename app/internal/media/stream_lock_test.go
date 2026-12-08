package media

import (
	"encoding/json"
	"net/http"
	"os"
	"sync"
	"testing"
	"time"
)

type slowWriter struct {
	header http.Header
	delay  time.Duration
	n      int
}

func (w *slowWriter) Header() http.Header {
	if w.header == nil {
		w.header = http.Header{}
	}
	return w.header
}
func (w *slowWriter) WriteHeader(int) {}
func (w *slowWriter) Write(p []byte) (int, error) {
	if w.delay > 0 {
		time.Sleep(w.delay)
	}
	w.n += len(p)
	return len(p), nil
}

// 造一个「块 0 未完成、块 1..3 已完成」的缓存，让请求走 serveStream 而不是 ServeContent。
func setup(t *testing.T) (*Manager, string) {
	t.Helper()
	dir := t.TempDir()
	m := New(dir, nil, 0)
	const total = 4 << 20
	key := "k_720p"
	if err := os.WriteFile(m.path(key), make([]byte, total), 0o644); err != nil {
		t.Fatal(err)
	}
	sm := &streamMeta{Size: total, Blocks: []byte("0111")}
	data, _ := json.Marshal(sm)
	if err := os.WriteFile(m.metaPath(key), data, 0o644); err != nil {
		t.Fatal(err)
	}
	m.plans[key] = &streamPlan{key: key, total: total}
	return m, key
}

// 一个慢客户端（模拟弱网 / 用户拖进度条后旧连接还没读完）占着锁时，
// 另一个请求要等多久。
func TestServeStreamLockBlocksOthers(t *testing.T) {
	m, key := setup(t)

	slow := &slowWriter{delay: 8 * time.Millisecond} // 2MB / 256KB * 8ms ≈ 64ms
	req1, _ := http.NewRequest("GET", "/media?k="+key, nil)
	req1.Header.Set("Range", "bytes=1048576-3145727") // 块 1-2

	fast := &slowWriter{}
	req2, _ := http.NewRequest("GET", "/media?k="+key, nil)
	req2.Header.Set("Range", "bytes=3145728-4194303") // 块 3，与慢请求无重叠

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		m.ServeMedia(slow, req1, key)
	}()
	time.Sleep(2 * time.Millisecond) // 让慢请求先拿到锁

	start := time.Now()
	m.ServeMedia(fast, req2, key)
	wait := time.Since(start)
	wg.Wait()

	t.Logf("慢请求写了 %d 字节；第二个请求（数据完全不重叠）等了 %v", slow.n, wait.Round(time.Millisecond))
	if wait < 30*time.Millisecond {
		t.Logf("没有明显阻塞")
	}
}

// 四个并发请求读不同块，看总耗时是不是接近串行相加。
func TestServeStreamConcurrentSerialized(t *testing.T) {
	m, key := setup(t)

	const each = 20 * time.Millisecond
	reqs := []string{
		"bytes=1048576-2097151",
		"bytes=2097152-3145727",
		"bytes=3145728-4194303",
		"bytes=1048576-3145727",
	}

	start := time.Now()
	var wg sync.WaitGroup
	for _, rg := range reqs {
		wg.Add(1)
		go func(rg string) {
			defer wg.Done()
			r, _ := http.NewRequest("GET", "/media?k="+key, nil)
			r.Header.Set("Range", rg)
			m.ServeMedia(&slowWriter{delay: each}, r, key)
		}(rg)
	}
	wg.Wait()
	t.Logf("4 个并发请求总耗时 %v（单请求约 %v，理想并发 ≈ %v）",
		time.Since(start).Round(time.Millisecond), each, each)
}

// 每个 /media 请求在 cacheComplete 上花多少（命中完整缓存时每帧都要走）。
func BenchmarkCacheComplete(b *testing.B) {
	dir := b.TempDir()
	m := New(dir, nil, 0)
	const total = 200 << 20 // 200MB，约 200 块
	key := "big_1080p"
	if err := os.WriteFile(m.path(key), make([]byte, total), 0o644); err != nil {
		b.Fatal(err)
	}
	blocks := make([]byte, numBlocks(total))
	for i := range blocks {
		blocks[i] = '1'
	}
	data, _ := json.Marshal(&streamMeta{Size: total, Blocks: blocks})
	os.WriteFile(m.metaPath(key), data, 0o644)

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if !m.cacheComplete(key) {
			b.Fatal("should be complete")
		}
	}
}

// 回归测试：同一集已经缓存好（StateReady）时再播一次，Prepare 必须马上返回。
// 以前 Prepare 持着 m.mu 调 Cached，而 Cached 走到 isDone 又要拿 m.mu，
// Go 的互斥锁不可重入 —— 结果整个媒体模块死锁，前端永远停在「正在取片…」。
func TestPrepareReadyDoesNotDeadlock(t *testing.T) {
	dir := t.TempDir()
	m := New(dir, nil, 0)
	key := Key("eid-1", "720p")
	if err := os.WriteFile(m.path(key), make([]byte, 1024), 0o644); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	m.done[key] = true
	m.jobs[key] = &Job{ID: key, State: StateReady}
	m.mu.Unlock()

	done := make(chan *Job, 1)
	go func() { done <- m.Prepare("eid-1", "720p") }()

	select {
	case j := <-done:
		if j == nil || j.ID != key {
			t.Fatalf("返回的任务不对: %+v", j)
		}
		if j.State != StateReady {
			t.Fatalf("已缓存的一集应该直接是 ready，拿到 %v", j.State)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Prepare 卡住了：持锁时调用 Cached 造成自死锁")
	}
}

// 回归测试：上次中途退出留下的半截文件（开头全 0、没有 ftyp）不能被当成
// 「旧版整文件缓存」直接拿去播，而应该删掉重下。
func TestCacheCompleteRejectsZeroedFile(t *testing.T) {
	dir := t.TempDir()
	m := New(dir, nil, 0)
	key := Key("eid-2", "720p")
	body := append(make([]byte, 28), []byte("moov")...)
	if err := os.WriteFile(m.path(key), body, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, ok := m.Cached(key); ok {
		t.Fatal("开头全是 0 的半截文件被当成了完整缓存")
	}
	if _, err := os.Stat(m.path(key)); !os.IsNotExist(err) {
		t.Fatalf("坏缓存应该被删掉，实际 err=%v", err)
	}

	// 正常文件（ftyp 打头）仍然当完整缓存用。
	good := Key("eid-3", "720p")
	head := []byte{0, 0, 0, 0x1c, 'f', 't', 'y', 'p', 'i', 's', 'o', 'm', 0, 0, 0, 0}
	if err := os.WriteFile(m.path(good), append(head, make([]byte, 64)...), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, ok := m.Cached(good); !ok {
		t.Fatal("ftyp 打头的正常文件应该被认作完整缓存")
	}
}

// 回归测试：清掉缓存文件（或文件被别处删掉）之后，内存里的「已完整」标记
// 必须一起作废。否则 Cached 会返回一个打不开的路径，/media 回 404，
// 播放器报 MEDIA_ELEMENT_ERROR: Format error。
func TestCachedForgetsDeletedFile(t *testing.T) {
	dir := t.TempDir()
	m := New(dir, nil, 0)
	key := Key("eid-4", "720p")
	head := []byte{0, 0, 0, 0x1c, 'f', 't', 'y', 'p', 'i', 's', 'o', 'm', 0, 0, 0, 0}
	if err := os.WriteFile(m.path(key), append(head, make([]byte, 4096)...), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, ok := m.Cached(key); !ok {
		t.Fatal("正常文件应该被认作完整缓存")
	}
	if _, ok := m.Cached(key); !ok {
		t.Fatal("第二次查询也应命中")
	}

	if err := os.Remove(m.path(key)); err != nil {
		t.Fatal(err)
	}
	if p, ok := m.Cached(key); ok {
		t.Fatalf("文件已经不在了，Cached 还返回 %q", p)
	}
}
