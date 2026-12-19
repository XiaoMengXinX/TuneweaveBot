package plugin

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sirupsen/logrus"
	"golang.org/x/oauth2"
	"gorm.io/gorm/logger"

	"github.com/XiaoMengXinX/TuneweaveBot/internal/auth"
	"github.com/XiaoMengXinX/TuneweaveBot/internal/provider"
	"github.com/XiaoMengXinX/TuneweaveBot/internal/store"
)

type googleTransport func(*http.Request) (*http.Response, error)

func (f googleTransport) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func googleReply(status int, body string) (*http.Response, error) {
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

var youtubeTestConfig = YouTubeConfig{ClientID: "test-id", ClientSecret: "test-secret", WebURL: "https://panel.example/app?x=1"}

func TestYouTubeCallback(t *testing.T) {
	y, err := newYouTubeAuth(youtubeTestConfig, nil, youtubeStore(t))
	if err != nil {
		t.Fatal(err)
	}
	m := Manager{plugins: map[string]*Plugin{"youtubemusic": {youtube: y}}}
	send := func(query string, want int) {
		t.Helper()
		w := httptest.NewRecorder()
		m.YouTubeCallback(w, httptest.NewRequest("GET", YouTubeCallbackPath+"?"+query, nil))
		if w.Code != want || strings.Contains(w.Body.String(), "secret-code") || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("callback HTTP %d", w.Code)
		}
	}
	l := y.begin()
	u, err := url.Parse(l.Content)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	if u.Host != "accounts.google.com" || q.Get("redirect_uri") != "https://panel.example"+YouTubeCallbackPath || q.Get("state") != l.Key || q.Get("access_type") != "offline" || q.Get("scope") != "https://www.googleapis.com/auth/youtube.readonly" || q.Get("code_challenge_method") != "S256" || q.Get("code_challenge") != oauth2.S256ChallengeFromVerifier(y.login.verifier) || strings.Contains(l.Content, "test-secret") {
		t.Fatal("authorization URL")
	}
	send("state=unknown&code=secret-code", 400)
	send("state="+l.Key+"&code=secret-code&error=access_denied", 400)
	send("state="+l.Key+"&code=secret-code", 200)
	send("state="+l.Key+"&code=secret-code", 400)
	l.Close()
	send("state="+l.Key+"&code=secret-code", 400)
	cancelled := y.begin()
	cancelled.Close()
	send("state="+cancelled.Key+"&code=secret-code", 400)
	denied := y.begin()
	send("state="+denied.Key+"&error=access_denied", 200)
	ad := AuthAdapter{plugin: &Plugin{youtube: y}}
	state, err := ad.pollYouTube(t.Context(), denied.Key)
	if err != nil || state.State != provider.AuthDenied {
		t.Fatal("denial must terminate login")
	}
	expired := y.begin()
	y.login.expires = time.Now().Add(-time.Second)
	send("state="+expired.Key+"&code=secret-code", 400)
}

func TestYouTubeRefresh(t *testing.T) {
	st := youtubeStore(t)
	var calls atomic.Int32
	client := &http.Client{Transport: googleTransport(func(req *http.Request) (*http.Response, error) {
		if req.URL.Host != "oauth2.googleapis.com" || req.FormValue("grant_type") != "refresh_token" || req.FormValue("refresh_token") != "refresh" {
			t.Error("wrong refresh request")
		}
		switch calls.Add(1) {
		case 1:
			return googleReply(200, `{"access_token":"renewed","expires_in":3600,"token_type":"Bearer"}`)
		case 2:
			return googleReply(503, `{"error":"temporarily_unavailable","error_description":"sensitive"}`)
		default:
			return googleReply(400, `{"error":"invalid_grant"}`)
		}
	})}
	y, err := newYouTubeAuth(youtubeTestConfig, client, st)
	if err != nil {
		t.Fatal(err)
	}
	y.token = &oauth2.Token{AccessToken: "old", Expiry: time.Now().Add(-time.Minute), RefreshToken: "refresh"}
	req := func() *http.Request {
		return httptest.NewRequest(http.MethodPost, "https://music.youtube.com/youtubei/v1/player", nil)
	}
	other := req()
	other.URL.Host = "other.example"
	if err := y.authorize(other); err == nil || calls.Load() != 0 {
		t.Fatal("wrong destination accepted")
	}
	var wg sync.WaitGroup
	for range 10 {
		wg.Go(func() {
			r := req()
			if err := y.authorize(r); err != nil || r.Header.Get("Authorization") != "Bearer renewed" {
				t.Error("failed to share refreshed token")
			}
		})
	}
	wg.Wait()
	restarted, err := newYouTubeAuth(youtubeTestConfig, client, st)
	if err != nil || restarted.token == nil || restarted.token.RefreshToken != "refresh" || restarted.authorize(req()) != nil || calls.Load() != 1 {
		t.Fatal("refresh result did not survive restart")
	}
	restarted.auths = auth.New()
	restarted.reject("Bearer old")
	if !restarted.token.Valid() {
		t.Fatal("late 401 invalidated renewed token")
	}
	restarted.reject("Bearer renewed")
	if err := restarted.authorize(req()); err == nil || strings.Contains(err.Error(), "sensitive") || restarted.token == nil {
		t.Fatal("transient error handling")
	}
	for range 2 {
		if !errors.Is(restarted.authorize(req()), provider.ErrAuthRequired) {
			t.Fatal("missing reauthorization request")
		}
	}
	if _, found, err := st.PluginKVGet(youtubeNamespace, youtubeTestConfig.ClientID); err != nil || found || calls.Load() != 3 {
		t.Fatal("invalid grant retried or retained")
	}
}

// 使用独立仓库构建的 WASM，Google 和 YTM 请求由测试 transport 接管。
func TestYouTubeOAuthWASM(t *testing.T) {
	wasm := os.Getenv("TUNEWEAVE_TEST_YTM_WASM")
	if wasm == "" {
		t.Skip("set TUNEWEAVE_TEST_YTM_WASM to the built YouTube Music plugin")
	}
	ctx := t.Context()
	st := youtubeStore(t)
	r, err := NewRuntime(ctx, RuntimeConfig{YouTube: youtubeTestConfig, ScratchDir: t.TempDir(), MediaDir: t.TempDir()}, st, logrus.New(), nil)
	if err != nil {
		t.Fatal(err)
	}
	var challenge string
	const scopeFailure = `{"error":{"status":"PERMISSION_DENIED","details":[{"reason":"ACCESS_TOKEN_SCOPE_INSUFFICIENT"}]}}`
	rejectStatus, revoked := 400, false
	rejectChannels := true
	r.httpClient.Transport = googleTransport(func(req *http.Request) (*http.Response, error) {
		auth := req.Header.Get("Authorization")
		cookie := req.Header.Get("Cookie")
		switch req.URL.Host {
		case "oauth2.googleapis.com":
			if revoked && req.FormValue("grant_type") == "refresh_token" {
				return googleReply(400, `{"error":"invalid_grant"}`)
			}
			if req.FormValue("code") != "approved" || oauth2.S256ChallengeFromVerifier(req.FormValue("code_verifier")) != challenge || req.FormValue("client_secret") != "test-secret" {
				t.Error("invalid exchange")
			}
			return googleReply(200, `{"access_token":"access","expires_in":3600,"refresh_token":"refresh","token_type":"Bearer"}`)
		case "www.googleapis.com":
			if auth != "Bearer access" || req.URL.Query().Get("mine") != "true" {
				t.Error("invalid channel check")
			}
			if rejectChannels {
				return googleReply(403, scopeFailure)
			}
			return googleReply(200, `{"items":[{"id":"test"}]}`)
		case "music.youtube.com":
			if revoked && auth == "Bearer access" {
				return googleReply(401, `{}`)
			}
			if revoked && auth == "" && cookie == "" {
				return googleReply(200, `{"responseContext":{"mainAppWebResponseContext":{"loggedOut":true}}}`)
			}
			if auth == "Bearer access" && cookie == "" {
				switch rejectStatus {
				case 403:
					return googleReply(403, scopeFailure)
				case 400:
					return googleReply(400, `{"error":{"status":"INVALID_ARGUMENT"}}`)
				}
			} else if auth != "" || cookie != "SID=original" {
				t.Error("unexpected YTM credentials")
			}
			return googleReply(200, `{"responseContext":{"mainAppWebResponseContext":{"loggedOut":false}}}`)
		}
		return nil, errors.New("unexpected HTTP request")
	})
	load := func() *Plugin {
		p, err := r.loadPlugin(ctx, wasm, Settings{Config: []byte(`{"cookie":"SID=original"}`)})
		if err != nil {
			t.Fatal(err)
		}
		p.youtube.auths = auth.New(&AuthAdapter{plugin: p})
		return p
	}
	p := load()
	defer func() { p.Close(context.Background()) }()
	ad := AuthAdapter{plugin: p}
	login := func(want string) {
		t.Helper()
		l, err := ad.Begin(ctx, "")
		if err != nil || l.Type != "link" {
			t.Fatal("missing OAuth challenge")
		}
		defer l.Close()
		u, _ := url.Parse(l.Content)
		challenge = u.Query().Get("code_challenge")
		if !p.youtube.receive(l.Key, "approved", "") {
			t.Fatal("callback rejected")
		}
		state, err := ad.Poll(ctx, l.Key)
		if err != nil || state.State != want {
			t.Fatalf("unexpected OAuth result %v %v", state.State, err)
		}
		if want == provider.AuthSuccess {
			if err := ad.Apply(ctx, state.Credential); err != nil {
				t.Fatal(err)
			}
			if err := ad.Apply(ctx, state.Credential); err == nil {
				t.Fatal("grant replayed")
			}
		}
	}
	login(provider.AuthInsufficientScope)
	rejectChannels = false
	login(provider.AuthDenied)
	rejectStatus = 403
	login(provider.AuthInsufficientScope)
	if s, err := ad.Status(ctx); err != nil || !s.Authenticated || p.youtube.token != nil {
		t.Fatal("rejected grant replaced Cookie")
	}
	rejectStatus = 0
	login(provider.AuthSuccess)
	p.Close(ctx)
	p = load()
	ad.plugin = p
	if s, err := ad.Status(ctx); err != nil || !s.Authenticated || p.credential != youtubeCredential {
		t.Fatal("OAuth not restored")
	}
	revoked = true
	if s, err := ad.Status(ctx); err != nil || s.Authenticated || p.youtube.token.Valid() {
		t.Fatal("401 did not invalidate current access token")
	}
	if s, err := ad.Status(ctx); err != nil || s.Authenticated || p.youtube.token != nil || p.youtube.auths.Available(youtubeProvider) {
		t.Fatal("revoked grant did not restore guest access")
	}
	revoked = false
	login(provider.AuthSuccess)
	if err := ad.Apply(ctx, "SID=original"); err != nil || p.youtube.token != nil {
		t.Fatal("failed to switch to Cookie")
	}
	if _, found, err := st.PluginKVGet(youtubeNamespace, youtubeTestConfig.ClientID); err != nil || found {
		t.Fatal("old OAuth credentials persisted")
	}
}

func TestYouTubeRefreshCancellation(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	client := &http.Client{Transport: googleTransport(func(*http.Request) (*http.Response, error) {
		close(started)
		<-release
		return googleReply(503, `{"error":"temporarily_unavailable"}`)
	})}
	y, err := newYouTubeAuth(youtubeTestConfig, client, youtubeStore(t))
	if err != nil {
		t.Fatal(err)
	}
	y.token = &oauth2.Token{RefreshToken: "refresh"}
	result := make(chan error, 1)
	go func() { _, err := y.currentToken(t.Context()); result <- err }()
	<-started
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err = y.currentToken(ctx)
	close(release)
	if !errors.Is(err, context.Canceled) || <-result == nil || y.token == nil {
		t.Fatal("canceled waiter or transient refresh failure mishandled")
	}
}

func TestYouTubeAuthorizationRequiresRegistration(t *testing.T) {
	s := instanceState{
		youtube:      &youtubeAuth{token: &oauth2.Token{AccessToken: "saved"}},
		allowedHosts: []string{"music.youtube.com"},
		httpClient: &http.Client{Transport: googleTransport(func(*http.Request) (*http.Response, error) {
			t.Fatal("trial load sent an authorized request")
			return nil, nil
		})},
	}
	_, err := s.httpRequest(t.Context(), hostHTTPRequest{
		Method: http.MethodPost, URL: "https://music.youtube.com/youtubei/v1/search",
		Headers: http.Header{"Authorization": {"Tuneweave YouTube"}},
	}, nil)
	if err == nil {
		t.Fatal("authorization allowed before registration")
	}
}
