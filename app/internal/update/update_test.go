package update

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func sha(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

func TestCmpVersion(t *testing.T) {
	cases := []struct {
		a, b string
		want int
	}{
		{"1.0.0", "1.0.0", 0},
		{"v1.1.0", "1.0.0", 1},
		{"1.0.0", "1.0.1", -1},
		{"1.10", "1.2", 1},
		{"1.2", "1.10", -1},
		{"1.0.0-beta", "1.0.0", 0},
		{"2", "1.9.9", 1},
		{"", "0.0.1", -1},
	}
	for _, c := range cases {
		if got := cmpVersion(c.a, c.b); got != c.want {
			t.Errorf("cmpVersion(%q,%q)=%d want %d", c.a, c.b, got, c.want)
		}
	}
}

func TestManifestAppFallback(t *testing.T) {
	// 只有顶层字段的老清单也要能用
	m := &Manifest{Version: "1.2.0", URL: "https://x/HongguoTheatre.exe", Size: 10, SHA256: "abc"}
	a := m.app()
	if a == nil || a.URL != m.URL || a.Size != 10 || a.SHA256 != "abc" {
		t.Fatalf("app() = %+v", a)
	}
	if (&Manifest{Version: "1"}).app() != nil {
		t.Fatal("没有地址时应该返回 nil")
	}
}

func TestVerifyFile(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "a.exe")
	body := []byte("hello update")
	if err := os.WriteFile(p, body, 0o644); err != nil {
		t.Fatal(err)
	}
	good := &Asset{Size: int64(len(body)), SHA256: sha(body)}
	if err := verifyFile(p, good); err != nil {
		t.Fatalf("正确文件应通过: %v", err)
	}
	// 大小不符
	if err := verifyFile(p, &Asset{Size: 999, SHA256: sha(body)}); err == nil {
		t.Fatal("大小不符应该失败")
	}
	// 哈希不符
	if err := verifyFile(p, &Asset{Size: int64(len(body)), SHA256: sha([]byte("x"))}); err == nil {
		t.Fatal("哈希不符应该失败")
	}
	// 没有哈希：宁可不更新
	if err := verifyFile(p, &Asset{Size: int64(len(body))}); err == nil {
		t.Fatal("缺少 SHA-256 时应该拒绝自动替换")
	}
}

// newTestClient 起一个假 GitHub，返回更新器和请求计数器。
func newTestClient(t *testing.T, cur, latest string, payload []byte, sha string) (*Client, *int) {
	t.Helper()
	var hits int
	mux := http.NewServeMux()
	mux.HandleFunc("/update.json", func(w http.ResponseWriter, r *http.Request) {
		hits++
		m := Manifest{
			Version: latest,
			Notes:   "测试版本",
			App: &Asset{
				Name:   "HongguoTheatre.exe",
				URL:    "http://" + r.Host + "/app.exe",
				Size:   int64(len(payload)),
				SHA256: sha,
			},
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("ETag", `"v-`+latest+`"`)
		json.NewEncoder(w).Encode(m)
	})
	mux.HandleFunc("/app.exe", func(w http.ResponseWriter, r *http.Request) {
		http.ServeContent(w, r, "app.exe", time.Now(), bytes.NewReader(payload))
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	c := New(t.TempDir(), cur, nil)
	c.SetManifestURL(srv.URL + "/update.json")
	c.Launch = func(string) error { return nil }
	return c, &hits
}

func waitPhase(t *testing.T, c *Client, want string, d time.Duration) State {
	t.Helper()
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		st := c.State()
		if st.Phase == want {
			return st
		}
		if st.Phase == "error" {
			t.Fatalf("下载出错: %s", st.Error)
		}
		time.Sleep(30 * time.Millisecond)
	}
	t.Fatalf("%s 内没有进入 %s 阶段，当前 %+v", d, want, c.State())
	return State{}
}

func TestCheckDownloadAndResume(t *testing.T) {
	payload := bytes.Repeat([]byte("hongguo"), 40000) // 280KB
	c, hits := newTestClient(t, "1.0.0", "1.1.0", payload, sha(payload))

	st := c.Check(context.Background(), true)
	if !st.HasUpdate || st.Latest != "1.1.0" || st.Size != int64(len(payload)) {
		t.Fatalf("检查结果不对: %+v", st)
	}
	if *hits != 1 {
		t.Fatalf("清单请求次数 = %d", *hits)
	}

	// 节流：非强制再查一次不应该回源
	c.Check(context.Background(), false)
	if *hits != 1 {
		t.Fatalf("节流失效，清单请求次数 = %d", *hits)
	}

	dest := c.fileFor(c.last)
	part := dest + ".part"
	os.MkdirAll(c.dir, 0o755)
	// 造一个下了 1/3 的半截文件，验证续传
	half := len(payload) / 3
	os.WriteFile(part, payload[:half], 0o644)

	c.StartDownload()
	st = waitPhase(t, c, "ready", 10*time.Second)
	if st.Received != int64(len(payload)) || !st.Downloaded {
		t.Fatalf("进度不对: %+v", st)
	}
	got, err := os.ReadFile(dest)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, payload) {
		t.Fatalf("下载内容不一致，长度 %d", len(got))
	}
	if _, err := os.Stat(part); err == nil {
		t.Fatal("应该把 .part 改名掉")
	}
}

func TestDownloadRejectsBadHash(t *testing.T) {
	payload := []byte("good payload")
	c, _ := newTestClient(t, "1.0.0", "1.1.0", payload, sha([]byte("other")))
	c.Check(context.Background(), true)
	c.StartDownload()

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if st := c.State(); st.Phase == "error" {
			if !strings.Contains(st.Error, "校验") {
				t.Fatalf("错误提示不对: %s", st.Error)
			}
			return
		}
		time.Sleep(30 * time.Millisecond)
	}
	t.Fatalf("校验失败没有被发现: %+v", c.State())
}

func TestApplySwapsAndRollsBack(t *testing.T) {
	dir := t.TempDir()
	exe := filepath.Join(dir, "红果小剧场.exe")
	os.WriteFile(exe, []byte("OLD"), 0o755)
	pack := filepath.Join(dir, "HongguoTheatre-1.1.0.exe")
	os.WriteFile(pack, []byte("NEW"), 0o755)

	c := New(filepath.Join(dir, "update"), "1.0.0", nil)
	c.last = &Manifest{Version: "1.1.0", App: &Asset{Size: 3, SHA256: sha([]byte("NEW"))}}
	c.st.HasUpdate = true
	c.st.Downloaded = true
	c.st.readyPath = pack

	// 1) 拉起成功：exe 换新，旧文件留成 .old
	var launched string
	c.Launch = func(p string) error { launched = p; return nil }
	if err := c.Apply(exe); err != nil {
		t.Fatalf("替换失败: %v", err)
	}
	if b, _ := os.ReadFile(exe); string(b) != "NEW" {
		t.Fatalf("exe 内容 = %q", string(b))
	}
	if b, _ := os.ReadFile(exe + ".old"); string(b) != "OLD" {
		t.Fatalf(".old = %q", string(b))
	}
	if launched != exe {
		t.Fatalf("拉起的是 %q", launched)
	}
	Cleanup(exe)
	if _, err := os.Stat(exe + ".old"); err == nil {
		t.Fatal("Cleanup 应该把 .old 删掉")
	}

	// 2) 拉起失败：回滚成「替换前」的那个 exe（此刻是上一次装上的 NEW）
	os.WriteFile(pack, []byte("NEW2"), 0o755)
	c.last = &Manifest{Version: "1.1.0", App: &Asset{Size: 4, SHA256: sha([]byte("NEW2"))}}
	c.st.readyPath = pack
	c.Launch = func(string) error { return io.ErrUnexpectedEOF }
	if err := c.Apply(exe); err == nil {
		t.Fatal("启动失败应该返回错误")
	}
	if b, _ := os.ReadFile(exe); string(b) != "NEW" {
		t.Fatalf("回滚后 exe = %q，应该是替换前的内容", string(b))
	}
	if _, err := os.Stat(exe + ".old"); err == nil {
		t.Fatal("回滚后不该留下 .old")
	}
	if st := c.State(); st.Phase != "error" || st.Error == "" {
		t.Fatalf("失败状态没记下来: %+v", st)
	}
}

func TestApplyRejectsMissingPack(t *testing.T) {
	dir := t.TempDir()
	exe := filepath.Join(dir, "app.exe")
	os.WriteFile(exe, []byte("OLD"), 0o755)
	c := New(filepath.Join(dir, "update"), "1.0.0", nil)
	c.last = &Manifest{Version: "1.1.0", App: &Asset{Size: 3, SHA256: sha([]byte("NEW"))}}
	c.st.HasUpdate = true
	if err := c.Apply(exe); err == nil {
		t.Fatal("没有下载好的包时不该动手")
	}
	if b, _ := os.ReadFile(exe); string(b) != "OLD" {
		t.Fatal("exe 被动了")
	}
}

func TestStatePersistsAcrossRestart(t *testing.T) {
	dir := t.TempDir()
	payload := []byte("payload")
	c, _ := newTestClient(t, "1.0.0", "1.1.0", payload, sha(payload))
	c.dir = dir
	c.statePath = filepath.Join(dir, "state.json")
	c.Check(context.Background(), true)
	c.persistLocked()

	// 模拟重启：新实例读到上次的清单，不用联网也知道有新版本
	c2 := New(dir, "1.0.0", nil)
	st := c2.State()
	if !st.Checked || !st.HasUpdate || st.Latest != "1.1.0" {
		t.Fatalf("重启后状态丢了: %+v", st)
	}
	// 节流期内也不应该回源：SetManifestURL 之后才解禁
	if time.Now().Before(c2.nextCheck) == false {
		t.Fatal("节流时间没有落盘")
	}
}
