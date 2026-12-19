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
	"time"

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

type scopeDeniedAuth struct{ fakeAuthenticator }

func (scopeDeniedAuth) Poll(context.Context, string) (*provider.AuthState, error) {
	return &provider.AuthState{State: provider.AuthInsufficientScope}, nil
}

func TestLoginInsufficientScope(t *testing.T) {
	app := newTestApp(nil)
	var event loginEvent
	app.pollQRLogin(t.Context(), scopeDeniedAuth{}, "key", time.Now().Add(5*time.Second), func(e loginEvent) { event = e })
	if !event.terminal() || event.state != "insufficient_scope" || !strings.Contains(event.text(), "授权范围不足") {
		t.Fatalf("unexpected login result %q: %s", event.state, event.text())
	}
}
