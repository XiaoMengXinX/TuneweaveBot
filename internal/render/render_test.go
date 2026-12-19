package render

import (
	"strings"
	"testing"
	"time"
	"unicode/utf16"
	"unicode/utf8"
)

func TestEscapeInTemplates(t *testing.T) {
	caption := MusicCaption("<b>歌名&</b>", "歌手", "专辑", "mp3", 1.5, 320, "网易云音乐", "TuneweaveBot")
	if strings.Contains(caption, "<b>歌名") {
		t.Errorf("caption 未转义: %s", caption)
	}
	if !strings.Contains(caption, "&lt;b&gt;歌名&amp;&lt;/b&gt;") {
		t.Errorf("caption 转义结果错误: %s", caption)
	}

	info := SongInfo("雨き声残響", "ゆめこ & <歌手>", "最新热歌慢摇92")
	if info != "「雨き声残響」- ゆめこ &amp; &lt;歌手&gt;\n专辑: 最新热歌慢摇92" {
		t.Errorf("歌曲信息格式错误: %s", info)
	}
	if got := RecognizeResult("雨き声残響", "ゆめこ & <歌手>", "最新热歌慢摇92"); got != "🎵 识别成功\n「雨き声残響」- ゆめこ &amp; &lt;歌手&gt;\n专辑: 最新热歌慢摇92" {
		t.Errorf("识曲结果格式错误: %s", got)
	}
	if caption != "「&lt;b&gt;歌名&amp;&lt;/b&gt;」- 歌手\n专辑: 专辑\n#网易云音乐 #mp3 1.50MB 320.00kbps\nvia @TuneweaveBot" {
		t.Errorf("caption 格式错误: %s", caption)
	}

	status := MusicStatus("a<b", "c&d", "mp3", Downloading)
	if status != "a&lt;b\n专辑: c&amp;d\n格式: mp3\n下载中..." {
		t.Errorf("状态消息格式错误: %q", status)
	}

	about := About("go1.22", "v3<a", "sha", "2024", "darwin/arm64", []string{"netease"})
	if strings.Contains(about, "v3<a") {
		t.Errorf("about 未转义: %s", about)
	}

	info = StatusInfo("群<名>", "group_link", 1, 2, 3, 4, 5)
	if strings.Contains(info, "群<名>") {
		t.Errorf("status 未转义: %s", info)
	}
	if !strings.Contains(info, `href="https://t.me/group_link"`) {
		t.Errorf("群聊应生成 t.me 链接: %s", info)
	}
}

func TestMusicWithoutAlbum(t *testing.T) {
	if got := MusicStatus("Song", "  ", "m4a", Downloading); got != "Song\n格式: m4a\n"+Downloading {
		t.Fatal(got)
	}
	got := MusicCaption("Song", "Artist", "", "m4a", 3.33, 129.5, "YouTube Music", "Bot")
	if !strings.HasPrefix(got, "「Song」- Artist\n#YouTube #m4a ") {
		t.Fatal(got)
	}
}

func TestSearchProviderHashtag(t *testing.T) {
	got := SearchItemProvider(1, "Song", "Artist", "YouTube Music")
	if !strings.Contains(got, "<i>#YouTube</i>") {
		t.Fatal(got)
	}
}

func TestStatusInfoChatVariants(t *testing.T) {
	private := StatusInfo("", "alice", 42, 42, 1, 1, 1)
	if !strings.Contains(private, `tg://user?id=42`) {
		t.Errorf("私聊应生成 tg://user 链接: %s", private)
	}
	plain := StatusInfo("群名", "", 1, 2, 3, 4, 5)
	if !strings.Contains(plain, "[群名]") {
		t.Errorf("匿名群应展示标题: %s", plain)
	}
}

func TestTransferWithInfo(t *testing.T) {
	const mb = 1024 * 1024
	bar := TransferProgress("1.5 MB/s", 3*mb, 10*mb)
	if got, want := TransferWithInfo("散歩道", "散歩道", "flac", Downloading, "1.5 MB/s", 3*mb, 10*mb), "散歩道\n专辑: 散歩道\n格式: flac\n下载中...\n"+bar; got != want {
		t.Errorf("TransferWithInfo = %q, want %q", got, want)
	}
	if got, want := TransferWithInfo("a", "b", "", Downloading, "1.5 MB/s", 3*mb, 10*mb), "a\n专辑: b\n下载中...\n"+bar; got != want {
		t.Errorf("TransferWithInfo 无格式 = %q, want %q", got, want)
	}
}

func TestTransferProgress(t *testing.T) {
	const mb = 1024 * 1024
	cases := []struct {
		written, total int64
		want           string
	}{
		{3 * mb, 10 * mb, "<code>[======>             ]  30%</code>\n<code>3.00/10.00 MB  1.5 MB/s</code>"},
		{10 * mb, 10 * mb, "<code>[====================] 100%</code>\n<code>10.00/10.00 MB  1.5 MB/s</code>"},
		{0, 10 * mb, "<code>[>                   ]   0%</code>\n<code>0.00/10.00 MB  1.5 MB/s</code>"},
		// 大小未知
		{3 * mb, 0, "<code>3.00 MB  1.5 MB/s</code>"},
	}
	for _, c := range cases {
		if got := TransferProgress("1.5 MB/s", c.written, c.total); got != c.want {
			t.Errorf("TransferProgress(%d, %d) = %q, want %q", c.written, c.total, got, c.want)
		}
	}
}

func TestLyricCaption(t *testing.T) {
	if got := LyricCaption("<a> & b"); got != "<blockquote expandable>&lt;a&gt; &amp; b</blockquote>" {
		t.Errorf("LyricCaption = %q", got)
	}
	for _, tt := range []struct {
		name      string
		lyric     string
		truncated bool
	}{
		{name: "exact limit", lyric: strings.Repeat("a", 1024)},
		{name: "ascii", lyric: strings.Repeat("a", 1500), truncated: true},
		{name: "cjk", lyric: strings.Repeat("歌词\n", 400), truncated: true},
		{name: "surrogate pairs", lyric: "a" + strings.Repeat("🎵", 600), truncated: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			text := strings.TrimSuffix(strings.TrimPrefix(LyricCaption(tt.lyric), "<blockquote expandable>"), "</blockquote>")
			length := len(utf16.Encode([]rune(text)))
			if !utf8.ValidString(text) || length > 1024 {
				t.Fatalf("caption text has %d UTF-16 units: %q", length, text)
			}
			if !tt.truncated {
				if text != tt.lyric {
					t.Errorf("caption changed: %q", text)
				}
				return
			}
			if !strings.HasSuffix(text, "…") || !strings.HasPrefix(tt.lyric, strings.TrimSuffix(text, "…")) || length < 1023 {
				t.Errorf("caption = %q (%d units), want longest prefix with ellipsis", text, length)
			}
		})
	}
}

func TestSearchItem(t *testing.T) {
	for _, tt := range []struct {
		n    int
		want string
	}{
		{n: 1, want: "<code>1. </code> <code>&lt;Song&gt; - A&amp;B</code>\n"},
		{n: 10, want: "<code>10.</code> <code>&lt;Song&gt; - A&amp;B</code>\n"},
	} {
		if got := SearchItem(tt.n, "<Song>", "A&B"); got != tt.want {
			t.Errorf("SearchItem(%d) = %q, want %q", tt.n, got, tt.want)
		}
	}
	if got := SearchPage(2, 5); got != "<code>第[2/5]页</code>\n" {
		t.Errorf("SearchPage = %q", got)
	}
}

func TestPluginManifest(t *testing.T) {
	out := PluginManifest("网易云<音乐>", "netease", []byte(`{"name":"<x>"}`))
	if !strings.Contains(out, "&lt;x&gt;") || strings.Contains(out, "<x>") || !strings.Contains(out, "网易云&lt;音乐&gt;") {
		t.Errorf("manifest 未转义: %s", out)
	}
	long := PluginManifest("n", "n", []byte(strings.Repeat("字", manifestLimit+10)))
	if !strings.Contains(long, "已截断") || utf8.RuneCountInString(long) > 4096 {
		t.Errorf("超长 manifest 未截断，长度 %d", utf8.RuneCountInString(long))
	}
}

func TestPluginStatusList(t *testing.T) {
	items := []PluginStatus{
		{Name: "netease", DisplayName: "网易云音乐", Version: "1.0.0", Build: "7f302d5 2026-11-02T21:50:19Z",
			Capabilities: []string{"provider", "auth"}, Instances: 2, Enabled: true, MemoryBytes: 12 << 20, Default: true, Auth: "ok", Updatable: true, Path: "plugins/netease.wasm.gz"},
		{Name: "example", DisplayName: "示例", Version: "0.1.0", Capabilities: []string{"provider"}, Instances: 1, Enabled: true, MemoryBytes: 3 << 20, Path: "plugins/example.wasm"},
		{Name: "spare", DisplayName: "spare", Path: "plugins/spare.wasm"},
	}
	out := PluginStatusList(items)
	if strings.Contains(out, "已登录") {
		t.Fatal("unexpected login badge")
	}
	for _, state := range []string{"guest", "unknown"} {
		if !strings.Contains(PluginStatusList([]PluginStatus{{Enabled: true, Auth: state}}), LoginStatus(state)) {
			t.Fatalf("missing %s", state)
		}
	}
	for _, want := range []string{"默认  12.0 MB", "3.0 MB", "已停用", "WASM线性内存合计 15.0 MB", "/plugin 插件名"} {
		if !strings.Contains(out, want) {
			t.Errorf("列表缺少 %q:\n%s", want, out)
		}
	}
	out = PluginDetails(items[0]) + PluginDetails(items[1]) + PluginDetails(items[2])
	for _, want := range []string{"网易云音乐</b> (<code>netease</code>)（默认）", "v1.0.0（7f302d5 2026-11-02T21:50:19Z）",
		"常驻池容量 2", "登录：已登录", "自动更新：已启用", "v0.1.0（无构建信息）", "自动更新：未声明更新地址", "WASM线性内存：12.0 MB", "plugins/spare.wasm"} {
		if !strings.Contains(out, want) {
			t.Errorf("状态缺少 %q:\n%s", want, out)
		}
	}
	if strings.Count(out, "登录：") != 1 {
		t.Errorf("不需要登录的插件不应显示登录状态:\n%s", out)
	}
}

func TestStatusLines(t *testing.T) {
	if got := PluginLine("网易云音乐", "netease", "1.0.0", "7f302d5 2026-11-02T22:00:55Z"); got != "网易云音乐 (netease) v1.0.0 [7f302d5 2026-11-02T22:00:55Z]" {
		t.Errorf("PluginLine = %q", got)
	}
	if got := PluginLine("示例", "example", "0.1.0", ""); got != "示例 (example) v0.1.0" {
		t.Errorf("无构建信息时不应显示括号: %q", got)
	}
	if got := LoginStatus("ok"); got != "已登录" {
		t.Errorf("LoginStatus = %q", got)
	}
}

func TestNoAudio(t *testing.T) {
	if got := NoAudio(""); got != GetURLFailed {
		t.Errorf("无原因时 = %q", got)
	}
	if got := NoAudio("需购买<专辑>"); got != "无法获取这首歌：需购买&lt;专辑&gt;" {
		t.Errorf("NoAudio = %q", got)
	}
}

func TestSpeed(t *testing.T) {
	for in, want := range map[float64]string{0: "0 KB/s", 512 * 1024: "512 KB/s", 3 * 1024 * 1024: "3.00 MB/s"} {
		if got := Speed(in); got != want {
			t.Errorf("Speed(%v) = %q, want %q", in, got, want)
		}
	}
}

func TestRuntimeInfo(t *testing.T) {
	for d, want := range map[time.Duration]string{
		42 * time.Second:                "42秒",
		5 * time.Minute:                 "5分钟",
		3*time.Hour + 2*time.Minute:     "3小时2分钟",
		3*24*time.Hour + 4*time.Hour:    "3天4小时",
		2*24*time.Hour + 30*time.Minute: "2天",
	} {
		if got := Uptime(d); got != want {
			t.Errorf("Uptime(%v) = %q, want %q", d, got, want)
		}
	}
	if got := Bytes(512); got != "512 B" {
		t.Errorf("Bytes(512) = %q", got)
	}
	if got := Bytes(90 << 20); got != "90.0 MB" {
		t.Errorf("Bytes(90MB) = %q", got)
	}
	if got := RuntimeInfo(time.Hour, 90<<20, 30<<20); got != "<b>[运行状态]</b>\n运行时长: 1小时\nGo运行时内存: 90.0 MB（堆 30.0 MB）" {
		t.Errorf("RuntimeInfo = %q", got)
	}
}
