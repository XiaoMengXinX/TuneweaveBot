package bot

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	tgb "github.com/go-telegram/bot"
	"github.com/go-telegram/bot/models"
	"github.com/robfig/cron/v3"

	"github.com/XiaoMengXinX/TuneweaveBot/internal/logging"
	"github.com/XiaoMengXinX/TuneweaveBot/internal/plugin"
	"github.com/XiaoMengXinX/TuneweaveBot/internal/render"
	"github.com/XiaoMengXinX/TuneweaveBot/internal/selfupdate"
)

const (
	updateCallbackPrefix = "pluginupdate "
	updateOfferTTL       = 24 * time.Hour
	updateOfferValidFor  = "24 小时"
	updateCheckTimeout   = 2 * time.Minute
	updateApplyTimeout   = 10 * time.Minute
)

// 每个按钮只对应一种操作，更新插件不会同时替换主程序。
type updateOffer struct {
	names   []string
	bot     *selfupdate.Release
	expires time.Time
}

type updateCheck struct {
	plugins []plugin.Update
	bot     *selfupdate.Release
	checked int
	err     error
}

func (c updateCheck) available() bool { return c.bot != nil || len(c.plugins) > 0 }

func (a *App) checkUpdates(ctx context.Context) updateCheck {
	ctx, cancel := context.WithTimeout(ctx, updateCheckTimeout)
	defer cancel()
	var c updateCheck
	var botErr error
	var wg sync.WaitGroup
	if a.updateClient != nil {
		c.checked++
		wg.Go(func() {
			c.bot, botErr = selfupdate.Check(ctx, a.updateClient, a.build.VersionName)
		})
	}
	plugins, checked, err := a.plugins.CheckUpdates(ctx)
	wg.Wait()
	c.plugins, c.err = plugins, err
	c.checked += checked
	if botErr != nil {
		c.err = errors.Join(c.err, fmt.Errorf("TuneweaveBot: %w", botErr))
	}
	if c.err != nil {
		a.log.WithContext(ctx).Warnf("检查更新失败：%v", c.err)
	}
	return c
}

func (a *App) watchUpdates(ctx context.Context) {
	if a.cfg.Bot.UpdateCron == "" || len(a.cfg.Bot.Admin) == 0 {
		return
	}
	sched, err := cron.ParseStandard(a.cfg.Bot.UpdateCron)
	if err != nil {
		a.log.WithContext(ctx).Errorf("update_cron 不合法: %v", err)
		return
	}
	for ctx.Err() == nil {
		next := sched.Next(time.Now())
		if next.IsZero() {
			a.log.WithContext(ctx).Warnf("update_cron %q 没有可执行的日期，停止检查更新", a.cfg.Bot.UpdateCron)
			return
		}
		timer := time.NewTimer(time.Until(next))
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
			a.notifyUpdates(ctx)
		}
	}
}

// 将已经校验的文件交给本次重载。若退出或其他重载先到，取消本次更新。
type updateRestart struct{ update *selfupdate.Update }

func (*updateRestart) Error() string { return "restart for bot update" }
func (*updateRestart) Unwrap() error { return ErrReload }

func (a *App) installBotUpdate(ctx context.Context, release *selfupdate.Release, adminID int64) error {
	ctx, cancel := context.WithTimeout(logging.InheritRequest(a.workCtx, ctx), updateApplyTimeout)
	defer cancel()
	u, err := release.Prepare(ctx)
	if err != nil {
		a.log.WithContext(ctx).Warnf("更新主程序 %s 失败: %v", release.Version, err)
		return err
	}
	restart := &updateRestart{update: u}
	a.reload(restart)
	if context.Cause(a.pollCtx) != restart {
		u.Discard()
		return errors.New("Bot 正在重载，请稍后重试")
	}
	a.log.WithContext(ctx).Infof("管理员 %d 确认更新主程序到 %s，文件校验通过", adminID, u.Version)
	return nil
}

func (a *App) notifyUpdates(ctx context.Context) {
	c := a.checkUpdates(ctx)
	if !c.available() {
		return
	}
	text, markup := a.offerUpdates(c)
	for _, adminID := range a.cfg.Bot.Admin {
		if _, err := a.tg.SendMessage(ctx, &tgb.SendMessageParams{
			ChatID:      adminID,
			Text:        text,
			ParseMode:   models.ParseModeHTML,
			ReplyMarkup: markup,
		}); err != nil {
			a.log.WithContext(ctx).Warnf("向管理员 %d 发送更新通知失败: %v", adminID, err)
		}
	}
}

func (a *App) handleCheckUpdate(ctx context.Context, tg *tgb.Bot, update *models.Update) {
	m := update.Message
	status, err := a.reply(ctx, m, render.CheckingUpdates)
	if err != nil {
		a.log.WithContext(ctx).Errorln(err)
		return
	}
	c := a.checkUpdates(ctx)
	var text string
	var markup models.ReplyMarkup
	switch {
	case c.available():
		text, markup = a.offerUpdates(c)
	case c.err != nil:
		text = render.UpdateCheckFailed("请查看日志后重试")
	case c.checked == 0:
		text = render.NoUpdatablePlugins
	default:
		text = render.NoUpdates
	}
	if err := a.editMessage(ctx, m.Chat.ID, status.ID, text, markup); err != nil {
		a.log.WithContext(ctx).Errorln(err)
	}
}

func (a *App) offerUpdates(c updateCheck) (string, models.InlineKeyboardMarkup) {
	var lines []string
	var markup models.InlineKeyboardMarkup
	addButton := func(label string, offer updateOffer) {
		markup.InlineKeyboard = append(markup.InlineKeyboard, []models.InlineKeyboardButton{{
			Text: label, CallbackData: updateCallbackPrefix + a.saveUpdateOffer(offer),
		}})
	}
	if c.bot != nil {
		lines = append(lines, render.BotUpdateLine(a.build.VersionName, c.bot.Version))
		addButton(render.UpdateBot, updateOffer{bot: c.bot})
	}
	if len(c.plugins) > 0 {
		names := make([]string, 0, len(c.plugins))
		for _, u := range c.plugins {
			names = append(names, u.Name)
			lines = append(lines, render.PluginUpdateLine(u.DisplayName, u.Name,
				render.PluginVersion(u.Current.Version, u.Current.BuildTime),
				render.PluginVersion(u.Latest.Version, u.Latest.BuildTime)))
		}
		addButton(render.UpdatePlugins, updateOffer{names: names})
	}
	var errText string
	if c.err != nil {
		errText = "请查看日志后重试"
	}
	return render.UpdatesAvailable(lines, updateOfferValidFor, errText), markup
}

func (a *App) saveUpdateOffer(offer updateOffer) string {
	token := newUpdateToken()
	now := time.Now()
	a.updateMu.Lock()
	defer a.updateMu.Unlock()
	for t, o := range a.updateOffers {
		if now.After(o.expires) {
			delete(a.updateOffers, t)
		}
	}
	offer.expires = now.Add(updateOfferTTL)
	a.updateOffers[token] = offer
	return token
}

// takeUpdateOffer 取出并作废 token 对应的更新；不存在或已过期时返回 false。
func (a *App) takeUpdateOffer(token string) (updateOffer, bool) {
	a.updateMu.Lock()
	defer a.updateMu.Unlock()
	offer, ok := a.updateOffers[token]
	delete(a.updateOffers, token)
	return offer, ok && time.Now().Before(offer.expires)
}

func (a *App) handleCallbackUpdate(ctx context.Context, tg *tgb.Bot, update *models.Update) {
	query := update.CallbackQuery
	msg := query.Message.Message
	report := func(text string) {
		var err error
		if msg != nil {
			err = a.editMessage(ctx, msg.Chat.ID, msg.ID, text, emptyKeyboard())
		} else {
			_, err = a.sendMessage(ctx, query.From.ID, text, 0)
		}
		if err != nil {
			a.log.WithContext(ctx).Errorln(err)
		}
	}

	if !a.beginChange() {
		a.answerCallback(ctx, query.ID, render.UpdateBusy)
		return
	}
	defer a.updating.Store(false)

	offer, ok := a.takeUpdateOffer(strings.TrimPrefix(query.Data, updateCallbackPrefix))
	if !ok {
		a.answerCallback(ctx, query.ID, render.UpdateExpired)
		if msg != nil {
			if _, err := a.tg.EditMessageReplyMarkup(ctx, &tgb.EditMessageReplyMarkupParams{
				ChatID:      msg.Chat.ID,
				MessageID:   msg.ID,
				ReplyMarkup: emptyKeyboard(),
			}); err != nil {
				a.log.WithContext(ctx).Errorln(err)
			}
		}
		return
	}
	a.answerCallback(ctx, query.ID, "")
	if offer.bot != nil {
		report(render.UpdatingBot)
		if err := a.installBotUpdate(ctx, offer.bot, query.From.ID); err != nil {
			report(render.BotUpdateFailed)
		} else {
			report(render.BotRestarting(offer.bot.Version))
		}
		return
	}
	report(render.UpdatingPlugins)

	results := a.applyUpdates(ctx, offer.names)
	var updated, failed []string
	for _, r := range results {
		if r.err != nil {
			reason := "请查看日志后重试"
			if errors.Is(r.err, plugin.ErrUpToDate) {
				reason = "已是最新版本"
			}
			failed = append(failed, render.PluginUpdateFailedLine(a.pluginDisplayName(r.name), r.name, reason))
			continue
		}
		updated = append(updated, render.PluginUpdateLine(r.update.DisplayName, r.update.Name,
			render.PluginVersion(r.update.Current.Version, r.update.Current.BuildTime),
			render.PluginVersion(r.update.Latest.Version, r.update.Latest.BuildTime)))
	}
	report(render.PluginUpdateResult(updated, failed))
	if len(updated) > 0 {
		a.requestReload()
	}
}

// updateResult 是单个插件的更新结果，err 为 nil 表示新文件已就位。
type updateResult struct {
	name   string
	update plugin.Update
	err    error
}

// applyUpdates 逐个下载并替换插件文件，新版本在重载后生效。调用方须持有 a.updating。
func (a *App) applyUpdates(ctx context.Context, names []string) []updateResult {
	applyCtx, cancel := context.WithTimeout(ctx, updateApplyTimeout)
	defer cancel()
	results := make([]updateResult, 0, len(names))
	for _, name := range names {
		u, err := a.plugins.ApplyUpdate(applyCtx, name)
		switch {
		case err == nil:
			a.log.WithContext(ctx).Infof("插件 %s 已更新到 %s（%s）", name, u.Latest.Version, u.Latest.BuildTime)
		case !errors.Is(err, plugin.ErrUpToDate):
			a.log.WithContext(ctx).Errorf("更新插件 %s 失败: %v", name, err)
		}
		results = append(results, updateResult{name: name, update: u, err: err})
	}
	return results
}

// notifyRollbacks 告知管理员本次启动中因新版本加载失败而回滚的插件。
func (a *App) notifyRollbacks(ctx context.Context) {
	for _, rb := range a.plugins.Rollbacks() {
		text := render.PluginRolledBack(a.pluginDisplayName(rb.Name), rb.Name,
			render.PluginVersion(rb.Version, rb.BuildTime), rb.Err.Error())
		for _, adminID := range a.cfg.Bot.Admin {
			if _, err := a.sendMessage(ctx, adminID, text, 0); err != nil {
				a.log.WithContext(ctx).Warnf("向管理员 %d 发送插件回滚通知失败: %v", adminID, err)
			}
		}
	}
}

func (a *App) pluginDisplayName(name string) string {
	for _, info := range a.plugins.Info() {
		if info.Name == name {
			return info.DisplayName
		}
	}
	return name
}

func newUpdateToken() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}
