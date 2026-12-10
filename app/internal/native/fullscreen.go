// Package native 提供 WebView2 壳需要的少量 Win32 能力。
package native

import (
	"sync"
	"syscall"
	"unsafe"
)

const (
	gwlStyle       = -16
	wsCaption      = 0x00C00000
	wsThickFrame   = 0x00040000
	wsBorder       = 0x00800000
	wsDlgFrame     = 0x00400000
	swpFrameChange = 0x0020
	swpShowWindow  = 0x0040
	hwndTop        = 0
)

type point struct {
	X, Y int32
}

type rect struct {
	Left, Top, Right, Bottom int32
}

// windowPlacement 与 Win32 WINDOWPLACEMENT 内存布局一致。
type windowPlacement struct {
	Length           uint32
	Flags            uint32
	ShowCmd          uint32
	PtMinPosition    point
	PtMaxPosition    point
	RcNormalPosition rect
}

// Fullscreen 在 WebView2 窗口上切换无边框全屏。
// WebView2 自身不会响应网页的 requestFullscreen，必须由宿主窗口配合。
type Fullscreen struct {
	mu        sync.Mutex
	hwnd      uintptr
	on        bool
	style     uintptr
	placement windowPlacement
}

// GWL_STYLE 的 -16 用无符号形式传给 syscall，避免常量溢出。
var gwlStyleArg = uintptr(0xFFFFFFF0)

var (
	user32            = syscall.NewLazyDLL("user32.dll")
	procGetWindowLong = user32.NewProc("GetWindowLongW")
	procSetWindowLong = user32.NewProc("SetWindowLongW")
	procGetPlacement  = user32.NewProc("GetWindowPlacement")
	procSetPlacement  = user32.NewProc("SetWindowPlacement")
	procSetWindowPos  = user32.NewProc("SetWindowPos")
	procShowWindow    = user32.NewProc("ShowWindow")
	procGetMetrics    = user32.NewProc("GetSystemMetrics")
)

// NewFullscreen 用窗口句柄创建一个控制器。hwnd 来自 WebView.Window()。
func NewFullscreen(hwnd unsafe.Pointer) *Fullscreen {
	return &Fullscreen{hwnd: uintptr(hwnd)}
}

// Set 切换全屏；必须在 UI 线程调用（调用方用 WebView.Dispatch）。
func (f *Fullscreen) Set(enter bool) error {
	if f == nil || f.hwnd == 0 {
		return nil
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if enter == f.on {
		return nil
	}
	if enter {
		f.placement = windowPlacement{Length: uint32(unsafe.Sizeof(windowPlacement{}))}
		procGetPlacement.Call(f.hwnd, uintptr(unsafe.Pointer(&f.placement)))
		style, _, _ := procGetWindowLong.Call(f.hwnd, gwlStyleArg)
		f.style = style
		borderless := style &^ uintptr(wsCaption|wsThickFrame|wsBorder|wsDlgFrame)
		procSetWindowLong.Call(f.hwnd, gwlStyleArg, borderless)
		w, _, _ := procGetMetrics.Call(0) // SM_CXSCREEN
		h, _, _ := procGetMetrics.Call(1) // SM_CYSCREEN
		procSetWindowPos.Call(f.hwnd, hwndTop, 0, 0, w, h, swpFrameChange|swpShowWindow)
		procShowWindow.Call(f.hwnd, 5) // SW_SHOW
		f.on = true
		return nil
	}
	procSetWindowLong.Call(f.hwnd, gwlStyleArg, f.style)
	procSetWindowPos.Call(f.hwnd, hwndTop, 0, 0, 0, 0, swpFrameChange)
	f.placement.Length = uint32(unsafe.Sizeof(windowPlacement{}))
	procSetPlacement.Call(f.hwnd, uintptr(unsafe.Pointer(&f.placement)))
	f.on = false
	return nil
}

// IsOn 返回当前是否处于全屏。
func (f *Fullscreen) IsOn() bool {
	if f == nil {
		return false
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.on
}

// Maximize 把窗口拉满（SW_MAXIMIZE=3）。官网登录窗口用。
func Maximize(hwnd unsafe.Pointer) {
	if hwnd == nil {
		return
	}
	procShowWindow.Call(uintptr(hwnd), 3)
}
