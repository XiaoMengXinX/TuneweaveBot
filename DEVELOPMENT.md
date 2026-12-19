# TuneweaveBot开发指南

## 代码入口

| 改动 | 入口 | 需要一起核对 |
| --- | --- | --- |
| 插件加载和调用 | `internal/plugin`、`pluginsdk` | [ABI、实例池和宿主能力](plugins/README.md) |
| 登录和配置 | `internal/auth`、`internal/config`、`internal/bot/handlers_login.go`、`internal/bot/cookie_watch.go` | 配置模板、登录检测和提醒开关、凭据持久化 |
| 点歌和备用音源 | `internal/bot/fallback.go`、`internal/provider` | 实际来源、缓存键、下载与上传结果 |
| 管理面板 | `web/src`、`internal/bot/webapp_login.go` | API类型、中文和英文文案、嵌入资源 |

## 本地构建

使用Go 1.26+和Node.js 22.12+。从主仓库执行 `bash build.sh` 构建宿主、面板和内置插件。配置和启动方式见[项目README](README.md)。

独立插件与主仓库放在同一级时，在插件目录按插件仓库的README构建，并将生成的 `.wasm` 或 `.wasm.gz` 复制到宿主插件目录（例如 `dist/plugins`）。配置中的 `[plugins] dir` 指向该目录。更换外部插件后重载插件，更新宿主或嵌入的面板后重启进程。

本地联调独立插件与尚未发布的SDK时，在没有 `go.work` 的插件目录执行 `go work init . ../TuneweaveBot/pluginsdk`。已有工作区用 `go work use ../TuneweaveBot/pluginsdk`。构建前执行 `go list -m -f '{{.Dir}}' github.com/XiaoMengXinX/TuneweaveBot/pluginsdk` 核对实际使用的SDK。独立发布前先推送SDK改动，再在各插件目录执行 `GOWORK=off ./build.sh --check`。三个外部插件的独立构建使用临时模块文件解析一次 `pluginsdk@latest`，测试和构建共用该版本。核对 `dist/version.json` 的 `sdk` 字段。

修改面板后，在已有依赖的环境执行 `(cd web && npm run build)`，再执行 `SKIP_WEB=1 SKIP_PLUGINS=1 bash build.sh` 重新嵌入资源。只修改插件时，替换对应的WASM并重载即可。

## 按改动选择检查

根目录的 `go test ./...` 只覆盖宿主module。SDK和各插件有自己的 `go.mod`，在相应目录运行检查。

```sh
go test ./internal/bot -run 'Login|Fallback'
(cd pluginsdk && go test ./...)
```

内置插件和独立插件的单元测试在各自模块目录执行 `go test ./...`。真实WASM和插件集成验证按对应插件仓库的README执行。修改SDK后先重新构建插件，确保测到新协议。

## 跨平台录音匹配

`internal/bot/fallback.go` 负责检索顺序和时长复核。`fallback_names.go` 按同一ID的多语言元数据核对歌名和艺人，`fallback_release.go` 在搜索署名或版本不完整时读取发行信息。新增匹配规则时同时保留正例和反例，尤其要区分现场版、重制年份和不同合作艺人。搜索缓存按平台、语言和关键词隔离，录音映射按来源ID和目标平台缓存，发行信息按平台、ID和语言缓存，封面只缓存缩略采样。

修改匹配逻辑后可运行 `go test -race ./internal/bot ./internal/tagging -run 'Fallback|Cover'`。联调时分别记录元数据匹配、音频可用性和上传结果，单独统计上游请求错误。

## 性能与并发检查

```sh
go test -race ./internal/bot ./internal/fetch
go test ./internal/plugin ./internal/tagging ./internal/store -run '^$' \
  -bench 'Benchmark(HostResponse|ResizeCover|UserSongs)$' -benchmem -count=3
```

基准分别测量宿主响应编码、封面缩放和个人歌单分页。比较同一台机器、相同Go版本下的结果。`B/op`是单次操作累计分配的字节数，进程峰值还取决于同时运行的任务数和WASM线性内存。

## 联调时如何判断结果

插件联调和真实WASM检查按对应插件仓库的README执行。日志中避免输出Cookie、认证头和临时音频URL。验证完整播放链时，分别确认插件解析得到歌曲与格式、宿主下载器落盘大小与媒体类型、Telegram实际接收文件。云端Bot API上传上限为50 MiB，按写入标签和封面后的大小判断。
