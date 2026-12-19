# TuneweaveBot开发指南

## 代码入口

| 改动 | 入口 | 需要一起核对 |
| --- | --- | --- |
| 插件加载和调用 | `internal/plugin`、`pluginsdk` | [ABI、实例池和宿主能力](plugins/README.md) |
| 登录和配置 | `internal/auth`、`internal/config`、`internal/bot/handlers_login.go` | 配置模板、面板登录会话、凭据持久化 |
| 点歌和备用音源 | `internal/bot/fallback.go`、`internal/provider` | 实际来源、缓存键、下载与上传结果 |
| 管理面板 | `web/src`、`internal/bot/webapp_login.go` | API类型、中文和英文文案、嵌入资源 |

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

最后一条加载YouTube Music 1.3.0及以上版本的真实WASM，用模拟HTTP响应验证cookies.txt导入、Cookie请求头和登录状态。未设置环境变量时，`TestYouTubeCookieWASM`会跳过。修改SDK后先重新构建插件，确保测到新协议。签名和 `n` 参数求解的离线测试在插件目录运行，使用虚构播放器脚本验证裁剪、求解和KV缓存。

## 性能与并发检查

```sh
go test -race ./internal/bot ./internal/fetch
go test ./internal/plugin ./internal/tagging ./internal/store -run '^$' \
  -bench 'Benchmark(HostResponse|ResizeCover|UserSongs)$' -benchmem -count=3
```

基准分别测量宿主响应编码、封面缩放和个人歌单分页。比较同一台机器、相同Go版本下的结果。`B/op`是单次操作累计分配的字节数，进程峰值还取决于同时运行的任务数和WASM线性内存。

## 联调时如何判断结果

检查YouTube Music时，分开验证 `auth.status`、`provider.metadata` 和 `provider.resolve`。队列能返回歌名和艺人时，播放器仍可能要求登录。只有音乐站请求可以携带会话凭据。检查公开播放器、播放页、播放器版本脚本和求解脚本时，确认请求未携带Cookie、Authorization或X-Origin，且公开播放器返回的videoId与原请求一致。日志中避免输出Cookie、认证头和临时音频URL。验证完整播放链时，分别记录 `provider.resolve` 得到歌曲和格式、宿主下载器落盘大小与媒体类型、Telegram实际接收文件三步；插件KV缓存只保存按播放器版本裁剪的公开求解代码。

测试Spotify切换音源时，先确认Spotify处于未登录状态，并选择缓存未命中的歌曲。匹配结果按歌名、完整艺人列表和时长核对。再单独验证 `Resolve` 是否提供音频，以及Telegram是否实际接收文件。云端Bot API上传上限为50 MiB，按打标和写入封面后的大小判断。
