// Package hg 封装红果短剧数据访问，把 SDK 的模型整理成前端用的小结构体。
package hg

import (
	"context"
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math/rand/v2"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/beilunyang/openhongguo/adapters"
	"github.com/beilunyang/openhongguo/sdk"
	"github.com/beilunyang/openhongguo/sdk/model"
)

// ErrResetDevice 表示连试三台机型都没能注册成功。
var ErrResetDevice = errors.New("换设备失败")

// Item 是卡片墙上的一张剧卡。
type Item struct {
	ID    string `json:"id"`
	Title string `json:"title"`
	Cover string `json:"cover"`
	Eps   int    `json:"eps"`
	Heat  string `json:"heat,omitempty"`
	Tag   string `json:"tag,omitempty"`
	Kind  string `json:"kind,omitempty"`
	Desc  string `json:"desc,omitempty"`
	// Type 为 "actor" 时这张卡是人（搜索结果里的演员条目），不是短剧。
	Type string `json:"type,omitempty"`
	// Loose 表示详情没取到（上游限流之类），只按搜索结果的标题先占位。
	Loose bool `json:"loose,omitempty"`
}

// Episode 是详情页的选集项。
type Episode struct {
	ID           string `json:"id"`
	Number       int    `json:"number"`
	Title        string `json:"title,omitempty"`
	Playable     bool   `json:"playable"`
	Duration     int    `json:"duration"`
	Vertical     bool   `json:"vertical"`
	Cover        string `json:"cover,omitempty"`
	CommentCount int64  `json:"comment_count,omitempty"`
}

// Comment 是右侧面板评论列表里的一条。
type Comment struct {
	ID      string   `json:"id"`
	Text    string   `json:"text"`
	User    string   `json:"user,omitempty"`
	Avatar  string   `json:"avatar,omitempty"`
	Images  []string `json:"images,omitempty"`
	Likes   int64    `json:"likes,omitempty"`
	Replies int64    `json:"replies,omitempty"`
	Time    string   `json:"time,omitempty"`
	// 下面是剧评才有的信息：打分、打分说明、发言者身份和曝光量。
	Score     int    `json:"score,omitempty"`
	ScoreNote string `json:"score_note,omitempty"`
	Vip       bool   `json:"vip,omitempty"`
	Author    bool   `json:"author,omitempty"`
	Official  bool   `json:"official,omitempty"`
	Views     int64  `json:"views,omitempty"`
}

// CommentPage 是一页评论，cursor 交给下一页请求。
type CommentPage struct {
	Items   []Comment `json:"items"`
	Total   int64     `json:"total,omitempty"`
	Cursor  string    `json:"cursor,omitempty"`
	HasMore bool      `json:"has_more"`
	// Kind 是这页评论的来源：series（剧评）或 episode（单集评论）。
	// 翻页时原样带回，别把两套游标混着用。
	Kind string `json:"kind,omitempty"`
}

// Detail 是详情页数据。
type Detail struct {
	Item
	HeatText  string    `json:"heat_text,omitempty"`
	PlayCount int64     `json:"play_count,omitempty"`
	Follows   int64     `json:"follows,omitempty"`
	Diggs     int64     `json:"diggs,omitempty"`
	Status    string    `json:"status,omitempty"`
	PayType   string    `json:"pay_type,omitempty"`
	Episodes  []Episode `json:"episodes"`
	// Cast 是详情页的演员/角色行，拆成一个个可点的名字。
	Cast []Cast `json:"cast,omitempty"`
	// Seasons 是同一合集里的其他季（第一季、第二季…）。只有多季剧才有值，
	// 单季剧留空，前端据此决定要不要显示"季"这一行。
	Seasons []SeasonBrief `json:"seasons,omitempty"`
	// SeasonIndex 是当前这部剧在合集里是第几季（单季剧为 0）。
	SeasonIndex int `json:"season_index,omitempty"`
}

// SeasonBrief 是合集里的一季，够详情页切换用。
type SeasonBrief struct {
	Index  int    `json:"index"`
	ID     string `json:"id"`
	Title  string `json:"title,omitempty"`
	Eps    int    `json:"eps,omitempty"`
	Status string `json:"status,omitempty"`
}

// Playback 是解密播放所需的信息。
type Playback struct {
	Streams   []model.Stream
	KeyHex    string
	Protected bool
	Duration  int
	Expires   time.Time
}

type cachedDetail struct {
	d  *Detail
	at time.Time
}

type cacheEntry struct {
	items  []Item
	cursor string
	more   bool
	at     time.Time
}

// searchState 记录一次搜索已经返回过的条目。
// 服务端跨页会重复同样的结果（游标翻页时把上一页原样再给一遍），
// 只按游标拼接就会出现整页重复，所以按查询记住已见过的条目做去重。
// 自己的字段由 mu 保护：不同游标的翻页请求现在可以并行，共用同一份 seen。
type searchState struct {
	mu   sync.Mutex
	seen map[string]struct{}
	next string
	at   time.Time
}

// listResult 是「一页列表」的返回值打包，供 flight 用（它只能返回两个值）。
type listResult struct {
	items []Item
	next  string
	more  bool
}

// Client 是带缓存的 SDK 门面。
//
// 锁的边界：mu 只保护下面那几个 map，任何网络请求都不许在持锁状态下做。
// 之前是 defer c.mu.Unlock() 把整个方法包住，于是一次搜索（最多翻四页、
// 再补十几条详情）会把播放解析、剧评、弹幕全部堵在后面。
type Client struct {
	mu     sync.Mutex
	sdk    *sdk.Client
	// profilePath 是匿名设备档案的位置。换设备时要先把这份档案丢掉，
	// 否则新机型不生效（档案里存着注册时那台手机）。
	profilePath string
	// deviceName 是当前设备机型，设置页换完设备拿它做反馈。
	deviceName string
	home     map[string]*cacheEntry
	det      map[string]*cachedDetail
	pbs      map[string]*Playback
	searches map[string]*searchState
	filters  map[string]filterCache

	homeFlight   flight[listResult]
	searchFlight flight[listResult]
	detFlight    flight[*Detail]
	pbFlight     flight[*Playback]
	cmtFlight    flight[*CommentPage]
	dmFlight     flight[*model.DanmakuPage]
}

// phone 是一台"看起来真实"的手机：机型代号、系统版本、构建号、分辨率、
// 屏幕密度和分发渠道必须互相对得上，不能拼凑。
type phone struct {
	name string
	d    model.Device
}

// devicePool 是换设备时轮换的机型，全是小米应用商店渠道的 Xiaomi / Redmi。
// 只换 id 不换机型的话，服务端看到的仍是"同一部手机换了个身份证号"，
// 真被按机型做限制时救不回来。
var devicePool = []phone{
	{"Xiaomi 14", model.Device{Brand: "Xiaomi", Model: "23127PN0CC", OSVersion: "14", OSAPI: 34, Build: "UKQ1.230804.001", Resolution: "1200*2670", DPI: 460, Channel: "xiaomi_8662_64"}},
	{"Xiaomi 14 Pro", model.Device{Brand: "Xiaomi", Model: "23116PN5BC", OSVersion: "14", OSAPI: 34, Build: "UKQ1.230804.001", Resolution: "1440*3200", DPI: 522, Channel: "xiaomi_8662_64"}},
	{"Xiaomi 14 Ultra", model.Device{Brand: "Xiaomi", Model: "2405CPX3DC", OSVersion: "14", OSAPI: 34, Build: "UKQ1.240225.001", Resolution: "1440*3200", DPI: 522, Channel: "xiaomi_8662_64"}},
	{"Redmi K70", model.Device{Brand: "Redmi", Model: "23113RKC6C", OSVersion: "14", OSAPI: 34, Build: "UKQ1.231003.002", Resolution: "1220*2712", DPI: 526, Channel: "xiaomi_8662_64"}},
	{"Redmi K70 Pro", model.Device{Brand: "Redmi", Model: "23117RK66C", OSVersion: "14", OSAPI: 34, Build: "UKQ1.231003.002", Resolution: "1440*3200", DPI: 526, Channel: "xiaomi_8662_64"}},
	{"Xiaomi 13", model.Device{Brand: "Xiaomi", Model: "2211133C", OSVersion: "13", OSAPI: 33, Build: "TKQ1.221114.001", Resolution: "1080*2400", DPI: 414, Channel: "xiaomi_8662_64"}},
	{"Redmi Note 12 Turbo", model.Device{Brand: "Redmi", Model: "23049RAD8C", OSVersion: "13", OSAPI: 33, Build: "TKQ1.221114.001", Resolution: "1080*2400", DPI: 402, Channel: "xiaomi_8662_64"}},
}

// pickPhone 随机挑一台机型。首次安装和每次换设备都用它注册，
// 每台机器的匿名档案就长得不一样了。
func pickPhone() phone {
	return devicePool[rand.IntN(len(devicePool))]
}

func New(profilePath string) (*Client, error) {
	p := pickPhone()
	c, err := adapters.NewClient(profilePath, sdk.Options{RetryAttempts: 3, Device: p.d})
	if err != nil {
		return nil, err
	}
	// 已有档案里存着当初注册用的机型，那才是服务端认的那部手机；
	// Options.Device 只对没注册过的新档案生效。
	name := p.name
	if d, ok := savedDevice(profilePath); ok {
		name = deviceNameOf(d)
	}
	return &Client{
		sdk:         c,
		profilePath: profilePath,
		deviceName:  name,
		home:        map[string]*cacheEntry{},
		det:         map[string]*cachedDetail{},
		pbs:         map[string]*Playback{},
		searches:    map[string]*searchState{},
		filters:     map[string]filterCache{},
	}, nil
}

// savedDevice 读已有档案里记录的机型。档案格式由 SDK 定义（DeviceProfile），
// 这里只取 device 字段，读不到就当没有。
func savedDevice(profilePath string) (model.Device, bool) {
	b, err := os.ReadFile(profilePath)
	if err != nil || len(b) == 0 {
		return model.Device{}, false
	}
	var p struct {
		Device *model.Device `json:"device"`
	}
	if json.Unmarshal(b, &p) != nil || p.Device == nil || p.Device.Model == "" {
		return model.Device{}, false
	}
	return *p.Device, true
}

// deviceNameOf 把机型翻译成设置页显示的名字；池子里没有的（老版本注册的）
// 就退回"品牌 + 机型代号"，至少能看出换没换。
func deviceNameOf(d model.Device) string {
	for _, p := range devicePool {
		if p.d.Model == d.Model {
			return p.name
		}
	}
	if d.Brand != "" && d.Model != "" {
		return d.Brand + " " + d.Model
	}
	return "未知机型"
}

func kindOf(ct model.ContentType) string {
	switch ct {
	case model.ContentShortSeries:
		return "真人剧"
	case model.ContentMotionComic:
		return "漫剧"
	case model.ContentMovie:
		return "电影"
	case model.ContentTelePlay:
		return "电视剧"
	case model.ContentShortPlay:
		return "短剧"
	case model.ContentAlbum:
		return "合集"
	}
	return ""
}

// CoverPath 把签名封面地址变成站内代理地址（HEIC 在浏览器里放不出来）。
// hash 取图片 id 部分，便于长期缓存。
func CoverPath(raw string) string {
	if raw == "" {
		return ""
	}
	h := coverHash(raw)
	return "/cover?k=" + h + "&u=" + urlEscape(raw)
}

func coverHash(raw string) string {
	base := raw
	if i := strings.Index(base, "?"); i >= 0 {
		base = base[:i]
	}
	if i := strings.Index(base, "~"); i >= 0 {
		base = base[:i]
	}
	sum := md5.Sum([]byte(base))
	return hex.EncodeToString(sum[:8])
}

func (c *Client) itemOf(s model.SeriesSummary) Item {
	return Item{
		ID:    s.ID,
		Title: stripTags(s.Title),
		Cover: CoverPath(s.CoverURL),
		Eps:   s.EpisodeCount,
		Desc:  strings.TrimSpace(s.Description),
	}
}

// stripTags 去掉标题里的富文本标签（搜索结果里会带 <b> 等）。
func stripTags(s string) string {
	if !strings.ContainsAny(s, "<>") {
		return strings.TrimSpace(s)
	}
	var b strings.Builder
	inTag := false
	for _, r := range s {
		switch {
		case r == '<':
			inTag = true
		case r == '>':
			inTag = false
		case !inTag:
			b.WriteRune(r)
		}
	}
	return strings.TrimSpace(b.String())
}

func (c *Client) itemOfHot(h model.HotItem) Item {
	return Item{
		ID:    h.SeriesID,
		Title: h.Title,
		Cover: CoverPath(h.CoverURL),
		Eps:   h.EpisodeCount,
		Heat:  h.Heat,
		Tag:   h.Tag,
		Kind:  kindOf(h.ContentType),
	}
}

// Home 返回首页某一栏的内容。tab: recommend / hit / rank
func (c *Client) Home(ctx context.Context, tab, cursor string) ([]Item, string, bool, error) {
	if cursor == "" {
		c.mu.Lock()
		if e, ok := c.home[tab]; ok && time.Since(e.at) < 10*time.Minute {
			items, next, more := e.items, e.cursor, e.more
			c.mu.Unlock()
			return items, next, more, nil
		}
		c.mu.Unlock()
	}
	res, err := c.homeFlight.Do(tab+"\x00"+cursor, func() (listResult, error) {
		return c.fetchHome(ctx, tab, cursor)
	})
	if err != nil {
		return nil, "", false, err
	}
	return res.items, res.next, res.more, nil
}

// fetchHome 真正去上游取一页，全程不持锁：首页在转圈时，播放页照样能解析地址。
func (c *Client) fetchHome(ctx context.Context, tab, cursor string) (listResult, error) {
	var items []Item
	var next string
	var more bool
	switch tab {
	case "hit":
		hot, err := c.sdk.HotSearch(ctx)
		if err != nil {
			return listResult{}, err
		}
		for _, g := range hot.Guesses {
			items = append(items, c.itemOfHot(g))
		}
		// 附带热搜榜，避免多一次请求
		if len(hot.Boards) > 0 {
			for _, b := range hot.Boards {
				if len(b.Items) == 0 {
					continue
				}
				for _, it := range b.Items {
					items = append(items, c.itemOfHot(it))
				}
				break
			}
		}
	case "rank":
		hot, err := c.sdk.HotSearch(ctx)
		if err != nil {
			return listResult{}, err
		}
		for _, b := range hot.Boards {
			if len(b.Items) > 0 {
				for _, it := range b.Items {
					items = append(items, c.itemOfHot(it))
				}
			}
		}
	default:
		page, err := c.sdk.Discover(ctx, sdk.DiscoverOptions{Cursor: cursor})
		if err != nil {
			return listResult{}, err
		}
		for _, s := range page.Items {
			items = append(items, c.itemOf(s))
		}
		next, more = page.Cursor, page.HasMore
	}
	dedup := map[string]bool{}
	out := items[:0]
	for _, it := range items {
		if it.ID == "" || dedup[it.ID] {
			continue
		}
		dedup[it.ID] = true
		out = append(out, it)
	}
	if cursor == "" {
		c.mu.Lock()
		c.home[tab] = &cacheEntry{items: out, cursor: next, more: more, at: time.Now()}
		c.mu.Unlock()
	}
	return listResult{items: out, next: next, more: more}, nil
}

// Search 搜索短剧，filter 为真人剧/漫剧/AI剧/影视剧。
// 关键词为空时不搜索，直接给推荐流，找剧页一进来就有东西看。
// 服务端跨页会重复给同样的条目，这里按查询去重，只把没见过的行交给前端。
func (c *Client) Search(ctx context.Context, q, filter, cursor string) ([]Item, string, bool, error) {
	if strings.TrimSpace(q) == "" {
		res, err := c.searchFlight.Do("browse\x00"+filter+"\x00"+cursor, func() (listResult, error) {
			return c.browse(ctx, filter, cursor)
		})
		if err != nil {
			return nil, "", false, err
		}
		return res.items, res.next, res.more, nil
	}
	key := filter + "\x00" + q
	st := c.searchState(key)
	// key 里刻意不带游标：同一次搜索的翻页必须按顺序执行，否则后一页会
	// 抢先标记 seen，把前一页的条目全判成重复。不同查询之间才并行。
	res, err := c.searchFlight.Do(key, func() (listResult, error) {
		return c.fetchSearch(ctx, q, filter, cursor, st)
	})
	if err != nil {
		return nil, "", false, err
	}
	return res.items, res.next, res.more, nil
}

// searchState 取出（或新建）一次搜索的去重状态，顺带清掉久不用的。
func (c *Client) searchState(key string) *searchState {
	c.mu.Lock()
	defer c.mu.Unlock()
	if st, ok := c.searches[key]; ok {
		return st
	}
	st := &searchState{seen: map[string]struct{}{}}
	c.searches[key] = st
	if len(c.searches) > 8 {
		for k, v := range c.searches {
			if k == key {
				continue
			}
			v.mu.Lock()
			stale := time.Since(v.at) > 10*time.Minute
			v.mu.Unlock()
			if stale {
				delete(c.searches, k)
			}
		}
	}
	return st
}

// fetchSearch 翻页 + 去重 + 补详情，一次调用可能发三十来个上游请求，
// 所以必须完全在锁外跑。seen 只按查询加锁，不同游标可以并行翻页。
func (c *Client) fetchSearch(ctx context.Context, q, filter, cursor string, st *searchState) (listResult, error) {
	opts := sdk.SearchOptions{PageSize: 24}
	switch filter {
	case "real":
		opts.Filters = []string{sdk.SearchFilterShortPlay}
	case "comic":
		opts.Filters = []string{sdk.SearchFilterComic}
	case "ai":
		opts.Filters = []string{sdk.SearchFilterAIComic}
	case "film":
		opts.Filters = []string{sdk.SearchFilterFilm}
	}
	// 游标后的某一页可能全是见过的行，往后多翻几页直到有新内容。
	var picked []model.SeriesSummary
	next := cursor
	more := false
	for attempt := 0; attempt < 4; attempt++ {
		opts.Cursor = next
		page, err := c.sdk.Search(ctx, q, opts)
		if err != nil {
			if len(picked) > 0 {
				break
			}
			return listResult{}, err
		}
		more = page.HasMore && page.Cursor != ""
		next = page.Cursor
		for _, s := range page.Items {
			st.mu.Lock()
			_, dup := st.seen[s.ID]
			if !dup {
				st.seen[s.ID] = struct{}{}
			}
			st.mu.Unlock()
			if dup {
				continue
			}
			picked = append(picked, s)
		}
		if len(picked) > 0 || !more {
			break
		}
	}
	st.mu.Lock()
	st.next = next
	st.at = time.Now()
	if len(st.seen) > 5000 {
		st.seen = map[string]struct{}{}
	}
	st.mu.Unlock()

	var items []Item
	for _, s := range picked {
		items = append(items, c.itemOf(s))
	}
	// 搜索页的条目常常不带封面，批量补一次详情（同时补上类型与热度）。
	if len(items) > 0 {
		ids := make([]string, 0, len(items))
		for _, it := range items {
			ids = append(ids, it.ID)
		}
		byID := make(map[string]model.Series, len(items))
		if details, derr := c.sdk.GetSeriesBatch(ctx, ids); derr == nil {
			for _, d := range details {
				if d.Series != nil {
					byID[d.Series.ID] = *d.Series
				}
			}
		}
		// 批量接口只要碰到一个陌生 id 就可能整批报错，这时逐条补，能补几个是几个。
		if len(byID) == 0 {
			for i, id := range ids {
				if i >= 16 {
					break
				}
				s, err := c.sdk.GetSeries(ctx, id)
				if err == nil && s != nil {
					byID[id] = *s
				}
			}
		}
		for i := range items {
			if s, ok := byID[items[i].ID]; ok {
				fill(&items[i], s, 0)
			} else {
				// 详情没查到（多半是上游限流），先按搜索结果里的标题留着，
				// 前端用首字做占位封面，总比整页空白好。
				items[i].Loose = true
			}
		}
		// 详情接口确认过、却既没有封面也没有集数，基本就是下架剧，别让它出现在列表里。
		// 但搜索结果里会混进演员条目（id 其实是 user_id），这类条目同样没有封面和集数，
		// 详情接口还可能因为整批报错而查不到。所以只要缺封面缺集数就先用主页接口确认；
		// 确认是真人就变成"人"卡，点了能进演员页，否则按下架剧剔除。
		person := map[string]*model.Person{}
		budget := 12
		for i := range items {
			if budget <= 0 {
				break
			}
			it := &items[i]
			if it.Cover != "" || it.Eps != 0 {
				continue
			}
			if _, ok := person[it.ID]; ok {
				continue
			}
			budget--
			if p, perr := c.sdk.Person(ctx, it.ID); perr == nil && isRealPersonName(p.Name) {
				person[it.ID] = p
			}
		}
		out := items[:0]
		for _, it := range items {
			if p, ok := person[it.ID]; ok {
				it.Type = "actor"
				it.Title = p.Name
				it.Cover = CoverPath(p.AvatarURL)
				it.Kind = ""
				it.Loose = false
				out = append(out, it)
				continue
			}
			// 详情没查到（多半是上游限流）的先留占位卡，总比整页空白好；
			// 详情确认过却既没封面也没集数的，就是下架剧，丢掉。
			if it.Loose || it.Cover != "" || it.Eps != 0 {
				out = append(out, it)
			}
		}
		items = out
	}
	return listResult{items: items, next: next, more: more}, nil
}

// browse 是"没输关键词"时的默认列表：直接看书城的频道，
// 界面上的分类正好对应发现页的频道，不用先搜一遍。
func (c *Client) browse(ctx context.Context, filter, cursor string) (listResult, error) {
	channel := "推荐"
	switch filter {
	case "real":
		channel = "真人剧"
	case "comic", "ai":
		channel = "漫剧"
	case "film":
		channel = "电影"
	}
	page, err := c.sdk.Discover(ctx, sdk.DiscoverOptions{Cursor: cursor, Channel: channel})
	if err != nil {
		return listResult{}, err
	}
	items := make([]Item, 0, len(page.Items))
	seen := map[string]struct{}{}
	for _, s := range page.Items {
		if s.ID == "" {
			continue
		}
		if _, dup := seen[s.ID]; dup {
			continue
		}
		seen[s.ID] = struct{}{}
		items = append(items, c.itemOf(s))
	}
	// 发现流的条目常常不带封面（电影频道尤其明显），缺封面就批量补一次详情。
	need := false
	for _, it := range items {
		if it.Cover == "" {
			need = true
			break
		}
	}
	if need && len(items) > 0 {
		ids := make([]string, 0, len(items))
		for _, it := range items {
			ids = append(ids, it.ID)
		}
		byID := make(map[string]model.Series, len(items))
		if details, derr := c.sdk.GetSeriesBatch(ctx, ids); derr == nil {
			for _, d := range details {
				if d.Series != nil {
					byID[d.Series.ID] = *d.Series
				}
			}
		}
		if len(byID) == 0 {
			for i, id := range ids {
				if i >= 12 {
					break
				}
				if s, err := c.sdk.GetSeries(ctx, id); err == nil && s != nil {
					byID[id] = *s
				}
			}
		}
		for i := range items {
			if s, ok := byID[items[i].ID]; ok {
				fill(&items[i], s, 0)
			} else {
				items[i].Loose = true
			}
		}
	}
	return listResult{items: items, next: page.Cursor, more: page.HasMore}, nil
}

// isRealPersonName 判断主页接口返回的是真人名还是查不到时的占位名（"用户12345"）。
func isRealPersonName(name string) bool {
	name = strings.TrimSpace(name)
	if name == "" {
		return false
	}
	if strings.HasPrefix(name, "用户") {
		return false
	}
	return true
}

// fill 用详情补齐卡片字段。
func fill(it *Item, s model.Series, epCount int) {
	if it.Cover == "" && s.CoverURL != "" {
		it.Cover = CoverPath(s.CoverURL)
	}
	if it.Eps == 0 {
		it.Eps = s.EpisodeCount
	}
	if it.Eps == 0 {
		it.Eps = epCount
	}
	if it.Kind == "" {
		it.Kind = kindOf(s.ContentType)
	}
	if it.Heat == "" {
		it.Heat = heatText(s.Heat)
	}
	if it.Desc == "" {
		it.Desc = strings.TrimSpace(s.Description)
	}
}

func (c *Client) Suggest(ctx context.Context, q string) ([]string, error) {
	sug, err := c.sdk.Suggest(ctx, q)
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(sug))
	for _, s := range sug {
		if s.Text != "" {
			out = append(out, s.Text)
		}
		if len(out) >= 8 {
			break
		}
	}
	return out, nil
}

// Detail 拉取剧集详情与全部选集。列表页先给出前 30 集，详情页补全。
func (c *Client) Detail(ctx context.Context, id string) (*Detail, error) {
	c.mu.Lock()
	if d, ok := c.det[id]; ok && time.Since(d.at) < 30*time.Minute {
		c.mu.Unlock()
		return d.d, nil
	}
	c.mu.Unlock()
	return c.detFlight.Do(id, func() (*Detail, error) {
		return c.fetchDetail(ctx, id)
	})
}

// fetchDetail 取详情 + 全部选集（多季剧还要再查一次合集），全程不持锁。
func (c *Client) fetchDetail(ctx context.Context, id string) (*Detail, error) {
	series, err := c.sdk.GetSeries(ctx, id)
	if err != nil {
		return nil, err
	}
	eps, eerr := c.sdk.ListEpisodes(ctx, id, sdk.EpisodeOptions{})
	if eerr != nil {
		return nil, eerr
	}
	d := &Detail{
		Item:      c.itemOf(series.SeriesSummary),
		HeatText:  heatText(series.Heat),
		PlayCount: series.PlayCount,
		Follows:   series.FollowCount,
		Diggs:     series.DiggCount,
		Status:    series.Status.String(),
		PayType:   series.PayType.String(),
	}
	d.Kind = kindOf(series.ContentType)
	d.Cast = castsFromRows(series.Rows)
	if d.Eps == 0 {
		d.Eps = len(eps.Items)
	}
	for _, e := range eps.Items {
		d.Episodes = append(d.Episodes, Episode{
			ID:           e.ID,
			Number:       e.Number,
			Title:        e.Title,
			Playable:     e.Playable,
			Duration:     int(e.Duration.Seconds()),
			Vertical:     e.Vertical,
			Cover:        CoverPath(e.CoverURL),
			CommentCount: e.CommentCount,
		})
	}
	// 多季剧（第一季/第二季…）按合集补一份季列表：只在真的有 2 季以上时带上，
	// 单季剧、查不到合集的都留空，详情页对应地不显示"季"这一行。
	if series.IsMultiSeason {
		album, aerr := c.sdk.Seasons(ctx, id)
		if aerr == nil && album != nil && len(album.Seasons) > 1 {
			for _, s := range album.Seasons {
				if s.SeriesID == "" {
					continue
				}
				d.Seasons = append(d.Seasons, SeasonBrief{
					Index:  s.Index,
					ID:     s.SeriesID,
					Title:  s.Title,
					Eps:    s.EpisodeCount,
					Status: s.Status.String(),
				})
			}
			if len(d.Seasons) > 1 {
				d.SeasonIndex = series.SeasonIndex
				if d.SeasonIndex == 0 {
					for _, s := range d.Seasons {
						if s.ID == id {
							d.SeasonIndex = s.Index
							break
						}
					}
				}
			} else {
				d.Seasons = nil
			}
		}
	}
	c.mu.Lock()
	c.det[id] = &cachedDetail{d: d, at: time.Now()}
	c.mu.Unlock()
	return d, nil
}

// Resolve 解析某一集的播放模型（含内容密钥）。同一集在有效期内复用。
func (c *Client) Resolve(ctx context.Context, episodeID string) (*Playback, error) {
	c.mu.Lock()
	if p, ok := c.pbs[episodeID]; ok && (p.Expires.IsZero() || time.Now().Before(p.Expires.Add(-time.Minute))) {
		c.mu.Unlock()
		return p, nil
	}
	c.mu.Unlock()

	// 解析地址要连上游 + 本地推密钥，属于播放链路上最敏感的一步：
	// 不持锁，并且同一集的并发解析合并成一次（进播放页和预取下一集常撞上）。
	return c.pbFlight.Do(episodeID, func() (*Playback, error) {
		pb, err := c.sdk.ResolvePlayback(ctx, episodeID, sdk.PlaybackOptions{})
		var keyHex string
		if pb != nil && pb.Protected {
			if k, kerr := sdk.ContentKey(pb); kerr == nil {
				keyHex = k.Hex
			}
		}
		if pb == nil || len(pb.Streams) == 0 {
			if err == nil {
				err = sdk.ErrAnonymousLimited
			}
			return nil, err
		}
		p := &Playback{
			Streams:   pb.Streams,
			KeyHex:    keyHex,
			Protected: pb.Protected,
			Duration:  pb.DurationSeconds,
		}
		if pb.ExpiresAt > 0 {
			p.Expires = time.Unix(pb.ExpiresAt, 0)
		}
		c.mu.Lock()
		c.pbs[episodeID] = p
		c.mu.Unlock()
		return p, nil
	})
}

// Comments 读取一页评论。kind 为空时看整部剧的剧评（series），
// 传 "episode" 则只看这一集。游客态的单集评论上游只回一条，
// 所以评论区默认走剧评，能翻页、字段也全。
func (c *Client) Comments(ctx context.Context, sid, eid, kind, cursor string) (*CommentPage, error) {
	// 不持锁：拉评论和解析播放地址、拉弹幕是进播放页时的三个并发请求，
	// 之前一把锁把它们排成队，播放页要等最慢的那个才齐。
	return c.cmtFlight.Do(sid+"\x00"+eid+"\x00"+kind+"\x00"+cursor, func() (*CommentPage, error) {
		return c.fetchComments(ctx, sid, eid, kind, cursor)
	})
}

func (c *Client) fetchComments(ctx context.Context, sid, eid, kind, cursor string) (*CommentPage, error) {

	episode := func() (*model.CommentPage, error) {
		return c.sdk.ListComments(ctx, eid, sid, sdk.CommentEpisode, cursor)
	}

	var p *model.CommentPage
	var err error
	switch kind {
	case "episode":
		p, err = episode()
	default:
		kind = "series"
		p, err = c.sdk.ListComments(ctx, sid, sid, sdk.CommentSeries, cursor)
		// 剧评一条都没有时，至少把单集那条游客评论捞回来。
		if err == nil && cursor == "" && len(p.Items) == 0 {
			if ep, eerr := episode(); eerr == nil && len(ep.Items) > 0 {
				p, kind = ep, "episode"
			}
		}
	}
	if err != nil {
		return nil, err
	}
	out := &CommentPage{
		Items:   []Comment{},
		Total:   p.Total,
		Cursor:  p.Cursor,
		HasMore: p.HasMore,
		Kind:    kind,
	}
	for _, x := range p.Items {
		out.Items = append(out.Items, Comment{
			ID:        x.ID,
			Text:      x.Text,
			User:      x.UserName,
			Avatar:    x.Avatar,
			Images:    x.Images,
			Likes:     x.Likes,
			Replies:   x.Replies,
			Time:      x.CreatedAt.Local().Format("01-02 15:04"),
			Score:     x.Score,
			ScoreNote: x.ScoreNote,
			Vip:       x.IsVip,
			Author:    x.IsAuthor,
			Official:  x.IsOfficial,
			Views:     x.PV,
		})
	}
	return out, nil
}

// Danmaku 读取一集的弹幕。Cursor 与 startMs 只传一个。
// 上游一页只给几条（按播放时间切片），而且偶尔下一页的游标是空的、
// 只能拿 end_ms 接着往下走。这里一次连着翻几页合成一包，前端少跑几趟。
func (c *Client) Danmaku(ctx context.Context, sid, eid, cursor string, startMs int64) (*model.DanmakuPage, error) {
	// 一次要翻最多五页上游，是数据层里最慢的调用，绝不能在持锁状态下跑。
	return c.dmFlight.Do(sid+"\x00"+eid+"\x00"+cursor+"\x00"+strconv.FormatInt(startMs, 10), func() (*model.DanmakuPage, error) {
		return c.fetchDanmaku(ctx, sid, eid, cursor, startMs)
	})
}

func (c *Client) fetchDanmaku(ctx context.Context, sid, eid, cursor string, startMs int64) (*model.DanmakuPage, error) {
	out := &model.DanmakuPage{Items: []model.Danmaku{}}
	cur, start := cursor, startMs
	for page := 0; page < 5; page++ {
		p, err := c.sdk.ListDanmaku(ctx, sid, eid, sdk.DanmakuOptions{Cursor: cur, StartMs: start})
		if err != nil {
			// 后面几页失败就先把已经拿到的给出去，弹幕少点也比整页报错强。
			if len(out.Items) > 0 {
				break
			}
			return nil, err
		}
		out.Items = append(out.Items, p.Items...)
		out.StartMS = p.StartMS
		out.EndMS = p.EndMS
		out.Total = p.Total
		out.Cursor = p.Cursor
		out.HasMore = p.HasMore
		if !p.HasMore {
			break
		}
		if p.Cursor != "" {
			cur, start = p.Cursor, 0
			continue
		}
		// 游标丢了：用这一页的结束时间当下一段起点，没往前走就停，避免死循环。
		if p.EndMS <= start || p.EndMS <= 0 {
			break
		}
		cur, start = "", p.EndMS
	}
	return out, nil
}

// ResetDevice 换一台匿名设备：丢掉旧档案、换一台新机型重新注册，
// 内存里按旧设备拉到的东西一并作废。返回新机型的名字。
//
// 机型只对"新注册"的档案生效，所以必须先把档案删掉；
// 否则服务端看到的还是老机型，等于只换了个身份证号。
func (c *Client) ResetDevice(ctx context.Context) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	var lastErr error
	for attempt := 0; attempt < 3; attempt++ {
		p := pickPhone()
		client, err := adapters.NewClient(c.profilePath, sdk.Options{RetryAttempts: 3, Device: p.d})
		if err != nil {
			lastErr = err
			continue
		}
		// 这个客户端的第一次注册就用 p 这台机型：ResetDevice 会丢掉旧档案再注册。
		if err := client.ResetDevice(ctx); err != nil {
			lastErr = err
			continue
		}
		c.sdk = client
		c.deviceName = p.name
		c.home = map[string]*cacheEntry{}
		c.det = map[string]*cachedDetail{}
		c.pbs = map[string]*Playback{}
		c.searches = map[string]*searchState{}
		c.filters = map[string]filterCache{}
		return p.name, nil
	}
	if lastErr == nil {
		lastErr = ErrResetDevice
	}
	return "", lastErr
}

// DeviceName 是当前匿名设备的机型，设置页拿它显示。
func (c *Client) DeviceName() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.deviceName
}

func heatText(h int64) string {
	if h <= 0 {
		return ""
	}
	if h >= 10000 {
		return strconv.FormatInt(h/10000, 10) + "万热度"
	}
	return strconv.FormatInt(h, 10) + "热度"
}

func urlEscape(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		ch := s[i]
		switch {
		case ch == ' ':
			b.WriteString("%20")
		case ch >= 'a' && ch <= 'z', ch >= 'A' && ch <= 'Z', ch >= '0' && ch <= '9',
			ch == '-', ch == '_', ch == '.', ch == '~':
			b.WriteByte(ch)
		default:
			b.WriteString("%")
			const hexd = "0123456789ABCDEF"
			b.WriteByte(hexd[ch>>4])
			b.WriteByte(hexd[ch&15])
		}
	}
	return b.String()
}
