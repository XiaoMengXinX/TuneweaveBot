package fetch

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"time"
)

// ProbeMedia 按下载器的请求策略读取文件头，不跟随重定向。
func (dl *Downloader) ProbeMedia(ctx context.Context, rawURL string) (int, []byte, error) {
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
	resp, err := dl.transport().RoundTrip(req)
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
