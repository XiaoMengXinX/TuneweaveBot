# TuneweaveBot开发指南

## 代码入口

| 改动 | 入口 | 需要一起核对 |
| --- | --- | --- |
| 插件加载和调用 | `internal/plugin`、`pluginsdk` | [ABI、实例池和宿主能力](plugins/README.md) |
| 登录和配置 | `internal/auth`、`internal/config`、`internal/bot/handlers_login.go` | 配置模板、面板登录会话、凭据持久化 |
| 点歌和备用音源 | `internal/bot/fallback.go`、`internal/provider` | 实际来源、缓存键、下载与上传结果 |
| 管理面板 | `web/src`、`internal/bot/webapp_login.go` | API类型、中文和英文文案、嵌入资源 |
| 外部回调 | `internal/plugin/youtube_oauth.go`、`internal/bot/webapp.go` | HTTPS入口和反向代理，Worker模式见`worker/src/index.ts` |

## 本地构建

使用Go 1.26+和Node.js 22.12+。从主仓库执行 `bash build.sh` 构建宿主、面板和网易云音乐插件。配置和启动方式见[项目README](README.md)。

独立插件与主仓库放在同一级时，可以从主仓库执行以下命令。示例以 `dist/plugins` 为加载目录。

```sh
mkdir -p dist/plugins
(cd ../TuneweaveBot-QQMusic && sh build.sh) &&
  cp ../TuneweaveBot-QQMusic/dist/qqmusic.wasm.gz dist/plugins/
(cd ../TuneweaveBot-Spotify && bash build-plugins.sh) &&
  cp ../TuneweaveBot-Spotify/dist/plugins/spotify.wasm.gz dist/plugins/
(cd ../TuneweaveBot-YouTubeMusic && sh build.sh) &&
  cp ../TuneweaveBot-YouTubeMusic/dist/youtubemusic.wasm.gz dist/plugins/
```

修改面板后，在已有依赖的环境执行 `(cd web && npm run build)`，再执行 `SKIP_WEB=1 SKIP_PLUGINS=1 bash build.sh` 重新嵌入资源。只修改插件时，替换对应的WASM并重载即可。

## 按改动选择检查

根目录的 `go test ./...` 只覆盖宿主module。SDK和各插件有自己的 `go.mod`，在相应目录运行检查。

```sh
go test ./internal/bot -run 'Login|Fallback'
(cd pluginsdk && go test ./...)
(cd ../TuneweaveBot-QQMusic && go test ./...)
(cd ../TuneweaveBot-YouTubeMusic && go test ./...)
TUNEWEAVE_TEST_YTM_WASM="$PWD/dist/plugins/youtubemusic.wasm.gz" \
  go test -race ./internal/plugin -run '^TestYouTube'
```

最后一条加载真实WASM，用模拟HTTP响应验证授权码兑换、权限不足、凭据切换和令牌续期。使用YouTube Music 1.1.1或更新的插件。未设置环境变量时，`TestYouTubeOAuthWASM`会跳过。修改SDK后先重新构建插件，确保测到新协议。

## 联调时如何判断结果

Google回调只表示宿主收到了授权结果。宿主要依次通过Data API和YouTube Music验证才会应用凭据。如果Data API或插件的 `auth.submit` 返回权限不足，登录会话应以 `insufficient_scope` 结束。检查Telegram提示和面板会话是否一致，并确认旧凭据仍有效。生产回调使用面板域名根路径 `/oauth/youtube/callback`，代理需要保留查询参数并隐藏日志中的授权码。

测试Spotify切换音源时，先确认Spotify处于未登录状态，并选择缓存未命中的歌曲。匹配结果按歌名、完整艺人列表和时长核对。再单独验证 `Resolve` 是否提供音频，以及Telegram是否实际接收文件。云端Bot API上传上限为50 MiB，按打标和写入封面后的大小判断。
