package main

import (
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime/debug"
	"strings"
	"syscall"
	"time"

	webview2 "github.com/jchv/go-webview2"

	"hongguo-pc/internal/account"
	"hongguo-pc/internal/hg"
	"hongguo-pc/internal/media"
	"hongguo-pc/internal/native"
	"hongguo-pc/internal/server"
	"hongguo-pc/internal/store"
	"hongguo-pc/internal/update"
	"hongguo-pc/internal/web"
)

const version = "1.1.2"

func main() {
	route := ""
	debug := false
	waitOld := false
	updateURL := ""
	for _, a := range os.Args[1:] {
		switch {
		case a == "-debug" || a == "--debug":
			debug = true
			continue
		case a == "-wait":
			// 重启时新进程先等一下，等老进程把 WebView2 的用户数据目录和
			// 窗口类彻底释放，否则新建控制器会直接失败。
			waitOld = true
			continue
		case strings.HasPrefix(a, "-update-url="):
			// 换更新清单地址：调试自建清单，或者 GitHub 被墙时走镜像。
			updateURL = strings.TrimSpace(strings.TrimPrefix(a, "-update-url="))
			continue
		}
		if !strings.HasPrefix(a, "-") && route == "" {
			route = strings.TrimLeft(a, "/#")
		}
	}
	if waitOld {
		time.Sleep(2500 * time.Millisecond)
	}

	cfgDir, err := os.UserConfigDir()
	if err != nil || cfgDir == "" {
		cfgDir = "."
	}
	cacheRoot, err := os.UserCacheDir()
	if err != nil || cacheRoot == "" {
		cacheRoot = cfgDir
	}
	dataDir := filepath.Join(cfgDir, "HongguoTheatre")
	cacheDir := filepath.Join(cacheRoot, "HongguoTheatre")
	for _, d := range []string{dataDir, cacheDir, filepath.Join(cacheDir, "media"), filepath.Join(cacheDir, "covers")} {
		os.MkdirAll(d, 0o755)
	}

	// GUI 模式没有控制台，stderr 是丢掉的。日志同时落一份到 dataDir/app.log，
	// 只有这样才能事后知道「卡住」那一次到底发生了什么。超过 2MB 就从头写。
	// 注意：只有真的挂着控制台时才往 stderr 写——被 Start-Process 之类拉起时
	// stderr 可能是一根没人读的管道，往里写会一直阻塞，整个程序卡在启动。
	logOut := io.Writer(os.Stderr)
	if !hasConsole() {
		logOut = io.Discard
	}
	logPath := filepath.Join(dataDir, "app.log")
	if st, err := os.Stat(logPath); err == nil && st.Size() > 2<<20 {
		os.Remove(logPath)
	}
	if f, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644); err == nil {
		logOut = io.MultiWriter(logOut, f)
	}
	logger := log.New(logOut, "[hongguo] ", log.LstdFlags)
	logger.Println("启动", version, "debug =", debug, "port =", "随机")

	hgClient, err := hg.New(filepath.Join(dataDir, "anonymous.json"))
	if err != nil {
		fatalBox("初始化红果客户端失败：" + err.Error())
		return
	}
	st, err := store.Open(filepath.Join(dataDir, "library.json"))
	if err != nil {
		fatalBox("读取本地数据失败：" + err.Error())
		return
	}
	mm := media.New(filepath.Join(cacheDir, "media"), hgClient, int64(st.Settings().CacheMB)<<20)
	listCache := store.OpenListCache(filepath.Join(dataDir, "lists.json"))
	// 账号登录态：登录后追剧与观看历史双向同步到红果云端。
	accMgr := account.NewManager(filepath.Join(dataDir, "anonymous.json"), filepath.Join(dataDir, "account.json"))
	accMgr.Load()
	accMgr.SetLogger(func(format string, args ...any) {
		logger.Printf(format, args...)
	})
	webFS := web.FS()

	// 版本更新：清单和下载好的 exe 都放在 dataDir/update 下。
	// HG_UPDATE_URL 可以换清单地址（调试、或走自建镜像）。
	upd := update.New(filepath.Join(dataDir, "update"), version, logger)
	if u := os.Getenv("HG_UPDATE_URL"); u != "" {
		upd.SetManifestURL(u)
		logger.Println("更新清单地址改用", u)
	}
	if updateURL != "" {
		upd.SetManifestURL(updateURL)
		logger.Println("更新清单地址改用", updateURL)
	}
	// 上次更新替换留下的 .old：能删就说明老进程已经退干净了。
	update.Cleanup("")

	// 官网登录反代：独立端口，只代理 /passport/*（登录态 cookie 改写 + 二维码伪造）。
	official, err := account.NewOfficialProxy(accMgr, "https://hongguoduanju.com/")
	if err != nil {
		logger.Println("官网反代初始化失败：", err)
	}
	lnOfficial, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		logger.Println("官网反代端口失败：", err)
	} else {
		go http.Serve(lnOfficial, official)
	}
	srv := &server.Server{
		HG:    hgClient,
		Media: mm,
		Store: st,
		Acc:   accMgr,
		OfficialURL: func() string {
			if lnOfficial == nil {
				return ""
			}
			return "http://" + lnOfficial.Addr().String() + "/"
		}(),
		Web:     webFS,
		Cover:   filepath.Join(cacheDir, "covers"),
		Version: version,
		Log:     logger,
		Cache:   listCache,
		Update:  upd,
		Quit:    os.Exit,
	}
	// 重启：装完解码器要重开进程才生效（MFT 是进程启动时才枚举的）。
	srv.Restart = func() { restartSelf(route, debug, logger) }

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		fatalBox("本地服务启动失败：" + err.Error())
		return
	}
	httpSrv := &http.Server{Handler: withSlowLog(srv.Handler(), logger), ReadHeaderTimeout: 15 * time.Second}
	go func() {
		if err := httpSrv.Serve(ln); err != nil {
			logger.Println("http server:", err)
		}
	}()
	addr := fmt.Sprintf("http://127.0.0.1:%d/", ln.Addr().(*net.TCPAddr).Port)
	logger.Println("serving", addr)

	// 允许用命令行指定初始路由，例如：红果小剧场.exe play/123/456
	if route != "" {
		addr += "#/" + route
	}

	// 调试模式：开 DevTools，并把 CDP 端口开出来（127.0.0.1:9222），
	// 这样卡住的时候可以连进去看控制台、网络和 localStorage，而不是只能杀进程。
	if debug {
		os.Setenv("WEBVIEW2_ADDITIONAL_BROWSER_ARGUMENTS", "--remote-debugging-port=9222")
		logger.Println("调试模式：CDP 已开在 http://127.0.0.1:9222")
	}

	w := webview2.NewWithOptions(webview2.WebViewOptions{
		Debug:     debug,
		AutoFocus: true,
		DataPath:  filepath.Join(cacheDir, "webview"),
		WindowOptions: webview2.WindowOptions{
			Title:  "红果小剧场",
			Width:  1340,
			Height: 900,
			Center: true,
		},
	})
	if w == nil {
		// 没有 WebView2 运行时：退回默认浏览器
		openBrowser(addr)
		logger.Println("WebView2 不可用，已改用默认浏览器打开")
		select {}
	}
	defer w.Destroy()
	fullscreen := native.NewFullscreen(w.Window())
	w.Dispatch(func() { native.ApplyIcon(uintptr(w.Window())) })
	w.Bind("hgFullscreen", func(enter bool) error {
		w.Dispatch(func() { fullscreen.Set(enter) })
		return nil
	})
	w.Navigate(addr)
	w.Run()
}

func openBrowser(url string) {
	exec.Command("rundll32", "url.dll,FileProtocolHandler", url).Start()
}

// withSlowLog 记下慢请求和 handler 里的 panic。
// 「界面卡住」这类问题最需要的就是这个：能看出是哪个接口、卡了多久、有没有崩。
func withSlowLog(h http.Handler, logger *log.Logger) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		defer func() {
			if p := recover(); p != nil {
				logger.Printf("panic %s %s: %v\n%s", r.Method, r.URL.Path, p, debug.Stack())
			}
			d := time.Since(start)
			// /media 是有意长连接的流式响应，不算慢请求。
			if d > 3*time.Second && r.URL.Path != "/media" {
				logger.Printf("慢请求 %s %s 用了 %s", r.Method, r.URL.RequestURI(), d.Round(time.Millisecond))
			}
		}()
		h.ServeHTTP(w, r)
	})
}

// restartSelf 用同样的参数重新拉起自己。
// 不再走 `cmd /c start`：中文 exe 路径要经过 cmd 的代码页，遇到非中文系统
// 或奇怪的环境会静默失败（表现为点重启后什么都没有）。这里直接 CreateProcess，
// 新进程带 -wait，先睡 2.5 秒等老进程把 WebView2 用户数据目录释放掉。
func restartSelf(route string, debug bool, logger *log.Logger) {
	exe, err := os.Executable()
	if err != nil {
		logger.Println("重启失败:", err)
		return
	}
	args := []string{}
	if debug {
		args = append(args, "-debug")
	}
	if route != "" {
		args = append(args, route)
	}
	args = append(args, "-wait")
	cmd := exec.Command(exe, args...)
	// DETACHED_PROCESS：不继承我们这个即将退出的进程的句柄与任务。
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: 0x00000008}
	if err := cmd.Start(); err != nil {
		logger.Println("重启失败:", err)
		return
	}
	logger.Println("正在重启")
	os.Exit(0)
}

// hasConsole 判断当前进程有没有真的挂着控制台。
// windowsgui 程序通常没有；被 Start-Process 拉起时 stderr 可能是一根没人读的
// 管道，此时往 stderr 写会一直阻塞，所以必须先问清楚。
func hasConsole() bool {
	k := syscall.NewLazyDLL("kernel32.dll").NewProc("GetConsoleWindow")
	h, _, _ := k.Call()
	return h != 0
}

func fatalBox(msg string) {
	openBrowser("data:text/html," + urlEncode("<meta charset=utf-8><h2 style='font-family:sans-serif'>"+msg+"</h2>"))
}

func urlEncode(s string) string {
	out := make([]byte, 0, len(s)*3)
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == ' ' && false {
			out = append(out, c)
		} else {
			out = append(out, '%', "0123456789ABCDEF"[c>>4], "0123456789ABCDEF"[c&15])
		}
	}
	return string(out)
}
