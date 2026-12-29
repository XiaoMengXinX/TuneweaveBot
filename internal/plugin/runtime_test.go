package plugin

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"syscall"
	"testing"
	"testing/iotest"
	"testing/synctest"
	"time"

	"github.com/sirupsen/logrus"
	"golang.org/x/sync/semaphore"

	"github.com/XiaoMengXinX/TuneweaveBot/internal/fetch"
	"github.com/XiaoMengXinX/TuneweaveBot/internal/logging"
)

func TestHostAllowed(t *testing.T) {
	allowed := []string{"music.163.com", "*.example.com"}
	for _, tt := range []struct {
		host string
		want bool
	}{
		{"music.163.com", true},
		{"MUSIC.163.COM.", true},
		{"api.example.com", true},
		{"example.com", false},
		{"evil.com", false},
	} {
		if got := hostAllowed(tt.host, allowed); got != tt.want {
			t.Errorf("hostAllowed(%q) = %v, want %v", tt.host, got, tt.want)
		}
	}
	if hostAllowed("anything", nil) {
		t.Error("空 allowlist 应拒绝所有 host")
	}
}

func TestPluginNameHint(t *testing.T) {
	for path, want := range map[string]string{
		"plugins/netease.wasm":   "netease",
		"plugins/My Plugin.WASM": "myplugin",
		"plugins/---.wasm":       "probe",
		"plugins/qq_music.wasm":  "qq_music",
		"plugins/demo-1.0.wasm":  "demo-10",
	} {
		if got := pluginNameHint(path); got != want {
			t.Errorf("pluginNameHint(%q) = %q, want %q", path, got, want)
		}
	}
}

// 连接失败时只回传底层原因，方法与地址由插件的 http.Client 添加。
func TestHTTPRequestErrorOmitsURL(t *testing.T) {
	s := &instanceState{
		plugin:       "demo",
		allowedHosts: []string{"127.0.0.1"},
		maxHTTPBytes: 1 << 20,
		httpClient:   pluginHTTPClient(nil, true),
		log:          logrus.New(),
	}
	var logs bytes.Buffer
	s.log.SetOutput(&logs)
	_, err := s.httpRequest(context.Background(), hostHTTPRequest{Method: "GET", URL: "http://127.0.0.1:1/path?secret=1"}, nil)
	if !strings.Contains(logs.String(), "plugin=demo") || !strings.Contains(logs.String(), "GET 127.0.0.1:1") || strings.Contains(logs.String(), "/path") || strings.Contains(logs.String(), "secret") {
		t.Errorf("request log: %s", &logs)
	}
	if err == nil {
		t.Fatal("连接被拒绝时应报错")
	}
	if strings.Contains(err.Error(), "127.0.0.1:1/path") || strings.Contains(err.Error(), "GET") {
		t.Errorf("err = %q，不应包含方法与地址", err)
	}
}

// 响应体留在宿主，插件按需读取；累计超过 maxHTTPBytes 时中止，调用结束时未读完的流被关闭。
func TestHTTPResponseStream(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		_, _ = w.Write(append(body, strings.Repeat("x", 10)...))
	}))
	defer srv.Close()
	host := strings.TrimPrefix(srv.URL, "http://127.0.0.1:")
	newState := func(limit int64) *instanceState {
		return &instanceState{
			plugin:       "demo",
			allowedHosts: []string{"127.0.0.1"},
			maxHTTPBytes: limit,
			httpClient:   pluginHTTPClient(nil, true),
			log:          logrus.New(),
		}
	}
	request := func(s *instanceState) uint32 {
		t.Helper()
		resp, err := s.httpRequest(context.Background(), hostHTTPRequest{Method: "POST", URL: "http://127.0.0.1:" + host + "/"}, []byte("body:"))
		if err != nil || resp.Status != http.StatusOK {
			t.Fatalf("httpRequest = %+v, %v", resp, err)
		}
		return resp.Stream
	}

	s := newState(1 << 20)
	id := request(s)
	var got []byte
	buf := make([]byte, 4)
	for {
		n, err := s.readStream(t.Context(), id, buf)
		if err != nil {
			t.Fatal(err)
		}
		if n == 0 {
			break
		}
		got = append(got, buf[:n]...)
	}
	if string(got) != "body:xxxxxxxxxx" {
		t.Errorf("body = %q", got)
	}
	if len(s.streams) != 0 {
		t.Error("读到结尾的流应被释放")
	}

	s = newState(8)
	var logs bytes.Buffer
	s.log.SetOutput(&logs)
	id = request(s)
	var err error
	for err == nil {
		_, err = s.readStream(t.Context(), id, buf)
	}
	if !strings.Contains(err.Error(), "exceeds 8 bytes") || !strings.Contains(logs.String(), "exceeds 8 bytes") {
		t.Errorf("err = %v", err)
	}

	s = newState(1 << 20)
	request(s)
	s.endCall()
	if len(s.streams) != 0 {
		t.Error("调用结束时应关闭未读完的流")
	}
}

// 设置了插件代理时请求全部交给代理，代理在本机也不受内网检查限制。
func TestProxiedHTTPClient(t *testing.T) {
	var proxied string
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxied = r.URL.String()
	}))
	defer proxy.Close()
	u, err := url.Parse(proxy.URL)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := proxiedHTTPClient(u).Get("http://api.example.com/song")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if proxied != "http://api.example.com/song" {
		t.Errorf("proxied = %q", proxied)
	}
}

// 全局代理在本机时，插件请求经代理发出；绕过代理的直连仍拒绝内网地址。
func TestPluginHTTPClientLocalProxy(t *testing.T) {
	var proxied string
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxied = r.URL.String()
	}))
	defer proxy.Close()
	u, err := url.Parse(proxy.URL)
	if err != nil {
		t.Fatal(err)
	}
	base := &http.Client{Transport: &http.Transport{Proxy: func(req *http.Request) (*url.URL, error) {
		if req.URL.Hostname() == "127.0.0.1" {
			return nil, nil
		}
		return u, nil
	}}}
	client := pluginHTTPClient(base, false)
	resp, err := client.Get("http://api.example.com/song")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if proxied != "http://api.example.com/song" {
		t.Errorf("proxied = %q", proxied)
	}
	if resp, err := client.Get(proxy.URL); err == nil {
		resp.Body.Close()
		t.Error("直连内网地址应被拒绝")
	}
}

func TestHTTPTruncatedBodyLog(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "9")
		w.WriteHeader(http.StatusPartialContent)
		_, _ = io.WriteString(w, "abc")
	}))
	defer srv.Close()
	var logs bytes.Buffer
	s := &instanceState{plugin: "demo", allowedHosts: []string{"127.0.0.1"}, httpClient: srv.Client(), maxHTTPBytes: 10, log: logrus.New()}
	s.log.SetOutput(&logs)
	s.log.SetFormatter(logging.Formatter{File: true})
	s.log.SetLevel(logrus.DebugLevel)
	ctx := logging.WithRequest(t.Context(), "webapp")
	s.logf(ctx, "info", "begin")
	resp, err := s.httpRequest(ctx, hostHTTPRequest{
		URL: srv.URL + "/private?sig=secret", TimeoutMS: 6000, Headers: http.Header{"Range": {"bytes=0-8"}},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 10)
	n, err := s.readStream(ctx, resp.Stream, buf)
	if n != 3 || err != nil {
		t.Fatalf("first read = %d, %v", n, err)
	}
	_, err = s.readStream(ctx, resp.Stream, buf)
	if !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("tail error = %v", err)
	}
	lines := strings.Split(strings.TrimSpace(logs.String()), "\n")
	if len(lines) != 4 {
		t.Fatalf("log lines: %q", lines)
	}
	var id string
	for _, line := range lines {
		fields := strings.Split(line, " | ")
		if len(fields) != 5 || fields[2] == "------" || strings.TrimSpace(fields[3]) != "demo" || id != "" && fields[2] != id {
			t.Fatalf("request context lost: %q", lines)
		}
		id = fields[2]
	}
	for _, part := range []string{"GET 127.0.0.1", "读取响应体失败：unexpected EOF (HTTP 206, 3/9B",
		"预算 6s", "剩余", "Range=bytes=0-8", "对端 127.0.0.1:", "新建", "HTTP/1.1 响应头", "开始读取", "正文首字节"} {
		if !strings.Contains(logs.String(), part) {
			t.Errorf("missing %q in %s", part, &logs)
		}
	}
	if !strings.Contains(lines[2], " | WRN | ") || strings.Contains(lines[2], "对端") ||
		!strings.Contains(lines[3], " | DBG | ") || !strings.Contains(lines[3], "Range=") {
		t.Fatalf("log levels: %q", lines)
	}
	if strings.Contains(logs.String(), "private") || strings.Contains(logs.String(), "secret") || strings.Count(logs.String(), "unexpected EOF") != 1 {
		t.Errorf("unexpected log: %s", &logs)
	}
}

func TestHTTPEmptyBodyFailureLog(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/" {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		w.Header().Set("Content-Length", "42")
		w.WriteHeader(http.StatusPartialContent)
	}))
	defer srv.Close()
	var logs bytes.Buffer
	s := &instanceState{plugin: "demo", allowedHosts: []string{"127.0.0.1"}, httpClient: srv.Client(), log: logrus.New()}
	s.log.SetOutput(&logs)
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	for _, path := range []string{"/", "/private"} {
		resp, err := s.httpRequest(ctx, hostHTTPRequest{URL: srv.URL + path, TimeoutMS: 6000}, nil)
		if err != nil {
			t.Fatal(err)
		}
		_, err = s.readStream(ctx, resp.Stream, make([]byte, 42))
		if path == "/" && (err != nil || logs.Len() != 0) {
			t.Fatalf("successful request: %v %s", err, &logs)
		}
		if path != "/" && !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Fatalf("empty body: %v", err)
		}
	}
	line := logs.String()
	if strings.Contains(line, "对端") || strings.Contains(line, "响应头") || !strings.Contains(line, "0/42B") ||
		strings.Contains(line, "预算") || !strings.Contains(line, "unexpected EOF") || strings.Contains(line, "private") {
		t.Fatalf("failure log: %s", line)
	}
}

func TestHTTPBodyTimeoutStage(t *testing.T) {
	for _, tc := range []struct {
		prefix, want string
	}{
		{"", "0/42B, 等待正文首字节 2s, 共 2s"},
		{"abc", "3/42B, 末次读取等待 2s, 共 5s"},
	} {
		synctest.Test(t, func(t *testing.T) {
			r, w := io.Pipe()
			var logs bytes.Buffer
			s := &instanceState{log: logrus.New(), maxHTTPBytes: 42, streams: map[uint32]*httpStream{
				1: {body: r, cancel: func() {}, method: "GET", host: "cdn.example.com", status: 206, length: 42,
					diag: &httpDiagnostics{start: time.Now()}},
			}}
			s.log.SetOutput(&logs)
			buf := make([]byte, 42)
			if tc.prefix != "" {
				go io.WriteString(w, tc.prefix)
				if n, err := s.readStream(t.Context(), 1, buf); n != len(tc.prefix) || err != nil {
					t.Fatalf("first read: %d, %v", n, err)
				}
				time.Sleep(3 * time.Second) // 插件处理已收到的数据
			}
			go func() {
				time.Sleep(2 * time.Second)
				w.CloseWithError(context.DeadlineExceeded)
			}()
			_, err := s.readStream(t.Context(), 1, buf)
			if !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(logs.String(), tc.want) {
				t.Fatalf("read: %v, log: %s", err, &logs)
			}
		})
	}
}

func TestHTTPReadErrorCodes(t *testing.T) {
	for _, tc := range []struct {
		err   error
		optIn bool
		code  int32
	}{
		{context.DeadlineExceeded, false, -1},
		{context.DeadlineExceeded, true, -2},
		{context.Canceled, true, -3},
		{io.ErrUnexpectedEOF, true, -4},
		{syscall.ECONNRESET, true, -5},
		{errors.New("private"), true, -1},
	} {
		var logs bytes.Buffer
		s := &instanceState{log: logrus.New(), streams: map[uint32]*httpStream{
			1: {body: io.NopCloser(iotest.ErrReader(tc.err)), cancel: func() {}, method: "GET", host: "cdn.example.com", status: 206, length: 42,
				diag: &httpDiagnostics{start: time.Now()}, readErrorCodes: tc.optIn},
		}}
		s.log.SetOutput(&logs)
		if got := s.readResult(t.Context(), 1, make([]byte, 42)); got != tc.code {
			t.Errorf("%v (opt-in %t): got %d, want %d", tc.err, tc.optIn, got, tc.code)
		}
		if strings.Contains(logs.String(), "private") || strings.Contains(logs.String(), "预算") ||
			(tc.err == context.DeadlineExceeded && !strings.Contains(logs.String(), "读取响应体失败：context deadline exceeded (HTTP 206, 0/42B")) {
			t.Errorf("unexpected warning: %s", &logs)
		}
	}
}

func TestHTTPRedirectErrorPrivacy(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Location", "/%zz?sig=private-value")
		w.WriteHeader(http.StatusFound)
	}))
	defer srv.Close()
	var logs bytes.Buffer
	s := &instanceState{plugin: "demo", allowedHosts: []string{"127.0.0.1"}, httpClient: hostCallClient(srv.Client().Transport), log: logrus.New()}
	s.log.SetOutput(&logs)
	_, err := s.httpRequest(t.Context(), hostHTTPRequest{URL: srv.URL}, nil)
	if err == nil || logs.Len() == 0 || strings.Contains(logs.String()+err.Error(), "private-value") {
		t.Fatalf("redirect error = %v, log = %q", err, &logs)
	}
}

func TestMediaDownloadCallTimeoutLog(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodHead {
			return
		}
		w.Header().Set("Content-Length", "42")
		_, _ = io.WriteString(w, "abc")
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	defer srv.Close()
	dir := t.TempDir()
	s := &instanceState{plugin: "demo", mediaCapable: true, allowedHosts: []string{"127.0.0.1"},
		scratchDir: dir, downloader: fetch.New(dir, time.Minute, 3, true), log: logrus.New()}
	defer s.endCall()
	var logs bytes.Buffer
	s.log.SetOutput(&logs)
	ctx, cancel := context.WithTimeout(context.WithValue(t.Context(), downloadTrackKey{}, "123"), time.Second)
	defer cancel()
	_, err := s.mediaDownload(ctx, mediaDownloadRequest{URL: srv.URL + "/private?sig=secret"})
	if !errors.Is(err, context.DeadlineExceeded) || strings.Count(logs.String(), "歌曲 123 媒体下载超时") != 1 ||
		!strings.Contains(logs.String(), "3/42B") || strings.Contains(logs.String(), "secret") {
		t.Fatalf("timeout: %v, logs: %s", err, &logs)
	}
}

func TestHTTPFailureLogPrivacy(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/private/success" {
			_, _ = io.WriteString(w, "ok")
			return
		}
		w.WriteHeader(http.StatusForbidden)
	}))
	defer srv.Close()
	var logs bytes.Buffer
	dir := t.TempDir()
	s := &instanceState{
		plugin: "demo", allowedHosts: []string{"127.0.0.1"}, httpClient: srv.Client(), log: logrus.New(),
		mediaCapable: true, mediaProbeHosts: []string{"127.0.0.1"}, scratchDir: dir, downloader: fetch.New(dir, 0, 0, true),
	}
	defer s.endCall()
	s.log.SetOutput(&logs)
	raw := srv.URL + "/private?sig=secret"
	if _, err := s.httpRequest(t.Context(), hostHTTPRequest{URL: raw}, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := s.mediaDownload(t.Context(), mediaDownloadRequest{URL: raw}); err == nil {
		t.Fatal("expected media download error")
	}
	s.log.SetLevel(logrus.DebugLevel)
	ctx := context.WithValue(t.Context(), downloadTrackKey{}, "123")
	if _, err := s.mediaDownload(ctx, mediaDownloadRequest{URL: srv.URL + "/private/success?sig=secret"}); err != nil {
		t.Fatal(err)
	}
	s.downloader = fetch.New(dir, 0, 0, false)
	if _, err := s.dispatch(t.Context(), "media.probe", []byte(`{"url":"https://127.0.0.1/private?sig=secret"}`), nil); err == nil {
		t.Fatal("expected media probe rejection")
	}
	for _, part := range []string{"plugin=demo", "歌曲 123 GET 127.0.0.1", "返回 HTTP 403", "下载返回 HTTP 403", "下载完成，2B", "媒体探测失败", "拒绝下载私网地址"} {
		if !strings.Contains(logs.String(), part) {
			t.Errorf("missing %q in %s", part, &logs)
		}
	}
	if strings.Contains(logs.String(), "private") || strings.Contains(logs.String(), "secret") {
		t.Errorf("leaked URL: %s", &logs)
	}
}

func TestPluginQueueTimeoutLog(t *testing.T) {
	for _, tc := range []struct {
		name                   string
		override, parent, want time.Duration
	}{
		{"global", 0, time.Minute, 30 * time.Second},
		{"longer", 45 * time.Second, time.Minute, 45 * time.Second},
		{"shorter", 10 * time.Second, time.Minute, 10 * time.Second},
		{"parent", 45 * time.Second, 2 * time.Second, 2 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var logs bytes.Buffer
				r := &Runtime{cfg: RuntimeConfig{CallTimeout: 30 * time.Second}, log: logrus.New(), tasks: semaphore.NewWeighted(1)}
				r.log.SetOutput(&logs)
				if !r.tasks.TryAcquire(1) {
					t.Fatal("reserve slot")
				}
				p := &Plugin{runtime: r, manifest: Manifest{Name: "demo"}, timeout: tc.override}
				ctx, cancel := context.WithTimeout(t.Context(), tc.parent)
				defer cancel()
				start := time.Now()
				err := p.call(ctx, "provider.resolve", nil, nil, nil)
				if !errors.Is(err, context.DeadlineExceeded) || time.Since(start) != tc.want ||
					!strings.Contains(logs.String(), "provider.resolve 排队超时：context deadline exceeded ("+tc.want.String()+")") || strings.Contains(logs.String(), "预算") {
					t.Fatalf("queue timeout: %v, %s", err, &logs)
				}
			})
		})
	}
}
