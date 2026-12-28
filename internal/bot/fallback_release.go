package bot

import (
	"context"
	"crypto/rand"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/XiaoMengXinX/TuneweaveBot/internal/fetch"
	"github.com/XiaoMengXinX/TuneweaveBot/internal/provider"
	"github.com/XiaoMengXinX/TuneweaveBot/internal/tagging"
)

type releaseKey struct{ track, locale string }

func (a *App) release(ctx context.Context, ref provider.Ref, locale string) (*provider.Track, error) {
	key := releaseKey{ref.Key(), locale}
	if t, ok := a.releases.get(key, time.Now()); ok {
		return t, nil
	}
	p, _ := a.providers.Get(ref.Provider)
	reader, ok := p.(interface {
		Release(context.Context, provider.Ref, string) (*provider.Track, error)
	})
	if !ok {
		return nil, provider.ErrUnsupported
	}
	t, err := reader.Release(ctx, ref, locale)
	if err != nil {
		return nil, err
	}
	if t == nil || t.ID != ref.ID || t.Provider != ref.Provider || t.Title == "" || len(t.Artists) == 0 || t.DurationMS <= 0 {
		return nil, provider.ErrNoResult
	}
	release := &provider.Track{
		Ref: provider.Ref{Provider: t.Provider, ID: t.ID}, Title: t.Title, Artists: t.Artists,
		DurationMS: t.DurationMS, CoverURL: t.CoverURL,
		Extra: map[string]string{"release_date": t.Extra["release_date"]},
	}
	a.releases.store(key, release, time.Now(), searchCacheTTL)
	return release, nil
}

var remasterSuffix = regexp.MustCompile(`(?i) - (?:remastered [0-9]{4}|[0-9]{4} remaster(?:ed)?)$`)

// 仅决定是否值得请求发行说明。最终比对保留版本和年份。
func releaseCandidates(song provider.TrackSummary, dest string, items []provider.TrackSummary) []provider.TrackSummary {
	var candidates []provider.TrackSummary
	title, _ := recordingCredits(song)
	base := matchText(remasterSuffix.ReplaceAllString(title, ""))
	if base == "" {
		return nil
	}
	for _, item := range items {
		// 发行时长允许相差3秒，搜索页的整秒时长还可能比播放器多2秒。
		if item.Provider != dest || item.ID == "" || item.DurationMS <= 0 || durationDelta(item.DurationMS, song.DurationMS) > 5000 || len(item.Artists) == 0 {
			continue
		}
		name, _ := recordingCredits(item)
		if matchText(name) != base && !hasTitleAlias(name, base) {
			continue
		}
		if bandAlias(song.Artists[0], item.Artists[0]) || groupCredit(song, item.Artists) {
			candidates = append(candidates, item)
		}
	}
	return candidates
}

func bandAlias(a, b string) bool {
	first := strings.TrimPrefix(strings.ToLower(a), "the ")
	second := strings.TrimPrefix(strings.ToLower(b), "the ")
	name := matchText(first)
	return name != "" && name == matchText(second)
}

// 一侧列出组合及成员，另一侧只列组合。两边的组合简称须完整一致。
func groupCredit(src provider.TrackSummary, artists []string) bool {
	if len(src.Artists) < 2 || len(artists) != 1 || featuredArtist.MatchString(src.Title) || withArtist.MatchString(src.Title) {
		return false
	}
	group, alias, ok := strings.Cut(src.Artists[0], " (")
	if !ok || !strings.HasSuffix(alias, ")") || !hasCJK(alias) || !isLatinName(matchText(group)) {
		return false
	}
	name, _, _ := strings.Cut(artists[0], " ")
	return strings.EqualFold(group, name)
}

func (a *App) verifyRelease(ctx context.Context, ref provider.Ref, item, src provider.TrackSummary, locale string) (provider.Ref, error) {
	candidate := item.Ref
	t, err := a.release(ctx, candidate, "")
	if err != nil {
		if noRecording(err) {
			return provider.Ref{}, provider.ErrNoResult
		}
		return provider.Ref{}, &musicFailure{provider: candidate.Provider, cause: err}
	}
	delta := durationDelta(t.DurationMS, src.DurationMS)
	if delta > 3000 {
		return provider.Ref{}, provider.ErrNoResult
	}
	album := t.Summary()
	title, artists := recordingCredits(src)
	releaseTitle, credits := recordingCredits(*album)
	sameTitle := matchText(title) == matchText(releaseTitle)
	if !sameTitle {
		name, _ := recordingCredits(item)
		_, alias, _ := strings.Cut(name, " - ")
		if !hasTitleAlias(name, matchText(title)) || matchText(alias) != matchText(releaseTitle) {
			return provider.Ref{}, provider.ErrNoResult
		}
	}
	sameArtists := slices.Equal(artists, credits)
	if sameTitle && sameArtists && delta <= 1000 {
		return candidate, nil
	}
	// Spotify embed 的艺人列表最多显示十位。只有完整前缀匹配时才继续核对封面。
	truncated := ref.Provider == "spotify" && len(src.Artists) == 10 && len(artists) == len(src.Artists) && len(t.Artists) > len(src.Artists) &&
		slices.EqualFunc(src.Artists, t.Artists[:len(src.Artists)], func(a, b string) bool { return matchText(a) == matchText(b) })
	band := len(artists) == 1 && len(credits) == 1 && bandAlias(src.Artists[0], t.Artists[0])
	group := sameTitle && delta <= 1000 && len(credits) == 1 && groupCredit(src, t.Artists)
	if !sameArtists && !truncated && !band && !group {
		return provider.Ref{}, provider.ErrNoResult
	}
	source, err := a.release(ctx, ref, locale)
	if err != nil {
		if noRecording(err) {
			return provider.Ref{}, provider.ErrNoResult
		}
		return provider.Ref{}, &musicFailure{provider: ref.Provider, cause: err}
	}
	if durationDelta(source.DurationMS, src.DurationMS) > 1000 || !slices.Equal(source.Artists, src.Artists) {
		return provider.Ref{}, provider.ErrNoResult
	}
	s, d := source.Extra["release_date"], t.Extra["release_date"]
	if (delta > 1000 || !sameTitle || group) && (s == "" || d == "") {
		return provider.Ref{}, provider.ErrNoResult
	}
	if s != "" && d != "" && s != d {
		return provider.Ref{}, provider.ErrNoResult
	}
	if !a.sameArtwork(ctx, source.CoverURL, t.CoverURL) {
		if ctx.Err() != nil {
			return provider.Ref{}, ctx.Err()
		}
		return provider.Ref{}, provider.ErrNoResult
	}
	return candidate, nil
}

func (a *App) artwork(ctx context.Context, url string) (*tagging.CoverSample, error) {
	if sample, ok := a.covers.get(url, time.Now()); ok {
		return sample, nil
	}
	name := "art-" + rand.Text()
	if err := a.dl.DownloadFile(ctx, fetch.Request{URL: url, FileName: name, MaxBytes: tagging.MaxCoverBytes}); err != nil {
		return nil, err
	}
	path := filepath.Join(a.cacheDir, name)
	defer os.Remove(path)
	sample, err := tagging.SampleCover(ctx, path)
	if err == nil {
		a.covers.store(url, sample, time.Now(), searchCacheTTL)
	}
	return sample, err
}

func (a *App) sameArtwork(ctx context.Context, left, right string) bool {
	if left == "" || right == "" {
		return false
	}
	first, err := a.artwork(ctx, left)
	if err != nil {
		return false
	}
	second, err := a.artwork(ctx, right)
	if err != nil {
		return false
	}
	// 同版跨平台缩略图因压缩和裁切存在约 3–9 级的平均通道偏差。
	return first.MeanDifference(second) <= 10
}
