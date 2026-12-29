package fetch

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
)

func TestProbeMedia(t *testing.T) {
	const data = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.Header.Get("Range") != "bytes=0-63" || r.Header.Get("Cookie") != "" || r.Header.Get("Authorization") != "" || r.Header.Get("X-Origin") != "" || r.Referer() != "" {
			t.Error("unexpected probe request")
		}
		switch r.URL.Path {
		case "/redirect":
			http.Redirect(w, r, "/next?sig=secret", 302)
			return
		case "/next":
			http.Redirect(w, r, "/ok", 307)
			return
		case "/loop":
			http.Redirect(w, r, "/loop", 302)
			return
		case "/missing":
			w.WriteHeader(302)
			return
		case "/short":
			io.WriteString(w, "abc")
			return
		case "/denied":
			w.WriteHeader(403)
			return
		case "/invalid":
			w.Header().Set("Content-Range", "bytes 4-67/100")
			w.WriteHeader(206)
		case "/unknown":
			w.Header().Set("Content-Range", "bytes 0-63/*")
			w.WriteHeader(206)
		case "/ok":
			w.Header().Set("Content-Range", "bytes 0-63/100")
			w.WriteHeader(206)
		case "/full":
			io.WriteString(w, data+data)
			return
		}
		io.WriteString(w, data)
	}))
	defer srv.Close()
	dl := New("", 0, 0, true)
	allow := func(u *url.URL) bool { return u.Host == srv.Listener.Addr().String() }
	for path, want := range map[string]int{"/redirect": 206, "/missing": 302, "/denied": 403, "/short": 0, "/invalid": 0, "/ok": 206, "/unknown": 206, "/full": 200} {
		status, head, err := dl.ProbeMedia(t.Context(), srv.URL+path, allow, nil)
		if (err != nil) != (want == 0) || status != want {
			t.Errorf("%s: status %d error %v", path, status, err)
		}
		if status == 200 || status == 206 {
			if string(head) != data {
				t.Error("wrong prefix")
			}
		} else if len(head) != 0 {
			t.Error("unexpected prefix")
		}
	}
	redirects := 0
	if _, _, err := dl.ProbeMedia(t.Context(), srv.URL+"/loop", allow, func(string) { redirects++ }); !errors.Is(err, errTooManyRedirects) || redirects != 9 {
		t.Fatalf("redirect loop: %d accepted, %v", redirects, err)
	}
	if _, _, err := dl.ProbeMedia(t.Context(), srv.URL+"/redirect", func(u *url.URL) bool { return u.Path == "/next" }, nil); err == nil {
		t.Fatal("followed a disallowed second redirect")
	}
	if _, _, err := New("", 0, 0, false).ProbeMedia(t.Context(), srv.URL+"/ok", allow, nil); err == nil {
		t.Error("accepted private network")
	}
}

func TestPublicTransportUsesLocalProxy(t *testing.T) {
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Host != "media.example.org" {
			t.Error("unexpected proxy destination")
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer proxy.Close()
	u, err := url.Parse(proxy.URL)
	if err != nil {
		t.Fatal(err)
	}
	proxied := downloadTransport.Clone()
	proxied.Proxy = http.ProxyURL(u)
	defer proxied.CloseIdleConnections()
	transport := ProxySplit{Direct: publicDownloadTransport.Direct, Proxied: proxied}
	req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://media.example.org/audio", nil)
	resp, err := transport.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		t.Fatal("local proxy unavailable")
	}
	req, _ = http.NewRequestWithContext(t.Context(), http.MethodGet, proxy.URL, nil)
	proxied.Proxy = http.ProxyFromEnvironment
	if resp, err := transport.RoundTrip(req); err == nil {
		resp.Body.Close()
		t.Fatal("direct loopback accepted")
	}
}
