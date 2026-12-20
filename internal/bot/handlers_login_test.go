package bot

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"image/png"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	tgb "github.com/go-telegram/bot"
	"github.com/go-telegram/bot/models"
	"github.com/skip2/go-qrcode"

	"github.com/XiaoMengXinX/TuneweaveBot/internal/auth"
	"github.com/XiaoMengXinX/TuneweaveBot/internal/config"
	"github.com/XiaoMengXinX/TuneweaveBot/internal/provider"
	"github.com/XiaoMengXinX/TuneweaveBot/internal/render"
	"github.com/XiaoMengXinX/TuneweaveBot/internal/webapp"
)

func TestLoginPNG(t *testing.T) {
	image, err := loginPNG("https://example.org/login")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := png.DecodeConfig(bytes.NewReader(image)); err != nil {
		t.Fatal(err)
	}
	got, err := loginPNG(qrPNGPrefix + base64.StdEncoding.EncodeToString(image))
	if err != nil || !bytes.Equal(got, image) {
		t.Fatal("platform QR image must be sent unchanged")
	}
	for _, invalid := range []string{"!", "YWJj"} {
		if _, err := loginPNG(qrPNGPrefix + invalid); err == nil {
			t.Error("accepted invalid QR image")
		}
	}
}

func TestWebLoginSubmission(t *testing.T) {
	a := newTestApp(nil)
	ctx, cancel := context.WithCancelCause(t.Context())
	defer cancel(nil)
	s := &webLogin{id: "current", owner: 42, kind: "token", event: loginEvent{state: loginWaiting},
		expiresAt: time.Now().Add(time.Minute), token: make(chan string, 1), cancel: cancel}
	a.web.login = s
	submit := func(id string, owner int64) error {
		req := httptest.NewRequest(http.MethodPost, "/api/admin/login/token", strings.NewReader(`{"id":"`+id+`","token":"test"}`))
		_, err := a.apiLoginToken(req, webapp.User{ID: owner})
		return err
	}
	if submit("old", 42) == nil || submit("current", 7) == nil {
		t.Fatal("accepted a different session or owner")
	}
	s.expiresAt = time.Now().Add(-time.Minute)
	if submit("current", 42) == nil {
		t.Fatal("accepted expired session")
	}
	s.expiresAt = time.Now().Add(time.Minute)
	if err := submit("current", 42); err != nil {
		t.Fatal(err)
	}
	if <-s.token != "test" || submit("current", 42) == nil {
		t.Fatal("expected one token submission")
	}
	req := httptest.NewRequest(http.MethodDelete, "/api/admin/login?id=current", nil)
	if _, err := a.apiLoginCancel(req, webapp.User{ID: 7}); err == nil || ctx.Err() != nil {
		t.Fatal("another admin cancelled the login")
	}
	if _, err := a.apiLoginCancel(req, webapp.User{ID: 42}); err != nil || context.Cause(ctx) != errLoginCancelled {
		t.Fatal("owner could not cancel")
	}
}

type waitingLogin struct {
	fakeAuthenticator
	started chan struct{}
}

func (w waitingLogin) Begin(ctx context.Context, mode string) (*provider.AuthChallenge, error) {
	close(w.started)
	<-ctx.Done()
	return nil, ctx.Err()
}

func TestReloadCancelsWebLoginBegin(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a := newTestApp(nil)
		a.pollCtx, a.reload = context.WithCancelCause(a.workCtx)
		defer a.reload(nil)
		login := waitingLogin{fakeAuthenticator{name: "demo"}, make(chan struct{})}
		a.auth = auth.New(login)
		req := httptest.NewRequest(http.MethodPost, "/api/admin/login", strings.NewReader(`{"provider":"demo"}`))
		done := make(chan error, 1)
		go func() {
			_, err := a.apiLoginBegin(req, webapp.User{ID: 42})
			done <- err
		}()
		<-login.started
		a.requestReload()
		synctest.Wait()
		select {
		case err := <-done:
			if err == nil || !a.loginMu.TryLock() {
				t.Fatal("expected canceled login to release the login lock")
			}
			a.loginMu.Unlock()
		default:
			t.Fatal("reload left login initialization running")
		}
	})
}

func TestLoginSmallPNG(t *testing.T) {
	small, err := qrcode.Encode("https://example.org/login", qrcode.High, 111)
	if err != nil {
		t.Fatal(err)
	}
	data, err := loginPNG(qrPNGPrefix + base64.StdEncoding.EncodeToString(small))
	if err != nil {
		t.Fatal(err)
	}
	img, err := png.Decode(bytes.NewReader(data))
	if err != nil || img.Bounds().Dx() != 512 || img.Bounds().Dy() != 512 {
		t.Fatalf("expected 512px QR image, err=%v", err)
	}
	var black, white bool
	for y := range 512 {
		for x := range 512 {
			r, _, _, _ := img.At(x, y).RGBA()
			switch r {
			case 0:
				black = true
			case 65535:
				white = true
			default:
				t.Fatal("blurred QR image")
			}
		}
	}
	if !black || !white {
		t.Fatal("blank QR image")
	}
}

type loginProbe struct {
	fakeAuthenticator
	modes []string
}

func (p *loginProbe) Begin(_ context.Context, mode string) (*provider.AuthChallenge, error) {
	p.modes = append(p.modes, mode)
	return nil, provider.ErrUnsupported
}

func TestLoginSelection(t *testing.T) {
	var menu models.InlineKeyboardMarkup
	var edited string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/sendMessage") && r.FormValue("reply_markup") != "":
			if err := json.Unmarshal([]byte(r.FormValue("reply_markup")), &menu); err != nil {
				t.Error(err)
			}
		case strings.HasSuffix(r.URL.Path, "/editMessageText"):
			edited = r.FormValue("text")
		case strings.HasSuffix(r.URL.Path, "/answerCallbackQuery"):
			_, _ = w.Write([]byte(`{"ok":true,"result":true}`))
			return
		}
		_, _ = w.Write([]byte(`{"ok":true,"result":{"message_id":10}}`))
	}))
	defer srv.Close()
	tg, err := tgb.New("1:test", tgb.WithServerURL(srv.URL), tgb.WithSkipGetMe(), tgb.WithNotAsyncHandlers())
	if err != nil {
		t.Fatal(err)
	}
	a := newTestApp(tg)
	ne := &loginProbe{fakeAuthenticator: fakeAuthenticator{name: fakeProviderName}}
	qq := &loginProbe{fakeAuthenticator: fakeAuthenticator{name: "qqmusic"}}
	a.auth = auth.New(ne, qq)
	a.registerHandlers(tg)
	chat := models.Chat{ID: 42, Type: models.ChatTypePrivate}
	command := func(text string) {
		tg.ProcessUpdate(t.Context(), &models.Update{Message: &models.Message{
			ID: 1, Text: text, Chat: chat, From: &models.User{ID: 42},
			Entities: []models.MessageEntity{{Type: models.MessageEntityTypeBotCommand, Length: len("/login")}},
		}})
	}
	press := func(data string, user int64) {
		tg.ProcessUpdate(t.Context(), &models.Update{CallbackQuery: &models.CallbackQuery{
			ID: "q", From: models.User{ID: user}, Data: data,
			Message: models.MaybeInaccessibleMessage{Message: &models.Message{ID: 10, Chat: chat}},
		}})
	}
	command("/login")
	rows := menu.InlineKeyboard
	if len(rows) != 2 || len(rows[0]) != 2 || rows[0][0].Text != fakeProviderDisplay || len(rows[1]) != 1 {
		t.Fatalf("unexpected platform menu: %+v", rows)
	}
	press(rows[0][1].CallbackData, 7)
	press(rows[1][0].CallbackData, 42)
	if len(ne.modes)+len(qq.modes) != 0 || edited != render.LoginCancelled {
		t.Fatal("login should require an admin to select a platform")
	}
	command("/login")
	press(menu.InlineKeyboard[0][1].CallbackData, 42)
	command("/login token")
	press(menu.InlineKeyboard[0][1].CallbackData, 42)
	command("/login ne token")
	if !slices.Equal(qq.modes, []string{"", "token"}) || !slices.Equal(ne.modes, []string{"token"}) {
		t.Fatalf("unexpected login calls: qq=%q, ne=%q", qq.modes, ne.modes)
	}
	a.auth = auth.New(ne)
	press(rows[0][1].CallbackData, 42)
	if len(qq.modes) != 2 || len(ne.modes) != 1 {
		t.Fatal("stale platform selection started a login")
	}
}

type failedConfirmation struct {
	fakeAuthenticator
	polls int
}

func (p *failedConfirmation) Poll(context.Context, string) (*provider.AuthState, error) {
	p.polls++
	if p.polls == 1 {
		return nil, context.DeadlineExceeded
	}
	return nil, provider.ErrAuthRequired
}

func TestLoginConfirmationStopsPolling(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a := newTestApp(nil)
		p := &failedConfirmation{}
		var result loginEvent
		a.pollQRLogin(t.Context(), p, "test", time.Now().Add(time.Minute), func(e loginEvent) { result = e })
		if p.polls != 2 || result.state != loginFailed {
			t.Fatalf("polls=%d, state=%q", p.polls, result.state)
		}
	})
}

type logoutProbe struct {
	fakeAuthenticator
	err   error
	calls int
}

func (*logoutProbe) CanLogout() bool                { return true }
func (p *logoutProbe) Logout(context.Context) error { p.calls++; return p.err }

func TestLogout(t *testing.T) {
	a := newTestApp(nil)
	p := &logoutProbe{fakeAuthenticator: fakeAuthenticator{name: fakeProviderName}}
	a.auth = auth.New(p)
	a.cfg.Plugins.Settings[p.name] = config.PluginSettings{AuthNotify: new(false)}
	a.auth.SetAvailable(p.name, true)
	a.loginMu.Lock()
	err := a.logout(t.Context(), p.name)
	a.loginMu.Unlock()
	if err == nil || p.calls != 0 {
		t.Fatal("logout raced active login")
	}
	p.err = provider.ErrUnsupported
	if err := a.logout(t.Context(), p.name); err == nil || !a.auth.Available(p.name) {
		t.Fatal("failed logout cleared status")
	}
	p.err = nil
	req := httptest.NewRequest(http.MethodPost, "/api/admin/logout", strings.NewReader(`{"provider":"`+p.name+`"}`))
	if _, err := a.apiLogout(req, webapp.User{ID: 42}); err != nil || a.auth.Available(p.name) || p.calls != 2 {
		t.Fatalf("logout failed: %v", err)
	}
}
