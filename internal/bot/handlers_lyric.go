package bot

import (
	"context"
	"strings"

	tgb "github.com/go-telegram/bot"
	"github.com/go-telegram/bot/models"

	"github.com/XiaoMengXinX/TuneweaveBot/internal/provider"
	"github.com/XiaoMengXinX/TuneweaveBot/internal/render"
	"github.com/XiaoMengXinX/TuneweaveBot/internal/textx"
)

func (a *App) handleLyric(ctx context.Context, tg *tgb.Bot, update *models.Update) {
	m := update.Message
	source := m
	args := commandArguments(m)
	if args == "" {
		if m.ReplyToMessage == nil {
			if _, err := a.reply(ctx, m, render.InputContent); err != nil {
				a.log.WithContext(ctx).Errorln(err)
			}
			return
		}
		source = m.ReplyToMessage
	}

	msgResult, err := a.reply(ctx, source, render.FetchingLyric)
	if err != nil {
		a.log.WithContext(ctx).Errorln(err)
		return
	}
	sendFailed := func() {
		if err := a.editMessage(ctx, msgResult.Chat.ID, msgResult.ID, render.GetLrcFailed, nil); err != nil {
			a.log.WithContext(ctx).Errorln(err)
		}
	}

	providerName, query := a.parseProviderArgs(args)
	var ref *provider.Ref
	if source != m {
		// 回复消息取歌词：只认链接，找不到就提示，不拿空关键词去搜索
		if matched, ok := a.messageRef(ctx, source); ok {
			ref = matched
		} else {
			if err := a.editMessage(ctx, msgResult.Chat.ID, msgResult.ID, render.NoResults, nil); err != nil {
				a.log.WithContext(ctx).Errorln(err)
			}
			return
		}
	} else if providerName != "" {
		if matched, ok := a.providers.MatchProvider(ctx, providerName, query); ok {
			ref = matched
		}
	} else if matched, _, ok := a.providers.Match(ctx, query); ok {
		ref = matched
	}
	if ref == nil {
		items, err := a.searchTracks(ctx, providerName, query)
		if len(items) == 0 {
			text := a.searchFeedback(ctx, providerName, err)
			if err := a.editMessage(ctx, msgResult.Chat.ID, msgResult.ID, text, nil); err != nil {
				a.log.WithContext(ctx).Errorln(err)
			}
			return
		}
		ref = &items[0].Ref
	}
	if ref.Sub == "program" {
		if err := a.editMessage(ctx, msgResult.Chat.ID, msgResult.ID, render.LrcNoProgram, nil); err != nil {
			a.log.WithContext(ctx).Errorln(err)
		}
		return
	}

	lyric, err := a.providers.Lyrics(ctx, *ref)
	if err != nil {
		a.log.WithContext(ctx).Errorln(err)
		sendFailed()
		return
	}
	if lyric.LRC == "" {
		sendFailed()
		return
	}

	// 歌词直接从内存上传
	fileName := songFileName(textx.JoinNames(lyric.Artists), lyric.Title, "lrc")
	params := &tgb.SendDocumentParams{
		ChatID:          source.Chat.ID,
		Document:        &models.InputFileUpload{Filename: fileName, Data: strings.NewReader(lyric.LRC)},
		ReplyParameters: &models.ReplyParameters{MessageID: source.ID, AllowSendingWithoutReply: true},
	}
	if text := textx.LrcText(lyric.LRC); text != "" {
		params.Caption = render.LyricCaption(text)
		params.ParseMode = models.ParseModeHTML
	}
	if _, err := a.tg.SendDocument(ctx, params); err != nil {
		a.log.WithContext(ctx).Errorln(err)
		sendFailed()
		return
	}
	if err := a.deleteMessage(ctx, msgResult.Chat.ID, msgResult.ID); err != nil {
		a.log.WithContext(ctx).Errorln(err)
	}
}
