package plugin

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"time"

	"github.com/XiaoMengXinX/TuneweaveBot/internal/fetch"
	"github.com/XiaoMengXinX/TuneweaveBot/internal/logging"
)

// DownloadProgress 是宿主下载器回传给上层（如 Telegram 状态消息）的进度。
type DownloadProgress struct {
	Written int64  // 已下载字节
	Total   int64  // 文件总大小，未知时为 0
	Speed   string // 最近采样速度
	Title   string // 歌曲名，插件下载前已知时随进度上报，供状态消息展示
	Album   string // 专辑名，同上
}

type progressCtxKey struct{}
type downloadTrackKey struct{}

// WithDownloadProgress 把进度回调挂到 ctx 上，media.download 执行期间约每 500ms
// 同步调用一次，节流由调用方负责。
func WithDownloadProgress(ctx context.Context, fn func(context.Context, DownloadProgress)) context.Context {
	if fn == nil {
		return ctx
	}
	return context.WithValue(ctx, progressCtxKey{}, fn)
}

func downloadProgressFrom(ctx context.Context) func(context.Context, DownloadProgress) {
	fn, _ := ctx.Value(progressCtxKey{}).(func(context.Context, DownloadProgress))
	return fn
}

// mediaDownload 把 URL 下载到 scratch 目录，返回沙箱内路径与文件大小。
// 文件只在本次插件调用内有效，调用结束时由 endCall 删除。
func (s *instanceState) mediaDownload(ctx context.Context, in mediaDownloadRequest) (*mediaDownloadResponse, error) {
	if !s.mediaCapable {
		return nil, fmt.Errorf("plugin %s lacks media capability", s.plugin)
	}
	u, err := url.Parse(in.URL)
	if err != nil {
		return nil, errors.New("invalid media url")
	}
	if !hostAllowed(u.Hostname(), s.allowedHosts) {
		return nil, fmt.Errorf("host %q not allowed for plugin %s", u.Hostname(), s.plugin)
	}
	start := time.Now()
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return nil, err
	}
	fileName := s.plugin + "-dl-" + hex.EncodeToString(raw[:]) + ".bin"
	hostPath := filepath.Join(s.scratchDir, fileName)
	s.downloads = append(s.downloads, hostPath)

	progress := downloadProgressFrom(ctx)
	onProgress := func(p fetch.Progress) {
		if progress != nil {
			progress(ctx, DownloadProgress{
				Written: p.Written,
				Total:   p.Total,
				Speed:   p.Speed,
				Title:   in.Title,
				Album:   in.Album,
			})
		}
	}

	prefix := ""
	if id, _ := ctx.Value(downloadTrackKey{}).(string); id != "" {
		prefix = "歌曲 " + logging.Field(id) + " "
	}
	entry := s.logger(ctx)
	req := fetch.Request{
		URL:      in.URL,
		FileName: fileName,
		MaxBytes: maxMediaBytes,
		Headers:  in.Headers,
		Policy:   fetch.Policy{ForceMultiThread: true},
		OnRetry: func(n int, elapsed time.Duration, err error) {
			entry.Debugf("%s第%d次下载失败，准备重试：%v (%s)", prefix, n, err, elapsed)
		},
		OnHTTPError: func(host string, status int, ranged bool) {
			action := "下载"
			if ranged {
				action = "分片下载"
			}
			entry.Warnf("%sGET %s %s返回 HTTP %d", prefix, host, action, status)
		},
	}
	if err := s.downloader.DownloadMusic(ctx, req, onProgress); err != nil {
		if errors.Is(err, fetch.ErrTooLarge) {
			return nil, fmt.Errorf("媒体下载超过 %dB 上限", maxMediaBytes)
		}
		// 调用到期后 WASM 可能已关闭，读取诊断由宿主保留。
		if ctx.Err() == context.DeadlineExceeded && errors.Is(err, context.DeadlineExceeded) {
			entry.Warnf("%s媒体下载超时：%v", prefix, err)
		}
		return nil, err
	}

	info, err := os.Stat(hostPath)
	if err != nil {
		return nil, err
	}
	entry.Debugf("%sGET %s 下载完成，%dB (%s)", prefix, u.Host, info.Size(), time.Since(start).Round(time.Millisecond))
	return &mediaDownloadResponse{
		Path: ScratchMount + "/" + fileName,
		Size: info.Size(),
	}, nil
}

type mediaDownloadRequest struct {
	URL     string            `json:"url"`
	Headers map[string]string `json:"headers,omitempty"`
	Title   string            `json:"title,omitempty"`
	Album   string            `json:"album,omitempty"`
}

type mediaDownloadResponse struct {
	Path string `json:"path"`
	Size int64  `json:"size"`
}
