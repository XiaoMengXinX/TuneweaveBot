package bot

import (
	"context"
	"encoding/base64"
	"net/http"
	"time"

	"github.com/XiaoMengXinX/TuneweaveBot/internal/logging"
	"github.com/XiaoMengXinX/TuneweaveBot/internal/provider"
	"github.com/XiaoMengXinX/TuneweaveBot/internal/webapp"
)

// webLogin 是从面板发起的登录会话，结束后保留终态供页面读取。字段由 webState.loginMu 保护。
type webLogin struct {
	id        string
	owner     int64
	provider  string
	kind      string // qr | link | token
	key       string // 轮询或提交 key
	content   string // link：登录链接；token：提示文案
	qr        string // qr：二维码 PNG 的 data URL
	expiresAt time.Time
	event     loginEvent
	submitted bool
	token     chan string
	cancel    context.CancelCauseFunc
}

func (a *App) setWebLoginEvent(session *webLogin, ev loginEvent) {
	a.web.loginMu.Lock()
	defer a.web.loginMu.Unlock()
	session.event = ev
}

func (a *App) apiLoginState(r *http.Request, user webapp.User) (any, error) {
	type authDTO struct {
		Name      string `json:"name"`
		Display   string `json:"display"`
		Known     bool   `json:"known"`
		Available bool   `json:"available"`
		Required  bool   `json:"required"`
		CanLogout bool   `json:"can_logout"`
	}
	names := a.auth.Names()
	providers := make([]authDTO, 0, len(names))
	for _, name := range names {
		auth, _ := a.auth.Get(name)
		state := a.auth.State(name)
		session, ok := auth.(logoutAuth)
		providers = append(providers, authDTO{
			Name: name, Display: a.providerDisplay(name),
			Available: state == "ok", Known: state != "unknown",
			Required: auth.Required(), CanLogout: ok && session.CanLogout(),
		})
	}

	var session map[string]any
	active := false
	a.web.loginMu.Lock()
	if s := a.web.login; s != nil && s.owner == user.ID {
		active = !s.event.terminal()
		session = map[string]any{
			"id":         s.id,
			"provider":   s.provider,
			"type":       s.kind,
			"content":    s.content,
			"qr":         s.qr,
			"expires_at": s.expiresAt.Unix(),
			"state":      s.event.state,
			"nickname":   s.event.nickname,
		}
	}
	a.web.loginMu.Unlock()

	// 其他管理员的面板会话和命令会话共用登录锁。
	busy := false
	if !active {
		if a.loginMu.TryLock() {
			a.loginMu.Unlock()
		} else {
			busy = true
		}
	}
	return map[string]any{"providers": providers, "session": session, "busy": busy}, nil
}

func (a *App) apiLoginBegin(r *http.Request, user webapp.User) (any, error) {
	var req struct {
		Provider string `json:"provider"`
		Mode     string `json:"mode"`
	}
	if err := decodeBody(r, &req); err != nil {
		return nil, err
	}
	auth, ok := a.auth.Get(req.Provider)
	if !ok {
		return nil, badRequest(msgLoginUnsupported)
	}
	if !a.loginMu.TryLock() {
		return nil, conflict(msgLoginBusy)
	}
	sessCtx, cancel := context.WithCancelCause(logging.InheritRequest(a.pollCtx, r.Context()))
	stop := context.AfterFunc(r.Context(), func() { cancel(r.Context().Err()) })
	session, err := a.beginWebLogin(sessCtx, auth, req.Mode)
	stop()
	if err != nil {
		cancel(nil)
		a.loginMu.Unlock()
		a.log.WithContext(r.Context()).Errorln(err)
		return nil, &apiError{http.StatusBadGateway, msgLoginBeginFailed}
	}

	session.cancel = cancel
	session.owner = user.ID
	a.web.loginMu.Lock()
	a.web.login = session
	a.web.loginMu.Unlock()
	a.goInflight(r.Context(), func(context.Context) {
		defer a.loginMu.Unlock()
		defer cancel(nil)
		a.runWebLogin(sessCtx, auth, session)
	})
	return a.apiLoginState(r, user)
}

func (a *App) beginWebLogin(ctx context.Context, auth provider.Authenticator, mode string) (*webLogin, error) {
	challenge, err := auth.Begin(ctx, mode)
	if err != nil {
		return nil, err
	}
	session := &webLogin{
		id:       newUpdateToken(),
		provider: auth.Name(),
		kind:     challenge.Type,
		content:  challenge.Content,
		token:    make(chan string, 1),
		event:    loginEvent{state: loginWaiting},
	}
	switch challenge.Type {
	case "token":
		session.expiresAt = time.Now().Add(tokenLoginBudget)
	case "link":
		session.expiresAt = time.Now().Add(loginQRValidity(challenge))
	default:
		png, err := loginPNG(challenge.Content)
		if err != nil {
			return nil, err
		}
		session.kind = "qr"
		session.content = ""
		session.qr = qrPNGPrefix + base64.StdEncoding.EncodeToString(png)
		session.expiresAt = time.Now().Add(loginQRValidity(challenge))
	}
	session.key = challenge.Key
	return session, nil
}

func (a *App) runWebLogin(ctx context.Context, auth provider.Authenticator, session *webLogin) {
	report := func(ev loginEvent) { a.setWebLoginEvent(session, ev) }
	if session.kind != "token" {
		a.pollQRLogin(ctx, auth, session.key, session.expiresAt, report)
		return
	}
	select {
	case token := <-session.token:
		report(a.submitToken(ctx, auth, session.key, token))
	case <-time.After(time.Until(session.expiresAt)):
		report(loginEvent{state: loginExpired})
	case <-ctx.Done():
		report(loginAbortEvent(ctx))
	}
}

// activeWebLogin 在持有 loginMu 时检查会话归属和状态。
func (a *App) activeWebLogin(id string, owner int64) (*webLogin, bool) {
	s := a.web.login
	return s, s != nil && s.id == id && s.owner == owner && !s.event.terminal() && time.Now().Before(s.expiresAt)
}

func (a *App) apiLoginToken(r *http.Request, user webapp.User) (any, error) {
	var req struct {
		ID    string `json:"id"`
		Token string `json:"token"`
	}
	if err := decodeBody(r, &req); err != nil {
		return nil, err
	}
	if req.Token == "" {
		return nil, badRequest(msgTokenEmpty)
	}
	a.web.loginMu.Lock()
	defer a.web.loginMu.Unlock()
	session, ok := a.activeWebLogin(req.ID, user.ID)
	if !ok || session.kind != "token" {
		return nil, conflict(msgLoginNoSession)
	}
	if session.submitted {
		return nil, conflict(msgTokenSubmitted)
	}
	session.submitted = true
	session.token <- req.Token
	return nil, nil
}

func (a *App) apiLoginCancel(r *http.Request, user webapp.User) (any, error) {
	a.web.loginMu.Lock()
	defer a.web.loginMu.Unlock()
	session, ok := a.activeWebLogin(r.URL.Query().Get("id"), user.ID)
	if !ok {
		return nil, conflict(msgLoginNoSession)
	}
	session.cancel(errLoginCancelled)
	return nil, nil
}
