package plugin

import (
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
)

type updateTransport func(*http.Request) *http.Response

func (f updateTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req), nil
}

func updateResponse(code int, body string) *http.Response {
	return &http.Response{StatusCode: code, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body))}
}

func updateManager(transport updateTransport) *Manager {
	const base = "https://github.com/owner/repo/releases/latest/download/"
	return &Manager{
		runtime: &Runtime{httpClient: &http.Client{Transport: transport}},
		order:   []string{"demo"},
		plugins: map[string]*Plugin{"demo": {
			path:     "plugins/01-demo.wasm.gz",
			manifest: Manifest{Name: "demo", Version: "1.0.0", VersionURL: base + "version.json", UpdateURL: base + "demo.wasm.gz"},
		}},
		settings: map[string]Settings{"01-demo": {GitHubToken: "private-token"}},
	}
}

func TestGitHubPluginUpdate(t *testing.T) {
	const api = "https://api.github.com/repos/owner/repo/releases/"
	const storage = "https://release-assets.githubusercontent.com:443/file?sig=temporary"
	var requests []string
	m := updateManager(func(req *http.Request) *http.Response {
		addr := req.URL.String()
		requests = append(requests, addr)
		if addr == storage {
			if req.Header.Get("Authorization") != "" || req.Header.Get("Referer") != "" {
				t.Fatal("storage received GitHub credentials or referer")
			}
			return updateResponse(200, "invalid wasm")
		}
		if req.Header.Get("Authorization") != "Bearer private-token" {
			t.Fatal("missing repository token")
		}
		if addr == api+"latest" {
			if req.Header.Get("Accept") != "application/vnd.github+json" {
				t.Fatal("missing GitHub metadata accept header")
			}
			return updateResponse(200, `{"assets":[{"id":7,"name":"demo.wasm.gz","url":"https://other.example/file"},{"id":8,"name":"version.json"}]}`)
		}
		if req.Header.Get("Accept") != "application/octet-stream" {
			t.Fatal("asset request is not binary")
		}
		switch addr {
		case api + "assets/8":
			return updateResponse(200, `{"version":"1.1.0","sha256":"mismatch"}`)
		case api + "assets/7":
			resp := updateResponse(302, "")
			resp.Header.Set("Location", storage)
			return resp
		}
		t.Fatalf("unexpected URL %s", addr)
		return nil
	})
	updates, checked, err := m.CheckUpdates(t.Context())
	if err != nil || checked != 1 || len(updates) != 1 || updates[0].Latest.Version != "1.1.0" ||
		!slices.Equal(requests, []string{api + "latest", api + "assets/8"}) {
		t.Fatalf("check: %+v, %v, requests=%v", updates, err, requests)
	}
	requests = nil
	_, err = m.ApplyUpdate(t.Context(), "demo")
	if err == nil || !strings.Contains(err.Error(), "sha256") ||
		!slices.Equal(requests, []string{api + "latest", api + "assets/8", api + "assets/7", storage}) {
		t.Fatalf("apply: %v, requests=%v", err, requests)
	}
}

func TestGitHubUpdateErrors(t *testing.T) {
	for _, tc := range []struct {
		name, location string
		status         int
	}{
		{"unauthorized", "", 401},
		{"missing asset", "", 200},
		{"foreign redirect", "https://api.github.com.example/file?sig=temporary", 302},
		{"non-HTTPS port", "https://api.github.com:8443/file", 302},
		{"empty subdomain", "https://.githubusercontent.com/file", 302},
		{"insecure redirect", "http://api.github.com/file", 302},
		{"malformed redirect", "https://release-assets.githubusercontent.com/%zz?sig=temporary", 302},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			m := updateManager(func(req *http.Request) *http.Response {
				calls++
				resp := updateResponse(tc.status, `{"assets":[]}`)
				if tc.location != "" {
					resp.Header.Set("Location", tc.location)
				}
				return resp
			})
			_, _, err := m.CheckUpdates(t.Context())
			if calls != 1 || err == nil || strings.Contains(err.Error(), "private-token") || strings.Contains(err.Error(), "temporary") {
				t.Fatalf("calls=%d, err=%v", calls, err)
			}
		})
	}
}

func TestUpdateTokenScope(t *testing.T) {
	m := updateManager(func(req *http.Request) *http.Response {
		if req.Header.Get("Authorization") != "" || req.URL.Host != "github.com" {
			t.Fatal("unexpected authenticated request")
		}
		return updateResponse(200, `{"version":"1.0.0"}`)
	})
	original := m.plugins["demo"].manifest
	for _, pair := range [][2]string{
		{original.VersionURL, "https://github.com/owner/other/releases/latest/download/demo.wasm.gz"},
		{"https://github.com.example/owner/repo/releases/latest/download/version.json", original.UpdateURL},
		{original.VersionURL, original.VersionURL},
		{"https://github.com/owner/../releases/latest/download/version.json", "https://github.com/owner/../releases/latest/download/demo.wasm.gz"},
	} {
		m.plugins["demo"].manifest.VersionURL, m.plugins["demo"].manifest.UpdateURL = pair[0], pair[1]
		if _, _, err := m.CheckUpdates(t.Context()); err == nil {
			t.Errorf("accepted %v", pair)
		}
	}
	m.plugins["demo"].manifest = original
	m.settings = nil
	if _, checked, err := m.CheckUpdates(t.Context()); checked != 1 || err != nil {
		t.Fatalf("public update: %v", err)
	}
}

func TestGitHubRedirectHeaders(t *testing.T) {
	for _, host := range []string{"github.com", "api.github.com:443", "release-assets.githubusercontent.com"} {
		req, err := http.NewRequest(http.MethodGet, "https://"+host+"/asset", nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer example")
		req.Header.Set("Referer", "https://github.com/asset?sig=temporary")
		if err := githubRedirect(req, nil); err != nil {
			t.Fatal(err)
		}
		if req.Header.Get("Referer") != "" || (req.Header.Get("Authorization") != "") != (host == "api.github.com:443") {
			t.Errorf("unexpected redirect headers for %s", host)
		}
	}
}
