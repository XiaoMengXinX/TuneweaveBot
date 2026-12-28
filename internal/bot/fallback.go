package bot

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/XiaoMengXinX/TuneweaveBot/internal/logging"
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

type matchKey struct {
	source, dest string
}

func (a *App) matchFallback(ctx context.Context, ref provider.Ref, dest string) (provider.Ref, error) {
	key := matchKey{source: ref.Key(), dest: dest}
	if found, ok := a.matches.get(key, time.Now()); ok {
		return found, nil
	}
	found, err := a.findFallback(ctx, ref, dest)
	if err != nil {
		source := ref.Provider
		if failure, ok := errors.AsType[*musicFailure](err); ok {
			source = failure.provider
		}
		return provider.Ref{}, &musicFailure{
			provider: source,
			cause:    fmt.Errorf("歌曲 %s:%s 匹配备用音源 %s 失败：%w", ref.Provider, logging.Field(ref.ID), dest, err),
		}
	}
	cached := found
	cached.ResolveData = ""
	a.matches.store(key, cached, time.Now(), searchCacheTTL)
	return found, nil
}

func (a *App) findFallback(ctx context.Context, ref provider.Ref, dest string) (provider.Ref, error) {
	src, err := a.providers.Metadata(ctx, ref)
	if err != nil {
		return provider.Ref{}, &musicFailure{provider: ref.Provider, cause: err}
	}
	if src == nil || src.Title == "" || len(src.Artists) == 0 || src.DurationMS <= 0 {
		return provider.Ref{}, provider.ErrNoResult
	}
	locale := songLocale(src.Title + " " + src.Artists[0])
	var defaultLanguage string
	target, _ := a.providers.Get(dest)
	if localized, ok := target.(interface{ SearchLanguage() string }); ok {
		defaultLanguage = localized.SearchLanguage()
	}
	var originalItems []provider.TrackSummary
	type pendingRelease struct {
		item   provider.TrackSummary
		source *provider.TrackSummary
		locale string
	}
	var pending []pendingRelease
	find := func(song *provider.TrackSummary, query, lang string) (provider.Ref, error) {
		if err := ctx.Err(); err != nil {
			return provider.Ref{}, err
		}
		key := a.searchCacheKeyOf(dest, query+" "+song.Artists[0])
		// 默认语言共用搜索缓存，本地化后的署名仍需重新比对。
		if !strings.EqualFold(lang, defaultLanguage) {
			key.locale = lang
		}
		items, err := a.searchProvider(ctx, key)
		if err != nil {
			return provider.Ref{}, &musicFailure{provider: dest, cause: err}
		}
		remaining := items
		for {
			best, verify := fallbackCandidate(*song, dest, remaining)
			if best.ID == "" {
				break
			}
			if !verify {
				return best, nil
			}
			meta, err := a.providers.Recording(ctx, best, lang)
			if err != nil && !noRecording(err) {
				return provider.Ref{}, &musicFailure{provider: best.Provider, cause: err}
			}
			if err == nil && playerMatches(*src, *song, *meta) {
				return best, nil
			}
			// 缓存中的切片由其他请求共享，跳过未通过复核的候选时保留原结果。
			remaining = slices.DeleteFunc(slices.Clone(remaining), func(item provider.TrackSummary) bool { return item.ID == best.ID })
		}
		if lang == "" && query == src.Title {
			originalItems = items
		} else if lang != "" {
			if paired := bilingualCandidate(*src, *song, dest, items, originalItems); paired.ID != "" {
				return paired, nil
			}
		}
		for _, near := range releaseCandidates(*song, dest, items) {
			pending = append(pending, pendingRelease{near, song, lang})
		}
		// 英文元数据有时缺少语言线索，改用时长相符的首个搜索结果。
		if locale == "" && len(items) > 0 && durationDelta(items[0].DurationMS, song.DurationMS) <= 1000 {
			locale = songLocale(items[0].Title + " " + strings.Join(items[0].Artists, " "))
		}
		return provider.Ref{}, provider.ErrNoResult
	}
	queries := []string{src.Title}
	if original, alias, ok := strings.Cut(src.Title, " - "); ok && hasCJK(original) && isTranslation(alias) {
		queries = append(queries, alias, original)
	}
	for _, query := range queries {
		if best, err := find(src, query, ""); !noRecording(err) {
			return best, err
		}
	}
	for _, lang := range []string{locale, "en"} {
		if lang == "" {
			continue
		}
		local, err := a.providers.Recording(ctx, ref, lang)
		if noRecording(err) {
			local = src
		} else if err != nil {
			return provider.Ref{}, &musicFailure{provider: ref.Provider, cause: err}
		} else if local.Title == "" || len(local.Artists) == 0 || local.DurationMS != src.DurationMS {
			continue
		} else if paired := bilingualCandidate(*src, *local, dest, originalItems, nil); paired.ID != "" {
			return paired, nil
		}
		if strings.EqualFold(lang, defaultLanguage) && local.Title == src.Title && slices.Equal(local.Artists, src.Artists) {
			continue
		}
		if best, err := find(local, local.Title, lang); !noRecording(err) {
			return best, err
		}
	}
	for _, candidate := range pending {
		if err := ctx.Err(); err != nil {
			return provider.Ref{}, err
		}
		best, err := a.verifyRelease(ctx, ref, candidate.item, *candidate.source, candidate.locale)
		if !noRecording(err) {
			return best, err
		}
	}
	return provider.Ref{}, provider.ErrNoResult
}

func playerMatches(src, local, player provider.TrackSummary) bool {
	if player.DurationMS <= 0 || durationDelta(player.DurationMS, src.DurationMS) > 1000 {
		return false
	}
	if player.Title == "" {
		return true
	}
	name, _ := recordingCredits(player)
	for _, song := range []provider.TrackSummary{src, local} {
		raw, _ := recordingCredits(song)
		title := matchText(raw)
		if matchText(name) == title || hasTitleAlias(name, title) {
			return true
		}
	}
	return false
}

func noRecording(err error) bool {
	return errors.Is(err, provider.ErrNoResult) || errors.Is(err, provider.ErrUnsupported) || errors.Is(err, provider.ErrNotFound)
}

func songLocale(text string) string {
	var locale string
	for _, r := range text {
		switch {
		case unicode.In(r, unicode.Hiragana, unicode.Katakana):
			return "ja"
		case unicode.Is(unicode.Hangul, r):
			return "ko"
		case unicode.Is(unicode.Han, r):
			locale = "zh-TW"
		}
	}
	return locale
}

func durationDelta(a, b int) int {
	return max(a, b) - min(a, b)
}

func fallbackCandidate(src provider.TrackSummary, dest string, items []provider.TrackSummary) (provider.Ref, bool) {
	raw, artists := recordingCredits(src)
	title := matchText(raw)
	if title == "" || len(artists) == 0 || artists[0] == "" {
		return provider.Ref{}, false
	}
	var best provider.Ref
	var bestExact bool
	var bestDelta int
	for _, item := range items {
		if item.Provider != dest || item.ID == "" || item.DurationMS <= 0 || len(item.Artists) == 0 {
			continue
		}
		delta := durationDelta(item.DurationMS, src.DurationMS)
		// 搜索时长实测比播放器最多多出两秒，超出一秒的候选还要核对播放器。
		if delta > 3000 {
			continue
		}
		name, credits := candidateCredits(item, src.Artists)
		if !slices.Equal(artists, credits) && !(len(artists) == 1 && len(credits) == 1 && artistAlias(artists[0], item.Artists[0])) {
			continue
		}
		exact := matchText(name) == title
		if !exact && !hasTitleAlias(name, title) && !albumTitleAlias(name, raw, item.Album) {
			continue
		}
		if best.ID == "" || betterCandidate(delta, exact, bestDelta, bestExact) {
			best, bestExact, bestDelta = item.Ref, exact, delta
		}
	}
	return best, bestDelta > 1000
}

// 优先选无需复核的结果，再比完整歌名和时差。
func betterCandidate(delta int, exact bool, bestDelta int, bestExact bool) bool {
	if (delta > 1000) != (bestDelta > 1000) {
		return delta <= 1000
	}
	if exact != bestExact {
		return exact
	}
	return delta < bestDelta
}
