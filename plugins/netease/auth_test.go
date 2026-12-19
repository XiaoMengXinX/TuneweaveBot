package main

import (
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/XiaoMengXinX/TuneweaveBot/pluginsdk"
	"github.com/XiaoMengXinX/TuneweaveBot/pluginsdk/plugintest"
)

func TestLoginStatus(t *testing.T) {
	plugintest.New(t)
	for _, tc := range []struct {
		body     string
		loggedIn bool
		errCode  string
	}{
		{`{"code":200,"profile":{"userId":42}}`, true, ""},
		{`{"code":200,"profile":null}`, false, ""},
		{`{"code":301}`, false, ""},
		{`{"code":200}`, false, pluginsdk.CodeInternal},
		{`{"code":200,"profile":{}}`, false, pluginsdk.CodeInternal},
		{`{"code":405}`, false, pluginsdk.CodeRateLimited},
		{`{"code":500}`, false, pluginsdk.CodeInternal},
		{`{}`, false, pluginsdk.CodeInternal},
	} {
		setTestClient(t, func(*http.Request) (*http.Response, error) {
			return jsonResponse(tc.body), nil
		})
		client.SetMUSICU("test")
		status, err := (authenticator{}).Status(nil)
		var code string
		if err != nil {
			pe, ok := errors.AsType[*pluginsdk.Error](err)
			if !ok {
				t.Fatalf("unexpected error: %v", err)
			}
			code = pe.Code
		}
		if status.Authenticated != tc.loggedIn || code != tc.errCode {
			t.Errorf("status for %s = %+v, %v", tc.body, status, err)
		}
	}
}

func TestGuestAfterLoginExpires(t *testing.T) {
	h := plugintest.New(t)
	h.Config = Config{}
	var manifest pluginsdk.Manifest
	if err := h.Call("manifest", nil, nil, &manifest); err != nil || manifest.AuthRequired {
		t.Fatalf("guest access unavailable: %v", err)
	}
	h.KV["music_u"] = []byte("old")
	h.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if !strings.Contains(r.Header.Get("Cookie"), "MUSIC_U=old") {
			t.Error("expected the stored credential during status check")
		}
		return jsonResponse(`{"code":301}`), nil
	})
	var status pluginsdk.AuthStatus
	if err := h.Call("init", nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := h.Call("auth.status", nil, nil, &status); err != nil || status.Authenticated {
		t.Fatalf("expired credential: %v", err)
	}
	if err := h.Call("init", nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	wantCookie := false
	h.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		header := r.Header.Get("Cookie")
		if strings.Contains(header, "MUSIC_U=old") || strings.Contains(header, "MUSIC_U=new") != wantCookie {
			t.Error("incorrect search credentials")
		}
		return jsonResponse(`{"code":200,"result":{"songCount":0,"songs":[]}}`), nil
	})
	search := func() {
		if _, _, err := (provider{}).Search(&pluginsdk.Context{}, "query", 1, 0); err != nil {
			t.Fatal(err)
		}
	}
	search()
	if err := h.Call("auth.apply", map[string]string{"credential": "new"}, nil, nil); err != nil {
		t.Fatal(err)
	}
	wantCookie = true
	search()
}

func TestPassiveLoginExpiration(t *testing.T) {
	for _, action := range []string{"provider.search", "provider.resolve"} {
		h := plugintest.New(t)
		h.KV["music_u"] = []byte("expired")
		callCount := 0
		h.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
			callCount++
			if strings.Contains(r.Header.Get("Cookie"), "MUSIC_U=expired") != (callCount == 1) {
				t.Error("unexpected credential")
			}
			if callCount == 1 {
				return jsonResponse(`{"code":301}`), nil
			}
			return jsonResponse(`{"code":200,"result":{"songs":[]}}`), nil
		})
		if err := h.Call("init", nil, nil, nil); err != nil {
			t.Fatal(err)
		}
		in := map[string]any{"keyword": "song", "limit": 1, "ref": pluginsdk.Ref{ID: "42"}}
		err := h.Call(action, in, nil, nil)
		if e, ok := errors.AsType[*pluginsdk.Error](err); !ok || e.Code != pluginsdk.CodeAuthRequired {
			t.Fatalf("%s: %v", action, err)
		}
		if err := h.Call("provider.search", in, nil, nil); err != nil || callCount != 2 {
			t.Fatalf("guest search: %v, calls=%d", err, callCount)
		}
	}
}
