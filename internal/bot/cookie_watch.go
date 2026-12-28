package bot

import (
	"context"
	"sync"
	"time"

	tgb "github.com/go-telegram/bot"
	"github.com/go-telegram/bot/models"

	"github.com/XiaoMengXinX/TuneweaveBot/internal/config"
	"github.com/XiaoMengXinX/TuneweaveBot/internal/provider"
	"github.com/XiaoMengXinX/TuneweaveBot/internal/render"
)

const (
	cookieCheckInterval = 30 * time.Minute
	cookieWarnInterval  = 2 * time.Hour
)

type loginWatch struct {
	version uint64 // 登录或检测设置变化后，丢弃旧的检查结果
	warning bool
	cancel  context.CancelFunc
}

func (a *App) pluginSection(name string) string {
	if a.plugins != nil {
		if section, ok := a.plugins.ConfigSection(name); ok {
			return section
		}
	}
	return name
}

func (a *App) pluginSettings(section string) config.PluginSettings {
	a.warnMu.Lock()
	defer a.warnMu.Unlock()
	return a.cfg.Plugins.Settings[section]
}

// 调用方持有 warnMu。
func (a *App) loginWatch(name string) *loginWatch {
	w := a.loginWatches[name]
	if w == nil {
		w = &loginWatch{version: 1}
		a.loginWatches[name] = w
	}
	return w
}

func (a *App) loginVersion(name string) uint64 {
	a.warnMu.Lock()
	defer a.warnMu.Unlock()
	return a.loginWatch(name).version
}

func (a *App) watchCookie(ctx context.Context) {
	ticker := time.NewTicker(cookieCheckInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			a.checkCredentials(ctx)
		}
	}
}

func (a *App) checkCredentials(ctx context.Context) {
	var checks sync.WaitGroup
	for _, name := range a.auth.Names() {
		checks.Go(func() { a.checkCredential(ctx, name) })
	}
	checks.Wait()
}

func (a *App) checkCredential(ctx context.Context, name string) {
	a.warnMu.Lock()
	if a.cfg.Plugins.Settings[a.pluginSection(name)].SkipAuthCheck {
		a.warnMu.Unlock()
		return
	}
	w := a.loginWatch(name)
	w.version++
	version := w.version
	a.warnMu.Unlock()

	auth, _ := a.auth.Get(name)
	status, err := auth.Status(ctx)
	if ctx.Err() != nil {
		return
	}
	if err != nil {
		a.log.WithContext(ctx).Warnf("检查 %s 登录状态失败，保留上次结果: %v", name, err)
		return
	}
	a.setLoginStatus(ctx, name, status.Authenticated, version)
}

func (a *App) setLoginStatus(ctx context.Context, name string, loggedIn bool, version uint64) {
	a.warnMu.Lock()
	w := a.loginWatch(name)
	if version != 0 && version != w.version {
		a.warnMu.Unlock()
		return
	}
	w.version++
	changed := a.auth.SetAvailable(name, loggedIn)
	notice := a.updateLoginNotice(name, w)
	a.warnMu.Unlock()
	if changed {
		a.log.WithContext(ctx).WithField("plugin", name).Printf("登录状态：%s", render.LoginStatus(a.auth.State(name)))
	}
	if notice != nil {
		// 手动登录和退出持有loginMu，避免网络请求阻塞其他平台的登录。
		if version == 0 {
			go notice()
		} else {
			notice()
		}
	}
}

// 调用方持有warnMu。状态改变或关闭提醒时，同时取消在途通知和定时提醒。
func (a *App) updateLoginNotice(name string, w *loginWatch) func() {
	notify := a.cfg.Plugins.Settings[a.pluginSection(name)].AuthNotifyEnabled()
	warning := notify && !a.auth.Available(name)
	if notify && warning == w.warning {
		return nil
	}
	if w.cancel != nil {
		w.cancel()
		w.cancel = nil
	}
	w.warning = warning
	if !notify {
		return nil
	}
	ctx, cancel := context.WithCancel(a.pollCtx)
	w.cancel = cancel
	display := a.providerDisplay(name)
	if !warning {
		return func() { a.notifyAdmins(ctx, render.CookieResumedAdmin(display), nil) }
	}
	text := render.CookieExpiredAdminWarn(display, name, a.auth.CanDownload(name))
	go func() {
		ticker := time.NewTicker(cookieWarnInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				a.notifyAdmins(ctx, text, nil)
			}
		}
	}()
	return func() { a.notifyAdmins(ctx, text, nil) }
}

func (a *App) finishLogin(ctx context.Context, auth provider.Authenticator, state *provider.AuthState) loginEvent {
	if err := auth.Apply(ctx, state.Credential); err != nil {
		a.log.WithContext(ctx).Errorln(err)
		return loginEvent{state: loginFailed}
	}
	a.setLoginStatus(ctx, auth.Name(), true, 0)
	a.log.WithContext(ctx).WithField("plugin", auth.Name()).Printf("登录成功：%s", state.Nickname)
	return loginEvent{state: loginSuccess, nickname: state.Nickname}
}

func (a *App) notifyAdmins(ctx context.Context, text string, markup models.ReplyMarkup) {
	for _, adminID := range a.cfg.Bot.Admin {
		if ctx.Err() != nil {
			return
		}
		_, err := a.tg.SendMessage(ctx, &tgb.SendMessageParams{
			ChatID:      adminID,
			Text:        text,
			ParseMode:   models.ParseModeHTML,
			ReplyMarkup: markup,
		})
		if err != nil && ctx.Err() == nil {
			a.log.WithContext(ctx).Warnf("通知管理员 %d 失败: %v", adminID, err)
		}
	}
}
