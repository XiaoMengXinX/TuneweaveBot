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
	"testing"

	"github.com/sirupsen/logrus"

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
	if !strings.Contains(logs.String(), "plugin=demo") || !strings.Contains(logs.String(), "HTTP GET 127.0.0.1:1") || strings.Contains(logs.String(), "/path") || strings.Contains(logs.String(), "secret") {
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
	resp, err := s.httpRequest(ctx, hostHTTPRequest{URL: srv.URL + "/private?sig=secret"}, nil)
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
	if len(lines) != 3 {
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
	for _, part := range []string{"HTTP GET 127.0.0.1", "206", "已读 3 字节", "Content-Length=9", "unexpected EOF"} {
		if !strings.Contains(logs.String(), part) {
			t.Errorf("missing %q in %s", part, &logs)
		}
	}
	if strings.Contains(logs.String(), "private") || strings.Contains(logs.String(), "secret") || strings.Count(logs.String(), "unexpected EOF") != 1 {
		t.Errorf("unexpected log: %s", &logs)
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
	if _, err := s.mediaDownload(t.Context(), mediaDownloadRequest{URL: srv.URL + "/private/success?sig=secret"}); err != nil {
		t.Fatal(err)
	}
	s.downloader = fetch.New(dir, 0, 0, false)
	if _, err := s.dispatch(t.Context(), "media.probe", []byte(`{"url":"https://127.0.0.1/private?sig=secret"}`), nil); err == nil {
		t.Fatal("expected media probe rejection")
	}
	for _, part := range []string{"plugin=demo", "HTTP GET 127.0.0.1", "→ 403", "media.download GET 127.0.0.1", "返回 HTTP 403", "完成", "媒体探测失败", "拒绝下载私网地址"} {
		if !strings.Contains(logs.String(), part) {
			t.Errorf("missing %q in %s", part, &logs)
		}
	}
	if strings.Contains(logs.String(), "private") || strings.Contains(logs.String(), "secret") {
		t.Errorf("leaked URL: %s", &logs)
	}
}
