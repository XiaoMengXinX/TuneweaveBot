package plugin

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"

	"github.com/sirupsen/logrus"
	"testing"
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
	_, err := s.httpRequest(context.Background(), hostHTTPRequest{Method: "GET", URL: "http://127.0.0.1:1/path"}, nil)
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
		n, err := s.readStream(id, buf)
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
	id = request(s)
	var err error
	for err == nil {
		_, err = s.readStream(id, buf)
	}
	if !strings.Contains(err.Error(), "exceeds 8 bytes") {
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
