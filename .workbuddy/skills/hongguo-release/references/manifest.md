# update.json 清单格式

发布地址：`https://github.com/metoomao/hongguo2AI/releases/latest/download/update.json`

由发版流程生成，程序内 `internal/update` 与本项目 skill 共用。字段如下：

| 字段 | 类型 | 说明 |
| --- | --- | --- |
| `version` | string | 版本号，如 `1.1.0` |
| `tag` | string | Git tag，如 `v1.1.0` |
| `published_at` | string | 发布时间 |
| `notes` | string | 更新说明（Markdown 文本） |
| `url` | string | 早期清单里是主程序直链（兼容字段），发布页固定用 `releases/latest` |
| `size` | int | 主程序字节数（早期格式，兼容用） |
| `sha256` | string | 主程序 SHA-256（早期格式，兼容用） |
| `force` | bool | 是否强制更新 |
| `mirrors` | string[] | 备用下载地址 |
| `app` | object | 主程序资产，见下 |
| `hevc` | object | HEVC 解码器资产，见下 |

资产对象（`app` / `hevc`）：

| 字段 | 类型 | 说明 |
| --- | --- | --- |
| `name` | string | 附件文件名 |
| `url` | string | `releases/latest/download/<文件名>` 直链 |
| `size` | int | 字节数 |
| `sha256` | string | 十六进制 SHA-256，无此值程序不会自动替换 |

## 附件命名约定

GitHub 会过滤 Release 附件名中的非 ASCII 字符，所以附件统一用 ASCII 名：

- `HongguoTheatre.exe` —— 主程序（本地文件名 `红果小剧场.exe`，下载后改名更顺手，不改也能跑）
- `HEVC-VideoExtension-x64.appx` —— HEVC 解码器
- `update.json` —— 本清单

三条固定直链（走 `latest` 重定向，不占 API 配额）：

```
https://github.com/metoomao/hongguo2AI/releases/latest/download/HongguoTheatre.exe
https://github.com/metoomao/hongguo2AI/releases/latest/download/HEVC-VideoExtension-x64.appx
https://github.com/metoomao/hongguo2AI/releases/latest/download/update.json
```
