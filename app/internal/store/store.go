// Package store 把追剧、断点与偏好存成本地 JSON。
package store

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"
)

type Follow struct {
	SeriesID string  `json:"series_id"`
	Title    string  `json:"title"`
	Cover    string  `json:"cover"`
	Eps      int     `json:"eps"`
	LastEp   int     `json:"last_ep"`
	LastPos  float64 `json:"last_pos"`
	At       int64   `json:"at"`
}

type History struct {
	SeriesID string  `json:"series_id"`
	Title    string  `json:"title"`
	Cover    string  `json:"cover"`
	EpID     string  `json:"ep_id"`
	EpNum    int     `json:"ep_num"`
	Pos      float64 `json:"pos"`
	Dur      float64 `json:"dur"`
	At       int64   `json:"at"`
}

type Settings struct {
	Quality  string  `json:"quality"`
	AutoNext bool    `json:"auto_next"`
	Volume   float64 `json:"volume"`
	// Muted 静音开关：和 Volume 分开存，静音后取消静音才能回到原来那一格。
	Muted   bool `json:"muted"`
	CacheMB int  `json:"cache_mb"`
	// Speed 播放倍速（0.5 ~ 3.0），1 表示原速；0 视为没设置过
	Speed float64 `json:"speed"`
	// 弹幕：开关、密度档位（0 满屏 ~ 4 极简）、显示区域、字号
	Danmaku *bool  `json:"danmaku,omitempty"`
	DmLevel int    `json:"dm_level"`
	DmArea  string `json:"dm_area"`
	DmSize  int    `json:"dm_size"`
}

type Data struct {
	Follows  []Follow  `json:"follows"`
	History  []History `json:"history"`
	Settings Settings  `json:"settings"`
}

type Store struct {
	path string
	mu   sync.Mutex
	d    Data
}

func Open(path string) (*Store, error) {
	s := &Store{path: path, d: Data{Settings: Settings{Quality: "720p", AutoNext: true, Volume: 0.9, CacheMB: 4096, Speed: 1}}}
	if b, err := os.ReadFile(path); err == nil {
		_ = json.Unmarshal(b, &s.d)
	}
	if s.d.Settings.Quality == "" {
		s.d.Settings.Quality = "720p"
	}
	// 旧配置文件没有倍速字段：补一个原速。
	if s.d.Settings.Speed <= 0 {
		s.d.Settings.Speed = 1
	}
	// 旧配置文件没有音量字段（解出来是 0）：补回默认音量 0.9。
	// 用户主动静音时 Muted 为真、Volume 保留静音前那一格，不会走到这里。
	if s.d.Settings.Volume <= 0 && !s.d.Settings.Muted {
		s.d.Settings.Volume = 0.9
	}
	// 旧配置文件没有弹幕字段：给一份默认（智能区域、中号字、满屏）。
	if s.d.Settings.DmArea == "" {
		s.d.Settings.DmArea = "auto"
		s.d.Settings.DmSize = 1
	}
	return s, nil
}

func (s *Store) save() {
	// 紧凑 JSON：这份文件只有程序自己读，缩进换行只是白花 CPU 和磁盘。
	// 播放进度每 5 秒存一次，没必要每次都格式化一遍。
	b, err := json.Marshal(s.d)
	if err != nil {
		return
	}
	os.MkdirAll(filepath.Dir(s.path), 0o755)
	tmp := s.path + ".tmp"
	if os.WriteFile(tmp, b, 0o644) == nil {
		os.Rename(tmp, s.path)
	}
}

func (s *Store) Snapshot() Data {
	s.mu.Lock()
	defer s.mu.Unlock()
	cp := s.d
	cp.Follows = append([]Follow(nil), s.d.Follows...)
	cp.History = append([]History(nil), s.d.History...)
	return cp
}

func (s *Store) Settings() Settings {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.d.Settings
}

func (s *Store) SetSettings(in Settings) Settings {
	s.mu.Lock()
	defer s.mu.Unlock()
	if in.Quality != "" {
		s.d.Settings.Quality = in.Quality
	}
	s.d.Settings.AutoNext = in.AutoNext
	// 音量允许拖到 0（0 就是彻底没声），所以要按区间判断，不能只认大于 0。
	if in.Volume >= 0 && in.Volume <= 1 {
		s.d.Settings.Volume = in.Volume
	}
	s.d.Settings.Muted = in.Muted
	if in.CacheMB > 0 {
		s.d.Settings.CacheMB = in.CacheMB
	}
	if in.Speed >= 0.5 && in.Speed <= 3 {
		s.d.Settings.Speed = in.Speed
	}
	if in.Danmaku != nil {
		s.d.Settings.Danmaku = in.Danmaku
	}
	if in.DmLevel >= 0 && in.DmLevel <= 4 {
		s.d.Settings.DmLevel = in.DmLevel
	}
	switch in.DmArea {
	case "auto", "full", "top", "bottom":
		s.d.Settings.DmArea = in.DmArea
	}
	if in.DmSize >= 0 && in.DmSize <= 2 {
		s.d.Settings.DmSize = in.DmSize
	}
	s.save()
	return s.d.Settings
}

func (s *Store) Follow(f Follow) []Follow {
	s.mu.Lock()
	defer s.mu.Unlock()
	f.At = time.Now().Unix()
	replaced := false
	for i := range s.d.Follows {
		if s.d.Follows[i].SeriesID == f.SeriesID {
			if f.LastEp == 0 {
				f.LastEp = s.d.Follows[i].LastEp
			}
			s.d.Follows[i] = f
			replaced = true
		}
	}
	if !replaced {
		s.d.Follows = append(s.d.Follows, f)
	}
	s.save()
	return append([]Follow(nil), s.d.Follows...)
}

func (s *Store) Unfollow(id string) []Follow {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := s.d.Follows[:0]
	for _, f := range s.d.Follows {
		if f.SeriesID != id {
			out = append(out, f)
		}
	}
	s.d.Follows = out
	s.save()
	return append([]Follow(nil), s.d.Follows...)
}

// Progress 记录断点，同时更新追剧进度。
func (s *Store) Progress(h History) {
	s.mu.Lock()
	defer s.mu.Unlock()
	h.At = time.Now().Unix()
	found := false
	for i := range s.d.History {
		if s.d.History[i].SeriesID == h.SeriesID {
			s.d.History[i] = h
			found = true
			break
		}
	}
	if !found {
		s.d.History = append(s.d.History, h)
	}
	sort.Slice(s.d.History, func(i, j int) bool { return s.d.History[i].At > s.d.History[j].At })
	if len(s.d.History) > 60 {
		s.d.History = s.d.History[:60]
	}
	for i := range s.d.Follows {
		if s.d.Follows[i].SeriesID == h.SeriesID {
			s.d.Follows[i].LastEp = h.EpNum
			s.d.Follows[i].LastPos = h.Pos
			if h.Cover != "" {
				s.d.Follows[i].Cover = h.Cover
			}
		}
	}
	s.save()
}

// MergeHistory 把云端拉回的历史并进来：同剧取时间新的那条，云端独有的补进来。
func (s *Store) MergeHistory(in []History) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, h := range in {
		found := false
		for i := range s.d.History {
			if s.d.History[i].SeriesID == h.SeriesID {
				found = true
				if h.At >= s.d.History[i].At {
					s.d.History[i] = h
				}
				break
			}
		}
		if !found {
			s.d.History = append(s.d.History, h)
		}
	}
	sort.Slice(s.d.History, func(i, j int) bool { return s.d.History[i].At > s.d.History[j].At })
	if len(s.d.History) > 60 {
		s.d.History = s.d.History[:60]
	}
	s.save()
}

func (s *Store) RemoveHistory(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := s.d.History[:0]
	for _, h := range s.d.History {
		if h.SeriesID != id {
			out = append(out, h)
		}
	}
	s.d.History = out
	s.save()
}

func (s *Store) ClearHistory() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.d.History = nil
	s.save()
}
