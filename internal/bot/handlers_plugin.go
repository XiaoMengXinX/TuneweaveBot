package bot

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"

	tgb "github.com/go-telegram/bot"
	"github.com/go-telegram/bot/models"

	"github.com/XiaoMengXinX/TuneweaveBot/internal/config"
	"github.com/XiaoMengXinX/TuneweaveBot/internal/logging"
	"github.com/XiaoMengXinX/TuneweaveBot/internal/plugin"
	"github.com/XiaoMengXinX/TuneweaveBot/internal/render"
)

const pluginCallbackPrefix = "plugin "

func (a *App) pluginStatuses() []render.PluginStatus {
	infos := a.plugins.Installed()
	items := make([]render.PluginStatus, len(infos))
	for i, info := range infos {
		items[i] = render.PluginStatus{
			Name: info.Name, DisplayName: info.DisplayName, Version: info.Version,
			Build: plugin.BuildLabel(info.Commit, info.BuildTime), Capabilities: info.Capabilities,
			Instances: info.Instances, MemoryBytes: info.MemoryBytes, Default: info.Default,
			Enabled: info.Enabled, Updatable: info.Updatable, Path: info.Path,
		}
		if info.Enabled {
			items[i].Auth = a.auth.State(info.Name)
			settings := a.pluginSettings(a.pluginSection(info.Name))
			items[i].AuthCheck = !settings.SkipAuthCheck
			items[i].AuthNotify = settings.AuthNotifyEnabled()
		}
	}
	return items
}

func (a *App) handlePlugin(ctx context.Context, tg *tgb.Bot, update *models.Update) {
	if a.plugins == nil {
		return
	}
	m := update.Message
	items := a.pluginStatuses()
	action, index := "list", 0
	if name := strings.TrimSpace(commandArguments(m)); name != "" {
		action = "manifest"
		if op, arg, ok := strings.Cut(name, " "); ok && (op == "enable" || op == "disable") {
			action, name = "ask-"+op, strings.TrimSpace(arg)
		}
		if action != "ask-enable" {
			if p, ok := a.providers.Lookup(name); ok {
				name = p.Name()
			}
		}
		index = slices.IndexFunc(items, func(p render.PluginStatus) bool {
			return p.Name == name && (action == "manifest" || p.Enabled == (action == "ask-disable"))
		})
		if index < 0 {
			if _, err := a.reply(ctx, m, render.PluginNotFound(name)); err != nil {
				a.log.WithContext(ctx).Errorln(err)
			}
			return
		}
	}
	text, keyboard := a.pluginPage(items, action, index)
	if _, err := tg.SendMessage(ctx, &tgb.SendMessageParams{
		ChatID: m.Chat.ID, Text: text, ParseMode: models.ParseModeHTML, ReplyMarkup: keyboard,
		ReplyParameters: &models.ReplyParameters{MessageID: m.ID, AllowSendingWithoutReply: true},
	}); err != nil {
		a.log.WithContext(ctx).Errorln(err)
	}
}

// 用加载代次和序号定位插件，避免长文件名超过 callback_data 的 64 字节限制。
func (a *App) pluginPage(items []render.PluginStatus, action string, index int) (string, models.InlineKeyboardMarkup) {
	button := func(label, op string, i int) models.InlineKeyboardButton {
		return models.InlineKeyboardButton{Text: label, CallbackData: fmt.Sprintf("%s%d %s %d", pluginCallbackPrefix, a.generation, op, i)}
	}
	var rows [][]models.InlineKeyboardButton
	if action == "list" {
		for i, p := range items {
			row := []models.InlineKeyboardButton{button(p.DisplayName, "detail", i)}
			if p.Enabled {
				row = append(row, button("停用", "ask-disable", i))
			} else {
				row = append(row, button("启用", "ask-enable", i))
			}
			rows = append(rows, row)
		}
		rows = append(rows, []models.InlineKeyboardButton{button("刷新", "list", 0)})
		return render.PluginStatusList(items), models.InlineKeyboardMarkup{InlineKeyboard: rows}
	}

	p := items[index]
	text := render.PluginDetails(p)
	back := button("返回列表", "list", 0)
	switch action {
	case "ask-enable", "ask-disable":
		op := strings.TrimPrefix(action, "ask-")
		label := "停用"
		if op == "enable" {
			label = "启用"
		}
		if (op == "enable") != p.Enabled {
			text = fmt.Sprintf("确认%s <b>%s</b>？\n当前任务完成后，Bot会重载配置和插件。", label, render.Escape(p.Name))
			if op == "disable" && p.Default {
				text += "\n它是当前默认音源，停用后改用其他已启用的音源；没有其他音源时无法点歌和搜索。"
			}
			rows = append(rows, []models.InlineKeyboardButton{button("确认"+label, op, index), button("取消", "list", 0)})
			return text, models.InlineKeyboardMarkup{InlineKeyboard: rows}
		}
		text = fmt.Sprintf("<b>%s</b> 已%s。", render.Escape(p.DisplayName), label)
	case "manifest":
		if manifest, ok := a.plugins.ManifestJSON(p.Name); ok {
			text = render.PluginManifest(p.DisplayName, p.Name, manifest)
			rows = append(rows, []models.InlineKeyboardButton{button("查看详情", "detail", index)})
		}
	case "detail":
		if p.Auth != "none" {
			toggle := func(label, key string, enabled bool) models.InlineKeyboardButton {
				state := "关"
				if enabled {
					state = "开"
				}
				return button(label+"："+state, key+"="+strconv.FormatBool(!enabled), index)
			}
			rows = append(rows, []models.InlineKeyboardButton{
				toggle("登录检测", "auth_check", p.AuthCheck),
				toggle("掉登录提醒", "auth_notify", p.AuthNotify),
			})
		}
		if p.Enabled {
			rows = append(rows, []models.InlineKeyboardButton{button("查看 manifest", "manifest", index)})
		}
	}
	rows = append(rows, []models.InlineKeyboardButton{back})
	return text, models.InlineKeyboardMarkup{InlineKeyboard: rows}
}

func (a *App) handleCallbackPlugin(ctx context.Context, tg *tgb.Bot, update *models.Update) {
	q := update.CallbackQuery
	msg := q.Message.Message
	args := strings.Fields(strings.TrimPrefix(q.Data, pluginCallbackPrefix))
	if msg == nil || len(args) != 3 || args[0] != strconv.FormatUint(a.generation, 10) {
		a.answerCallback(ctx, q.ID, "请重新发送 /plugin 查看当前插件")
		return
	}
	items := a.pluginStatuses()
	index, err := strconv.Atoi(args[2])
	if err != nil || index < 0 || index >= len(items) {
		a.answerCallback(ctx, q.ID, "插件不存在")
		return
	}
	action := args[1]
	a.answerCallback(ctx, q.ID, "")
	var text string
	keyboard := emptyKeyboard()
	switch action {
	case "list", "detail", "manifest", "ask-enable", "ask-disable":
		text, keyboard = a.pluginPage(items, action, index)
	case "auth_check=true", "auth_check=false", "auth_notify=true", "auth_notify=false":
		key, value, _ := strings.Cut(action, "=")
		if err := a.setPluginAuth(ctx, items[index].Name, key, value == "true", q.From.ID); err != nil {
			a.log.WithContext(ctx).WithError(err).Warn("保存登录设置失败")
			text = "保存登录设置失败，请检查配置或稍后重试。"
		} else {
			text, keyboard = a.pluginPage(a.pluginStatuses(), "detail", index)
		}
	case "enable", "disable":
		name := items[index].Name
		if err := a.setPluginEnabled(ctx, name, action == "enable", q.From.ID); err != nil {
			a.log.WithContext(ctx).WithError(err).Warn("更改插件状态失败")
			text = "插件设置失败，请检查配置或稍后重试。发送 /plugin 重新查看。"
		} else {
			text = fmt.Sprintf("已保存 <code>%s</code> 的设置，当前任务完成后重载。", render.Escape(name))
		}
	default:
		return
	}
	if err := a.editMessage(ctx, msg.Chat.ID, msg.ID, text, keyboard); err != nil {
		a.log.WithContext(ctx).Errorln(err)
	}
}

func (a *App) beginChange() bool {
	if !a.updating.CompareAndSwap(false, true) {
		return false
	}
	if a.pollCtx.Err() != nil {
		a.updating.Store(false)
		return false
	}
	return true
}

func (a *App) setPluginEnabled(ctx context.Context, name string, enabled bool, userID int64) error {
	return a.pluginChange(func() error {
		section := name
		if enabled {
			if err := a.plugins.CheckEnable(ctx, name); err != nil {
				return err
			}
		} else {
			if err := a.plugins.CheckDisable(name); err != nil {
				return err
			}
			section, _ = a.plugins.ConfigSection(name)
		}
		if err := config.SetPluginBool(a.cfgPath, section, "enabled", enabled); err != nil {
			return err
		}
		a.log.WithContext(ctx).Printf("管理员 %d 设置插件 %s enabled = %t", userID, name, enabled)
		return nil
	})
}

// 登录开关只影响宿主，保存后即时生效，不中断当前登录或下载。
func (a *App) setPluginAuth(ctx context.Context, name, key string, enabled bool, userID int64) error {
	if key != "auth_check" && key != "auth_notify" {
		return badRequest(msgBadRequest)
	}
	if _, ok := a.auth.Get(name); !ok {
		return badRequest(msgLoginUnsupported)
	}
	if !a.beginChange() {
		return conflict(msgUpdateBusy)
	}
	defer a.updating.Store(false)
	section := a.pluginSection(name)
	if err := config.SetPluginBool(a.cfgPath, section, key, enabled); err != nil {
		return err
	}
	a.warnMu.Lock()
	w := a.loginWatch(name)
	settings := a.cfg.Plugins.Settings[section]
	recheck := false
	if key == "auth_check" {
		recheck = enabled && settings.SkipAuthCheck
		settings.SkipAuthCheck = !enabled
		w.version++
	} else {
		settings.AuthNotify = &enabled
	}
	a.cfg.Plugins.Settings[section] = settings
	notice := a.updateLoginNotice(name, w)
	a.warnMu.Unlock()
	a.log.WithContext(ctx).Printf("管理员 %d 设置插件 %s %s = %t", userID, name, key, enabled)
	if notice != nil {
		go notice()
	}
	if recheck {
		a.goInflight(ctx, func(ctx context.Context) { a.checkCredential(logging.InheritRequest(a.pollCtx, ctx), name) })
	}
	return nil
}
