package server

import (
	"context"
	"encoding/json"
	"net/http"
	"os/exec"
	"time"

	"hongguo-pc/internal/update"
)

// 版本更新相关的接口。
//
// 分工是这样的：
//   - GET  /api/update          只读内存快照，不联网，前端轮询进度用它
//   - POST /api/update/check    查清单（force=true 忽略节流）
//   - POST /api/update/download 开始下载（异步，进度靠 GET 轮询）
//   - POST /api/update/apply    替换 exe 并重启（成功的话这个进程就没了）
//   - POST /api/update/page     打开 GitHub 发布页，自动更新失败时手动下

func (s *Server) handleUpdateState(w http.ResponseWriter, r *http.Request) {
	if s.Update == nil {
		writeJSON(w, 200, map[string]any{"available": false, "current": s.Version})
		return
	}
	writeJSON(w, 200, s.Update.State())
}

func (s *Server) handleUpdateCheck(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, 405, "method")
		return
	}
	if s.Update == nil {
		writeErr(w, 501, "这个版本还没有更新功能")
		return
	}
	var body struct {
		Force bool `json:"force"`
	}
	json.NewDecoder(r.Body).Decode(&body)
	// 查清单本身 8 秒超时；这里给宽一点，前端 20 秒的请求上限也够用。
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	writeJSON(w, 200, s.Update.Check(ctx, body.Force))
}

func (s *Server) handleUpdateDownload(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, 405, "method")
		return
	}
	if s.Update == nil {
		writeErr(w, 501, "这个版本还没有更新功能")
		return
	}
	writeJSON(w, 200, s.Update.StartDownload())
}

// handleUpdateApply 先把 ok 发出去再动手：替换成功会 os.Exit，
// 回包还没写完就被切断的话前端会以为失败。
func (s *Server) handleUpdateApply(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, 405, "method")
		return
	}
	if s.Update == nil {
		writeErr(w, 501, "这个版本还没有更新功能")
		return
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
	if f, ok := w.(http.Flusher); ok {
		f.Flush()
	}
	go func() {
		time.Sleep(400 * time.Millisecond)
		if err := s.Update.Apply(""); err != nil {
			// 失败时状态里已经有 error 了，前端轮询能看到，进程继续跑。
			return
		}
		time.Sleep(500 * time.Millisecond)
		if s.Quit != nil {
			s.Quit(0)
		}
	}()
}

func (s *Server) handleUpdatePage(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, 405, "method")
		return
	}
	if err := openURL(update.PageURL); err != nil {
		writeErr(w, 500, "打开浏览器失败："+err.Error())
		return
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}

// openURL 交给 Windows 自己按协议分派（默认浏览器）。
func openURL(u string) error {
	return exec.Command("rundll32", "url.dll,FileProtocolHandler", u).Start()
}
