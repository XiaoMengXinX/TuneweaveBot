# 网易云音乐插件

TuneweaveBot 的官方网易云插件，实现 provider（点歌/搜索/歌词）、recognizer（识曲）、
auth（登录）三类能力。

## 安装与更新

首次启动前，先将主程序Release附带的 `netease.wasm.gz` 放入插件目录。如果Bot已使用其他音源运行，也可以在管理面板的插件页粘贴以下地址安装。安装成功后，Bot会自动重载。

```text
https://github.com/XiaoMengXinX/TuneweaveBot/releases/download/plugin/netease.wasm.gz
```

发布版通过同一目录下的 [version.json](https://github.com/XiaoMengXinX/TuneweaveBot/releases/download/plugin/version.json) 检查更新。管理员可在面板中更新，也可在私聊中发送 `/checkupdate`。升级宿主ABI时，请使用主程序对应Release附带的插件。

## 构建与发布

在主仓库根目录执行

```sh
(cd plugins/netease && go test -race ./...)
bash build-plugins.sh
```

本地构建生成 `dist/plugins/netease.wasm.gz` 和 `dist/plugins/version.json`，默认关闭在线更新。将压缩包复制到宿主配置的 `[plugins] dir` 目录后重载插件。

向 `master` 推送插件、SDK、Go工作区或相关构建脚本的变更，或在该分支手动运行Plugin工作流，都会更新固定的 [plugin Release](https://github.com/XiaoMengXinX/TuneweaveBot/releases/tag/plugin)。PR由Build工作流验证插件，其他分支手动运行Plugin工作流也只构建和验证。主程序发布时会附带同一提交构建的网易云插件。三条流程均使用宿主加载WASM，校验ABI、版本、commit、构建时间、更新地址和压缩包的SHA-256。

## 配置

```toml
[plugins.netease]
music_u = ""       # 网易云登录 Cookie 里的 MUSIC_U；留空可用 /login 登录
level = "hires"    # 优先音质，账号无权限时自动降级
proxy = ""         # 网易云接口请求单独使用的代理，留空沿用 [plugins] proxy
```

- `music_u`：可留空，用 `/login netease` 扫码或 `/login netease token` 提交 cookie 登录；
  登录后持久化到 KV，优先级高于配置文件。
- `level`：`standard`/`higher`/`lossless`/`hires`/`jyeffect`（高清环绕声）/`sky`（沉浸环绕声）/
  `jymaster`（超清母带）。账号无权限的音质自动降级。
- `proxy`：由宿主解释，支持 `http`/`https`/`socks5`/`socks5h`，如 `socks5://127.0.0.1:1080`。
  点歌、搜索、歌词、扫码登录与识曲的接口请求都经过它，音频下载不经过代理。

## 登录

支持两种方式，由 `/login netease [token]` 选择：

- 不带参数：用网易云音乐App扫码，3分钟内确认。
- `token`：回复Bot的提示消息，只发送Cookie中 `MUSIC_U` 的值。

两种方式成功后都把 MUSIC_U 写回 `[plugins.netease] music_u` 并存入 KV，重启自动复用。
凭据缺失或确认失效时，插件匿名访问公开歌曲，宿主默认提醒管理员。可在插件详情或配置中分别设置登录检测 `auth_check` 和掉登录提醒 `auth_notify`。登录状态检查遇到限流或接口异常时，宿主保留当前状态，等待下次检查。

## 能力

- **点歌/搜索/歌词**：支持歌曲链接/ID、短链（163cn.tv/163cn.link）、节目（program）等。平台只提供试听片段时，插件返回歌曲信息和试听提示，宿主跳过下载和缓存。
- **识曲**：用户发送音频片段，返回匹配的歌曲。
- **标签**：`tag_format` 为 `netease163key`，宿主据此写入网易云的元数据标签。
