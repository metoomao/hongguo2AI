# hevc-fix.ps1 - 复刻「短剧播放器.exe」的 HEVC 安装逻辑（PowerShell 侧载）
#
# 用法：
#   .\hevc-fix.ps1                # 只检测，不动系统
#   .\hevc-fix.ps1 -Install        # 检测 + 缺则安装（就近找 appx，没有就下载）
#   .\hevc-fix.ps1 -Install -Appx "D:\hevc_x64.appx"
#
# 原理：短剧播放器.exe 装的是微软签名的 Microsoft.HEVCVideoExtension 2.1.451.0 (x64 单包)，
#       走 powershell Add-AppxPackage 侧载，绕过商店/OEM 授权校验；装完再复查，失败则软解兜底。

param(
    [switch]$Install,
    [string]$Appx = "",
    [switch]$Repair
)

$ErrorActionPreference = "Stop"
$Url    = "https://github.com/yangbin1322/hongguo-player/releases/download/deps/hevc_x64.appx"
$Sha256 = "46695112aa70a05faf71c69ecf4ff0502a3b82d152168d3ffb67219eafe51b85"
$Names  = @("Microsoft.HEVCVideoExtension", "Microsoft.HEVCVideoExtensions")

function Show-State {
    Write-Host "`n=== 已安装的 HEVC 扩展 ===" -ForegroundColor Cyan
    $found = @()
    foreach ($n in $Names) {
        $pkgs = Get-AppxPackage -Name $n -ErrorAction SilentlyContinue
        foreach ($p in $pkgs) {
            $found += $p
            Write-Host ("  {0}" -f $p.PackageFullName)
            Write-Host ("     状态: {0}   架构: {1}" -f $p.Status, $p.Architecture)
            Write-Host ("     位置: {0}" -f $p.InstallLocation)
        }
    }
    if (-not $found) { Write-Host "  (未安装任何 HEVC 扩展)" -ForegroundColor Yellow }

    # 进程层面能不能解码，看 MFT 是否注册
    $mft = Get-ChildItem "C:\Windows\System32\mfh265dec.dll" -ErrorAction SilentlyContinue
    Write-Host ("  系统自带 mfh265dec.dll: {0}" -f $(if ($mft) { "存在" } else { "不存在" }))

    # AppXSvc 是否被禁（0x80070422 的常见原因）
    $svc = Get-Service AppXSvc -ErrorAction SilentlyContinue
    if ($svc) { Write-Host ("  AppXSvc(部署服务): {0}" -f $svc.Status) }
    return $found
}

function Get-LocalAppx {
    if ($Appx -and (Test-Path $Appx)) { return (Resolve-Path $Appx).Path }
    $dirs = @((Get-Location).Path, (Split-Path -Parent $PSCommandPath))
    $cand = @("hevc_x64.appx", "HEVC视频扩展-双击安装.appx")
    foreach ($d in $dirs) {
        foreach ($c in $cand) {
            $p = Join-Path $d $c
            if (Test-Path $p) { return (Resolve-Path $p).Path }
        }
    }
    return $null
}

function Download-Appx {
    $out = Join-Path $env:TEMP "hevc_x64.appx"
    Write-Host "`n下载 $Url" -ForegroundColor Cyan
    [Net.ServicePointManager]::SecurityProtocol = [Net.SecurityProtocolType]::Tls12
    Invoke-WebRequest -Uri $Url -OutFile $out -UseBasicParsing
    $h = (Get-FileHash $out -Algorithm SHA256).Hash.ToLower()
    if ($h -ne $Sha256.ToLower()) {
        Remove-Item $out -Force
        throw "SHA256 不匹配，已删除：$h"
    }
    return $out
}

$pkgs = Show-State

# 已装但状态异常 -> 原地重新注册（修 Status 不是 Ok 的情况）
if ($Repair -or ($Install -and $pkgs | Where-Object { $_.Status -ne "Ok" })) {
    foreach ($p in $pkgs | Where-Object { $_.Status -ne "Ok" }) {
        $m = Join-Path $p.InstallLocation "AppxManifest.xml"
        if (Test-Path $m) {
            Write-Host "`n重新注册 $($p.PackageFullName)" -ForegroundColor Cyan
            Add-AppxPackage -Register $m -DisableDevelopmentMode
        }
    }
}

$ok = $pkgs | Where-Object { $_.Status -eq "Ok" }

if (-not $Install) {
    if ($ok) { Write-Host "`n结论：已安装且状态正常，WebView2/Edge 可以解 HEVC。" -ForegroundColor Green }
    else     { Write-Host "`n结论：没有可用的 HEVC 解码器。加 -Install 安装。" -ForegroundColor Yellow }
    return
}

if ($ok) {
    Write-Host "`n已安装且状态正常，跳过安装。" -ForegroundColor Green
    return
}

$file = Get-LocalAppx
if (-not $file) { $file = Download-Appx }
Write-Host "`n安装包: $file" -ForegroundColor Cyan

# 和短剧播放器.exe 完全一样的调用方式：powershell + Add-AppxPackage，捕获 HRESULT
$ps = @"
[Console]::OutputEncoding = [System.Text.Encoding]::UTF8
try { Add-AppxPackage -Path '$file' -ErrorAction Stop } catch {
  Write-Output ('HRESULT 0x{0:X8}: {1}' -f `$_.Exception.HResult, `$_.Exception.Message); exit 1
}
"@
$cmd = "powershell.exe -NoProfile -NonInteractive -Command `"$ps`""
$out = & cmd /c $cmd 2>&1
if ($LASTEXITCODE -ne 0) {
    Write-Host "安装失败：" -ForegroundColor Red
    $out | ForEach-Object { Write-Host "  $_" -ForegroundColor Red }
    Write-Host @"

常见错误码含义：
  0x80073CFF  需要开发者许可证/旁加载未启用  -> 设置→隐私和安全性→开发者选项，开“开发人员模式”后重试
  0x80073D01  部署被策略阻止                  -> 组策略“允许安装所有受信任的应用”未开
  0x80070422  相关服务被禁用                  -> 启用 AppXSvc / ClipSVC 后重试
  0x80073CFB  已存在同名但内容不同的包        -> 先 Get-AppxPackage *HEVC* | Remove-AppxPackage 再装
  0x800B0109  根证书不受信任                  -> 系统根证书缺失，先修复证书链
  0x80096004  签名校验失败                    -> 包被改动过，重新下载
"@ -ForegroundColor Yellow
    exit 1
}

Write-Host "`n安装完成后复查：" -ForegroundColor Cyan
$after = Show-State
if ($after | Where-Object { $_.Status -eq "Ok" }) {
    Write-Host "`n成功。请完全退出播放器再重开（HEVC 解码器要在进程启动时加载才生效）。" -ForegroundColor Green
} else {
    Write-Host "`n装完仍未检测到可用扩展，说明这台机器的包部署链有问题（或系统是精简版）。" -ForegroundColor Yellow
}
