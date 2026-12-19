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
			got, err := a.verifyRelease(t.Context(), src.track.Ref, dst.track.Ref, *src.track.Summary(), "")
			if tc.ok && (err != nil || got.ID != "b") || !tc.ok && (!errors.Is(err, provider.ErrNoResult) || got.ID != "") {
				t.Fatalf("got %v %v", got, err)
			}
		})
	}
}
