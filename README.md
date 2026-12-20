<h1 align="center">TuneweaveBot</h1>

<h4 align="center">可扩展的音乐 Telegram Bot —— 点歌、搜索、歌词、识曲，音乐平台由 WASM 插件提供</h4>

<p align="center">
	<a href="https://github.com/XiaoMengXinX/TuneweaveBot/releases">
		<img src="https://img.shields.io/github/v/release/XiaoMengXinX/TuneweaveBot?include_prereleases&style=flat-square">
	</a>
	<a href="https://github.com/XiaoMengXinX/TuneweaveBot/actions/workflows/build.yml">
		<img src="https://img.shields.io/github/actions/workflow/status/XiaoMengXinX/TuneweaveBot/build.yml?style=flat-square">
	</a>
</p>

宿主负责 Telegram 交互、缓存、下载上传与打标；链接解析、搜索、歌词、识曲、登录等平台能力全部由
沙箱化的 WASM 插件提供。本仓库内置网易云音乐插件。QQ音乐、Spotify和YouTube Music由独立插件提供。

## ✨ 特性

- **插件化**：每个平台一个 `.wasm` 插件，多个 provider 可并存，`/search <provider> <关键词>` 指定来源
- **点歌**：分享链接嗅探（含短链）、搜索翻页、inline 模式，自动写入标签与封面，支持无损
- **识曲**：回复语音即可识别，纯 Go 实现，无需 FFmpeg
- **Guest Mode**：bot 无需进群，回复分享链接或语音即可点歌、识曲
- **登录**：管理员扫码或提交 token，凭据自动保存，失效时提醒
- **运维**：`/reload` 等当前任务完成后重载；插件定时检查更新，一键更新，失败自动回滚

## 🚀 快速开始

### Docker

使用Telegram云端Bot API时，只需启动Bot容器。首次部署先将 `config_example.toml` 复制为 `config.toml`，填写 `[bot]` 中的 `token` 和 `admin`，再执行以下命令。

```sh
mkdir -p data plugins
curl -fL -o plugins/netease.wasm.gz \
  https://github.com/XiaoMengXinX/TuneweaveBot/releases/download/plugin/netease.wasm.gz
docker compose up -d --no-deps bot
```

镜像只包含主程序。请持久化挂载 `plugins/`、`data/` 和可写的 `config.toml`，分别保存插件、数据库和配置。数据库和配置都可能含有登录凭据。镜像的 `latest` 标签随主程序发版更新，包括预发布版。需要固定版本时，在Compose中指定版本标签。

使用Compose附带的自建Bot API时，填写 `TELEGRAM_API_ID` 和 `TELEGRAM_API_HASH`，把 `[bot] api_url` 设为 `http://bot-api:8081`，再执行 `docker compose up -d`。若需上传超过50 MiB的文件，还要在Bot API服务端开启 `--local`，配置 `[bot] local_mode = true`。识曲会直接读取Bot API返回的绝对路径，两个容器需将Bot API文件目录挂载到相同路径，并允许Bot读取。

### 预编译版本

从 [Releases](https://github.com/XiaoMengXinX/TuneweaveBot/releases) 下载对应系统的主程序和同一版本的
`netease.wasm.gz`，将插件放进 `plugins/`。后续更新也可从 [网易云音乐插件](https://github.com/XiaoMengXinX/TuneweaveBot/releases/tag/plugin) 下载。

从ABI v1升级时，先备份配置和数据库，停止Bot，一起替换主程序和所有已启用的插件，再启动Bot。
ABI v2宿主只加载ABI v2插件。尚未提供兼容版本的插件可在对应的 `[plugins.<name>]` 段中设置 `enabled = false`，并确保默认音源仍可用。

```sh
./TuneweaveBot -c config.toml
```

### 从源码构建

需要 Go 1.27.5+ 与 Node.js 22.12+（构建面板前端，产物嵌入二进制）。

```sh
git clone https://github.com/XiaoMengXinX/TuneweaveBot && cd TuneweaveBot
bash build.sh                            # 主程序 ./TuneweaveBot，插件 dist/plugins/*.wasm.gz
GOOS=windows GOARCH=amd64 bash build.sh  # 交叉编译
SKIP_WEB=1 bash build.sh                 # 跳过前端构建，沿用 internal/webapp/dist 的现有内容
```

主仓库只构建网易云音乐插件。把 `[plugins] dir` 指向 `dist/plugins`，或将压缩包复制到配置的插件目录（默认 `./plugins`）。同一插件只保留一种文件格式。

[QQ音乐](https://github.com/XiaoMengXinX/TuneweaveBot-QQMusic)、[Spotify](https://github.com/XiaoMengXinX/TuneweaveBot-Spotify)和[YouTube Music](https://github.com/XiaoMengXinX/TuneweaveBot-YouTubeMusic)可通过面板安装。自行构建时，在各自仓库执行 `./build.sh`，将 `dist/` 下的 `.wasm.gz` 复制到宿主插件目录，运行中的Bot用 `/reload` 加载新文件。

示例配置指定 `[plugins] default = "netease"`。只使用其他音源时，把它改为已启用的插件名。省略或留空时，Bot按文件名顺序选择第一个已启用的provider。指定的默认音源不可用或没有可用的provider时，Bot会拒绝启动。

## ⚙️ 配置

复制 [`config_example.toml`](config_example.toml) 为 `config.toml`，最少只需：

```toml
[bot]
token = "YOUR_BOT_TOKEN"
admin = [123456]           # 管理员用户 ID

[plugins.netease]          # 每个插件一个配置段
level = "hires"            # 优先音质，无权限时自动降级
```

每个插件段里的 `enabled`、`auth_check`、`auth_notify`、`instances`、`memory_mb`、`proxy` 由 bot 解释，旧版登录字段由宿主按下文规则迁移，其余键传给插件：`enabled = false`
停用该插件；`instances` 与 `memory_mb` 覆盖 `[plugins]` 中的同名设置；`proxy` 让该插件的接口请求单独走一个代理（如 `socks5://127.0.0.1:1080`）。代理只用于插件的接口请求，
音频与封面下载不经过它。

- 完整配置项及说明见 `config_example.toml`，或用 `./TuneweaveBot gen-config` 按已装插件生成
- 环境变量可覆盖 `[bot]`、`[webapp]`、`[plugins]`、`[database]`、`[download]`、`[log]` 的配置项，格式为
  `TUNEWEAVE_<段>_<键>`，如 `TUNEWEAVE_BOT_TOKEN`、`TUNEWEAVE_DOWNLOAD_TIMEOUT`；`[plugins.<名称>]` 插件配置段不支持
- 启动时若缺少插件声明的配置项会自动补全（终端运行时先询问）
- 指令菜单启动时自动注册；inline 模式需在 @BotFather 手动开启

### 面板（Mini App）

面板是一个 Telegram Mini App：用户可以查看点过的歌曲、搜索点歌，`[bot] admin` 中的管理员还能查看
状态与统计、管理缓存、登录、管理插件（安装、更新、启用与停用、卸载）、查看配置与日志。填写公网 HTTPS 地址后启用，留空则不启动 HTTP 服务：

```toml
[webapp]
url = "https://bot.example.com/"   # 面板的公网 HTTPS 地址
# listen = "127.0.0.1:8080"        # HTTP 服务的监听地址，默认只监听本机
```

启动时 bot 会把 Menu Button 注册为打开面板，私聊发送 `/start` 也会给出入口按钮，不需要在 @BotFather
中配置。之后移除 `url` 时，Menu Button 需在 @BotFather 中手动恢复。

bot 只在本机提供 HTTP，公网的 HTTPS 入口有两种部署模式，二选一：

| | 模式一：Tunnel 直连 | 模式二：Worker + Workers VPC |
| --- | --- | --- |
| 适用 | 有托管在 Cloudflare 上的域名 | 没有域名，使用免费的 `*.workers.dev` 地址 |
| 额外组件 | 无 | 一个 Worker，部署一次 |

两种模式下页面、接口、身份校验与限流都由 bot 提供，对外的访问范围相同，bot 的配置也相同，
`url` 填最终对外的地址。有域名时用模式一即可。

#### 模式一：Tunnel 直连

域名经 Cloudflare Tunnel（或其他反向代理）直接转发到 bot。在 tunnel 的配置中把域名指向监听地址：

```yaml
# ~/.cloudflared/config.yml
tunnel: <tunnel-id>
credentials-file: /path/to/<tunnel-id>.json
ingress:
  - hostname: bot.example.com
    service: http://127.0.0.1:8080
  - service: http_status:404
```

`url` 可以带路径前缀（如 `https://example.com/tuneweave/`），此时须以 `/` 结尾，转发时去掉该前缀。

#### 模式二：Worker + Workers VPC

一个 Cloudflare Worker 经 [Workers VPC](https://developers.cloudflare.com/workers-vpc/) 把全部请求转发给
bot，对外的地址是 Worker 的 `*.workers.dev` 域名，因此 tunnel 不需要绑定自己的域名。Worker 不保存页面，
只在边缘缓存带内容哈希的前端文件，部署一次即可，升级 bot 后不需要重新部署。

选用前需要知道：Workers VPC 目前处于 beta，功能和接口可能变化；面板的每个请求都计入 Worker 的请求额度
（免费计划每天 10 万次）。

1. 准备一个连接到 bot 所在机器的 Cloudflare Tunnel，不需要为它配置公网域名。
2. 安装 Worker 的依赖：

   ```sh
   cd worker && npm ci
   ```

3. 把 bot 的面板服务注册为 VPC Service，记下输出的 Service ID。主机与端口是从 tunnel 所在机器访问
   bot 的地址，与 `[webapp] listen` 对应：

   ```sh
   npx wrangler vpc service create tuneweave-bot \
     --type http --tunnel-id <tunnel-id> --hostname localhost --http-port 8080
   ```

4. 复制 `wrangler.example.jsonc` 为 `wrangler.jsonc`，把 `service_id` 换成上一步的 ID，然后部署：

   ```sh
   cp wrangler.example.jsonc wrangler.jsonc
   npx wrangler deploy
   ```

5. 把 `[webapp] url` 设为 Worker 的地址（`https://<name>.<account>.workers.dev/`，或在 Cloudflare 中
   为 Worker 绑定的自定义域名），重启或 `/reload` bot。

bot 重载或未启动时，Worker 返回 502，已经打开的面板会提示稍后重试。

#### 共同事项

- 保持 `listen` 只监听本机。监听其他地址时，本机以外可以绕过 Cloudflare 直接访问，bot 启动时会给出警告。
  Docker 部署见下一节。
- 接口用 Mini App 的 initData（以 bot token 签名，24 小时内有效）校验身份，管理接口在服务端校验管理员。
- 限流按客户端 IP 和用户分别计数，超出后返回 429；搜索另有更严格的频率与并发限制，同一用户同时只处理
  一个点歌任务并沿用搜索按钮的冷却时间。客户端 IP 取自 `CF-Connecting-IP`、`X-Real-IP`（Worker 模式）或
  `X-Forwarded-For`，仅在连接来自本机或内网时采信。
- 面板中的点歌统计来自点歌记录表，从升级到带面板的版本后开始累计；inline 选歌不计入。

#### Docker 部署

`docker-compose.yml` 已让 bot 在容器内监听 `0.0.0.0:8080`，并只把端口映射到宿主机的
`127.0.0.1:8080`。在 `config.toml` 的 `[webapp]` 中填写 `url`（也可以用环境变量 `TUNEWEAVE_WEBAPP_URL`），
再把 tunnel 或反向代理指向 `http://127.0.0.1:8080` 即可。

容器内监听 `0.0.0.0` 时 bot 启动会提示“本机以外也能直接访问”，端口只映射到 `127.0.0.1` 时可以忽略。
不要把映射改成 `8080:8080`：那样面板会直接暴露在公网上，而且经 Docker 转发的连接来自内网地址，bot 会
采信请求头里的客户端 IP，公网上的访问者可以借此伪造 IP 绕过按 IP 的限流。

前端源码在 `web/`，`npm run dev:mock` 可用假数据在浏览器中预览界面；Worker 源码在 `worker/`。

### 从 Music163bot 迁移

启动时会检查数据库结构，不符合时拒绝启动并说明原因，不会改动该数据库。Music163bot 的数据库
（Go / v2 / Next）需要导入到新库：

```sh
./TuneweaveBot import-db -from /path/to/Music163bot/cache.db   # 导入到 [database] path
# Docker：把旧库放进 data/ 后执行
docker compose run --rm bot ./TuneweaveBot import-db -from /app/data/old.db
```

旧库只读不改；已删除或没有 file_id 的记录跳过，已有的歌曲不覆盖，可重复执行。也可用来合并另一个
TuneweaveBot 数据库。缓存的 file_id 只对上传它的 bot 有效，请继续使用原来的 bot token。

## 🤖 命令

### 用户

| 命令 | 说明 |
| --- | --- |
| `/music [provider] <ID/关键词>` | 点歌，如 `/music netease 晴天`；直接发送分享链接也可 |
| `/search [provider] <关键词>` | 搜索并翻页（最多 5 页），按钮仅搜索者 10 分钟内可用 |
| `/lyric [provider] <ID/关键词>` | 发送歌词文件；也可回复含分享链接的消息 |
| `/recognize` | 听歌识曲：回复一段含音乐的语音，识别是哪首歌 |
| `/help` | 列出全部命令、插件命令与可用来源 |
| `/status`、`/about` | 分别查看缓存与插件状态、版本与已装插件 |
| `/netease`、`/program` | 网易云插件提供，分别按歌曲ID或关键词、节目ID点歌 |
| `/qqmusic` | 安装QQ音乐插件后按单曲链接、MID、数字ID或关键词点歌，短代码为 `qq` |
| `/spotify`、`/ytmusic` | 安装对应独立插件后使用，短代码分别为 `sp`、`ytm` |

`provider` 可写插件名或短 code（如 `netease` / `ne`），省略时用默认 provider。inline 模式输入 `help` 查看用法。

### 管理员

| 命令 | 说明 |
| --- | --- |
| `/login [provider] [mode]` | 私聊中选择登录平台，也可用 `/login qq` 直接登录。加 `token` 提交凭据 |
| `/logout <provider>` | 私聊中退出指定平台的共享账号，例如 `/logout ytm` |
| `/reload` | 等当前任务完成后重载配置与插件 |
| `/checkupdate` | 检查插件更新 |
| `/plugin [插件名]` | 查看插件列表和内存，点名称看详情，点按钮启用或停用。带已启用的插件名或短代码时显示manifest |
| `/plugin enable <文件名>` | 启用已停用的插件，文件名省略 `.wasm` 或 `.wasm.gz` |
| `/plugin disable <插件名>` | 停用指定插件，也可用已启用的provider短代码 |
| `/rmcache <ID/链接>` | 清除歌曲缓存 |
| `/setcachechat [群 ID]` | 设置 Guest Mode 缓存群，`0` 关闭 |

## 📖 说明

**登录**由管理员在私聊或面板操作。网易云音乐和QQ音乐推荐扫码登录。

- 网易云音乐：私聊发送 `/login netease`，用网易云音乐App扫码，3分钟内确认。
- QQ音乐：私聊发送 `/login qq`，用手机QQ扫码，2分钟内确认。

网易云音乐、QQ音乐和YouTube Music都支持访客模式，可播放的歌曲和音质取决于平台权限。Spotify未登录时可使用下方的备用音源。已缓存歌曲仍可发送。

网易云音乐、QQ音乐、Spotify和YouTube Music的登录凭据保存在SQLite的插件KV中。登录和续期只更新数据库。请限制数据库和备份的访问权限，使用Docker时持久化挂载数据目录。Telegram Bot Token仍可通过 `TUNEWEAVE_BOT_TOKEN` 或 `[bot] token` 设置。

**从旧版升级**时，宿主仅在数据库缺少主凭据键时导入该插件原有的 `music_u`、`cookie` 或 `sp_dc`。数据库已有凭据时优先使用数据库中的账号。如果曾手动修改QQ音乐或Spotify的配置，升级后请核对当前账号。旧配置文件保留原值，确认登录有效后可删除旧字段，避免明文留在配置和备份中。更换账号请重新登录。

**退出登录**可在管理面板的登录页操作，也可以私聊发送 `/logout <provider>`。Bot清除该平台的本地凭据及关联令牌，保留歌曲缓存和其他平台会话。退出对所有用户生效。数据库保留空凭据，重启时跳过旧配置导入。删除数据库会同时删除这一记录。

在 `/plugin` 或面板的插件列表中选择平台，可分别切换以下两项。设置写回该插件的配置段并立即生效。

- `auth_check = true` 默认在启动时和每30分钟检测登录状态。关闭后保留已知结果，重新开启时立即检查。检测失败时保留上次结果。关闭检测也会暂停依赖定时检查的凭据续期。
- `auth_notify = true` 在确认未登录或登录失效时通知管理员，之后每2小时提醒一次，恢复登录后停止。关闭主动检测后，搜索或点歌返回明确的登录错误仍能触发提醒。

宿主优先使用插件配置段里的`auth_notify`。省略时采用插件声明的默认值，插件也未声明时开启提醒。YouTube Music从插件v1.5.0起默认关闭提醒，需要支持该字段的宿主。旧版插件省略该字段时，宿主默认开启提醒。`gen-config`会把当前默认值写入模板。要跟随插件更新后的默认值，删除对应的`auth_notify`行并执行`/reload`。

**QQ音乐**也支持通过 `/login qq token` 提交Cookie。默认音质为 `hires`，按可用权限逐档降低。插件从 `v1.1.0` 起默认开启 `auto_renew`，已有的 `auto_renew = false` 仍然生效。登录检查时，若凭据创建已超过20小时且未满24小时，插件会用现有授权字段尝试续期。缺少创建时间时只检查登录状态。新凭据验证通过后才会替换原凭据。

**YouTube Music**支持访客搜索和公开音频上传。配合支持自动分类的插件，普通消息中的YouTube Music单曲链接可直接点歌，其他YouTube链接只对音乐类视频自动点歌。可用 `/ytmusic <链接>` 主动点歌。需要登录时，管理员可私聊发送 `/login ytm token` 或在面板选择凭据登录，按提示粘贴单行Cookie或Netscape格式的YouTube条目。详见[提取并提交Cookie](https://github.com/XiaoMengXinX/TuneweaveBot-YouTubeMusic#提取并提交cookie)。遇到登录、年龄、地区、播放许可或DRM保护等限制时，Bot会提示原因。

**Spotify兜底**需要同时加载支持 `auth_fallback` 的Spotify插件和YouTube Music插件。Spotify未登录或凭据失效时，关键词搜索转到YouTube Music。指定歌曲先查Spotify缓存，未命中时根据公开元数据匹配。宿主先按默认语言搜索，核对歌名、艺人、版本和时长。遇到中、日、韩文别名时，先用同一Spotify ID的本地化资料复核已有结果，仍无法确认再按相应语言搜索。最后尝试英语，跳过相同语言和关键词的重复搜索。优先匹配时差在1秒内的录音。时差超过1秒、最多3秒时，须额外核对发行日期和封面。搜索结果省略版本或合作艺人时，可用发行说明核对。两边分别列出组合和成员、Spotify只展示前10位艺人或乐队名相差冠词时，还要比对封面和双方提供的发行日期。成功的匹配在内存中缓存1小时。匹配后还需YouTube Music返回可用音频，才能按该来源上传和缓存。Spotify限流时直接提示稍后重试。

**下载与识曲**共用 `[download] concurrency` 个任务位，语音在取得任务位后才开始读取。多人同时点同一首歌时，首次上传成功后，其他请求用Telegram的 `file_id` 分别回复。

**上传大小**以写入标签和封面后的文件为准。云端Bot API单次上传上限为50 MiB。直链音源已知超限时会提前提示，大小未知时在下载中检查。已有的Telegram文件仍可通过 `file_id` 重发。自建Bot API启用 `--local` 并配置 `[bot] local_mode = true` 后使用本地模式。

**插件更新**按 `[plugins] update_cron` 检查已启用且声明了更新地址的插件，默认每天4:00执行。远端版本更高时，Bot向管理员发送「立即更新」按钮（24小时内有效，仅可用一次）。版本相同或无法按数字比较时，按构建时间判断。更新前核对插件名、版本和构建时间，若 `version.json` 提供SHA-256，还会校验下载文件。Bot保留旧文件，新版加载失败时自动回滚。本地构建默认不写入更新地址。

**插件管理**

管理员可在 `/plugin` 或面板的插件列表中启用、停用插件。确认后，Bot将开关写入对应配置段的 `enabled`，等当前任务完成后重载。重载后需重新发送 `/plugin` 获取新按钮。面板还支持按下载地址安装、更新和卸载。安装和启用前会先试加载，失败时保留原配置。默认provider不能停用或卸载。卸载只删除插件文件，保留配置和登录信息。

插件列表显示每个插件的WASM线性内存和合计值，包含常驻实例和当前运行的临时实例。按「刷新」可更新消息，面板每10秒刷新一次。这里统计的是实例已分配的线性内存容量，与进程RSS和Go运行时内存的统计范围不同。

**Guest Mode**：在 @BotFather 开启后，在任意聊天回复分享链接或语音并 `@你的Bot`，或直接
`@你的Bot 分享链接`。已缓存的歌曲直接发送，未缓存的返回歌曲信息与「在 Bot 中获取」按钮。
用 `/setcachechat` 设置缓存群后，未缓存的歌曲会先上传到缓存群再发给访客。自建 Bot API 需支持
Bot API 10.0 的 `guest_message` 与 `answerGuestQuery`。

## 🧩 插件开发

插件是独立的 Go module，可以放在自己的仓库里：实现 `pluginsdk` 的接口并注册，编译为 `.wasm`
（可 gzip 为 `.wasm.gz`）放入插件目录或从面板安装即可。

- `pluginsdk/`：插件 SDK，`pluginsdk/plugintest` 用原生 `go test` 测试插件
- `./TuneweaveBot plugin-call <wasm> <action> [payload]`：不启动 bot，直接调用插件的一个 action
- `plugins/netease/`：网易云插件（provider、识曲、登录）
- `plugins/example/`：最小示例

宿主构建、独立插件联调和测试见[开发指南](DEVELOPMENT.md)。接口、ABI和登录协议见[插件开发指南](plugins/README.md)。

## 📄 许可

见 [LICENSE](LICENSE)。听歌识曲基于
[NeteaseCloudMusic-Audio-Recognize-Reverse](https://github.com/XiaoMengXinX/NeteaseCloudMusic-Audio-Recognize-Reverse)。
