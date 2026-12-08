package model

import "time"

// Comment 是一条剧评或单集评论。游客态下服务端不返回登录账号的身份，
// 用户名字段可能为空。
type Comment struct {
	ID        string    `json:"id"`
	Text      string    `json:"text"`
	UserName  string    `json:"user_name,omitempty"`
	Avatar    string    `json:"avatar,omitempty"`
	Images    []string  `json:"images,omitempty"`
	Likes     int64     `json:"likes,omitempty"`
	Replies   int64     `json:"replies,omitempty"`
	CreatedAt time.Time `json:"created_at,omitempty"`

	// 以下是剧评特有的字段，单集评论通常为空。
	// Score 是打分（0-10），ScoreNote 是随打分展示的一句说明，
	// 例如「观看2小时后点评」。
	Score     int    `json:"score,omitempty"`
	ScoreNote string `json:"score_note,omitempty"`
	// IsVip / IsAuthor / IsOfficial 是发言者身份标记。
	IsVip      bool `json:"is_vip,omitempty"`
	IsAuthor   bool `json:"is_author,omitempty"`
	IsOfficial bool `json:"is_official,omitempty"`
	// PV 是这条剧评被看到的次数，上游只有剧评给这个数。
	PV int64 `json:"pv,omitempty"`
}

// CommentPage 是一页评论。
type CommentPage struct {
	Items   []Comment `json:"items"`
	Total   int64     `json:"total,omitempty"`
	Cursor  string    `json:"cursor,omitempty"`
	HasMore bool      `json:"has_more"`
}
