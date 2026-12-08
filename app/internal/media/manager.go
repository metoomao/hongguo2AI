// Package media 负责把一集短剧下载下来、用 CENC 密钥解密、落到本地缓存并对外提供文件。
package media

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"hongguo-pc/internal/hg"

	"github.com/beilunyang/openhongguo/sdk/model"
)

// 任务状态
const (
	StateResolving   = "resolving"
	StateDownloading = "downloading"
	StateDecrypting  = "decrypting"
	StateReady       = "ready"
	StateError       = "error"
)

// Job 是一集的准备进度。
type Job struct {
	ID       string  `json:"id"`
	State    string  `json:"state"`
	Progress float64 `json:"progress"`
	Message  string  `json:"message,omitempty"`
	File     string  `json:"-"`
	Size     int64   `json:"size"`
	Quality  string  `json:"quality,omitempty"`
	Duration int     `json:"duration,omitempty"`
}

// Manager 管理下载与解密任务。
type Manager struct {
	dir    string
	hg     *hg.Client
	limit  int64
	client *http.Client

	mu     sync.Mutex
	jobs   map[string]*Job
	plans  map[string]*streamPlan // 流式代理计划（key -> plan）
	slocks map[string]*sync.Mutex // 每个 key 的补块互斥锁
	// done 记录「块已经全齐」的分集。命中时 Cached 直接返回，不再 stat + 读
	// .meta + 解 JSON——那套下来在 Windows 上要 200µs 以上，而视频播放会发
	// 几十上百个 Range 请求，每个都白跑一遍。
	done map[string]bool
	// lastTrim 让缓存清理最多半分钟跑一次。trim 要遍历目录逐个 stat，
	// 每准备一集都扫一遍纯属浪费。
	lastTrim time.Time
}

func New(dir string, c *hg.Client, limitBytes int64) *Manager {
	os.MkdirAll(dir, 0o755)
	return &Manager{
		dir:   dir,
		hg:    c,
		limit: limitBytes,
		client: &http.Client{
			Timeout: 0,
			Transport: &http.Transport{
				Proxy:                 nil,
				MaxIdleConns:          16,
				IdleConnTimeout:       60 * time.Second,
				TLSHandshakeTimeout:   10 * time.Second,
				ResponseHeaderTimeout: 25 * time.Second,
				DisableCompression:    true,
			},
		},
		jobs:   map[string]*Job{},
		plans:  map[string]*streamPlan{},
		slocks: map[string]*sync.Mutex{},
		done:   map[string]bool{},
	}
}

// Key 组成缓存键：一集 + 一个清晰度只留一份文件。
func Key(eid, quality string) string {
	return eid + "_" + quality
}

func (m *Manager) path(key string) string {
	return filepath.Join(m.dir, key+".mp4")
}

// Cached 返回已解密的本地文件（完整才算命中）。
// 流式代理的缓存带 .meta 位图，块齐才视为完整；旧版整文件缓存没有 meta，直接认。
func (m *Manager) Cached(key string) (string, bool) {
	if !m.cacheComplete(key) {
		return "", false
	}
	p := m.path(key)
	return p, true
}

func (m *Manager) Get(id string) *Job {
	m.mu.Lock()
	defer m.mu.Unlock()
	if j, ok := m.jobs[id]; ok {
		cp := *j
		return &cp
	}
	return nil
}

// Prepare 启动（或复用）一个准备任务，立即返回任务 id。
//
// 注意：这里绝对不能「持着 m.mu 调 Cached」——Cached 会走到 isDone，它内部
// 还要拿同一把 m.mu，而 Go 的 sync.Mutex 不可重入，那样一旦同一集已经缓存好
// 再播第二次，整个媒体模块连同 /api/play、/api/job、/media 会一起死锁，
// 前端就一直停在「正在取片…」。
func (m *Manager) Prepare(eid, quality string) *Job {
	key := Key(eid, quality)

	m.mu.Lock()
	cur, ok := m.jobs[key]
	m.mu.Unlock()

	if ok && cur.State != StateError {
		// 还在解析/下载：把当前进度给前端，让轮询接着跑。
		if cur.State != StateReady {
			cp := *cur
			return &cp
		}
		// 标着 ready 但文件被清掉了（比如设置里清了缓存），得重新走一遍。
		if _, alive := m.Cached(key); alive {
			cp := *cur
			return &cp
		}
	}

	j := &Job{ID: key, State: StateResolving, Progress: 0.01}
	m.mu.Lock()
	// 放开锁的那一小会儿可能已经有别的请求建好了任务，别把它顶掉。
	if other, ok2 := m.jobs[key]; ok2 && other.State != StateError && other.State != StateReady {
		cp := *other
		m.mu.Unlock()
		return &cp
	}
	m.jobs[key] = j
	m.mu.Unlock()

	go m.run(j, eid, quality)
	return j
}

func (m *Manager) update(key string, fn func(*Job)) {
	m.mu.Lock()
	if j, ok := m.jobs[key]; ok {
		fn(j)
	}
	m.mu.Unlock()
}

func (m *Manager) fail(key string, err error) {
	m.update(key, func(j *Job) {
		j.State = StateError
		j.Message = friendly(err)
	})
}

func friendly(err error) string {
	if err == nil {
		return ""
	}
	s := err.Error()
	switch {
	case strings.Contains(s, "anonymous") || strings.Contains(s, "RATE_LIMITED"):
		return "匿名设备被限流，稍后重试或点设置里的重置设备"
	case strings.Contains(s, "signer"):
		return "签名服务暂不可用，请稍后再试"
	}
	return s
}

func (m *Manager) run(j *Job, eid, quality string) {
	key := j.ID
	if p, ok := m.Cached(key); ok {
		if st, err := os.Stat(p); err == nil {
			m.update(key, func(jb *Job) {
				jb.State = StateReady
				jb.Progress = 1
				jb.File = p
				jb.Size = st.Size()
			})
			return
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()

	// 流式代理：解析地址 + 建 plan（拿 moov、样本表）即可开播，
	// 下载与解密都推迟到浏览器真正来取流的时候。
	plan, err := m.buildPlan(ctx, eid, quality)
	if err != nil {
		m.fail(key, err)
		return
	}
	m.mu.Lock()
	m.plans[key] = plan
	m.mu.Unlock()
	// 先把缓存文件建出来：等浏览器并发发 Range 时才创建的话，几个请求会
	// 同时抢着建同一个文件，Windows 上容易被杀软/索引服务插一脚。
	if f, ferr := os.OpenFile(m.path(key), os.O_RDWR|os.O_CREATE, 0o644); ferr == nil {
		f.Close()
	}
	m.update(key, func(jb *Job) {
		jb.State = StateReady
		jb.Progress = 1
		jb.Quality = plan.quality
		jb.Duration = plan.duration
		jb.Size = plan.total
	})
	m.trim()
}

func pickStream(streams []model.Stream, quality string) (model.Stream, bool) {
	order := []string{quality, "1080p", "720p", "540p", "480p", "360p"}
	for _, want := range order {
		if want == "" {
			continue
		}
		for _, s := range streams {
			if s.URL != "" && (s.Definition == want || s.Quality == want) {
				return s, true
			}
		}
	}
	for _, s := range streams {
		if s.URL != "" && !s.HLS && !s.Dash {
			return s, true
		}
	}
	return model.Stream{}, false
}

// trim 清理超额的旧缓存（按修改时间从旧到新删）。
func (m *Manager) trim() {
	if m.limit <= 0 {
		return
	}
	m.mu.Lock()
	if time.Since(m.lastTrim) < 30*time.Second {
		m.mu.Unlock()
		return
	}
	m.lastTrim = time.Now()
	m.mu.Unlock()
	entries, err := os.ReadDir(m.dir)
	if err != nil {
		return
	}
	type f struct {
		p  string
		at time.Time
		sz int64
	}
	var files []f
	var total int64
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".mp4") {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		files = append(files, f{filepath.Join(m.dir, e.Name()), info.ModTime(), info.Size()})
		total += info.Size()
	}
	if total <= m.limit {
		return
	}
	sort.Slice(files, func(i, j int) bool { return files[i].at.Before(files[j].at) })
	for _, fl := range files {
		if total <= m.limit {
			break
		}
		os.Remove(fl.p)
		os.Remove(fl.p + ".meta") // 流式缓存的位图一并删掉
		m.forgetDone(strings.TrimSuffix(filepath.Base(fl.p), ".mp4"))
		total -= fl.sz
	}
}

// Clear 清空全部缓存。
func (m *Manager) Clear() int64 {
	entries, _ := os.ReadDir(m.dir)
	var freed int64
	for _, e := range entries {
		p := filepath.Join(m.dir, e.Name())
		if info, err := e.Info(); err == nil {
			freed += info.Size()
		}
		os.Remove(p)
	}
	m.mu.Lock()
	m.done = map[string]bool{}
	m.plans = map[string]*streamPlan{}
	m.mu.Unlock()
	return freed
}

// CacheSize 返回缓存占用。
func (m *Manager) CacheSize() int64 {
	entries, _ := os.ReadDir(m.dir)
	var total int64
	for _, e := range entries {
		if info, err := e.Info(); err == nil {
			total += info.Size()
		}
	}
	return total
}
