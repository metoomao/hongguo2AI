package account

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"hongguo-pc/internal/hgsign"
)

const cloudHost = "https://api5-normal-sinfonlinea.fqnovel.com"

const (
	uaApp        = "com.phoenix.read/72232 (Linux; U; Android 16; zh_CN; 25053RT47C; Build/BP2A.250605.031.A3)"
	uaVideo      = "com.phoenix.read/71332 (Linux; U; Android 16; zh_CN; 25053RT47C; Build/BP2A.250605.031.A3; Cronet/TTNetVersion:04657795 2026-01-23 QuicVersion:c67e9834 2025-09-08)"
	pathInfo     = "/reading/user/info/v1/"
	pathProgress = "/reading/bookapi/read_progress/list/v1/"
	pathMulti    = "/reading/bookapi/multi-detail/v1/"
	pathShelf    = "/reading/bookapi/bookshelf/video/info/v1/"
	pathShelfUpd = "/reading/bookapi/bookshelf/video/update/v1/"
	pathUpload   = "/reading/bookapi/read_progress/upload/v1/"
)

// deviceParams 是签名用的有序设备参数，字段顺序与官方 App 一致，是签名的一部分。
type deviceParams struct {
	m map[string]string
}

func newDeviceParams(profile deviceProfile) deviceParams {
	d := profile.Device
	return deviceParams{m: map[string]string{
		"iid":                     profile.InstallID,
		"device_id":               profile.DeviceID,
		"ac":                      "wifi",
		"channel":                 d.Channel,
		"aid":                     "8662",
		"app_name":                "novelread",
		"cdid":                    profile.CDID,
		"version_code":            "72232",
		"version_name":            "7.2.2.32",
		"device_platform":         "android",
		"os":                      "android",
		"ssmix":                   "a",
		"device_type":             d.Model,
		"device_brand":            d.Brand,
		"language":                "zh",
		"os_api":                  strconv.Itoa(d.OSAPI),
		"os_version":              d.OSVersion,
		"manifest_version_code":   "72232",
		"resolution":              d.Resolution,
		"dpi":                     strconv.Itoa(d.DPI),
		"update_version_code":     "72232",
		"host_abi":                "arm64-v8a",
		"dragon_device_type":      "phone",
		"pv_player":               "72232",
		"compliance_status":       "0",
		"need_personal_recommend": "1",
		"player_so_load":          "1",
		"is_android_pad_screen":   "0",
		"openudid":                profile.OpenUDID,
	}}
}

// pairs 按签名要求的顺序摊平设备参数 + 业务参数（设备参数按 key 排序，
// 与官方 Map 串联的稳定顺序一致——签名只认这个序列）。
func (d deviceParams) pairs(extra [][2]string) [][2]string {
	out := make([][2]string, 0, len(d.m)+len(extra)+2)
	keys := make([]string, 0, len(d.m))
	for k := range d.m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		out = append(out, [2]string{k, d.m[k]})
	}
	return append(out, extra...)
}

func (d deviceParams) setVersion(withBody bool) {
	code, name := "72232", "7.2.2.32"
	if withBody {
		code, name = "73932", "7.3.9.32"
	}
	d.m["version_code"], d.m["version_name"] = code, name
	d.m["manifest_version_code"], d.m["update_version_code"], d.m["pv_player"] = code, code, code
}

// CloudClient 用登录态 cookie 访问红果云端数据（追剧、观看历史）。
type CloudClient struct {
	dev deviceParams
	hc  *http.Client
}

func NewCloudClient(profile deviceProfile) *CloudClient {
	return &CloudClient{
		dev: newDeviceParams(profile),
		// bookshelf update 官方语义是"不重试"，失败由调用方回读确认。
		hc: &http.Client{Timeout: 20 * time.Second},
	}
}

// signedCall 发一个带签名 + Cookie 的云端请求，返回 data 节点。
func (c *CloudClient) signedCall(ctx context.Context, method, path, cookie string, query [][2]string, body []byte) (json.RawMessage, error) {
	withBody := body != nil
	verName := "7.2.2.32"
	if withBody {
		verName = "7.3.9.32"
	}
	pairs := c.dev.pairs(query)
	var rawQuery string
	var headers map[string]string
	if method == http.MethodPost {
		rawQuery, headers = hgsign.SignPOST(path, pairs, time.Now().UnixMilli(), c.dev.m["device_id"], verName, body, nil)
	} else {
		rawQuery, headers = hgsign.SignGET(pairs, time.Now().UnixMilli(), c.dev.m["device_id"], verName, nil)
	}
	u := cloudHost + path
	if rawQuery != "" {
		u += "?" + rawQuery
	}
	var rd io.Reader
	if body != nil {
		rd = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, u, rd)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", uaApp)
	if withBody {
		req.Header.Set("User-Agent", uaVideo)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json; charset=utf-8")
	}
	if cookie != "" {
		req.Header.Set("Cookie", cookie)
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return nil, err
	}
	if len(raw) == 0 {
		stage := "账号"
		switch path {
		case pathInfo:
			stage = "账号资料"
		case pathProgress:
			stage = "云端历史列表"
		case pathMulti:
			stage = "云端剧集资料"
		}
		return nil, fmt.Errorf("%s接口返回空响应，可刷新重试；持续失败可尝试重新登录", stage)
	}
	var env struct {
		Code    int             `json:"code"`
		Message string          `json:"message"`
		Data    json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		return nil, fmt.Errorf("云端接口返回格式异常")
	}
	if env.Code != 0 {
		return nil, fmt.Errorf("云端接口不可用（错误码 %d），请重新登录或稍后重试", env.Code)
	}
	return env.Data, nil
}

// CloudProfile 是云端账号资料。
type CloudProfile struct {
	UserID   string
	Nickname string
}

// Profile 读云端账号资料；biz_user_id 为空说明这个号还没在红果建立资料。
func (c *CloudClient) Profile(ctx context.Context, cookie string) (*CloudProfile, error) {
	data, err := c.signedCall(ctx, http.MethodGet, pathInfo, cookie, nil, nil)
	if err != nil {
		return nil, err
	}
	var env struct {
		BizUserID string `json:"biz_user_id"`
		UserName  string `json:"user_name"`
	}
	if err := json.Unmarshal(data, &env); err != nil {
		return nil, fmt.Errorf("账号资料格式已变化")
	}
	if env.BizUserID == "" {
		return nil, ErrNotProvisioned
	}
	return &CloudProfile{UserID: env.BizUserID, Nickname: env.UserName}, nil
}

var digitRE = regexp.MustCompile(`^[0-9]{1,30}$`)

// CloudFavorite 是云端追剧列表里的一条。
type CloudFavorite struct {
	SeriesID  string
	Title     string
	CoverURL  string
	Intro     string
	Eps       int
	Tags      string
	Collected int64
}

// CloudProgress 是云端观看历史里的一条（秒）。
type CloudProgress struct {
	SeriesID     string
	SeriesTitle  string
	CoverURL     string
	EpID         string
	EpNum        int
	Pos          float64
	Dur          float64
	At           int64
	EpisodeCount int
}

func stampOf(v float64) int64 {
	ms := int64(v)
	if ms > 0 && ms < 1e10 {
		return ms * 1000
	}
	return ms
}

// Favorites 拉云端追剧列表（只读）。
func (c *CloudClient) Favorites(ctx context.Context, cookie string) ([]CloudFavorite, error) {
	data, err := c.signedCall(ctx, http.MethodGet, pathShelf, cookie, nil, nil)
	if err != nil {
		return nil, err
	}
	var env struct {
		VideoShelfInfo []json.RawMessage `json:"video_shelf_info"`
	}
	if err := json.Unmarshal(data, &env); err != nil {
		return nil, fmt.Errorf("账户收藏数据格式已变化")
	}
	out := make([]CloudFavorite, 0, len(env.VideoShelfInfo))
	for _, row := range env.VideoShelfInfo {
		var raw map[string]any
		if json.Unmarshal(row, &raw) != nil {
			continue
		}
		video, _ := raw["video_data"].(map[string]any)
		if video == nil {
			video = raw
		}
		id := pick(raw, video, "series_id", "book_id")
		title := pick(raw, video, "series_title", "title", "book_name")
		if !digitRE.MatchString(id) || title == "" {
			continue
		}
		cover := pick(raw, video, "series_cover_url", "cover", "cover_url", "thumb_url")
		count := optInt(video, "episode_cnt", "episode_count")
		tags := ""
		if schema, ok := raw["category_schema"].(string); ok && schema != "" {
			var cats []struct {
				Name string `json:"name"`
			}
			if json.Unmarshal([]byte(schema), &cats) == nil {
				var names []string
				for _, ct := range cats {
					if ct.Name != "" {
						names = append(names, ct.Name)
					}
					if len(names) >= 5 {
						break
					}
				}
				tags = strings.Join(names, " · ")
			}
		}
		if tags == "" {
			tags, _ = video["category"].(string)
		}
		out = append(out, CloudFavorite{
			SeriesID:  id,
			Title:     title,
			CoverURL:  cover,
			Intro:     pick(raw, video, "series_intro", "video_desc", "abstract"),
			Eps:       count,
			Tags:      tags,
			Collected: stampOf(float64(optInt(raw, "collect_time"))),
		})
	}
	// 按收藏时间倒序去重。
	sort.SliceStable(out, func(i, j int) bool { return out[i].Collected > out[j].Collected })
	seen := map[string]bool{}
	dedup := out[:0]
	for _, f := range out {
		if seen[f.SeriesID] {
			continue
		}
		seen[f.SeriesID] = true
		dedup = append(dedup, f)
	}
	return dedup, nil
}

// SetFavorite 增删云端追剧。add=true 收藏，false 取消。
func (c *CloudClient) SetFavorite(ctx context.Context, cookie, seriesID string, add bool) error {
	if !digitRE.MatchString(seriesID) {
		return fmt.Errorf("剧集编号无效")
	}
	entry := map[string]any{
		"book_id":                  seriesID,
		"book_type":                2,
		"modify_time":              time.Now().UnixMilli(),
		"video_shelf_operate_type": map[bool]int{true: 0, false: 1}[add],
	}
	if !add {
		entry["group_name"] = ""
	}
	body := map[string]any{
		"is_cancelled":                false,
		"update_bookshelf_video_list": []any{entry},
	}
	if add {
		body["shark_extra"] = map[string]any{
			"enter_from":         "MainFragmentActivity",
			"previous_page":      "",
			"page_list":          "MainFragmentActivity",
			"is_active_behavior": "true",
			"inactive_type":      "0",
		}
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return err
	}
	_, err = c.signedCall(ctx, http.MethodPost, pathShelfUpd, cookie, nil, raw)
	return err
}

// History 拉云端观看历史（book_types=2 是短剧），并批量补剧集资料。
func (c *CloudClient) History(ctx context.Context, cookie string) ([]CloudProgress, error) {
	data, err := c.signedCall(ctx, http.MethodGet, pathProgress, cookie,
		[][2]string{{"book_types", "2"}, {"limit", "50"}}, nil)
	if err != nil {
		return nil, err
	}
	var env struct {
		VideoData []json.RawMessage `json:"video_data"`
	}
	if err := json.Unmarshal(data, &env); err != nil || len(env.VideoData) == 0 {
		var wrap struct {
			Data struct {
				VideoData []json.RawMessage `json:"video_data"`
			} `json:"data"`
		}
		if err2 := json.Unmarshal(data, &wrap); err2 != nil || len(wrap.Data.VideoData) == 0 {
			return nil, fmt.Errorf("云端历史数据格式已变化")
		}
		env.VideoData = wrap.Data.VideoData
	}
	rows := make([]CloudProgress, 0, len(env.VideoData))
	seen := map[string]bool{}
	for _, row := range env.VideoData {
		var raw map[string]any
		if json.Unmarshal(row, &raw) != nil {
			continue
		}
		id := pick(raw, nil, "series_id", "book_id")
		episode := pick(raw, nil, "vid")
		if !digitRE.MatchString(id) || !digitRE.MatchString(episode) || seen[id] {
			continue
		}
		seen[id] = true
		rows = append(rows, CloudProgress{
			SeriesID:     id,
			EpID:         episode,
			EpNum:        maxInt(optInt(raw, "vid_index")-1, 0),
			Pos:          float64(optInt64(raw, "current_play_time")),
			Dur:          float64(optInt64(raw, "current_total_time")),
			At:           stampOf(float64(optInt64(raw, "last_watch_time"))),
			EpisodeCount: optInt(raw, "episode_count"),
		})
	}
	sort.SliceStable(rows, func(i, j int) bool { return rows[i].At > rows[j].At })

	// 批量补剧集资料：标题、封面。
	ids := make([]string, 0, len(rows))
	for _, r := range rows {
		ids = append(ids, r.SeriesID)
	}
	if len(ids) > 0 {
		details, err := c.signedCall(ctx, http.MethodGet, pathMulti, cookie,
			[][2]string{{"book_id", strings.Join(ids, ",")}, {"book_type", "2"}}, nil)
		if err == nil {
			var det []struct {
				BookID   string `json:"book_id"`
				BookName string `json:"book_name"`
				ThumbURL string `json:"thumb_url"`
			}
			if json.Unmarshal(details, &det) == nil {
				byID := map[string]int{}
				for i, d := range det {
					byID[d.BookID] = i
				}
				for i := range rows {
					if j, ok := byID[rows[i].SeriesID]; ok {
						rows[i].SeriesTitle = det[j].BookName
						rows[i].CoverURL = det[j].ThumbURL
					}
				}
			}
		}
	}
	return rows, nil
}

// UploadProgress 把一条观看进度上报云端。
func (c *CloudClient) UploadProgress(ctx context.Context, cookie string, p CloudProgress, epCount int) error {
	if !digitRE.MatchString(p.SeriesID) || !digitRE.MatchString(p.EpID) {
		return fmt.Errorf("剧集或集编号无效")
	}
	rate := "0"
	if p.Dur > 0 {
		rate = strconv.FormatFloat(clamp01(p.Pos/p.Dur), 'f', -1, 64)
	}
	entry := map[string]any{
		"book_id":                          p.SeriesID,
		"item_id":                          p.EpID,
		"vid_index":                        p.EpNum + 1,
		"current_play_time":                int64(p.Pos),
		"current_total_time":               int64(p.Dur),
		"episode_count":                    epCount,
		"read_timestamp_ms":                p.At,
		"book_type":                        2,
		"progress_rate":                    rate,
		"player_cumulative_total_duration": int64(p.Pos),
	}
	body, err := json.Marshal(map[string]any{
		"books":      []any{entry},
		"write_mode": 1,
	})
	if err != nil {
		return err
	}
	_, err = c.signedCall(ctx, http.MethodPost, pathUpload, cookie, nil, body)
	return err
}

// pick 在几层 map 里按候选键取第一个非空字符串。
// 参数交替传 map 与键名；键名省略时用 pickKeys。
func pick(args ...any) string {
	var maps []map[string]any
	var keys []string
	for _, a := range args {
		switch v := a.(type) {
		case map[string]any:
			maps = append(maps, v)
		case string:
			keys = append(keys, v)
		}
	}
	if len(keys) == 0 {
		keys = pickKeys
	}
	for _, m := range maps {
		for _, k := range keys {
			if s, ok := m[k].(string); ok && s != "" {
				return s
			}
		}
	}
	return ""
}

var pickKeys = []string{
	"series_id", "series_title", "title", "book_name",
	"series_cover_url", "cover", "cover_url", "thumb_url",
	"series_intro", "video_desc", "abstract",
}

// optInt 在几层 map 里按候选键取第一个能转成 int 的值。
func optInt(args ...any) int {
	var maps []map[string]any
	var keys []string
	for _, a := range args {
		switch v := a.(type) {
		case map[string]any:
			maps = append(maps, v)
		case string:
			keys = append(keys, v)
		}
	}
	if len(keys) == 0 {
		keys = []string{"episode_cnt", "episode_count", "vid_index"}
	}
	for _, m := range maps {
		for _, k := range keys {
			switch v := m[k].(type) {
			case float64:
				return int(v)
			case string:
				if n, err := strconv.Atoi(v); err == nil {
					return n
				}
			}
		}
	}
	return 0
}

// optInt64 在几层 map 里按候选键取第一个能转成 int64 的值。
func optInt64(args ...any) int64 {
	var maps []map[string]any
	var keys []string
	for _, a := range args {
		switch v := a.(type) {
		case map[string]any:
			maps = append(maps, v)
		case string:
			keys = append(keys, v)
		}
	}
	if len(keys) == 0 {
		keys = []string{"current_play_time", "current_total_time", "last_watch_time", "collect_time"}
	}
	for _, m := range maps {
		for _, k := range keys {
			switch v := m[k].(type) {
			case float64:
				return int64(v)
			case string:
				if n, err := strconv.ParseInt(v, 10, 64); err == nil {
					return n
				}
			}
		}
	}
	return 0
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

func clamp01(v float64) float64 {
	if v < 0 {
		return 0
	}
	if v > 1 {
		return 1
	}
	return v
}

// ErrNotProvisioned 表示会话有效但这个号还没在红果建立账号资料。
var ErrNotProvisioned = fmt.Errorf("该手机号还没有红果账号资料，请先用官方红果 App 登录一次再回来试（或改用扫码）")
