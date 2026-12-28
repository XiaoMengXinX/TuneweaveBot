package bot

import (
	"context"
	"net/http"
	"strings"

	tgb "github.com/go-telegram/bot"
	"github.com/go-telegram/bot/models"

	"github.com/XiaoMengXinX/TuneweaveBot/internal/render"
	"github.com/XiaoMengXinX/TuneweaveBot/internal/webapp"
)

type logoutAuth interface {
	CanLogout() bool
	Logout(context.Context) error
}

func (a *App) logout(ctx context.Context, name string) error {
	auth, _ := a.auth.Get(name)
	session, ok := auth.(logoutAuth)
	if !ok || !session.CanLogout() {
		return badRequest(msgNoLogout)
	}
	if !a.loginMu.TryLock() {
		return conflict(msgLoginBusy)
	}
	defer a.loginMu.Unlock()
	if err := session.Logout(ctx); err != nil {
		a.log.WithContext(ctx).Errorf("退出 %s 登录失败: %v", name, err)
		return &apiError{http.StatusInternalServerError, msgLogoutFailed}
	}
	a.web.loginMu.Lock()
	if s := a.web.login; s != nil && s.provider == name {
		a.web.login = nil
	}
	a.web.loginMu.Unlock()
	a.setLoginStatus(ctx, name, false, 0)
	return nil
}

func (a *App) handleLogout(ctx context.Context, _ *tgb.Bot, update *models.Update) {
	m := update.Message
	text := "请在私聊中发送 <code>/logout 平台</code>，例如 <code>/logout ytm</code>"
	if m.Chat.Type == models.ChatTypePrivate {
		name := strings.TrimSpace(commandArguments(m))
		if name != "" {
			if p, ok := a.providers.Lookup(name); ok {
				name = p.Name()
			}
			if err := a.logout(ctx, name); err != nil {
				text = render.Escape(err.Error())
			} else {
				text = "已退出" + render.Escape(a.providerDisplay(name)) + "登录"
			}
		}
	}
	if _, err := a.reply(ctx, m, text); err != nil {
		a.log.WithContext(ctx).Errorln(err)
	}
}

func (a *App) apiLogout(r *http.Request, user webapp.User) (any, error) {
	var in struct {
		Provider string `json:"provider"`
	}
	if err := decodeBody(r, &in); err != nil {
		return nil, err
	}
	if err := a.logout(r.Context(), in.Provider); err != nil {
		return nil, err
	}
	return a.apiLoginState(r, user)
}
