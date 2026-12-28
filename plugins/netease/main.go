// Command netease 是 TuneweaveBot 的网易云音乐 WASM 插件。
package main

import (
	"fmt"
	"strings"

	"github.com/XiaoMengXinX/TuneweaveBot/pluginsdk"
)

const (
	providerName = "netease"
	displayName  = "网易云音乐"
	providerCode = "ne"
)

// Config 是 [plugins.netease] 段传入的配置。
type Config struct {
	MusicU string `json:"music_u"`
	Level  string `json:"level"`
}

var client *apiClient

// pluginVersion 也被 build-plugins.sh 读取，写入发布用的 version.json。
const pluginVersion = "1.2.1"

// 构建时由 -ldflags -X 注入；更新地址只在发布构建中注入，本地构建不参与自动更新。
var (
	commitSHA  string
	buildTime  string
	updateURL  string
	versionURL string
)

// c-shared reactor 不会执行 main，插件在 init 中注册。
func init() {
	pluginsdk.Register(pluginsdk.Plugin{
		Manifest: pluginsdk.Manifest{
			Name:             providerName,
			DisplayName:      displayName,
			Version:          pluginVersion,
			Commit:           commitSHA,
			BuildTime:        buildTime,
			UpdateURL:        updateURL,
			VersionURL:       versionURL,
			Code:             providerCode,
			CredentialKeys:   []string{"music_u", "expired"},
			DefaultTagFormat: pluginsdk.TagFormatNetease163Key,
			Commands: []pluginsdk.Command{
				{Name: "netease", Description: "使用网易云音乐点歌"},
				{Name: "program", Description: "按节目 ID 点歌", Usage: "<节目 ID>", Type: pluginsdk.CommandTemplate, Template: "https://music.163.com/program?id={args}"},
			},
			Resources: pluginsdk.Resources{Instances: 4},
			LinkHosts: []string{"music.163.com", "163cn.tv", "163cn.link"},
			HTTPAllowedHosts: []string{
				"music.163.com",
				"interface.music.163.com",
				"163cn.tv",
				"163cn.link",
			},
			ConfigSchema: []pluginsdk.ConfigField{
				{Key: "music_u", Type: "string", Default: "", Secret: true, Comment: "网易云登录 Cookie（MUSIC_U），留空则用 /login 扫码或提交 token 登录"},
				{Key: "level", Type: "string", Default: "hires", Comment: "音质: standard/higher/lossless/hires/jyeffect/sky/jymaster，账号无权限时自动降级"},
			},
		},
		Init:       initPlugin,
		Provider:   provider{},
		Recognizer: recognizer{},
		Auth:       authenticator{},
	})
}

func main() {}

func initPlugin(c *pluginsdk.Context, credential string) error {
	cfg := Config{Level: "hires"}
	if err := c.Config(&cfg); err != nil {
		return pluginsdk.Fail(pluginsdk.CodeInvalidRequest, "invalid plugin config")
	}
	client = newAPIClient(pluginsdk.NewHTTPClient(), cfg.Level)
	client.host = c

	if credential == "" {
		credential = cfg.MusicU
		if value, found, err := c.KVGet("music_u"); err == nil && found {
			credential = string(value)
		}
	}
	if credential != "" {
		client.SetMUSICU(credential)
	}
	return nil
}

// provider 实现 pluginsdk.Provider 及其搜索、歌词、归一化能力。
type provider struct{}

func (provider) Match(_ *pluginsdk.Context, text string) (*pluginsdk.Ref, error) {
	return match(text), nil
}

func (provider) Canonicalize(_ *pluginsdk.Context, ref pluginsdk.Ref) (pluginsdk.Ref, error) {
	return canonicalize(ref)
}

func (provider) Metadata(_ *pluginsdk.Context, ref pluginsdk.Ref) (*pluginsdk.TrackSummary, error) {
	return metadata(ref)
}

func (provider) Resolve(c *pluginsdk.Context, ref pluginsdk.Ref) (*pluginsdk.Track, error) {
	track, err := resolve(ref)
	if track != nil {
		logResolve(c, ref, track, err)
	}
	return track, err
}

func (provider) Search(c *pluginsdk.Context, keyword string, limit, offset int) ([]pluginsdk.TrackSummary, int, error) {
	return client.SearchSongs(c, keyword, limit, offset)
}

func (provider) Lyrics(_ *pluginsdk.Context, ref pluginsdk.Ref) (*pluginsdk.Lyric, error) {
	return lyrics(ref)
}

// logResolve 以 debug 级别记录解析到的音频（请求音质、实际格式、码率与大小）或无音源原因。
func logResolve(c *pluginsdk.Context, ref pluginsdk.Ref, t *pluginsdk.Track, err error) {
	if noAudio, ok := err.(*pluginsdk.NoAudio); ok {
		c.Log(pluginsdk.LevelDebug, fmt.Sprintf("歌曲 %s 无可用音源（code=%d，fee=%d）", ref.ID, noAudio.Code, noAudio.Fee))
		return
	}
	if err == nil {
		c.Log(pluginsdk.LevelDebug, fmt.Sprintf("歌曲 %s 请求音质 %s，实际为 %s（%d kbps，%.2f MiB）", ref.ID, client.level, strings.ToUpper(t.Ext), t.BitRate/1000, float64(t.Size)/(1<<20)))
	}
}
