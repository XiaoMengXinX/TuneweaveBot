# 插件开发指南

WASM插件负责链接解析、元数据、音源、搜索、歌词、识曲和平台登录。宿主负责Telegram交互、凭据应用和跨平台匹配。

`internal/plugin` 加载 `.wasm` 或 `.wasm.gz`，维护实例池，限制调用时间和内存，提供HTTP代理、SSRF防护和按插件隔离的KV。它把插件能力包装成
`provider.Provider` / `provider.Recognizer` / `provider.Authenticator`。

插件是独立的 Go module：实现 `pluginsdk` 里的几个接口，用 `pluginsdk.Register` 注册即可，
无需了解宿主内部，也不用自己处理 ABI。

---

## 1. 快速开始

一个能点歌的插件只需要实现 `Match` 和 `Resolve`：

```go
package main

import "github.com/XiaoMengXinX/TuneweaveBot/pluginsdk"

func init() {
	pluginsdk.Register(pluginsdk.Plugin{
		Manifest: pluginsdk.Manifest{
			Name:             "foo",
			DisplayName:      "Foo 音乐",
			Version:          "1.0.0",
			Code:             "foo",
			Commands:         []pluginsdk.Command{{Name: "foo", Description: "使用 Foo 音乐点歌"}},
			HTTPAllowedHosts: []string{"api.foo.example"},
		},
		Provider: provider{},
	})
}

func main() {}

type provider struct{}

// Match 识别文本里的链接或 ID，不属于本平台时返回 nil。
func (provider) Match(c *pluginsdk.Context, text string) (*pluginsdk.Ref, error) { ... }

// Resolve 返回元数据与可下载的音频地址。
func (provider) Resolve(c *pluginsdk.Context, ref pluginsdk.Ref) (*pluginsdk.Track, error) { ... }
```

完整示例见 `plugins/example`，可以整个复制后修改。插件可以放在本仓库，也可以放在自己的仓库：

- 本仓库内：`go.mod` 用 `replace github.com/XiaoMengXinX/TuneweaveBot/pluginsdk => ../../pluginsdk`，
  并执行 `go work use ./plugins/foo`。
- 独立仓库：从示例复制时，先修改 `go.mod` 的module路径并删除示例中SDK的 `require` 和 `replace`，再执行 `go get github.com/XiaoMengXinX/TuneweaveBot/pluginsdk@latest`。该命令将解析出的版本写入 `go.mod`。官方独立插件每次构建自动选择SDK，详见[开发指南](../DEVELOPMENT.md#本地构建)。

在插件模块目录执行下列命令。将宿主可执行文件加入 `PATH`，或把 `TuneweaveBot` 换成实际路径。

```sh
go test ./...                                  # 原生单测，见 §8
CGO_ENABLED=0 GOOS=wasip1 GOARCH=wasm \
  go build -buildmode=c-shared -trimpath -ldflags="-s -w" -o foo.wasm .
TuneweaveBot plugin-call foo.wasm manifest     # 不启动 bot，直接调用一次 action
TuneweaveBot plugin-call foo.wasm provider.resolve '{"ref":{"id":"123"}}'
```

把 `foo.wasm` 放进插件目录后重载，或在面板的插件页用下载地址安装，然后 `/music foo <ID>`。
实现 `Search` 后可用 `/search foo <关键词>`。

---

## 2. 目录与构建

```text
pluginsdk/            插件 SDK（独立 module，封装 ABI 协议）
plugins/netease/      官方网易云插件（provider + recognizer + auth）
plugins/example/      最小 provider 示例
dist/plugins/         构建产物（不进版本库）
plugins/*.wasm[.gz]   默认运行时插件文件
```

```sh
bash build-plugins.sh              # 构建 netease 到 dist/plugins/netease.wasm.gz
NAME=example VERSION_FILE=example.version.json sh build-plugins.sh
```

产物用 gzip 压缩（约为原来的 1/4），宿主加载时解压，未压缩的 `.wasm` 同样可以直接加载；
同一插件只能保留一种格式。脚本在产物目录生成版本文件，`VERSION_FILE` 默认为 `version.json`（版本取自插件 `main.go`
的 `const pluginVersion = "..."`，SHA-256按压缩文件计算）。插件需自行把构建时注入的 `commitSHA`、`buildTime`、`updateURL`、`versionURL` 写入manifest，参见[网易云插件](netease/main.go)。示例插件只在manifest中声明版本，生成的版本文件仅供本地调试。

底层命令：

```sh
CGO_ENABLED=0 GOOS=wasip1 GOARCH=wasm \
  go build -buildmode=c-shared -trimpath -ldflags="-s -w" \
  -o dist/plugins/<name>.wasm ./plugins/<name>
```

文件名（去掉 `.wasm` / `.wasm.gz`）对应配置段 `[plugins.<name>]`，插件通过 manifest 的 `name`
注册为 provider，两者应保持一致（面板安装时按 manifest 的 `name` 命名文件）。
`[plugins.<name>] enabled = false` 的插件不加载。`[plugins] default` 填manifest中的 `name`，留空时按文件名顺序选择第一个已启用的provider。指定的默认音源未启用或不提供provider能力时，宿主记录警告并在本次运行中改用第一个可用的provider，配置保持原值，该插件恢复后重载即重新生效。

启动Bot时插件目录不存在会自动创建。目录为空、插件全部停用或没有provider时宿主照常启动，点歌和搜索提示尚未启用音源插件，其余插件声明的能力照常可用。插件损坏、ABI不兼容、插件名重复或目录无法读取时宿主报错退出。

---

## 3. 运行模型

每个插件有一个常驻实例池，大小取 `[plugins.<name>] instances`（未设置时用
`[plugins] instances`，默认 2），再以 manifest 的 `resources.instances` 为上限，最多 16。
请求中的 `redact_logs: true` 表示宿主会统一脱敏日志。新版SDK连接旧宿主时会隐藏可能包含凭据的诊断消息。插件仍应避免输出完整请求、响应体或凭据。

单次调用的超时取 `[plugins.<name>] call_timeout`，省略时沿用 `[plugins] call_timeout`（默认30秒）。超时从排队开始计算，包含实例初始化和执行时间。若上层请求更早到期，按更早的截止时间执行。

单个实例的内存上限取 `[plugins.<name>] memory_mb`，未设置时用 `[plugins] memory_mb`（默认 128）。

宿主按WASM内容、wazero版本和运行平台将编译结果保存在 `cache/plugin-compiled`，重启或重载时复用。该目录包含可执行代码，只允许宿主写入。每次成功加载后，宿主会清理wazero升级或插件更新、停用、移除后留下的旧缓存。缓存读写失败时，宿主记录警告并直接编译。

宿主在实例分配、扩容和释放时更新每个插件的线性内存计数。`/plugin` 和管理面板读取同一份计数，包含常驻与临时实例，排除预留地址空间、编译缓存和宿主缓冲区。插件内部GC释放对象后，已分配的WASM页仍计入总量，直到实例销毁。

`provider.resolve` 与 `recognizer.recognize` 是重任务，不占用常驻池：每次调用都新建一个
临时实例（执行 `init` 后调用），结束即销毁。全局同时进行的重任务数受 `[download]
concurrency` 限制。这样下载再多也不会挡住搜索、翻页等轻量调用，重任务的峰值内存也随
实例销毁归还。wasm 线性内存只增不减，所以常驻实例的内存涨过初始化后余量的一半时，宿主在调用结束后
把它换成新实例（同样先执行 `init`）。宿主给实例设置 `GOMEMLIMIT` 为上限的四分之三，插件里的
Go runtime 会在接近上限前加紧回收；超出上限的分配会使实例崩溃并被替换。宿主对实例做如下保证：

- **并发**：同一池内的实例并行处理不同调用；池满时调用方排队。
- **自愈**：实例 panic、trap、超时或 OOM 时，宿主丢弃该实例并重建，重建时会重新
  执行 `init`（凭据来源见 §6）。
- **隔离**：KV 与 `config.get` 都按插件名隔离，插件之间互不可见。

因此插件代码应当是**无状态可重入**的：把会话状态放进 KV，而不是包级变量。包级变量
在实例重建后会丢失，只适合放 `Init` 里能重新建立的东西（如 API 客户端）。

---

## 4. ABI v2

SDK 已封装全部协议，写插件不需要读这一节；它面向想了解底层或排查问题的人。

### 导出（插件 → 宿主）

| 导出 | 说明 |
| --- | --- |
| `_initialize` | Go `c-shared` reactor 自带，宿主实例化时调用 |
| `alloc(size u32) -> u32` | 分配并持有内存（SDK 用 map 固定，避免被 GC 回收） |
| `dealloc(ptr u32)` | 释放 `alloc`/`handle` 返回的内存 |
| `handle(reqPtr, reqLen, blobPtr, blobLen u32) -> u64` | 处理一次调用，返回 `ptr \| len<<32` |

Go 的 reactor 模块不会执行 `main()`，所以插件在 `init()` 里调用 `pluginsdk.Register`。

### 导入（宿主 → 插件）

宿主导出模块 `host` 的两个函数：

```text
host.call(namePtr, nameLen, reqPtr, reqLen, blobPtr, blobLen, respPtr, respCap) -> i64
host.read(stream, bufPtr, bufCap) -> i32
```

`host.call` 的返回值：

- `>= 0`：写入 `respPtr` 的字节数
- `-2`：缓冲区不足；宿主从 `respPtr` 开始写入8字节的小端无符号长度。SDK将初始4 KiB缓冲区扩到所需大小，再用 `host.call` 调用 `host.take` 取走暂存的响应
- `-1`：其他错误

`host.read` 把一个 HTTP 响应体读进缓冲区：`> 0` 为读到的字节数，`0` 表示读完，`-1` 表示出错。在 `http.request` 传入 `read_error_codes: true` 后，超时、取消、响应体截断和连接重置分别返回 `-2`、`-3`、`-4`、`-5`。旧宿主仍返回 `-1`。

host 函数**不回调插件的 `alloc`**，缓冲区都由插件预先分配并传入。

### 信封与二进制数据

请求与响应都是 UTF-8 JSON：

```json
{"abi":2,"action":"provider.resolve","payload":{"ref":{"id":"123"}}}
{"ok":true,"data":{"track":{"title":"..."}}}
{"ok":false,"error":{"code":"not_found","message":"song 123"}}
```

二进制数据不进 JSON，作为 blob 原样随调用传递：识曲的音频（宿主 → 插件）、HTTP 请求体、
`media.write` 的分块、`kv.set` 的值（插件 → 宿主）。HTTP 响应体留在宿主，插件通过
`host.read` 按需读取，所以读多大的响应都不会在插件内存里多放一份。

错误码：`no_result`、`unsupported`、`auth_required`、`rate_limited`、`not_found`、
`invalid_request`、`internal`，对应 `pluginsdk.Code*` 常量。宿主据此映射用户文案，`message`
只写日志不直接展示。用 `pluginsdk.Fail(code, message)` 构造。

---

## 5. 能力与接口

`pluginsdk.Plugin` 的字段决定插件声明的能力，SDK 据此生成 manifest 的 `capabilities`：

| 字段 | 接口 | 能力 |
| --- | --- | --- |
| `Provider` | `Provider`：`Match`、`Resolve` | provider |
| `Recognizer` | `Recognizer`：`Recognize` | recognizer |
| `Auth` | `Authenticator`：`Status`、`Begin`、`Apply` | auth |
| `Manifest.Media = true` | 使用 `Context.OpenMedia` / `DownloadToScratch` | media（见 §9） |

能力相互独立，插件可以只声明其中一部分。`Init` 可选，在每个实例创建时
调用一次，参数 `credential` 为当前凭据，缺省为空。

`Provider` 的值还可以实现下面的可选接口，没实现的 action 由 SDK 返回 `unsupported`：

| 接口 | 方法 | 说明 |
| --- | --- | --- |
| `Searcher` | `Search(c, keyword, limit, offset)` | `/search` 与面板搜索 |
| `LocalizedSearcher` | `SearchLocale(c, keyword, limit, offset, locale)` | 按指定语言搜索，返回类型同 `Search` |
| `RecordingProvider` | `Recording(c, ref, locale)` | 按ID核对录音信息，返回类型同 `Metadata` |
| `ReleaseProvider` | `Release(c, ref, locale)` | 按ID获取发行方署名、日期和封面，返回 `*Track` 和 `error` |
| `LyricsProvider` | `Lyrics(c, ref)` | 歌词 |
| `MetadataProvider` | `Metadata(c, ref)` | 只取展示用元数据 |
| `Canonicalizer` | `Canonicalize(c, ref)` | 把节目、电台等子资源归一成可缓存的歌曲 `ref`，未实现时原样返回 |

`Auth` 的值按登录方式另外实现 `AuthPoller`（`Poll`，二维码与链接登录）或 `AuthSubmitter`
（`Submit`，token 登录），见 §6。

- `Match`：宿主自动识别消息时只处理含 `://` 或 `.` 的候选文本。点歌命令还会传入ID或关键词。除短链跳转外，只做本地解析。无法识别时返回 `nil, nil`。
- `AutomaticMatcher`：普通消息自动点歌时，宿主在 `provider.match` 传入 `mode: "auto"`。实现 `MatchAutomatic` 的插件可查询平台分类，返回 `nil, nil` 时静默跳过。命令、主动引用和未实现该接口的插件继续使用 `Match`。
- `Resolve`：返回元数据与可下载音频。没有音频时把元数据和 `*pluginsdk.NoAudio` 一起返回：
  `return track, &pluginsdk.NoAudio{Reason: "无版权或已下架"}`。`Reason` 是给用户看的原因，
  宿主原样展示，空时显示通用提示。
- `Metadata`：用于 Guest Mode 等只需要展示信息的场景。未实现时宿主回退到 `Resolve`；
  `Resolve` 代价高（如需下载解密）的插件应当实现它。

`provider.search` 调用 `Search`。`provider.search_locale` 通过 `locale` 指定语言并调用 `SearchLocale`，语言只对本次请求和对应分页生效。`provider.recording` 接收 `ref` 和 `locale`，返回同一ID的 `track`。语言使用BCP 47标签，空字符串表示默认语言。

`provider.release` 同样接收 `ref` 和 `locale`，返回的 `track` 需包含相同的 `provider` 和 `id`、带版本的歌名、艺人列表及毫秒时长。有发行日期时将 `YYYY-MM-DD` 写入 `extra.release_date`，有封面时在 `cover_url` 提供小尺寸缩略图。以上接口均为可选接口，缺少实现时SDK返回 `unsupported`。核对录音只读元数据，不调用 `Resolve`。

对应的 action 名（`plugin-call` 与 `plugintest` 里使用）：`manifest`、`init`、
`provider.match`、`provider.canonicalize`、`provider.resolve`、`provider.metadata`、`provider.recording`、`provider.release`、
`provider.search`、`provider.search_locale`、`provider.lyrics`、`recognizer.recognize`、`auth.status`、`auth.begin`、
`auth.poll`、`auth.submit`、`auth.apply`。

### Manifest

manifest 用 `pluginsdk.Manifest` 填写，`abi` 与 `capabilities` 由 SDK 生成。序列化后的样子：

```json
{
  "name": "example",
  "display_name": "示例音乐",
  "version": "1.0.0",
  "commit": "9620876...",
  "build_time": "2026-11-03T01:40:00Z",
  "update_url": "https://github.com/<owner>/<repo>/releases/download/plugin/example.wasm.gz",
  "version_url": "https://github.com/<owner>/<repo>/releases/download/plugin/version.json",
  "abi": 2,
  "panic_code": true,
  "code": "ex",
  "capabilities": ["provider", "recognizer", "auth"],
  "auth_required": false,
  "auth_notify": false,
  "default_tag_format": "id3",
  "commands": [
    {"name": "example", "description": "示例 provider 点歌"},
    {"name": "program", "description": "按节目 ID 点歌", "type": "template",
     "template": "https://example.com/program?id={args}"}
  ],
  "resources": {"instances": 1},
  "http_allowed_hosts": ["example.com"],
  "link_hosts": ["example.com"],
  "credential_keys": ["token", "expired"],
  "config_schema": [
    {"key": "timeout", "type": "int", "default": 20, "comment": "请求超时秒数"}
  ]
}
```

- `name`：`^[a-z0-9][a-z0-9_-]{0,31}$`，用于 `[plugins] default` 与 `/search <name>`。配置段按插件文件名确定
- `code`：`^[a-z0-9]{1,8}$`，用于 Telegram 回调/start 参数（`code_base64url(id)`）
- `commit` / `build_time`：可选，构建所用的 git commit 与构建时间（RFC 3339），显示在
  `/status`。通常用 `-ldflags "-X main.commitSHA=... -X main.buildTime=..."` 在构建时注入，
  `build-plugins.sh` 已自动注入
- `update_url` / `version_url`：可选，须同时声明。最新 wasm 与 `version.json`
  的下载地址。宿主先比较点分数字版本号，相同或无法比较时再比较双方的RFC 3339构建时间。
  替换前，宿主核对新插件的 `name` 与已加载的插件一致，`version`、`build_time` 与 `version.json` 一致。提供 `sha256` 时，宿主按下载文件的原始字节校验。`commit` 和独立构建的 `sdk` 用于追溯构建来源。更新沿用原文件格式（`.wasm` 或 `.wasm.gz`），旧文件备份为同名 `.bak`，新版本加载失败时自动回滚。
  `build-plugins.sh` 在设置 `RELEASE_URL` 时注入（`$RELEASE_URL/<name>.wasm.gz` 与
  `$RELEASE_URL/version.json`），发布工作流会传入本仓库 `plugin` release 的地址；本地构建不注入，
  因而不参与自动更新
- `commands.type`：`provider`（默认，参数交给该插件）或 `template`（`{args}` 替换后生成链接再解析）
- `http_allowed_hosts`：为空表示禁止一切 HTTP；支持 `*.example.com` 通配
- `link_hosts`：`provider.match` 能识别的链接域名（子串匹配）。声明后，像链接的文本只有
  包含其中某个域名时才会调用该插件的 `provider.match`；纯 ID 等不像链接的文本不受影响。
  不声明时跳过域名预筛
- `auth_fallback`：登录失效时接替搜索和点歌的插件名，填写manifest的 `name`。
- `resources.instances`：插件支持的最大实例数，运维配置超过它时按它截断

### config_schema

声明该插件 `[plugins.<name>]` 段支持的配置项，宿主用它：

- `./TuneweaveBot gen-config` 生成带注释的配置模板；
- 启动时检测配置缺失的字段并补全（终端会询问，非终端自动补全）。

字段：`key`（`^[a-z0-9][a-z0-9_]*$`）、`type`（`string`/`int`/`bool`）、
`default`（可选，类型须与 `type` 一致）、`comment`（可选注释）、`secret`
（可选，true 时模板只写键名+空值，不写默认值）。`enabled`、`auth_check`、`auth_notify`、`instances`、`call_timeout`、`memory_mb`、`proxy`、`github_token` 由宿主
解释，不能用作配置项的 `key`。宿主不校验配置项的业务语义，那是插件在 `Init` 里的事
（例如音质枚举、降级逻辑）。插件用 `c.Config(&cfg)` 读取自己的配置段。

### Track / Ref

`pluginsdk.Ref`、`Track`、`TrackSummary` 的字段与宿主 `internal/provider/types.go` 一致。`ref.page_url` / `ref.share_text` 在没有额外 RPC 时提供展示链接，`track` 中的
同名字段优先。`track.bit_rate` 单位为 bps。`Track.Size` 填音源的准确字节数，未知时留零。云端Bot API模式会在下载前检查大小，并在写完标签后复核。

`Canonicalize` 查询详情后，可将后续解析需要的少量元数据放入 `Ref.ResolveData`（JSON字段 `resolve_data`，类型为字符串）。宿主在同一次请求中把它传给 `Metadata` 或 `Resolve`，缓存键仍为平台和规范歌曲ID。插件应校验对应的歌曲ID，字段缺失时按需查询。不要在其中存放凭据，也不要把临时数据带入返回的 `Track` 或 `TrackSummary`。

插件可在 `Track.Extra["cover_fallback_url"]` 中提供原尺寸封面地址。下载 `Track.CoverURL` 返回HTTP 404时，宿主尝试该备用地址。遇到网络超时、连接重置或响应中断时，宿主重试原请求。封面最多补一次下载，与首次请求共用超时预算和大小限制。旧宿主忽略此字段。

音频下载返回HTTP 403且还有重试次数时，宿主会重新调用一次 `Resolve`。插件可在 `Track.Extra["retry_resolve_data"]` 中返回供本次重试使用的字符串。宿主仅在重新解析时用该非空值替换 `Ref.ResolveData`，否则保留原值。插件可用歌曲ID和候选标识跳过上次失败的音源。该字段不得包含凭据或媒体直链。旧宿主忽略此字段。

`Track.TagFormat` 可选 `TagFormatNetease163Key`、`TagFormatID3` 或空（不写标签）。`id3` 是通用格式，
宿主按文件类型写成 ID3（mp3）、Vorbis comment（flac）或 iTunes ilst（m4a/mp4），封面由宿主
下载并嵌入。此时 `Track.TagPayload` 填 `pluginsdk.Tags`，序列化后的结构：

```json
{
  "title": "...", "artists": ["..."], "album": "...",
  "album_artists": ["..."], "date": "2024-05-01",
  "track_number": 3, "track_total": 12, "disc_number": 1, "disc_total": 1,
  "composers": ["..."], "copyright": "℗ 2024 ...",
  "custom": {"ISRC": "...", "label": "..."}
}
```

除 `title`/`artists`/`album` 外均可省略；`custom` 写成 TXXX、同名 Vorbis 字段或
`----:com.apple.iTunes:<key>`。

---

## 6. 登录（auth）

宿主把登录抽象成多态流程，由 `Begin` 返回的 `AuthChallenge.Type` 决定交互方式：

| `Type` | 交互 | 需要实现 |
| --- | --- | --- |
| `AuthQR` | `Content` 可传扫码文本或 `data:image/png;base64,...` 原图，宿主轮询 `Poll` | `Authenticator` + `AuthPoller` |
| `AuthLink` | 宿主提供授权链接，Telegram同时展示二维码，轮询 `Poll` | `Authenticator` + `AuthPoller` |
| `AuthToken` | 宿主提示用户回复消息发送 token，收到后调 `Submit` | `Authenticator` + `AuthSubmitter` |

`/login` 从已启用且支持登录的插件中选择平台。`/login <provider>` 用默认交互；`/login <provider> token` 请求 token 交互（`Begin` 的 `mode`
为 `"token"`）。一个插件可同时支持多种方式：按 `mode` 在 `Begin` 里返回不同的 `Type`。

- `auth_check` 默认开启。宿主在启动时、开启检测时和每30分钟调用 `Status`。网络错误直接返回 error，宿主保留上次结果。只有确认未登录时才返回 `Authenticated: false`。
- `Manifest.AuthRequired` 只决定未登录时是否暂停该插件的新下载。支持匿名访问的插件需要自行处理过期凭据。
- `Manifest.AuthNotify` 是ABI v2的可选字段，类型为`*bool`。设为`new(false)`默认关闭管理员提醒，设为`new(true)`默认开启。值为`nil`时SDK省略`auth_notify`字段。
  - 启动和重载时，宿主优先使用插件配置段里的`auth_notify`，未配置时采用插件声明。两者都省略时开启提醒。
  - 开启后，宿主在确认未登录时通知管理员，之后每2小时提醒一次，直到恢复登录。
- `Manifest.AuthFallback` 可指定一个备用 provider 的名称。登录失效后，宿主把关键词搜索转到该平台。按ID点歌时，原插件须能在未登录时返回歌名、艺人和时长。每次点歌只切换一次，上传缓存按实际来源存储。
  - 宿主先查完整标题，双语标题还可拆分为译名和原名检索。未匹配时，根据歌名、艺人或首条时长相符的候选选择 `zh-TW`、`ja` 或 `ko`，重新获取原曲的本地化信息，先核对已有候选，仍未命中时再按该语言搜索。最后按相同步骤尝试 `en`。备用插件可在配置中声明非敏感字符串字段 `language` 表示默认搜索语言，宿主根据实际配置或字段默认值判断语言，跳过语言和关键词均相同的搜索。原插件缺少本地化录音信息时沿用原始歌名和艺人。
  - 比对时忽略大小写、空白和标点，合并标题里的合作艺人，核对完整署名，顺序可不同。保留Live、Remix等版本标记。优先选择时差在1秒内的候选，其次比较完整歌名和时差。时差超过1秒且不超过3秒时，可用备用插件的 `Recording` 复核，时差仍超过1秒时可进一步核对发行信息。
  - 搜索结果省略署名或重制年份时，用发行说明核对版本和艺人。发行时长相差超过1秒、最多3秒时，须同时匹配发行日期和封面。若一方列出组合及成员、另一方只列组合，须核对组合简称、完整歌名、发行日期和封面，时差限1秒。Spotify只显示前10位艺人且顺序吻合，或乐队名仅相差冠词时，额外比对封面。双方都有发行日期时，日期也须一致。
  - 成功的录音映射在内存中保留1小时，最多256条。原曲和备用平台共同决定缓存键，`ResolveData` 只在当前请求内使用。
- `AuthChallenge.ExpiresIn` 指定二维码或链接的有效秒数，默认180秒。
- `Poll`（二维码、链接）返回 `AuthState`。等待确认时使用 `AuthWaiting` 或 `AuthScanned`，成功时返回 `AuthSuccess`，过期时返回 `AuthExpired`。确认后需要重新登录时，返回 `CodeAuthRequired` 结束轮询，避免重复兑换一次性票据。
- `Submit`（token）返回同样的 `AuthState`。凭据无效时返回 `AuthExpired`。
- 成功时填 `Credential` 和可选的 `Nickname`。宿主忽略旧版 `Persist` 字段。仅依赖 `Persist` 的旧插件需要在 `Apply` 中写入KV，才能在重启后恢复登录。
- 支持退出登录的插件在 `Manifest.CredentialKeys` 中声明登录相关的KV键。例如 `[]string{"cookie", "expired"}` 的首项存放主凭据，其余项是本次会话的关联数据。只列出需要在退出时清除的键。
- `Apply` 在已有调用结束后独占插件，更新实例内存并将规范化的凭据写到主键。所有常驻实例的KV写入在同一事务中提交。任一实例失败时宿主回滚并丢弃本轮实例。宿主每次创建实例时都从主键读取最新值交给 `Init`。未声明主键的插件沿用进程内广播，负责自行从KV恢复。
- 读取manifest期间，宿主提供空配置并禁止访问KV。主键名也用于读取旧配置，匹配时忽略大小写。宿主从配置模板及 `config.get` 中排除该字段。数据库中没有主键且旧配置有值时，宿主在全部插件初始化和注册校验完成后，通过 `Apply` 将旧凭据导入所有常驻实例。各插件的导入在同一事务中完成。插件应支持空凭据初始化。
- 退出登录时宿主独占插件，在同一事务内将主键设为空值、删除其余登录键，随后释放常驻实例。主键留空可阻止旧配置再次导入。

---

## 7. 宿主能力

宿主能力都通过 `*pluginsdk.Context` 使用：

| 方法 | 说明 |
| --- | --- |
| `c.Log(level, message)` | level 为 `LevelDebug`/`LevelInfo`/`LevelWarn`/`LevelError`，宿主带上 `plugin=<name>` 字段 |
| `c.Deadline()` | 返回本次宿主调用的截止时间和是否设置。旧宿主未提供截止时间时，第二个返回值为 `false`。 |
| `c.CallContext()` | 返回带有本次调用截止时间的Go context和取消函数。每次动作单独获取，用完调用`cancel()`。旧宿主下仅支持主动取消。 |
| `c.Remaining()` | 返回剩余时长和截止时间是否已设置。已到期返回`0, true`，旧宿主未提供时返回`0, false`。 |
| `c.Config(&v)` | 把该插件的 `[plugins.<name>]` 段解码到 `v`（不含宿主解释的 `enabled`/`auth_check`/`auth_notify`/`instances`/`call_timeout`/`memory_mb`/`proxy`/`github_token`） |
| `c.KVGet/KVSet/KVDelete/KVList` | 按插件隔离的 KV（SQLite），保存 cookie/token 等 |
| `c.KVCompareAndSwapMany(changes)` | `c.CanBatchKV`为真时，原子比较并更新本插件的多个键。任一旧值不匹配则返回false并保留全部原值。`KVChange`的Old和Value用nil表示键不存在，空字节串表示键存在且值为空。 |
| `c.KVCompareAndSwap(key, old, value)` | 当前值与 old 一致时原子更新，old 为 nil 时仅创建不存在的键。宿主须支持 `kv.cas` |
| `pluginsdk.NewHTTPClient()` | 经宿主发请求的 `*http.Client`。共享客户端在发送时取当前动作与请求中较早的截止时间。 |
| `c.ProbeMedia(url)` | `c.CanProbeMedia`为真时，按下载器的网络策略读取文件头。返回HTTP状态码和成功响应的前64字节，供插件确认媒体格式。 |
| `c.OpenMedia` / `c.DownloadToScratch` | 把插件生成的大音频流式落盘（需 `Manifest.Media`），见 §9 |

媒体探测通过`Manifest.MediaProbeHosts`单独声明目标主机，支持`*.example.com`。宿主只发起不带凭据的HTTPS Range GET，禁止自定义端口和用户信息。重定向每一跳都要通过探测域名和下载网络策略校验，跳转时移除`Referer`。整个探测共用5秒时限，最多发起10次请求。探测不会授予常规HTTP访问权限。旧版ABI v2宿主或未声明探测域名时，`c.CanProbeMedia`为假。原生测试可通过`plugintest.Host.ProbeMedia`模拟探测。

时间与随机数直接用标准库（`time.Now`、`crypto/rand`），宿主已为沙箱接上真实时钟与熵源。

`[log] level = "debug"` 时，宿主还会记录每次插件调用（action、常驻/临时实例、耗时、错误）
以及插件发出的每个 HTTP 请求和下载（方法、不含 query 的地址、状态码、大小、耗时）。插件自己的
debug 日志不要写入 cookie、token 等凭据内容。

`pluginsdk.NewHTTPClient()` 的用法与普通 `*http.Client` 相同，依赖 `net/http` 的第三方库
（如 `Music163Api-Go`）几乎可以原样跑在插件里。响应体是流式的：`resp.Body` 读多少，宿主才
传多少，读完或 `Close` 后释放；没关闭的响应体在本次插件调用结束时由宿主关闭。

HTTP 约定：

- 只允许 http/https；默认拒绝环回、私网、链路本地地址（宿主可配置）
- 只允许 `http_allowed_hosts` 列出的 host
- 宿主不跟随重定向，3xx 原样交回，由插件的 `http.Client` 按标准库规则跟随，每一跳都受上述限制
- 4xx/5xx 作为正常响应返回，只有传输错误才是 error
- `resp.Header` 保留多值响应头，`Set-Cookie` 等重复头可通过 `resp.Header.Values(name)` 逐条读取。插件应自行按域名、路径、过期时间和字段白名单校验后再合并
- 请求的 `context` 截止时间会作为超时传给宿主
- 单个响应体有大小上限（`[plugins] http_max_bytes`，默认 16MB），读到超过上限时报错
- 代理由宿主应用：`[plugins.<name>] proxy` 只作用于该插件的这些请求，未设置时用
  `[plugins] proxy`，插件无需关心

---

## 8. 测试与开发建议

`pluginsdk/plugintest` 提供一个假宿主，插件 module 用原生 `go test` 就能测完整的调用路径，
不需要构建 wasm，也不需要运行 bot：

```go
func TestResolve(t *testing.T) {
	host := plugintest.New(t)
	host.Config = map[string]any{"level": "hires"} // [plugins.<name>] 段
	host.Transport = fakePlatform                  // http.RoundTripper，伪造平台接口的响应

	// 与宿主一样先 init，再调用其他 action
	if err := host.Call("init", nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	var out struct{ Track pluginsdk.Track }
	if err := host.Call("provider.resolve", map[string]any{"ref": map[string]string{"id": "123"}}, nil, &out); err != nil {
		t.Fatal(err)
	}
}
```

`host.Call` 走的是与真实宿主相同的信封与分发逻辑；`host.KV`、`host.Logs`、`host.Media`
可以预置或断言。纯逻辑（链接解析、字段映射）仍建议写成不依赖
`Context` 的函数直接测。真实的 wasm 用 `TuneweaveBot plugin-call` 试跑（KV 在内存中，
调用结束即丢弃；`-config` 传配置，`-blob` 传识曲音频等二进制）。

1. **无状态**：会话态放 KV，不要放包级变量（实例重建会丢）。
2. **链接匹配**：声明 `LinkHosts`，避免无关链接占用常驻实例。
3. **错误要分类**：用 `pluginsdk.Fail` 返回恰当的错误码，宿主据此给用户文案；其他 error
   一律按 `internal` 处理。
4. **panic 安全**：SDK在manifest中声明 `panic_code: true`，捕获panic后返回专用错误码 `panic`。宿主丢弃该实例，下次取用时重建。旧版插件未声明此字段时，宿主也会丢弃返回 `internal` 的实例。

---

## 9. 数据面较大的平台（下载即解密）

有些平台的音频是加密流，需要先取密钥再解密。宿主对加密一无所知，
所以解密必须在插件内完成；解密后的整轨可达几十 MB，需要流式交给宿主。

做法是用 **media 能力**：插件设置 `Manifest.Media = true`，自己完成解密，然后用
`c.OpenMedia(ext)` 向宿主申请一个写入会话，分块 `sink.Write(chunk)` 把解密字节流式交给
宿主落盘，`sink.Close()` 结束；最后把 `Track.AudioURL` 填成 `sink.Ref()`。宿主直接使用
已落盘的文件，跳过 URL 下载与校验。失败时 `sink.Abort()` 让宿主删除半成品。

密文本身也可以交给宿主下载：`c.DownloadToScratch(url, opts)` 用宿主的多线程
下载器把文件落到沙箱内可写的 `/scratch`，并把进度（附 `opts.Title/Album`）实时显示在
状态消息里。该文件只在本次调用内有效，调用结束后宿主会删除。插件自己的临时文件也应
写在 `/scratch` 下。单个媒体文件（`media.write` 累计或 `media.download`）上限 2 GiB。

这样平台专属的取密钥/解密逻辑全在插件里，宿主只提供“把字节写到文件”这个中立原语，
依然不认识任何具体平台。解密应从 `/scratch` 文件按分片流式读写（如分片 MP4 逐个
moof+mdat 处理），实例内存只取决于单个分片大小，与音轨时长无关，默认
`memory_mb = 128` 即可。

解密往往还要一个密钥或设备文件。宿主将 `[plugins] fs_dir` 只读挂载到沙箱根目录。插件用
`os.ReadFile` 读取相对路径。`fs_dir` 留空时，插件仍可使用共享的临时目录 `/scratch`。设备文件由 operator 放进 `fs_dir`，不随插件分发。

---

## 10. 安全边界

插件是半可信代码，运行在 wazero 沙箱中，只能通过宿主导出的能力访问外部世界。宿主
限制 HTTP 目标、响应大小、内存与调用时长。插件返回的 `audio_url` / `cover_url` 在
下载前也会做 scheme 与私网检查（可用 `[plugins] allow_private_networks` 放开，仅供
本地测试）。宿主不内置任何平台实现，默认 provider 由 `[plugins] default` 指定或自动选择。

`[plugins] fs_dir` 把一个目录**只读**挂进所有插件的沙箱（默认不挂）。所有插件共享
一个可写的 `/scratch` 挂载，用于单次调用内的临时文件，宿主启动时会清空它。只读挂载仍可能被相对路径 `../../` 越界读取 `fs_dir` 之上的文件，所以只在
该目录放插件该看到的文件，不要指向家目录或仓库根。
