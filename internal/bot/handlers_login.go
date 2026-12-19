package bot

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"image"
	"image/png"
	"math"
	"slices"
	"strings"
	"time"

	tgb "github.com/go-telegram/bot"
	"github.com/go-telegram/bot/models"
	"github.com/skip2/go-qrcode"
	"golang.org/x/image/draw"

	"github.com/XiaoMengXinX/TuneweaveBot/internal/provider"
	"github.com/XiaoMengXinX/TuneweaveBot/internal/render"
)

var errLoginCancelled = errors.New("login cancelled")

const qrPNGPrefix = "data:image/png;base64,"

func loginQRValidity(challenge *provider.AuthChallenge) time.Duration {
	if challenge.ExpiresIn > 0 {
		return time.Duration(challenge.ExpiresIn) * time.Second
	}
	return 3 * time.Minute
}

func loginPNG(content string) ([]byte, error) {
	const size = 512
	raw, ok := strings.CutPrefix(content, qrPNGPrefix)
	if !ok {
		return qrcode.Encode(content, qrcode.High, size)
	}
	data, err := base64.StdEncoding.DecodeString(raw)
	if err != nil {
		return nil, err
	}
	cfg, err := png.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	side := max(cfg.Width, cfg.Height)
	if side >= size {
		return data, nil
	}
	// 平台签发的小图在 Telegram 中会被加上模糊背景。按最近邻放大，保留码点边界。
	src, err := png.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	dst := image.NewRGBA(image.Rect(0, 0, size, size))
	draw.Draw(dst, dst.Bounds(), image.White, image.Point{}, draw.Src)
	w, h := cfg.Width*size/side, cfg.Height*size/side
	x, y := (size-w)/2, (size-h)/2
	draw.NearestNeighbor.Scale(dst, image.Rect(x, y, x+w, y+h), src, src.Bounds(), draw.Over, nil)
	var buf bytes.Buffer
	if err := png.Encode(&buf, dst); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// tokenLoginBudget 是 token 登录等待用户回复的超时
const tokenLoginBudget = 3 * time.Minute

const loginCallbackPrefix = "login "

func (a *App) handleLogin(ctx context.Context, tg *tgb.Bot, update *models.Update) {
	m := update.Message
	if m.Chat.Type != models.ChatTypePrivate {
		if _, err := a.reply(ctx, m, render.LoginPrivate); err != nil {
			a.log.Errorln(err)
		}
		return
	}
	name, mode := parseLoginArgs(commandArguments(m))
	if name != "" {
		if p, ok := a.providers.Lookup(name); ok {
			name = p.Name()
		}
		a.startLogin(ctx, m, name, mode, "")
		return
	}

	names := a.auth.Names()
	if len(names) == 0 {
		if _, err := a.reply(ctx, m, render.LoginUnavailable); err != nil {
			a.log.Errorln(err)
		}
		return
	}
	var rows [][]models.InlineKeyboardButton
	for pair := range slices.Chunk(names, 2) {
		var row []models.InlineKeyboardButton
		for _, name := range pair {
			data := strings.TrimSpace(loginCallbackPrefix + name + " " + mode)
			row = append(row, models.InlineKeyboardButton{Text: a.providerDisplay(name), CallbackData: data})
		}
		rows = append(rows, row)
	}
	rows = append(rows, []models.InlineKeyboardButton{{Text: render.CancelLogin, CallbackData: loginCallbackPrefix + "-"}})
	if _, err := tg.SendMessage(ctx, &tgb.SendMessageParams{
		ChatID: m.Chat.ID, Text: render.LoginChoose,
		ReplyParameters: &models.ReplyParameters{MessageID: m.ID, AllowSendingWithoutReply: true},
		ReplyMarkup:     models.InlineKeyboardMarkup{InlineKeyboard: rows},
	}); err != nil {
		a.log.Errorln(err)
	}
}

func (a *App) handleCallbackLogin(ctx context.Context, tg *tgb.Bot, update *models.Update) {
	q := update.CallbackQuery
	m := q.Message.Message
	if m == nil || m.Chat.Type != models.ChatTypePrivate {
		a.answerCallback(ctx, q.ID, render.LoginPrivate)
		return
	}
	name, mode, _ := strings.Cut(strings.TrimPrefix(q.Data, loginCallbackPrefix), " ")
	if name == "-" {
		a.answerCallback(ctx, q.ID, "")
		if err := a.editMessage(ctx, m.Chat.ID, m.ID, render.LoginCancelled, emptyKeyboard()); err != nil {
			a.log.Errorln(err)
		}
		return
	}
	if mode != "" && mode != "token" {
		a.answerCallback(ctx, q.ID, render.LoginUnsupported)
		return
	}
	a.startLogin(ctx, m, name, mode, q.ID)
}

func (a *App) startLogin(ctx context.Context, m *models.Message, name, mode, queryID string) {
	reject := func(text string) {
		if queryID != "" {
			a.answerCallback(ctx, queryID, text)
		} else if _, err := a.reply(ctx, m, text); err != nil {
			a.log.Errorln(err)
		}
	}
	auth, ok := a.auth.Get(name)
	if !ok {
		reject(render.LoginUnsupported)
		return
	}
	if !a.loginMu.TryLock() {
		reject(render.LoginBusy)
		return
	}
	defer a.loginMu.Unlock()
	if queryID != "" {
		a.answerCallback(ctx, queryID, "")
		if err := a.editMessage(ctx, m.Chat.ID, m.ID, render.LoginSelected(a.providerDisplay(name)), emptyKeyboard()); err != nil {
			a.log.Errorln(err)
			return
		}
	}

	challenge, err := auth.Begin(a.pollCtx, mode)
	if err != nil {
		a.log.Errorln(err)
		if _, err := a.reply(ctx, m, render.LoginKeyFailed); err != nil {
			a.log.Errorln(err)
		}
		return
	}

	sessCtx, cancelSession := context.WithCancelCause(a.pollCtx)
	defer cancelSession(nil)
	a.setLoginCancel(cancelSession)
	defer a.setLoginCancel(nil)

	switch challenge.Type {
	case "token":
		a.runTokenLogin(sessCtx, auth, m, challenge)
	default:
		a.runQRLogin(sessCtx, auth, m, challenge)
	}
}

// parseLoginArgs 解析 /login 参数：provider 名与可选的登录方式（token）。
func parseLoginArgs(args string) (providerName, mode string) {
	fields := strings.Fields(args)
	for _, f := range fields {
		if f == "token" {
			mode = "token"
			continue
		}
		if providerName == "" {
			providerName = f
		}
	}
	return providerName, mode
}

// runQRLogin 发送二维码并轮询登录结果。
func (a *App) runQRLogin(ctx context.Context, auth provider.Authenticator, m *models.Message, challenge *provider.AuthChallenge) {
	png, err := loginPNG(challenge.Content)
	if err != nil {
		a.log.Errorln(err)
		if _, err := a.reply(ctx, m, render.LoginKeyFailed); err != nil {
			a.log.Errorln(err)
		}
		return
	}
	display := a.providerDisplay(auth.Name())
	validity := loginQRValidity(challenge)
	expiresAt := time.Now().Add(validity)
	keyboard := cancelLoginKeyboard()
	if challenge.Type == "link" {
		keyboard.InlineKeyboard = append([][]models.InlineKeyboardButton{{{Text: "打开授权页面", URL: challenge.Content}}}, keyboard.InlineKeyboard...)
	}
	photo, err := a.tg.SendPhoto(ctx, &tgb.SendPhotoParams{
		ChatID:          m.Chat.ID,
		Photo:           &models.InputFileUpload{Filename: "login-qr.png", Data: bytes.NewReader(png)},
		Caption:         render.LoginQRCaption(display, int(validity/time.Second)),
		ParseMode:       models.ParseModeHTML,
		ReplyParameters: &models.ReplyParameters{MessageID: m.ID},
		ReplyMarkup:     keyboard,
	})
	if err != nil {
		a.log.Errorln(err)
		return
	}
	a.addLoginSurface(m.Chat.ID, photo.ID)

	editCaption := func(text string, markup models.ReplyMarkup) error {
		// 终态提示即便会话已被取消/过期也要送达，用剥离取消信号的 ctx
		editCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		_, err := a.tg.EditMessageCaption(editCtx, &tgb.EditMessageCaptionParams{
			ChatID:      m.Chat.ID,
			MessageID:   photo.ID,
			Caption:     text,
			ParseMode:   models.ParseModeHTML,
			ReplyMarkup: markup,
		})
		return err
	}
	a.pollQRLogin(ctx, auth, challenge.Key, expiresAt, func(ev loginEvent) {
		text, markup := ev.text(), emptyKeyboard()
		switch ev.state {
		case loginWaiting:
			text, markup = render.LoginQRCaption(display, ev.remain), keyboard
		case loginScanned:
			markup = cancelLoginKeyboard()
		}
		if err := editCaption(text, markup); err != nil && ev.state == loginScanned {
			a.log.Errorln(err)
		}
	})
}

// runTokenLogin 提示用户回复 token，捕获后提交校验。
func (a *App) runTokenLogin(ctx context.Context, auth provider.Authenticator, m *models.Message, challenge *provider.AuthChallenge) {
	prompt, err := a.tg.SendMessage(ctx, &tgb.SendMessageParams{
		ChatID:          m.Chat.ID,
		Text:            challenge.Content,
		ParseMode:       models.ParseModeHTML,
		ReplyParameters: &models.ReplyParameters{MessageID: m.ID},
		ReplyMarkup:     cancelLoginKeyboard(),
	})
	if err != nil {
		a.log.Errorln(err)
		return
	}
	a.addLoginSurface(m.Chat.ID, prompt.ID)

	token, ok := a.waitToken(ctx, m.Chat.ID, prompt.ID)
	edit := func(text string) {
		// 终态提示即便会话已被取消/过期也要送达，用剥离取消信号的 ctx
		editCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if _, err := a.tg.EditMessageText(editCtx, &tgb.EditMessageTextParams{
			ChatID:      m.Chat.ID,
			MessageID:   prompt.ID,
			Text:        text,
			ParseMode:   models.ParseModeHTML,
			ReplyMarkup: emptyKeyboard(),
		}); err != nil {
			a.log.Errorln(err)
		}
	}
	if !ok {
		edit(loginAbortEvent(ctx).text())
		return
	}

	edit(a.submitToken(ctx, auth, challenge.Key, token).text())
}

// submitToken 提交 token 并在校验通过后应用凭据，返回终态。
func (a *App) submitToken(ctx context.Context, auth provider.Authenticator, key, token string) loginEvent {
	state, err := auth.Submit(ctx, key, token)
	if ctx.Err() != nil {
		return loginAbortEvent(ctx)
	}
	if err != nil {
		a.log.Errorln(err)
		return loginEvent{state: loginCheckFailed}
	}
	if state.State != provider.AuthSuccess {
		return loginEvent{state: loginFailed}
	}
	note, err := a.finishLogin(ctx, auth, state)
	if err != nil {
		return loginEvent{state: loginFailed, note: note}
	}
	return loginEvent{state: loginSuccess, nickname: state.Nickname, note: note}
}

// 登录会话的状态；waiting 与 scanned 之外都是终态。
const (
	loginWaiting     = "waiting"
	loginScanned     = "scanned"
	loginSuccess     = "success"
	loginFailed      = "failed"
	loginExpired     = "expired"
	loginCancelled   = "cancelled"
	loginReloading   = "reloading"
	loginCheckFailed = "check_failed"
)

// loginEvent 是登录会话的进展，由 Telegram 消息或面板各自展示。
type loginEvent struct {
	state    string
	nickname string
	note     string // 配置写回失败等附加说明
	remain   int    // waiting：二维码剩余有效秒数
}

func (e loginEvent) terminal() bool { return e.state != loginWaiting && e.state != loginScanned }

// text 是事件在 Telegram 消息中的文案。
func (e loginEvent) text() string {
	switch e.state {
	case loginScanned:
		return render.LoginScanned(e.nickname)
	case loginSuccess:
		return render.LoginOK(e.nickname) + render.Escape(e.note)
	case loginFailed:
		return render.LoginFailed + render.Escape(e.note)
	case loginExpired:
		return render.LoginExpired
	case loginCancelled:
		return render.LoginCancelled
	case loginReloading:
		return render.LoginReloading
	case loginCheckFailed:
		return render.LoginCheckFailed
	}
	return ""
}

// loginAbortEvent 把会话 ctx 的结束原因映射为终态；非取消、非重载的结束视为过期。
func loginAbortEvent(ctx context.Context) loginEvent {
	switch cause := context.Cause(ctx); {
	case errors.Is(cause, errLoginCancelled):
		return loginEvent{state: loginCancelled}
	case errors.Is(cause, ErrReload):
		return loginEvent{state: loginReloading}
	}
	return loginEvent{state: loginExpired}
}

func cancelLoginKeyboard() models.InlineKeyboardMarkup {
	return models.InlineKeyboardMarkup{
		InlineKeyboard: [][]models.InlineKeyboardButton{{
			{Text: render.CancelLogin, CallbackData: "cancellogin"},
		}},
	}
}

// emptyKeyboard 编辑消息时用于移除 inline 按钮
func emptyKeyboard() models.InlineKeyboardMarkup {
	return models.InlineKeyboardMarkup{InlineKeyboard: [][]models.InlineKeyboardButton{}}
}

// surfaceKey 标识一条带登录按钮的消息。
type surfaceKey struct {
	chatID    int64
	messageID int
}

// loginMu 由会话持有，取消函数须用独立锁保护
func (a *App) setLoginCancel(cancel context.CancelCauseFunc) {
	a.loginCancelMu.Lock()
	defer a.loginCancelMu.Unlock()
	a.loginCancel = cancel
	// 新会话开始/结束时重置已登记的按钮消息
	a.loginSurfaces = map[surfaceKey]bool{}
}

// addLoginSurface 登记一条属于当前会话的登录按钮消息。
func (a *App) addLoginSurface(chatID int64, messageID int) {
	a.loginCancelMu.Lock()
	defer a.loginCancelMu.Unlock()
	if a.loginSurfaces != nil {
		a.loginSurfaces[surfaceKey{chatID, messageID}] = true
	}
}

// cancelLoginSession 仅当点击的消息属于当前会话时才取消，返回是否取消成功。
func (a *App) cancelLoginSession(chatID int64, messageID int) bool {
	a.loginCancelMu.Lock()
	defer a.loginCancelMu.Unlock()
	if a.loginCancel == nil || !a.loginSurfaces[surfaceKey{chatID, messageID}] {
		return false
	}
	a.loginCancel(errLoginCancelled)
	return true
}

func (a *App) handleCallbackCancelLogin(ctx context.Context, tg *tgb.Bot, update *models.Update) {
	query := update.CallbackQuery
	msg := query.Message.Message
	var chatID int64
	var messageID int
	if msg != nil {
		chatID, messageID = msg.Chat.ID, msg.ID
	}
	if !a.cancelLoginSession(chatID, messageID) {
		// 不属于当前会话（旧消息/会话已结束）：只移除按钮，不影响进行中的会话
		if msg != nil {
			// 二维码登录是带 caption 的图片，token 登录是纯文本，需用对应的编辑接口
			var err error
			if len(msg.Photo) > 0 {
				_, err = a.tg.EditMessageCaption(ctx, &tgb.EditMessageCaptionParams{
					ChatID:      msg.Chat.ID,
					MessageID:   msg.ID,
					Caption:     render.LoginSessionOver,
					ParseMode:   models.ParseModeHTML,
					ReplyMarkup: emptyKeyboard(),
				})
			} else {
				_, err = a.tg.EditMessageText(ctx, &tgb.EditMessageTextParams{
					ChatID:      msg.Chat.ID,
					MessageID:   msg.ID,
					Text:        render.LoginSessionOver,
					ParseMode:   models.ParseModeHTML,
					ReplyMarkup: emptyKeyboard(),
				})
			}
			if err != nil {
				a.log.Errorln(err)
			}
		}
		if _, err := a.tg.AnswerCallbackQuery(ctx, &tgb.AnswerCallbackQueryParams{
			CallbackQueryID: query.ID,
			Text:            render.LoginNoSession,
		}); err != nil {
			a.log.Errorln(err)
		}
		return
	}
	if _, err := a.tg.AnswerCallbackQuery(ctx, &tgb.AnswerCallbackQueryParams{
		CallbackQueryID: query.ID,
		Text:            render.LoginCancelled,
	}); err != nil {
		a.log.Errorln(err)
	}
}

// pollQRLogin 轮询扫码结果并通过 report 上报进展，直到会话进入终态。
func (a *App) pollQRLogin(ctx context.Context, auth provider.Authenticator, key string, expiresAt time.Time, report func(loginEvent)) {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	countdown := time.NewTicker(10 * time.Second)
	defer countdown.Stop()
	ctx, cancel := context.WithDeadline(ctx, expiresAt)
	defer cancel()
	var scannedNick string
	var scanned bool
	var failures int
	for {
		select {
		case <-ctx.Done():
			report(loginAbortEvent(ctx))
			return
		case <-countdown.C:
			if !scanned {
				remain := max(0, int(math.Ceil(time.Until(expiresAt).Seconds())))
				report(loginEvent{state: loginWaiting, remain: remain})
			}
		case <-ticker.C:
			state, err := auth.Poll(ctx, key)
			if ctx.Err() != nil {
				report(loginAbortEvent(ctx))
				return
			}
			if err != nil {
				if errors.Is(err, provider.ErrAuthRequired) {
					a.log.Errorln(err)
					report(loginEvent{state: loginFailed})
					return
				}
				failures++
				if failures >= 10 {
					a.log.Errorln(err)
					report(loginEvent{state: loginCheckFailed})
					return
				}
				continue
			}
			failures = 0
			switch state.State {
			case provider.AuthWaiting:
			case provider.AuthScanned:
				if !scanned {
					scanned, scannedNick = true, state.Nickname
					report(loginEvent{state: loginScanned, nickname: state.Nickname})
				}
			case provider.AuthSuccess:
				if state.Nickname == "" {
					state.Nickname = scannedNick
				}
				note, err := a.finishLogin(ctx, auth, state)
				if err != nil {
					report(loginEvent{state: loginFailed, note: note})
					return
				}
				report(loginEvent{state: loginSuccess, nickname: state.Nickname, note: note})
				return
			case provider.AuthExpired:
				report(loginEvent{state: loginExpired})
				return
			}
		}
	}
}
