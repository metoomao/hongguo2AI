---
name: hongguo-release
description: 查询红果小剧场 PC 版（metoomao/hongguo2AI）的 Release 动态信息——最新版本号、发布日期、更新说明、下载直链、文件大小、SHA-256。当用户询问「红果小剧场最新版是什么」「下载链接在哪」「更新了什么」「校验值是多少」「有没有新版本」，或需要把这些信息写进文档、更新清单、自动更新配置时使用本 skill。README 不写死这些信息，一律通过本 skill 实时查询 GitHub Release。
agent_created: true
---

# 红果小剧场 Release 信息查询

## 概述

本 skill 提供红果小剧场 PC 版发布信息的**唯一权威查询入口**。版本、直链、大小、SHA-256、更新说明都随发版变化，不写死在 README 或对话里，每次都从 GitHub Releases 实时读取。

数据源是 Release 附件 `update.json`，与程序内自动更新器（`app/internal/update`）读取的是同一份清单。走 `releases/latest/download/` 重定向，不消耗 `api.github.com` 的 60 次/小时配额。

## 工作流程

1. 运行 `scripts/release_info.py` 获取结构化信息：

   ```bash
   python scripts/release_info.py
   ```

   默认输出人类可读摘要；加 `--json` 输出完整原始 JSON：

   ```bash
   python scripts/release_info.py --json
   ```

2. 用户只要某一项（如「只要下载链接」）时，同样先跑脚本，再从结果里摘取，不要凭记忆或 README 回答。

3. 脚本报错（网络不通、清单格式不对）时，如实说明「暂时查不到」，并给出发布页 `https://github.com/metoomao/hongguo2AI/releases/latest` 让用户自行查看。

## 清单字段

`update.json` 的结构见 `references/manifest.md`。要点：

- 主程序信息在 `app` 子对象（`name` / `url` / `size` / `sha256`），顶层 `url` / `size` / `sha256` 是早期格式，仅作兼容。
- HEVC 解码器包在 `hevc` 子对象；用户反馈「有声音没画面 / 画面全黑」时才需要它。
- 所有 `url` 都是 `releases/latest/download/<文件名>` 形式，固定不变，可直接写进自动更新配置。

## 注意事项

- 脚本只依赖 Python 标准库（urllib / json），无需安装额外包。
- 查询失败常见原因是网络或代理问题，不要因此改写法：换个网络环境重试即可。
- 不要把查询结果永久写进 README 或源码常量；这些信息会随下一次发版过时。

## 资源

- `scripts/release_info.py`：查询并格式化 Release 信息的脚本。
- `references/manifest.md`：`update.json` 字段说明与附件命名约定。
