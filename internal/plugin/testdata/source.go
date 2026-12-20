package main

import (
	"strings"

	"github.com/XiaoMengXinX/TuneweaveBot/pluginsdk"
)

// name 在构建时用 -X main.name 指定，一份源码可生成多个音源插件。
var name = "source"

func init() {
	pluginsdk.Register(pluginsdk.Plugin{
		Manifest: pluginsdk.Manifest{Name: name, DisplayName: name, Version: "1.0.0", Code: name[:2]},
		Provider: source{},
	})
}

func main() {}

type source struct{}

func (source) Match(_ *pluginsdk.Context, text string) (*pluginsdk.Ref, error) {
	id, ok := strings.CutPrefix(text, name+"-")
	if !ok {
		return nil, nil
	}
	return &pluginsdk.Ref{ID: id}, nil
}

func (source) Resolve(_ *pluginsdk.Context, ref pluginsdk.Ref) (*pluginsdk.Track, error) {
	return nil, pluginsdk.Fail(pluginsdk.CodeNotFound, ref.ID)
}
