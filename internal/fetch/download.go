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
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"golang.org/x/sync/errgroup"
)

const partCount = 4

var errRangeIgnored = errors.New("server ignored range request")

type downloadTask struct {
	client        http.Client
	maxBytes      int64
	get           *http.Request
	file          *os.File
	forceMulti    bool
	onHTTPError   func(host string, status int, ranged bool)
	boundedRanges bool
	rangeRejected bool
	info          fileInfo
	parts         []part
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
		return t.probeRange(ctx)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusPartialContent {
		if resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusMethodNotAllowed || resp.StatusCode == http.StatusNotImplemented {
			return t.probeRange(ctx)
		}
		return fileInfo{}
	}
	validator := responseValidator(resp)
	return fileInfo{
		size: max(resp.ContentLength, 0), multi: resp.ContentLength >= partCount && (t.forceMulti || strings.EqualFold(resp.Header.Get("Accept-Ranges"), "bytes")), validator: validator}
}

// probeRange handles CDNs that reject HEAD while accepting byte-range GETs.
// YouTube's media CDN commonly has this behavior for short-lived playback URLs.
func (t *downloadTask) probeRange(ctx context.Context) fileInfo {
	req := t.get.Clone(ctx)
	req.Header.Set("Range", "bytes=0-0")
	resp, err := t.client.Do(req)
	if err != nil {
		return fileInfo{}
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
		return fileInfo{size: max(resp.ContentLength, 0), validator: responseValidator(resp)}
	case http.StatusPartialContent:
		// Content-Length 只描述探测片段，文件总长由 Content-Range 给出。
		size, ok := probeTotal(resp, 1)
		if !ok {
			return fileInfo{}
		}
		return fileInfo{size: size, multi: size >= partCount, validator: responseValidator(resp)}
	default:
		return fileInfo{}
	}
}

func probeTotal(resp *http.Response, length int64) (int64, bool) {
	values := resp.Header.Values("Content-Range")
	if len(values) != 1 || (resp.ContentLength >= 0 && resp.ContentLength != length) {
		return 0, false
	}
	interval, total, ok := strings.Cut(values[0], "/")
	if !ok || !strings.EqualFold(interval, fmt.Sprintf("bytes 0-%d", length-1)) {
		return 0, false
	}
	if total == "*" {
		return 0, true
	}
	n, err := strconv.ParseUint(total, 10, 63)
	if err != nil || n < uint64(length) {
		return 0, false
	}
	return int64(n), true
}

func responseValidator(resp *http.Response) string {
	validator := resp.Header.Get("ETag")
	if !strings.HasPrefix(validator, `"`) {
		validator = resp.Header.Get("Last-Modified")
	}
	return validator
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
	probeStart := time.Now()
	info := t.probe(ctx)
	if t.rangeRejected {
		info.multi = false
	} else if t.boundedRanges && info.size >= partCount && info.validator != "" {
		info.multi = true
	}
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("探测 %s 文件大小失败：%w (%s)", t.get.URL.Host, err, time.Since(probeStart).Round(time.Millisecond))
	}
	if t.maxBytes > 0 && info.size > t.maxBytes {
		return ErrTooLarge
	}
	transfer := func(info fileInfo) error {
		err := t.transfer(ctx, info, attempt, progress)
		if status, ok := errors.AsType[statusError](err); ok && t.onHTTPError != nil {
			t.onHTTPError(status.host, status.code, info.multi)
		}
		return err
	}
	err := transfer(info)
	if err == errRangeIgnored || (info.multi && hasStatus(err, http.StatusForbidden)) {
		// 有些 CDN 允许读取文件头，却拒绝后续分片。等分片全部退出再从头下载。
		t.rangeRejected = true
		info.multi = false
		err = transfer(info)
	}
	if errors.Is(err, io.ErrUnexpectedEOF) {
		t.boundedRanges = true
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
	if p.end == 0 {
		return t.fetchRange(ctx, p, 0, 0)
	}
	for start := p.start + p.written.Load(); start < p.end; {
		end := p.end
		if t.boundedRanges {
			// 部分 CDN 会在 1 MiB 边界截断跨块请求，重试时让每次请求止于下一个边界。
			const block = 1 << 20
			end = min(end, start-start%block+block)
		}
		if err := t.fetchRange(ctx, p, start, end); err != nil {
			return err
		}
		start = end
	}
	return nil
}

// 只计最后一次 Read 的等待时间，避免把分片写盘时间算进去。
type timedReader struct {
	io.Reader
	wait time.Duration
	read int64
}

func (r *timedReader) Read(buf []byte) (int, error) {
	start := time.Now()
	n, err := r.Reader.Read(buf)
	r.read += int64(n)
	if err != nil {
		r.wait = time.Since(start).Round(time.Millisecond)
	}
	return n, err
}

func (t *downloadTask) fetchRange(ctx context.Context, p *part, start, end int64) error {
	req := t.get.Clone(ctx)
	want := http.StatusOK
	if end != 0 {
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", start, end-1))
		if t.info.validator != "" {
			req.Header.Set("If-Range", t.info.validator)
		}
		want = http.StatusPartialContent
	}
	began := time.Now()
	resp, err := t.client.Do(req)
	if err != nil {
		return fmt.Errorf("%w (请求阶段 %s)", &RequestError{Host: req.URL.Host, Err: err}, time.Since(began).Round(time.Millisecond))
	}
	defer resp.Body.Close()
	if end != 0 && (resp.StatusCode == http.StatusOK || resp.StatusCode == http.StatusRequestedRangeNotSatisfiable) {
		return errRangeIgnored
	}
	if resp.StatusCode != want {
		return statusError{code: resp.StatusCode, host: resp.Request.URL.Host}
	}
	if end != 0 {
		want := fmt.Sprintf("bytes %d-%d/%d", start, end-1, t.info.size)
		if resp.Header.Get("Content-Range") != want {
			return rangeMismatch(resp, want, end-start)
		}
	}
	var body io.Reader = resp.Body
	if end == 0 && t.maxBytes > 0 {
		if resp.ContentLength > t.maxBytes {
			return ErrTooLarge
		}
		body = io.LimitReader(body, t.maxBytes+1)
	}
	reader := &timedReader{Reader: body}
	n, err := io.Copy(p, reader)
	if end == 0 && t.maxBytes > 0 && n > t.maxBytes {
		return ErrTooLarge
	}
	if err != nil && n != reader.read {
		return fmt.Errorf("写入偏移 %d 失败：%w", start+n, err)
	}
	expected := int64(-1)
	if end != 0 {
		expected = end - start
	} else if t.info.size > 0 && t.info.validator != "" && responseValidator(resp) == t.info.validator {
		expected = t.info.size
	}
	if err == nil && expected >= 0 && n != expected {
		if end != 0 {
			p.written.Add(-n)
		}
		err = io.ErrUnexpectedEOF
	}
	if err == nil {
		return nil
	}
	if expected < 0 {
		expected = resp.ContentLength
	}
	progress := fmt.Sprintf("%dB", n)
	if expected >= 0 {
		progress = fmt.Sprintf("%d/%dB", n, expected)
	}
	if end != 0 {
		progress = fmt.Sprintf("bytes=%d-%d, %s", start, end-1, progress)
	}
	stage := "末次读取等待"
	if n == 0 {
		stage = "等待正文首字节"
	}
	host := req.URL.Hostname()
	if resp.Request != nil {
		host = resp.Request.URL.Hostname()
	}
	return fmt.Errorf("GET %s 读取响应体失败：%w (HTTP %d, %s, %s %s, 共 %s)",
		host, BodyReadError{Err: err}, resp.StatusCode, progress, stage, reader.wait, time.Since(began).Round(time.Millisecond))
}
