package bot

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	tgb "github.com/go-telegram/bot"

	"github.com/XiaoMengXinX/TuneweaveBot/internal/auth"
	"github.com/XiaoMengXinX/TuneweaveBot/internal/config"
	"github.com/XiaoMengXinX/TuneweaveBot/internal/plugin"
	"github.com/XiaoMengXinX/TuneweaveBot/internal/provider"
	"github.com/XiaoMengXinX/TuneweaveBot/internal/webapp"
)

type monitoredGuest struct {
	fakeAuthenticator
	checks atomic.Int32
	fail   atomic.Bool
}

func (*monitoredGuest) Required() bool { return false }

func (p *monitoredGuest) Status(context.Context) (provider.AuthStatus, error) {
	p.checks.Add(1)
	if p.fail.Load() {
		return provider.AuthStatus{}, context.DeadlineExceeded
	}
	return provider.AuthStatus{}, nil
}

type loginNotifications struct{ messages []string }

func (n *loginNotifications) RoundTrip(r *http.Request) (*http.Response, error) {
	defer r.Body.Close()
	n.messages = append(n.messages, r.FormValue("text"))
	return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"ok":true,"result":{}}`))}, nil
}

func TestGuestLoginAlerts(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rec := &loginNotifications{}
		tg, err := tgb.New("1:test", tgb.WithSkipGetMe(), tgb.WithHTTPClient(time.Second, &http.Client{Transport: rec}))
		if err != nil {
			t.Fatal(err)
		}
		a := newTestApp(tg)
		a.pollCtx, a.reload = context.WithCancelCause(t.Context())
		defer a.reload(nil)
		a.cfgPath = filepath.Join(t.TempDir(), "config.toml")
		const settings = `[bot]
token = "1:test"
admin = [42]
[plugins.guest]
auth_notify = true
[plugins.off]
auth_check = false
`
		if err := os.WriteFile(a.cfgPath, []byte(settings), 0600); err != nil {
			t.Fatal(err)
		}
		load := func(defaultNotify bool) *config.Config {
			t.Helper()
			cfg, err := config.Load(a.cfgPath)
			if err != nil {
				t.Fatal(err)
			}
			cfg.Plugins.ApplyAuthDefaults([]plugin.PluginConfigSchema{{Name: "guest", HasAuth: true, AuthNotify: &defaultNotify}})
			return cfg
		}
		a.cfg = load(false)
		p := &monitoredGuest{fakeAuthenticator: fakeAuthenticator{name: "guest"}}
		off := &monitoredGuest{fakeAuthenticator: fakeAuthenticator{name: "off"}}
		a.auth = auth.New(p, off)
		a.checkCredentials(a.pollCtx)
		if off.checks.Load() != 0 || a.auth.State("off") != "unknown" || !a.auth.CanDownload("guest") || a.auth.State("guest") != "guest" {
			t.Fatal("unexpected startup state")
		}
		if len(rec.messages) != 1 || !strings.Contains(rec.messages[0], "匿名") || !strings.Contains(rec.messages[0], "/login guest") {
			t.Fatalf("guest notification: %v", rec.messages)
		}
		go a.watchCookie(a.pollCtx)
		synctest.Wait()
		time.Sleep(cookieWarnInterval)
		synctest.Wait()
		if len(rec.messages) != 2 || p.checks.Load() != 5 || off.checks.Load() != 0 {
			t.Fatalf("checks=%d, messages=%d", p.checks.Load(), len(rec.messages))
		}
		set := func(body string) {
			t.Helper()
			r := httptest.NewRequest("POST", "/", strings.NewReader(body))
			r.SetPathValue("name", "guest")
			if _, err := a.apiPluginSetAuth(r, webapp.User{ID: 42}); err != nil {
				t.Fatal(err)
			}
			a.inflight.Wait()
			synctest.Wait()
		}
		set(`{"key":"auth_notify","enabled":false}`)
		if load(true).Plugins.Settings["guest"].AuthNotifyEnabled() {
			t.Fatal("重载后应保留面板关闭的提醒")
		}
		time.Sleep(cookieWarnInterval)
		synctest.Wait()
		if len(rec.messages) != 2 || p.checks.Load() != 9 {
			t.Fatal("muting alerts affected checks or left alerts running")
		}
		set(`{"key":"auth_check","enabled":false}`)
		time.Sleep(cookieCheckInterval)
		synctest.Wait()
		if p.checks.Load() != 9 {
			t.Fatal("disabled check still ran")
		}
		set(`{"key":"auth_notify","enabled":true}`)
		if !load(false).Plugins.Settings["guest"].AuthNotifyEnabled() {
			t.Fatal("重载后应保留面板开启的提醒")
		}
		if len(rec.messages) != 3 || p.checks.Load() != 9 {
			t.Fatal("alert did not use known login state")
		}
		a.setLoginStatus(t.Context(), "guest", true, 0)
		p.fail.Store(true)
		set(`{"key":"auth_check","enabled":true}`)
		time.Sleep(cookieWarnInterval)
		synctest.Wait()
		if len(rec.messages) != 4 || p.checks.Load() != 14 || a.auth.State("guest") != "ok" {
			t.Fatal("network failure replaced known state or login did not stop reminders")
		}
	})
}

type delayedStatus struct {
	fakeAuthenticator
	started, release chan struct{}
}

func (d delayedStatus) Status(context.Context) (provider.AuthStatus, error) {
	close(d.started)
	<-d.release
	return provider.AuthStatus{}, nil
}

func TestLoginSupersedesPendingCheck(t *testing.T) {
	a := newTestApp(nil)
	p := delayedStatus{fakeAuthenticator{name: fakeProviderName}, make(chan struct{}), make(chan struct{})}
	a.auth = auth.New(p)
	a.cfg.Plugins.Settings[p.name] = config.PluginSettings{AuthNotify: new(false)}
	done := make(chan struct{})
	go func() {
		defer close(done)
		a.checkCredentials(t.Context())
	}()
	<-p.started
	if ev := a.finishLogin(t.Context(), p, &provider.AuthState{Credential: "new"}); ev.state != loginSuccess {
		t.Fatal("login failed")
	}
	close(p.release)
	<-done
	if a.auth.State(p.name) != "ok" {
		t.Fatal("stale status replaced the new login")
	}
}

func TestLoginSupersedesPendingSearch(t *testing.T) {
	a := newTestApp(nil)
	p := newFakeProvider()
	setTestProvider(t, a, p)
	a.cfg.Plugins.Settings[p.Name()] = config.PluginSettings{AuthNotify: new(false)}
	p.searchFn = func(ctx context.Context, _ string, _, _ int) ([]provider.TrackSummary, int, error) {
		a.setLoginStatus(t.Context(), p.Name(), true, 0)
		return nil, 0, provider.ErrAuthRequired
	}
	_, err := a.searchTracks(t.Context(), p.Name(), "old session")
	if err == nil || a.auth.State(p.Name()) != "ok" {
		t.Fatal("old search reset new login")
	}
}

func TestLoginIgnoresLegacyPersist(t *testing.T) {
	a := newTestApp(nil)
	p := fakeAuthenticator{name: fakeProviderName}
	a.auth = auth.New(p)
	a.cfgPath = filepath.Join(t.TempDir(), "config.toml")
	const original = "[bot]\ntoken = \"example\"\n[plugins.demo]\nenabled = true\n"
	if err := os.WriteFile(a.cfgPath, []byte(original), 0600); err != nil {
		t.Fatal(err)
	}
	var state provider.AuthState
	if err := json.Unmarshal([]byte(`{"state":"success","credential":"fixture","persist":{"section":"demo","key":"cookie"}}`), &state); err != nil {
		t.Fatal(err)
	}
	if ev := a.finishLogin(t.Context(), p, &state); ev.state != loginSuccess {
		t.Fatal("legacy login failed")
	}
	got, err := os.ReadFile(a.cfgPath)
	if err != nil || string(got) != original {
		t.Fatal("login changed the config file")
	}
}

type gatedAuthenticator struct {
	fakeAuthenticator
	started chan struct{}
	wait    chan struct{}
}

func (a gatedAuthenticator) Status(ctx context.Context) (provider.AuthStatus, error) {
	close(a.started)
	select {
	case <-a.wait:
		return provider.AuthStatus{Authenticated: true}, nil
	case <-ctx.Done():
		return provider.AuthStatus{}, ctx.Err()
	}
}

// 各平台的登录检查同时进行：两个平台互相等待对方开始，串行检查会一直卡住。
func TestCheckCredentialsConcurrently(t *testing.T) {
	a := newTestApp(nil)
	first, second := make(chan struct{}), make(chan struct{})
	a.auth = auth.New(
		gatedAuthenticator{fakeAuthenticator{name: "first"}, first, second},
		gatedAuthenticator{fakeAuthenticator{name: "second"}, second, first},
	)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	a.checkCredentials(ctx)
	if ctx.Err() != nil {
		t.Fatal("登录检查没有同时进行")
	}
	for _, name := range []string{"first", "second"} {
		if a.auth.State(name) != "ok" {
			t.Errorf("%s 登录状态 = %s", name, a.auth.State(name))
		}
	}
}
