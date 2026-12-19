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
	a.resumeDownloads(ctx, src.Name())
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
