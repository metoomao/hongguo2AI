#!/usr/bin/env python3
"""查询红果小剧场 PC 版最新 Release 信息。

数据源：GitHub Release 附件 update.json，走 releases/latest/download/ 重定向，
不占 api.github.com 配额，与程序内自动更新器读取同一份清单。

用法：
    python release_info.py            # 人类可读摘要
    python release_info.py --json     # 完整原始 JSON
"""

import argparse
import json
import sys
import urllib.error
import urllib.request

MANIFEST_URL = (
    "https://github.com/metoomao/hongguo2AI/releases/latest/download/update.json"
)
RELEASE_PAGE = "https://github.com/metoomao/hongguo2AI/releases/latest"


def fetch_manifest(timeout=15):
    req = urllib.request.Request(
        MANIFEST_URL,
        headers={
            "Accept": "application/json",
            "User-Agent": "hongguo-release-skill/1.0",
        },
    )
    with urllib.request.urlopen(req, timeout=timeout) as resp:
        raw = resp.read(1 << 20)
    return json.loads(raw.decode("utf-8"))


def asset_of(manifest, key):
    """取 app/hevc 资产，兼容只有顶层 url 的早期清单。"""
    a = manifest.get(key)
    if isinstance(a, dict) and (a.get("url") or a.get("sha256") or a.get("size")):
        return a
    if key == "app" and manifest.get("url"):
        return {
            "name": manifest["url"].rsplit("/", 1)[-1],
            "url": manifest["url"],
            "size": manifest.get("size"),
            "sha256": manifest.get("sha256"),
        }
    return None


def human_size(n):
    if not isinstance(n, (int, float)) or n <= 0:
        return "—"
    for unit in ("B", "KB", "MB", "GB"):
        if n < 1024:
            return f"{n:.1f} {unit}" if unit != "B" else f"{int(n)} B"
        n /= 1024
    return f"{n:.1f} TB"


def fmt_asset(label, a):
    if not a:
        return f"  {label}: （清单中没有）"
    return (
        f"  {label}:\n"
        f"    文件名 : {a.get('name') or '—'}\n"
        f"    直链   : {a.get('url') or '—'}\n"
        f"    大小   : {human_size(a.get('size'))}"
        f"（{a.get('size') or 0} 字节）\n"
        f"    SHA-256: {a.get('sha256') or '—'}"
    )


def main():
    ap = argparse.ArgumentParser(description="查询红果小剧场最新 Release 信息")
    ap.add_argument("--json", action="store_true", help="输出完整原始 JSON")
    ap.add_argument("--timeout", type=int, default=15, help="网络超时秒数（默认 15）")
    args = ap.parse_args()

    try:
        m = fetch_manifest(args.timeout)
    except (urllib.error.URLError, OSError) as e:
        print(f"查询失败：网络或代理问题（{e}）", file=sys.stderr)
        print(f"可手动查看：{RELEASE_PAGE}", file=sys.stderr)
        return 1
    except json.JSONDecodeError:
        print("查询失败：update.json 格式不对", file=sys.stderr)
        print(f"可手动查看：{RELEASE_PAGE}", file=sys.stderr)
        return 1

    if args.json:
        print(json.dumps(m, ensure_ascii=False, indent=2))
        return 0

    lines = [
        "红果小剧场 PC 版 · 最新发布信息",
        "=" * 40,
        f"版本     : {m.get('version') or '—'}" + (f"（tag {m['tag']}）" if m.get("tag") else ""),
        f"发布日期 : {m.get('published_at') or '—'}",
        f"强制更新 : {'是' if m.get('force') else '否'}",
        "",
        "更新说明:",
        (m.get("notes") or "（无）").rstrip(),
        "",
        "下载:",
    ]
    app = asset_of(m, "app")
    page = m.get("url") or RELEASE_PAGE
    if "/releases/latest/download/" in page:
        page = RELEASE_PAGE
    lines.append(f"  发布页 : {page}")
    lines.append(fmt_asset("主程序", app).rstrip())
    lines.append(fmt_asset("HEVC 解码器", asset_of(m, "hevc")).rstrip())
    mirrors = m.get("mirrors") or []
    if mirrors:
        lines.append("  备用镜像:")
        lines.extend(f"    - {u}" for u in mirrors)
    print("\n".join(lines))
    return 0


if __name__ == "__main__":
    sys.exit(main())
