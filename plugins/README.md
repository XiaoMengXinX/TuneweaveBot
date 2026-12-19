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
- 独立仓库：`go get github.com/XiaoMengXinX/TuneweaveBot/pluginsdk@<commit>`，无需 clone 本仓库。

构建、测试与试跑：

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
plugins/*.wasm[.gz]   运行时加载目录（不进版本库）
```

```sh
bash build-plugins.sh              # 构建 netease 到 dist/plugins/netease.wasm.gz
NAME=example VERSION_FILE=example.version.json sh build-plugins.sh
```

产物用 gzip 压缩（约为原来的 1/4），宿主加载时解压，未压缩的 `.wasm` 同样可以直接加载；
同一插件只能保留一种格式。脚本在产物目录生成版本文件，`VERSION_FILE` 默认为 `version.json`（版本取自插件 `main.go`
的 `pluginVersion`，sha256 按压缩文件计算），并把 commit 与构建时间注入 manifest。

底层命令：

```sh
CGO_ENABLED=0 GOOS=wasip1 GOARCH=wasm \
  go build -buildmode=c-shared -trimpath -ldflags="-s -w" \
  -o dist/plugins/<name>.wasm ./plugins/<name>
```

文件名（去掉 `.wasm` / `.wasm.gz`）对应配置段 `[plugins.<name>]`，插件通过 manifest 的 `name`
注册为 provider，两者应保持一致（面板安装时按 manifest 的 `name` 命名文件）。
`[plugins.<name>] enabled = false` 的插件不加载。默认 provider 缺失或没有已启用的插件时宿主拒绝启动。

---

## 3. 运行模型

每个插件有一个常驻实例池，大小取 `[plugins.<name>] instances`（未设置时用
`[plugins] instances`，默认 2），再以 manifest 的 `resources.instances` 为上限，最多 16。
单个实例的内存上限取 `[plugins.<name>] memory_mb`，未设置时用 `[plugins] memory_mb`（默认 128）。

`provider.resolve` 与 `recognizer.recognize` 是重任务，不占用常驻池：每次调用都新建一个
临时实例（执行 `init` 后调用），结束即销毁。全局同时进行的重任务数受 `[download]
concurrency` 限制。这样下载再多也不会挡住搜索、翻页等轻量调用，重任务的峰值内存也随
实例销毁归还。wasm 线性内存只增不减，所以常驻实例的内存涨过初始化后余量的一半时，宿主在调用结束后
把它换成新实例（同样先执行 `init`）。宿主给实例设置 `GOMEMLIMIT` 为上限的四分之三，插件里的
Go runtime 会在接近上限前加紧回收；超出上限的分配会使实例崩溃并被替换。宿主对实例做如下保证：

- **并发**：同一池内的实例并行处理不同调用；池满时调用方排队。
- **自愈**：实例 panic、trap、超时或 OOM 时，宿主丢弃该实例并重建，重建时会重新
  执行 `init`（并重放最近一次登录凭据，见 §6）。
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
- `-2`：缓冲区不足；宿主在 `respPtr` 前 8 字节写入所需大小，插件扩容后用 `host.take` 取走
- `-1`：其他错误

`host.read` 把一个 HTTP 响应体读进缓冲区：`> 0` 为读到的字节数，`0` 表示读完，`-1` 表示出错。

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

能力相互独立，只有**默认 provider** 必须具备 `provider` 能力。`Init` 可选，在每个实例创建时
调用一次，参数 `credential` 是最近一次登录得到的凭据（没有时为空）。

`Provider` 的值还可以实现下面的可选接口，没实现的 action 由 SDK 返回 `unsupported`：

| 接口 | 方法 | 说明 |
| --- | --- | --- |
| `Searcher` | `Search(c, keyword, limit, offset)` | `/search` 与面板搜索 |
| `LyricsProvider` | `Lyrics(c, ref)` | 歌词 |
| `MetadataProvider` | `Metadata(c, ref)` | 只取展示用元数据 |
| `Canonicalizer` | `Canonicalize(c, ref)` | 把节目、电台等子资源归一成可缓存的歌曲 `ref`，未实现时原样返回 |

`Auth` 的值按登录方式另外实现 `AuthPoller`（`Poll`，二维码与链接登录）或 `AuthSubmitter`
（`Submit`，token 登录），见 §6。

- `Match`：**在每条消息上调用**，只做本地解析（识别链接/ID），不得做重网络请求
  （短链跳转除外）。无法识别时返回 `nil, nil`。
- `Resolve`：返回元数据与可下载音频。没有音频时把元数据和 `*pluginsdk.NoAudio` 一起返回：
  `return track, &pluginsdk.NoAudio{Reason: "无版权或已下架"}`。`Reason` 是给用户看的原因，
  宿主原样展示，空时显示通用提示。
- `Metadata`：用于 Guest Mode 等只需要展示信息的场景。未实现时宿主回退到 `Resolve`；
  `Resolve` 代价高（如需下载解密）的插件应当实现它。

对应的 action 名（`plugin-call` 与 `plugintest` 里使用）：`manifest`、`init`、
`provider.match`、`provider.canonicalize`、`provider.resolve`、`provider.metadata`、
`provider.search`、`provider.lyrics`、`recognizer.recognize`、`auth.status`、`auth.begin`、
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
  "code": "ex",
  "capabilities": ["provider", "recognizer", "auth"],
  "auth_required": false,
  "default_tag_format": "id3",
  "commands": [
    {"name": "example", "description": "示例 provider 点歌"},
    {"name": "program", "description": "按节目 ID 点歌", "type": "template",
     "template": "https://example.com/program?id={args}"}
  ],
  "resources": {"instances": 1},
  "http_allowed_hosts": ["example.com"],
  "link_hosts": ["example.com"],
  "config_schema": [
    {"key": "token", "type": "string", "default": "", "secret": true,
     "comment": "登录凭据，可用 /login 获取"}
  ]
}
```

- `name`：`^[a-z0-9][a-z0-9_-]{0,31}$`，用于 `[plugins.<name>]`、`[plugins] default` 与 `/search <name>`
- `code`：`^[a-z0-9]{1,8}$`，用于 Telegram 回调/start 参数（`code_base64url(id)`）
- `commit` / `build_time`：可选，构建所用的 git commit 与构建时间（RFC 3339），显示在
  `/status`。通常用 `-ldflags "-X main.commitSHA=... -X main.buildTime=..."` 在构建时注入，
  `build-plugins.sh` 已自动注入
- `update_url` / `version_url`：可选，须同时声明。最新 wasm 与 `version.json`
  （`{"version", "build_time", "commit", "sha256"}`）的下载地址，宿主据此检查和应用更新：
  远端版本号更大时提示，版本号相同或无法按数字比较时比较构建时间；替换前校验 sha256，以及新 wasm 的 name、version、
  build_time 与 `version.json` 一致。更新沿用原文件格式（`.wasm` 或 `.wasm.gz`），旧文件备份为同名 `.bak`，新版本加载失败时自动回滚。
  `build-plugins.sh` 在设置 `RELEASE_URL` 时注入（`$RELEASE_URL/<name>.wasm.gz` 与
  `$RELEASE_URL/version.json`），发布工作流会传入本仓库 `plugin` release 的地址；本地构建不注入，
  因而不参与自动更新
- `commands.type`：`provider`（默认，参数交给该插件）或 `template`（`{args}` 替换后生成链接再解析）
- `http_allowed_hosts`：为空表示禁止一切 HTTP；支持 `*.example.com` 通配
- `link_hosts`：`provider.match` 能识别的链接域名（子串匹配）。声明后，像链接的文本只有
  包含其中某个域名时才会调用该插件的 `provider.match`；纯 ID 等不像链接的文本不受影响。
  不声明则每条消息都会调用
- `auth_fallback`：登录失效时接替搜索和点歌的插件名，填写manifest的 `name`。
- `resources.instances`：插件支持的最大实例数，运维配置超过它时按它截断

### config_schema

声明该插件 `[plugins.<name>]` 段支持的配置项，宿主用它：

- `./TuneweaveBot gen-config` 生成带注释的配置模板；
- 启动时检测配置缺失的字段并补全（终端会询问，非终端自动补全）。

字段：`key`（`^[a-z0-9][a-z0-9_]*$`）、`type`（`string`/`int`/`bool`）、
`default`（可选，类型须与 `type` 一致）、`comment`（可选注释）、`secret`
（可选，true 时模板只写键名+空值，不写默认值）。`enabled`、`instances`、`memory_mb`、`proxy` 由宿主
解释，不能用作配置项的 `key`。宿主不校验配置项的业务语义，那是插件在 `Init` 里的事
（例如音质枚举、降级逻辑）。插件用 `c.Config(&cfg)` 读取自己的配置段。

### Track / Ref

`pluginsdk.Ref`、`Track`、`TrackSummary` 的字段与宿主 `internal/provider/types.go` 一致。`ref.page_url` / `ref.share_text` 在没有额外 RPC 时提供展示链接，`track` 中的
同名字段优先。`track.bit_rate` 单位为 bps。`Track.Size` 填音源的准确字节数，未知时留零。云端Bot API模式会在下载前检查大小，并在写完标签后复核。

`Canonicalize` 查询详情后，可将后续解析需要的少量元数据放入 `Ref.ResolveData`（JSON字段 `resolve_data`，类型为字符串）。宿主在同一次请求中把它传给 `Metadata` 或 `Resolve`，缓存键仍为平台和规范歌曲ID。插件应校验对应的歌曲ID，字段缺失时按需查询。不要在其中存放凭据，也不要把临时数据带入返回的 `Track` 或 `TrackSummary`。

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
| `AuthLink` | 宿主把 `Content` 作为链接发出，轮询 `Poll` | `Authenticator` + `AuthPoller` |
| `AuthToken` | 宿主提示用户回复消息发送 token，收到后调 `Submit` | `Authenticator` + `AuthSubmitter` |

`/login <provider>` 用默认交互；`/login <provider> token` 请求 token 交互（`Begin` 的 `mode`
为 `"token"`）。一个插件可同时支持多种方式：按 `mode` 在 `Begin` 里返回不同的 `Type`。

- `Status` 在启动时和之后每30分钟调用一次。网络错误直接返回 error。未登录时，`Manifest.AuthRequired` 为 true 的插件暂停新下载并每2小时提醒管理员，其余插件可继续提供访客服务。
- `Manifest.AuthFallback` 可指定一个备用 provider 的名称。登录失效后，宿主把关键词搜索转到该平台。按ID点歌时，原插件须能在未登录时返回歌名、艺人和时长。宿主忽略大小写、空白和标点，按歌名及艺人列表逐项匹配，在时长相差不超过1秒的结果中选择最接近的一首。只切换一次。备用来源的缓存未命中时，宿主调用该插件的 `Resolve`，缓存按实际来源存储。
- `AuthChallenge.ExpiresIn` 指定二维码或链接的有效秒数，默认180秒。
- `Poll`（二维码、链接）返回 `AuthState`。等待确认时使用 `AuthWaiting` 或 `AuthScanned`，成功时返回 `AuthSuccess`，过期时返回 `AuthExpired`。
- `Submit`（token）返回同样的 `AuthState`。凭据无效时返回 `AuthExpired`。
- 成功时填 `Credential`（宿主广播给池内所有实例）、可选 `Nickname`，以及可选
  `Persist{Section, Key}` 让宿主把凭据写回 `[plugins.<section>] <key>`。
- `Apply` 在已有调用结束后独占插件，依次更新每个常驻实例。所有实例的KV写入在同一事务中提交。任一实例失败时宿主回滚KV并丢弃本轮实例。新实例的 `Init` 会收到最近一次成功广播的 `credential`，优先使用它；重启后从配置或KV恢复。

### YouTube Music的Cookie登录

插件1.2.0起，`auth.submit` 的 `cookie` 入口接受单行Cookie和Netscape格式文本。面板保留粘贴内容中的换行，并在提交前筛选YouTube域名。插件按音乐站域名、API路径和导入时的有效期筛选条目。通过登录验证后，`Credential` 和 `Persist` 使用单行Cookie。

插件在发往 `https://music.youtube.com/youtubei/v1/` 的请求上附加Cookie，根据可用的会话Cookie生成Authorization和X-Origin。插件根据服务端返回的登录标志验证凭据，访客也能搜索。

### YouTube Music的播放结果

音乐站返回 `UNPLAYABLE` 并明确要求重新加载页面时，插件可匿名请求 `www.youtube.com` 的公开播放器。公开播放器也要求重载时，再读取播放页的初始响应。只有videoId一致、状态为 `OK` 且提供可用音频直链时才交给宿主下载。

插件1.3.0起，音乐站播放器返回 `OK` 但只提供 `signatureCipher` 时，从 `www.youtube.com/iframe_api` 读取播放器版本并下载对应的 `base.js`，在插件内的纯 Go `goja` 运行时中执行裁剪出的签名和 `n` 参数求解代码。裁剪结果按播放器版本缓存在插件KV，版本变化、缓存缺失或无法执行时重新生成。播放器脚本请求不携带Cookie、Authorization或X-Origin。

解析后的直链仍须是未加密的 HTTPS `*.googlevideo.com` 地址，优先选择M4A，同类按bitrate选择。插件区分登录失效、年龄验证、地区限制、播放许可、DRM或加密保护、音频格式不支持以及播放器脚本解析失败。有歌曲信息但无法播放时返回第5节的 `NoAudio` 及原因；脚本请求限流返回 `rate_limited`。

宿主和独立插件的联合测试见[开发指南](../DEVELOPMENT.md)。

---

## 7. 宿主能力

宿主能力都通过 `*pluginsdk.Context` 使用：

| 方法 | 说明 |
| --- | --- |
| `c.Log(level, message)` | level 为 `LevelDebug`/`LevelInfo`/`LevelWarn`/`LevelError`，宿主带上 `plugin=<name>` 字段 |
| `c.Config(&v)` | 把该插件的 `[plugins.<name>]` 段解码到 `v`（不含宿主解释的 `enabled`/`instances`/`memory_mb`/`proxy`） |
| `c.KVGet/KVSet/KVDelete/KVList` | 按插件隔离的 KV（SQLite），保存 cookie/token 等 |
| `c.KVCompareAndSwap(key, old, value)` | 当前值与 old 一致时原子更新，old 为 nil 时仅创建不存在的键。宿主须支持 `kv.cas` |
| `pluginsdk.NewHTTPClient()` | 经宿主发请求的 `*http.Client` |
| `c.OpenMedia` / `c.DownloadToScratch` | 把插件生成的大音频流式落盘（需 `Manifest.Media`），见 §9 |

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
调用结束即丢弃；`-config` 传配置，`-blob` 传识曲音频等二进制）。YouTube Music插件用
虚构播放器脚本验证裁剪、签名和 `n` 参数求解及KV缓存，不依赖外部JavaScript运行时或进程。

1. **无状态**：会话态放 KV，不要放包级变量（实例重建会丢）。
2. **match 要轻**：`Match` 每条消息都调用，别做重网络请求。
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

解密往往还要一个密钥或设备文件。插件跑在沙箱里默认没有文件
系统访问，宿主实例化时只把 `[plugins] fs_dir` 这一个目录**只读**挂进沙箱。插件用
`os.ReadFile` 读相对 `fs_dir` 的路径即可；`fs_dir` 留空
则插件完全无文件系统访问。设备文件由 operator 放进 `fs_dir`，不随插件分发。

---

## 10. 安全边界

插件是半可信代码，运行在 wazero 沙箱中，只能通过宿主导出的能力访问外部世界。宿主
限制 HTTP 目标、响应大小、内存与调用时长。插件返回的 `audio_url` / `cover_url` 在
下载前也会做 scheme 与私网检查（可用 `[plugins] allow_private_networks` 放开，仅供
本地测试）。宿主不内置任何平台实现，默认 provider 由 `[plugins] default` 决定。

`[plugins] fs_dir` 把一个目录**只读**挂进所有插件的沙箱（默认不挂）。所有插件共享
一个可写的 `/scratch` 挂载，用于单次调用内的临时文件，宿主启动时会清空它。只读挂载仍可能被相对路径 `../../` 越界读取 `fs_dir` 之上的文件，所以只在
该目录放插件该看到的文件，不要指向家目录或仓库根。
