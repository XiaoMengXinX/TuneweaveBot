package bot

import (
	"regexp"
	"slices"
	"strings"
	"sync"
	"unicode"

	"github.com/longbridgeapp/opencc"
	"golang.org/x/text/unicode/norm"

	"github.com/XiaoMengXinX/TuneweaveBot/internal/provider"
)

var (
	featuredArtist = regexp.MustCompile(`(?i)\s*[(（](?:(?:feat|ft)(?:\.\s*|\s+)|合作(?:演出|音乐人)[：:]\s*)((?:[^()（）]|[(（][^()（）]+[)）])+)[)）]`)
	withArtist     = regexp.MustCompile(`(?i)\s*[(（]with\s+([^()（）]+)[)）]$`)
	filmCredit     = regexp.MustCompile(`(?i)^(.+) \((?:From "([^"]+)"|Movie: ([^()]+))\)$`)
	guestSeparator = regexp.MustCompile(`,\s+|、| & `)
)

// 有的平台把合作艺人写在标题里，同时也可能在艺人列表中署名。
func recordingCredits(song provider.TrackSummary) (string, []string) {
	return candidateCredits(song, nil)
}

func candidateCredits(song provider.TrackSummary, sourceArtists []string) (string, []string) {
	artists := make([]string, len(song.Artists))
	for i, name := range song.Artists {
		artists[i] = matchText(name)
	}
	title := song.Title
	if m := featuredArtist.FindStringSubmatchIndex(title); m != nil {
		guests := title[m[2]:m[3]]
		// 署名中的 & 也可能属于组合名，先按两边的完整艺名核对。
		names := []string{guests}
		if !hasCredit(song.Artists, guests) && !hasCredit(sourceArtists, guests) {
			names = guestSeparator.Split(guests, -1)
		}
		for _, name := range names {
			guest := matchText(name)
			if guest != "" && !slices.Contains(artists, guest) {
				artists = append(artists, guest)
			}
		}
		title = strings.TrimSpace(title[:m[0]] + title[m[1]:])
	} else if m := withArtist.FindStringSubmatchIndex(title); m != nil && hasCredit(song.Artists, title[m[2]:m[3]]) {
		// “with”也可能是版本说明，仅在已有对应署名时去掉后缀。
		title = strings.TrimSpace(title[:m[0]])
	}
	slices.Sort(artists)
	return title, artists
}

func hasCredit(artists []string, name string) bool {
	return slices.ContainsFunc(artists, func(artist string) bool { return strings.EqualFold(artist, name) })
}

func artistAlias(name, artist string) bool {
	// 部分独唱艺人以“本名 (English Name)”展示。
	local, alias, ok := strings.Cut(artist, " (")
	return ok && strings.HasSuffix(alias, ")") && hasCJK(local) &&
		isLatinName(name) && matchText(strings.TrimSuffix(alias, ")")) == name
}

func hasCJK(s string) bool {
	return strings.IndexFunc(s, func(r rune) bool {
		return unicode.In(r, unicode.Han, unicode.Hiragana, unicode.Katakana, unicode.Hangul)
	}) >= 0
}

func isLatinName(s string) bool {
	letters := false
	for _, r := range s {
		if unicode.Is(unicode.Latin, r) {
			letters = true
		} else if !unicode.IsDigit(r) {
			return false
		}
	}
	return letters
}

// 只接受原名后的拉丁字母译名，或同一标题的数字0和字母O两种拼写。
func hasTitleAlias(candidate, title string) bool {
	original, alias, ok := strings.Cut(candidate, " - ")
	if !ok {
		return false
	}
	// 双语原名后可能再次附上“罗马音 - 译名”。
	if translation, tail, ok := strings.Cut(alias, " - "); ok && hasCJK(original) && matchText(original+translation) == title {
		roman, repeated, ok := strings.Cut(tail, " - ")
		return ok && matchText(translation) == matchText(repeated) && isTranslation(roman) && isTranslation(translation)
	}
	if matchText(original) != title {
		return false
	}
	normalized := matchText(alias)
	if !hasCJK(title) {
		return strings.ReplaceAll(title, "0", "o") == normalized
	}
	return isTranslation(alias)
}

func isTranslation(alias string) bool {
	if !isLatinName(matchText(alias)) {
		return false
	}
	for _, word := range strings.FieldsFunc(strings.ToLower(alias), func(r rune) bool {
		return !unicode.IsLetter(r)
	}) {
		switch word {
		case "live", "remix", "mix", "acoustic", "instrumental", "version", "ver", "edit",
			"remaster", "remastered", "cover", "karaoke", "sped", "slowed", "demo", "feat", "ft",
			"clean", "explicit", "unplugged", "mono", "stereo", "dub", "extended", "rework", "reprise",
			"vocal", "inst", "tv", "piano":
			return false
		}
	}
	return true
}

var chineseConverter = sync.OnceValues(func() (*opencc.OpenCC, error) { return opencc.New("t2s") })

func matchText(s string) string {
	if songLocale(s) == "zh-TW" {
		if cc, err := chineseConverter(); err == nil {
			if simplified, err := cc.Convert(s); err == nil {
				s = simplified
			}
		}
	}
	return strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) || unicode.IsPunct(r) || r == 0x200e {
			return -1
		}
		return unicode.ToLower(r)
	}, norm.NFC.String(s))
}

// 用专辑名核对电影原声的片名或译名。
func albumTitleAlias(name, raw, album string) bool {
	if album == "" {
		return false
	}
	if movie := filmCredit.FindStringSubmatch(raw); movie != nil {
		// 电影名必须与专辑一致，且候选不能指向另一部电影。
		film := matchText(movie[2] + movie[3])
		if film == "" || film != matchText(album) {
			return false
		}
		if other := filmCredit.FindStringSubmatch(name); other != nil {
			return matchText(other[1]) == matchText(movie[1]) && matchText(other[2]+other[3]) == film
		}
		return matchText(movie[1]) == matchText(name)
	}
	title := matchText(raw)
	if !hasCJK(title) {
		return false
	}
	base, rest, ok := strings.Cut(name, " (")
	if !ok || !hasCJK(base) {
		return false
	}
	alias, suffix, ok := strings.Cut(rest, ")")
	return ok && strings.HasPrefix(suffix, " - ") && isTranslation(alias) && matchText(base+suffix) == title && matchText(album) == matchText(base+alias)
}

func bilingualCandidate(src, local provider.TrackSummary, dest string, items, previous []provider.TrackSummary) provider.Ref {
	for _, item := range items {
		if item.Provider != dest || item.ID == "" || item.DurationMS <= 0 || durationDelta(item.DurationMS, src.DurationMS) > 1000 {
			continue
		}
		if bilingualMatch(src, local, item) {
			return item.Ref
		}
		// 反向核对时，备用平台的两组名字也必须来自同一首录音。
		for _, original := range previous {
			if original.ID == item.ID && original.Provider == dest && original.DurationMS == item.DurationMS && bilingualMatch(original, item, src) {
				return item.Ref
			}
		}
	}
	return provider.Ref{}
}

// 两种语言的名字来自同一曲目 ID，组合时只接受完整的两段。
func pairedName(candidate, original, local string) bool {
	if candidate == "" || original == "" || local == "" {
		return false
	}
	if candidate == original || candidate == local {
		return true
	}
	return hasCJK(original) != hasCJK(local) && (candidate == original+local || candidate == local+original)
}

func bilingualMatch(src, local, item provider.TrackSummary) bool {
	if len(src.Artists) == 0 || len(src.Artists) != len(local.Artists) {
		return false
	}
	a, firstCredits := recordingCredits(src)
	b, secondCredits := recordingCredits(local)
	c, credits := recordingCredits(item)
	if len(firstCredits) != len(src.Artists) || len(secondCredits) != len(local.Artists) || len(credits) != len(src.Artists) ||
		!pairedName(matchText(c), matchText(a), matchText(b)) {
		return false
	}
	// 已有完整署名时按集合比对，避免本地化重排后把同一名字绑定给两人。
	if slices.Equal(credits, firstCredits) || slices.Equal(credits, secondCredits) {
		return credits[0] != ""
	}
	if slices.Equal(firstCredits, secondCredits) {
		return false
	}
	for i, artist := range src.Artists {
		first, second := matchText(artist), matchText(local.Artists[i])
		if first != second && (slices.Contains(firstCredits, second) || slices.Contains(secondCredits, first)) {
			return false
		}
		j := slices.IndexFunc(credits, func(s string) bool { return pairedName(s, first, second) })
		if j < 0 {
			return false
		}
		credits = slices.Delete(credits, j, j+1)
	}
	return true
}
