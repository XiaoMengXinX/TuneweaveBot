// 分片与续传策略改编自 github.com/XiaoMengXinX/SimpleDownloader
// fa61ae8f8717，2026-12-19 修改。GPL-3.0，见仓库根目录 LICENSE。

package fetch

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"sync/atomic"
	"time"

	"golang.org/x/sync/errgroup"
)

const partCount = 4

var errRangeIgnored = errors.New("server ignored range request")

type downloadTask struct {
	client     http.Client
	maxBytes   int64
	get        *http.Request
	file       *os.File
	forceMulti bool
	info       fileInfo
	parts      []part
}

type fileInfo struct {
	size      int64
	multi     bool
	validator string
}

func (t *downloadTask) probe(ctx context.Context) fileInfo {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	req := t.get.Clone(ctx)
	req.Method = http.MethodHead
	resp, err := t.client.Do(req)
	if err != nil {
		return fileInfo{}
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusPartialContent {
		return fileInfo{}
	}
	validator := resp.Header.Get("ETag")
	if !strings.HasPrefix(validator, `"`) {
		validator = resp.Header.Get("Last-Modified")
	}
	return fileInfo{
		size:      max(resp.ContentLength, 0),
		multi:     resp.ContentLength >= partCount && (t.forceMulti || strings.EqualFold(resp.Header.Get("Accept-Ranges"), "bytes")),
		validator: validator,
	}
}

func (t *downloadTask) prepare(info fileInfo) error {
	size := info.size / partCount
	if info.multi && info.validator != "" && info == t.info {
		// 续传回退 1 MiB，小分片回退已写入量的四分之一。
		for i := range t.parts {
			n := t.parts[i].written.Load()
			back := int64(1 << 20)
			if size < back {
				back = n / 4
			}
			t.parts[i].written.Store(max(n-back, 0))
		}
		return nil
	}

	// 单流重试或资源发生变化时，丢弃上次写入的数据。
	if t.parts != nil {
		if err := t.file.Truncate(0); err != nil {
			return err
		}
	}
	t.info = info
	if !info.multi {
		t.parts = []part{{file: t.file}}
		return nil
	}
	t.parts = make([]part, partCount)
	for i := range t.parts {
		start := int64(i) * size
		t.parts[i] = part{file: t.file, start: start, end: start + size}
	}
	t.parts[partCount-1].end = info.size
	return nil
}

func (t *downloadTask) attempt(ctx context.Context, timeout time.Duration, attempt int, progress func(Progress)) error {
	if timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	info := t.probe(ctx)
	if err := ctx.Err(); err != nil {
		return err
	}
	if t.maxBytes > 0 && info.size > t.maxBytes {
		return ErrTooLarge
	}
	err := t.transfer(ctx, info, attempt, progress)
	if err == errRangeIgnored {
		// 服务端忽略 Range 或 If-Range 版本不符，分片全部退出后重新读取整个文件。
		return t.transfer(ctx, fileInfo{}, attempt, progress)
	}
	return err
}

func (t *downloadTask) transfer(ctx context.Context, info fileInfo, attempt int, progress func(Progress)) error {
	if err := t.prepare(info); err != nil {
		return err
	}

	last, then := t.written(), time.Now()
	group, partCtx := errgroup.WithContext(ctx)
	for i := range t.parts {
		group.Go(func() error { return t.fetchPart(partCtx, &t.parts[i]) })
	}
	if progress == nil {
		return group.Wait()
	}
	done := make(chan error, 1)
	go func() { done <- group.Wait() }()
	ticker := time.NewTicker(500 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case err := <-done:
			return err
		case <-ticker.C:
			n, now := t.written(), time.Now()
			if n > 0 && ctx.Err() == nil {
				progress(Progress{
					Attempt: attempt,
					Written: n,
					Total:   info.size,
					Speed:   formatSpeed(n-last, now.Sub(then)),
				})
			}
			last, then = n, now
		}
	}
}

func formatSpeed(bytes int64, elapsed time.Duration) string {
	speed := int64(float64(bytes) / 1024 / elapsed.Seconds())
	if speed > 1024 {
		return fmt.Sprintf("%.2f MB/s", float64(speed)/1024)
	}
	return fmt.Sprintf("%d KB/s", speed)
}

func (t *downloadTask) written() int64 {
	var n int64
	for i := range t.parts {
		n += t.parts[i].written.Load()
	}
	return n
}

type part struct {
	file       *os.File
	start, end int64 // [start, end)，单流下载时 end 为 0
	written    atomic.Int64
}

func (p *part) Write(data []byte) (int, error) {
	offset := p.start + p.written.Load()
	if p.end != 0 && int64(len(data)) > p.end-offset {
		return 0, fmt.Errorf("response exceeds range ending at %d", p.end-1)
	}
	n, err := p.file.WriteAt(data, offset)
	p.written.Add(int64(n))
	return n, err
}

func (t *downloadTask) fetchPart(ctx context.Context, p *part) error {
	req := t.get.Clone(ctx)
	want := http.StatusOK
	start := p.start + p.written.Load()
	if p.end != 0 {
		if start == p.end {
			return nil
		}
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", start, p.end-1))
		if t.info.validator != "" {
			req.Header.Set("If-Range", t.info.validator)
		}
		want = http.StatusPartialContent
	}
	resp, err := t.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if p.end != 0 && resp.StatusCode == http.StatusOK {
		return errRangeIgnored
	}
	if resp.StatusCode != want {
		return fmt.Errorf("unexpected HTTP status: %s", resp.Status)
	}
	if p.end != 0 {
		if value := resp.Header.Get("Content-Range"); value != fmt.Sprintf("bytes %d-%d/%d", start, p.end-1, t.info.size) {
			return fmt.Errorf("unexpected Content-Range: %s", value)
		}
	}
	if p.end == 0 && t.maxBytes > 0 {
		if resp.ContentLength > t.maxBytes {
			return ErrTooLarge
		}
		n, err := io.Copy(p, io.LimitReader(resp.Body, t.maxBytes+1))
		if n > t.maxBytes {
			return ErrTooLarge
		}
		return err
	}
	n, err := io.Copy(p, resp.Body)
	if err != nil {
		return err
	}
	if p.end != 0 && n != p.end-start {
		return fmt.Errorf("incomplete block: expected %d bytes, got %d", p.end-start, n)
	}
	return nil
}
