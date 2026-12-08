package native

import (
	"archive/zip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// 系统 HEVC 解码能力：探测 + 修复 + 侧载安装。
//
// 红果的视频是 HEVC（上游 codec_type 叫 bytevc1）。Windows 上除了 Media
// Foundation 的 HEVC 解码器没有第二条路可走，而那个解码器来自商店的包：
//
//	Microsoft.HEVCVideoExtension   付费版（2.5.x），要商店授权链
//	Microsoft.HEVCVideoExtensions  免费版「来自设备制造商」（2.4.x），绑 OEM 授权
//
// 两者都可能出现"装着但不生效"：包 Status 不是 Ok（依赖损坏、被清理软件动过）、
// 授权链断了、或者装到了另一个用户下。表现都是 <video> 音频照出、画面全黑且不报错。
//
// 所以这里做四件事：
//  1. 查：把两个包名都扫一遍，取"状态 Ok 且版本最高"的那个（只看名字会漏掉免费版）；
//  2. 修：对 Status 非 Ok 的包原地重新注册（Add-AppxPackage -Register），不改动包内容；
//  3. 装：程序目录（或缓存）里放了离线 appx 时，用 Add-AppxPackage 侧载——这条路不查
//     商店授权，绕开"此应用不可用/0x80073CFF"；装完再查一遍，没成功就把错误码翻成人话；
//  4. 兜底：都没成，给商店深链和程序目录，让用户手动双击。
//
// 刻意不把 appx 编进 exe：微软的包再分发授权上灰色，而且体积白涨 2.4MB。
// 发行目录里放一份 `HEVC视频扩展-双击安装.appx` 就够，程序自己会找。

const (
	// hevcStoreID 是「来自设备制造商的 HEVC 视频扩展」的产品 ID。
	hevcStoreID = "9N4WGH0Z6VHQ"

	// 商店深链打不开时（精简版系统卸了 Store、或协议被拦）给用户复制的网页地址。
	hevcStoreWeb = "https://apps.microsoft.com/detail/" + hevcStoreID

	createNoWindow = 0x08000000

	// 安装包文件名：放在程序目录里，或者下载到缓存目录。
	// 参考实现里 2.1.451.0 这个单包是微软签名、零依赖的，任何 Win10 16299+ x64 都能装。
	appxBundledName = "HEVC视频扩展-双击安装.appx"
	appxCacheName   = "hevc_x64.appx"
)

// hevcPackages 是 Media Foundation 的 HEVC 解码器可能用到的两个包身份。
// 少一个都会漏：付费版是单数，免费 OEM 版多一个 s。
var hevcPackages = []string{"Microsoft.HEVCVideoExtension", "Microsoft.HEVCVideoExtensions"}

// DecoderStatus 是一次解码能力探测的快照，直接给前端用。
type DecoderStatus struct {
	State    string `json:"state"`            // ok / missing / broken / unknown
	Detail   string `json:"detail,omitempty"` // 探不到的原因，或包的非 Ok 状态
	Version  string `json:"version,omitempty"`
	Family   string `json:"family,omitempty"`  // 命中的包身份（单数/复数）
	Package  string `json:"package,omitempty"` // PackageFullName
	StoreID  string `json:"store_id"`          // 商店产品 ID
	StoreURL string `json:"store_url"`         // 商店网页版地址，深链失效时兜底

	// 离线安装包相关：有包才能「自动安装」，否则只能去商店。
	Installer   string `json:"installer,omitempty"`   // 找到的 appx 绝对路径
	InstallerAt string `json:"installer_at,omitempty"` // exe / cache / env
	CanInstall  bool   `json:"can_install"`
	CanRepair   bool   `json:"can_repair"` // 有包但状态不对，可以原地重新注册
}

// InstallResult 是一次安装/修复的结果。
type InstallResult struct {
	OK      bool          `json:"ok"`
	Code    string        `json:"code,omitempty"`    // HRESULT，如 0x80073CFF
	Message string        `json:"message,omitempty"` // 翻成人话的解释
	Raw     string        `json:"raw,omitempty"`     // PowerShell 原始输出，排查用
	Action  string        `json:"action,omitempty"`  // install / repair / none
	State   DecoderStatus `json:"state"`
}

type installedPkg struct {
	Name    string
	Version string
	Status  string
	Arch    string
	Path    string
}

// CheckHEVC 查系统有没有可用的 HEVC 解码器包。
// 走 Get-AppxPackage 而不是查注册表：MFT 的注册项在包里，包状态才是真相。
func CheckHEVC(ctx context.Context) DecoderStatus {
	st := DecoderStatus{
		StoreID:  hevcStoreID,
		StoreURL: hevcStoreWeb,
	}
	if p, ok := locateInstaller(); ok {
		st.Installer, st.InstallerAt = p.path, p.at
		st.CanInstall = true
	}

	pkgs, err := queryPackages(ctx)
	if err != nil {
		st.State = "unknown"
		st.Detail = "查询系统解码器失败"
			return st
	}

	best, any := pickPackage(pkgs)
	if any == nil {
		st.State = "missing"
			return st
	}
	st.Family, st.Package, st.Version = any.Name, fullName(*any), any.Version
	if best != nil && strings.EqualFold(best.Status, "Ok") {
		st.State = "ok"
			return st
	}
	// Modified / NeedsRemediation / LicenseIssue 都算坏：包装上了但 MFT 不一定能加载，
	// 表现和没装一样。
	st.State = "broken"
	st.CanRepair = true
	if any.Status != "" {
		st.Detail = any.Status
	}
	if len(pkgs) > 1 && best != nil && best != any {
		// 同时装了单数和复数两个包，状态最好的那个也不 Ok。
		st.Detail = strings.TrimSpace(st.Detail + " / " + best.Status)
	}
	return st
}

// 兼容旧调用点：某些地方需要包全名。
func fullName(p installedPkg) string {
	if p.Name == "" {
		return ""
	}
	if p.Path != "" {
		return filepath.Base(p.Path)
	}
	return p.Name + "_" + p.Version
}

// pickPackage 选出"状态 Ok 且版本最高"的包；没有 Ok 的就退化成版本最高的那个。
// 第二个返回值保证非 nil（只要列表非空），用于报告现状。
func pickPackage(pkgs []installedPkg) (*installedPkg, *installedPkg) {
	if len(pkgs) == 0 {
		return nil, nil
	}
	var best, top *installedPkg
	for i := range pkgs {
		p := &pkgs[i]
		if top == nil || compareVersion(p.Version, top.Version) > 0 {
			top = p
		}
		if strings.EqualFold(p.Status, "Ok") {
			if best == nil || compareVersion(p.Version, best.Version) > 0 {
				best = p
			}
		}
	}
	return best, top
}

// queryPackages 扫两个包身份，每行一条记录，字段用 | 分隔。
func queryPackages(ctx context.Context) ([]installedPkg, error) {
	names := make([]string, len(hevcPackages))
	for i, n := range hevcPackages {
		names[i] = "'" + n + "'"
	}
	script := "$ErrorActionPreference='SilentlyContinue'\n" +
		"foreach ($n in @(" + strings.Join(names, ",") + ")) {\n" +
		"  Get-AppxPackage -Name $n | ForEach-Object {\n" +
		"    $_.Name + '|' + $_.Version + '|' + $_.Status + '|' + $_.Architecture + '|' + $_.InstallLocation\n" +
		"  }\n" +
		"}\n"

	out, err := powershell(ctx, script)
	if err != nil && strings.TrimSpace(out) == "" {
		return nil, err
	}
	var pkgs []installedPkg
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(strings.TrimRight(line, "\r"))
		if line == "" {
			continue
		}
		f := strings.Split(line, "|")
		if len(f) < 5 {
			continue
		}
		pkgs = append(pkgs, installedPkg{
			Name:    strings.TrimSpace(f[0]),
			Version: strings.TrimSpace(f[1]),
			Status:  strings.TrimSpace(f[2]),
			Arch:    strings.TrimSpace(f[3]),
			Path:    strings.TrimSpace(f[4]),
		})
	}
	return pkgs, nil
}

type installerPath struct {
	path string
	at   string // exe / cache / env
}

// locateInstaller 按优先级找离线 appx：环境变量 > 程序目录 > 缓存目录。
func locateInstaller() (installerPath, bool) {
	if p := strings.TrimSpace(os.Getenv("HG_HEVC_APPX")); p != "" {
		if fileExists(p) {
			return installerPath{p, "env"}, true
		}
	}
	var dirs []string
	if exe, err := os.Executable(); err == nil {
		d := filepath.Dir(exe)
		dirs = append(dirs, d, filepath.Join(d, "assets"))
	}
	if cache, err := os.UserCacheDir(); err == nil && cache != "" {
		dirs = append(dirs, filepath.Join(cache, "HongguoTheatre"))
	}
	for i, d := range dirs {
		for _, name := range []string{appxBundledName, appxCacheName} {
			p := filepath.Join(d, name)
			if fileExists(p) {
				at := "exe"
				if i > 1 {
					at = "cache"
				}
				return installerPath{p, at}, true
			}
		}
	}
	return installerPath{}, false
}

// InstallHEVC 侧载离线 appx。已经装了更高版本就不降级，改成修复。
func InstallHEVC(ctx context.Context) InstallResult {
	before := CheckHEVC(ctx)
	if before.State == "ok" {
		return InstallResult{OK: true, Action: "none", Message: "解码器已就绪，不用再装", State: before}
	}

	inst, ok := locateInstaller()
	if !ok {
		return InstallResult{
			OK:      false,
			Action:  "install",
			Message: "没找到离线安装包，把 " + appxBundledName + " 放到程序目录后再试，或者去商店安装",
			State:   before,
		}
	}

	// 已装更高版本时 Add-AppxPackage 会以"降级"失败（0x80073D06）。这种情况不该硬装，
	// 包本身没问题，是注册坏了——走重新注册。读不到包版本就不做这个判断，照常装。
	if instVer := appxVersion(inst.path); before.Version != "" && instVer != "" &&
		compareVersion(before.Version, instVer) > 0 {
		if before.State == "broken" {
			return RepairHEVC(ctx)
		}
		return InstallResult{
			OK:      true,
			Action:  "none",
			Message: "系统里已经是更高版本的扩展（" + before.Version + "），不降级安装",
			State:   before,
		}
	}

	script := "[Console]::OutputEncoding = [System.Text.Encoding]::UTF8\n" +
		"try { Add-AppxPackage -Path " + psQuote(inst.path) + " -ErrorAction Stop } catch {\n" +
		"  Write-Output ('HRESULT 0x{0:X8}: {1}' -f $_.Exception.HResult, $_.Exception.Message); exit 1\n" +
		"}\n"
	out, err := powershell(ctx, script)
	after := CheckHEVC(ctx)
	if err == nil && after.State == "ok" {
		return InstallResult{OK: true, Action: "install", Message: "已安装 " + after.Version, State: after}
	}
	code, msg := classifyAppxError(out)
	if msg == "" {
		if err != nil {
			msg = "安装失败：" + strings.TrimSpace(firstLine(out))
			if msg == "安装失败：" {
				msg = "安装失败：" + err.Error()
			}
		} else {
			msg = "装完仍未检测到可用解码器，可能被安全软件拦了，或系统是精简版"
		}
	}
	return InstallResult{OK: false, Code: code, Message: msg, Raw: strings.TrimSpace(out), Action: "install", State: after}
}

// RepairHEVC 对已装但状态不对的包原地重新注册。
// 只动当前用户的注册项，不碰包内容，通常能修好 Modified / NeedsRemediation。
func RepairHEVC(ctx context.Context) InstallResult {
	pkgs, err := queryPackages(ctx)
	if err != nil || len(pkgs) == 0 {
		return InstallResult{OK: false, Action: "repair", Message: "没找到已安装的 HEVC 扩展，需要重新安装", State: CheckHEVC(ctx)}
	}
	// 优先修状态最差的那个；两个都坏就都试一遍。
	var targets []installedPkg
	for _, p := range pkgs {
		if !strings.EqualFold(p.Status, "Ok") {
			targets = append(targets, p)
		}
	}
	if len(targets) == 0 {
		return InstallResult{OK: true, Action: "none", Message: "包状态正常，不需要修复", State: CheckHEVC(ctx)}
	}

	var lastOut string
	for _, t := range targets {
		manifest := filepath.Join(t.Path, "AppxManifest.xml")
		if !fileExists(manifest) {
			continue
		}
		script := "[Console]::OutputEncoding = [System.Text.Encoding]::UTF8\n" +
			"try { Add-AppxPackage -Register " + psQuote(manifest) + " -DisableDevelopmentMode -ErrorAction Stop } catch {\n" +
			"  Write-Output ('HRESULT 0x{0:X8}: {1}' -f $_.Exception.HResult, $_.Exception.Message); exit 1\n" +
			"}\n"
		out, _ := powershell(ctx, script)
		lastOut = out
	}
	after := CheckHEVC(ctx)
	if after.State == "ok" {
		return InstallResult{OK: true, Action: "repair", Message: "已重新注册 " + after.Version + "，重开程序后生效", State: after}
	}
	code, msg := classifyAppxError(lastOut)
	if msg == "" {
		msg = "重新注册没成功，建议卸载后重装：" + uninstallHint(pkgs)
	}
	return InstallResult{OK: false, Code: code, Message: msg, Raw: strings.TrimSpace(lastOut), Action: "repair", State: after}
}

// DownloadInstaller 从 HG_HEVC_URL 指定的地址下载离线包到缓存目录。
// 没配地址就当作"不需要下载"，返回 false——发行包里带 appx 才是主路径。
func DownloadInstaller(ctx context.Context) (string, error) {
	url := strings.TrimSpace(os.Getenv("HG_HEVC_URL"))
	if url == "" {
		return "", fmt.Errorf("未配置下载地址（HG_HEVC_URL），请手动把 %s 放到程序目录", appxBundledName)
	}
	cache, err := os.UserCacheDir()
	if err != nil || cache == "" {
		return "", fmt.Errorf("找不到缓存目录")
	}
	dir := filepath.Join(cache, "HongguoTheatre")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	dst := filepath.Join(dir, appxCacheName)

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return "", err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return "", fmt.Errorf("下载失败：HTTP %d", resp.StatusCode)
	}
	tmp := dst + ".part"
	f, err := os.Create(tmp)
	if err != nil {
		return "", err
	}
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(f, h), resp.Body)
	f.Close()
	if err != nil {
		os.Remove(tmp)
		return "", err
	}
	if n < 1<<20 {
		os.Remove(tmp)
		return "", fmt.Errorf("下载的内容不完整（%d 字节）", n)
	}
	if want := strings.TrimSpace(os.Getenv("HG_HEVC_SHA256")); want != "" {
		got := hex.EncodeToString(h.Sum(nil))
		if !strings.EqualFold(got, want) {
			os.Remove(tmp)
			return "", fmt.Errorf("校验失败：期望 %s，实际 %s", want, got)
		}
	}
	if err := os.Rename(tmp, dst); err != nil {
		os.Remove(tmp)
		return "", err
	}
	return dst, nil
}

// RevealInstaller 在资源管理器里选中离线安装包，方便用户手动双击。
// 没找到包就打开程序目录。
func RevealInstaller() error {
	if p, ok := locateInstaller(); ok {
		return exec.Command("explorer.exe", "/select,", p.path).Start()
	}
	dir := "."
	if exe, err := os.Executable(); err == nil {
		dir = filepath.Dir(exe)
	}
	return exec.Command("explorer.exe", dir).Start()
}

// OpenHEVCStore 打开商店里「来自设备制造商的 HEVC 视频扩展」页面。
// 用 ms-windows-store 深链：有 Store 的机器会直接落到安装按钮上，
// 点一下就能装，比让用户自己搜「HEVC」靠谱得多。
func OpenHEVCStore() error {
	c := exec.Command("cmd", "/c", "start", "", "ms-windows-store://pdp/?ProductId="+hevcStoreID)
	c.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: createNoWindow}
	return c.Start()
}

// OpenHEVCStoreWeb 用默认浏览器打开商店网页版，给深链失效的机器兜底。
func OpenHEVCStoreWeb() error {
	c := exec.Command("rundll32", "url.dll,FileProtocolHandler", hevcStoreWeb)
	c.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: createNoWindow}
	return c.Start()
}

// classifyAppxError 把 Add-AppxPackage 的 HRESULT 翻成能照着做的中文。
// 码表来自微软的 Appx 部署错误文档，加上实测踩到的几个。
func classifyAppxError(out string) (code, msg string) {
	up := strings.ToUpper(out)
	i := strings.Index(up, "HRESULT 0X")
	if i < 0 {
		return "", ""
	}
	code = up[i+len("HRESULT "):]
	if len(code) > 10 {
		code = code[:10]
	}
	code = strings.NewReplacer("0X", "0x").Replace(code)

	table := map[string]string{
		"0x80073CFF": "系统不允许侧载应用（需要开发者模式或旁加载授权）。打开「设置 › 隐私和安全性 › 开发者选项」，开启「开发人员模式」后再试",
		"0x80073D01": "组策略禁止了应用部署。让管理员放开「允许安装所有受信任的应用」，或换一台机器",
		"0x80070422": "Windows 的部署服务被禁用了。打开 services.msc，把 AppXSvc 和 ClipSVC 启动后再试",
		"0x80073CFD": "安装前提不满足（系统组件缺失）。这类精简/魔改系统装不上，先用商店版或换机器",
		"0x80073CF0": "安装包打不开，文件可能下载不完整，删掉重下一份",
		"0x80073CF3": "缺少依赖包，系统版本过低或组件被精简了",
		"0x80073CF9": "部署目录写不进去（磁盘满或权限问题），清理磁盘或换个账户试",
		"0x80073D02": "要替换的文件正在被占用。完全退出播放器和浏览器后再试",
		"0x80073CFB": "已经装过同名但内容不同的包。先卸载旧的：" + hevcPackages[0] + "，再装这一次",
		"0x80070005": "拒绝访问。多半是安全软件拦了，把本程序加入信任区再试",
		"0x80070002": "找不到安装包文件，路径可能被移动或删掉了",
		"0x800B0109": "系统缺少根证书，包的签名链验不过。先修复系统证书（或联网更新根证书）再试",
		"0x800B010A": "证书链不完整，同上，先修系统证书",
		"0x800B0100": "安装包没有有效签名，文件被改过，重新下一份",
		"0x80096004": "签名校验失败，文件可能被改过或下载损坏，重新下一份",
		"0x80073D05": "删除旧包时出错，重启电脑后再试",
		"0x80073D19": "安装时出错（常见于依赖或系统组件缺失），重启后再试，仍不行就换商店版",
		"0x80073D06": "系统里已有更高版本，不能降级安装。用「修复」重新注册，或先卸载再装",
	}
	if m, ok := table[code]; ok {
		return code, m
	}
	// 没收录的码：把原始信息带上，至少别丢。
	raw := strings.TrimSpace(out)
	if len(raw) > 300 {
		raw = raw[:300]
	}
	return code, "安装失败（" + code + "）：" + raw
}

// appxVersion 从 appx 里读 Identity Version。
// 直接解 zip 读清单，不走 PowerShell：PS 5.1 里 [IO.Compression.ZipFile] 常要额外
// 加载程序集，读失败会静默返回空，后面"是否降级"的判断就会误判。
func appxVersion(path string) string {
	zr, err := zip.OpenReader(path)
	if err != nil {
		return ""
	}
	defer zr.Close()
	for _, f := range zr.File {
		if !strings.EqualFold(f.Name, "AppxManifest.xml") {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			return ""
		}
		b, _ := io.ReadAll(io.LimitReader(rc, 1<<20))
		rc.Close()
		if m := appxVersionRe.FindSubmatch(b); len(m) > 1 {
			return string(m[1])
		}
	}
	return ""
}

var appxVersionRe = regexp.MustCompile(`<Identity[^>]*\bVersion="([^"]+)"`)

func uninstallHint(pkgs []installedPkg) string {
	if len(pkgs) == 0 {
		return ""
	}
	return "在 PowerShell 里运行 Get-AppxPackage " + pkgs[0].Name + " | Remove-AppxPackage，然后重开本程序"
}

// powershell 跑一段脚本，隐藏窗口，别在黑框闪一下。
func powershell(ctx context.Context, script string) (string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	c := exec.CommandContext(ctx, "powershell",
		"-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass", "-Command", script)
	c.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: createNoWindow}
	out, err := c.CombinedOutput()
	return string(out), err
}

// psQuote 把路径包成 PowerShell 单引号字符串；路径里的单引号按 PS 规则翻倍。
func psQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "''") + "'"
}

func fileExists(p string) bool {
	fi, err := os.Stat(p)
	return err == nil && !fi.IsDir() && fi.Size() > 0
}

func firstLine(s string) string {
	for _, line := range strings.Split(s, "\n") {
		if v := strings.TrimSpace(strings.Trim(line, "\r")); v != "" {
			return v
		}
	}
	return ""
}

// compareVersion 比较 a.b.c.d 形式的版本号，返回 -1/0/1。
// 位数不同（2.1.451 vs 2.5.55.0）也能比，缺的位当 0。
func compareVersion(a, b string) int {
	pa, pb := splitVersion(a), splitVersion(b)
	n := len(pa)
	if len(pb) > n {
		n = len(pb)
	}
	for i := 0; i < n; i++ {
		var x, y int
		if i < len(pa) {
			x = pa[i]
		}
		if i < len(pb) {
			y = pb[i]
		}
		if x != y {
			if x < y {
				return -1
			}
			return 1
		}
	}
	return 0
}

func splitVersion(v string) []int {
	v = strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(v), ".0"))
	if v == "" {
		return nil
	}
	parts := strings.Split(v, ".")
	out := make([]int, 0, len(parts))
	for _, p := range parts {
		n, err := strconv.Atoi(strings.TrimSpace(p))
		if err != nil {
			return out
		}
		out = append(out, n)
	}
	return out
}

// 供 server 层做超时控制时引用。
var InstallTimeout = 3 * time.Minute
