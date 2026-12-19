package plugin

import (
	"context"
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
	t.Cleanup(func() { st.Close() })
	return st
}

func TestYouTubeCookieWASM(t *testing.T) {
	wasm := os.Getenv("TUNEWEAVE_TEST_YTM_WASM")
	if wasm == "" {
		t.Skip("set TUNEWEAVE_TEST_YTM_WASM to the built YouTube Music plugin")
	}
	ctx := t.Context()
	r, err := NewRuntime(ctx, RuntimeConfig{ScratchDir: t.TempDir(), MediaDir: t.TempDir()}, youtubeStore(t), logrus.New(), nil)
	if err != nil {
		t.Fatal(err)
	}
	r.httpClient.Transport = youtubeTransport(func(req *http.Request) (*http.Response, error) {
		if req.URL.Host != "music.youtube.com" || req.Header.Get("Cookie") != "SAPISID=test" ||
			!strings.HasPrefix(req.Header.Get("Authorization"), "SAPISIDHASH ") || req.Header.Get("X-Origin") != "https://music.youtube.com" {
			t.Error("unexpected music session headers")
		}
		return youtubeReply(200, `{"responseContext":{"mainAppWebResponseContext":{"loggedOut":false}}}`)
	})
	p, err := r.loadPlugin(ctx, wasm, Settings{})
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close(context.Background())
	ad := AuthAdapter{plugin: p}
	login, err := ad.Begin(ctx, "")
	if err != nil || login.Type != "token" {
		t.Fatal("expected Cookie login")
	}
	state, err := ad.Submit(ctx, login.Key, ".youtube.com\tTRUE\t/\tTRUE\t0\tSAPISID\ttest")
	if err != nil || state.State != provider.AuthSuccess || state.Credential != "SAPISID=test" {
		t.Fatal("Cookie validation failed")
	}
	if err := ad.Apply(ctx, state.Credential); err != nil {
		t.Fatal(err)
	}
	if status, err := ad.Status(ctx); err != nil || !status.Authenticated {
		t.Fatal("login not applied")
	}
}
