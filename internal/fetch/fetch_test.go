package fetch

import (
	"context"
	"crypto/md5"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"testing/iotest"
	"testing/synctest"
	"time"
)

func TestVerifyMD5(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "a.mp3")
	if err := os.WriteFile(path, []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}
	sum := md5.Sum([]byte("hello"))
	want := hex.EncodeToString(sum[:])

	if err := VerifyMD5(path, want); err != nil {
		t.Errorf("md5 一致应通过: %v", err)
	}
	if err := VerifyMD5(path, "deadbeef"); err != ErrMD5Failed {
		t.Errorf("md5 不一致应返回 ErrMD5Failed, got %v", err)
	}
	if err := VerifyMD5(filepath.Join(dir, "missing"), want); err == nil {
		t.Error("文件不存在应报错")
	}
}

func TestDownloadFile(t *testing.T) {
	var connections atomic.Int32
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("file-content"))
	}))
	srv.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateNew {
			connections.Add(1)
		}
	}
	srv.Start()
	defer srv.Close()

	dir := t.TempDir()
	dl := New(dir, 10*time.Second, 0, true)
	name := filepath.Join("song-123", "cover.jpg")
	if err := dl.DownloadFile(t.Context(), Request{URL: srv.URL + "/cover.jpg", FileName: name}); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil || string(data) != "file-content" {
		t.Errorf("下载内容错误: %q %v", data, err)
	}
	if err := dl.DownloadFile(t.Context(), Request{URL: srv.URL + "/second", FileName: "second"}); err != nil {
		t.Fatal(err)
	}
	if connections.Load() != 1 {
		t.Errorf("two downloads opened %d connections", connections.Load())
	}
}

func TestDownloadMusicRetrySucceeds(t *testing.T) {
	for _, retries := range []int{1, 2, 3} {
		t.Run(fmt.Sprintf("retries=%d", retries), func(t *testing.T) {
			var attempts atomic.Int32
			const data = "music-data-0123456789"
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodHead {
					attempts.Add(1)
				} else if r.Header.Get("Range") == "" {
					t.Error("服务端支持 Range 时应自动分片")
				} else if attempts.Load() <= int32(retries) {
					w.WriteHeader(http.StatusInternalServerError)
					return
				}
				http.ServeContent(w, r, "song.mp3", time.Time{}, strings.NewReader(data))
			}))
			defer srv.Close()

			dir := t.TempDir()
			dl := New(dir, 10*time.Second, retries, true)
			err := dl.DownloadMusic(t.Context(), Request{URL: srv.URL + "/song.mp3", FileName: "song.mp3"}, nil)
			if err != nil {
				t.Fatalf("重试后应成功: %v", err)
			}
			if got := attempts.Load(); got != int32(retries+1) {
				t.Errorf("尝试次数错误: got %d, want %d", got, retries+1)
			}
			got, err := os.ReadFile(filepath.Join(dir, "song.mp3"))
			if err != nil || string(got) != data {
				t.Errorf("下载内容错误: %q %v", got, err)
			}
		})
	}
}

func TestDownloadMusicAllFail(t *testing.T) {
	var heads, gets atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodHead:
			heads.Add(1)
		case http.MethodGet:
			gets.Add(1)
		default:
			t.Errorf("意外的请求方法: %s", r.Method)
		}
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()

	dir := t.TempDir()
	const retries = 2
	dl := New(dir, 10*time.Second, retries, true)
	err := dl.DownloadMusic(context.Background(), Request{URL: srv.URL + "/song.mp3", FileName: "song.mp3", Policy: Policy{ForceMultiThread: true}}, func(Progress) {})
	if err == nil || !strings.Contains(err.Error(), "unexpected HTTP status: 500") {
		t.Fatalf("全部失败应返回 HTTP 500 错误, got %v", err)
	}
	if got := heads.Load(); got != retries+1 {
		t.Errorf("HEAD 次数错误: got %d, want %d", got, retries+1)
	}
	if got := gets.Load(); got != retries+1 {
		t.Errorf("HTTP 500 GET 次数错误: got %d, want %d", got, retries+1)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Errorf("失败后临时文件应清理, 残留 %d 个", len(entries))
	}
}

func TestDownloadMusicFallsBackToRangeWhenHeadIsForbidden(t *testing.T) {
	const data = "range-fallback-music"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodHead {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		if r.Header.Get("Range") == "" {
			t.Error("download should retain Range after HEAD fallback")
			w.WriteHeader(http.StatusForbidden)
			return
		}
		http.ServeContent(w, r, "song.mp3", time.Time{}, strings.NewReader(data))
	}))
	defer srv.Close()

	dir := t.TempDir()
	dl := New(dir, 10*time.Second, 0, true)
	if err := dl.DownloadMusic(t.Context(), Request{URL: srv.URL + "/song", FileName: "song"}, nil); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(dir, "song"))
	if err != nil || string(got) != data {
		t.Fatalf("downloaded content = %q, err = %v", got, err)
	}
}

func TestDownloadMusicUnknownRangeTotal(t *testing.T) {
	const data = "complete song"
	for _, tc := range []struct {
		name   string
		ranges []string
		body   string
	}{
		{"unknown", []string{"bytes 0-0/*"}, "a"},
		{"missing", nil, "a"},
		{"conflicting", []string{"bytes 0-0/42", "bytes 0-0/43"}, "a"},
		{"wrong unit", []string{"items 0-0/42"}, "a"},
		{"wrong start", []string{"bytes 1-1/42"}, "a"},
		{"wrong end", []string{"bytes 0-1/42"}, "a"},
		{"unsatisfied", []string{"bytes */42"}, "a"},
		{"signed total", []string{"bytes 0-0/+42"}, "a"},
		{"overflow", []string{"bytes 0-0/9223372036854775808"}, "a"},
		{"length mismatch", []string{"bytes 0-0/42"}, "ab"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var probes atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodHead {
					w.WriteHeader(http.StatusMethodNotAllowed)
					return
				}
				w.Header().Set("ETag", `"v1"`)
				switch r.Header.Get("Range") {
				case "bytes=0-0":
					probes.Add(1)
					for _, value := range tc.ranges {
						w.Header().Add("Content-Range", value)
					}
					w.WriteHeader(http.StatusPartialContent)
					_, _ = w.Write([]byte(tc.body))
				case "":
					_, _ = w.Write([]byte(data))
				default:
					t.Errorf("unexpected Range: %q", r.Header.Get("Range"))
					w.WriteHeader(http.StatusBadRequest)
				}
			}))
			defer srv.Close()

			dir := t.TempDir()
			req := Request{URL: srv.URL, FileName: "song", MaxBytes: int64(len(data))}
			if err := New(dir, time.Second, 0, true).DownloadMusic(t.Context(), req, nil); err != nil {
				t.Fatal(err)
			}
			got, err := os.ReadFile(filepath.Join(dir, req.FileName))
			if probes.Load() != 1 || err != nil || string(got) != data {
				t.Fatalf("probes = %d, content = %q, err = %v", probes.Load(), got, err)
			}
		})
	}
}

func TestDownloadMusicIgnoredRangeProbeSizeLimit(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodHead {
			w.WriteHeader(http.StatusNotImplemented)
			return
		}
		if r.Header.Get("Range") != "bytes=0-0" {
			t.Error("oversized response should stop the download at the probe")
		}
		_, _ = w.Write([]byte("complete song"))
	}))
	defer srv.Close()

	req := Request{URL: srv.URL, FileName: "song", MaxBytes: 4}
	if err := New(t.TempDir(), time.Second, 0, true).DownloadMusic(t.Context(), req, nil); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("expected ErrTooLarge, got %v", err)
	}
}

func TestDownloadMusicContextCancel(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	var gets atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodHead:
			// HEAD 立即返回，1 字节长度避免启动多个分段 GET
			w.Header().Set("Content-Length", "1")
		case http.MethodGet:
			if gets.Add(1) == 1 {
				close(started)
			}
			select {
			case <-r.Context().Done():
			case <-release:
			}
		default:
			t.Errorf("意外的请求方法: %s", r.Method)
		}
	}))
	defer srv.Close()
	defer close(release)

	dir := t.TempDir()
	dl := New(dir, 10*time.Second, 3, true)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	go func() {
		select {
		case <-started:
			cancel()
		case <-ctx.Done():
		}
	}()
	if err := dl.DownloadMusic(ctx, Request{URL: srv.URL + "/song.mp3", FileName: "song.mp3", Policy: Policy{ForceMultiThread: true}}, func(Progress) {}); !errors.Is(err, context.Canceled) {
		t.Fatalf("GET 开始后取消应返回 context.Canceled, got %v", err)
	}
	if got := gets.Load(); got != 1 {
		t.Errorf("取消后不应重试 GET: got %d, want 1", got)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Errorf("取消后临时文件应清理, 残留 %d 个", len(entries))
	}
}

// 服务器不返回 Content-Length 时，进度里的总大小为 0 而不是负数。
func TestDownloadMusicUnknownSize(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodHead {
			return
		}
		flusher := w.(http.Flusher)
		for range 4 {
			_, _ = w.Write([]byte("chunk-of-music-data"))
			flusher.Flush() // 分块传输，响应不带 Content-Length
			time.Sleep(300 * time.Millisecond)
		}
	}))
	defer srv.Close()

	var reports []Progress
	dl := New(t.TempDir(), 10*time.Second, 0, true)
	if err := dl.DownloadMusic(context.Background(), Request{URL: srv.URL + "/song.mp3", FileName: "song.mp3"}, func(p Progress) {
		reports = append(reports, p)
	}); err != nil {
		t.Fatal(err)
	}
	if len(reports) == 0 {
		t.Fatal("应至少报告一次进度")
	}
	for _, p := range reports {
		if p.Total != 0 || p.Written <= 0 {
			t.Errorf("大小未知时的进度 = %+v, want Total 0", p)
		}
	}
}

func TestDownloadLocalPath(t *testing.T) {
	dir, outside := t.TempDir(), t.TempDir()
	if err := os.Symlink(outside, filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("路径非法时收到 %s 请求", r.Method)
	}))
	defer srv.Close()
	dl := New(dir, time.Second, 0, true)
	for _, path := range []string{"", ".", "../outside", filepath.Join(outside, "file"), "link/file"} {
		if err := dl.DownloadFile(t.Context(), Request{URL: srv.URL, FileName: path}); err == nil {
			t.Errorf("DownloadFile 接受了路径 %q", path)
		}
		if err := dl.DownloadMusic(t.Context(), Request{URL: srv.URL, FileName: path}, nil); err == nil {
			t.Errorf("DownloadMusic 接受了路径 %q", path)
		}
	}
	if entries, err := os.ReadDir(outside); err != nil || len(entries) != 0 {
		t.Fatalf("savePath 外的文件 = %v, err = %v", entries, err)
	}
}

func TestDownloadFileCancelDuringHead(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var heads atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodHead {
			t.Errorf("取消后收到 %s 请求", r.Method)
			return
		}
		heads.Add(1)
		cancel()
		select {
		case <-r.Context().Done():
		case <-time.After(2 * time.Second):
			t.Error("取消未传递给 HEAD")
		}
	}))
	defer srv.Close()
	dir := t.TempDir()
	dl := New(dir, 0, 3, true)
	if err := dl.DownloadFile(ctx, Request{URL: srv.URL, FileName: "cover"}); !errors.Is(err, context.Canceled) {
		t.Fatalf("下载取消返回 %v", err)
	}
	if err := dl.DownloadFile(ctx, Request{URL: srv.URL, FileName: "cover"}); !errors.Is(err, context.Canceled) {
		t.Fatalf("已取消的 context 返回 %v", err)
	}
	if heads.Load() != 1 {
		t.Fatalf("HEAD 次数 = %d", heads.Load())
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
		t.Fatalf("取消后目录 = %v, err = %v", entries, err)
	}
}

func TestDownloadMusicRetryVerifiesTLS(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("未受信的 TLS 服务收到 %s 请求", r.Method)
	}))
	defer srv.Close()
	dl := New(t.TempDir(), 5*time.Second, 1, true)
	err := dl.DownloadMusic(t.Context(), Request{
		URL:      strings.Replace(srv.URL, "https:", "http:", 1),
		FileName: "song",
		Policy:   Policy{ForceHTTPS: true},
	}, nil)
	var unknown x509.UnknownAuthorityError
	if !errors.As(err, &unknown) {
		t.Fatalf("重试应返回证书验证错误，得到 %v", err)
	}
}

func TestDownloadMusicResume(t *testing.T) {
	const data = "0123456789abcdefghijklmnopqrstuvwxyzABCDE"
	var heads, started atomic.Int32
	ready := make(chan struct{})
	var resumed atomic.Bool
	reported := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.RequestURI() != "/song%2Fid?key=a%2Bb" || r.Header.Get("X-Test") != "test" || r.Host == "ignored" || r.UserAgent() == "ignored" {
			t.Errorf("请求信息错误: %s %s %v", r.Host, r.URL, r.Header)
		}
		if r.Method == http.MethodHead {
			w.Header().Set("ETag", `"version1"`)
			heads.Add(1)
			w.Header().Set("Content-Length", strconv.Itoa(len(data)))
			return
		}
		if r.Header.Get("If-Range") != `"version1"` {
			t.Error("missing If-Range")
		}
		var start, end int
		if _, err := fmt.Sscanf(r.Header.Get("Range"), "bytes=%d-%d", &start, &end); err != nil {
			t.Errorf("Range = %q", r.Header.Get("Range"))
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(data)))
		w.Header().Set("Content-Length", strconv.Itoa(end-start+1))
		w.WriteHeader(http.StatusPartialContent)
		if heads.Load() == 1 {
			if started.Add(1) == 4 {
				close(ready)
			}
			if start == 0 {
				select {
				case <-ready:
					_, _ = w.Write([]byte(data[:8]))
				case <-r.Context().Done():
				}
				return
			}
			w.(http.Flusher).Flush()
			<-r.Context().Done()
			return
		}
		if end == 9 {
			if start != 6 {
				t.Errorf("续传 Range = %s", r.Header.Get("Range"))
			}
			resumed.Store(true)
			select {
			case <-reported:
			case <-r.Context().Done():
				return
			}
		}
		_, _ = w.Write([]byte(data[start : end+1]))
	}))
	defer srv.Close()

	dir := t.TempDir()
	name := filepath.Join("song-123", "audio")
	req := Request{
		URL:      "http://source.invalid/song%2Fid?key=a%2Bb",
		FileName: name,
		Headers:  map[string]string{"X-Test": "test", "Host": "ignored", "User-Agent": "ignored"},
		Policy: Policy{
			HostReplace:      map[string]string{"source.invalid": srv.Listener.Addr().String()},
			ForceMultiThread: true,
		},
	}
	onProgress := func(p Progress) {
		if p.Attempt == 2 {
			if p.Written < 6 || p.Written > int64(len(data)) || p.Total != int64(len(data)) || p.Speed == "" {
				t.Errorf("续传进度 = %+v", p)
			}
			select {
			case <-reported:
			default:
				close(reported)
			}
		}
	}
	if err := New(dir, 5*time.Second, 1, true).DownloadMusic(t.Context(), req, onProgress); err != nil {
		t.Fatal(err)
	}
	if !resumed.Load() {
		t.Fatal("未续传首个分片")
	}
	if got, err := os.ReadFile(filepath.Join(dir, name)); err != nil || string(got) != data {
		t.Fatalf("下载内容 = %q, err = %v", got, err)
	}
}

func TestDownloadSizeLimit(t *testing.T) {
	for _, known := range []bool{true, false} {
		t.Run(fmt.Sprint(known), func(t *testing.T) {
			var gets atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodHead {
					if known {
						w.Header().Set("Content-Length", "5")
					}
					return
				}
				gets.Add(1)
				w.(http.Flusher).Flush()
				_, _ = w.Write([]byte("12345"))
			}))
			defer srv.Close()
			dir := t.TempDir()
			dl := New(dir, 0, 3, true)
			req := Request{FileName: "song", URL: srv.URL, MaxBytes: 4}
			if err := dl.DownloadMusic(t.Context(), req, nil); !errors.Is(err, ErrTooLarge) {
				t.Fatal(err)
			}
			if known && gets.Load() != 0 || !known && gets.Load() != 1 {
				t.Errorf("GET count = %d", gets.Load())
			}
			if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
				t.Fatalf("files: %v, %v", entries, err)
			}
			req.MaxBytes = 5
			if err := dl.DownloadMusic(t.Context(), req, nil); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestDownloadRangeResponse(t *testing.T) {
	for _, mode := range []string{"ignored", "forbidden later range", "invalid Content-Range"} {
		t.Run(mode, func(t *testing.T) {
			const data = "0123456789abcdef"
			var rejected atomic.Bool
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if mode == "forbidden later range" {
					if r.Header.Get("Range") == "bytes=12-15" {
						rejected.Store(true)
						w.WriteHeader(http.StatusForbidden)
						return
					}
					http.ServeContent(w, r, "song", time.Time{}, strings.NewReader(data))
					return
				}
				if r.Header.Get("Range") != "" && mode == "invalid Content-Range" {
					w.Header().Set("Content-Range", "bytes 1-4/16")
					w.WriteHeader(http.StatusPartialContent)
					_, _ = w.Write([]byte("xxxx"))
					return
				}
				w.Header().Set("Content-Length", "16")
				_, _ = w.Write([]byte(data))
			}))
			defer srv.Close()
			dir := t.TempDir()
			req := Request{FileName: "song", URL: srv.URL, Policy: Policy{ForceMultiThread: true}}
			var reports int
			req.OnHTTPError = func(host string, status int, ranged bool) {
				reports++
				if host != srv.Listener.Addr().String() || status != 403 || !ranged {
					t.Errorf("unexpected HTTP error: %s %d ranged=%v", host, status, ranged)
				}
			}
			err := New(dir, time.Second, 0, true).DownloadMusic(t.Context(), req, nil)
			if mode == "forbidden later range" && reports != 1 {
				t.Errorf("HTTP reports = %d", reports)
			}
			got, readErr := os.ReadFile(filepath.Join(dir, "song"))
			if mode == "forbidden later range" && !rejected.Load() {
				t.Fatal("last range was not requested")
			}
			if mode != "invalid Content-Range" {
				if err != nil || string(got) != data {
					t.Fatalf("single stream fallback: %q, %v", got, err)
				}
			} else if !errors.Is(err, errInvalidRange) || !strings.Contains(err.Error(), "预期 bytes ") || !strings.Contains(err.Error(), "实际 bytes 1-4/16") || !os.IsNotExist(readErr) {
				t.Fatalf("invalid range: %q, %v", got, err)
			}
		})
	}
}

func TestDownloadValidatesReplacement(t *testing.T) {
	req := Request{URL: "https://source.invalid/audio", FileName: "audio", Policy: Policy{HostReplace: map[string]string{"source.invalid": "127.0.0.1"}}}
	err := New(t.TempDir(), time.Second, 0, false).DownloadMusic(t.Context(), req, nil)
	if err == nil || !strings.Contains(err.Error(), "私网地址") {
		t.Fatalf("host replacement: %v", err)
	}
}

func TestDownloadTruncatedAtBlockBoundary(t *testing.T) {
	const block = 1 << 20
	data := strings.Repeat("sample", block) + "tail"
	var ranged atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("ETag", `"song"`)
		w.Header().Set("Content-Length", strconv.Itoa(len(data)))
		if r.Method == http.MethodHead {
			return
		}
		if r.Header.Get("Range") == "" {
			_, _ = w.Write([]byte(data[:block]))
			return
		}
		ranged.Store(true)
		var start, end int
		if _, err := fmt.Sscanf(r.Header.Get("Range"), "bytes=%d-%d", &start, &end); err != nil ||
			start/block != end/block || r.Header.Get("If-Range") != `"song"` {
			t.Errorf("invalid retry: %v", r.Header)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.Header().Del("Content-Length")
		http.ServeContent(w, r, "audio", time.Time{}, strings.NewReader(data))
	}))
	defer srv.Close()
	dir := t.TempDir()
	err := New(dir, 5*time.Second, 1, true).DownloadMusic(t.Context(), Request{
		URL: srv.URL, FileName: "song", MaxBytes: int64(len(data)),
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(filepath.Join(dir, "song")); err != nil || !ranged.Load() || string(got) != data {
		t.Fatalf("incomplete song: %d bytes, %v", len(got), err)
	}
}

func TestDownloadShortChunkedBodyThenRangeRejected(t *testing.T) {
	const data = "complete audio"
	var streams atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("ETag", `"v1"`)
		if r.Method == http.MethodHead {
			w.Header().Set("Content-Length", strconv.Itoa(len(data)))
			return
		}
		if r.Header.Get("Range") != "" {
			w.WriteHeader(http.StatusRequestedRangeNotSatisfiable)
			return
		}
		w.(http.Flusher).Flush()
		if streams.Add(1) == 1 {
			_, _ = w.Write([]byte(data[:3]))
			return
		}
		_, _ = w.Write([]byte(data))
	}))
	defer srv.Close()
	dir := t.TempDir()
	err := New(dir, time.Second, 1, true).DownloadMusic(t.Context(), Request{URL: srv.URL, FileName: "song"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(filepath.Join(dir, "song")); err != nil || string(got) != data {
		t.Fatalf("got %q, %v", got, err)
	}
}

func TestPrivateAddr(t *testing.T) {
	for addr, want := range map[string]bool{
		"127.0.0.1": true, "10.1.2.3": true, "169.254.169.254": true, "100.100.100.200": true,
		"100.63.255.255": false, "100.128.0.1": false, "1.1.1.1": false,
	} {
		if got := isPrivateAddr(netip.MustParseAddr(addr)); got != want {
			t.Errorf("isPrivateAddr(%s) = %v", addr, got)
		}
	}
}

func TestDownloadCover(t *testing.T) {
	for _, tc := range []struct {
		name, fallback, wantPaths string
		status                    int
		wantErr                   bool
	}{
		{"original size", "/500", "/1200 /500", 404, false},
		{"no fallback", "", "/1200", 404, true},
		{"same URL", "/1200", "/1200", 404, true},
		{"truncated", "/500", "/1200 /1200", 200, false},
		{"forbidden", "/500", "/1200", 403, true},
		{"oversized original", "/large", "/1200 /large", 404, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			paths := strings.Fields(tc.wantPaths)
			var gets atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodHead {
					return
				}
				n := int(gets.Add(1))
				if n > len(paths) || r.URL.Path != paths[n-1] {
					t.Errorf("unexpected GET %d %s", n, r.URL.Path)
				}
				if n == 1 {
					if tc.status == 200 {
						w.Header().Set("Content-Length", "8")
					}
					w.WriteHeader(tc.status)
					_, _ = w.Write([]byte("bad"))
					return
				}
				if r.URL.Path == "/large" {
					_, _ = w.Write([]byte("too large"))
					return
				}
				_, _ = w.Write([]byte("picture"))
			}))
			defer srv.Close()
			dir := t.TempDir()
			fallback := tc.fallback
			if fallback != "" {
				fallback = srv.URL + fallback
			}
			err := New(dir, time.Second, 3, true).DownloadCover(t.Context(), srv.URL+"/1200", fallback, "cover", 8)
			if (err != nil) != tc.wantErr {
				t.Fatalf("DownloadCover error = %v", err)
			}
			if int(gets.Load()) != len(paths) {
				t.Errorf("GET count = %d, want %d", gets.Load(), len(paths))
			}
			data, readErr := os.ReadFile(filepath.Join(dir, "cover"))
			if tc.wantErr && !os.IsNotExist(readErr) || !tc.wantErr && string(data) != "picture" {
				t.Errorf("cover = %q, %v", data, readErr)
			}
		})
	}
}

func TestDownloadURLPrivacy(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Location", "/%zz?sig=private")
		w.WriteHeader(http.StatusFound)
	}))
	defer srv.Close()
	dl := New(t.TempDir(), time.Second, 0, true)
	for _, raw := range []string{srv.URL + "/%zz?sig=private", srv.URL + "/media?sig=private"} {
		err := dl.DownloadMusic(t.Context(), Request{URL: raw, FileName: "song"}, nil)
		if err == nil || strings.Contains(err.Error(), "private") {
			t.Errorf("download should omit URL secrets, got %v", err)
		}
	}
}

func TestHTTPErrorReason(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want string
	}{
		{&net.DNSError{IsNotFound: true, Name: "cdn.example", Err: "no such host"}, "lookup cdn.example: no such host"},
		{&tls.CertificateVerificationError{Err: x509.UnknownAuthorityError{}}, "x509: certificate signed by unknown authority"},
		{&tls.CertificateVerificationError{Err: x509.CertificateInvalidError{Reason: x509.Expired}}, "x509: certificate has expired or is not yet valid"},
		{&tls.CertificateVerificationError{Err: x509.HostnameError{Host: "hidden"}}, "x509: certificate hostname mismatch"},
		{&os.PathError{Path: "hidden", Err: syscall.EACCES}, syscall.EACCES.Error()},
		{errInvalidRange, errInvalidRange.Error()},
		{http.ErrBodyReadAfterClose, http.ErrBodyReadAfterClose.Error()},
	} {
		if got := HTTPErrorReason(tc.err); got != tc.want {
			t.Errorf("%T: got %q, want %q", tc.err, got, tc.want)
		}
	}
}

func TestHTTPDiagnosticDetail(t *testing.T) {
	for _, msg := range []string{`malformed HTTP response "private"`, `net/http: HTTP/1.x transport connection broken: malformed MIME header line: "private"`} {
		if got := HTTPErrorReason(errors.New(msg)); strings.Contains(got, "private") || !strings.Contains(got, "malformed") {
			t.Fatal(got)
		}
	}
	err := &net.OpError{Op: "read", Net: "tcp", Addr: &net.TCPAddr{IP: net.IPv4(192, 0, 2, 1), Port: 443}, Err: syscall.ECONNRESET}
	if got := HTTPErrorReason(err); got != err.Error() {
		t.Fatal(got)
	}
	resp := &http.Response{Header: http.Header{"Content-Range": {"bytes 4-6/100", "token=private"}}, ContentLength: 3}
	got := HTTPErrorReason(rangeMismatch(resp, "bytes 0-41/100", 42))
	if !strings.Contains(got, "实际 bytes 4-6/100") || !strings.Contains(got, "Content-Length 预期 42，实际 3") || strings.Contains(got, "private") {
		t.Fatal(got)
	}
}

func TestRedirectErrorReason(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Location", "/again?sig=hidden")
		w.WriteHeader(http.StatusFound)
	}))
	defer srv.Close()
	err := New(t.TempDir(), time.Second, 0, true).DownloadFile(t.Context(), Request{URL: srv.URL, FileName: "img"})
	if err == nil || !strings.Contains(err.Error(), "10 redirects") || strings.Contains(err.Error(), "hidden") || !strings.Contains(HTTPErrorReason(err), "10 redirects") {
		t.Fatalf("redirect error = %v", err)
	}
	if got := HTTPErrorReason(fmt.Errorf("copy: %w", &http.ProtocolError{ErrorString: "bad chunk size"})); got != "copy: bad chunk size" {
		t.Fatalf("wrapped error = %q", got)
	}
}

func TestForbiddenRangeAndFullDownload(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodHead {
			w.Header().Set("Content-Length", "16")
			w.Header().Set("Accept-Ranges", "bytes")
			return
		}
		w.WriteHeader(http.StatusForbidden)
	}))
	defer srv.Close()
	var modes []bool
	req := Request{URL: srv.URL, FileName: "song", Refresh: &URLRefresh{}, OnHTTPError: func(host string, status int, ranged bool) {
		if status != http.StatusForbidden {
			t.Errorf("status = %d", status)
		}
		modes = append(modes, ranged)
	}}
	err := New(t.TempDir(), time.Second, 1, true).DownloadMusic(t.Context(), req, nil)
	if !errors.Is(err, ErrRefreshURL) || len(modes) != 2 || !modes[0] || modes[1] {
		t.Fatalf("ranged = %v, error = %v", modes, err)
	}
}

type coverTransport func(*http.Request) (*http.Response, error)

func (f coverTransport) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func TestDownloadTimeoutDetail(t *testing.T) {
	dir := t.TempDir()
	synctest.Test(t, func(t *testing.T) {
		original := downloadTransport
		defer func() { downloadTransport = original }()
		downloadTransport = &http.Transport{}
		gets := 0
		downloadTransport.RegisterProtocol("http", coverTransport(func(r *http.Request) (*http.Response, error) {
			if r.Method == http.MethodHead {
				return &http.Response{StatusCode: 200, Body: http.NoBody}, nil
			}
			gets++
			time.Sleep(time.Second)
			body, writer := io.Pipe()
			first := gets == 1
			go func() {
				if !first {
					time.Sleep(time.Second)
					_, _ = io.WriteString(writer, "abc")
				}
				<-r.Context().Done()
				writer.CloseWithError(r.Context().Err())
			}()
			return &http.Response{StatusCode: 200, Body: body, ContentLength: 42}, nil
		}))
		retries := 0
		req := Request{URL: "http://cdn.example/audio?sig=private", FileName: "song",
			OnRetry: func(attempt int, elapsed time.Duration, err error) {
				retries++
				if attempt != 1 || elapsed != 5*time.Second || !strings.Contains(err.Error(), "0/42B, 等待正文首字节 4s") {
					t.Errorf("retry: %d %s %v", attempt, elapsed, err)
				}
			}}
		err := New(dir, 5*time.Second, 1, true).DownloadMusic(t.Context(), req, nil)
		if !errors.Is(err, context.DeadlineExceeded) || retries != 1 || gets != 2 {
			t.Fatalf("GETs=%d retries=%d err=%v", gets, retries, err)
		}
		if !strings.HasPrefix(err.Error(), "第2次尝试，GET cdn.example") || !strings.HasSuffix(err.Error(), "(本次 5s)") {
			t.Fatalf("attempt timing: %v", err)
		}
		for _, part := range []string{"context deadline exceeded", "HTTP 200, 3/42B, 末次读取等待 3s, 共 5s"} {
			if !strings.Contains(err.Error(), part) || strings.Contains(err.Error(), "private") {
				t.Fatalf("timeout: %v", err)
			}
		}
	})
}

func TestDownloadRangeReadError(t *testing.T) {
	file, err := os.CreateTemp(t.TempDir(), "part")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	get, _ := http.NewRequest(http.MethodGet, "https://cdn.example/audio?sig=private", nil)
	task := downloadTask{get: get, info: fileInfo{size: 100}}
	cause := errors.New("private response")
	task.client.Transport = coverTransport(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 206, Request: r,
			Header: http.Header{"Content-Range": {"bytes 10-29/100"}},
			Body:   io.NopCloser(io.MultiReader(strings.NewReader("abc"), iotest.ErrReader(cause)))}, nil
	})
	err = task.fetchRange(t.Context(), &part{file: file, start: 10, end: 30}, 10, 30)
	if !errors.Is(err, cause) || !strings.Contains(err.Error(), "HTTP 206, bytes=10-29, 3/20B") || strings.Contains(err.Error(), "private") {
		t.Fatalf("range error: %v", err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	task.client.Transport = coverTransport(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Request: r, Body: io.NopCloser(dataAndError{})}, nil
	})
	err = task.fetchRange(t.Context(), &part{file: file}, 0, 0)
	if !errors.Is(err, os.ErrClosed) || !strings.Contains(err.Error(), "写入偏移") {
		t.Fatalf("write error: %v", err)
	}
}

type dataAndError struct{}

func (dataAndError) Read(b []byte) (int, error) { return copy(b, "abc"), io.ErrUnexpectedEOF }

func TestDownloadRequestStages(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		req, _ := http.NewRequest(http.MethodGet, "https://cdn.example/audio?sig=private", nil)
		task := downloadTask{get: req}
		task.client.Transport = coverTransport(func(r *http.Request) (*http.Response, error) {
			if r.Method == http.MethodHead {
				<-r.Context().Done()
				return nil, r.Context().Err()
			}
			return nil, syscall.ECONNREFUSED
		})
		err := task.attempt(t.Context(), time.Second, 1, nil)
		if !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "探测 cdn.example 文件大小失败") {
			t.Fatalf("probe: %v", err)
		}
		err = task.fetchRange(t.Context(), &part{}, 0, 0)
		if !errors.Is(err, syscall.ECONNREFUSED) || !strings.Contains(err.Error(), "请求阶段") || strings.Contains(err.Error(), "private") {
			t.Fatalf("connection: %v", err)
		}
	})
}

func TestCoverRetryBudget(t *testing.T) {
	for _, tc := range []struct {
		name       string
		firstError error
	}{
		{"timeout", os.ErrDeadlineExceeded},
		{"reset", syscall.ECONNRESET},
		{"budget exhausted", context.DeadlineExceeded},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			synctest.Test(t, func(t *testing.T) {
				original := downloadTransport
				defer func() { downloadTransport = original }()
				downloadTransport = &http.Transport{}
				var gets int
				start := time.Now()
				downloadTransport.RegisterProtocol("http", coverTransport(func(r *http.Request) (*http.Response, error) {
					if r.Method == http.MethodHead {
						return &http.Response{StatusCode: 200, Body: http.NoBody}, nil
					}
					gets++
					if gets == 1 {
						if tc.firstError == context.DeadlineExceeded {
							<-r.Context().Done()
							// 虚拟时钟下单次请求和总预算同时到期，等两个取消回调都执行完。
							synctest.Wait()
						} else {
							time.Sleep(time.Second)
						}
						return nil, tc.firstError
					}
					if deadline, _ := r.Context().Deadline(); !deadline.Equal(start.Add(3 * time.Second)) {
						t.Errorf("retry deadline = %s", deadline)
					}
					return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader("image")), ContentLength: 5}, nil
				}))
				err := New(dir, 3*time.Second, 3, true).DownloadCover(t.Context(), "http://cover.example/image", "", "cover", 8)
				if tc.firstError == context.DeadlineExceeded {
					if gets != 1 || !errors.Is(err, context.DeadlineExceeded) {
						t.Fatalf("GETs = %d, err = %v", gets, err)
					}
				} else if gets != 2 || err != nil {
					t.Fatalf("GETs = %d, err = %v", gets, err)
				}
			})
		})
	}
}
