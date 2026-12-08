package server

import (
	"context"
	"net/http"
	"time"

	"hongguo-pc/internal/native"
)

// 解码相关的几个接口：查系统有没有 HEVC 解码器、装/修、开商店安装页、重启。
//
// 红果的视频是 HEVC，Windows 上只能靠 Media Foundation 的 HEVC 解码器。
// 缺它的时候最难受的表现不是报错，而是"有声音、画面全黑"，用户根本不知道
// 发生了什么。所以启动就查一次；缺了要么去商店装，要么用程序目录里的离线包侧载。

// handleDecoder 返回当前解码能力快照。
func (s *Server) handleDecoder(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
	defer cancel()
	writeJSON(w, 200, native.CheckHEVC(ctx))
}

// handleDecoderInstall 侧载程序目录（或缓存）里的离线 appx。
// 同步等安装结束：Add-AppxPackage 通常十几秒，前端转个圈就行，比异步轮询简单。
func (s *Server) handleDecoderInstall(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, 405, "method")
		return
	}
	// 安装可能因为在别的窗口里装了东西而变慢，给足时间。
	ctx, cancel := context.WithTimeout(r.Context(), native.InstallTimeout)
	defer cancel()

	// 本地没有包、但配了下载地址时，先拉一份到缓存。
	if st := native.CheckHEVC(ctx); !st.CanInstall {
		if p, err := native.DownloadInstaller(ctx); err == nil && p != "" {
			// 下载完成后 locateInstaller 会自动命中缓存目录。
			if s.Log != nil {
				s.Log.Printf("已下载 HEVC 离线包: %s", p)
			}
		}
	}

	res := native.InstallHEVC(ctx)
	if s.Log != nil {
		s.Log.Printf("HEVC 安装: ok=%v code=%s msg=%s", res.OK, res.Code, res.Message)
	}
	writeJSON(w, 200, res)
}

// handleDecoderRepair 对已装但状态不对的包原地重新注册。
// 对应"付费版装了却没画面"这一类：包在，注册坏了。
func (s *Server) handleDecoderRepair(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, 405, "method")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), native.InstallTimeout)
	defer cancel()
	res := native.RepairHEVC(ctx)
	if s.Log != nil {
		s.Log.Printf("HEVC 修复: ok=%v code=%s msg=%s", res.OK, res.Code, res.Message)
	}
	writeJSON(w, 200, res)
}

// handleDecoderReveal 在资源管理器里选中离线安装包（没有就打开程序目录）。
func (s *Server) handleDecoderReveal(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, 405, "method")
		return
	}
	if err := native.RevealInstaller(); err != nil {
		writeErr(w, 500, "打开目录失败："+err.Error())
		return
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}

// handleDecoderStore 打开商店里「来自设备制造商的 HEVC 视频扩展」页面。
// web=1 走网页版：精简版系统没有 Store 应用时，深链会打不开。
func (s *Server) handleDecoderStore(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, 405, "method")
		return
	}
	open := native.OpenHEVCStore
	if r.URL.Query().Get("web") == "1" {
		open = native.OpenHEVCStoreWeb
	}
	if err := open(); err != nil {
		writeErr(w, 500, "打开商店失败："+err.Error())
		return
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}

// handleRestart 重启整个程序。装完解码器只有重开进程才生效（MFT 是启动时才枚举的）。
// 先把响应发出去再重启，否则前端拿不到 ok 就被断开了。
func (s *Server) handleRestart(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, 405, "method")
		return
	}
	if s.Restart == nil {
		writeErr(w, 501, "这个环境不支持自动重启")
		return
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
	if f, ok := w.(http.Flusher); ok {
		f.Flush()
	}
	go func() {
		time.Sleep(300 * time.Millisecond)
		s.Restart()
	}()
}
