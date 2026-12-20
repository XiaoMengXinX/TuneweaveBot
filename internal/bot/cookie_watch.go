package bot

import (
	"context"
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
	for _, name := range a.auth.Names() {
		a.checkCredential(ctx, name)
	}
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
		a.log.Warnf("检查 %s 登录状态失败，保留上次结果: %v", name, err)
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
	notice := a.loginNotice(name, w)
	a.warnMu.Unlock()
	if changed {
		a.log.Printf("%s 登录状态：%s", name, render.LoginStatus(a.auth.State(name)))
	}
	if notice != "" {
		a.notifyAdmins(ctx, notice, nil)
	}
}

// 调用方持有 warnMu。提醒与能否匿名下载相互独立，每个平台最多一个提醒循环。
func (a *App) loginNotice(name string, w *loginWatch) string {
	notify := a.cfg.Plugins.Settings[a.pluginSection(name)].AuthNotifyEnabled()
	if !notify || a.auth.Available(name) {
		if w.cancel != nil {
			w.cancel()
			w.cancel = nil
			if notify {
				return render.CookieResumedAdmin(a.providerDisplay(name))
			}
		}
		return ""
	}
	if w.cancel != nil {
		return ""
	}
	text := render.CookieExpiredAdminWarn(a.providerDisplay(name), name, a.auth.CanDownload(name))
	ctx, cancel := context.WithCancel(a.pollCtx)
	w.cancel = cancel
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
	return text
}

// finishLogin 应用登录凭据。note 是配置写回失败等附加提示，err 非空表示登录未真正生效。
func (a *App) finishLogin(ctx context.Context, auth provider.Authenticator, state *provider.AuthState) (note string, err error) {
	if err := auth.Apply(ctx, state.Credential); err != nil {
		a.log.Errorln(err)
		return "\n应用凭据失败: " + err.Error(), err
	}
	if state.Persist != nil {
		if err := config.UpdatePluginValue(a.cfgPath, state.Persist.Section, state.Persist.Key, state.Credential); err != nil {
			a.log.Errorln(err)
			note = "\n配置文件写入失败: " + err.Error() + "\n本次登录已生效，重启后将失效"
		}
	}
	a.setLoginStatus(a.pollCtx, auth.Name(), true, 0)
	a.log.Printf("%s 登录成功: %s", auth.Name(), state.Nickname)
	return note, nil
}

func (a *App) notifyAdmins(ctx context.Context, text string, markup models.ReplyMarkup) {
	for _, adminID := range a.cfg.Bot.Admin {
		_, err := a.tg.SendMessage(ctx, &tgb.SendMessageParams{
			ChatID:      adminID,
			Text:        text,
			ParseMode:   models.ParseModeHTML,
			ReplyMarkup: markup,
		})
		if err != nil {
			a.log.Warnf("通知管理员 %d 失败: %v", adminID, err)
		}
	}
}
