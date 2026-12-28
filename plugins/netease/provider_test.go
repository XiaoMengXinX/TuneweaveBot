package main

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	marker "github.com/XiaoMengXinX/163KeyMarker"

	"github.com/XiaoMengXinX/TuneweaveBot/pluginsdk"
	"github.com/XiaoMengXinX/TuneweaveBot/pluginsdk/plugintest"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func setTestClient(t *testing.T, handler roundTripFunc) {
	t.Helper()
	client = newAPIClient(&http.Client{Transport: handler}, "hires")
	t.Cleanup(func() { client = nil })
}

func jsonResponse(body string) *http.Response {
	return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}
}

func TestQRLoginErrorOmitsResponse(t *testing.T) {
	setTestClient(t, func(*http.Request) (*http.Response, error) {
		return jsonResponse(`{"code":503,"message":"hidden"}`), nil
	})
	_, err := client.CreateQRLoginKey()
	if err == nil || strings.Contains(err.Error(), "hidden") || !strings.Contains(err.Error(), "503") {
		t.Fatalf("login error: %v", err)
	}
}

func TestMatch(t *testing.T) {
	setTestClient(t, func(r *http.Request) (*http.Response, error) {
		t.Fatalf("unexpected request %s", r.URL)
		return nil, http.ErrNotSupported
	})
	song := &pluginsdk.Ref{Provider: providerName, ID: "456", URL: songURL(456), PageURL: songPageURL(456), ShareText: songURL(456)}
	program := &pluginsdk.Ref{Provider: providerName, ID: "2061", Sub: "program", URL: programURL(2061), PageURL: programURL(2061)}
	for _, tt := range []struct {
		text string
		want *pluginsdk.Ref
	}{
		{"123", &pluginsdk.Ref{Provider: providerName, ID: "123", PageURL: songPageURL(123), ShareText: songURL(123)}},
		{"https://music.163.com/song?id=456&userid=1", song},
		{"https://music.163.com/#/song?id=456", song},
		{"第42首 https://music.163.com/song/456?userid=9 2026", song},
		{"2024年分享 music.163.com/m/song?user=8&id=456。", song},
		{"https://example.org/song?id=1 https://y.music.163.com/#/song/456", song},
		{"https://music.163.com/program?id=2061", program},
		{"https://music.163.com/dj?id=2061", program},
		{"第12期 https://music.163.com/program/2061?userid=1", program},
		{"song 12 https://music.163.com/#/program?foo=song&id=2061", program},
		{"第3期\nhttps://music.163.com/m/dj?userid=87&id=2061 999", program},
		{"2025 https://music.163.com/#/dj/2061", program},
		{"https://music.163.com/m/#/program?id=2061", program},
		{"https://music.163.com/%zz https://music.163.com/dj/2061", program},
		{"123 https://music.163.com/dj?id=0", nil},
		{"123 https://music.163.com/song?id=-1", nil},
		{"123 https://music.163.com/playlist?id=321&from=song", nil},
		{"123 https://music.163.com.evil.example/song?id=5", nil},
		{"123 https://notmusic.163.com/song/9", nil},
		{"123 https://music.163.com/song/%zz?id=5", nil},
		{"123 https://music.163.com:bad/program?id=5", nil},
		{"123 https://music.163.com/#/dj?id=%zz", nil},
		{"123 https://music.163.com/song/123abc", nil},
		{"123 https://music.163.com/song?userid=123", nil},
		{"雨き声残響", nil},
		{"0", nil},
		{"", nil},
	} {
		if got := match(tt.text); !reflect.DeepEqual(got, tt.want) {
			t.Errorf("match(%q) = %+v, want %+v", tt.text, got, tt.want)
		}
	}
}

func TestMatchShortLink(t *testing.T) {
	for _, tt := range []struct {
		link, location string
		want           *pluginsdk.Ref
	}{
		{"https://163cn.tv/a1", "https://music.163.com/song/123", &pluginsdk.Ref{Provider: providerName, ID: "123", URL: songURL(123), PageURL: songPageURL(123), ShareText: songURL(123)}},
		{"https://163cn.link/b2", "https://music.163.com/#/dj?user=4&id=789", &pluginsdk.Ref{Provider: providerName, ID: "789", Sub: "program", URL: programURL(789), PageURL: programURL(789)}},
		{"https://163cn.tv/c3", "https://other.example/program?id=5", nil},
		{"https://163cn.tv/d4", "https://music.163.com/song/%zz", nil},
	} {
		var calls int
		setTestClient(t, func(r *http.Request) (*http.Response, error) {
			calls++
			if r.URL.String() != tt.link {
				t.Fatalf("unexpected request %s", r.URL)
			}
			return &http.Response{
				StatusCode: http.StatusFound,
				Header:     http.Header{"Location": {tt.location}},
				Body:       http.NoBody,
			}, nil
		})
		ref := match("第42首 https://example.org/1 " + tt.link + " 2026")
		if calls != 1 || !reflect.DeepEqual(ref, tt.want) {
			t.Errorf("match(%q) = %+v, want %+v, calls = %d", tt.link, ref, tt.want, calls)
		}
	}
}

func TestCanonicalize(t *testing.T) {
	setTestClient(t, func(r *http.Request) (*http.Response, error) {
		if r.URL.Path != "/eapi/dj/program/detail" {
			t.Errorf("unexpected request %s", r.URL)
		}
		return jsonResponse(`{"code":200,"program":{"id":2061,"mainSong":{"id":123}}}`), nil
	})
	ref, err := canonicalize(pluginsdk.Ref{Provider: providerName, ID: "2061", Sub: "program"})
	if err != nil || ref.ID != "123" || ref.Sub != "2061" || ref.PageURL != songPageURL(123) || ref.ShareText != songURL(123) {
		t.Fatalf("canonicalize = %+v, %v", ref, err)
	}
	if ref, err := canonicalize(pluginsdk.Ref{Provider: providerName, ID: "1"}); err != nil || ref.PageURL != songPageURL(1) {
		t.Errorf("song ref = %+v, %v", ref, err)
	}
	if _, err := canonicalize(pluginsdk.Ref{ID: "bad", Sub: "program"}); err == nil {
		t.Error("invalid program id should fail")
	}
}

func TestMetadata(t *testing.T) {
	host := plugintest.New(t)
	var paths []string
	setTestClient(t, func(r *http.Request) (*http.Response, error) {
		paths = append(paths, r.URL.Path)
		return jsonResponse(`{"code":200,"songs":[{"id":123,"name":"Song","dt":2000,"ar":[{"name":"A"}],"al":{"name":"Album"}}]}`), nil
	})
	for _, ref := range []pluginsdk.Ref{{ID: "123"}, {ID: "123", Sub: "2061"}} {
		paths = nil
		var result struct{ Track pluginsdk.TrackSummary }
		if err := host.Call("provider.metadata", map[string]any{"ref": ref}, nil, &result); err != nil {
			t.Fatal(err)
		}
		item := result.Track
		if strings.Join(paths, ",") != "/eapi/v3/song/detail" {
			t.Errorf("metadata paths = %v", paths)
		}
		page := songPageURL(123)
		if ref.Sub != "" {
			page = programURL(2061)
		}
		if item.ID != "123" || item.Title != "Song" || item.Album != "Album" || item.DurationMS != 2000 ||
			strings.Join(item.Artists, "/") != "A" || item.PageURL != page || item.ShareText != songURL(123) {
			t.Errorf("metadata = %+v", item)
		}
	}
}

func TestMetadataProgram(t *testing.T) {
	setTestClient(t, func(r *http.Request) (*http.Response, error) {
		if r.URL.Path != "/eapi/dj/program/detail" {
			t.Fatalf("unexpected request %s", r.URL)
		}
		return jsonResponse(`{"code":200,"program":{"id":2061,"name":"Radio","dj":{"nickname":"DJ"},"mainSong":{"id":123,"name":"Song","duration":1234}}}`), nil
	})
	item, err := metadata(pluginsdk.Ref{ID: "2061", Sub: "program"})
	if err != nil || item.ID != "123" || item.Sub != "2061" || item.Title != "Song" || item.Album != "Radio" ||
		item.DurationMS != 1234 || strings.Join(item.Artists, "/") != "DJ" || item.PageURL != programURL(2061) {
		t.Fatalf("metadata = %+v, %v", item, err)
	}
}

func TestProgramResolveData(t *testing.T) {
	host := plugintest.New(t)
	var programs int
	setTestClient(t, func(r *http.Request) (*http.Response, error) {
		switch r.URL.Path {
		case "/eapi/dj/program/detail":
			programs++
			return jsonResponse(`{"program":{"id":2061,"name":"Radio","coverUrl":"https://p1/cover.jpg","description":"unused","mainSong":{"id":123,"name":"Song","duration":2000,"artists":[{"id":9,"name":"DJ","briefDesc":"unused"}]}}}`), nil
		case "/eapi/v3/song/detail":
			return jsonResponse(`{"songs":[]}`), nil
		default:
			return jsonResponse(`{"/api/v3/song/detail":{"songs":[{"id":123,"name":"Original"}]},"/api/song/enhance/player/url/v1":{"data":[{"url":"https://m8/1.mp3"}]}}`), nil
		}
	})
	ref, err := canonicalize(pluginsdk.Ref{ID: "2061", Sub: "program"})
	if err != nil || !json.Valid([]byte(ref.ResolveData)) || strings.Contains(ref.ResolveData, "unused") {
		t.Fatalf("canonicalize = %+v, %v", ref, err)
	}
	var result struct{ Track pluginsdk.TrackSummary }
	if err := host.Call("provider.metadata", map[string]any{"ref": ref}, nil, &result); err != nil {
		t.Fatal(err)
	}
	item := result.Track
	if item.ResolveData != "" || item.ID != "123" || item.Title != "Song" || item.Album != "Radio" ||
		item.DurationMS != 2000 || strings.Join(item.Artists, "/") != "DJ" || item.PageURL != programURL(2061) {
		t.Errorf("metadata = %+v", item)
	}
	track, err := resolve(ref)
	if err != nil || track.ResolveData != "" || track.Title != "Original" || track.Album != "Radio" ||
		track.DurationMS != 2000 || strings.Join(track.Artists, "/") != "DJ" || track.CoverURL != "https://p1/cover.jpg?param=1000y1000" {
		t.Fatalf("resolve = %+v, %v", track, err)
	}
	if programs != 1 {
		t.Errorf("program requests = %d, want 1", programs)
	}
}

func TestMetadataProgramFallback(t *testing.T) {
	var programs int
	setTestClient(t, func(r *http.Request) (*http.Response, error) {
		switch r.URL.Path {
		case "/eapi/dj/program/detail":
			programs++
			return jsonResponse(`{"program":{"id":2061,"name":"Radio","mainSong":{"id":123}}}`), nil
		case "/eapi/v3/song/detail":
			return jsonResponse(`{"songs":[]}`), nil
		default:
			t.Fatalf("unexpected request %s", r.URL)
			return nil, http.ErrNotSupported
		}
	})
	for _, data := range []string{"", "{", `{"id":456,"name":"Other"}`} {
		programs = 0
		item, err := metadata(pluginsdk.Ref{ID: "123", Sub: "2061", ResolveData: data})
		if err != nil || item.ID != "123" || item.Title != "Radio" || item.ResolveData != "" || programs != 1 {
			t.Errorf("metadata(%q) = %+v, %v, program requests = %d", data, item, err, programs)
		}
	}
	_, err := metadata(pluginsdk.Ref{ID: "456", Sub: "2061"})
	var pe *pluginsdk.Error
	if !errors.As(err, &pe) || pe.Code != pluginsdk.CodeNotFound {
		t.Errorf("changed program song: got %v, want not_found", err)
	}
}

func TestResolveCompleteProgramSong(t *testing.T) {
	setTestClient(t, func(r *http.Request) (*http.Response, error) {
		if r.URL.Path == "/eapi/dj/program/detail" {
			t.Fatal("unexpected program request")
		}
		return jsonResponse(`{"/api/v3/song/detail":{"songs":[{"id":123,"name":"Song","dt":2000,"ar":[{"name":"A"}],"al":{"name":"Album","picUrl":"https://p1/a.jpg"}}]},"/api/song/enhance/player/url/v1":{"data":[]}}`), nil
	})
	track, err := resolve(pluginsdk.Ref{ID: "123", Sub: "2061"})
	var noAudio *pluginsdk.NoAudio
	if !errors.As(err, &noAudio) || track.PageURL != programURL(2061) || track.ShareText != songURL(123) {
		t.Fatalf("resolve = %+v, %v", track, err)
	}
}

func TestResolve(t *testing.T) {
	const detail = `{"songs":[{"id":123,"name":"Song","dt":2000,"ar":[{"name":"A"}],"al":{"name":"Album","picUrl":"https://p1.music.126.net/a.jpg"}}]}`
	setTestClient(t, func(*http.Request) (*http.Response, error) {
		return jsonResponse(`{"/api/v3/song/detail":` + detail + `,"/api/song/enhance/player/url/v1":{"code":200,"data":[{"url":"https://m8.music.126.net/1.mp3","size":32000,"md5":"abc"}]}}`), nil
	})
	host := plugintest.New(t)
	track, err := (provider{}).Resolve(&pluginsdk.Context{}, pluginsdk.Ref{ID: "123"})
	if err != nil {
		t.Fatal(err)
	}
	if len(host.Logs) != 1 || host.Logs[0].Level != pluginsdk.LevelDebug ||
		!strings.Contains(host.Logs[0].Message, "MP3（128 kbps，0.03 MiB）") || strings.Contains(host.Logs[0].Message, "://") {
		t.Fatalf("unexpected resolve log: %+v", host.Logs)
	}
	if track.AudioURL != "https://m8.music.126.net/1.mp3" || track.Ext != "mp3" || track.Size != 32000 || track.MD5 != "abc" {
		t.Errorf("track = %+v", track)
	}
	if track.BitRate != 128000 || track.ProviderName != displayName || track.TagFormat != "netease163key" {
		t.Errorf("track metadata = %+v", track)
	}
	if track.PageURL != songPageURL(123) || track.ShareText != songURL(123) {
		t.Errorf("track links = %q / %q", track.PageURL, track.ShareText)
	}
	if track.Download.HostReplace["m8."] != "m7." || !track.Download.ForceHTTPS {
		t.Errorf("download policy = %+v", track.Download)
	}
	if payload, ok := track.TagPayload.(marker.MarkerData); !ok || payload.MusicId != 123 {
		t.Errorf("tag payload = %#v", track.TagPayload)
	}
}

func TestResolveNoAudio(t *testing.T) {
	const detail = `{"songs":[{"id":123,"name":"Song","dt":1000,"ar":[{"name":"A"}],"al":{"name":"Album"}}]}`
	setTestClient(t, func(*http.Request) (*http.Response, error) {
		return jsonResponse(`{"/api/v3/song/detail":` + detail + `,"/api/song/enhance/player/url/v1":{"code":200,"data":[{"url":"","code":404,"fee":1}]}}`), nil
	})
	track, err := resolve(pluginsdk.Ref{ID: "123"})
	var noAudio *pluginsdk.NoAudio
	if !errors.As(err, &noAudio) || noAudio.Code != 404 || noAudio.Fee != 1 || noAudio.Reason != "需要网易云黑胶 VIP" {
		t.Fatalf("err = %v", err)
	}
	if track == nil || track.Title != "Song" || track.AudioURL != "" || track.TagPayload != nil {
		t.Errorf("track = %+v", track)
	}
}

func TestResolveTrial(t *testing.T) {
	setTestClient(t, func(*http.Request) (*http.Response, error) {
		return jsonResponse(`{
			"/api/v3/song/detail":{"songs":[{"id":123,"name":"Song","dt":180000}]},
			"/api/song/enhance/player/url/v1":{"code":200,"data":[{
				"code":200,"url":"https://m8.music.126.net/preview.mp3","freeTrialInfo":{"start":0,"end":30}
			}]}
		}`), nil
	})
	track, err := resolve(pluginsdk.Ref{ID: "123"})
	var blocked *pluginsdk.NoAudio
	if !errors.As(err, &blocked) || !strings.Contains(blocked.Reason, "试听") ||
		track == nil || track.Title != "Song" || track.AudioURL != "" || track.TagPayload != nil {
		t.Fatalf("trial returned %+v, %v", track, err)
	}
}

func TestResolveNotFound(t *testing.T) {
	setTestClient(t, func(*http.Request) (*http.Response, error) {
		return jsonResponse(`{"/api/v3/song/detail":{"songs":[]},"/api/song/enhance/player/url/v1":{"data":[]}}`), nil
	})
	_, err := resolve(pluginsdk.Ref{ID: "123"})
	var pe *pluginsdk.Error
	if !errors.As(err, &pe) || pe.Code != "not_found" {
		t.Errorf("err = %v, want not_found", err)
	}
}

// Sub 为节目 ID 时，resolve 用节目详情补全 song/detail 缺失的专辑/封面/艺术家。
func TestResolveProgramEnrich(t *testing.T) {
	setTestClient(t, func(r *http.Request) (*http.Response, error) {
		switch r.URL.Path {
		case "/eapi/dj/program/detail":
			return jsonResponse(`{"code":200,"program":{"id":2061,"name":"Radio","coverUrl":"https://p1.music.126.net/cover.jpg","mainSong":{"id":123,"name":"Song","artists":[{"id":9,"name":"DJ A"}]}}}`), nil
		default:
			return jsonResponse(`{"/api/v3/song/detail":{"songs":[{"id":123,"name":"Song","dt":2000,"ar":[],"al":{"name":"","picUrl":""}}]},"/api/song/enhance/player/url/v1":{"code":200,"data":[{"url":"https://m8.music.126.net/1.mp3","size":32000,"md5":"abc"}]}}`), nil
		}
	})
	track, err := resolve(pluginsdk.Ref{ID: "123", Sub: "2061"})
	if err != nil {
		t.Fatal(err)
	}
	if track.Album != "Radio" || track.CoverURL != "https://p1.music.126.net/cover.jpg?param=1000y1000" {
		t.Errorf("program enrich missing: album=%q cover=%q", track.Album, track.CoverURL)
	}
	if len(track.Artists) != 1 || track.Artists[0] != "DJ A" {
		t.Errorf("artists = %v, want [DJ A]", track.Artists)
	}
	if track.PageURL != programURL(2061) || track.ShareText != songURL(123) {
		t.Errorf("links = %q / %q", track.PageURL, track.ShareText)
	}
}

func TestSearch(t *testing.T) {
	var gotCookie string
	setTestClient(t, func(r *http.Request) (*http.Response, error) {
		gotCookie = r.Header.Get("Cookie")
		return jsonResponse(`{"code":200,"result":{"songCount":1,"songs":[{"id":123,"name":"Song","duration":1000,"artists":[{"name":"A"},{"name":"B"}],"album":{"name":"Album"}}]}}`), nil
	})
	client.SetMUSICU("user-music-u")
	items, total, err := (provider{}).Search(&pluginsdk.Context{}, "keyword", 10, 0)
	if err != nil || total != 1 || len(items) != 1 {
		t.Fatalf("search = %+v, %d, %v", items, total, err)
	}
	item := items[0]
	if item.ID != "123" || item.Title != "Song" || item.Album != "Album" || strings.Join(item.Artists, "/") != "A/B" {
		t.Errorf("item = %+v", item)
	}
	if item.PageURL != songPageURL(123) || item.ShareText != songURL(123) {
		t.Errorf("item links = %q / %q", item.PageURL, item.ShareText)
	}
	if !strings.Contains(gotCookie, "MUSIC_U=user-music-u") {
		t.Errorf("expected MUSIC_U in cookie, got %q", gotCookie)
	}
}

func TestSearchFallbackEndpoints(t *testing.T) {
	host := plugintest.New(t)
	var paths []string
	setTestClient(t, func(r *http.Request) (*http.Response, error) {
		paths = append(paths, r.URL.Path)
		switch r.URL.Path {
		case "/eapi/v1/search/song/get":
			return jsonResponse(`{"code":405,"msg":"操作频繁"}`), nil
		case "/eapi/search/get":
			return jsonResponse(`{"code":406,"msg":"操作频繁"}`), nil
		case "/eapi/cloudsearch/pc":
			return jsonResponse(`{"code":200,"result":{"songCount":1,"songs":[{"id":456,"name":"CloudSong","dt":2000,"ar":[{"name":"C"}],"al":{"name":"CloudAlbum"}}]}}`), nil
		}
		return jsonResponse(`{"code":404}`), nil
	})
	now := time.Unix(1_800_000_000, 0)
	client.now = func() time.Time { return now }

	items, total, err := (provider{}).Search(&pluginsdk.Context{}, "keyword", 10, 0)
	if err != nil || total != 1 || len(items) != 1 {
		t.Fatalf("search = %+v, %d, %v", items, total, err)
	}
	if items[0].ID != "456" || items[0].Title != "CloudSong" || items[0].Album != "CloudAlbum" || items[0].Artists[0] != "C" {
		t.Errorf("unexpected item: %+v", items[0])
	}
	if strings.Join(paths, ",") != "/eapi/v1/search/song/get,/eapi/search/get,/eapi/cloudsearch/pc" {
		t.Errorf("paths = %v", paths)
	}

	// 另一个实例通过宿主 KV 跳过被限的接口。
	client = newAPIClient(client.http, "hires")
	client.now = func() time.Time { return now }
	paths = nil
	now = now.Add(searchCooldown - time.Minute)
	if _, _, err := (provider{}).Search(&pluginsdk.Context{}, "keyword", 10, 8); err != nil {
		t.Fatal(err)
	}
	if strings.Join(paths, ",") != "/eapi/cloudsearch/pc" {
		t.Errorf("冷却期内 paths = %v", paths)
	}

	// 共享状态暂时不可用时，本实例仍应遵守已经读到的冷却时间。
	clear(host.KV)
	paths = nil
	if _, _, err := (provider{}).Search(&pluginsdk.Context{}, "keyword", 10, 16); err != nil {
		t.Fatal(err)
	}
	if strings.Join(paths, ",") != "/eapi/cloudsearch/pc" {
		t.Errorf("本地冷却期内 paths = %v", paths)
	}

	// 冷却结束后恢复优先使用主接口
	paths = nil
	now = now.Add(time.Minute)
	_, _, _ = (provider{}).Search(&pluginsdk.Context{}, "keyword", 10, 0)
	if len(paths) == 0 || paths[0] != "/eapi/v1/search/song/get" {
		t.Errorf("冷却结束后 paths = %v", paths)
	}
}

func TestSearchErrorCode(t *testing.T) {
	var requests int
	setTestClient(t, func(r *http.Request) (*http.Response, error) {
		requests++
		return jsonResponse(`{"msg":"操作频繁，请稍候再试","code":405,"message":"操作频繁，请稍候再试"}`), nil
	})
	_, _, err := (provider{}).Search(&pluginsdk.Context{}, "keyword", 10, 0)
	var pe *pluginsdk.Error
	if !errors.As(err, &pe) || pe.Code != "rate_limited" {
		t.Fatalf("全部接口风控时应返回 rate_limited, got %v", err)
	}
	// 全部接口都在冷却时仍尝试一次，而不是直接失败
	requests = 0
	if _, _, err := (provider{}).Search(&pluginsdk.Context{}, "keyword", 10, 0); err == nil || requests != 1 {
		t.Errorf("全部冷却时 requests = %d, err = %v", requests, err)
	}

	// 非风控错误不换接口
	var paths []string
	setTestClient(t, func(r *http.Request) (*http.Response, error) {
		paths = append(paths, r.URL.Path)
		return jsonResponse(`{"code":400}`), nil
	})
	if _, _, err := (provider{}).Search(&pluginsdk.Context{}, "keyword", 10, 0); err == nil || len(paths) != 1 {
		t.Errorf("非风控错误 paths = %v, err = %v", paths, err)
	}
}

func TestLyrics(t *testing.T) {
	setTestClient(t, func(*http.Request) (*http.Response, error) {
		return jsonResponse(`{"/api/song/lyric":{"lrc":{"lyric":"[00:00.00]lyric"}},"/api/v3/song/detail":{"songs":[{"id":123,"name":"Song","ar":[{"name":"A"}],"al":{"name":"Album"}}]}}`), nil
	})
	lyric, err := lyrics(pluginsdk.Ref{ID: "123"})
	if err != nil || lyric.LRC != "[00:00.00]lyric" || lyric.Title != "Song" || lyric.Album != "Album" {
		t.Fatalf("lyrics = %+v, %v", lyric, err)
	}
	if _, err := lyrics(pluginsdk.Ref{ID: "1", Sub: "program"}); err == nil {
		t.Error("program lyrics should fail")
	}
}

func TestNoAudioReason(t *testing.T) {
	for _, c := range []struct {
		code, fee int
		want      string
	}{
		{404, 0, "无版权或已下架"},
		{-110, 4, "需要单独购买专辑"},
		{-110, 1, "需要网易云黑胶 VIP"},
		{-460, 0, "网易云未提供下载地址（code -460）"},
	} {
		if got := noAudioReason(c.code, c.fee); got != c.want {
			t.Errorf("noAudioReason(%d, %d) = %q, want %q", c.code, c.fee, got, c.want)
		}
	}
}

func TestCoverURL(t *testing.T) {
	for in, want := range map[string]string{
		"":                               "",
		"https://p1/a.jpg":               "https://p1/a.jpg?param=1000y1000",
		"https://p1/a.jpg?x=1":           "https://p1/a.jpg?x=1&param=1000y1000",
		"https://p1/a.jpg?param=300y300": "https://p1/a.jpg?param=300y300",
	} {
		if got := coverURL(in); got != want {
			t.Errorf("coverURL(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestBatchErrors(t *testing.T) {
	const detail = `"/api/v3/song/detail":{"code":200,"songs":[{"id":123,"name":"Song"}]}`
	for _, tc := range []struct {
		body string
		code string
	}{
		{`{"code":301}`, pluginsdk.CodeAuthRequired},
		{`{"code":405}`, pluginsdk.CodeRateLimited},
		{`{"code":500}`, pluginsdk.CodeInternal},
		{`{"code":200}`, pluginsdk.CodeInternal},
		{`{"/api/v3/song/detail":{"code":500},"/api/song/enhance/player/url/v1":{"data":[]}}`, pluginsdk.CodeInternal},
		{`{"/api/v3/song/detail":{"code":404}}`, pluginsdk.CodeNotFound},
		{`{` + detail + `}`, pluginsdk.CodeInternal},
		{`{` + detail + `,"/api/song/enhance/player/url/v1":{"code":406}}`, pluginsdk.CodeRateLimited},
		{`{` + detail + `,"/api/song/enhance/player/url/v1":{"code":500}}`, pluginsdk.CodeInternal},
		{`{` + detail + `,"/api/song/enhance/player/url/v1":{"data":[{"code":405}]}}`, pluginsdk.CodeRateLimited},
	} {
		setTestClient(t, func(*http.Request) (*http.Response, error) {
			return jsonResponse(tc.body), nil
		})
		_, err := resolve(pluginsdk.Ref{ID: "123"})
		var pe *pluginsdk.Error
		if !errors.As(err, &pe) || pe.Code != tc.code {
			t.Errorf("%s: got %v, want %s", tc.body, err, tc.code)
		}
	}
	setTestClient(t, func(*http.Request) (*http.Response, error) {
		return jsonResponse(`{` + detail + `,"/api/song/lyric":{"code":405}}`), nil
	})
	_, err := lyrics(pluginsdk.Ref{ID: "123"})
	var pe *pluginsdk.Error
	if !errors.As(err, &pe) || pe.Code != pluginsdk.CodeRateLimited {
		t.Errorf("lyrics: got %v, want rate_limited", err)
	}
}

func TestSearchStopsBeforeDeadline(t *testing.T) {
	h := plugintest.New(t)
	h.SetDeadline(time.Now().Add(500 * time.Millisecond))
	calls := 0
	setTestClient(t, func(r *http.Request) (*http.Response, error) { calls++; return jsonResponse(`{"code":405}`), nil })
	err := h.Call("provider.search", map[string]any{"keyword": "test", "limit": 10}, nil, nil)
	if e, ok := errors.AsType[*pluginsdk.Error](err); !ok || e.Code != pluginsdk.CodeRateLimited || calls != 1 {
		t.Fatalf("search calls = %d, error = %v", calls, err)
	}
}
