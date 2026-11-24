// 示例 provider 插件：演示最小可用的 WASM 插件结构，返回固定数据。
//
// 构建：NAME=example bash build-plugins.sh
// 配置：
//
//	[plugins]
//	default = "example"
//
//	[plugins.example]
//	audio_url_template = "https://example.com/audio/{id}.mp3"
package main

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/XiaoMengXinX/TuneweaveBot/pluginsdk"
)

const (
	pluginName  = "example"
	displayName = "示例音乐"
	pluginCode  = "ex"
)

var config struct {
	AudioURLTemplate string `json:"audio_url_template"`
}

// c-shared reactor 不会执行 main，插件在 init 中注册。
func init() {
	pluginsdk.Register(pluginsdk.Plugin{
		Manifest: pluginsdk.Manifest{
			Name:        pluginName,
			DisplayName: displayName,
			Version:     "1.0.0",
			Code:        pluginCode,
			Commands: []pluginsdk.Command{
				{Name: "example", Description: "示例 provider 点歌"},
			},
			HTTPAllowedHosts: []string{"example.com"},
			ConfigSchema: []pluginsdk.ConfigField{
				{Key: "audio_url_template", Type: "string", Default: "https://example.com/audio/{id}.mp3", Comment: "音频地址模板，{id} 替换为曲目 ID"},
			},
		},
		Init: func(c *pluginsdk.Context, _ string) error {
			config.AudioURLTemplate = "https://example.com/audio/{id}.mp3"
			return c.Config(&config)
		},
		Provider: provider{},
	})
}

func main() {}

// provider 实现 pluginsdk.Provider，以及可选的 Searcher 与 LyricsProvider。
type provider struct{}

func (provider) Match(_ *pluginsdk.Context, text string) (*pluginsdk.Ref, error) {
	id := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(text), pluginCode+":"))
	if id == "" || strings.ContainsAny(id, " \t\n") {
		return nil, nil
	}
	ref := makeRef(id)
	return &ref, nil
}

func (provider) Resolve(_ *pluginsdk.Context, ref pluginsdk.Ref) (*pluginsdk.Track, error) {
	if ref.ID == "" {
		return nil, pluginsdk.Fail(pluginsdk.CodeNotFound, "missing id")
	}
	return &pluginsdk.Track{
		Ref:          makeRef(ref.ID),
		Title:        "示例歌曲 " + ref.ID,
		Artists:      []string{"示例歌手"},
		Album:        "示例专辑",
		DurationMS:   180000,
		AudioURL:     strings.ReplaceAll(config.AudioURLTemplate, "{id}", ref.ID),
		Ext:          "mp3",
		ProviderName: displayName,
	}, nil
}

func (provider) Search(_ *pluginsdk.Context, keyword string, limit, offset int) ([]pluginsdk.TrackSummary, int, error) {
	items := make([]pluginsdk.TrackSummary, 0, limit)
	for i := range limit {
		id := strconv.Itoa(offset + i + 1)
		items = append(items, pluginsdk.TrackSummary{
			Ref:        makeRef(id),
			Title:      fmt.Sprintf("%s (%s)", keyword, id),
			Artists:    []string{"示例歌手"},
			Album:      "示例专辑",
			DurationMS: 180000,
		})
	}
	return items, 42, nil
}

func (provider) Lyrics(_ *pluginsdk.Context, ref pluginsdk.Ref) (*pluginsdk.Lyric, error) {
	return &pluginsdk.Lyric{
		LRC:     "[00:00.00]示例歌词\n[00:05.00]示例音乐 " + ref.ID,
		Title:   "示例歌曲 " + ref.ID,
		Artists: []string{"示例歌手"},
		Album:   "示例专辑",
	}, nil
}

func makeRef(id string) pluginsdk.Ref {
	link := "https://example.com/track/" + id
	return pluginsdk.Ref{Provider: pluginName, ID: id, PageURL: link, ShareText: link}
}
