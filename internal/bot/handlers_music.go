package bot

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	tgb "github.com/go-telegram/bot"
	"github.com/go-telegram/bot/models"

	"github.com/XiaoMengXinX/TuneweaveBot/internal/fetch"
	"github.com/XiaoMengXinX/TuneweaveBot/internal/plugin"
	"github.com/XiaoMengXinX/TuneweaveBot/internal/provider"
	"github.com/XiaoMengXinX/TuneweaveBot/internal/render"
	"github.com/XiaoMengXinX/TuneweaveBot/internal/store"
	"github.com/XiaoMengXinX/TuneweaveBot/internal/tagging"
	"github.com/XiaoMengXinX/TuneweaveBot/internal/textx"
)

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
				a.log.Errorln(err)
			}
		}
		return
	}
	if err := a.processMusic(ctx, ref, messageTarget(m, sourceStart), nil); err != nil {
		a.log.Errorln(err)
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
				a.log.Errorln(err)
			}
			return
		}
		ref, ok := a.providers.MatchProvider(ctx, name, strings.ReplaceAll(template, "{args}", args))
		if !ok {
			if _, err := a.reply(ctx, m, render.NoResults); err != nil {
				a.log.Errorln(err)
			}
			return
		}
		if err := a.processMusic(ctx, *ref, messageTarget(m, sourceCommand), nil); err != nil {
			a.log.Errorln(err)
		}
	}
}

// handleMusicArgs providerName 为空时使用默认 provider。
func (a *App) handleMusicArgs(ctx context.Context, m *models.Message, providerName, args string) {
	if args == "" {
		if _, err := a.reply(ctx, m, render.InputIDorKeyword); err != nil {
			a.log.Errorln(err)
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
			if _, err := a.reply(ctx, m, a.searchFeedback(providerName, err)); err != nil {
				a.log.Errorln(err)
			}
			return
		}
		ref = &items[0].Ref
	}
	if err := a.processMusic(ctx, *ref, messageTarget(m, sourceCommand), nil); err != nil {
		a.log.Errorln(err)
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
	ref, ok := a.messageRef(ctx, m)
	if !ok {
		return
	}
	if err := a.processMusic(ctx, *ref, messageTarget(m, sourceLink), nil); err != nil {
		a.log.Errorln(err)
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
	for _, text := range messageTexts(m) {
		if !provider.LooksLikeLink(text) {
			continue
		}
		if ref, _, ok := a.providers.Match(ctx, text); ok {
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
func (a *App) recordRequest(origin requestOrigin, songInfo store.SongInfo) {
	if err := a.store.RecordRequest(origin.userID, origin.chatID, songInfo.ID, origin.source); err != nil {
		a.log.Errorln(err)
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
				a.log.Errorln(rErr)
			}
			return err
		}
		canonical = resolved
	}
	displayTrack := func() *provider.Track {
		if ref.Sub == "" {
			return nil
		}
		return &provider.Track{Ref: canonical, PageURL: a.refLink(ref), ShareText: a.providers.ShareURL(canonical)}
	}

	cached := func() (store.SongInfo, bool) {
		// FileID 为空的缓存行（手动插入或仅存了元数据）不算命中，否则会尝试 os.Open("")
		info, ok := a.store.GetByRef(canonical.Provider, canonical.ID)
		return info, ok && info.FileID != ""
	}
	sendHit := func(songInfo store.SongInfo, statusMsgID int, status func(string) error) error {
		if _, err := a.sendMusic(ctx, songInfo, displayTrack(), "", "", chatID, reply, nil); err != nil {
			a.showDownloadFailed(status, songInfo, render.SendFailed)
			return err
		}
		a.recordRequest(target.origin, songInfo)
		return a.deleteMessage(ctx, chatID, statusMsgID)
	}

	if songInfo, ok := cached(); ok {
		if onInfo != nil {
			onInfo(songInfo)
		}
		msgResult, err := say(render.MusicStatus(songInfo.SongName, songInfo.SongAlbum, songInfo.FileExt, render.HitCache))
		if err != nil {
			return err
		}
		status := a.statusEditor(ctx, chatID, msgResult.ID)
		return sendHit(songInfo, msgResult.ID, status)
	}

	// 凭据失效不影响缓存发送
	if !a.canFetch(canonical.Provider) {
		if _, err := say(render.CookieExpired(a.providerDisplay(canonical.Provider))); err != nil {
			a.log.Errorln(err)
		}
		return nil
	}

	msgResult, err := say(render.WaitForDown)
	if err != nil {
		return err
	}
	status := a.statusEditor(ctx, chatID, msgResult.ID)

	task, release, err := a.acquireDownload(ctx, target.origin, canonical)
	if err != nil {
		return err
	}
	defer release()

	// 等待下载位时缓存可能已被其他任务填充
	if songInfo, ok := cached(); ok {
		if onInfo != nil {
			onInfo(songInfo)
		}
		if err := status(render.MusicStatus(songInfo.SongName, songInfo.SongAlbum, songInfo.FileExt, render.HitCache)); err != nil {
			return err
		}
		return sendHit(songInfo, msgResult.ID, status)
	}

	songInfo, err := a.fetchMusic(ctx, canonical, ref, nil, task, onInfo, chatID, reply, status)
	if err != nil {
		return err
	}
	a.recordRequest(target.origin, songInfo)
	return a.deleteMessage(ctx, chatID, msgResult.ID)
}

// fetchMusic 下载歌曲上传到 chatID 并写入缓存，失败原因已经由 status 展示；
// 进度同时记录到 task，task 来自 acquireDownload。
func (a *App) fetchMusic(ctx context.Context, ref, display provider.Ref, track *provider.Track, task *downloadTask, onInfo func(store.SongInfo),
	chatID int64, reply *models.ReplyParameters, status func(string) error) (store.SongInfo, error) {
	var songInfo store.SongInfo
	if err := status(render.FetchInfo); err != nil {
		return songInfo, err
	}
	interval := statusInterval(chatID)

	if track == nil {
		// 插件在 resolve 内经 media.download 下载时的进度
		due := throttle(interval)
		resolveCtx := plugin.WithDownloadProgress(ctx, func(p plugin.DownloadProgress) {
			task.setTitle(p.Title, p.Album)
			task.progress(phaseResolving, p.Written, p.Total)
			if !due() {
				return
			}
			text := render.TransferWithInfo(p.Title, p.Album, "", render.Downloading, p.Speed, p.Written, p.Total)
			if err := status(text); err != nil {
				a.log.Errorln(err)
			}
		})
		var resolved *provider.Track
		var err error
		if a.auth.CanDownload(ref.Provider) {
			resolved, err = a.providers.Resolve(resolveCtx, ref)
		} else {
			err = provider.ErrAuthRequired
		}
		if errors.Is(err, provider.ErrAuthRequired) {
			a.pauseDownloads(a.workCtx, ref.Provider)
			if dest := a.authFallback(ref.Provider); dest != "" {
				a.showStatus(status, render.MatchingTrack(a.providerDisplay(dest)))
				ref, err = a.matchFallback(ctx, ref, dest)
				if err != nil {
					a.showStatus(status, render.MatchFailed(a.providerDisplay(dest)))
					return songInfo, err
				}
				display = ref
				task.mu.Lock()
				task.ref = ref
				task.mu.Unlock()
				if cached, ok := a.store.GetByRef(ref.Provider, ref.ID); ok && cached.FileID != "" {
					if onInfo != nil {
						onInfo(cached)
					}
					_, err := a.sendMusic(ctx, cached, nil, "", "", chatID, reply, nil)
					if err != nil {
						a.showDownloadFailed(status, cached, render.SendFailed)
					}
					return cached, err
				}
				resolved, err = a.providers.Resolve(resolveCtx, ref)
				if errors.Is(err, provider.ErrAuthRequired) {
					a.pauseDownloads(a.workCtx, ref.Provider)
				}
			}
		}
		if err != nil {
			if resolved != nil {
				a.fillSongInfo(&songInfo, resolved, ref, task.origin)
				if onInfo != nil {
					onInfo(songInfo)
				}
			}
			if errors.Is(err, provider.ErrRateLimited) {
				a.showStatus(status, render.PlatformLimited)
				return songInfo, err
			}
			if errors.Is(err, provider.ErrAuthRequired) {
				a.showStatus(status, render.CookieExpired(a.providerDisplay(ref.Provider)))
				return songInfo, err
			}
			var noAudio *provider.NoAudioError
			if errors.As(err, &noAudio) {
				a.showStatus(status, render.NoAudio(noAudio.Reason))
				return songInfo, fmt.Errorf("%s: %s %s, %v", render.NoAudioLog, ref.Provider, ref.ID, noAudio)
			}
			a.showStatus(status, render.FetchInfoFailed)
			return songInfo, err
		}
		if resolved == nil {
			// provider 返回 (nil, nil)：没有可用结果，否则后续解引用会 panic
			a.showStatus(status, render.FetchInfoFailed)
			return songInfo, fmt.Errorf("%s: music %s 返回空结果", render.FetchInfoFailed, ref.ID)
		}
		track = resolved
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
		a.showStatus(status, render.GetURLFailed)
		return songInfo, fmt.Errorf("%s: music %s", render.GetURLFailed, ref.ID)
	}
	allowPrivate := a.cfg.Plugins.AllowPrivateNetworks
	// 插件经 media.* 写入的文件：宿主直接取用，不走 URL 下载/校验。
	mediaPath := a.plugins.MediaPath(track.AudioURL)
	if mediaPath == "" {
		if err := fetch.ValidateURL(ctx, track.AudioURL, allowPrivate); err != nil {
			a.showStatus(status, render.DownloadFailed)
			return songInfo, err
		}
	}

	coverURL := track.CoverURL
	if coverURL != "" {
		if err := fetch.ValidateURL(ctx, coverURL, allowPrivate); err != nil {
			a.log.Errorln(err)
			coverURL = ""
		}
	}

	timeStamp := time.Now().UnixMicro()
	var musicFileName string
	if mediaPath != "" {
		musicFileName = fmt.Sprintf("%d-%s", timeStamp, filepath.Base(mediaPath))
	} else {
		musicFileName = fmt.Sprintf("%d-%s", timeStamp, textx.URLBase(track.AudioURL))
	}
	musicPath := filepath.Join(a.cacheDir, musicFileName)

	due := throttle(interval)
	onProgress := func(p fetch.Progress) {
		task.progress(phaseDownloading, p.Written, p.Total)
		if !due() {
			return
		}
		statusText := render.Downloading
		if p.Attempt > 1 {
			statusText = render.Redownloading
		}
		if err := status(render.TransferWithInfo(songInfo.SongName, songInfo.SongAlbum, songInfo.FileExt, statusText, p.Speed, p.Written, p.Total)); err != nil {
			a.log.Errorln(err)
		}
	}

	if mediaPath != "" {
		// 插件已在 resolve 内落盘到缓存目录下，rename 即可
		if err := os.Rename(mediaPath, musicPath); err != nil {
			_ = os.Remove(mediaPath)
			a.showDownloadFailed(status, songInfo, render.DownloadFailed)
			return songInfo, err
		}
		// media 路径下插件不提供 Size，以落盘文件为准
		if info, err := os.Stat(musicPath); err == nil {
			songInfo.MusicSize = int(info.Size())
		}
	} else {
		task.setPhase(phaseDownloading)
		if err := status(render.MusicStatus(songInfo.SongName, songInfo.SongAlbum, songInfo.FileExt, render.Downloading)); err != nil {
			return songInfo, err
		}
		if err := a.dl.DownloadMusic(ctx, fetch.Request{
			URL:      track.AudioURL,
			FileName: musicFileName,
			Policy:   track.Download,
		}, onProgress); err != nil {
			a.showDownloadFailed(status, songInfo, render.DownloadFailed)
			return songInfo, err
		}
	}

	task.setPhase(phaseProcessing)

	// 音频下载成功后立即注册清理，确保后续任一步骤失败都不残留临时文件
	var picPath, resizePicPath, newDir string
	filePath := musicPath
	defer func() {
		for _, f := range []string{filePath, musicPath, resizePicPath, picPath} {
			if f == "" {
				continue
			}
			if err := os.Remove(f); err != nil && !os.IsNotExist(err) {
				a.log.Errorln(err)
			}
		}
		if newDir != "" {
			if err := os.RemoveAll(newDir); err != nil {
				a.log.Errorln(err)
			}
		}
	}()

	if track.MD5 != "" {
		if err := fetch.VerifyMD5(musicPath, track.MD5); err != nil {
			a.showDownloadFailed(status, songInfo, render.Md5VerFailed)
			return songInfo, err
		}
	}

	// 封面失败不阻断发歌
	if coverURL != "" {
		picName := fmt.Sprintf("%d-%s", timeStamp, textx.URLBase(coverURL))
		if err := a.dl.DownloadFile(ctx, fetch.Request{URL: coverURL, FileName: picName, MaxBytes: tagging.MaxCoverBytes}); err != nil {
			a.log.Errorln(err)
		} else {
			picPath = filepath.Join(a.cacheDir, picName)
			resized, err := tagging.ResizeCover(ctx, picPath)
			if err != nil {
				a.log.Errorln(err)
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

	newDir = filepath.Join(a.cacheDir, strconv.FormatInt(timeStamp, 10))
	if err := os.Mkdir(newDir, os.ModePerm); err != nil {
		a.showDownloadFailed(status, songInfo, render.ProcessFailed)
		return songInfo, err
	}
	filePath = filepath.Join(newDir, songFileName(songInfo.SongArtists, songInfo.SongName, songInfo.FileExt))
	if err := os.Rename(musicPath, filePath); err != nil {
		a.log.Errorln(err)
		filePath = musicPath
	}

	if err := tagging.Write(filePath, musicPic, track.TagFormat, track.TagPayload); err != nil {
		a.showDownloadFailed(status, songInfo, render.ProcessFailed)
		return songInfo, err
	}

	if !a.cfg.Bot.LocalMode {
		// 封面和标签也占用 Bot API 的上传额度。
		info, err := os.Stat(filePath)
		if err != nil {
			a.showDownloadFailed(status, songInfo, render.ProcessFailed)
			return songInfo, err
		}
		if info.Size() > 50<<20 {
			a.showStatus(status, render.UploadTooLarge)
			return songInfo, errUploadTooLarge
		}
	}
	if err := status(render.MusicStatus(songInfo.SongName, songInfo.SongAlbum, songInfo.FileExt, render.Uploading)); err != nil {
		return songInfo, err
	}

	task.setPhase(phaseUploading)
	showUpload, stopProgress := a.watchUpload(status, songInfo, interval)
	progress := func(sent, total int64) {
		task.progress(phaseUploading, sent, total)
		showUpload(sent, total)
	}
	audio, err := a.sendMusic(ctx, songInfo, track, filePath, resizePicPath, chatID, reply, progress)
	stopProgress()
	if err != nil {
		a.showDownloadFailed(status, songInfo, render.SendFailed)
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
		a.showDownloadFailed(status, songInfo, render.SendFailed)
		return songInfo, fmt.Errorf("发送后未返回文件 ID: music %s", ref.ID)
	}
	return songInfo, a.store.Save(&songInfo)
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

func (a *App) showStatus(status func(string) error, text string) {
	if err := status(text); err != nil {
		a.log.Errorln(err)
	}
}

// 错误详情可能含服务器 IP、下载直链等，只展示错误类型，详情由调用方记录日志
func (a *App) showDownloadFailed(status func(string) error, songInfo store.SongInfo, reason string) {
	a.showStatus(status, render.MusicStatus(songInfo.SongName, songInfo.SongAlbum, songInfo.FileExt, reason+"\n"+render.RetryLater))
}

func (a *App) musicCaption(songInfo store.SongInfo) string {
	return render.MusicCaption(songInfo.SongName, songInfo.SongArtists, songInfo.SongAlbum, songInfo.FileExt,
		float64(songInfo.MusicSize+songInfo.EmbPicSize)/1024/1024, float64(songInfo.BitRate)/1000, songInfo.ProviderName, a.me.Username)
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
func (a *App) watchUpload(status func(string) error, songInfo store.SongInfo, interval time.Duration) (progress uploadProgress, stop func()) {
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
				a.showStatus(status, render.MusicStatus(songInfo.SongName, songInfo.SongAlbum, songInfo.FileExt, render.UploadWaiting))
				return
			}
			speed := float64(s-last) / interval.Seconds()
			a.showStatus(status, render.TransferWithInfo(songInfo.SongName, songInfo.SongAlbum, songInfo.FileExt, render.UploadProgress, render.Speed(speed), s, t))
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
func (a *App) statusEditor(ctx context.Context, chatID int64, messageID int) func(string) error {
	var mu sync.Mutex
	var mutedUntil time.Time
	var deleted bool
	return func(text string) error {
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
