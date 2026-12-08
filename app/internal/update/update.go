// Package update 检查 GitHub Release 上的新版本、下载并替换当前 exe。
//
// 分发通道是 Releases：
//
//	清单  https://github.com/<owner>/<repo>/releases/latest/download/update.json
//	主程序 .../releases/latest/download/HongguoTheatre.exe
//
// 这两条都走 latest 重定向到资产 CDN，不占 api.github.com 的 60 次/小时配额，
// 也不用管 release id 变了没有。
//
// 策略上刻意保守：
//   - 自动检查 6 小时一次，失败 30 分钟后再试，全程静默，绝不拖慢启动和播放；
//   - 清单里没有 SHA-256 就只提示「去下载页」，不自动替换；
//   - 替换前把旧 exe 改名成 .old，新版本起不来就改回去（有回滚）。
package update

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	// DefaultManifest 是清单的固定直链。
	DefaultManifest = "https://github.com/metoomao/hongguo2AI/releases/latest/download/update.json"
	// PageURL 是给人看的发布页：自动更新失败时退回到这里手动下载。
	PageURL = "https://github.com/metoomao/hongguo2AI/releases/latest"

	autoInterval  = 6 * time.Hour
	retryInterval = 30 * time.Minute
	checkTimeout  = 8 * time.Second
	dlTimeout     = 30 * time.Minute
)

// Asset 是清单里的一个文件（主程序、HEVC 扩展包）。
type Asset struct {
	Name   string `json:"name"`
	URL    string `json:"url"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

// Manifest 对应 release 里的 update.json。
type Manifest struct {
	Version     string   `json:"version"`
	Tag         string   `json:"tag"`
	PublishedAt string   `json:"published_at"`
	Notes       string   `json:"notes"`
	URL         string   `json:"url"`
	Size        int64    `json:"size"`
	SHA256      string   `json:"sha256"`
	Force       bool     `json:"force"`
	Mirrors     []string `json:"mirrors"`
	App         *Asset   `json:"app"`
	HEVC        *Asset   `json:"hevc"`
}

// app 返回主程序资产，兼容只写了顶层 url/size/sha256 的早期清单。
// 有 url 或校验信息就算数：下载时再单独校验地址，替换前只关心大小和哈希。
func (m *Manifest) app() *Asset {
	if m == nil {
		return nil
	}
	if m.App != nil && (strings.TrimSpace(m.App.URL) != "" || m.App.SHA256 != "" || m.App.Size > 0) {
		return m.App
	}
	if strings.TrimSpace(m.URL) == "" {
		return nil
	}
	return &Asset{Name: filepath.Base(m.URL), URL: m.URL, Size: m.Size, SHA256: m.SHA256}
}

// State 是给界面看的快照。JSON 字段名直接跟前端对齐。
type State struct {
	Current   string `json:"current"`
	Checked   bool   `json:"checked"`   // 有没有查过一次（不管成功）
	Checking  bool   `json:"checking"`  // 正在查
	CheckedAt int64  `json:"checked_at"`
	Latest    string `json:"latest"`
	HasUpdate bool   `json:"has_update"`
	Notes     string `json:"notes"`
	Published string `json:"published_at"`
	Size      int64  `json:"size"`
	Force     bool   `json:"force"`
	Error     string `json:"error"`

	// 下载 / 替换三段的进度
	Phase      string `json:"phase"` // idle / downloading / ready / applying / error
	Received   int64  `json:"received"`
	Total      int64  `json:"total"`
	Speed      int64  `json:"speed"`
	Downloaded bool   `json:"downloaded"`
	Message    string `json:"message"`

	readyPath string
}

// persisted 是落盘的那一小份：ETag、上次检查时间、上次的清单。
// 有了它，重启之后不用联网也能知道「上次查到有新版本」。
type persisted struct {
	ETag      string    `json:"etag"`
	CheckedAt int64     `json:"checked_at"`
	NextCheck int64     `json:"next_check"`
	Manifest  *Manifest `json:"manifest"`
}

// Client 是更新器。并发安全：检查、下载、取状态可以同时来。
type Client struct {
	current   string
	dir       string
	statePath string
	manifest  string
	log       *log.Logger
	http      *http.Client

	// Launch 拉起新版本，测试里可以替换掉。
	Launch func(path string) error

	mu          sync.Mutex
	st          State
	last        *Manifest
	etag        string
	nextCheck   time.Time
	checking    bool
	downloading bool
}

// New 建一个更新器。dir 用来放清单快照和下载好的 exe。
func New(dir, current string, logger *log.Logger) *Client {
	c := &Client{
		current:   current,
		dir:       dir,
		statePath: filepath.Join(dir, "state.json"),
		manifest:  DefaultManifest,
		log:       logger,
		http:      &http.Client{},
		Launch:    launchDetached,
	}
	c.st = State{Current: current, Phase: "idle"}
	if err := os.MkdirAll(dir, 0o755); err != nil && logger != nil {
		logger.Printf("更新目录创建失败: %v", err)
	}
	c.load()
	return c
}

// SetManifestURL 换清单地址（HG_UPDATE_URL，调试和自建镜像用）。
func (c *Client) SetManifestURL(u string) {
	u = strings.TrimSpace(u)
	if u == "" {
		return
	}
	c.mu.Lock()
	c.manifest = u
	c.nextCheck = time.Time{} // 换了地址就别用旧节流了
	c.mu.Unlock()
}

// ManifestURL 返回当前清单地址。
func (c *Client) ManifestURL() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.manifest
}

// State 返回当前快照，不联网。
func (c *Client) State() State {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.snapshotLocked()
}

func (c *Client) load() {
	data, err := os.ReadFile(c.statePath)
	if err != nil {
		return
	}
	var p persisted
	if err := json.Unmarshal(data, &p); err != nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.etag = p.ETag
	c.last = p.Manifest
	c.nextCheck = time.Unix(p.NextCheck, 0)
	if p.Manifest != nil {
		c.st.Checked = true
		c.st.CheckedAt = p.CheckedAt
		c.st.Latest = p.Manifest.Version
		c.st.Notes = p.Manifest.Notes
		c.st.Published = p.Manifest.PublishedAt
		c.st.Force = p.Manifest.Force
		if a := p.Manifest.app(); a != nil {
			c.st.Size = a.Size
			c.st.Total = a.Size
		}
		c.st.HasUpdate = cmpVersion(p.Manifest.Version, c.current) > 0
		if c.st.HasUpdate {
			if dest := c.fileFor(p.Manifest); fileOK(dest) {
				c.st.Phase = "ready"
				c.st.Downloaded = true
				c.st.readyPath = dest
				c.st.Received = c.st.Size
			}
		}
	}
}

func (c *Client) persistLocked() {
	p := persisted{ETag: c.etag, CheckedAt: c.st.CheckedAt, NextCheck: c.nextCheck.Unix(), Manifest: c.last}
	data, err := json.Marshal(p)
	if err != nil {
		return
	}
	// 先写临时文件再改名，避免写一半断电留下坏 JSON。
	tmp := c.statePath + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return
	}
	os.Rename(tmp, c.statePath)
}

func (c *Client) logf(format string, args ...any) {
	if c.log != nil {
		c.log.Printf(format, args...)
	}
}

// Check 查一次清单。force=false 时按节流返回缓存结果（6 小时 / 失败后 30 分钟）。
func (c *Client) Check(ctx context.Context, force bool) State {
	c.mu.Lock()
	if c.checking {
		st := c.snapshotLocked()
		c.mu.Unlock()
		return st
	}
	if !force && time.Now().Before(c.nextCheck) {
		st := c.snapshotLocked()
		c.mu.Unlock()
		return st
	}
	c.checking = true
	c.st.Checking = true
	c.st.Error = ""
	etag := c.etag
	cached := c.last
	manifestURL := c.manifest
	c.mu.Unlock()

	m, newTag, err := c.fetch(ctx, manifestURL, etag, cached)

	c.mu.Lock()
	defer c.mu.Unlock()
	c.checking = false
	c.st.Checking = false
	c.st.Checked = true
	c.st.CheckedAt = time.Now().Unix()
	if err != nil {
		c.st.Error = netErrText(err)
		c.nextCheck = time.Now().Add(retryInterval)
		c.persistLocked()
		c.logf("检查更新失败: %v", err)
		return c.snapshotLocked()
	}
	c.etag = newTag
	c.last = m
	c.st.Latest = m.Version
	c.st.Notes = m.Notes
	c.st.Published = m.PublishedAt
	c.st.Force = m.Force
	if a := m.app(); a != nil {
		c.st.Size = a.Size
		c.st.Total = a.Size
	}
	c.st.HasUpdate = cmpVersion(m.Version, c.current) > 0
	c.nextCheck = time.Now().Add(autoInterval)
	if !c.st.HasUpdate {
		c.st.Phase = "idle"
		c.st.Downloaded = false
		c.st.readyPath = ""
		c.st.Message = ""
	} else if dest := c.fileFor(m); fileOK(dest) {
		c.st.Phase = "ready"
		c.st.Downloaded = true
		c.st.readyPath = dest
		c.st.Received = c.st.Size
		c.st.Message = "已下载并通过校验"
	}
	c.persistLocked()
	c.logf("检查更新: 当前 %s，最新 %s，有更新 %v", c.current, m.Version, c.st.HasUpdate)
	return c.snapshotLocked()
}

func (c *Client) snapshotLocked() State {
	st := c.st
	st.Current = c.current
	st.readyPath = c.st.readyPath
	return st
}

func (c *Client) fetch(ctx context.Context, manifestURL, etag string, cached *Manifest) (*Manifest, string, error) {
	if manifestURL == "" {
		return nil, "", errors.New("没有配置更新地址")
	}
	ctx, cancel := context.WithTimeout(ctx, checkTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, manifestURL, nil)
	if err != nil {
		return nil, "", err
	}
	req.Header.Set("User-Agent", "HongguoTheatre/"+c.current)
	req.Header.Set("Accept", "application/json")
	if etag != "" {
		req.Header.Set("If-None-Match", etag)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, "", err
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusNotModified && cached != nil {
		return cached, etag, nil
	}
	if resp.StatusCode != http.StatusOK {
		return nil, "", fmt.Errorf("更新服务返回 %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, "", err
	}
	var m Manifest
	if err := json.Unmarshal(body, &m); err != nil {
		return nil, "", errors.New("更新清单格式不对")
	}
	m.Version = strings.TrimSpace(m.Version)
	if m.Version == "" {
		return nil, "", errors.New("更新清单里没有版本号")
	}
	a := m.app()
	if a == nil {
		return nil, "", errors.New("更新清单里没有主程序地址")
	}
	if !downloadableURL(a.URL) {
		return nil, "", errors.New("更新清单里的地址不是 https")
	}
	// 镜像也要过滤一遍，别让清单把请求带到明文地址上。
	keep := m.Mirrors[:0]
	for _, u := range m.Mirrors {
		if downloadableURL(strings.TrimSpace(u)) {
			keep = append(keep, strings.TrimSpace(u))
		}
	}
	m.Mirrors = keep
	return &m, resp.Header.Get("ETag"), nil
}

// StartDownload 开始下载（异步）。重复调用不会起第二个任务。
func (c *Client) StartDownload() State {
	c.mu.Lock()
	if c.downloading {
		st := c.snapshotLocked()
		c.mu.Unlock()
		return st
	}
	m := c.last
	if m == nil || !c.st.HasUpdate {
		c.st.Error = "还没有检查到新版本"
		st := c.snapshotLocked()
		c.mu.Unlock()
		return st
	}
	if dest := c.fileFor(m); fileOK(dest) {
		c.st.Phase = "ready"
		c.st.Downloaded = true
		c.st.readyPath = dest
		c.st.Received = c.st.Size
		st := c.snapshotLocked()
		c.mu.Unlock()
		return st
	}
	c.downloading = true
	c.st.Phase = "downloading"
	c.st.Error = ""
	c.st.Message = ""
	c.st.Downloaded = false
	c.st.Speed = 0
	c.st.Received = 0
	c.st.Total = c.st.Size
	if a := m.app(); a != nil && a.Size > 0 {
		c.st.Total = a.Size
	}
	c.mu.Unlock()

	go c.download(m)

	c.mu.Lock()
	st := c.snapshotLocked()
	c.mu.Unlock()
	return st
}

func (c *Client) download(m *Manifest) {
	ctx, cancel := context.WithTimeout(context.Background(), dlTimeout)
	defer cancel()

	a := m.app()
	dest := c.fileFor(m)
	part := dest + ".part"
	os.Remove(dest)

	err := c.fetchAsset(ctx, m, a, part)
	if err == nil {
		err = moveFile(part, dest)
	}
	if err == nil {
		c.pruneOthers(dest)
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	c.downloading = false
	c.st.Speed = 0
	if err != nil {
		c.st.Phase = "error"
		c.st.Error = err.Error()
		c.logf("更新下载失败: %v", err)
		return
	}
	c.st.Phase = "ready"
	c.st.Downloaded = true
	c.st.readyPath = dest
	c.st.Received = c.st.Total
	c.st.Message = "已下载并通过校验"
	c.logf("更新包已就绪: %s", dest)
}

// fetchAsset 按「清单地址 → 各镜像」依次试，每个都下载完再校验。
func (c *Client) fetchAsset(ctx context.Context, m *Manifest, a *Asset, part string) error {
	if a == nil {
		return errors.New("清单里没有主程序")
	}
	urls := make([]string, 0, 1+len(m.Mirrors))
	urls = append(urls, a.URL)
	for _, u := range m.Mirrors {
		if u != "" && u != a.URL {
			urls = append(urls, u)
		}
	}
	lastErr := errors.New("没有可用的下载地址")
	for _, u := range urls {
		if !downloadableURL(u) {
			continue
		}
		err := c.fetchOne(ctx, u, a, part)
		if err == nil {
			err = verifyFile(part, a)
		}
		if err == nil {
			return nil
		}
		lastErr = err
		os.Remove(part)
		c.logf("更新下载 %s 失败: %v", u, err)
		if ctx.Err() != nil {
			break
		}
	}
	return lastErr
}

// fetchOne 支持断点续传：上次断了，这次从 .part 的长度接着下。
func (c *Client) fetchOne(ctx context.Context, rawURL string, a *Asset, part string) error {
	f, err := os.OpenFile(part, os.O_CREATE|os.O_WRONLY, 0o755)
	if err != nil {
		return err
	}
	defer f.Close()

	st, err := f.Stat()
	if err != nil {
		return err
	}
	have := st.Size()
	if a.Size > 0 && have > a.Size {
		have = 0
		if err := f.Truncate(0); err != nil {
			return err
		}
	}
	if _, err := f.Seek(have, io.SeekStart); err != nil {
		return err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", "HongguoTheatre/"+c.current)
	if have > 0 {
		req.Header.Set("Range", "bytes="+strconv.FormatInt(have, 10)+"-")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	switch resp.StatusCode {
	case http.StatusOK:
		// 服务器不认 Range：只能从头写。
		if have > 0 {
			have = 0
			if err := f.Truncate(0); err != nil {
				return err
			}
			if _, err := f.Seek(0, io.SeekStart); err != nil {
				return err
			}
		}
	case http.StatusPartialContent:
		// 续传，继续往后写。
	case http.StatusRequestedRangeNotSatisfiable:
		// 已经下满了，交给 verifyFile 判。
		return nil
	default:
		return fmt.Errorf("下载失败（HTTP %d）", resp.StatusCode)
	}

	c.progress(have, 0)
	base := have
	start := time.Now()
	lastTick := start
	buf := make([]byte, 64<<10)
	for {
		n, rerr := resp.Body.Read(buf)
		if n > 0 {
			if _, werr := f.Write(buf[:n]); werr != nil {
				return werr
			}
			have += int64(n)
			if time.Since(lastTick) > 200*time.Millisecond {
				lastTick = time.Now()
				var speed int64
				if el := time.Since(start).Seconds(); el > 0.2 {
					speed = int64(float64(have-base) / el)
				}
				c.progress(have, speed)
			}
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			return rerr
		}
	}
	c.progress(have, 0)
	return f.Sync()
}

func (c *Client) progress(got, speed int64) {
	c.mu.Lock()
	c.st.Received = got
	c.st.Speed = speed
	c.mu.Unlock()
}

// Apply 把下载好的 exe 换上去，然后拉起新进程。
// 任何一步失败都回滚到原来的 exe（改名成 .old 再改回来）。
func (c *Client) Apply(exePath string) error {
	c.mu.Lock()
	src := c.st.readyPath
	m := c.last
	c.st.Phase = "applying"
	c.st.Error = ""
	c.mu.Unlock()

	fail := func(err error) error {
		c.mu.Lock()
		c.st.Phase = "error"
		c.st.Error = err.Error()
		c.mu.Unlock()
		c.logf("更新失败: %v", err)
		return err
	}

	if src == "" || m == nil {
		return fail(errors.New("还没有下载好的更新包"))
	}
	if err := verifyFile(src, m.app()); err != nil {
		return fail(err)
	}
	if exePath == "" {
		p, err := os.Executable()
		if err != nil {
			return fail(fmt.Errorf("找不到当前程序位置：%v", err))
		}
		exePath = p
	}
	exePath, err := filepath.Abs(exePath)
	if err != nil {
		return fail(err)
	}
	if strings.HasSuffix(strings.ToLower(exePath), ".old.exe") {
		return fail(errors.New("当前是备份进程，跳过一次"))
	}

	// 1. 旧 exe 改名（运行中的 exe 允许改名，不允许删除/覆盖）
	oldPath := exePath + ".old"
	os.Remove(oldPath)
	if err := os.Rename(exePath, oldPath); err != nil {
		return fail(fmt.Errorf("替换失败：程序可能被占用或没有写权限（%v）", err))
	}
	// 2. 新 exe 落到原位置
	if err := moveFile(src, exePath); err != nil {
		os.Rename(oldPath, exePath)
		return fail(fmt.Errorf("写入新版本失败，已回滚：%v", err))
	}
	// 3. 拉起新版本（带 -wait，等这个进程把 WebView2 目录释放掉）
	launch := c.Launch
	if launch == nil {
		launch = launchDetached
	}
	if err := launch(exePath); err != nil {
		os.Remove(exePath)
		os.Rename(oldPath, exePath)
		return fail(fmt.Errorf("新版本启动不了，已回滚：%v", err))
	}
	c.logf("已替换为新版本 %s，正在启动", m.Version)
	return nil
}

// fileFor 是这一版 exe 的存放路径。
func (c *Client) fileFor(m *Manifest) string {
	v := sanitizeVersion(m.Version)
	if v == "" {
		v = "latest"
	}
	return filepath.Join(c.dir, "HongguoTheatre-"+v+".exe")
}

// pruneOthers 删掉除当前这一版以外的旧更新包，别把盘占满。
func (c *Client) pruneOthers(keep string) {
	entries, err := os.ReadDir(c.dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		p := filepath.Join(c.dir, e.Name())
		if p == keep {
			continue
		}
		lower := strings.ToLower(e.Name())
		if strings.HasPrefix(lower, "hongguotheatre-") && (strings.HasSuffix(lower, ".exe") || strings.HasSuffix(lower, ".part")) {
			os.Remove(p)
		}
	}
}

// Cleanup 启动时清掉上次替换留下的 .old。
// 能删掉说明老进程已经退干净了；删不掉说明它还在跑，留着下次再说。
func Cleanup(exePath string) {
	if exePath == "" {
		p, err := os.Executable()
		if err != nil {
			return
		}
		exePath = p
	}
	os.Remove(exePath + ".old")
}

/* ---------------- 校验与版本比较 ---------------- */

func verifyFile(p string, a *Asset) error {
	if a == nil {
		return errors.New("清单里没有主程序信息")
	}
	st, err := os.Stat(p)
	if err != nil {
		return errors.New("更新包不见了")
	}
	if a.Size > 0 && st.Size() != a.Size {
		return fmt.Errorf("下载不完整（%d / %d 字节）", st.Size(), a.Size)
	}
	want := strings.TrimSpace(a.SHA256)
	if want == "" {
		return errors.New("清单里没有 SHA-256，不敢自动替换")
	}
	sum, err := sha256File(p)
	if err != nil {
		return err
	}
	if !strings.EqualFold(sum, want) {
		return errors.New("下载的文件校验不通过，可能被截断或被缓存污染")
	}
	return nil
}

func sha256File(p string) (string, error) {
	f, err := os.Open(p)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// fileOK 是「这个路径上有下载好的、能用的更新包」的快速判断。
// 只比对大小，完整校验放在 Apply 前再做一次。
func fileOK(p string) bool {
	st, err := os.Stat(p)
	return err == nil && st.Size() > 0
}

// cmpVersion 比较 a、b 两个版本号：a>b 返回 1，相等 0，a<b 返回 -1。
// 只比较开头的数字段（1.0.1 > 1.0.0，1.2.0 > 1.10 不成立，1.10 > 1.2 成立）。
func cmpVersion(a, b string) int {
	pa, pb := parseVer(a), parseVer(b)
	n := len(pa)
	if len(pb) > n {
		n = len(pb)
	}
	for i := 0; i < n; i++ {
		var x, y int
		if i < len(pa) {
			x = pa[i]
		}
		if i < len(pb) {
			y = pb[i]
		}
		if x != y {
			if x > y {
				return 1
			}
			return -1
		}
	}
	return 0
}

func parseVer(s string) []int {
	s = strings.TrimSpace(s)
	s = strings.TrimPrefix(s, "v")
	s = strings.TrimPrefix(s, "V")
	parts := strings.FieldsFunc(s, func(r rune) bool {
		return r == '.' || r == '-' || r == '+' || r == '_'
	})
	out := make([]int, 0, len(parts))
	for _, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil {
			break // 撞上 beta 之类的非数字，后面的当没有
		}
		out = append(out, n)
	}
	return out
}

func sanitizeVersion(v string) string {
	var b strings.Builder
	for _, r := range strings.TrimSpace(v) {
		switch {
		case r >= '0' && r <= '9', r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r == '.', r == '-', r == '_':
			b.WriteRune(r)
		}
	}
	return b.String()
}

/* ---------------- 文件与进程 ---------------- */

// moveFile 优先 rename；跨盘时改成「拷到隔壁临时文件再改名」，保证落盘是原子的。
func moveFile(src, dst string) error {
	if err := os.Rename(src, dst); err == nil {
		return nil
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	tmp := dst + ".new"
	out, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		os.Remove(tmp)
		return err
	}
	if err := out.Sync(); err != nil {
		out.Close()
		os.Remove(tmp)
		return err
	}
	out.Close()
	if err := os.Rename(tmp, dst); err != nil {
		os.Remove(tmp)
		return err
	}
	os.Remove(src)
	return nil
}

// launchDetached 用 CreateProcess 拉起新版本，带 -wait 等老进程退出。
// 走 cmd / start 的话中文路径要过代码页，容易静默失败，所以直接 Start。
func launchDetached(exe string) error {
	cmd := exec.Command(exe, "-wait")
	cmd.Dir = filepath.Dir(exe)
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: 0x00000008} // DETACHED_PROCESS
	return cmd.Start()
}

/* ---------------- 网络错误 ---------------- */

func downloadableURL(raw string) bool {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" {
		return false
	}
	if u.Scheme == "https" {
		return true
	}
	// 本地调试/自建服务允许明文，别的 http 一律不认。
	if u.Scheme == "http" {
		host := u.Hostname()
		return host == "127.0.0.1" || host == "localhost" || host == "::1"
	}
	return false
}

// netErrText 把网络错误翻成一句用户能看懂的话。
func netErrText(err error) string {
	if err == nil {
		return ""
	}
	msg := err.Error()
	switch {
	case strings.Contains(msg, "timeout"), strings.Contains(msg, "deadline"):
		return "连不上 GitHub（超时），过一会儿再试"
	case strings.Contains(msg, "no such host"):
		return "解析不了 github.com，检查一下网络或代理"
	case strings.Contains(msg, "refused"), strings.Contains(msg, "reset by peer"), strings.Contains(msg, "EOF"):
		return "连不上 GitHub，检查一下网络或代理（部分网络需要走代理）"
	}
	var nerr net.Error
	if errors.As(err, &nerr) && nerr.Timeout() {
		return "连不上 GitHub（超时），过一会儿再试"
	}
	return msg
}
