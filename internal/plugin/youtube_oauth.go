package plugin

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"golang.org/x/oauth2"

	"github.com/XiaoMengXinX/TuneweaveBot/internal/auth"
	"github.com/XiaoMengXinX/TuneweaveBot/internal/provider"
	"github.com/XiaoMengXinX/TuneweaveBot/internal/store"
)

const (
	YouTubeCallbackPath = "/oauth/youtube/callback"
	youtubeProvider     = "youtubemusic"
	youtubeCredential   = "oauth:youtube"
	youtubeNamespace    = "@youtube" // 插件名称不能含 @，插件 KV 无法读取宿主令牌。
)

type YouTubeConfig struct {
	ClientID, ClientSecret, WebURL string
}

type youtubeAuth struct {
	config oauth2.Config
	client *http.Client
	store  *store.Store
	auths  *auth.Manager

	loginMu sync.Mutex
	login   *youtubeLogin

	// 所有实例共享续期结果。切换登录方式时插件已独占全部调用。
	refreshMu  sync.Mutex
	token      *oauth2.Token
	refreshing *youtubeRefresh
}

type youtubeRefresh struct {
	done  chan struct{}
	token *oauth2.Token
	err   error
}

type youtubeLogin struct {
	state, verifier, code string
	expires               time.Time
	received              bool
	token                 *oauth2.Token
}

func newYouTubeAuth(c YouTubeConfig, client *http.Client, st *store.Store) (*youtubeAuth, error) {
	base, err := url.Parse(c.WebURL)
	if err != nil || base.Scheme != "https" || base.Host == "" {
		return nil, errors.New("YouTube OAuth 需要 HTTPS 面板地址")
	}
	a := &youtubeAuth{client: client, store: st, config: oauth2.Config{
		ClientID: c.ClientID, ClientSecret: c.ClientSecret,
		RedirectURL: "https://" + base.Host + YouTubeCallbackPath,
		Scopes:      []string{"https://www.googleapis.com/auth/youtube.readonly"},
		Endpoint: oauth2.Endpoint{
			AuthURL: "https://accounts.google.com/o/oauth2/v2/auth", TokenURL: "https://oauth2.googleapis.com/token",
			AuthStyle: oauth2.AuthStyleInParams,
		},
	}}
	raw, ok, err := st.PluginKVGet(youtubeNamespace, c.ClientID)
	if err != nil {
		return nil, err
	}
	if ok {
		if err := json.Unmarshal(raw, &a.token); err != nil {
			return nil, errors.New("读取 YouTube OAuth 凭据失败")
		}
	}
	return a, nil
}

func (a *youtubeAuth) begin() *provider.AuthChallenge {
	const validity = 3 * time.Minute
	l := &youtubeLogin{state: rand.Text(), verifier: oauth2.GenerateVerifier(), expires: time.Now().Add(validity)}
	a.loginMu.Lock()
	a.login = l
	a.loginMu.Unlock()
	return &provider.AuthChallenge{Type: "link", Key: l.state, ExpiresIn: int(validity / time.Second),
		Content: a.config.AuthCodeURL(l.state, oauth2.AccessTypeOffline, oauth2.SetAuthURLParam("prompt", "consent"), oauth2.S256ChallengeOption(l.verifier)),
		Close: func() {
			a.loginMu.Lock()
			defer a.loginMu.Unlock()
			if a.login == l {
				a.login = nil
			}
		}}
}

func (m *Manager) YouTubeCallback(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	q := r.URL.Query()
	p := m.plugins[youtubeProvider]
	if p == nil || p.youtube == nil || !p.youtube.receive(q.Get("state"), q.Get("code"), q.Get("error")) {
		http.Error(w, "登录请求无效或已过期", http.StatusBadRequest)
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	fmt.Fprint(w, "已收到授权结果，请返回 Telegram 查看登录状态。")
}

func (a *youtubeAuth) receive(state, code, denied string) bool {
	a.loginMu.Lock()
	defer a.loginMu.Unlock()
	l := a.login
	if l == nil || l.state != state || l.received || !time.Now().Before(l.expires) {
		return false
	}
	if (code == "") == (denied == "") {
		return false
	}
	l.received, l.code = true, code
	return true
}

type youtubeCandidate struct{}

func (adapter *AuthAdapter) pollYouTube(ctx context.Context, key string) (*provider.AuthState, error) {
	a := adapter.plugin.youtube
	a.loginMu.Lock()
	l := a.login
	if l == nil || l.state != key || !time.Now().Before(l.expires) {
		a.loginMu.Unlock()
		return &provider.AuthState{State: provider.AuthExpired}, nil
	}
	if !l.received {
		a.loginMu.Unlock()
		return &provider.AuthState{State: provider.AuthWaiting}, nil
	}
	code := l.code
	l.code = ""
	a.loginMu.Unlock()
	if code == "" {
		return &provider.AuthState{State: provider.AuthDenied}, nil
	}
	ctx = context.WithValue(ctx, oauth2.HTTPClient, a.client)
	token, err := a.config.Exchange(ctx, code, oauth2.VerifierOption(l.verifier))
	if err != nil || token.RefreshToken == "" || !token.Valid() {
		return nil, errors.New("Google 授权码兑换失败或缺少离线授权")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://www.googleapis.com/youtube/v3/channels?part=id&mine=true&fields=items(id)", nil)
	if err != nil {
		return nil, err
	}
	token.SetAuthHeader(req)
	res, err := a.client.Do(req)
	if err != nil {
		return nil, errors.New("YouTube 授权验证请求失败")
	}
	defer res.Body.Close()
	if res.StatusCode == http.StatusForbidden {
		var failure struct {
			Error struct{ Details []struct{ Reason string } }
		}
		if json.NewDecoder(res.Body).Decode(&failure) == nil {
			for _, detail := range failure.Error.Details {
				if detail.Reason == "ACCESS_TOKEN_SCOPE_INSUFFICIENT" {
					return &provider.AuthState{State: provider.AuthInsufficientScope}, nil
				}
			}
		}
	}
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("YouTube 授权验证失败 HTTP %d", res.StatusCode)
	}
	// Data API 授权通过后，还要确认当前 YTM 客户端能识别登录。
	candidate, err := adapter.Submit(context.WithValue(ctx, youtubeCandidate{}, token), youtubeCredential, "")
	if err != nil {
		return nil, err
	}
	if candidate.State == provider.AuthInsufficientScope {
		return candidate, nil
	}
	if candidate.State != provider.AuthSuccess {
		return nil, errors.New("YouTube Music 未识别 Google 授权")
	}
	a.loginMu.Lock()
	defer a.loginMu.Unlock()
	if a.login != l || !time.Now().Before(l.expires) {
		return &provider.AuthState{State: provider.AuthExpired}, nil
	}
	l.token = token
	return &provider.AuthState{State: provider.AuthSuccess, Credential: youtubeCredential + ":" + l.state}, nil
}

func (a *youtubeAuth) grant(credential string) (*oauth2.Token, error) {
	a.loginMu.Lock()
	defer a.loginMu.Unlock()
	l := a.login
	if l == nil || credential != youtubeCredential+":"+l.state || l.token == nil || !time.Now().Before(l.expires) {
		return nil, errors.New("YouTube OAuth 授权已过期")
	}
	a.login = nil
	return l.token, nil
}

func (a *youtubeAuth) save(st *store.Store, t *oauth2.Token) error {
	if t == nil {
		return st.PluginKVDelete(youtubeNamespace, a.config.ClientID)
	}
	raw, err := json.Marshal(t)
	if err != nil {
		return err
	}
	return st.PluginKVSet(youtubeNamespace, a.config.ClientID, raw)
}

func (a *youtubeAuth) authorize(req *http.Request) error {
	if req.URL.Scheme != "https" || req.URL.Host != "music.youtube.com" || req.URL.User != nil || req.Method != http.MethodPost || !strings.HasPrefix(req.URL.Path, "/youtubei/v1/") {
		return errors.New("YouTube OAuth 请求目标无效")
	}
	if token, ok := req.Context().Value(youtubeCandidate{}).(*oauth2.Token); ok {
		token.SetAuthHeader(req)
		return nil
	}
	token, err := a.currentToken(req.Context())
	if err != nil {
		return err
	}
	token.SetAuthHeader(req)
	return nil
}

// 401 可能来自较早发出的请求，只有当前使用的令牌需要在下次请求前续期。
func (a *youtubeAuth) reject(header string) {
	a.refreshMu.Lock()
	defer a.refreshMu.Unlock()
	if a.token != nil && header == a.token.Type()+" "+a.token.AccessToken {
		expired := *a.token
		expired.AccessToken = ""
		a.token = &expired
	}
}

func (a *youtubeAuth) currentToken(ctx context.Context) (*oauth2.Token, error) {
	a.refreshMu.Lock()
	token := a.token
	if token == nil {
		a.refreshMu.Unlock()
		return nil, provider.ErrAuthRequired
	}
	if token.Valid() {
		a.refreshMu.Unlock()
		return token, nil
	}
	if pending := a.refreshing; pending != nil {
		a.refreshMu.Unlock()
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-pending.done:
			return pending.token, pending.err
		}
	}
	pending := &youtubeRefresh{done: make(chan struct{})}
	a.refreshing = pending
	a.refreshMu.Unlock()

	pending.token, pending.err = a.refresh(ctx, token)
	a.refreshMu.Lock()
	defer a.refreshMu.Unlock()
	if pending.err == nil || errors.Is(pending.err, provider.ErrAuthRequired) {
		a.token = pending.token
	}
	a.refreshing = nil
	close(pending.done)
	return pending.token, pending.err
}

func (a *youtubeAuth) refresh(ctx context.Context, old *oauth2.Token) (*oauth2.Token, error) {
	ctx = context.WithValue(ctx, oauth2.HTTPClient, a.client)
	token, err := a.config.TokenSource(ctx, old).Token()
	if err != nil {
		if e, ok := errors.AsType[*oauth2.RetrieveError](err); !ok || e.ErrorCode != "invalid_grant" {
			return nil, errors.New("Google OAuth 续期失败")
		}
		if err := a.save(a.store, nil); err != nil {
			return nil, err
		}
		a.auths.SetAvailable(youtubeProvider, false)
		return nil, provider.ErrAuthRequired
	}
	if err := a.save(a.store, token); err != nil {
		return nil, err
	}
	return token, nil
}
