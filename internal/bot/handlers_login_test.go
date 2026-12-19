package bot

import (
	"bytes"
	"context"
	"encoding/base64"
	"image/png"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/XiaoMengXinX/TuneweaveBot/internal/auth"
	"github.com/XiaoMengXinX/TuneweaveBot/internal/provider"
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
