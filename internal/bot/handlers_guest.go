package bot

import (
	"context"
	"errors"

	tgb "github.com/go-telegram/bot"
	"github.com/go-telegram/bot/models"

	"github.com/XiaoMengXinX/TuneweaveBot/internal/provider"
	"github.com/XiaoMengXinX/TuneweaveBot/internal/render"
	"github.com/XiaoMengXinX/TuneweaveBot/internal/store"
	"github.com/XiaoMengXinX/TuneweaveBot/internal/textx"
)

func (a *App) handleGuest(ctx context.Context, tg *tgb.Bot, update *models.Update) {
	m := update.GuestMessage
	if m == nil || m.GuestQueryID == "" {
		return
	}
	// 通过 inline 发送的消息也会触发访客模式
	if m.ViaBot != nil && m.ViaBot.ID == a.me.ID {
		return
	}

	var result models.InlineQueryResult
	var song store.SongInfo
	if reply := m.ReplyToMessage; reply != nil && reply.Voice != nil {
		result = a.guestRecognize(ctx, reply.Voice)
	} else {
		result, song = a.guestMusic(ctx, m)
	}
	if _, err := tg.AnswerGuestQuery(ctx, &tgb.AnswerGuestQueryParams{
		GuestQueryID: m.GuestQueryID,
		Result:       result,
	}); err != nil {
		a.log.WithContext(ctx).Errorln(err)
	} else if song.FileID != "" {
		a.recordRequest(ctx, messageOrigin(m, sourceGuest), song)
	}
}

// guestMusic 访客模式无法上传文件，未缓存的歌曲须先上传到缓存群
func (a *App) guestMusic(ctx context.Context, m *models.Message) (models.InlineQueryResult, store.SongInfo) {
	ref, ok := a.guestRef(ctx, m)
	if !ok {
		return guestArticle("使用帮助", render.GuestUsage, nil), store.SongInfo{}
	}
	// 缓存键是规范歌曲，节目等子资源先归一
	canonical := *ref
	if ref.Sub != "" {
		resolved, err := a.providers.Canonicalize(ctx, *ref)
		if err != nil {
			a.log.WithContext(ctx).Errorln(err)
			return guestArticle(a.providerDisplay(ref.Provider), render.FetchInfoFailed, nil), store.SongInfo{}
		}
		canonical = resolved
	}

	// 没有 file_id 的记录只有元数据，同样需要下载
	songInfo, _ := a.store.WithContext(ctx).GetByRef(canonical.Provider, canonical.ID)
	if chatID := a.cacheChat.Load(); songInfo.FileID == "" && chatID != 0 && a.canFetch(canonical.Provider) {
		var err error
		// display 也用规范歌曲，让发送的按钮与缓存链接一致（均指向规范歌曲）
		songInfo, _, err = a.ensureMusic(ctx, canonical, canonical, musicDelivery{
			origin: messageOrigin(m, sourceGuest),
			chatID: chatID,
			status: func(context.Context, string) error { return nil },
		})
		if err != nil {
			a.logMusicError(ctx, err)
		}
	}
	if songInfo.FileID != "" {
		return a.cachedMusicResult("music", songInfo, nil), songInfo
	}

	text := render.GuestNoCache
	if songInfo.SongName != "" {
		text = render.GuestMusicResult(songInfo.SongName, songInfo.SongArtists, songInfo.SongAlbum)
	} else {
		// 只取展示元数据，避免为未缓存歌曲解析下载地址
		summary, err := a.providers.Metadata(ctx, canonical)
		if err != nil {
			a.log.WithContext(ctx).Errorln(err)
		} else if summary != nil {
			text = render.GuestMusicResult(summary.Title, textx.JoinNames(summary.Artists), summary.Album)
		}
	}
	name := a.providerDisplay(canonical.Provider)
	return guestArticle(name, text, a.guestKeyboard(name, a.refLink(canonical), a.encodeRef(canonical))), store.SongInfo{}
}

func (a *App) guestRef(ctx context.Context, m *models.Message) (*provider.Ref, bool) {
	if ref, ok := a.messageRef(ctx, m); ok {
		return ref, true
	}
	if m.ReplyToMessage != nil {
		return a.messageRef(ctx, m.ReplyToMessage)
	}
	return nil, false
}

func (a *App) guestRecognize(ctx context.Context, voice *models.Voice) models.InlineQueryResult {
	ref, failure := a.recognizeVoice(ctx, voice)
	if ref == nil {
		return guestArticle("音乐识别", failure, nil)
	}

	text := render.RecognizeSuccess
	if info, ok := a.store.WithContext(ctx).GetByRef(ref.Provider, ref.ID); ok {
		text = render.RecognizeResult(info.SongName, info.SongArtists, info.SongAlbum)
	} else if summary, err := a.providers.Metadata(ctx, *ref); err != nil {
		// 空结果不算错误，保持识别成功文案
		if !errors.Is(err, provider.ErrNotFound) {
			a.log.WithContext(ctx).Errorln(err)
		}
	} else if summary != nil {
		text = render.RecognizeResult(summary.Title, textx.JoinNames(summary.Artists), summary.Album)
	}
	name := a.providerDisplay(ref.Provider)
	return guestArticle(name, text, a.guestKeyboard(name, a.refLink(*ref), a.encodeRef(*ref)))
}

func guestArticle(title, text string, markup models.ReplyMarkup) *models.InlineQueryResultArticle {
	disabled := true
	return &models.InlineQueryResultArticle{
		ID:    "guest",
		Title: title,
		InputMessageContent: &models.InputTextMessageContent{
			MessageText:        text,
			ParseMode:          models.ParseModeHTML,
			LinkPreviewOptions: &models.LinkPreviewOptions{IsDisabled: &disabled},
		},
		ReplyMarkup: markup,
	}
}
