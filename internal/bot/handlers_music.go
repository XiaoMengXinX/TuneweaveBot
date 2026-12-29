package bot

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	tgb "github.com/go-telegram/bot"
	"github.com/go-telegram/bot/models"

	"github.com/XiaoMengXinX/TuneweaveBot/internal/fetch"
	"github.com/XiaoMengXinX/TuneweaveBot/internal/logging"
	"github.com/XiaoMengXinX/TuneweaveBot/internal/plugin"
	"github.com/XiaoMengXinX/TuneweaveBot/internal/provider"
	"github.com/XiaoMengXinX/TuneweaveBot/internal/render"
	"github.com/XiaoMengXinX/TuneweaveBot/internal/store"
	"github.com/XiaoMengXinX/TuneweaveBot/internal/tagging"
	"github.com/XiaoMengXinX/TuneweaveBot/internal/textx"
)

const cloudUploadLimit = 50 << 20

var errUploadTooLarge = errors.New(render.UploadTooLarge)

func (a *App) handleStart(ctx context.Context, tg *tgb.Bot, update *models.Update) {
	m := update.Message
	if m.Chat.Type != models.ChatTypePrivate {
		return
	}
	ref, ok := a.parseStartParam(commandArguments(m))
	if !ok {
		if !a.cfg.WebApp.Enabled() {
			a.handleHelp(ctx, tg, update)
		} else {
			if _, err := tg.SendMessage(ctx, &tgb.SendMessageParams{
				ChatID:      m.Chat.ID,
				Text:        render.WebAppWelcome,
				ReplyMarkup: webAppKeyboard(a.cfg.WebApp.URL),
			}); err != nil {
				a.log.WithContext(ctx).Errorln(err)
			}
		}
		return
	}
	if err := a.processMusic(ctx, ref, messageTarget(m, sourceStart), nil); err != nil {
		a.logMusicError(ctx, err)
	}
}

// handleMusic 支持 /music [来源] <ID/关键词/链接>，未指定来源时用默认 provider。
func (a *App) handleMusic(ctx context.Context, tg *tgb.Bot, update *models.Update) {
	m := update.Message
	providerName, args := a.parseProviderArgs(commandArguments(m))
	a.handleMusicArgs(ctx, m, providerName, args)
}

// handleProviderMusic 处理插件声明的 provider 命令（如 /netease），只在指定插件上匹配与搜索。
func (a *App) handleProviderMusic(name string) tgb.HandlerFunc {
	return func(ctx context.Context, tg *tgb.Bot, update *models.Update) {
		a.handleMusicArgs(ctx, update.Message, name, commandArguments(update.Message))
	}
}

// handleTemplateMusic 处理插件声明的模板命令（如 /program 2061）。
func (a *App) handleTemplateMusic(name, template string) tgb.HandlerFunc {
	return func(ctx context.Context, tg *tgb.Bot, update *models.Update) {
		m := update.Message
		args := strings.TrimSpace(commandArguments(m))
		if args == "" {
			if _, err := a.reply(ctx, m, render.InputIDorKeyword); err != nil {
				a.log.WithContext(ctx).Errorln(err)
			}
			return
		}
		ref, ok := a.providers.MatchProvider(ctx, name, strings.ReplaceAll(template, "{args}", args))
		if !ok {
			if _, err := a.reply(ctx, m, render.NoResults); err != nil {
				a.log.WithContext(ctx).Errorln(err)
			}
			return
		}
		if err := a.processMusic(ctx, *ref, messageTarget(m, sourceCommand), nil); err != nil {
			a.logMusicError(ctx, err)
		}
	}
}

// handleMusicArgs providerName 为空时使用默认 provider。
func (a *App) handleMusicArgs(ctx context.Context, m *models.Message, providerName, args string) {
	if args == "" {
		if _, err := a.reply(ctx, m, render.InputIDorKeyword); err != nil {
			a.log.WithContext(ctx).Errorln(err)
		}
		return
	}
	var ref *provider.Ref
	if providerName != "" {
		ref, _ = a.providers.MatchProvider(ctx, providerName, args)
	} else if decoded, ok := a.decodeRef(args); ok {
		ref = &decoded
	} else {
		ref, _, _ = a.providers.Match(ctx, args)
	}
	if ref == nil {
		items, err := a.searchTracks(ctx, providerName, args)
		if len(items) == 0 {
			if _, err := a.reply(ctx, m, a.searchFeedback(ctx, providerName, err)); err != nil {
				a.log.WithContext(ctx).Errorln(err)
			}
			return
		}
		ref = &items[0].Ref
	}
	if err := a.processMusic(ctx, *ref, messageTarget(m, sourceCommand), nil); err != nil {
		a.logMusicError(ctx, err)
	}
}

func (a *App) handleDefault(ctx context.Context, tg *tgb.Bot, update *models.Update) {
	m := update.Message
	if m == nil {
		return
	}
	if a.captureToken(ctx, m) {
		return
	}
	ref, ok := matchMessage(ctx, m, a.providers.MatchAutomatic)
	if !ok {
		return
	}
	if err := a.processMusic(ctx, *ref, messageTarget(m, sourceLink), nil); err != nil {
		a.logMusicError(ctx, err)
	}
}

// messageTexts 依次收集正文、说明、文字链接和按钮中的候选串
func messageTexts(m *models.Message) []string {
	links := []string{m.Text, m.Caption}
	for _, entities := range [][]models.MessageEntity{m.Entities, m.CaptionEntities} {
		for _, e := range entities {
			if e.Type == models.MessageEntityTypeTextLink {
				links = append(links, e.URL)
			}
		}
	}
	if m.ReplyMarkup != nil {
		for _, row := range m.ReplyMarkup.InlineKeyboard {
			for _, button := range row {
				if button.URL != "" {
					links = append(links, button.URL)
				}
			}
		}
	}
	return links
}

// messageRef 从消息中解析 provider 引用；普通文本不当作歌曲 ID，避免误触发
func (a *App) messageRef(ctx context.Context, m *models.Message) (*provider.Ref, bool) {
	return matchMessage(ctx, m, a.providers.Match)
}

func matchMessage(ctx context.Context, m *models.Message, match func(context.Context, string) (*provider.Ref, provider.Provider, bool)) (*provider.Ref, bool) {
	for _, text := range messageTexts(m) {
		if !provider.LooksLikeLink(text) {
			continue
		}
		if ref, _, ok := match(ctx, text); ok {
			return ref, true
		}
	}
	return nil, false
}

// 点歌来源，写入点歌记录。
const (
	sourceCommand  = "command"
	sourceCallback = "callback"
	sourceLink     = "link"
	sourceStart    = "start"
	sourceGuest    = "guest"
	sourceWebApp   = "webapp"
)

// requestOrigin 是一次点歌的发起者，用于缓存归属与点歌记录。
type requestOrigin struct {
	userID   int64
	userName string
	chatID   int64
	chatName string
	source   string
}

func messageOrigin(m *models.Message, source string) requestOrigin {
	origin := requestOrigin{chatID: m.Chat.ID, chatName: m.Chat.Title, source: source}
	if m.Chat.Type == models.ChatTypePrivate {
		origin.chatName = m.Chat.Username
	}
	if m.From != nil {
		origin.userID = m.From.ID
		origin.userName = m.From.Username
	}
	return origin
}

// musicTarget 是一次点歌的发起者与投递位置；replyTo 为 0 时不引用消息。
type musicTarget struct {
	origin  requestOrigin
	chatID  int64
	replyTo int
}

// messageTarget 把歌曲回复到触发消息所在的聊天。
func messageTarget(m *models.Message, source string) musicTarget {
	return musicTarget{origin: messageOrigin(m, source), chatID: m.Chat.ID, replyTo: m.ID}
}

// recordRequest 写入一条点歌记录；统计数据缺一行不影响点歌，失败只记日志。
func (a *App) recordRequest(ctx context.Context, origin requestOrigin, songInfo store.SongInfo) {
	if songInfo.ID == 0 {
		return
	}
	if err := a.store.WithContext(context.WithoutCancel(ctx)).RecordRequest(origin.userID, origin.chatID, songInfo.ID, origin.source); err != nil {
		a.log.WithContext(ctx).Errorln(err)
	}
}

// processMusic 以规范歌曲 Ref 为缓存键，ref.Sub 非空时先归一子资源。
func (a *App) processMusic(ctx context.Context, ref provider.Ref, target musicTarget, onInfo func(store.SongInfo)) error {
	chatID := target.chatID
	var reply *models.ReplyParameters
	if target.replyTo != 0 {
		reply = &models.ReplyParameters{MessageID: target.replyTo, AllowSendingWithoutReply: true}
	}
	say := func(text string) (*models.Message, error) { return a.sendMessage(ctx, chatID, text, target.replyTo) }

	canonical := ref
	if ref.Sub != "" {
		resolved, err := a.providers.Canonicalize(ctx, ref)
		if err != nil {
			// 归一失败（如节目无主歌曲）须给用户反馈，否则发链接后毫无回应
			if _, rErr := say(render.FetchInfoFailed); rErr != nil {
				a.log.WithContext(ctx).Errorln(rErr)
			}
			return &musicFailure{provider: ref.Provider, cause: err}
		}
		canonical = resolved
	}
	displayTrack := func(info store.SongInfo) *provider.Track {
		if ref.Sub == "" || info.Provider != canonical.Provider || info.TrackID != canonical.ID {
			return nil
		}
		return &provider.Track{Ref: canonical, PageURL: a.refLink(ref), ShareText: a.providers.ShareURL(canonical)}
	}

	sendHit := func(songInfo store.SongInfo, statusMsgID int, status statusUpdate) error {
		if _, err := a.sendMusic(ctx, songInfo, displayTrack(songInfo), "", "", chatID, reply, nil); err != nil {
			a.showStatus(ctx, status, downloadFailureText(songInfo, render.SendFailed))
			return err
		}
		a.recordRequest(ctx, target.origin, songInfo)
		return a.deleteMessage(ctx, chatID, statusMsgID)
	}

	if songInfo, ok := a.store.WithContext(ctx).GetByRef(canonical.Provider, canonical.ID); ok && songInfo.FileID != "" {
		if onInfo != nil {
			onInfo(songInfo)
		}
		msgResult, err := say(render.MusicStatus(songInfo.SongName, songInfo.SongAlbum, songInfo.FileExt, render.HitCache))
		if err != nil {
			return err
		}
		status := a.statusEditor(chatID, msgResult.ID)
		return sendHit(songInfo, msgResult.ID, status)
	}

	// 凭据失效不影响缓存发送
	if !a.canFetch(canonical.Provider) {
		if _, err := say(render.CookieExpired(a.providerDisplay(canonical.Provider))); err != nil {
			a.log.WithContext(ctx).Errorln(err)
		}
		return nil
	}

	msgResult, err := say(render.WaitForDown)
	if err != nil {
		return err
	}
	status := a.statusEditor(chatID, msgResult.ID)

	songInfo, hit, err := a.ensureMusic(ctx, canonical, ref, musicDelivery{
		origin: target.origin,
		onInfo: onInfo,
		chatID: chatID,
		reply:  reply,
		status: status,
	})
	if err != nil {
		return err
	}
	if hit {
		if onInfo != nil {
			onInfo(songInfo)
		}
		if err := status(ctx, render.MusicStatus(songInfo.SongName, songInfo.SongAlbum, songInfo.FileExt, render.HitCache)); err != nil {
			return err
		}
		return sendHit(songInfo, msgResult.ID, status)
	}

	a.recordRequest(ctx, target.origin, songInfo)
	return a.deleteMessage(ctx, chatID, msgResult.ID)
}

// WebApp 传来的 ID 可能在音源校验前进入日志。
// musicFailure 只共享音源和文件处理错误。聊天权限或请求取消由每位用户单独处理。
type musicFailure struct {
	logged   atomic.Bool
	provider string
	text     string
	cause    error
}

func (e *musicFailure) Error() string { return e.cause.Error() }
func (e *musicFailure) Unwrap() error { return e.cause }

func (a *App) logMusicError(ctx context.Context, err error) {
	entry := a.log.WithContext(ctx)
	if failure, ok := errors.AsType[*musicFailure](err); ok {
		entry = entry.WithField("plugin", failure.provider)
		if failure.logged.Swap(true) {
			entry.Debugf("复用同一首歌的失败结果：%v", err)
			return
		}
	}
	if _, ok := errors.AsType[*provider.NoAudioError](err); ok {
		entry.Infoln(err)
		return
	}
	entry.Errorln(err)
}

type musicAttempt struct {
	ref     provider.Ref
	refresh fetch.URLRefresh
}

type statusUpdate func(context.Context, string) error

type musicDelivery struct {
	origin requestOrigin
	onInfo func(store.SongInfo)
	chatID int64
	reply  *models.ReplyParameters
	status statusUpdate
}

func (a *App) ensureMusic(ctx context.Context, ref, display provider.Ref, delivery musicDelivery) (store.SongInfo, bool, error) {
	song, hit, err := a.downloadOnce(ctx, ref, display, delivery)
	// 切换音源前释放原下载位，备用歌曲和直接点播它的请求共享同一份文件。
	if errors.Is(err, provider.ErrAuthRequired) {
		if dest := a.authFallback(ref.Provider); dest != "" {
			a.showStatus(ctx, delivery.status, render.MatchingTrack(a.providerDisplay(dest)))
			next, matchErr := a.matchFallback(ctx, ref, dest)
			if matchErr != nil {
				a.showStatus(ctx, delivery.status, render.MatchFailed(a.providerDisplay(dest)))
				return song, false, matchErr
			}
			song, hit, err = a.downloadOnce(ctx, next, next, delivery)
		}
	}
	if failure, ok := errors.AsType[*musicFailure](err); ok {
		a.showStatus(ctx, delivery.status, failure.text)
	}
	return song, hit, err
}

func (a *App) downloadOnce(ctx context.Context, ref, display provider.Ref, delivery musicDelivery) (song store.SongInfo, hit bool, err error) {
	key := ref.Key()
	flight := &musicFlight{done: make(chan struct{})}
	for {
		current, loaded := a.downloads.flights.LoadOrStore(key, flight)
		if !loaded {
			break
		}
		other := current.(*musicFlight)
		select {
		case <-ctx.Done():
			return song, false, ctx.Err()
		case <-other.done:
			if other.failure != nil {
				if delivery.onInfo != nil && other.song.SongName != "" {
					delivery.onInfo(other.song)
				}
				return other.song, false, other.failure
			}
			if other.song.FileID != "" {
				return other.song, true, nil
			}
		}
	}
	defer func() {
		a.downloads.flights.Delete(key)
		close(flight.done)
	}()

	task, release, err := a.acquireDownload(ctx, delivery.origin, ref)
	if err != nil {
		return song, false, err
	}
	defer release()
	if cached, ok := a.store.WithContext(ctx).GetByRef(ref.Provider, ref.ID); ok && cached.FileID != "" {
		flight.song = cached
		return cached, true, nil
	}
	attempt := musicAttempt{ref: ref}
	song, err = a.fetchMusic(ctx, &attempt, display, task, delivery)
	if errors.Is(err, fetch.ErrRefreshURL) && ctx.Err() == nil {
		// 临时直链遭拒后重新解析一次，沿用当前下载位和同曲请求合并。
		entry := a.log.WithContext(ctx).WithField("plugin", ref.Provider)
		entry.Debugf("歌曲 %s 音频下载返回 HTTP 403，重新解析", logging.Field(ref.ID))
		task.setPhase(phaseResolving)
		start := time.Now()
		song, err = a.fetchMusic(ctx, &attempt, display, task, delivery)
		if err == nil {
			entry.Infof("歌曲 %s 重新解析后发送成功 (%s)", logging.Field(ref.ID), time.Since(start).Round(time.Millisecond))
		}
	}
	if ctx.Err() == nil {
		flight.failure, _ = errors.AsType[*musicFailure](err)
		flight.song = song
	}
	return song, false, err
}

func (a *App) fetchMusic(ctx context.Context, attempt *musicAttempt, display provider.Ref, task *downloadTask, delivery musicDelivery) (store.SongInfo, error) {
	ref := attempt.ref
	var songInfo store.SongInfo
	status, onInfo, chatID, reply := delivery.status, delivery.onInfo, delivery.chatID, delivery.reply
	fail := func(text string, err error) (store.SongInfo, error) {
		return songInfo, &musicFailure{provider: ref.Provider, text: text, cause: err}
	}
	fileFailure := func(reason string, err error) (store.SongInfo, error) {
		return fail(downloadFailureText(songInfo, reason), fmt.Errorf("歌曲 %s %s：%w", logging.Field(ref.ID), reason, err))
	}
	if err := status(ctx, render.FetchInfo); err != nil {
		return songInfo, err
	}
	interval := statusInterval(chatID)

	// 插件在 resolve 内经 media.download 下载时的进度
	due := throttle(interval)
	resolveCtx := plugin.WithDownloadProgress(ctx, func(ctx context.Context, p plugin.DownloadProgress) {
		task.setTitle(p.Title, p.Album)
		task.progress(phaseResolving, p.Written, p.Total)
		if !due() {
			return
		}
		text := render.TransferWithInfo(p.Title, p.Album, "", render.Downloading, p.Speed, p.Written, p.Total)
		if err := status(ctx, text); err != nil {
			a.log.WithContext(ctx).Errorln(err)
		}
	})
	if !a.auth.CanDownload(ref.Provider) {
		return fail(render.CookieExpired(a.providerDisplay(ref.Provider)), provider.ErrAuthRequired)
	}
	version := a.loginVersion(ref.Provider)
	resolveStart := time.Now()
	track, err := a.providers.Resolve(resolveCtx, ref)
	if err != nil {
		elapsed := time.Since(resolveStart).Round(time.Millisecond)
		if track != nil {
			a.fillSongInfo(&songInfo, track, ref, task.origin)
			if onInfo != nil {
				onInfo(songInfo)
			}
		}
		if noAudio, ok := errors.AsType[*provider.NoAudioError](err); ok {
			reason := noAudio.Reason
			if logging.Field(reason) != reason || strings.Contains(reason, "//") {
				reason = ""
			}
			return fail(render.NoAudio(reason), fmt.Errorf("歌曲 %s %w", logging.Field(ref.ID), noAudio))
		}
		text := render.FetchInfoFailed
		switch {
		case errors.Is(err, provider.ErrRateLimited):
			text = render.PlatformLimited
		case errors.Is(err, provider.ErrAuthRequired):
			a.setLoginStatus(ctx, ref.Provider, false, version)
			text = render.CookieExpired(a.providerDisplay(ref.Provider))
		}
		action := "解析"
		if attempt.refresh.Used() {
			action = "重新解析"
		}
		return fail(text, fmt.Errorf("歌曲 %s %s失败：%w (%s)", logging.Field(ref.ID), action, err, elapsed))
	}
	if track == nil {
		// provider 返回 (nil, nil)：没有可用结果，否则后续解引用会 panic
		return fail(render.FetchInfoFailed, fmt.Errorf("歌曲 %s 解析失败：插件返回空结果", logging.Field(ref.ID)))
	}
	a.fillSongInfo(&songInfo, track, ref, task.origin)
	task.setSong(songInfo)
	if onInfo != nil {
		onInfo(songInfo)
	}
	// 节目页只用于本次展示，分享按钮仍指向规范歌曲
	if display.Sub != "" {
		track.PageURL = a.refLink(display)
	}
	if track.AudioURL == "" {
		return fail(render.GetURLFailed, fmt.Errorf("歌曲 %s 未返回下载地址", logging.Field(ref.ID)))
	}
	// 插件经 media.* 写入的文件：宿主直接取用，不走 URL 下载/校验。
	mediaPath := a.plugins.MediaPath(track.AudioURL)
	var limit int64
	if !a.cfg.Bot.LocalMode {
		limit = cloudUploadLimit
	}
	if mediaPath == "" && limit > 0 && track.Size > limit {
		return fail(render.UploadTooLarge, errUploadTooLarge)
	}

	dir, err := os.MkdirTemp(a.cacheDir, "song-")
	if err != nil {
		if mediaPath != "" {
			_ = os.Remove(mediaPath)
		}
		return fileFailure(render.ProcessFailed, err)
	}
	defer func() {
		if err := os.RemoveAll(dir); err != nil {
			a.log.WithContext(ctx).Errorln(err)
		}
	}()
	name := songFileName(songInfo.SongArtists, songInfo.SongName, songInfo.FileExt)
	filePath := filepath.Join(dir, name)
	due = throttle(interval)
	onProgress := func(p fetch.Progress) {
		task.progress(phaseDownloading, p.Written, p.Total)
		if !due() {
			return
		}
		statusText := render.Downloading
		if p.Attempt > 1 {
			statusText = render.Redownloading
		}
		if err := status(ctx, render.TransferWithInfo(songInfo.SongName, songInfo.SongAlbum, songInfo.FileExt, statusText, p.Speed, p.Written, p.Total)); err != nil {
			a.log.WithContext(ctx).Errorln(err)
		}
	}

	if mediaPath != "" {
		// 插件已在 resolve 内落盘到缓存目录下，rename 即可
		if err := os.Rename(mediaPath, filePath); err != nil {
			_ = os.Remove(mediaPath)
			return fileFailure(render.DownloadFailed, err)
		}
		// media 路径下插件不提供 Size，以落盘文件为准
		if info, err := os.Stat(filePath); err == nil {
			if limit > 0 && info.Size() > limit {
				return fail(render.UploadTooLarge, errUploadTooLarge)
			}
			songInfo.MusicSize = int(info.Size())
		}
	} else {
		task.setPhase(phaseDownloading)
		if err := status(ctx, render.MusicStatus(songInfo.SongName, songInfo.SongAlbum, songInfo.FileExt, render.Downloading)); err != nil {
			return songInfo, err
		}
		if err := a.dl.DownloadMusic(ctx, fetch.Request{
			URL:      track.AudioURL,
			FileName: filepath.Join(filepath.Base(dir), name),
			MaxBytes: limit,
			Policy:   track.Download,
			Refresh:  &attempt.refresh,
			OnRetry: func(n int, elapsed time.Duration, err error) {
				a.log.WithContext(ctx).WithField("plugin", ref.Provider).Debugf("歌曲 %s 第%d次下载失败，准备重试：%v (%s)", logging.Field(ref.ID), n, err, elapsed)
			},
			OnHTTPError: func(host string, status int, ranged bool) {
				mode := "音频整文件"
				if ranged {
					mode = "音频分片"
				}
				if attempt.refresh.Used() {
					mode = "重新解析后，" + mode
				}
				a.log.WithContext(ctx).WithField("plugin", ref.Provider).Warnf("歌曲 %s %s GET %s 返回 HTTP %d", logging.Field(ref.ID), mode, host, status)
			},
		}, onProgress); err != nil {
			if data := track.Extra["retry_resolve_data"]; err == fetch.ErrRefreshURL && data != "" {
				attempt.ref.ResolveData = data
			}
			if errors.Is(err, fetch.ErrTooLarge) {
				return fail(render.UploadTooLarge, errUploadTooLarge)
			}
			return fileFailure(render.DownloadFailed, err)
		}
	}

	task.setPhase(phaseProcessing)

	var picPath, resizePicPath string
	if track.MD5 != "" {
		if err := fetch.VerifyMD5(filePath, track.MD5); err != nil {
			return fileFailure(render.Md5VerFailed, err)
		}
	}

	// 封面失败不阻断发歌
	if track.CoverURL != "" {
		picName := filepath.Join(filepath.Base(dir), "cover")
		if err := a.dl.DownloadCover(ctx, track.CoverURL, track.Extra["cover_fallback_url"], picName, tagging.MaxCoverBytes); err != nil {
			a.log.WithContext(ctx).WithField("plugin", ref.Provider).Warnf("歌曲 %s 封面下载失败：%s", logging.Field(ref.ID), fetch.HTTPErrorReason(err))
		} else {
			picPath = filepath.Join(dir, "cover")
			resized, err := tagging.ResizeCover(ctx, picPath)
			if err != nil {
				a.log.WithContext(ctx).Errorln(err)
			} else {
				resizePicPath = resized
			}
		}
	}

	// 只有成功裁剪出的封面才嵌入，避免把损坏/过小的图片喂给标签库导致 panic
	var musicPic string
	if resizePicPath != "" {
		musicPic = picPath
		if picStat, err := os.Stat(picPath); err == nil {
			songInfo.PicSize = int(picStat.Size())
			if picStat.Size() > 2*1024*1024 {
				musicPic = resizePicPath
			}
		}
		if embStat, err := os.Stat(musicPic); err == nil {
			songInfo.EmbPicSize = int(embStat.Size())
		}
	}

	if err := ctx.Err(); err != nil {
		return songInfo, err
	}
	if err := tagging.Write(filePath, musicPic, track.TagFormat, track.TagPayload); err != nil {
		return fileFailure(render.ProcessFailed, err)
	}

	if limit > 0 {
		// 封面和标签也占用 Bot API 的上传额度。
		info, err := os.Stat(filePath)
		if err != nil {
			return fileFailure(render.ProcessFailed, err)
		}
		if info.Size() > limit {
			return fail(render.UploadTooLarge, errUploadTooLarge)
		}
	}
	if err := status(ctx, render.MusicStatus(songInfo.SongName, songInfo.SongAlbum, songInfo.FileExt, render.Uploading)); err != nil {
		return songInfo, err
	}

	task.setPhase(phaseUploading)
	showUpload, stopProgress := a.watchUpload(ctx, status, songInfo, interval)
	progress := func(sent, total int64) {
		task.progress(phaseUploading, sent, total)
		showUpload(sent, total)
	}
	audio, err := a.sendMusic(ctx, songInfo, track, filePath, resizePicPath, chatID, reply, progress)
	stopProgress()
	if err != nil {
		a.showStatus(ctx, status, downloadFailureText(songInfo, render.SendFailed))
		return songInfo, err
	}

	// Telegram 把非音频格式识别为 Document 时 audio.Audio 为 nil
	switch {
	case audio.Audio != nil:
		songInfo.FileID = audio.Audio.FileID
		if audio.Audio.Thumbnail != nil {
			songInfo.ThumbFileID = audio.Audio.Thumbnail.FileID
		}
	case audio.Document != nil:
		songInfo.FileID = audio.Document.FileID
	default:
		a.showStatus(ctx, status, downloadFailureText(songInfo, render.SendFailed))
		return songInfo, fmt.Errorf("歌曲 %s 发送后未返回文件 ID", logging.Field(ref.ID))
	}
	// Telegram 已接受文件，原请求结束后仍需保存缓存。
	if err := a.store.WithContext(context.WithoutCancel(ctx)).Save(&songInfo); err != nil {
		a.log.WithContext(ctx).Errorf("保存歌曲缓存失败: %v", err)
		songInfo.ID = 0
	}
	return songInfo, nil
}

func (a *App) fillSongInfo(songInfo *store.SongInfo, track *provider.Track, ref provider.Ref, origin requestOrigin) {
	songInfo.FromChatID = origin.chatID
	songInfo.FromChatName = origin.chatName
	songInfo.FromUserID = origin.userID
	songInfo.FromUserName = origin.userName
	// provider 返回的规范 ID 优先；部分接口缺省 id 时回退到请求的 ref
	id := track.Ref.ID
	if id == "" || id == "0" {
		id = ref.ID
	}
	providerName := track.Ref.Provider
	if providerName == "" {
		providerName = ref.Provider
	}
	songInfo.Provider = providerName
	songInfo.TrackID = id
	songInfo.ProviderName = track.ProviderName
	// 缓存只保存规范歌曲页，节目页仅用于本次发送
	songInfo.PageURL = a.refLink(ref)
	if songInfo.PageURL == "" {
		songInfo.PageURL = track.PageURL
	}
	songInfo.ShareText = a.providers.ShareURL(ref)
	if songInfo.ShareText == "" {
		songInfo.ShareText = track.ShareText
	}
	songInfo.Duration = track.DurationMS / 1000
	songInfo.SongName = track.Title
	songInfo.SongArtists = textx.JoinNames(track.Artists)
	songInfo.SongAlbum = track.Album
	songInfo.FileExt = track.Ext
	if songInfo.FileExt == "" {
		songInfo.FileExt = "mp3"
	}
	songInfo.MusicSize = int(track.Size)
	songInfo.BitRate = track.BitRate
}

// songFileName 歌曲与歌词文件共用命名
func songFileName(artists, name, ext string) string {
	return textx.SanitizeFilename(fmt.Sprintf("%s - %s.%s", strings.ReplaceAll(artists, "/", ","), name, ext))
}

func (a *App) showStatus(ctx context.Context, status statusUpdate, text string) {
	if err := status(ctx, text); err != nil {
		a.log.WithContext(ctx).Errorln(err)
	}
}

// 错误详情可能含服务器 IP、下载直链等，只展示错误类型，详情由调用方记录日志
func downloadFailureText(songInfo store.SongInfo, reason string) string {
	return render.MusicStatus(songInfo.SongName, songInfo.SongAlbum, songInfo.FileExt, reason+"\n"+render.RetryLater)
}

func (a *App) musicCaption(songInfo store.SongInfo) string {
	providerName := songInfo.ProviderName
	if providerName == "" {
		providerName = a.providerDisplay(songInfo.Provider)
	}
	return render.MusicCaption(songInfo.SongName, songInfo.SongArtists, songInfo.SongAlbum, songInfo.FileExt,
		float64(songInfo.MusicSize+songInfo.EmbPicSize)/1024/1024, float64(songInfo.BitRate)/1000, providerName, a.me.Username)
}

// cachedMusicResult 缓存歌曲用 CachedAudio 会被拒绝（AUDIO_CONTENT_TYPE_INVALID），须以文档形式发送
func (a *App) cachedMusicResult(id string, songInfo store.SongInfo, track *provider.Track) *models.InlineQueryResultCachedDocument {
	return &models.InlineQueryResultCachedDocument{
		ID:             id,
		DocumentFileID: songInfo.FileID,
		Title:          fmt.Sprintf("%s - %s", songInfo.SongArtists, songInfo.SongName),
		Description:    songInfo.SongAlbum,
		Caption:        a.musicCaption(songInfo),
		ParseMode:      models.ParseModeHTML,
		ReplyMarkup:    musicKeyboard(songInfo, track),
	}
}

// 下载与上传进度刷新状态消息的间隔，取决于 Telegram 对同一聊天的消息频率限制：
// 私聊约每秒 1 条，群聊约每分钟 20 条（发送与编辑合计）。
const (
	privateStatusInterval = time.Second
	groupStatusInterval   = 3 * time.Second
)

// statusInterval 按聊天类型返回进度刷新间隔；Telegram 中只有用户（私聊）的 ID 为正数。
func statusInterval(chatID int64) time.Duration {
	if chatID > 0 {
		return privateStatusInterval
	}
	return groupStatusInterval
}

// throttle 返回的函数在距上次放行不足 interval 时返回 false。
func throttle(interval time.Duration) func() bool {
	var last time.Time
	return func() bool {
		if time.Since(last) < interval {
			return false
		}
		last = time.Now()
		return true
	}
}

// watchUpload 在上传开始时显示进度，之后每隔 interval 刷新。返回的 progress 交给上传使用；
// stop 停止刷新并等待进行中的编辑完成，之后才能写入其他状态。
func (a *App) watchUpload(ctx context.Context, status statusUpdate, songInfo store.SongInfo, interval time.Duration) (progress uploadProgress, stop func()) {
	var sent, total atomic.Int64
	var startOnce sync.Once
	started, done, finished := make(chan struct{}), make(chan struct{}), make(chan struct{})
	go func() {
		defer close(finished)
		select {
		case <-done:
			return
		case <-started:
		}
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		last := sent.Load()
		for {
			s, t := sent.Load(), total.Load()
			if s >= t {
				a.showStatus(ctx, status, render.MusicStatus(songInfo.SongName, songInfo.SongAlbum, songInfo.FileExt, render.UploadWaiting))
				return
			}
			speed := float64(s-last) / interval.Seconds()
			a.showStatus(ctx, status, render.TransferWithInfo(songInfo.SongName, songInfo.SongAlbum, songInfo.FileExt, render.UploadProgress, render.Speed(speed), s, t))
			last = s
			select {
			case <-done:
				return
			case <-ticker.C:
			}
		}
	}()
	progress = func(s, t int64) {
		sent.Store(s)
		total.Store(t)
		startOnce.Do(func() { close(started) })
	}
	return progress, func() {
		close(done)
		<-finished
	}
}

// statusEditor 返回编辑状态消息的函数。被 Telegram 限流（429）时放弃这次编辑，
// 并在 retry_after 结束前跳过后续编辑：状态刷新不应中止点歌，限流期间继续请求只会延长限流。
func (a *App) statusEditor(chatID int64, messageID int) statusUpdate {
	var mu sync.Mutex
	var mutedUntil time.Time
	var deleted bool
	return func(ctx context.Context, text string) error {
		mu.Lock()
		defer mu.Unlock()
		if deleted || time.Now().Before(mutedUntil) {
			return nil
		}
		err := a.editMessage(ctx, chatID, messageID, text, nil)
		if errors.Is(err, tgb.ErrorBadRequest) && strings.Contains(err.Error(), "message to edit not found") {
			deleted = true
			return nil
		}
		if tooMany, ok := errors.AsType[*tgb.TooManyRequestsError](err); ok {
			mutedUntil = time.Now().Add(time.Duration(tooMany.RetryAfter) * time.Second)
			return nil
		}
		return err
	}
}

// sendMusic 发送歌曲；被 Telegram 限流时等待 retry_after 后重试一次。
func (a *App) sendMusic(ctx context.Context, songInfo store.SongInfo, track *provider.Track, musicPath, picPath string, chatID int64, reply *models.ReplyParameters, progress uploadProgress) (*models.Message, error) {
	msg, err := a.sendMusicOnce(ctx, songInfo, track, musicPath, picPath, chatID, reply, progress)
	tooMany, ok := errors.AsType[*tgb.TooManyRequestsError](err)
	if !ok {
		return msg, err
	}
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-time.After(time.Duration(tooMany.RetryAfter) * time.Second):
	}
	return a.sendMusicOnce(ctx, songInfo, track, musicPath, picPath, chatID, reply, progress)
}

func (a *App) sendMusicOnce(ctx context.Context, songInfo store.SongInfo, track *provider.Track, musicPath, picPath string, chatID int64, reply *models.ReplyParameters, progress uploadProgress) (*models.Message, error) {
	params := &tgb.SendAudioParams{
		ChatID:          chatID,
		Caption:         a.musicCaption(songInfo),
		ParseMode:       models.ParseModeHTML,
		Title:           songInfo.SongName,
		Performer:       songInfo.SongArtists,
		Duration:        songInfo.Duration,
		ReplyMarkup:     musicKeyboard(songInfo, track),
		ReplyParameters: reply,
	}
	if songInfo.FileID == "" {
		go func() {
			_, _ = a.tg.SendChatAction(ctx, &tgb.SendChatActionParams{
				ChatID: chatID,
				Action: models.ChatActionUploadDocument,
			})
		}()
		return a.sendAudioFile(ctx, params, musicPath, picPath, progress)
	}
	// Telegram 不接受以 file_id 复用缩略图，重发缓存歌曲时忽略 ThumbFileID
	params.Audio = &models.InputFileString{Data: songInfo.FileID}
	return a.tg.SendAudio(ctx, params)
}
