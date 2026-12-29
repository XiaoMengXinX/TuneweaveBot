package fetch

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"
)

// ProbeMedia 读取文件头。调用方按插件的探测权限检查初始地址和每次跳转。
func (dl *Downloader) ProbeMedia(ctx context.Context, rawURL string, allowRedirect func(*url.URL) bool, onRedirect func(string)) (int, []byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := ValidateURL(ctx, rawURL, dl.allowPrivate); err != nil {
		return 0, nil, err
	}
	req, err := (Request{URL: rawURL}).httpRequest(ctx)
	if err != nil {
		return 0, nil, err
	}
	const size = 64
	req.Header.Set("Range", fmt.Sprintf("bytes=0-%d", size-1))
	client := http.Client{Transport: dl.transport(), CheckRedirect: func(next *http.Request, via []*http.Request) error {
		if !allowRedirect(next.URL) {
			return errors.New("媒体探测重定向目标不在允许范围内")
		}
		if err := dl.checkRedirect(next, via); err != nil {
			return err
		}
		// 默认 Referer 会携带上一跳的签名路径和参数。
		next.Header.Del("Referer")
		if onRedirect != nil {
			onRedirect(next.URL.Host)
		}
		return nil
	}}
	resp, err := client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusPartialContent && resp.StatusCode != http.StatusOK {
		return resp.StatusCode, nil, nil
	}
	if resp.StatusCode == http.StatusPartialContent {
		if _, ok := probeTotal(resp, size); !ok {
			return 0, nil, rangeMismatch(resp, fmt.Sprintf("bytes 0-%d/总长度", size-1), size)
		}
	}
	prefix := make([]byte, size)
	if _, err := io.ReadFull(resp.Body, prefix); err != nil {
		return 0, nil, err
	}
	return resp.StatusCode, prefix, nil
}
