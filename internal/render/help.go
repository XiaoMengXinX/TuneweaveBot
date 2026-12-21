package render

import (
	"fmt"
	"strings"
	"unicode/utf8"
)

// HelpSource 是 /help 中列出的一个音乐来源（provider）。
type HelpSource struct {
	Name        string
	DisplayName string
	Code        string
	Default     bool
}

// HelpCommand 是插件声明的一个命令。
type HelpCommand struct {
	Name        string
	Usage       string
	Description string
}

// Help 列出所有面向普通用户的命令与可用来源。
func Help(sources []HelpSource, commands []HelpCommand, botUsername string) string {
	var b strings.Builder
	line := func(cmd, desc string) {
		fmt.Fprintf(&b, "%s — %s\n", Escape(cmd), desc)
	}

	b.WriteString("<b>🎵 点歌</b>\n")
	line("/music <ID/关键词/链接>", "用默认来源点歌")
	line("/music <来源> <ID/关键词>", "从指定来源点歌")
	for i, s := range sources {
		if i == 2 {
			break
		}
		fmt.Fprintf(&b, "　例：<code>/music %s 晴天</code>\n", Escape(s.Name))
	}
	b.WriteString("直接发送分享链接也能点歌\n")

	b.WriteString("\n<b>🔍 搜索</b>\n")
	line("/search [来源] <关键词>", "搜索歌曲，点数字按钮发送，可翻页")

	b.WriteString("\n<b>📝 歌词</b>\n")
	line("/lyric [来源] <ID/关键词>", "发送歌词文件；也可回复含分享链接的消息")

	b.WriteString("\n<b>🎤 听歌识曲</b>\n")
	line("/recognize", "回复一段含音乐的语音，识别是哪首歌")

	if len(commands) > 0 {
		b.WriteString("\n<b>🧩 插件命令</b>\n")
		for _, c := range commands {
			line(strings.TrimSpace("/"+c.Name+" "+c.Usage), Escape(c.Description))
		}
	}

	if len(sources) == 0 {
		b.WriteString("\n<b>📦 可用来源</b>\n尚未启用音源插件，管理员可在面板的“插件管理”页安装\n")
	} else {
		b.WriteString("\n<b>📦 可用来源</b>（写插件名或短 code）\n")
		for _, s := range sources {
			fmt.Fprintf(&b, "%s：<code>%s</code> / <code>%s</code>", Escape(s.DisplayName), Escape(s.Name), Escape(s.Code))
			if s.Default {
				b.WriteString("（默认）")
			}
			b.WriteString("\n")
		}
	}

	b.WriteString("\n<b>💬 其他</b>\n")
	line("/status", "缓存与插件状态")
	line("/about", "关于本 bot")
	line("/help", "显示本帮助")
	fmt.Fprintf(&b, "在任意聊天输入 <code>@%s 关键词或链接</code> 使用 inline 模式，输入 <code>@%s help</code> 查看用法",
		Escape(botUsername), Escape(botUsername))
	return b.String()
}

// PluginStatus 是 /plugin 中一个插件的状态。
type PluginStatus struct {
	Name                  string
	DisplayName           string
	Version               string
	Build                 string // commit 与构建时间，空表示未注入
	Capabilities          []string
	Instances             int
	MemoryBytes           int64
	Enabled               bool
	Default               bool
	Auth                  string
	AuthCheck, AuthNotify bool
	Updatable             bool
	Path                  string
}

func PluginStatusList(items []PluginStatus) string {
	var b strings.Builder
	b.WriteString("<b>插件管理</b>\n")
	if len(items) == 0 {
		b.WriteString("\n尚未安装插件。可在面板的“插件管理”页安装，或将插件文件放入插件目录后发送 /reload")
		return b.String()
	}
	var total int64
	for _, p := range items {
		fmt.Fprintf(&b, "\n<b>%s</b>  ", Escape(p.DisplayName))
		if !p.Enabled {
			b.WriteString("已停用")
			continue
		}
		total += p.MemoryBytes
		if p.Default {
			b.WriteString("默认  ")
		}
		b.WriteString(Bytes(uint64(p.MemoryBytes)))
		if label := LoginStatus(p.Auth); label != "" && p.Auth != "ok" {
			fmt.Fprintf(&b, "  %s", label)
		}
	}
	fmt.Fprintf(&b, "\n\nWASM线性内存合计 %s（含临时实例）", Bytes(uint64(total)))
	b.WriteString("\n选择插件查看详情，或发送 <code>/plugin 插件名</code> 查看 manifest")
	return b.String()
}

func PluginDetails(p PluginStatus) string {
	var b strings.Builder
	if !p.Enabled {
		return fmt.Sprintf("<b>%s</b>（已停用）\n文件：<code>%s</code>", Escape(p.Name), Escape(p.Path))
	}
	fmt.Fprintf(&b, "<b>%s</b> (<code>%s</code>)", Escape(p.DisplayName), Escape(p.Name))
	if p.Default {
		b.WriteString("（默认）")
	}
	build := p.Build
	if build == "" {
		build = "无构建信息"
	}
	fmt.Fprintf(&b, "\n版本：v%s（%s）\n", Escape(p.Version), Escape(build))
	fmt.Fprintf(&b, "能力：%s\n常驻池容量 %d\nWASM线性内存：%s（含临时实例）\n", Escape(strings.Join(p.Capabilities, "/")), p.Instances, Bytes(uint64(p.MemoryBytes)))
	if label := LoginStatus(p.Auth); label != "" {
		fmt.Fprintf(&b, "登录：%s\n", label)
	}
	update := "未声明更新地址"
	if p.Updatable {
		update = "支持"
	}
	fmt.Fprintf(&b, "在线更新：%s\n文件：<code>%s</code>", update, Escape(p.Path))
	return b.String()
}

// manifestLimit 给 Telegram 4096 字符的消息上限留出标签与提示的余量。
const manifestLimit = 3800

// PluginManifest 以 JSON 代码块展示 manifest，超长时截断。
func PluginManifest(displayName, name string, manifest []byte) string {
	text := string(manifest)
	truncated := false
	if utf8.RuneCountInString(text) > manifestLimit {
		text = string([]rune(text)[:manifestLimit])
		truncated = true
	}
	out := fmt.Sprintf("<b>%s</b> (<code>%s</code>) manifest\n<pre><code class=\"language-json\">%s</code></pre>",
		Escape(displayName), Escape(name), Escape(text))
	if truncated {
		out += "\n（内容过长，已截断）"
	}
	return out
}

func PluginNotFound(name string) string {
	return fmt.Sprintf("未找到插件 <code>%s</code>，发送 /plugin 查看已安装的插件", Escape(name))
}
