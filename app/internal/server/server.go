// Package server 提供本地 HTTP API 与静态界面。
package server

import (
	"encoding/json"
	"io/fs"
	"log"
	"net/http"
	"path"
	"strconv"
	"strings"
	"sync"

	"hongguo-pc/internal/account"
	"hongguo-pc/internal/hg"
	"hongguo-pc/internal/media"
	"hongguo-pc/internal/store"
	"hongguo-pc/internal/update"
)

type Server struct {
	HG      *hg.Client
	Media   *media.Manager
	Store   *store.Store
	Web     fs.FS
	Cover   string
	Version string
	Log     *log.Logger
	// Cache 是列表页缓存（首页、找剧、演员榜…）。第一次拉下来就存着，
	// 再进页面直接用缓存，页面上点「刷新」才回源。
	Cache *store.ListCache
	// Restart 由 main 注入：重启整个程序。
	// 装完 HEVC 扩展只有重开一个 WebView2 才生效。
	Restart func()
	// Update 是版本更新器；Quit 用于替换完 exe 后退出当前进程。
	// 两者都由 main 注入，nil 时相关接口返回 501。
	Update *update.Client
	Quit   func(code int)

	// Acc 是账号登录态管理；登录后追剧与观看历史双向同步到红果云端。
	Acc *account.Manager
	// AccSessions 是进行中的登录流程（扫码 / 短信）。
	AccSessions *accountSessions
	// OfficialURL 是官网登录反代地址（独立端口）；登录弹窗的 iframe 用。
	OfficialURL string

	// 封面代理的运行时状态（惰性初始化，见 cover.go）：
	// 专用连接池、解码限流、同 key 抓取去重。
	coverOnce   sync.Once
	coverClient *http.Client
	coverSem    chan struct{}
	coverMu     sync.Mutex
	coverInf    map[string]*coverCall
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/home", s.handleHome)
	mux.HandleFunc("/api/search", s.handleSearch)
	mux.HandleFunc("/api/filters", s.handleFilters)
	mux.HandleFunc("/api/filter", s.handleFilter)
	mux.HandleFunc("/api/suggest", s.handleSuggest)
	mux.HandleFunc("/api/actors", s.handleActors)
	mux.HandleFunc("/api/actor", s.handleActor)
	mux.HandleFunc("/api/actor/works", s.handleActorWorks)
	mux.HandleFunc("/api/series", s.handleSeries)
	mux.HandleFunc("/api/comments", s.handleComments)
	mux.HandleFunc("/api/danmaku", s.handleDanmaku)
	mux.HandleFunc("/api/play", s.handlePlay)
	mux.HandleFunc("/api/job", s.handleJob)
	mux.HandleFunc("/api/library", s.handleLibrary)
	mux.HandleFunc("/api/progress", s.handleProgress)
	mux.HandleFunc("/api/follow", s.handleFollow)
	mux.HandleFunc("/api/unfollow", s.handleUnfollow)
	mux.HandleFunc("/api/history/remove", s.handleRemoveHistory)
	mux.HandleFunc("/api/settings", s.handleSettings)
	mux.HandleFunc("/api/cache/clear", s.handleClearCache)
	mux.HandleFunc("/api/cache/lists", s.handleClearLists)
	mux.HandleFunc("/api/reset-device", s.handleReset)
	mux.HandleFunc("/api/config", s.handleConfig)
	mux.HandleFunc("/api/decoder", s.handleDecoder)
	mux.HandleFunc("/api/decoder/store", s.handleDecoderStore)
	mux.HandleFunc("/api/decoder/install", s.handleDecoderInstall)
	mux.HandleFunc("/api/decoder/repair", s.handleDecoderRepair)
	mux.HandleFunc("/api/decoder/reveal", s.handleDecoderReveal)
	mux.HandleFunc("/api/restart", s.handleRestart)
	mux.HandleFunc("/api/update", s.handleUpdateState)
	mux.HandleFunc("/api/update/check", s.handleUpdateCheck)
	mux.HandleFunc("/api/update/download", s.handleUpdateDownload)
	mux.HandleFunc("/api/update/apply", s.handleUpdateApply)
	mux.HandleFunc("/api/update/page", s.handleUpdatePage)
	s.accountRoute(mux)
	mux.HandleFunc("/media", s.handleMedia)
	mux.HandleFunc("/cover", s.handleCover)
	mux.Handle("/", s.staticHandler())
	return mux
}

func (s *Server) staticHandler() http.Handler {
	fileServer := http.FileServer(http.FS(s.Web))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := strings.TrimPrefix(r.URL.Path, "/")
		if p == "" {
			p = "index.html"
		}
		if _, err := fs.Stat(s.Web, path.Clean(p)); err != nil {
			r = r.Clone(r.Context())
			r.URL.Path = "/index.html"
		}
		if strings.HasSuffix(p, ".html") || p == "index.html" {
			w.Header().Set("Cache-Control", "no-store")
		} else {
			// 前端资源内嵌在 exe 里，体积很小；不缓存可以避免升级后看到旧界面。
			w.Header().Set("Cache-Control", "no-cache")
		}
		fileServer.ServeHTTP(w, r)
	})
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, map[string]string{"error": friendlyErr(msg)})
}

// friendlyErr 把 SDK 抛出的英文/代码错误转成用户看得懂的一句话。
func friendlyErr(msg string) string {
	s := strings.ToLower(msg)
	switch {
	case strings.Contains(msg, "101000"), strings.Contains(s, "content_gone"), strings.Contains(msg, "服务异常"):
		return "红果服务暂时没响应，稍等几秒再试一次"
	case strings.Contains(s, "rate_limited"), strings.Contains(s, "anonymous"):
		return "当前匿名设备被限流了，等一会儿或到设置里「换一台」设备"
	case strings.Contains(s, "signer"):
		return "签名服务暂时不可用，稍后再试"
	case strings.Contains(s, "timeout"), strings.Contains(s, "deadline"):
		return "网络超时了，检查一下网络再试"
	case strings.Contains(s, "no such host"), strings.Contains(s, "connection"):
		return "连不上红果服务器，检查一下网络"
	}
	return msg
}

// cachedList 走缓存的列表接口：命中就直接返回缓存里的 JSON，没命中才回源。
// 请求带 refresh=1 时强制回源（页面上那个「刷新」按钮就是这么用的）。
// 上游出问题时，缓存里过期的那份还能顶上，页面不至于白屏。
// serveFresh 完全不碰缓存：每次都回源。关键词搜索走这条——
// 搜索结果是一次性查询，存下来既会被下次搜索拿到旧结果，又会挤掉首页/分类浏览
// 那些"标签"的列表缓存，所以干脆一份都不留。
func (s *Server) serveFresh(w http.ResponseWriter, produce func() (any, error)) {
	v, err := produce()
	if err != nil {
		writeErr(w, 502, err.Error())
		return
	}
	writeJSON(w, 200, v)
}

func (s *Server) cachedList(w http.ResponseWriter, r *http.Request, key string, produce func() (any, error)) {
	refresh := r.URL.Query().Get("refresh") == "1"
	if s.Cache != nil && !refresh {
		if raw, ok := s.Cache.Get(key); ok {
			writeRawJSON(w, raw, "hit")
			return
		}
	}
	v, err := produce()
	if err != nil {
		if s.Cache != nil {
			if raw, ok := s.Cache.Stale(key); ok {
				writeRawJSON(w, raw, "stale")
				return
			}
		}
		writeErr(w, 502, err.Error())
		return
	}
	raw, merr := json.Marshal(v)
	if merr != nil {
		writeErr(w, 500, merr.Error())
		return
	}
	if s.Cache != nil {
		s.Cache.Set(key, raw)
	}
	writeRawJSON(w, raw, "miss")
}

func writeRawJSON(w http.ResponseWriter, raw []byte, cacheState string) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	if cacheState != "" {
		w.Header().Set("X-Cache", cacheState)
	}
	w.Write(raw)
}

func (s *Server) handleHome(w http.ResponseWriter, r *http.Request) {
	tab := r.URL.Query().Get("tab")
	if tab == "" {
		tab = "recommend"
	}
	cursor := r.URL.Query().Get("cursor")
	key := "home|" + tab + "|" + cursor
	s.cachedList(w, r, key, func() (any, error) {
		items, next, more, err := s.HG.Home(r.Context(), tab, cursor)
		if err != nil {
			return nil, err
		}
		return map[string]any{"items": items, "cursor": next, "has_more": more}, nil
	})
}

func (s *Server) handleSearch(w http.ResponseWriter, r *http.Request) {
	// q 为空不报错，直接给推荐流：找剧页一进来就有剧可点。
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	filter := r.URL.Query().Get("filter")
	cursor := r.URL.Query().Get("cursor")
	key := "search|" + q + "|" + filter + "|" + cursor
	produce := func() (any, error) {
		items, next, more, err := s.HG.Search(r.Context(), q, filter, cursor)
		if err != nil {
			return nil, err
		}
		return map[string]any{"items": items, "cursor": next, "has_more": more}, nil
	}
	if q == "" {
		// 空关键词是"按分类逛"，和首页一样是一份可以复用的列表缓存。
		s.cachedList(w, r, key, produce)
		return
	}
	// 有关键词：一次性查询，每次回源、也不写缓存。
	s.serveFresh(w, produce)
}

func (s *Server) handleActors(w http.ResponseWriter, r *http.Request) {
	cursor := r.URL.Query().Get("cursor")
	key := "actors|" + cursor
	s.cachedList(w, r, key, func() (any, error) {
		items, next, more, err := s.HG.Actors(r.Context(), cursor)
		if err != nil {
			return nil, err
		}
		return map[string]any{"items": items, "cursor": next, "has_more": more}, nil
	})
}

// handleFilters 给出找剧页的筛选面板（主题/设定/背景/排序……）。
func (s *Server) handleFilters(w http.ResponseWriter, r *http.Request) {
	genre := hg.GenreOfFilter(r.URL.Query().Get("tab"))
	key := "panel|" + genre
	s.cachedList(w, r, key, func() (any, error) {
		rows, err := s.HG.Filters(r.Context(), genre)
		if err != nil {
			return nil, err
		}
		return map[string]any{"rows": rows, "genre": genre}, nil
	})
}

// handleFilter 按筛选条件取一页短剧。sel 形如 "category_dim_theme:cate_5000,sort:hot_score"。
func (s *Server) handleFilter(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	genre := hg.GenreOfFilter(q.Get("tab"))
	sel := map[string]string{}
	for _, pair := range strings.Split(q.Get("sel"), ",") {
		k, v, ok := strings.Cut(strings.TrimSpace(pair), ":")
		if !ok || k == "" || v == "" {
			continue
		}
		sel[k] = v
	}
	cursor := q.Get("cursor")
	key := "filter|" + genre + "|" + q.Get("sel") + "|" + cursor
	s.cachedList(w, r, key, func() (any, error) {
		items, next, more, err := s.HG.FilterList(r.Context(), genre, sel, cursor)
		if err != nil {
			return nil, err
		}
		return map[string]any{"items": items, "cursor": next, "has_more": more}, nil
	})
}

func (s *Server) handleActor(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.URL.Query().Get("id"))
	if id == "" {
		writeErr(w, 400, "缺少 id")
		return
	}
	key := "actor|" + id
	s.cachedList(w, r, key, func() (any, error) {
		return s.HG.ActorInfo(r.Context(), id)
	})
}

func (s *Server) handleActorWorks(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.URL.Query().Get("id"))
	if id == "" {
		writeErr(w, 400, "缺少 id")
		return
	}
	cursor := r.URL.Query().Get("cursor")
	key := "works|" + id + "|" + cursor
	s.cachedList(w, r, key, func() (any, error) {
		items, next, more, err := s.HG.ActorWorks(r.Context(), id, cursor)
		if err != nil {
			return nil, err
		}
		return map[string]any{"items": items, "cursor": next, "has_more": more}, nil
	})
}

func (s *Server) handleSuggest(w http.ResponseWriter, r *http.Request) {
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	if q == "" {
		writeJSON(w, 200, []string{})
		return
	}
	items, err := s.HG.Suggest(r.Context(), q)
	if err != nil {
		writeJSON(w, 200, []string{})
		return
	}
	writeJSON(w, 200, items)
}

func (s *Server) handleSeries(w http.ResponseWriter, r *http.Request) {
	id := r.URL.Query().Get("id")
	if id == "" {
		writeErr(w, 400, "缺少 id")
		return
	}
	key := "series|" + id
	s.cachedList(w, r, key, func() (any, error) {
		return s.HG.Detail(r.Context(), id)
	})
}

func (s *Server) handleComments(w http.ResponseWriter, r *http.Request) {
	sid := r.URL.Query().Get("sid")
	eid := r.URL.Query().Get("eid")
	if sid == "" || eid == "" {
		writeErr(w, 400, "缺少 sid 或 eid")
		return
	}
	kind := r.URL.Query().Get("kind")
	cursor := r.URL.Query().Get("cursor")
	key := "comments|" + sid + "|" + eid + "|" + kind + "|" + cursor
	s.cachedList(w, r, key, func() (any, error) {
		return s.HG.Comments(r.Context(), sid, eid, kind, cursor)
	})
}

func (s *Server) handleDanmaku(w http.ResponseWriter, r *http.Request) {
	sid := r.URL.Query().Get("sid")
	eid := r.URL.Query().Get("eid")
	if sid == "" || eid == "" {
		writeErr(w, 400, "缺少 sid 或 eid")
		return
	}
	start, _ := strconv.ParseInt(r.URL.Query().Get("start"), 10, 64)
	page, err := s.HG.Danmaku(r.Context(), sid, eid, r.URL.Query().Get("cursor"), start)
	if err != nil {
		writeErr(w, 502, err.Error())
		return
	}
	writeJSON(w, 200, page)
}

type playReq struct {
	EID     string `json:"eid"`
	SID     string `json:"sid"`
	Quality string `json:"quality"`
}

func (s *Server) handlePlay(w http.ResponseWriter, r *http.Request) {
	if r.Method != "POST" {
		writeErr(w, 405, "method")
		return
	}
	var req playReq
	json.NewDecoder(r.Body).Decode(&req)
	if req.EID == "" {
		writeErr(w, 400, "缺少集 id")
		return
	}
	if req.Quality == "" {
		req.Quality = s.Store.Settings().Quality
	}
	job := s.Media.Prepare(req.EID, req.Quality)
	writeJSON(w, 200, job)
}

func (s *Server) handleJob(w http.ResponseWriter, r *http.Request) {
	id := r.URL.Query().Get("id")
	j := s.Media.Get(id)
	if j == nil {
		writeErr(w, 404, "任务不存在")
		return
	}
	writeJSON(w, 200, j)
}

func (s *Server) handleLibrary(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, 200, s.Store.Snapshot())
}

func (s *Server) handleProgress(w http.ResponseWriter, r *http.Request) {
	if r.Method != "POST" {
		writeErr(w, 405, "method")
		return
	}
	var h store.History
	if err := json.NewDecoder(r.Body).Decode(&h); err != nil {
		writeErr(w, 400, "bad json")
		return
	}
	s.Store.Progress(h)
	// 登录了就把进度推上云端（内部按 30 秒限流）。
	if s.Acc != nil && s.Acc.Syncable() {
		s.Acc.PushProgress(r.Context(), account.CloudProgress{
			SeriesID: h.SeriesID,
			EpID:     h.EpID,
			EpNum:    h.EpNum,
			Pos:      h.Pos,
			Dur:      h.Dur,
			At:       h.At,
		}, 0, false)
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func (s *Server) handleFollow(w http.ResponseWriter, r *http.Request) {
	if r.Method != "POST" {
		writeErr(w, 405, "method")
		return
	}
	var f store.Follow
	if err := json.NewDecoder(r.Body).Decode(&f); err != nil {
		writeErr(w, 400, "bad json")
		return
	}
	list := s.Store.Follow(f)
	// 登录了就把追剧推上云端，失败只写日志（本地已落盘，下次同步再试）。
	if s.Acc != nil && s.Acc.Syncable() {
		s.Acc.SetFavorite(r.Context(), f.SeriesID, true)
	}
	writeJSON(w, 200, list)
}

func (s *Server) handleUnfollow(w http.ResponseWriter, r *http.Request) {
	if r.Method != "POST" {
		writeErr(w, 405, "method")
		return
	}
	var f struct {
		ID string `json:"id"`
	}
	json.NewDecoder(r.Body).Decode(&f)
	list := s.Store.Unfollow(f.ID)
	// 登录了就把取消追剧推上云端，失败只写日志。
	if s.Acc != nil && s.Acc.Syncable() {
		s.Acc.SetFavorite(r.Context(), f.ID, false)
	}
	writeJSON(w, 200, list)
}

func (s *Server) handleRemoveHistory(w http.ResponseWriter, r *http.Request) {
	var f struct {
		ID string `json:"id"`
	}
	json.NewDecoder(r.Body).Decode(&f)
	s.Store.RemoveHistory(f.ID)
	writeJSON(w, 200, s.Store.Snapshot())
}

func (s *Server) handleSettings(w http.ResponseWriter, r *http.Request) {
	if r.Method == "POST" {
		var in store.Settings
		json.NewDecoder(r.Body).Decode(&in)
		writeJSON(w, 200, s.Store.SetSettings(in))
		return
	}
	writeJSON(w, 200, s.Store.Settings())
}

func (s *Server) handleClearCache(w http.ResponseWriter, r *http.Request) {
	freed := s.Media.Clear()
	writeJSON(w, 200, map[string]int64{"freed": freed})
}

// handleClearLists 清掉列表页缓存（首页、找剧、演员榜这些）。
// 页面上每个列表自己也有「刷新」按钮，这里是「全清」。
func (s *Server) handleClearLists(w http.ResponseWriter, r *http.Request) {
	n := 0
	if s.Cache != nil {
		n = s.Cache.Size()
		s.Cache.Clear()
	}
	writeJSON(w, 200, map[string]int{"cleared": n})
}

func (s *Server) handleReset(w http.ResponseWriter, r *http.Request) {
	name, err := s.HG.ResetDevice(r.Context())
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "device": name})
}

func (s *Server) handleConfig(w http.ResponseWriter, r *http.Request) {
	lists := 0
	if s.Cache != nil {
		lists = s.Cache.Size()
	}
	writeJSON(w, 200, map[string]any{
		"version":    s.Version,
		"quality":    s.Store.Settings().Quality,
		"cache_size": s.Media.CacheSize(),
		"cache_mb":   s.Store.Settings().CacheMB,
		"lists":      lists,
		"device":     s.HG.DeviceName(),
	})
}

// handleMedia 提供分集媒体流：缓存完整走文件服务，未完整走流式解密代理
// （边下边解密，支持 Range 与 seek）。
func (s *Server) handleMedia(w http.ResponseWriter, r *http.Request) {
	key := r.URL.Query().Get("k")
	if key == "" {
		writeErr(w, 400, "缺少 k")
		return
	}
	if !s.Media.ServeMedia(w, r, key) {
		writeErr(w, 404, "尚未准备好")
	}
}

var coverHosts = []string{"fqnovelpic.com", "snssdk.com", "byteimg.com", "pstatp.com", "qidian.com", "novelmm.com", "zhangmen.com", "douyinpic.com"}

func allowedCoverHost(host string) bool {
	for _, h := range coverHosts {
		if host == h || strings.HasSuffix(host, "."+h) {
			return true
		}
	}
	return false
}
