"""抓取窗口截图：python _tools/shotwin.py <pid|标题关键字> <out.png>"""
import ctypes
import sys
import time

from PIL import ImageGrab

user32 = ctypes.windll.user32
user32.SetProcessDPIAware()

arg = sys.argv[1]
out = sys.argv[2]
want_pid = int(arg) if arg.isdigit() else 0

cands = []


@ctypes.WINFUNCTYPE(ctypes.c_bool, ctypes.c_void_p, ctypes.c_void_p)
def _cb(h, _l):
    p = ctypes.c_ulong()
    user32.GetWindowThreadProcessId(h, ctypes.byref(p))
    buf = ctypes.create_unicode_buffer(256)
    user32.GetWindowTextW(h, buf, 256)
    title = buf.value
    if not title or not user32.IsWindowVisible(h):
        return True
    if (want_pid and p.value == want_pid) or (not want_pid and arg in title):
        cands.append((h, title))
    return True


user32.EnumWindows(_cb, None)
if not cands:
    print("window not found")
    sys.exit(1)

hwnd, title = cands[0]
user32.ShowWindow(hwnd, 9)  # SW_RESTORE
user32.BringWindowToTop(hwnd)


def ensure_front() -> bool:
    user32.SetWindowPos(hwnd, -1, 0, 0, 0, 0, 0x0003)  # HWND_TOPMOST，不改尺寸
    user32.SetForegroundWindow(hwnd)
    user32.SwitchToThisWindow(hwnd, True)
    for _ in range(15):
        if user32.GetForegroundWindow() == hwnd:
            return True
        time.sleep(0.15)
    return False


front = ensure_front()
time.sleep(0.6)

rect = (ctypes.c_long * 4)()
user32.GetWindowRect(hwnd, ctypes.byref(rect))
l, t, r, b = rect[0], rect[1], rect[2], rect[3]
img = ImageGrab.grab(bbox=(l, t, r, b))
img.save(out)
user32.SetWindowPos(hwnd, -2, 0, 0, 0, 0, 0x0003)  # 取消置顶
print(f"saved {out} {img.size[0]}x{img.size[1]} front={front} title={title}")
