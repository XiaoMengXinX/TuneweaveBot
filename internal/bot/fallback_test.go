package bot

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"golang.org/x/sync/semaphore"
	"gorm.io/gorm/logger"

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
	if _, err := a.matchFallback(ctx, ref, dst.Name()); !errors.Is(err, provider.ErrNoResult) {
		t.Fatalf("wrong recording: %v", err)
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
	a.setLoginStatus(ctx, src.Name(), true, 0)
	if cached, ok := a.cachedSearch(src.Name(), "query"); !ok || cached[0].Provider != src.Name() {
		t.Fatal("original cache unavailable after login")
	}
	src.searchFn = func(context.Context, string, int, int) ([]provider.TrackSummary, int, error) {
		return nil, 0, provider.ErrRateLimited
	}
	if _, err := a.searchTracks(ctx, src.Name(), "limited"); !errors.Is(err, provider.ErrRateLimited) {
		t.Fatal("rate limits must be reported separately")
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

type localSource struct{ fallbackSource }

func (p localSource) Recording(_ context.Context, ref provider.Ref, locale string) (*provider.TrackSummary, error) {
	if locale != "zh-TW" {
		return nil, provider.ErrUnsupported
	}
	return &provider.TrackSummary{Ref: ref, Title: "玻璃", Artists: []string{"Gareth.T"}, DurationMS: 185040}, nil
}

type localTarget struct {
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
