package plugintest_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/XiaoMengXinX/TuneweaveBot/pluginsdk"
	"github.com/XiaoMengXinX/TuneweaveBot/pluginsdk/plugintest"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// demo 实现 Provider 与 Searcher，用到 HTTP、KV、配置和媒体写入。
type demo struct{}

func (demo) Match(_ *pluginsdk.Context, text string) (*pluginsdk.Ref, error) {
	if id, ok := strings.CutPrefix(text, "demo:"); ok {
		return &pluginsdk.Ref{ID: id}, nil
	}
	return nil, nil
}

func (demo) Resolve(c *pluginsdk.Context, ref pluginsdk.Ref) (*pluginsdk.Track, error) {
	track := &pluginsdk.Track{Ref: ref, Title: "song " + ref.ID}
	if ref.ID == "vip" {
		return track, &pluginsdk.NoAudio{Fee: 1, Reason: "需要会员"}
	}
	resp, err := pluginsdk.NewHTTPClient().Post("https://api.example.com/audio", "text/plain", strings.NewReader(ref.ID))
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	sink, err := c.OpenMedia("mp3")
	if err != nil {
		return nil, err
	}
	if _, err := io.Copy(sink, resp.Body); err != nil {
		return nil, err
	}
	if err := sink.Close(); err != nil {
		return nil, err
	}
	track.AudioURL = sink.Ref()
	return track, nil
}

func (demo) Search(c *pluginsdk.Context, keyword string, limit, offset int) ([]pluginsdk.TrackSummary, int, error) {
	if keyword == "" {
		return nil, 0, pluginsdk.Fail(pluginsdk.CodeNoResult, "empty keyword")
	}
	return []pluginsdk.TrackSummary{{Title: keyword}}, limit + offset, nil
}

func register() {
	pluginsdk.Register(pluginsdk.Plugin{
		Manifest: pluginsdk.Manifest{Name: "demo", Media: true},
		Init: func(c *pluginsdk.Context, credential string) error {
			var config struct {
				Level string `json:"level"`
			}
			if err := c.Config(&config); err != nil {
				return err
			}
			return c.KVSet("init", []byte(config.Level+"/"+credential))
		},
		Provider: demo{},
	})
}

func TestCallDeadline(t *testing.T) {
	host := plugintest.New(t)
	var got time.Time
	pluginsdk.Register(pluginsdk.Plugin{Init: func(c *pluginsdk.Context, _ string) error {
		got, _ = c.Deadline()
		return nil
	}})
	for _, deadline := range []time.Time{time.Now().Add(time.Minute).Truncate(time.Millisecond), {}} {
		host.SetDeadline(deadline)
		if err := host.Call("init", struct{}{}, nil, nil); err != nil || !got.Equal(deadline) {
			t.Fatalf("deadline = %v, want %v, err = %v", got, deadline, err)
		}
	}
}

func TestManifestDerivesCapabilities(t *testing.T) {
	register()
	host := plugintest.New(t)
	var manifest struct {
		Name         string   `json:"name"`
		ABI          int      `json:"abi"`
		Capabilities []string `json:"capabilities"`
	}
	if err := host.Call("manifest", struct{}{}, nil, &manifest); err != nil {
		t.Fatal(err)
	}
	if manifest.Name != "demo" || manifest.ABI != pluginsdk.ABI || strings.Join(manifest.Capabilities, ",") != "provider,media" {
		t.Errorf("manifest = %+v", manifest)
	}
}

func TestManifestAuthNotify(t *testing.T) {
	host := plugintest.New(t)
	for _, notify := range []*bool{nil, new(false), new(true)} {
		pluginsdk.Register(pluginsdk.Plugin{Manifest: pluginsdk.Manifest{Name: "demo", AuthNotify: notify}})
		var manifest map[string]any
		if err := host.Call("manifest", nil, nil, &manifest); err != nil {
			t.Fatal(err)
		}
		got, present := manifest["auth_notify"]
		if present != (notify != nil) || present && got != *notify {
			t.Errorf("unexpected auth_notify: %v (present=%t)", got, present)
		}
	}
}

func TestInitReadsConfigAndWritesKV(t *testing.T) {
	register()
	host := plugintest.New(t)
	host.Config = map[string]string{"level": "hires"}
	if err := host.Call("init", map[string]string{"credential": "cookie"}, nil, nil); err != nil {
		t.Fatal(err)
	}
	if got := string(host.KV["init"]); got != "hires/cookie" {
		t.Errorf("KV init = %q", got)
	}
}

func TestResolveStreamsHTTPBodyIntoMedia(t *testing.T) {
	register()
	host := plugintest.New(t)
	audio := strings.Repeat("audio", 20000)
	host.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		body, _ := io.ReadAll(r.Body)
		if r.Method != http.MethodPost || string(body) != "42" || r.Header.Get("Content-Type") != "text/plain" {
			t.Errorf("request = %s %q %v", r.Method, body, r.Header)
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(audio))}, nil
	})
	var out struct {
		Track pluginsdk.Track `json:"track"`
	}
	if err := host.Call("provider.resolve", map[string]any{"ref": pluginsdk.Ref{ID: "42"}}, nil, &out); err != nil {
		t.Fatal(err)
	}
	if got := string(host.Media[out.Track.AudioURL]); got != audio {
		t.Errorf("media = %d bytes, want %d", len(got), len(audio))
	}
}

func TestResolveNoAudioKeepsTrack(t *testing.T) {
	register()
	host := plugintest.New(t)
	var out struct {
		Track   pluginsdk.Track    `json:"track"`
		NoAudio *pluginsdk.NoAudio `json:"no_audio"`
	}
	if err := host.Call("provider.resolve", map[string]any{"ref": pluginsdk.Ref{ID: "vip"}}, nil, &out); err != nil {
		t.Fatal(err)
	}
	if out.Track.Title != "song vip" || out.NoAudio == nil || out.NoAudio.Fee != 1 {
		t.Errorf("out = %+v", out)
	}
}

func TestErrorCodes(t *testing.T) {
	register()
	host := plugintest.New(t)
	for action, want := range map[string]string{
		"provider.search":        pluginsdk.CodeNoResult, // 插件用 Fail 指定
		"provider.search_locale": pluginsdk.CodeUnsupported,
		"provider.recording":     pluginsdk.CodeUnsupported,
		"provider.release":       pluginsdk.CodeUnsupported,
		"provider.lyrics":        pluginsdk.CodeUnsupported, // 未实现的可选能力
		"auth.status":            pluginsdk.CodeUnsupported, // 未提供的能力
	} {
		err := host.Call(action, struct{}{}, nil, nil)
		if pluginErr, ok := errors.AsType[*pluginsdk.Error](err); !ok || pluginErr.Code != want {
			t.Errorf("%s: err = %v, want code %s", action, err, want)
		}
	}
}

func TestCanonicalizeDefaultsToIdentity(t *testing.T) {
	register()
	host := plugintest.New(t)
	var out struct {
		Ref pluginsdk.Ref `json:"ref"`
	}
	if err := host.Call("provider.canonicalize", map[string]any{"ref": pluginsdk.Ref{ID: "7", Sub: "x"}}, nil, &out); err != nil {
		t.Fatal(err)
	}
	if out.Ref.ID != "7" || out.Ref.Sub != "x" {
		t.Errorf("ref = %+v", out.Ref)
	}
}

func TestCanceledHTTP(t *testing.T) {
	host := plugintest.New(t)
	host.Transport = roundTripFunc(func(*http.Request) (*http.Response, error) {
		t.Fatal("request dispatched after cancellation")
		return nil, nil
	})
	ctx, cancel := context.WithCancel(t.Context())
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://example.org/", nil)
	if err != nil {
		t.Fatal(err)
	}
	cancel()
	if _, err := pluginsdk.NewHTTPClient().Do(req); !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v", err)
	}
}

type cancelBody struct{ cancel context.CancelFunc }

func (b cancelBody) Read([]byte) (int, error) {
	b.cancel()
	return 0, io.EOF
}

func TestCancelWhileReadingHTTPBody(t *testing.T) {
	host := plugintest.New(t)
	host.Transport = roundTripFunc(func(*http.Request) (*http.Response, error) {
		t.Fatal("request dispatched after cancellation")
		return nil, nil
	})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://example.org/", cancelBody{cancel})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pluginsdk.NewHTTPClient().Do(req); !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v", err)
	}
}

type localizedDemo struct{ demo }

func (localizedDemo) Recording(_ *pluginsdk.Context, ref pluginsdk.Ref, locale string) (*pluginsdk.TrackSummary, error) {
	return &pluginsdk.TrackSummary{Ref: ref, Title: locale}, nil
}

func (localizedDemo) SearchLocale(_ *pluginsdk.Context, keyword string, limit, offset int, locale string) ([]pluginsdk.TrackSummary, int, error) {
	return []pluginsdk.TrackSummary{{Title: keyword + locale}}, limit + offset, nil
}

func TestRecordingAndLocalizedSearch(t *testing.T) {
	pluginsdk.Register(pluginsdk.Plugin{Provider: localizedDemo{}})
	h := plugintest.New(t)
	var meta struct{ Track pluginsdk.TrackSummary }
	if err := h.Call("provider.recording", map[string]any{"ref": pluginsdk.Ref{ID: "abc"}, "locale": "ja"}, nil, &meta); err != nil || meta.Track.ID != "abc" || meta.Track.Title != "ja" {
		t.Fatalf("recording = %+v, %v", meta, err)
	}
	for _, locale := range []string{"zh-TW", ""} {
		var out struct {
			Items []pluginsdk.TrackSummary
			Total int
		}
		action := "provider.search"
		if locale != "" {
			action = "provider.search_locale"
		}
		err := h.Call(action, map[string]any{"keyword": "test", "locale": locale, "limit": 2, "offset": 1}, nil, &out)
		if err != nil || out.Total != 3 || len(out.Items) != 1 || out.Items[0].Title != "test"+locale {
			t.Fatalf("search = %+v, %v", out, err)
		}
	}
}

func (localizedDemo) Release(_ *pluginsdk.Context, ref pluginsdk.Ref, locale string) (*pluginsdk.Track, error) {
	return &pluginsdk.Track{Ref: ref, Title: locale, CoverURL: "https://example.com/thumb", Extra: map[string]string{"release_date": "2026-01-01"}}, nil
}

func TestRelease(t *testing.T) {
	pluginsdk.Register(pluginsdk.Plugin{Provider: localizedDemo{}})
	h := plugintest.New(t)
	var out struct{ Track pluginsdk.Track }
	err := h.Call("provider.release", map[string]any{"ref": pluginsdk.Ref{ID: "abc"}, "locale": "zh-TW"}, nil, &out)
	if err != nil || out.Track.ID != "abc" || out.Track.Title != "zh-TW" || out.Track.Extra["release_date"] != "2026-01-01" || out.Track.CoverURL == "" {
		t.Fatalf("release = %+v, %v", out, err)
	}
}

type musicOnly struct{ demo }

func (musicOnly) MatchAutomatic(_ *pluginsdk.Context, text string) (*pluginsdk.Ref, error) {
	if text == "demo:music" {
		return &pluginsdk.Ref{ID: "music"}, nil
	}
	return nil, nil
}

func TestAutomaticMatch(t *testing.T) {
	host := plugintest.New(t)
	for _, tc := range []struct {
		p                pluginsdk.Provider
		mode, text, want string
	}{
		{demo{}, "auto", "demo:video", "video"},
		{musicOnly{}, "auto", "demo:video", ""},
		{musicOnly{}, "auto", "demo:music", "music"},
		{musicOnly{}, "", "demo:video", "video"},
	} {
		pluginsdk.Register(pluginsdk.Plugin{Provider: tc.p})
		var out struct{ Ref *pluginsdk.Ref }
		err := host.Call("provider.match", map[string]string{"text": tc.text, "mode": tc.mode}, nil, &out)
		if err != nil || (out.Ref != nil) != (tc.want != "") || out.Ref != nil && out.Ref.ID != tc.want {
			t.Errorf("match %s %s = %v, %v", tc.mode, tc.text, out.Ref, err)
		}
	}
}
