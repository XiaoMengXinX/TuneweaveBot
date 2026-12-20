package plugin

import (
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sirupsen/logrus"
	"gorm.io/gorm/logger"

	"github.com/XiaoMengXinX/TuneweaveBot/internal/provider"
	"github.com/XiaoMengXinX/TuneweaveBot/internal/store"
)

type youtubeTransport func(*http.Request) (*http.Response, error)

func (f youtubeTransport) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func youtubeReply(status int, body string) (*http.Response, error) {
	return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(body))}, nil
}

func youtubeStore(t *testing.T) *store.Store {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "db"), logger.Discard)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := st.Close(); err != nil {
			t.Error(err)
		}
	})
	return st
}

func loadYouTubePlugin(t *testing.T, wasm string, st *store.Store, transport youtubeTransport) *Plugin {
	t.Helper()
	ctx := t.Context()
	r, err := NewRuntime(ctx, RuntimeConfig{ScratchDir: t.TempDir(), MediaDir: t.TempDir()}, st, logrus.New(), nil)
	if err != nil {
		t.Fatal(err)
	}
	r.httpClient.Transport = transport
	p, err := r.loadPlugin(ctx, wasm, Settings{})
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestYouTubeCookieWASM(t *testing.T) {
	wasm := os.Getenv("TUNEWEAVE_TEST_YTM_WASM")
	if wasm == "" {
		t.Skip("set TUNEWEAVE_TEST_YTM_WASM to the built YouTube Music plugin")
	}
	ctx := t.Context()
	p := loadYouTubePlugin(t, wasm, youtubeStore(t), func(req *http.Request) (*http.Response, error) {
		if req.URL.Host != "music.youtube.com" || req.Header.Get("Cookie") != "SAPISID=test" ||
			!strings.HasPrefix(req.Header.Get("Authorization"), "SAPISIDHASH ") || req.Header.Get("X-Origin") != "https://music.youtube.com" {
			t.Error("unexpected music session headers")
		}
		return youtubeReply(200, `{"responseContext":{"mainAppWebResponseContext":{"loggedOut":false}}}`)
	})
	defer p.Close(ctx)
	ad := AuthAdapter{plugin: p}
	login, err := ad.Begin(ctx, "")
	if err != nil || login.Type != "token" {
		t.Fatal("expected Cookie login")
	}
	state, err := ad.Submit(ctx, login.Key, ".youtube.com\tTRUE\t/\tTRUE\t0\tSAPISID\ttest")
	if err != nil || state.State != provider.AuthSuccess || state.Credential == "" {
		t.Fatal("Cookie validation failed")
	}
	if err := ad.Apply(ctx, state.Credential); err != nil {
		t.Fatal(err)
	}
	if status, err := ad.Status(ctx); err != nil || !status.Authenticated {
		t.Fatal("login not applied")
	}
}

func TestYouTubeCookieRenewalWASM(t *testing.T) {
	wasm := os.Getenv("TUNEWEAVE_TEST_YTM_WASM")
	if wasm == "" {
		t.Skip("set TUNEWEAVE_TEST_YTM_WASM to the built YouTube Music plugin")
	}
	ctx := t.Context()
	st := youtubeStore(t)
	if err := st.PluginKVSet("youtubemusic", "cookie", []byte("SID=old; HSID=keep")); err != nil {
		t.Fatal(err)
	}
	if err := st.PluginKVSet("youtubemusic", "expired", []byte("stale")); err != nil {
		t.Fatal(err)
	}
	checkStatus := func(transport youtubeTransport) {
		t.Helper()
		p := loadYouTubePlugin(t, wasm, st, transport)
		defer p.Close(ctx)
		ad := AuthAdapter{plugin: p}
		if status, err := ad.Status(ctx); err != nil || !status.Authenticated {
			t.Fatalf("status = %+v, err=%v", status, err)
		}
	}
	checkStatus(func(req *http.Request) (*http.Response, error) {
		if req.URL.Host != "music.youtube.com" || req.Header.Get("Cookie") != "SID=old; HSID=keep" {
			t.Error("unexpected music session headers")
		}
		return &http.Response{
			StatusCode: http.StatusOK,
			Header: http.Header{
				"Content-Type": {"application/json"},
				"Set-Cookie": {
					"SID=new; Path=/youtubei/v1; Domain=.youtube.com; Secure",
					"__Secure-1PSIDTS=rotated; Path=/youtubei/v1; Domain=.youtube.com; Secure",
					"PREF=ignored; Path=/youtubei/v1",
				},
			},
			Body: io.NopCloser(strings.NewReader(`{"responseContext":{"serviceTrackingParams":[{"params":[{"key":"logged_in","value":"1"}]}]}}`)),
		}, nil
	})
	saved, found, err := st.PluginKVGet("youtubemusic", "cookie")
	if err != nil || !found || !strings.Contains(string(saved), "\t__Secure-1PSIDTS\trotated") || strings.Contains(string(saved), "PREF") {
		t.Fatalf("renewed cookie was not persisted, found=%v err=%v", found, err)
	}
	if _, found, err := st.PluginKVGet("youtubemusic", "expired"); err != nil || found {
		t.Fatalf("expired marker was not cleared, found=%v err=%v", found, err)
	}
	checkStatus(func(req *http.Request) (*http.Response, error) {
		if req.Header.Get("Cookie") != "SID=new; HSID=keep; __Secure-1PSIDTS=rotated" {
			t.Error("new runtime did not restore renewed cookie")
		}
		return youtubeReply(http.StatusOK, `{"responseContext":{"serviceTrackingParams":[{"params":[{"key":"logged_in","value":"1"}]}]}}`)
	})
}

func TestYouTubeConcurrentRenewalWASM(t *testing.T) {
	wasm := os.Getenv("TUNEWEAVE_TEST_YTM_WASM")
	if wasm == "" {
		t.Skip("set TUNEWEAVE_TEST_YTM_WASM to the built YouTube Music plugin")
	}
	ctx := t.Context()
	st := youtubeStore(t)
	started := make(chan struct{})
	release := make(chan struct{})
	const loggedIn = `{"responseContext":{"mainAppWebResponseContext":{"loggedOut":false}}}`
	const player = `{"playabilityStatus":{"status":"LOGIN_REQUIRED"},"videoDetails":{"videoId":"abcdefghijk","title":"test"}}`
	var calls int
	p := loadYouTubePlugin(t, wasm, st, func(req *http.Request) (*http.Response, error) {
		session := req.Header.Get("Cookie")
		if req.URL.Path == "/youtubei/v1/next" {
			return youtubeReply(200, "{}")
		}
		if req.URL.Path == "/youtubei/v1/player" {
			calls++
			switch calls {
			case 1:
				close(started)
				select {
				case <-release:
				case <-req.Context().Done():
					return nil, req.Context().Err()
				}
				if session != "SID=old" {
					t.Error("initial session missing")
				}
				res, _ := youtubeReply(200, strings.Replace(player, "LOGIN_REQUIRED", "OK", 1))
				res.Header.Add("Set-Cookie", "SID=late; Path=/")
				return res, nil
			case 2:
				if session != "SID=rotated" {
					t.Error("temporary instance replayed stale credentials")
				}
			case 3:
				if session != "SID=manual" {
					t.Error("manual login did not override renewal")
				}
			}
			return youtubeReply(200, player)
		}
		if session != "SID=old" {
			t.Error("unexpected session during status check")
		}
		res, _ := youtubeReply(200, loggedIn)
		res.Header.Add("Set-Cookie", "SID=rotated; Path=/")
		return res, nil
	})
	defer p.Close(ctx)
	auth := AuthAdapter{plugin: p}
	if err := auth.Apply(ctx, "SID=old"); err != nil {
		t.Fatal("apply failed")
	}
	a := ProviderAdapter{plugin: p}
	resolve := func() error {
		_, err := a.Resolve(ctx, provider.Ref{Provider: "youtubemusic", ID: "abcdefghijk"})
		var noAudio *provider.NoAudioError
		if !errors.As(err, &noAudio) {
			return errors.New("expected metadata without audio")
		}
		return nil
	}
	done := make(chan error, 1)
	go func() { done <- resolve() }()
	select {
	case <-started:
	case <-done:
		t.Fatal("resolve ended before request")
	}
	status, err := auth.Status(ctx)
	close(release)
	if resolveErr := <-done; resolveErr != nil || err != nil || !status.Authenticated {
		t.Fatal("overlapping requests failed")
	}
	if err := resolve(); err != nil {
		t.Fatal(err)
	}
	if err := auth.Apply(ctx, "SID=manual"); err != nil {
		t.Fatal("manual login failed")
	}
	if err := resolve(); err != nil {
		t.Fatal(err)
	}
	if calls != 3 {
		t.Fatal("missing player request")
	}
}
