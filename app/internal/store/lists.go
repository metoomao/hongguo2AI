package store

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// ListCache 缓存列表页的响应：首页、找剧、演员榜、演员作品这些翻页列表。
// 第一次拉下来就落盘到 lists.json，之后进页面直接用缓存，不再去动上游；
// 页面上那个「刷新」按钮会带 refresh=1 强制回源并覆盖缓存。
//
// 每条缓存有自己的过期时间（TTL），过期后照样回源，但旧值还留着，
// 上游抽风时还能拿它兜底。
type ListCache struct {
	mu   sync.Mutex
	path string
	m    map[string]listEntry
	// maxEntries 控制落盘文件大小，条目太多时按最旧的丢掉。
	maxEntries int
}

type listEntry struct {
	Data json.RawMessage `json:"data"`
	At   int64           `json:"at"`
}

// TTL 是各类列表的缓存时长。首页推荐流变化慢，给长一点；
// 搜索结果更看重时效，短一些。
const (
	ttlDefault = 2 * time.Hour
	ttlSearch  = 30 * time.Minute
	ttlPanel   = 6 * time.Hour
	ttlComment = 15 * time.Minute
)

// OpenListCache 打开（或新建）列表缓存文件。
func OpenListCache(path string) *ListCache {
	c := &ListCache{path: path, m: map[string]listEntry{}, maxEntries: 400}
	if b, err := os.ReadFile(path); err == nil {
		var m map[string]listEntry
		if json.Unmarshal(b, &m) == nil && m != nil {
			c.m = m
		}
	}
	return c
}

// ttlFor 按缓存 key 的前缀决定过期时间。
// 注意：带关键词的搜索根本不进缓存（见 server.serveFresh），这里命中 search| 的
// 只有空关键词的"按分类逛"那一份。
func ttlFor(key string) time.Duration {
	switch {
	case strings.HasPrefix(key, "search|"), strings.HasPrefix(key, "filter|"):
		return ttlSearch
	case strings.HasPrefix(key, "panel|"):
		return ttlPanel
	case strings.HasPrefix(key, "comments|"):
		return ttlComment
	default:
		return ttlDefault
	}
}

// Get 命中且没过期时返回缓存内容。
func (c *ListCache) Get(key string) (json.RawMessage, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.m[key]
	if !ok || len(e.Data) == 0 {
		return nil, false
	}
	if time.Since(time.Unix(e.At, 0)) > ttlFor(key) {
		return nil, false
	}
	return e.Data, true
}

// Stale 返回过期但还在的缓存，上游失败时用来兜底。
func (c *ListCache) Stale(key string) (json.RawMessage, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.m[key]
	if !ok || len(e.Data) == 0 {
		return nil, false
	}
	return e.Data, true
}

// Set 写入缓存并落盘。
func (c *ListCache) Set(key string, data []byte) {
	if len(data) == 0 {
		return
	}
	c.mu.Lock()
	c.m[key] = listEntry{Data: append(json.RawMessage(nil), data...), At: time.Now().Unix()}
	c.pruneLocked()
	c.mu.Unlock()
	c.save()
}

// pruneLocked 条目太多时丢掉最旧的。调用方必须已经持有锁。
func (c *ListCache) pruneLocked() {
	if len(c.m) <= c.maxEntries {
		return
	}
	type kv struct {
		k string
		a int64
	}
	all := make([]kv, 0, len(c.m))
	for k, e := range c.m {
		all = append(all, kv{k, e.At})
	}
	sort.Slice(all, func(i, j int) bool { return all[i].a < all[j].a })
	for i := 0; i < len(all) && len(c.m) > c.maxEntries; i++ {
		delete(c.m, all[i].k)
	}
}

// DeletePrefix 丢掉某个前缀的全部缓存（刷新某一页时用）。
func (c *ListCache) DeletePrefix(prefix string) {
	c.mu.Lock()
	for k := range c.m {
		if strings.HasPrefix(k, prefix) {
			delete(c.m, k)
		}
	}
	c.mu.Unlock()
	c.save()
}

// Clear 清空整个列表缓存。
func (c *ListCache) Clear() {
	c.mu.Lock()
	c.m = map[string]listEntry{}
	c.mu.Unlock()
	c.save()
}

// Size 是缓存条目数，设置页显示用。
func (c *ListCache) Size() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.m)
}

func (c *ListCache) save() {
	c.mu.Lock()
	b, err := json.Marshal(c.m)
	c.mu.Unlock()
	if err != nil {
		return
	}
	os.MkdirAll(filepath.Dir(c.path), 0o755)
	tmp := c.path + ".tmp"
	if os.WriteFile(tmp, b, 0o644) == nil {
		os.Rename(tmp, c.path)
	}
}
