// Package fetch 下载音乐与文件
package fetch

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

var (
	ErrTooLarge   = errors.New("下载文件过大")
	ErrRefreshURL = errors.New("音频直链返回 HTTP 403，需要重新解析")
)

// Policy 是 provider 提供的下载策略，零值表示使用下载器默认行为。
type Policy struct {
	HostReplace      map[string]string `json:"host_replace,omitempty"`
	ForceHTTPS       bool              `json:"force_https,omitempty"`
	ForceMultiThread bool              `json:"force_multi_thread,omitempty"`
}

// Request 是一次歌曲下载请求。
type Request struct {
	URL         string
	FileName    string // 相对于 savePath 的本地路径
	MaxBytes    int64  // 0 表示不限制
	Headers     map[string]string
	Policy      Policy
	Refresh     *URLRefresh
	OnHTTPError func(host string, status int, ranged bool)
	OnRetry     func(attempt int, elapsed time.Duration, err error)
}

// URLRefresh 允许同一首歌在直链返回 403 且还有重试次数时重新解析一次。
// 收到 ErrRefreshURL 后，使用同一个 URLRefresh 下载新直链。
type URLRefresh struct {
	used int
}

func (r URLRefresh) Used() bool { return r.used > 0 }

type Progress struct {
	Attempt int    // 第几次尝试，从 1 开始
	Written int64  // 已下载字节
	Total   int64  // 文件总大小，服务器未给出时为 0
	Speed   string // 最近 500ms 的速度
}

// 音频与封面使用相同的网络策略，跨任务复用空闲连接。
var downloadTransport = &http.Transport{
	Proxy:                 http.ProxyFromEnvironment,
	DialContext:           NetworkDialer(true),
	TLSHandshakeTimeout:   10 * time.Second,
	ResponseHeaderTimeout: 30 * time.Second,
	IdleConnTimeout:       90 * time.Second,
	MaxIdleConns:          100,
	MaxIdleConnsPerHost:   partCount,
}

// ProxySplit 按每个请求是否走代理选择传输：走代理时拨号目标是管理员配置的代理，
// 用 Proxied；直连（含 NO_PROXY 命中）用 Direct。每次重定向都重新判断。
type ProxySplit struct{ Direct, Proxied *http.Transport }

func (t ProxySplit) RoundTrip(req *http.Request) (*http.Response, error) {
	proxy, err := t.Proxied.Proxy(req)
	if err != nil {
		return nil, err
	}
	if proxy != nil {
		return t.Proxied.RoundTrip(req)
	}
	return t.Direct.RoundTrip(req)
}

var publicDownloadTransport = func() ProxySplit {
	t := downloadTransport.Clone()
	t.Proxy = nil
	t.DialContext = NetworkDialer(false)
	return ProxySplit{Direct: t, Proxied: downloadTransport}
}()

func (dl *Downloader) transport() http.RoundTripper {
	if dl.allowPrivate {
		return downloadTransport
	}
	return publicDownloadTransport
}

type Downloader struct {
	allowPrivate bool
	savePath     string
	timeout      time.Duration
	retries      int
}

func New(savePath string, timeout time.Duration, retries int, allowPrivate bool) *Downloader {
	return &Downloader{allowPrivate: allowPrivate, savePath: savePath, timeout: timeout, retries: retries}
}

// DownloadFile 下载单个文件（如封面）到 savePath，不重试。
func (dl *Downloader) DownloadFile(ctx context.Context, req Request) error {
	return dl.download(ctx, req, 0, nil)
}

// DownloadCover 在同一超时预算内最多补一次下载。高清图不存在时改用原图。
func (dl *Downloader) DownloadCover(ctx context.Context, primary, fallback, name string, maxBytes int64) error {
	if dl.timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, dl.timeout)
		defer cancel()
	}
	req := Request{URL: primary, FileName: name, MaxBytes: maxBytes}
	err := dl.DownloadFile(ctx, req)
	if err == nil || ctx.Err() != nil {
		return err
	}
	if hasStatus(err, http.StatusNotFound) {
		if fallback == "" || fallback == primary {
			return err
		}
		req.URL = fallback
	} else if !transientCoverError(err) {
		return err
	}
	return dl.DownloadFile(ctx, req)
}

func transientCoverError(err error) bool {
	e, ok := errors.AsType[net.Error](err)
	return (ok && e.Timeout()) || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, syscall.ECONNRESET)
}

// DownloadMusic 下载歌曲，失败时按 retries 重试并复用已下载的分片。
func (dl *Downloader) DownloadMusic(ctx context.Context, req Request, progress func(Progress)) error {
	return dl.download(ctx, req, dl.retries, progress)
}

func (req Request) httpRequest(ctx context.Context) (*http.Request, error) {
	get, err := http.NewRequestWithContext(ctx, http.MethodGet, req.URL, nil)
	if err != nil {
		return nil, errInvalidAddress
	}
	for old, replacement := range req.Policy.HostReplace {
		get.URL.Host = strings.ReplaceAll(get.URL.Host, old, replacement)
	}
	get.Host = get.URL.Host
	if req.Policy.ForceHTTPS {
		get.URL.Scheme = "https"
	}
	get.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/107.0.0.0 Safari/537.36")
	for key, value := range req.Headers {
		switch http.CanonicalHeaderKey(key) {
		case "Host", "User-Agent":
			continue
		}
		get.Header.Set(key, value)
	}
	return get, nil
}

func (dl *Downloader) checkRedirect(next *http.Request, via []*http.Request) error {
	if len(via) >= 10 {
		return errTooManyRedirects
	}
	return ValidateURL(next.Context(), next.URL.String(), dl.allowPrivate)
}

func (dl *Downloader) download(ctx context.Context, req Request, retries int, progress func(Progress)) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	name := filepath.Clean(req.FileName)
	if !filepath.IsLocal(req.FileName) || name == "." {
		return fmt.Errorf("下载路径无效: %q", req.FileName)
	}
	get, err := req.httpRequest(ctx)
	if err != nil {
		return err
	}
	if err := ValidateURL(ctx, get.URL.String(), dl.allowPrivate); err != nil {
		return err
	}
	root, err := os.OpenRoot(dl.savePath)
	if err != nil {
		return err
	}
	defer root.Close()
	dir := filepath.Dir(name)
	if err := root.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp := filepath.Join(dir, ".download-"+rand.Text())
	file, err := root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	defer root.Remove(tmp)

	task := downloadTask{
		client: http.Client{Transport: dl.transport(), CheckRedirect: func(next *http.Request, via []*http.Request) error {
			if req.Policy.ForceHTTPS && next.URL.Scheme != "https" {
				return errInsecureRedirect
			}
			return dl.checkRedirect(next, via)
		}},
		get:         get,
		file:        file,
		forceMulti:  req.Policy.ForceMultiThread,
		onHTTPError: req.OnHTTPError,
		maxBytes:    req.MaxBytes,
	}
	attempt := 1
	if req.Refresh != nil {
		attempt += req.Refresh.used
	}
	var elapsed time.Duration
	for ; ; attempt++ {
		began := time.Now()
		err = task.attempt(ctx, dl.timeout, attempt, progress)
		elapsed = time.Since(began).Round(time.Millisecond)
		if err == nil || err == ErrTooLarge || ctx.Err() != nil || attempt > retries {
			break
		}
		if req.Refresh != nil && hasStatus(err, http.StatusForbidden) {
			if req.Refresh.used == 0 {
				req.Refresh.used = attempt
				err = ErrRefreshURL
			}
			break
		}
		if req.OnRetry != nil {
			req.OnRetry(attempt, elapsed, err)
		}
	}
	closeErr := file.Close()
	if ctx.Err() != nil && !errors.Is(err, ctx.Err()) {
		return ctx.Err()
	}
	if err != nil {
		if attempt > 1 && err != ErrTooLarge && err != ErrRefreshURL {
			return fmt.Errorf("第%d次尝试，%w (本次 %s)", attempt, err, elapsed)
		}
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	return root.Rename(tmp, name)
}
