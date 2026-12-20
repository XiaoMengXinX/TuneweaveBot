package bot

import (
	"encoding/base64"
	"strings"

	"github.com/XiaoMengXinX/TuneweaveBot/internal/provider"
)

// parseStartParam 解析 start 参数。纯数字是旧版链接，归到默认音源。
func (a *App) parseStartParam(arg string) (provider.Ref, bool) {
	arg = strings.TrimSpace(arg)
	if arg == "" {
		return provider.Ref{}, false
	}
	if isDigits(arg) {
		return a.providers.DefaultRef(arg)
	}
	return a.decodeRef(arg)
}

// parseRefArg 解析编码引用，纯数字 ID 归到默认音源；provider:id 形式交由调用方回退到 Match 处理。
func (a *App) parseRefArg(arg string) (provider.Ref, bool) {
	if isDigits(arg) {
		return a.providers.DefaultRef(arg)
	}
	return a.decodeRef(arg)
}

// encodeRef 把引用编码为 <来源 code>_<base64url>，只含 [A-Za-z0-9_-]，用于 start 参数、
// 按钮和 /music 参数。引用始终带来源，默认音源变化后仍指向原来的歌曲。
func (a *App) encodeRef(ref provider.Ref) string {
	code := ref.Provider
	if p, ok := a.providers.Get(ref.Provider); ok {
		code = p.Code()
	}
	payload := ref.ID
	if ref.Sub != "" {
		payload = ref.Sub + ":" + ref.ID
	}
	return code + "_" + base64.RawURLEncoding.EncodeToString([]byte(payload))
}

func (a *App) decodeRef(s string) (provider.Ref, bool) {
	code, payload, ok := strings.Cut(s, "_")
	if !ok {
		return provider.Ref{}, false
	}
	p, ok := a.providers.Lookup(code)
	if !ok {
		return provider.Ref{}, false
	}
	raw, err := base64.RawURLEncoding.DecodeString(payload)
	if err != nil {
		return provider.Ref{}, false
	}
	ref := provider.Ref{Provider: p.Name()}
	if sub, id, found := strings.Cut(string(raw), ":"); found {
		ref.Sub, ref.ID = sub, id
	} else {
		ref.ID = string(raw)
	}
	if ref.ID == "" {
		return provider.Ref{}, false
	}
	return ref, true
}

func (a *App) refLink(ref provider.Ref) string {
	if p, ok := a.providers.Get(ref.Provider); ok {
		if link := p.PageURL(ref); link != "" {
			return link
		}
	}
	return ref.URL
}

func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}
