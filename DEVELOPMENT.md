# TuneweaveBot开发指南

## 代码入口

| 改动 | 入口 | 需要一起核对 |
| --- | --- | --- |
| 插件加载和调用 | `internal/plugin`、`pluginsdk` | [ABI、实例池和宿主能力](plugins/README.md) |
| 登录和配置 | `internal/auth`、`internal/config`、`internal/bot/handlers_login.go`、`internal/bot/cookie_watch.go` | 配置模板、登录检测和提醒开关、凭据持久化 |
| 点歌和备用音源 | `internal/bot/fallback.go`、`internal/provider` | 实际来源、缓存键、下载与上传结果 |
| 管理面板 | `web/src`、`internal/bot/webapp_login.go` | API类型、中文和英文文案、嵌入资源 |

## 本地构建

使用Go 1.27.5+和Node.js 22.12+。从主仓库执行 `bash build.sh` 构建宿主、面板和内置插件。配置和启动方式见[项目README](README.md)。

将三个独立插件仓库与主仓库放在同一级，在 `[plugins]` 下设置 `dir = "dist/plugins"`。从主仓库执行以下命令，确保插件目录中每个插件只保留一种格式。

```sh
(
  set -e
  bash build.sh
  for repo in ../TuneweaveBot-QQMusic ../TuneweaveBot-Spotify ../TuneweaveBot-YouTubeMusic; do
    (cd "$repo" && ./build.sh)
    cp "$repo"/dist/*.wasm.gz dist/plugins/
  done
)
```

更换插件后执行 `/reload`，更新宿主或嵌入的面板后重启进程。若已有的本地 `go.work` 声明的Go版本低于模块要求，在插件目录执行 `go work edit -go=1.27.5`。

本地联调独立插件与尚未发布的SDK时，在没有 `go.work` 的插件目录执行 `go work init . ../TuneweaveBot/pluginsdk`。已有工作区用 `go work use ../TuneweaveBot/pluginsdk`。构建前执行 `go list -m -f '{{.Dir}}' github.com/XiaoMengXinX/TuneweaveBot/pluginsdk` 核对实际使用的SDK。

独立发布前先推送SDK改动，再在各插件目录执行 `GOWORK=off ./build.sh --check`。三个外部插件的独立构建使用临时模块文件解析一次 `pluginsdk@latest`，测试和构建共用该版本。独立构建需要Git和上游仓库的网络访问权限。用 `dist/version.json` 的 `sdk` 字段核对实际版本，同一标签在不同时间重新构建可能选中不同的SDK。直接执行 `go test` 时，Go按当前工作区或 `go.mod` 解析依赖。

修改面板后，在已有依赖的环境执行 `(cd web && npm run build)`，再执行 `SKIP_WEB=1 SKIP_PLUGINS=1 bash build.sh` 重新嵌入资源。只修改插件时，替换对应的WASM并重载即可。

## 主程序更新

官方Release工作流向二进制写入仓库名和版本，校验Go构建信息中的模块版本与标签一致。Docker和本地构建只检查插件。定时检查（`[bot] update_cron`）、`/checkupdate` 和面板共用检查逻辑。定时任务只通知管理员。主程序更新按钮绑定检查时的版本、附件和SHA256，24小时内有效，使用一次或重载后失效。

启动和重载时会将旧的 `[plugins] update_cron` 迁到 `[bot]`，两处都有时以 `[bot]` 为准。配置文件只读时，迁移仅在内存中生效。使用环境变量的部署需改用 `TUNEWEAVE_BOT_UPDATE_CRON`。

`internal/selfupdate` 通过GitHub Releases API读取最新正式版，按当前系统和架构选择附件。管理员确认后才下载，核对长度、SHA256、Go命令路径、版本和目标平台。程序目录只应允许可信用户写入。下载完成后沿用重载流程，等待任务结束并关闭数据库、插件和面板。等待超时则放弃本次更新。

Linux和macOS在同目录创建硬链接备份，原子替换后执行 `exec`。Windows先移动运行中的程序，再将新文件改为原名，启动新进程后退出旧进程。系统拒绝启动时尝试恢复原文件。新程序启动后的运行错误需手动处理，回退前先核对数据库和配置兼容性。

## 按改动选择检查

根目录的 `go test ./...` 只覆盖宿主module。SDK和各插件有自己的 `go.mod`，在相应目录运行检查。

```sh
go test ./internal/bot -run 'Login|Fallback'
(cd pluginsdk && go test ./...)
```

内置插件和独立插件的单元测试在各自模块目录执行 `go test ./...`。真实WASM和插件集成验证按对应插件仓库的README执行。修改SDK后先重新构建插件，确保测到新协议。

### 依赖检查

在对应的Go模块目录执行 `go list -m -u all` 查看可用版本。用 `govulncheck ./...` 检查宿主，插件按目标平台执行 `GOOS=wasip1 GOARCH=wasm govulncheck ./...`。源码检查使用当前Go工具链，核对发布包时用 `go version <文件>` 查看实际编译版本，再执行 `govulncheck -mode binary <文件>`。二进制扫描依据符号匹配，需结合调用路径判断影响。

面板和Worker分别维护锁文件。在 `web/` 和 `worker/` 中分别执行 `npm outdated --package-lock-only` 和 `npm audit --package-lock-only`。若镜像不提供审计接口，可为审计命令指定 `--registry=https://registry.npmjs.org`。

## 临时文件清理

每个运行中的Bot应使用独立的 `cache/`。启动和重载时会清理上次遗留的 `song-<数字>` 任务目录、临时封面和下载中间文件。插件临时目录和WASM编译缓存由插件运行时管理。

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
