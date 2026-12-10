package server

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync"

	"hongguo-pc/internal/account"
	"hongguo-pc/internal/hg"
	"hongguo-pc/internal/store"
)

// accountSessions 保存进行中的登录流程（扫码轮询 / 短信验证共用一份 cookie）。
// key 是 passport 下发的二维码 token（短信流程加 "sms:" 前缀），天然唯一。
type accountSessions struct {
	mu       sync.Mutex
	sessions map[string]*account.LoginSession
}

func (s *Server) accountRoute(mux *http.ServeMux) {
	mux.HandleFunc("/api/account/qrcode", s.handleAccountQR)
	mux.HandleFunc("/api/account/status", s.handleAccountStatus)
	mux.HandleFunc("/api/account/me", s.handleAccountMe)
	mux.HandleFunc("/api/account/logout", s.handleAccountLogout)
	mux.HandleFunc("/api/account/sync", s.handleAccountSync)
	mux.HandleFunc("/api/account/official", s.handleAccountOfficial)
}

func (s *Server) putSession(key string, sess *account.LoginSession) {
	if s.AccSessions == nil {
		s.AccSessions = &accountSessions{sessions: map[string]*account.LoginSession{}}
	}
	s.AccSessions.mu.Lock()
	s.AccSessions.sessions[key] = sess
	s.AccSessions.mu.Unlock()
}

func (s *Server) sessionOf(key string) *account.LoginSession {
	if s.AccSessions == nil {
		return nil
	}
	s.AccSessions.mu.Lock()
	defer s.AccSessions.mu.Unlock()
	return s.AccSessions.sessions[key]
}

func (s *Server) dropSession(key string) {
	if s.AccSessions == nil {
		return
	}
	s.AccSessions.mu.Lock()
	delete(s.AccSessions.sessions, key)
	s.AccSessions.mu.Unlock()
}

// handleAccountQR 发起扫码登录，返回二维码（data URL）与 token。
func (s *Server) handleAccountQR(w http.ResponseWriter, r *http.Request) {
	sess := account.NewLoginSession()
	token, img, expires, copywriting, err := sess.QR(r.Context())
	if err != nil {
		writeErr(w, 502, err.Error())
		return
	}
	s.putSession(token, sess)
	writeJSON(w, 200, map[string]any{"token": token, "qrcode": img, "expires_in": expires, "copywriting": copywriting})
}

// handleAccountStatus 轮询扫码状态。confirmed 时完成登录、拉取云端数据并合并。
func (s *Server) handleAccountStatus(w http.ResponseWriter, r *http.Request) {
	token := strings.TrimSpace(r.URL.Query().Get("token"))
	sess := s.sessionOf(token)
	if sess == nil {
		writeJSON(w, 200, map[string]any{"status": "expired"})
		return
	}
	status, err := sess.Poll(r.Context())
	if err != nil {
		writeErr(w, 502, err.Error())
		return
	}
	if status != "confirmed" {
		writeJSON(w, 200, map[string]any{"status": status})
		return
	}
	cookie, err := sess.Credentials()
	if err != nil {
		writeErr(w, 502, err.Error())
		return
	}
	info, err := account.FetchInfo(r.Context(), cookie)
	if err != nil {
		writeErr(w, 502, err.Error())
		return
	}
	if _, err := s.Acc.Login(r.Context(), cookie, info.Name, info.Avatar); err != nil {
		writeErr(w, 502, err.Error())
		return
	}
	s.dropSession(token)
	// 登录成功立刻同步一次：云端追剧与历史并进本地库。
	merged, syncErr := s.syncCloud(r.Context())
	writeJSON(w, 200, map[string]any{
		"status":   "confirmed",
		"user":     map[string]string{"name": info.Name, "avatar": info.Avatar},
		"library":  merged,
		"sync_err": errText(syncErr),
	})
}

func errText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// handleAccountMe 当前登录状态。老登录态若昵称还是占位名，顺手从云端补一次。
func (s *Server) handleAccountMe(w http.ResponseWriter, r *http.Request) {
	acc := s.Acc.Current()
	if acc == nil {
		writeJSON(w, 200, map[string]any{"logged_in": false})
		return
	}
	name, avatar := acc.Name, acc.Avatar
	if strings.HasPrefix(strings.TrimSpace(acc.Name), "用户") {
		if prof, err := s.Acc.Cloud().Profile(r.Context(), acc.Cookie); err == nil && prof.Nickname != "" {
			name = prof.Nickname
			s.Acc.Rename(name)
		}
	}
	writeJSON(w, 200, map[string]any{
		"logged_in": true,
		"name":      name,
		"avatar":    avatar,
		"user_id":   acc.UserID,
	})
}

// handleAccountLogout 退出登录：本地追剧与历史保留，只断开云端同步。
func (s *Server) handleAccountLogout(w http.ResponseWriter, r *http.Request) {
	s.Acc.Logout()
	writeJSON(w, 200, s.Store.Snapshot())
}

// handleAccountOfficial 返回官网反代地址（登录弹窗的 iframe 用）。
func (s *Server) handleAccountOfficial(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, 200, map[string]any{"url": s.OfficialURL})
}

// handleAccountSync 手动同步一次云端数据（登录后可用）。
func (s *Server) handleAccountSync(w http.ResponseWriter, r *http.Request) {
	if !s.Acc.Syncable() {
		writeErr(w, 403, "尚未登录")
		return
	}
	merged, err := s.syncCloud(r.Context())
	if err != nil {
		writeErr(w, 502, err.Error())
		return
	}
	writeJSON(w, 200, merged)
}

// syncCloud 拉云端追剧 + 历史并进本地库，返回合并后的快照。
// 云端独有的追剧补进本地；历史按时间取新。失败时返回错误，调用方决定怎么提示。
func (s *Server) syncCloud(ctx context.Context) (store.Data, error) {
	acc := s.Acc.Current()
	if acc == nil {
		return store.Data{}, fmt.Errorf("尚未登录")
	}
	cookie := acc.Cookie
	// 追剧与历史两个请求并发拉，谁失败都不挡另一个。
	type favRes struct {
		favs []account.CloudFavorite
		err  error
	}
	type hisRes struct {
		rows []account.CloudProgress
		err  error
	}
	favCh := make(chan favRes, 1)
	hisCh := make(chan hisRes, 1)
	go func() {
		favs, err := s.Acc.Cloud().Favorites(ctx, cookie)
		favCh <- favRes{favs, err}
	}()
	go func() {
		rows, err := s.Acc.Cloud().History(ctx, cookie)
		hisCh <- hisRes{rows, err}
	}()
	fav := <-favCh
	if fav.err != nil {
		return store.Data{}, fav.err
	}
	his := <-hisCh
	if his.err != nil {
		return store.Data{}, his.err
	}
	// 云端追剧补进本地（已有的不动，避免冲掉本机进度）。
	cloudIDs := map[string]bool{}
	for _, f := range fav.favs {
		cloudIDs[f.SeriesID] = true
		s.Store.Follow(store.Follow{
			SeriesID: f.SeriesID,
			Title:    f.Title,
			Cover:    hg.CoverPath(f.CoverURL),
			Eps:      f.Eps,
		})
	}
	// 本地有、云端没有的追剧推上云端——登录前追的剧也要能同步到 App。
	// 后台推，不挡登录响应：本地追剧多的时候串行推要几十秒，
	// 挡在响应里前端轮询会一直超时，看着像没反应。
	go func() {
		for _, f := range s.Store.Snapshot().Follows {
			if cloudIDs[f.SeriesID] {
				continue
			}
			if err := s.Acc.Cloud().SetFavorite(context.Background(), cookie, f.SeriesID, true); err != nil {
				if s.Log != nil {
					s.Log.Printf("本地追剧推云端失败 %s: %v", f.SeriesID, err)
				}
			}
		}
	}()
	// 云端历史并进来：同剧取时间新的。
	hist := make([]store.History, 0, len(his.rows))
	for _, r := range his.rows {
		hist = append(hist, store.History{
			SeriesID: r.SeriesID,
			Title:    r.SeriesTitle,
			Cover:    hg.CoverPath(r.CoverURL),
			EpID:     r.EpID,
			EpNum:    r.EpNum,
			Pos:      r.Pos,
			Dur:      r.Dur,
			At:       r.At,
		})
	}
	s.Store.MergeHistory(hist)
	return s.Store.Snapshot(), nil
}
