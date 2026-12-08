package hg

import (
	"context"
	"strconv"
	"strings"

	"github.com/beilunyang/openhongguo/sdk"
	"github.com/beilunyang/openhongguo/sdk/model"
)

// Cast 是详情页演员/角色行里的一个人。
// Role 为 true 表示这行是"角色·"，为 false 表示"演员·"。
type Cast struct {
	Name string `json:"name"`
	Role bool   `json:"role,omitempty"`
}

// Actor 是演员榜上的一行。
type Actor struct {
	UserID string `json:"user_id"`
	Name   string `json:"name"`
	Avatar string `json:"avatar,omitempty"`
	// Works 是作品数，Fans 形如 "双周追剧224万人"，Score 形如 "1039万人气"。
	Works int    `json:"works,omitempty"`
	Fans  string `json:"fans,omitempty"`
	Score string `json:"score,omitempty"`
	Tags  []string `json:"tags,omitempty"`
}

// ActorProfile 是演员主页：榜单行 + 简介、粉丝、获赞。
type ActorProfile struct {
	Actor
	Desc      string `json:"desc,omitempty"`
	Followers int64  `json:"followers,omitempty"`
	Likes     int64  `json:"likes,omitempty"`
}

// Actors 加载演员榜的一页。
func (c *Client) Actors(ctx context.Context, cursor string) ([]Actor, string, bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	r, err := c.sdk.ShortRank(ctx, sdk.ShortRankQuery{Content: "ranklist_celebrity", Cursor: cursor})
	if err != nil {
		return nil, "", false, err
	}
	out := make([]Actor, 0, len(r.Items))
	for _, it := range r.Items {
		if it.UserID == "" {
			continue
		}
		a := Actor{
			UserID: it.UserID,
			Name:   it.Actor,
			Avatar: CoverPath(it.AvatarURL),
			Score:  it.Score,
		}
		for _, d := range it.Details {
			if n, ok := parseWorksCount(d); ok {
				a.Works = n
			} else if v := strings.TrimSpace(d); v != "" && a.Fans == "" {
				a.Fans = v
			}
		}
		out = append(out, a)
	}
	return out, r.Cursor, r.HasMore, nil
}

// ActorInfo 加载一位演员的主页。
func (c *Client) ActorInfo(ctx context.Context, userID string) (*ActorProfile, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	p, err := c.sdk.Person(ctx, userID)
	if err != nil {
		return nil, err
	}
	a := &ActorProfile{
		Actor: Actor{
			UserID: p.UserID,
			Name:   p.Name,
			Avatar: CoverPath(p.AvatarURL),
			Tags:   p.Tags,
		},
		Desc:      strings.TrimSpace(p.Description),
		Followers: p.Followers,
		Likes:     p.Likes,
	}
	return a, nil
}

// ActorWorks 加载一位演员参演的短剧，一次一页。
func (c *Client) ActorWorks(ctx context.Context, userID, cursor string) ([]Item, string, bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	page, err := c.sdk.PersonWorks(ctx, userID, cursor)
	if err != nil {
		return nil, "", false, err
	}
	items := make([]Item, 0, len(page.Items))
	for _, w := range page.Items {
		it := Item{
			ID:    w.SeriesID,
			Title: w.Title,
			Cover: CoverPath(w.CoverURL),
			Eps:   w.EpisodeCount,
			Heat:  heatText(w.Heat),
			Desc:  w.Description,
		}
		if len(w.Tags) > 0 {
			it.Tag = w.Tags[0]
		}
		items = append(items, it)
	}
	return items, page.Cursor, page.HasMore, nil
}

// parseWorksCount 从 "13部作品" / "13部作品 双周追剧224万人" 里取出作品数。
func parseWorksCount(s string) (int, bool) {
	cut := ""
	if i := strings.Index(s, "部作品"); i > 0 {
		cut = s[:i]
	} else if i := strings.Index(s, "部剧"); i > 0 {
		cut = s[:i]
	}
	if cut == "" {
		return 0, false
	}
	n, err := strconv.Atoi(strings.TrimSpace(cut))
	if err != nil {
		return 0, false
	}
	return n, true
}

// castsFromRows 把详情页的 "演员·A B" / "角色·A B" 行拆成一个个名字。
func castsFromRows(rows []model.InfoRow) []Cast {
	var out []Cast
	for _, r := range rows {
		text := strings.TrimSpace(r.Text)
		isActor := strings.HasPrefix(text, "演员·") || strings.HasPrefix(text, "演员:")
		isRole := !isActor && (strings.HasPrefix(text, "角色·") || strings.HasPrefix(text, "角色:"))
		if !isActor && !isRole {
			continue
		}
		body := strings.TrimLeft(text, "演员角色·:")
		for _, name := range strings.FieldsFunc(body, func(r rune) bool {
			switch r {
			case ' ', '\u3000', ',', '，', '/', '、', ';', '；':
				return true
			}
			return false
		}) {
			name = strings.TrimSpace(name)
			if name == "" || len([]rune(name)) > 12 {
				continue
			}
			out = append(out, Cast{Name: name, Role: isRole})
		}
	}
	if len(out) > 8 {
		out = out[:8]
	}
	return out
}
