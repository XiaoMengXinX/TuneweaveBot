package bot

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	tgb "github.com/go-telegram/bot"
	"github.com/go-telegram/bot/models"

	"github.com/XiaoMengXinX/TuneweaveBot/internal/provider"
	"github.com/XiaoMengXinX/TuneweaveBot/internal/render"
	"github.com/XiaoMengXinX/TuneweaveBot/internal/store"
)

func (a *App) handleRecognize(ctx context.Context, tg *tgb.Bot, update *models.Update) {
	m := update.Message
	if m.ReplyToMessage == nil {
		if _, err := a.reply(ctx, m, render.ReplyVoiceFirst); err != nil {
			a.log.WithContext(ctx).Errorln(err)
		}
		return
	}
	voice := m.ReplyToMessage
	if voice.Voice == nil {
		if _, err := a.reply(ctx, voice, render.ReplyVoiceFirst); err != nil {
			a.log.WithContext(ctx).Errorln(err)
		}
		return
	}

	status, err := a.reply(ctx, voice, render.Recognizing)
	if err != nil {
		a.log.WithContext(ctx).Errorln(err)
		return
	}
	setStatus := func(text string) {
		if err := a.editMessage(ctx, voice.Chat.ID, status.ID, text, nil); err != nil {
			a.log.WithContext(ctx).Errorln(err)
		}
	}

	ref, failure := a.recognizeVoice(ctx, voice.Voice)
	if ref == nil {
		setStatus(failure)
		return
	}

	keyboard := linkKeyboard(a.providerDisplay(ref.Provider), a.refLink(*ref))
	showResult := func(text string) {
		if err := a.editMessage(ctx, voice.Chat.ID, status.ID, text, keyboard); err != nil {
			a.log.WithContext(ctx).Errorln(err)
		}
	}
	shown := false
	// 歌曲回复到语音消息，点歌记录归属发送命令的人
	target := musicTarget{origin: messageOrigin(m, sourceCommand), chatID: voice.Chat.ID, replyTo: voice.ID}
	if err := a.processMusic(ctx, *ref, target, func(info store.SongInfo) {
		showResult(render.RecognizeResult(info.SongName, info.SongArtists, info.SongAlbum))
		shown = true
	}); err != nil {
		a.logMusicError(ctx, err)
	}
	if !shown {
		showResult(render.RecognizeSuccess)
	}
}

// 语音读取和识曲共用下载额度，返回后 processMusic 才能再次申请。
func (a *App) recognizeVoice(ctx context.Context, voice *models.Voice) (*provider.Ref, string) {
	if len(a.recognizers) == 0 {
		return nil, render.RecognizeDisabled
	}
	if err := a.musicSem.Acquire(ctx, 1); err != nil {
		return nil, render.RecognizeFailed
	}
	defer a.musicSem.Release(1)

	audio, err := a.readVoice(ctx, voice)
	if err != nil {
		a.log.WithContext(ctx).Errorln(err)
		return nil, render.RecognizeReadFailed
	}
	var lastErr error
	for _, r := range a.recognizers {
		ref, err := r.Recognize(ctx, audio, "audio/ogg")
		if err == nil {
			return ref, ""
		}
		if !errors.Is(err, provider.ErrNoResult) {
			lastErr = err
		}
	}
	if lastErr != nil {
		a.log.WithContext(ctx).Errorln(lastErr)
		return nil, render.RecognizeFailed
	}
	return nil, render.RecognizeNoResult
}

// maxVoiceBytes 限制识曲读取的语音大小，避免超大文件占满内存
const maxVoiceBytes = 20 << 20

var errVoiceTooLarge = fmt.Errorf("语音文件过大（超过 %d 字节）", maxVoiceBytes)

func (a *App) readVoice(ctx context.Context, voice *models.Voice) ([]byte, error) {
	if voice.FileSize > maxVoiceBytes {
		return nil, errVoiceTooLarge
	}
	file, err := a.tg.GetFile(ctx, &tgb.GetFileParams{FileID: voice.FileID})
	if err != nil {
		return nil, a.voiceError(err)
	}
	source, cleanup, err := a.openVoice(ctx, file)
	if err != nil {
		return nil, err
	}
	defer cleanup()
	data, err := io.ReadAll(io.LimitReader(source, maxVoiceBytes+1))
	if err != nil {
		return nil, a.voiceError(err)
	}
	if len(data) > maxVoiceBytes {
		return nil, errVoiceTooLarge
	}
	return data, nil
}

func (a *App) openVoice(ctx context.Context, file *models.File) (io.Reader, func(), error) {
	if file.FileSize > maxVoiceBytes {
		return nil, nil, errVoiceTooLarge
	}
	if a.cfg.Bot.LocalMode {
		if !filepath.IsAbs(file.FilePath) {
			return nil, nil, fmt.Errorf("本地模式需要 Bot API 返回绝对文件路径，请确认服务已启用 --local")
		}
		localFile, err := os.Open(file.FilePath)
		if err != nil {
			return nil, nil, fmt.Errorf("读取 Bot API 本地文件失败，请检查共享目录和读取权限: %w", a.voiceError(err))
		}
		info, err := localFile.Stat()
		if err != nil {
			_ = localFile.Close()
			return nil, nil, a.voiceError(err)
		}
		if !info.Mode().IsRegular() {
			_ = localFile.Close()
			return nil, nil, fmt.Errorf("Bot API 本地路径不是普通文件")
		}
		if info.Size() > maxVoiceBytes {
			_ = localFile.Close()
			return nil, nil, errVoiceTooLarge
		}
		return localFile, func() { _ = localFile.Close() }, nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, a.tg.FileDownloadLink(file), nil)
	if err != nil {
		return nil, nil, a.voiceError(err)
	}
	resp, err := a.http.Do(req)
	if err != nil {
		return nil, nil, a.voiceError(err)
	}
	if resp.StatusCode != http.StatusOK {
		_ = resp.Body.Close()
		return nil, nil, fmt.Errorf("下载语音失败: HTTP %d", resp.StatusCode)
	}
	if resp.ContentLength > maxVoiceBytes {
		_ = resp.Body.Close()
		return nil, nil, errVoiceTooLarge
	}
	return resp.Body, func() { _ = resp.Body.Close() }, nil
}

func (a *App) voiceError(err error) error {
	// 本地 Bot API 可能把 token 用作目录名。
	if pathErr, ok := errors.AsType[*os.PathError](err); ok {
		return fmt.Errorf("%s: %w", pathErr.Op, pathErr.Err)
	}
	token := a.tg.Token()
	err = redactToken(err, token)
	// Bot API 返回的错误正文也可能包含下载地址。
	if strings.Contains(err.Error(), token) {
		return errors.New(strings.ReplaceAll(err.Error(), token, "***"))
	}
	return err
}
