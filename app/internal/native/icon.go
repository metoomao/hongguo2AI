package native

import (
	"os"
	"syscall"
	"unsafe"
)

// WM_SETICON：让标题栏 / Alt-Tab / 任务栏缩略图都用上 exe 里嵌的红苹果图标。
// go-webview2 注册窗口类时用的是系统默认图标，所以要把资源里的图标显式塞回去。
const (
	wmSetIcon = 0x0080
	iconSmall = 0
	iconBig   = 1
)

var (
	// ExtractIconExW 在 shell32.dll 里，不在 user32。
	shell32           = syscall.NewLazyDLL("shell32.dll")
	procExtractIconEx = shell32.NewProc("ExtractIconExW")
	procSendMessage   = user32.NewProc("SendMessageW")
)

// ApplyIcon 从当前 exe 的第一个图标组里取出大小图标，设置到窗口上。
// 图标只是门面，出任何问题都不该影响主流程。
func ApplyIcon(hwnd uintptr) {
	defer func() { recover() }()
	exe, err := os.Executable()
	if err != nil || hwnd == 0 {
		return
	}
	path, err := syscall.UTF16PtrFromString(exe)
	if err != nil {
		return
	}
	var large, small uintptr
	n, _, _ := procExtractIconEx.Call(
		uintptr(unsafe.Pointer(path)),
		0,
		uintptr(unsafe.Pointer(&large)),
		uintptr(unsafe.Pointer(&small)),
		1,
	)
	if n == 0 {
		return
	}
	if small != 0 {
		procSendMessage.Call(hwnd, wmSetIcon, iconSmall, small)
	}
	if large != 0 {
		procSendMessage.Call(hwnd, wmSetIcon, iconBig, large)
	}
}
