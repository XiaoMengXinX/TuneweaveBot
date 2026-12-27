<h1 align="center">TuneweaveBot</h1>

<p align="center">在Telegram里发链接点歌、搜歌、查歌词，或回复语音识曲。</p>

<p align="center">
	<a href="https://github.com/XiaoMengXinX/TuneweaveBot/releases">
		<img src="https://img.shields.io/github/v/release/XiaoMengXinX/TuneweaveBot?include_prereleases&style=flat-square">
	</a>
	<a href="https://github.com/XiaoMengXinX/TuneweaveBot/actions/workflows/build.yml">
		<img src="https://img.shields.io/github/actions/workflow/status/XiaoMengXinX/TuneweaveBot/build.yml?style=flat-square">
	</a>
</p>

## 快速开始

1. 在 [@BotFather](https://t.me/BotFather) 创建Bot，取得Token。
2. 把 [config_example.toml](config_example.toml) 复制为 `config.toml`。在 `[bot]` 下填写 `token` 和管理员的Telegram用户ID（如 `admin = [123456]`）。也可用环境变量 `TUNEWEAVE_BOT_TOKEN` 设置Token。
3. 选择下面一种方式启动Bot，再[安装插件](#安装插件)。

### Docker

把 [docker-compose.yml](docker-compose.yml) 和 `config.toml` 放在同一目录后启动Bot。

```sh
mkdir -p data plugins
docker compose up -d --no-deps bot
```

`latest` 指向最新的正式版，预发布版需指定版本标签。升级时保留 `data/`、`plugins/` 和可写的 `config.toml`。

### 直接运行

从 [Releases](https://github.com/XiaoMengXinX/TuneweaveBot/releases) 下载对应系统的主程序，改名为 `TuneweaveBot`。Linux和macOS用户可用以下命令启动。

```sh
chmod +x TuneweaveBot
./TuneweaveBot -c config.toml
```

官方Release二进制支持原地更新。管理员可在私聊发送 `/checkupdate`，或在面板的“更新”页检查新版。选择“更新主程序并重启”后，Bot会下载并校验文件，等当前任务完成再替换主程序。程序目录须可写，上一版保存在原文件名加 `.previous` 的文件中。

Linux和macOS需要能为主程序创建硬链接，建议用程序文件的所有者运行。Windows更新时会启动新进程。使用自动拉起进程的服务管理器时，请通过服务管理器停机更新，避免重复启动。

### 停止Bot

按一次Ctrl+C或发送SIGTERM后，Bot停止接收新请求，结束交互式登录，最多等待10分钟让当前任务完成。再次按Ctrl+C或发送SIGTERM会立即取消剩余任务。终端会显示等待、取消和退出提示。

退出和重载时，Bot会给已取消的任务留出最多30秒释放资源。如果仍有任务未结束，Bot会记录错误并退出。此时需要重新启动Bot。

使用Docker Compose时，示例中的 `stop_grace_period: 11m` 为任务取消和资源释放留出时间。已有部署可将该设置加到 `bot` 服务下。

### 安装插件

Bot不带音源也能启动，安装并启用插件后即可点歌。从[官方插件](#官方插件)中挑选需要的平台，用下面任一方式安装。

- 已[启用管理面板](#管理员操作)时，在面板的“插件管理”页粘贴插件下载地址。
- 把 `.wasm.gz` 下载到 `plugins/` 目录，然后私聊Bot发送 `/reload`。

```sh
curl -fL -o plugins/qqmusic.wasm.gz \
  https://github.com/XiaoMengXinX/TuneweaveBot-QQMusic/releases/latest/download/qqmusic.wasm.gz
```

安装后私聊Bot发送 `/search 春日影` 试试。

## 官方插件

| 平台 | 仓库 | 点歌示例 | 登录方式 |
| --- | --- | --- | --- |
| 网易云音乐 | [plugins/netease](plugins/netease/) | `/netease 春日影` | 推荐 `/login ne` 扫码，也可用访客模式 |
| QQ音乐 | [TuneweaveBot-QQMusic](https://github.com/XiaoMengXinX/TuneweaveBot-QQMusic) | `/qqmusic 雑踏、僕らの街` | 推荐 `/login qq` 扫码，也可用访客模式 |
| Spotify | [TuneweaveBot-Spotify](https://github.com/XiaoMengXinX/TuneweaveBot-Spotify) | `/spotify 聿日箋秋` | `/login sp token` 提交 `sp_dc` |
| YouTube Music | [TuneweaveBot-YouTubeMusic](https://github.com/XiaoMengXinX/TuneweaveBot-YouTubeMusic) | `/ytmusic 春日影` | 支持访客模式，按需[提交Cookie](https://github.com/XiaoMengXinX/TuneweaveBot-YouTubeMusic#提取并提交cookie) |

点击仓库链接查看下载地址和登录说明。安装多个平台时，Bot默认使用第一个已启用的音源。管理员可在面板的“插件管理”页指定默认音源，也可修改 `[plugins]` 下的 `default`，例如 `"qqmusic"`。

同时启用Spotify和YouTube Music后，Spotify未登录时会转到YouTube Music搜索。发送Spotify单曲链接时，Bot会尝试匹配同一歌曲。匹配失败可用 `/search ytm 歌名 艺人` 手动选择。

## 常用命令

直接发送单曲链接即可点歌。省略平台时使用默认音源。

| 命令 | 用途 |
| --- | --- |
| `/music 春日影` | 播放第一条搜索结果 |
| `/search qq 雑踏、僕らの街` | 在QQ音乐搜索并选歌 |
| `/lyric 聿日箋秋` | 获取歌词，也可回复歌曲链接发送 `/lyric` |
| `/recognize` | 回复一段语音识曲 |
| `/help`、`/status`、`/about` | 查看命令、运行状态和版本 |

在@BotFather开启Guest Mode后，回复链接或语音时@你的Bot即可点歌或识曲，Bot无需加入群聊。开启Inline Mode后，输入 `@你的Bot help` 查看用法。

## 管理员操作

登录账号供整个Bot共享。请在私聊或面板操作，妥善保管存有登录凭据的数据库和备份。

| 命令 | 用途 |
| --- | --- |
| `/login`、`/logout qq` | 登录音乐平台或退出共享账号 |
| `/plugin`、`/checkupdate` | 管理插件、登录检查和提醒，检查主程序和插件更新 |
| `/reload` | 等待当前任务完成后重载配置和插件 |
| `/rmcache <ID或链接>` | 清除歌曲缓存 |
| `/setcachechat <群ID>` | 设置Guest Mode缓存群，填 `0` 关闭 |

默认每天04:00检查主程序和插件更新，发现新版会私聊通知管理员。主程序和插件分别确认后才会安装。在 `[bot]` 下设置 `update_cron = ""` 可关闭定时检查。Docker用户通过镜像更新主程序。

从私有GitHub仓库更新插件时，在对应的 `[plugins.<文件名去掉.wasm或.wasm.gz>]` 段中填写 `github_token`。例如，文件名为 `demo.wasm.gz` 时使用以下配置。

```toml
[plugins.demo]
github_token = ""
```

填写仅对该仓库授予 `Contents: Read-only` 的fine-grained PAT，保存后发送 `/reload`。请限制配置文件的读取权限。Token只供宿主调用GitHub API，留空时直接访问插件声明的更新地址。启用鉴权时，插件的两个更新地址都须指向同一仓库的 `https://github.com/<owner>/<repo>/releases/latest/download/<附件名>`。

升级时，Bot会自动把 `[plugins]` 下的 `update_cron` 移到 `[bot]`。通过环境变量设置检查时间的用户请改用 `TUNEWEAVE_BOT_UPDATE_CRON`。

<details>
<summary>启用Telegram管理面板</summary>

将公网HTTPS地址填入 `[webapp]` 的 `url`，用反向代理或Cloudflare Tunnel转发到 `http://127.0.0.1:8080`。执行 `/reload` 后，私聊发送 `/start` 打开面板。请保持端口只对本机开放，仓库的Compose已配置好端口映射。

没有域名时，可用 [Worker](worker/) 和 [Workers VPC](https://developers.cloudflare.com/workers-vpc/) 提供的 `workers.dev` 地址。将Tunnel连接到Bot所在机器，替换下面的Tunnel ID后运行命令。

```sh
cd worker && npm ci
npx wrangler vpc service create tuneweave-bot \
  --type http --tunnel-id "你的Tunnel ID" --ipv4 127.0.0.1 --http-port 8080
cp wrangler.example.jsonc wrangler.jsonc
```

将返回的Service ID填入 `wrangler.jsonc` 的 `service_id`，执行 `npx wrangler deploy`，再把Worker地址填入 `[webapp]` 的 `url`。

</details>

<details>
<summary>大文件与自建Bot API</summary>

云端Bot API上传上限为50 MiB，包含封面和标签。使用Compose自带的Bot API时，填写 `TELEGRAM_API_ID` 和 `TELEGRAM_API_HASH`，将 `[bot]` 的 `api_url` 设为 `http://bot-api:8081`，用 `docker compose up -d` 启动两个服务。

上传更大的文件还需在Bot API端开启 `--local`，在 `[bot]` 设置 `local_mode = true`。要使用识曲，两个容器须在相同路径挂载Bot API文件目录，并允许Bot读取。

</details>

<details>
<summary>升级与迁移旧数据</summary>

升级前备份配置和数据库。更换主程序后重启Bot。从ABI v1升级时，请同时更换所有启用的插件。旧配置中的插件凭据只在数据库缺少对应记录时导入，确认登录有效后可删除配置中的旧值。

从Music163bot迁移时，使用原Bot的Token并将旧库导入新库。按部署方式选择一条命令。

```sh
./TuneweaveBot import-db -from /path/to/Music163bot/cache.db
# Docker用户先将旧库复制到 data/old.db
docker compose run --rm bot ./TuneweaveBot import-db -from /app/data/old.db
```

</details>

[完整配置](config_example.toml) / [源码构建](DEVELOPMENT.md) / [插件开发](plugins/README.md) / [许可](LICENSE)

听歌识曲基于 [NeteaseCloudMusic-Audio-Recognize-Reverse](https://github.com/XiaoMengXinX/NeteaseCloudMusic-Audio-Recognize-Reverse)。
