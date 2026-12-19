package bot

import (
	"context"
	"strings"
	"unicode"

	"github.com/XiaoMengXinX/TuneweaveBot/internal/provider"
)

// 只允许切换一次。备用平台必须已经加载且可以下载。
func (a *App) authFallback(name string) string {
	p, _ := a.providers.Get(name)
	source, ok := p.(interface{ AuthFallback() string })
	if !ok {
		return ""
	}
	dest := source.AuthFallback()
	if _, ok := a.providers.Get(dest); !ok || dest == name || !a.auth.CanDownload(dest) {
		return ""
	}
	return dest
}

func (a *App) canFetch(name string) bool {
	return a.auth.CanDownload(name) || a.authFallback(name) != ""
}

func (a *App) matchFallback(ctx context.Context, ref provider.Ref, dest string) (provider.Ref, error) {
	src, err := a.providers.Metadata(ctx, ref)
	if err != nil {
		return provider.Ref{}, err
	}
	if src == nil || src.Title == "" || len(src.Artists) == 0 || src.DurationMS <= 0 {
		return provider.Ref{}, provider.ErrNoResult
	}
	key := a.searchCacheKeyOf(dest, src.Title+" "+src.Artists[0])
	items, err := a.searchProvider(ctx, key)
	if err != nil {
		return provider.Ref{}, err
	}
	title, artist := matchText(src.Title), matchText(src.Artists[0])
	if title == "" || artist == "" {
		return provider.Ref{}, provider.ErrNoResult
	}
	var best provider.Ref
	// 搜索结果只精确到整秒，保留版本名并在同名同艺人中选时长最接近的录音。
	bestDelta := 0
	for _, item := range items {
		if item.Provider != dest || item.ID == "" || item.DurationMS <= 0 || len(item.Artists) == 0 ||
			matchText(item.Title) != title || matchText(item.Artists[0]) != artist || len(item.Artists) != len(src.Artists) {
			continue
		}
		same := true
		for i := 1; i < len(src.Artists); i++ {
			if matchText(src.Artists[i]) != matchText(item.Artists[i]) {
				same = false
				break
			}
		}
		if !same {
			continue
		}
		delta := item.DurationMS - src.DurationMS
		if delta < 0 {
			delta = -delta
		}
		if delta > 1000 {
			continue
		}
		if best.ID == "" || delta < bestDelta {
			best, bestDelta = item.Ref, delta
		}
	}
	if best.ID == "" {
		return provider.Ref{}, provider.ErrNoResult
	}
	return best, nil
}

func matchText(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) || unicode.IsPunct(r) {
			return -1
		}
		return unicode.ToLower(r)
	}, s)
}
