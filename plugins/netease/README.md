# 网易云音乐插件

[TuneweaveBot](../../README.md)默认音源。支持单曲、播客节目、歌词和听歌识曲。访客可以播放公开歌曲。只有试听片段时，Bot会提示并跳过下载。

## 安装

首次部署时，将[主程序同版](https://github.com/XiaoMengXinX/TuneweaveBot/releases)的 `netease.wasm.gz` 放入 `plugins/`。已运行的Bot也可以在面板粘贴以下地址安装：

```text
https://github.com/XiaoMengXinX/TuneweaveBot/releases/download/plugin/netease.wasm.gz
```

## 使用

直接发送歌曲链接或短链，也可以用命令点歌。

| 命令 | 用途 |
| --- | --- |
| `/netease 春日影` | 按歌名或歌曲ID点歌 |
| `/search ne 雑踏、僕らの街` | 搜索并选歌 |
| `/lyric ne 聿日箋秋` | 获取歌词 |
| `/program <节目ID>` | 点播节目 |
| `/recognize` | 回复语音识曲 |

**推荐扫码登录。** 管理员私聊发送 `/login netease`，用网易云音乐App扫码并在3分钟内确认。发送 `/logout netease` 可退出共享账号。

也可发送 `/login netease token`，用Cookie中 `MUSIC_U` 的值回复登录提示。

默认优先使用 `hires`，账号权限不足时自动降低音质。可在 `[plugins.netease]` 下修改 `level`，支持 `standard`、`higher`、`lossless`、`hires`、`jyeffect`、`sky` 和 `jymaster`。修改后发送 `/reload`。
