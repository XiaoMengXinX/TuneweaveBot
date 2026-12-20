package bot

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/XiaoMengXinX/TuneweaveBot/internal/provider"
	"github.com/XiaoMengXinX/TuneweaveBot/internal/tagging"
)

type releaseProvider struct {
	*fakeProvider
	track provider.Track
	err   error
	calls int
}

func (p *releaseProvider) Name() string { return p.track.Provider }
func (p *releaseProvider) Code() string { return p.Name() }
func (p *releaseProvider) Release(context.Context, provider.Ref, string) (*provider.Track, error) {
	p.calls++
	return &p.track, p.err
}

func TestFallbackRelease(t *testing.T) {
	for _, tc := range []struct {
		version     string
		err         error
		wrongID, ok bool
	}{
		{"2013 Remaster", nil, false, true},
		{"2018 Remaster", nil, false, false},
		{"Classic Version", nil, false, false},
		{"2013 Remaster", nil, true, false},
		{"2013 Remaster", provider.ErrUnsupported, false, false},
		{"2013 Remaster", provider.ErrRateLimited, false, false},
	} {
		src := newFakeProvider()
		ref := provider.Ref{Provider: src.Name(), ID: "source"}
		src.metadataFn = func(context.Context, provider.Ref) (*provider.TrackSummary, error) {
			return &provider.TrackSummary{Ref: ref, Title: "Song - 2013 Remaster", Artists: []string{"A", "B"}, DurationMS: 180000}, nil
		}
		found := provider.Ref{Provider: "alternate", ID: "right"}
		dst := &releaseProvider{fakeProvider: newFakeProvider(), track: provider.Track{Ref: found, Title: "Song (" + tc.version + ")", Artists: []string{"B", "A"}, DurationMS: 180000}, err: tc.err}
		if tc.wrongID {
			dst.track.ID = "wrong"
		}
		dst.searchFn = func(context.Context, string, int, int) ([]provider.TrackSummary, int, error) {
			return []provider.TrackSummary{{Ref: found, Title: "Song", Artists: []string{"A"}, DurationMS: 180000}}, 1, nil
		}
		a := newTestApp(nil)
		var err error
		a.providers, err = provider.NewRegistry(src.Name(), src, dst)
		if err != nil {
			t.Fatal(err)
		}
		for range 2 {
			got, err := a.findFallback(t.Context(), ref, dst.Name())
			if tc.ok {
				if err != nil || got.ID != found.ID || dst.calls != 1 {
					t.Fatalf("release result %v, %v, calls=%d", got, err, dst.calls)
				}
			} else {
				want := provider.ErrNoResult
				if tc.err == provider.ErrRateLimited {
					want = tc.err
				}
				if got.ID != "" || !errors.Is(err, want) {
					t.Fatalf("%+v: %v %v", tc, got, err)
				}
			}
		}
		if (tc.err != nil || tc.wrongID) && dst.calls != 2 {
			t.Fatal("cached failed release lookup")
		}
	}
}

func TestFallbackArtwork(t *testing.T) {
	for _, tc := range []struct {
		scenario string
		ok       bool
	}{
		{"same", true}, {"artwork", false}, {"date", false}, {"prefix", false}, {"other provider", false}, {"missing cover", false},
	} {
		t.Run(tc.scenario, func(t *testing.T) {
			artists := []string{"a", "b", "c", "d", "e", "f", "g", "h", "i", "j"}
			src := &releaseProvider{fakeProvider: newFakeProvider(), track: provider.Track{Ref: provider.Ref{Provider: "spotify", ID: "a"}, Title: "Song", Artists: artists, DurationMS: 180000, CoverURL: "left", Extra: map[string]string{"release_date": "2026-01-01"}}}
			dst := &releaseProvider{fakeProvider: newFakeProvider(), track: provider.Track{Ref: provider.Ref{Provider: "alternate", ID: "b"}, Title: "Song", Artists: append(artists, "k"), DurationMS: 180000, CoverURL: "right", Extra: map[string]string{"release_date": "2026-01-01"}}}
			var left, right tagging.CoverSample
			switch tc.scenario {
			case "artwork":
				for i := range right {
					right[i] = 255
				}
			case "date":
				dst.track.Extra["release_date"] = "2025-01-01"
			case "prefix":
				dst.track.Artists[9] = "other"
			case "other provider":
				src.track.Provider = "other"
			case "missing cover":
				dst.track.CoverURL = ""
			}
			a := newTestApp(nil)
			a.covers.store("left", &left, time.Now(), time.Hour)
			a.covers.store("right", &right, time.Now(), time.Hour)
			var err error
			a.providers, err = provider.NewRegistry(src.Name(), src, dst)
			if err != nil {
				t.Fatal(err)
			}
			got, err := a.verifyRelease(t.Context(), src.track.Ref, *dst.track.Summary(), *src.track.Summary(), "")
			if tc.ok && (err != nil || got.ID != "b") || !tc.ok && (!errors.Is(err, provider.ErrNoResult) || got.ID != "") {
				t.Fatalf("got %v %v", got, err)
			}
		})
	}
}

func TestFallbackReleaseEvidence(t *testing.T) {
	for _, tc := range []struct {
		name string
		ok   bool
	}{
		{"translated title", true}, {"missing date", false}, {"different artwork", false},
		{"over three seconds", false}, {"live", false}, {"remix", false}, {"other artist", false},
		{"group", true}, {"group with guest", false}, {"different group", false}, {"group without date", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			src := &releaseProvider{fakeProvider: newFakeProvider(), track: provider.Track{
				Ref: provider.Ref{Provider: "spotify", ID: "source"}, Title: "水平線", Artists: []string{"back number"}, DurationMS: 285396,
				CoverURL: "left", Extra: map[string]string{"release_date": "2023-01-17"},
			}}
			dst := &releaseProvider{fakeProvider: newFakeProvider(), track: provider.Track{
				Ref: provider.Ref{Provider: "alternate", ID: "target"}, Title: "Suiheisen", Artists: []string{"back number"}, DurationMS: 288000,
				CoverURL: "right", Extra: map[string]string{"release_date": "2023-01-17"},
			}}
			var left, right tagging.CoverSample
			item := *dst.track.Summary()
			item.Title, item.DurationMS = "水平線 - Suiheisen", 289000
			switch tc.name {
			case "missing date":
				dst.track.Extra = nil
			case "different artwork":
				for i := range right {
					right[i] = 255
				}
			case "over three seconds":
				dst.track.DurationMS = src.track.DurationMS + 3001
			case "live":
				dst.track.Title += " (Live)"
			case "remix":
				item.Title += " (Remix)"
			case "other artist":
				dst.track.Artists = []string{"Other"}
			case "group", "group with guest", "different group", "group without date":
				src.track.Artists = []string{"ABC (グループ)", "Member"}
				dst.track.Title, dst.track.DurationMS = src.track.Title, src.track.DurationMS
				dst.track.Artists = []string{"ABC Group"}
				item = *dst.track.Summary()
				if tc.name == "group with guest" {
					dst.track.Title += " (feat. Other)"
				}
				if tc.name == "different group" {
					dst.track.Artists = []string{"ABCD Group"}
				}
				if tc.name == "group without date" {
					dst.track.Extra = nil
				}
			}
			src.metadataFn = func(context.Context, provider.Ref) (*provider.TrackSummary, error) { return src.track.Summary(), nil }
			dst.searchFn = func(context.Context, string, int, int) ([]provider.TrackSummary, int, error) {
				return []provider.TrackSummary{item}, 1, nil
			}
			a := newTestApp(nil)
			a.covers.store("left", &left, time.Now(), time.Hour)
			a.covers.store("right", &right, time.Now(), time.Hour)
			var err error
			a.providers, err = provider.NewRegistry(src.Name(), src, dst)
			if err != nil {
				t.Fatal(err)
			}
			got, err := a.findFallback(t.Context(), src.track.Ref, dst.Name())
			if tc.ok && (err != nil || got.ID != item.ID) || !tc.ok && !errors.Is(err, provider.ErrNoResult) {
				t.Fatalf("match %v, err %v", got, err)
			}
		})
	}
}
