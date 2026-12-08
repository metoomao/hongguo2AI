package sdk

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/beilunyang/openhongguo/internal/protocol"
	"github.com/beilunyang/openhongguo/internal/protocol/sign"
	"github.com/beilunyang/openhongguo/sdk/model"
)

// CommentKind 区分剧评和单集评论。
type CommentKind int

const (
	// CommentSeries 是剧评，group_id 和 book_id 都是短剧 id。
	CommentSeries CommentKind = 1
	// CommentEpisode 是单集评论，group_id 是分集 id，book_id 是短剧 id。
	CommentEpisode CommentKind = 2
)

// ListComments 读取一页评论。服务端用 cursor 翻页，空 cursor 为第一页。
// 这是官方播放器「评论」页签读取的同一个匿名接口，不需要登录。
func (c *Client) ListComments(ctx context.Context, groupID, bookID string, kind CommentKind, cursor string) (*model.CommentPage, error) {
	return withFreshDevice(ctx, c, false, func(ctx context.Context) (*model.CommentPage, error) {
		if len(groupID) < 4 || len(groupID) > 25 {
			return nil, fmt.Errorf("invalid comment group id")
		}
		var groupType, commentSource, serverChannel, commentType int
		if kind == CommentSeries {
			groupType, commentSource, serverChannel, commentType = 1, 1, 33, 2
		} else {
			groupType, commentSource, serverChannel, commentType = 30, 4, 17, 4
		}
		if bookID == "" {
			bookID = groupID
		}
		body, err := json.Marshal(map[string]any{
			"business_param": map[string]any{
				"book_id":                           bookID,
				"comment_sort_debug":                false,
				"end_offset_time":                   0,
				"hit_interaction_data_migration_ab": false,
				"is_last_episode":                   false,
				"item_count":                        0,
				"max_item_count":                    0,
				"need_count":                        true,
				"need_danmaku_occlusion_face_data":  true,
				"outflow_comment_count":             0,
				"para_index":                        0,
				"playlet_consume_duration_ms":       0,
				"playlet_item_consume_duration_ms":  0,
				"read_item_count":                   0,
				"related_album_id":                  0,
				"req_type":                          0,
				"start_offset_time":                 0,
				"playlet_item_duration":             0,
			},
			"comment_source": commentSource,
			"comment_type":   commentType,
			"count":          20,
			"group_id":       groupID,
			"group_type":     groupType,
			"server_channel": serverChannel,
			"sort":           1,
			"cursor":         cursor,
		})
		if err != nil {
			return nil, err
		}
		p, err := c.ensureSearchGuest(ctx)
		if err != nil {
			return nil, err
		}
		path := fmt.Sprintf("/novel/commentapi/comment/list/%s/v1", groupID)
		ticket := c.clock().UnixMilli()
		rawQuery, headers := sign.SignPOST(path, protocol.DeviceQueryPairs(c.identity(p)), ticket, p.DeviceID, protocol.VersionName, body, nil)
		headers["comment-source"] = strconv.Itoa(commentSource)
		headers["server-channel"] = strconv.Itoa(serverChannel)
		raw, _, err := c.doRaw(ctx, "POST", c.apiOrigin+path+"?"+rawQuery, anonymousHeaders(c, p, ticket, headers), body)
		if err != nil {
			return nil, err
		}
		return parseCommentPage(raw)
	})
}

// flexNum 兼容服务端把计数字段写成数字或字符串两种情况。
type flexNum int64

func (n *flexNum) UnmarshalJSON(b []byte) error {
	s := strings.TrimSpace(string(b))
	if s == "null" || s == "" {
		*n = 0
		return nil
	}
	if s[0] == '"' {
		var str string
		if err := json.Unmarshal(b, &str); err != nil {
			return err
		}
		v, err := strconv.ParseInt(str, 10, 64)
		*n = flexNum(v)
		return err
	}
	var v int64
	if err := json.Unmarshal(b, &v); err != nil {
		return err
	}
	*n = flexNum(v)
	return nil
}

// commentImageURLs 把评论 content.image_data_list 里的表情图 URL 抽出来。
// 官方字段在不同版本里可能是 map 或数组，这里宽松递归，只收 http(s) 链接。
func commentImageURLs(raw json.RawMessage) []string {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return nil
	}
	out := []string{}
	seen := map[string]bool{}
	var walk func(any)
	walk = func(x any) {
		switch y := x.(type) {
		case map[string]any:
			for _, val := range y {
				walk(val)
			}
		case []any:
			for _, val := range y {
				walk(val)
			}
		case string:
			if strings.HasPrefix(y, "http://") || strings.HasPrefix(y, "https://") {
				if !seen[y] {
					seen[y] = true
					out = append(out, y)
				}
			}
		}
	}
	walk(v)
	return out
}

func parseCommentPage(raw []byte) (*model.CommentPage, error) {
	var env struct {
		Code flexNum `json:"code"`
		Data struct {
			List []struct {
				Comment *struct {
					ID     string `json:"comment_id"`
					Common struct {
						Content struct {
							Text          string          `json:"text"`
							ImageDataList json.RawMessage `json:"image_data_list"`
						} `json:"content"`
						Created  flexNum `json:"create_timestamp"`
						UserInfo struct {
							BaseInfo struct {
								UserID   string `json:"user_id"`
								UserName string `json:"user_name"`
								Avatar   string `json:"user_avatar"`
							} `json:"base_info"`
							UserTag struct {
								IsAuthor   bool `json:"is_author"`
								IsVip      bool `json:"is_vip"`
								IsOfficial bool `json:"is_official_cert"`
							} `json:"user_tag"`
						} `json:"user_info"`
					} `json:"common"`
					Expand struct {
						Score       flexNum `json:"score"`
						ScoreSuffix string  `json:"score_suffix_text"`
					} `json:"expand"`
					Stat struct {
						Diggs   flexNum `json:"digg_count"`
						Replies flexNum `json:"reply_count"`
						ShowPV  flexNum `json:"show_pv"`
					} `json:"stat"`
				} `json:"comment"`
			} `json:"data_list"`
			Info struct {
				Total   flexNum `json:"total"`
				Cursor  string  `json:"cursor"`
				HasMore bool    `json:"has_more"`
			} `json:"common_list_info"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		return nil, err
	}
	if env.Code != 0 {
		return nil, fmt.Errorf("comment code %d", int64(env.Code))
	}
	page := &model.CommentPage{
		Items:   []model.Comment{},
		Total:   int64(env.Data.Info.Total),
		Cursor:  env.Data.Info.Cursor,
		HasMore: env.Data.Info.HasMore,
	}
	for _, row := range env.Data.List {
		c := row.Comment
		if c == nil {
			continue
		}
		text := strings.TrimSpace(c.Common.Content.Text)
		images := commentImageURLs(c.Common.Content.ImageDataList)
		// 纯表情图的评论没有文字，原应用照样展示，不要丢掉。
		if text == "" && len(images) == 0 {
			continue
		}
		item := model.Comment{
			ID:         c.ID,
			Text:       text,
			UserName:   strings.TrimSpace(c.Common.UserInfo.BaseInfo.UserName),
			Avatar:     c.Common.UserInfo.BaseInfo.Avatar,
			Images:     images,
			Likes:      int64(c.Stat.Diggs),
			Replies:    int64(c.Stat.Replies),
			Score:      int(c.Expand.Score),
			ScoreNote:  strings.TrimSpace(c.Expand.ScoreSuffix),
			IsVip:      c.Common.UserInfo.UserTag.IsVip,
			IsAuthor:   c.Common.UserInfo.UserTag.IsAuthor,
			IsOfficial: c.Common.UserInfo.UserTag.IsOfficial,
			PV:         int64(c.Stat.ShowPV),
		}
		if c.Common.Created > 0 {
			item.CreatedAt = time.Unix(int64(c.Common.Created), 0)
		}
		page.Items = append(page.Items, item)
	}
	return page, nil
}
