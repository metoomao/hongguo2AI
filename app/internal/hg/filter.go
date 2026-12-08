package hg

import (
	"context"
	"strings"
	"time"

	"github.com/beilunyang/openhongguo/sdk"
)

// FilterOption 是筛选面板里的一个可选标签。
type FilterOption struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

// FilterRow 是一个筛选维度（主题、设定、背景、排序……）。
type FilterRow struct {
	Key     string         `json:"key"`
	Name    string         `json:"name"`
	Options []FilterOption `json:"options"`
}

// GenreOfFilter 把界面的体裁标签翻成上游的 req_scene。
// 空字符串表示"全部体裁"。
func GenreOfFilter(tab string) string {
	switch tab {
	case "real":
		return "short_play"
	case "comic":
		return "comic_series"
	case "ai":
		return "ai_series"
	}
	return ""
}

type filterCache struct {
	rows []FilterRow
	at   time.Time
}

// Filters 返回某个体裁的筛选面板。面板很少变，缓存 10 分钟。
func (c *Client) Filters(ctx context.Context, genre string) ([]FilterRow, error) {
	c.mu.Lock()
	if c.filters == nil {
		c.filters = map[string]filterCache{}
	}
	if e, ok := c.filters[genre]; ok && time.Since(e.at) < 10*time.Minute {
		rows := e.rows
		c.mu.Unlock()
		return rows, nil
	}
	c.mu.Unlock()

	rows, err := c.sdk.ShortFilterPanel(ctx, genre)
	if err != nil {
		return nil, err
	}
	out := make([]FilterRow, 0, len(rows))
	for _, r := range rows {
		// 体裁那一行由界面顶部的标签承担，这里不重复给。
		if r.Key == "genre" {
			continue
		}
		// 只有一个选项的行没法筛，白占地方。
		if len(r.Options) <= 1 {
			continue
		}
		fr := FilterRow{Key: r.Key, Name: r.Name, Options: make([]FilterOption, 0, len(r.Options))}
		if r.Key == "sort" {
			fr.Name = "排序"
		}
		for _, o := range r.Options {
			fr.Options = append(fr.Options, FilterOption{Name: o.Name, Value: o.Value})
		}
		out = append(out, fr)
	}

	c.mu.Lock()
	c.filters[genre] = filterCache{rows: out, at: time.Now()}
	c.mu.Unlock()
	return out, nil
}

// FilterList 按筛选条件取一页短剧。sel 是 key -> 值（单选一个）。
// cursor 只能续接同一组选择。
func (c *Client) FilterList(ctx context.Context, genre string, sel map[string]string, cursor string) ([]Item, string, bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	selections := make(map[string][]string, len(sel)+1)
	for k, v := range sel {
		if strings.TrimSpace(v) == "" {
			continue
		}
		selections[k] = []string{v}
	}
	if genre != "" {
		selections["genre"] = []string{genre}
	}

	page, err := c.sdk.ShortFilter(ctx, sdk.ShortFilterQuery{Selections: selections, Cursor: cursor})
	if err != nil {
		return nil, "", false, err
	}
	out := make([]Item, 0, len(page.Items))
	for _, s := range page.Items {
		if s.ID == "" {
			continue
		}
		it := c.itemOf(s)
		// 筛选结果里没有 content_type 字段，体裁只能按请求来源补。
		it.Kind = kindOfGenre(genre)
		out = append(out, it)
	}
	return out, page.Cursor, page.HasMore, nil
}

func kindOfGenre(genre string) string {
	switch genre {
	case "short_play":
		return "真人剧"
	case "comic_series":
		return "漫剧"
	case "ai_series":
		return "AI剧"
	}
	return ""
}
