package bot

import (
	"bytes"
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sirupsen/logrus"
	"golang.org/x/sync/semaphore"
	"gorm.io/gorm/logger"

	"github.com/XiaoMengXinX/TuneweaveBot/internal/logging"
	"github.com/XiaoMengXinX/TuneweaveBot/internal/provider"
	"github.com/XiaoMengXinX/TuneweaveBot/internal/store"
)

type fallbackSource struct{ *fakeProvider }

func (fallbackSource) AuthFallback() string { return "alternate" }

type alternate struct{ *fakeProvider }

func (alternate) Name() string { return "alternate" }
func (alternate) Code() string { return "alt" }

func TestLoginFallback(t *testing.T) {
	tg, rec := newTestBot(t)
	a := newTestApp(tg)
	a.workCtx = t.Context()
	a.musicSem = semaphore.NewWeighted(1)
	src, dst := fallbackSource{newFakeProvider()}, alternate{newFakeProvider()}
	var err error
	a.providers, err = provider.NewRegistry(src.Name(), src, dst)
	if err != nil {
		t.Fatal(err)
	}
	a.store, err = store.Open(filepath.Join(t.TempDir(), "db"), logger.Discard)
	if err != nil {
		t.Fatal(err)
	}
	defer a.store.Close()
	ctx := t.Context()
	ref := provider.Ref{Provider: src.Name(), ID: "source"}
	original := provider.TrackSummary{Ref: ref, Title: "A Song", Artists: []string{"Singer"}, DurationMS: 213560}
	src.metadataFn = func(context.Context, provider.Ref) (*provider.TrackSummary, error) { return &original, nil }
	src.resolveFn = func(context.Context, provider.Ref) (*provider.Track, error) { return nil, provider.ErrAuthRequired }
	results := []provider.TrackSummary{
		{Ref: provider.Ref{ID: "live"}, Title: "A Song (Live)", Artists: original.Artists, DurationMS: 214000},
		{Ref: provider.Ref{ID: "cover"}, Title: original.Title, Artists: []string{"Cover"}, DurationMS: 214000},
		{Ref: provider.Ref{ID: "short"}, Title: original.Title, Artists: original.Artists, DurationMS: 150000},
	}
	dst.searchFn = func(context.Context, string, int, int) ([]provider.TrackSummary, int, error) {
		return results, len(results), nil
	}
	_, miss := a.matchFallback(ctx, ref, dst.Name())
	if !errors.Is(miss, provider.ErrNoResult) {
		t.Fatalf("wrong recording: %v", miss)
	}
	original.Title = "B Song"
	results = append(results, provider.TrackSummary{Ref: provider.Ref{ID: "correct"}, Title: "b song", Artists: original.Artists, DurationMS: 214000})
	if err := a.store.Save(&store.SongInfo{Provider: dst.Name(), TrackID: "correct", SongName: "B Song", FileID: "cached"}); err != nil {
		t.Fatal(err)
	}
	src.searchFn = func(context.Context, string, int, int) ([]provider.TrackSummary, int, error) {
		return []provider.TrackSummary{original}, 1, nil
	}
	if _, err := a.searchTracks(ctx, src.Name(), "query"); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		var sent store.SongInfo
		if err := a.processMusic(ctx, ref, musicTarget{chatID: 42}, func(s store.SongInfo) { sent = s }); err != nil {
			t.Fatal(err)
		}
		if sent.Provider != dst.Name() || sent.TrackID != "correct" || !rec.has("/sendAudio") || a.auth.Available(src.Name()) {
			t.Fatal("expected alternate cached track after login failure")
		}
	}
	if _, ok := a.store.GetByRef(ref.Provider, ref.ID); ok {
		t.Fatal("alternate polluted original cache")
	}
	items, err := a.searchTracks(ctx, src.Name(), "query")
	if err != nil || len(items) == 0 || items[0].Provider != dst.Name() {
		t.Fatal("keyword fallback failed")
	}
	if cached, ok := a.cachedSearch(src.Name(), "query"); !ok || cached[0].Provider != dst.Name() {
		t.Fatal("panel cache did not switch to alternate")
	}
	a.setLoginStatus(t.Context(), src.Name(), true, 0)
	if cached, ok := a.cachedSearch(src.Name(), "query"); !ok || cached[0].Provider != src.Name() {
		t.Fatal("original cache unavailable after login")
	}
	src.searchFn = func(context.Context, string, int, int) ([]provider.TrackSummary, int, error) {
		return nil, 0, provider.ErrRateLimited
	}
	if _, err := a.searchTracks(ctx, src.Name(), "limited"); !errors.Is(err, provider.ErrRateLimited) {
		t.Fatal("rate limits must be reported separately")
	}

	if _, ok, err := a.store.DeleteByRef(dst.Name(), "correct"); !ok || err != nil {
		t.Fatalf("clear alternate cache: %v", err)
	}
	dst.resolveFn = func(context.Context, provider.Ref) (*provider.Track, error) {
		return nil, errors.New("alternate failure")
	}
	ctx = logging.WithRequest(ctx, "telegram")
	err = a.processMusic(ctx, ref, musicTarget{chatID: 42}, nil)
	if err == nil || !strings.Contains(err.Error(), "alternate failure") {
		t.Fatalf("expected alternate failure: %v", err)
	}
	var buf bytes.Buffer
	a.log.SetLevel(logrus.ErrorLevel)
	a.log.SetOutput(&buf)
	a.log.SetFormatter(logging.Formatter{})
	a.logMusicError(ctx, miss)
	a.logMusicError(ctx, err)
	original.Title = "Uncached"
	dst.searchFn = func(context.Context, string, int, int) ([]provider.TrackSummary, int, error) {
		return nil, 0, provider.ErrRateLimited
	}
	_, err = a.matchFallback(ctx, provider.Ref{Provider: src.Name(), ID: "uncached"}, dst.Name())
	if !errors.Is(err, provider.ErrRateLimited) {
		t.Fatalf("expected alternate search failure: %v", err)
	}
	a.logMusicError(ctx, err)
	a.logMusicError(ctx, errors.New("send failed"))
	logs := strings.Join(strings.Fields(buf.String()), " ")
	if !strings.Contains(logs, "| "+src.Name()+" | 歌曲 "+ref.Key()+" 匹配备用音源 alternate 失败：no result") ||
		!strings.Contains(logs, "| alternate | 歌曲 correct 解析失败：alternate failure") ||
		!strings.Contains(logs, "| alternate | 歌曲 "+src.Name()+":uncached 匹配备用音源 alternate 失败："+provider.ErrRateLimited.Error()) ||
		!strings.Contains(logs, "| telegram | send failed") {
		t.Fatalf("incorrect module: %s", &buf)
	}
}

func TestFallbackTitles(t *testing.T) {
	for _, tc := range []struct {
		title, candidate, artist string
		sourceMS, candidateMS    int
	}{
		{"N0 PLAN N0ISE", "N0 PLAN N0ISE - NO PLAN NOISE", "wagamama", 203553, 204000},
		{"ラムネ", "ラムネ - Ramune", "yosugala", 197826, 198000},
		{"スポットライト", "スポットライト - Spotlight", "PEDRO", 214192, 215000},
		{"クリスマスソング", "クリスマスソング - Christmas Song", "back number", 340080, 341000},
		{"春が灯り - When Spring Glows", "春が灯り - When Spring Glows - Harugatomori - When Spring Glows", "Kenshi Yonezu", 204776, 205000},
		{"花束 (Live)", "花束 (Live)", "back number", 286000, 287000},
	} {
		t.Run(tc.title, func(t *testing.T) {
			src := provider.TrackSummary{Title: tc.title, Artists: []string{tc.artist}, DurationMS: tc.sourceMS}
			item := provider.TrackSummary{
				Ref:   provider.Ref{Provider: "alternate", ID: "song"},
				Title: tc.candidate, Artists: src.Artists, DurationMS: tc.candidateMS,
			}
			got, verify := fallbackCandidate(src, "alternate", []provider.TrackSummary{item})
			if verify || got.ID != item.ID {
				t.Fatalf("got %q, verify=%v", got.ID, verify)
			}
		})
	}
}

func TestFallbackRecording(t *testing.T) {
	src := provider.TrackSummary{Title: "花束", Artists: []string{"back number"}, DurationMS: 286053}
	candidate := func(title string, delta int) provider.TrackSummary {
		return provider.TrackSummary{
			Ref:   provider.Ref{Provider: "alternate", ID: title},
			Title: title, Artists: src.Artists, DurationMS: src.DurationMS + delta,
		}
	}
	items := []provider.TrackSummary{candidate("花束 - Hanataba", 1001)}
	for _, suffix := range []string{"Clean", "Explicit", "Unplugged", "Live", "Acoustic", "Club Remix", "Instrumental", "Hanataba (Radio Edit)", "ライブ", "feat. Singer"} {
		items = append(items, candidate("花束 - "+suffix, 0))
	}
	if got, verify := fallbackCandidate(src, "alternate", items); !verify || got.ID != "花束 - Hanataba" {
		t.Fatalf("expected duration check, got %q, verify=%v", got.ID, verify)
	}
	items = append(items, candidate("花束 - Hanataba", 0), candidate("花束", 900),
		candidate("花束!", -500), candidate("花束 - Hanataba", 100))
	if got, verify := fallbackCandidate(src, "alternate", items); verify || got.ID != "花束!" {
		t.Fatalf("expected closest full title, got %q, verify=%v", got.ID, verify)
	}
}

func TestFallbackArtists(t *testing.T) {
	for _, tc := range []struct {
		source, candidate []string
		match             bool
	}{
		{[]string{"A2O LITE", "A2O"}, []string{"A2O", "A2O LITE"}, true},
		{[]string{"A2O LITE", "A2O"}, []string{"A2O", "A2O"}, false},
		{[]string{"A2O LITE", "A2O"}, []string{"A2O LITE"}, false},
		{[]string{"Crowd Lu"}, []string{"盧廣仲 (Crowd Lu)"}, true},
		{[]string{"Mc Jacare\u0301"}, []string{"Mc Jacaré"}, true},
		{[]string{"Crowd Lu"}, []string{"盧廣仲 (Crowd Lu Band)"}, false},
	} {
		src := provider.TrackSummary{Title: "Song", Artists: tc.source, DurationMS: 208000}
		item := provider.TrackSummary{Ref: provider.Ref{Provider: "alternate", ID: "id"}, Title: src.Title, Artists: tc.candidate, DurationMS: src.DurationMS}
		got, verify := fallbackCandidate(src, "alternate", []provider.TrackSummary{item})
		if verify || (got.ID == item.ID) != tc.match {
			t.Errorf("%v -> %v: got %q, %v", tc.source, tc.candidate, got.ID, verify)
		}
	}
}

func TestFallbackFeaturedArtists(t *testing.T) {
	src := provider.TrackSummary{
		Title: "Seven (feat. Latto) (Explicit Ver.)", Artists: []string{"Jung Kook", "Latto"}, DurationMS: 183550,
	}
	item := provider.TrackSummary{Ref: provider.Ref{Provider: "alternate", ID: "id"}, Artists: []string{"Jung Kook"}, DurationMS: 185000}
	for _, title := range []string{"Seven (feat. Latto)", "Seven - Clean Ver. (feat. Latto)", "Seven - Explicit Ver. (feat. Other)"} {
		item.Title = title
		if got, _ := fallbackCandidate(src, "alternate", []provider.TrackSummary{item}); got.ID != "" {
			t.Errorf("accepted wrong version %s", title)
		}
	}
	item.Title = "Seven - Explicit Ver. (feat. Latto)"
	if got, verify := fallbackCandidate(src, "alternate", []provider.TrackSummary{item}); got.ID != "id" || !verify {
		t.Fatalf("expected player check, got %v %v", got, verify)
	}
	src.Title = "Song (feat. B, C & D)"
	src.Artists = []string{"A", "B", "C", "D"}
	item.Artists = []string{"A"}
	item.DurationMS = src.DurationMS
	for _, title := range []string{"Song（feat. B、C、D）", "Song (合作演出：B, C & D)", "Song (ft. B, C & D)"} {
		item.Title = title
		if got, verify := fallbackCandidate(src, "alternate", []provider.TrackSummary{item}); got.ID != "id" || verify {
			t.Errorf("missed %s", title)
		}
	}
}

func TestFallbackWithEnsemble(t *testing.T) {
	src := provider.TrackSummary{Title: "Song (with B & His Orchestra)", Artists: []string{"A", "B & His Orchestra"}, DurationMS: 155933}
	item := provider.TrackSummary{Ref: provider.Ref{Provider: "alternate", ID: "track"}, Artists: []string{"A"}, DurationMS: 156000}
	for _, title := range []string{"Song（合作音乐人：B & His Orchestra）", "Song (feat. B & His Orchestra)"} {
		item.Title = title
		if got, _ := fallbackCandidate(src, "alternate", []provider.TrackSummary{item}); got.ID != item.ID {
			t.Errorf("missed %q", title)
		}
	}
	for _, title := range []string{"Song (feat. B)", "Song (with vocals)", "Song (feat. B & Other)"} {
		item.Title = title
		if got, _ := fallbackCandidate(src, "alternate", []provider.TrackSummary{item}); got.ID != "" {
			t.Errorf("accepted %q", title)
		}
	}
	src.Title, src.Artists = "Song", []string{"A", "BC"}
	item.Title = "Song (feat. B & C)"
	if got, _ := fallbackCandidate(src, "alternate", []provider.TrackSummary{item}); got.ID != "" {
		t.Error("combined two guests into one artist")
	}
	src.Title = "Song (with vocals)"
	item.Title, item.Artists = "Song", src.Artists
	if got, _ := fallbackCandidate(src, "alternate", []provider.TrackSummary{item}); got.ID != "" {
		t.Error("dropped version detail")
	}
}

type languageSource struct {
	fallbackSource
	local *provider.TrackSummary
	calls []string
}

func (p *languageSource) Recording(ctx context.Context, ref provider.Ref, lang string) (*provider.TrackSummary, error) {
	p.calls = append(p.calls, lang)
	if p.local != nil {
		return p.local, nil
	}
	return p.metadataFn(ctx, ref)
}

type languageTarget struct {
	alternate
	language, hit string
	calls         []string
}

func (p *languageTarget) SearchLanguage() string { return p.language }

func (p *languageTarget) SearchLocale(_ context.Context, keyword string, _, _ int, lang string) ([]provider.TrackSummary, int, error) {
	p.calls = append(p.calls, lang)
	if lang != p.hit {
		return nil, 0, nil
	}
	return []provider.TrackSummary{{Ref: provider.Ref{ID: "right"}, Title: strings.TrimSuffix(keyword, " Artist"), Artists: []string{"Artist"}, DurationMS: 120000}}, 1, nil
}

func TestFallbackLanguageOrder(t *testing.T) {
	for _, tc := range []struct {
		title, language, hit   string
		wantSource, wantSearch []string
	}{
		{"中文", "zh-CN", "en", []string{"zh-TW", "en"}, []string{"zh-TW", "en"}},
		{"涙の対価", "zh-CN", "en", []string{"ja", "en"}, []string{"ja", "en"}},
		{"노래", "zh-CN", "ko", []string{"ko"}, []string{"ko"}},
		{"Song", "zh-CN", "en", []string{"en"}, []string{"en"}},
		{"中文", "zh-tw", "en", []string{"zh-TW", "en"}, []string{"en"}},
		{"Song", "en", "", []string{"en"}, nil},
		{"歌の名前", "en", "", []string{"ja", "en"}, []string{"ja"}},
	} {
		t.Run(tc.title+"/"+tc.language, func(t *testing.T) {
			a := newTestApp(nil)
			src := &languageSource{fallbackSource: fallbackSource{newFakeProvider()}}
			dst := &languageTarget{alternate: alternate{newFakeProvider()}, language: tc.language, hit: tc.hit}
			var err error
			a.providers, err = provider.NewRegistry(src.Name(), src, dst)
			if err != nil {
				t.Fatal(err)
			}
			ref := provider.Ref{Provider: src.Name(), ID: "source"}
			src.metadataFn = func(context.Context, provider.Ref) (*provider.TrackSummary, error) {
				return &provider.TrackSummary{Ref: ref, Title: tc.title, Artists: []string{"Artist"}, DurationMS: 120000}, nil
			}
			dst.searchFn = func(context.Context, string, int, int) ([]provider.TrackSummary, int, error) {
				return nil, 0, nil
			}
			got, err := a.matchFallback(t.Context(), ref, dst.Name())
			if tc.hit == "" {
				if !errors.Is(err, provider.ErrNoResult) {
					t.Fatalf("unexpected match: %v, %v", got, err)
				}
			} else if err != nil || got.ID != "right" {
				t.Fatalf("missing match: %v, %v", got, err)
			}
			if !slices.Equal(src.calls, tc.wantSource) || !slices.Equal(dst.calls, tc.wantSearch) {
				t.Fatalf("recordings %v, searches %v, want %v/%v", src.calls, dst.calls, tc.wantSource, tc.wantSearch)
			}
		})
	}
}

func TestFallbackLocalizedSourceWithDefaultLanguage(t *testing.T) {
	src := localSource{fallbackSource{newFakeProvider()}}
	dst := &languageTarget{alternate: alternate{newFakeProvider()}, language: "zh-TW"}
	a := newTestApp(nil)
	var err error
	a.providers, err = provider.NewRegistry(src.Name(), src, dst)
	if err != nil {
		t.Fatal(err)
	}
	ref := provider.Ref{Provider: src.Name(), ID: "source"}
	src.metadataFn = func(context.Context, provider.Ref) (*provider.TrackSummary, error) {
		return &provider.TrackSummary{Ref: ref, Title: "玻璃", Artists: []string{"湯令山"}, DurationMS: 185040}, nil
	}
	dst.searchFn = func(context.Context, string, int, int) ([]provider.TrackSummary, int, error) {
		return []provider.TrackSummary{{Ref: provider.Ref{ID: "right"}, Title: "玻璃", Artists: []string{"Gareth.T"}, DurationMS: 185000}}, 1, nil
	}
	got, err := a.findFallback(t.Context(), ref, dst.Name())
	if err != nil || got.ID != "right" || len(dst.calls) != 0 {
		t.Fatalf("localized match %v, searches %v, err %v", got, dst.calls, err)
	}
}

func TestFallbackRechecksCachedSearchWithLocalizedCredits(t *testing.T) {
	a := newTestApp(nil)
	src := &languageSource{fallbackSource: fallbackSource{newFakeProvider()}}
	dst := &localTarget{alternate: alternate{newFakeProvider()}, language: "en"}
	ref := provider.Ref{Provider: src.Name(), ID: "source"}
	src.local = &provider.TrackSummary{Ref: ref, Title: "Song", Artists: []string{"Singer", "Guest"}, DurationMS: 180000}
	src.metadataFn = func(context.Context, provider.Ref) (*provider.TrackSummary, error) {
		return &provider.TrackSummary{Ref: ref, Title: "Song", Artists: []string{"Singer", "Alias"}, DurationMS: 180000}, nil
	}
	dst.player = provider.TrackSummary{Ref: provider.Ref{Provider: dst.Name(), ID: "song"}, Title: "Song", Artists: src.local.Artists, DurationMS: 180000}
	calls := 0
	dst.searchFn = func(context.Context, string, int, int) ([]provider.TrackSummary, int, error) {
		calls++
		row := dst.player
		row.DurationMS += 2000
		return []provider.TrackSummary{row}, 1, nil
	}
	var err error
	a.providers, err = provider.NewRegistry(src.Name(), src, dst)
	if err != nil {
		t.Fatal(err)
	}
	got, err := a.findFallback(t.Context(), ref, dst.Name())
	if err != nil || got.ID != "song" || calls != 1 {
		t.Fatalf("match %v, err %v, searches %d", got, err, calls)
	}
}

func TestFallbackWithoutLocalizedSource(t *testing.T) {
	src := fallbackSource{newFakeProvider()}
	dst := &languageTarget{alternate: alternate{newFakeProvider()}, language: "zh-CN", hit: "en"}
	a := newTestApp(nil)
	var err error
	a.providers, err = provider.NewRegistry(src.Name(), src, dst)
	if err != nil {
		t.Fatal(err)
	}
	ref := provider.Ref{Provider: src.Name(), ID: "source"}
	src.metadataFn = func(context.Context, provider.Ref) (*provider.TrackSummary, error) {
		return &provider.TrackSummary{Ref: ref, Title: "Song", Artists: []string{"Artist"}, DurationMS: 120000}, nil
	}
	dst.searchFn = func(context.Context, string, int, int) ([]provider.TrackSummary, int, error) { return nil, 0, nil }
	got, err := a.findFallback(t.Context(), ref, dst.Name())
	if err != nil || got.ID != "right" {
		t.Fatalf("match %v, err %v", got, err)
	}
}

type localSource struct{ fallbackSource }

func (p localSource) Recording(_ context.Context, ref provider.Ref, locale string) (*provider.TrackSummary, error) {
	if locale != "zh-TW" {
		return nil, provider.ErrUnsupported
	}
	return &provider.TrackSummary{Ref: ref, Title: "玻璃", Artists: []string{"Gareth.T"}, DurationMS: 185040}, nil
}

func (p *localTarget) SearchLanguage() string { return p.language }

type localTarget struct {
	language string
	alternate
	player provider.TrackSummary
	calls  int
}

func (p *localTarget) SearchLocale(_ context.Context, keyword string, _, _ int, locale string) ([]provider.TrackSummary, int, error) {
	if locale != "zh-TW" || keyword != "玻璃 Gareth.T" {
		return nil, 0, provider.ErrUnsupported
	}
	p.calls++
	return []provider.TrackSummary{{
		Ref: provider.Ref{Provider: p.Name(), ID: "right"}, Title: "玻璃", Artists: []string{"Gareth.T"}, DurationMS: 187000,
	}}, 1, nil
}

func (p *localTarget) Recording(_ context.Context, _ provider.Ref, _ string) (*provider.TrackSummary, error) {
	return &p.player, nil
}

func TestFallbackLocaleAndDuration(t *testing.T) {
	a := newTestApp(nil)
	src := localSource{fallbackSource{newFakeProvider()}}
	dst := &localTarget{alternate: alternate{newFakeProvider()}}
	var err error
	a.providers, err = provider.NewRegistry(src.Name(), src, dst)
	if err != nil {
		t.Fatal(err)
	}
	ref := provider.Ref{Provider: src.Name(), ID: "source"}
	calls := 0
	src.metadataFn = func(context.Context, provider.Ref) (*provider.TrackSummary, error) {
		calls++
		return &provider.TrackSummary{Ref: ref, Title: "玻璃", Artists: []string{"Gareth.T"}, DurationMS: 185040}, nil
	}
	dst.searchFn = func(context.Context, string, int, int) ([]provider.TrackSummary, int, error) {
		return []provider.TrackSummary{{Ref: provider.Ref{ID: "other"}, Title: "glass", Artists: []string{"Gareth.T"}, DurationMS: 186000}}, 1, nil
	}
	ctx := t.Context()
	dst.player = provider.TrackSummary{Ref: provider.Ref{ID: "wrong"}, DurationMS: 185000}
	if _, err := a.matchFallback(ctx, ref, dst.Name()); !errors.Is(err, provider.ErrNoResult) {
		t.Fatalf("wrong player ID: %v", err)
	}
	dst.player.ID = "right"
	dst.player.DurationMS = 187000
	if _, err := a.matchFallback(ctx, ref, dst.Name()); !errors.Is(err, provider.ErrNoResult) {
		t.Fatalf("wrong duration: %v", err)
	}
	dst.player.DurationMS = 185000
	for range 2 {
		if got, err := a.matchFallback(ctx, ref, dst.Name()); err != nil || got.ID != "right" {
			t.Fatalf("got %q, %v", got.ID, err)
		}
	}
	if calls != 3 || dst.calls != 1 {
		t.Fatalf("metadata calls=%d, localized searches=%d", calls, dst.calls)
	}
	items, ok := a.cachedSearch(dst.Name(), "玻璃 Gareth.T")
	if !ok || len(items) != 1 || items[0].ID != "other" {
		t.Fatal("localized search replaced default results")
	}
}

func TestFallbackBilingualCredits(t *testing.T) {
	src := provider.TrackSummary{Title: "seesaw (Feat. IU)", Artists: []string{"Crush", "IU"}, DurationMS: 180000}
	local := provider.TrackSummary{Title: "삐그덕 (Feat. 아이유)", Artists: []string{"Crush", "아이유"}, DurationMS: src.DurationMS}
	item := provider.TrackSummary{Ref: provider.Ref{Provider: "alternate", ID: "same"}, Title: "삐그덕 (seesaw) (feat. 아이유(IU))", Artists: []string{"Crush"}, DurationMS: 180900}
	for _, tc := range []struct {
		title string
		ok    bool
	}{
		{"seesaw (Feat. IU)", true},
		{"seesaw (Feat. Other)", false},
		{"seesaw (Feat. IU) - Live", false},
	} {
		src.Title = tc.title
		if got := bilingualCandidate(src, local, "alternate", []provider.TrackSummary{item}, nil); (got.ID != "") != tc.ok {
			t.Errorf("%s: %v", tc.title, got)
		}
	}
	src.Title, src.Artists = "yours", []string{"데이먼스 이어 Damons year"}
	item.Title, item.Artists = "yours", []string{"데이먼스 이어"}
	first := item
	first.Artists = []string{"Damons year"}
	for _, id := range []string{"same", "other"} {
		first.ID = id
		if got := bilingualCandidate(src, src, "alternate", []provider.TrackSummary{item}, []provider.TrackSummary{first}); (got.ID != "") != (id == item.ID) {
			t.Errorf("previous ID %s: %v", id, got)
		}
	}
}

func TestFallbackAlbum(t *testing.T) {
	for _, tc := range []struct {
		original, title, album string
		ok                     bool
	}{
		{"幾分之幾 - 電影主題曲", "幾分之幾 (You Complete Me) - 電影主題曲", "幾分之幾 (You Complete Me)", true},
		{"幾分之幾 - 電影主題曲", "幾分之幾 (Live) - 電影主題曲", "幾分之幾 (Live)", false},
		{"幾分之幾 - 電影主題曲", "幾分之幾 (You Complete Me) - 電影主題曲", "Other", false},
		{`Tum Ho Toh (From "Saiyaara")`, "Tum Ho Toh (Movie: Saiyaara)", "Saiyaara", true},
		{`Tum Ho Toh (From "Saiyaara")`, "Tum Ho Toh (Movie: Other)", "Saiyaara", false},
		{`Tum Ho Toh (From "Saiyaara")`, "Tum Ho Toh", "Other", false},
		{"演员", "演員", "", true},
	} {
		src := provider.TrackSummary{Title: tc.original, Artists: []string{"artist"}, DurationMS: 185000}
		item := provider.TrackSummary{Ref: provider.Ref{Provider: "alt", ID: "id"}, Title: tc.title, Album: tc.album, Artists: src.Artists, DurationMS: 185000}
		if got, _ := fallbackCandidate(src, "alt", []provider.TrackSummary{item}); (got.ID != "") != tc.ok {
			t.Errorf("%s / %s: %v", tc.title, tc.album, got)
		}
	}
}

func TestFallbackConflictingVersions(t *testing.T) {
	src := provider.TrackSummary{Title: "Song", Artists: []string{"A", "B"}, DurationMS: 180000}
	local := src
	local.Artists = []string{"B", "A"}
	item := src
	item.Artists = []string{"A", "A"}
	if bilingualMatch(src, local, item) {
		t.Fatal("duplicated artist accepted")
	}
	item.Title = "Song (Live)"
	if playerMatches(src, local, item) {
		t.Fatal("live player recording accepted")
	}
}

func TestTranslationRejectsVersionSuffix(t *testing.T) {
	for alias, want := range map[string]bool{
		"Spring Sunshine": true, "Off Vocal": false, "Inst.": false, "TV Size": false, "Piano Ver.": false, "Live": false,
	} {
		if got := isTranslation(alias); got != want {
			t.Errorf("isTranslation(%q) = %v", alias, got)
		}
	}
}
