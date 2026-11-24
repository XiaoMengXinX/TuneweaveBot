package main

import (
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	marker "github.com/XiaoMengXinX/163KeyMarker"

	"github.com/XiaoMengXinX/TuneweaveBot/pluginsdk"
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

func TestMatch(t *testing.T) {
	setTestClient(t, func(*http.Request) (*http.Response, error) {
		t.Error("Match 不应发起网络请求")
		return nil, http.ErrNotSupported
	})
	for _, tt := range []struct {
		text string
		want *pluginsdk.Ref
	}{
		{text: "123", want: &pluginsdk.Ref{Provider: providerName, ID: "123", PageURL: songPageURL(123), ShareText: songURL(123)}},
		{text: "https://music.163.com/song?id=456&userid=1", want: &pluginsdk.Ref{Provider: providerName, ID: "456", URL: songURL(456), PageURL: songPageURL(456), ShareText: songURL(456)}},
		{text: "https://music.163.com/#/song?id=789", want: &pluginsdk.Ref{Provider: providerName, ID: "789", URL: songURL(789), PageURL: songPageURL(789), ShareText: songURL(789)}},
		{text: "https://music.163.com/program?id=2061", want: &pluginsdk.Ref{Provider: providerName, ID: "2061", Sub: "program", URL: programURL(2061), PageURL: programURL(2061)}},
		{text: "https://music.163.com/dj?id=2061", want: &pluginsdk.Ref{Provider: providerName, ID: "2061", Sub: "program", URL: programURL(2061), PageURL: programURL(2061)}},
		{text: "雨き声残響"},
		{text: "0"},
		{text: ""},
	} {
		ref := match(tt.text)
		if tt.want == nil {
			if ref != nil {
				t.Errorf("match(%q) = %+v, want nil", tt.text, ref)
			}
			continue
		}
		if ref == nil || *ref != *tt.want {
			t.Errorf("match(%q) = %+v, want %+v", tt.text, ref, tt.want)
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

func TestResolve(t *testing.T) {
	const detail = `{"songs":[{"id":123,"name":"Song","dt":2000,"ar":[{"name":"A"}],"al":{"name":"Album","picUrl":"https://p1.music.126.net/a.jpg"}}]}`
	setTestClient(t, func(*http.Request) (*http.Response, error) {
		return jsonResponse(`{"/api/v3/song/detail":` + detail + `,"/api/song/enhance/player/url/v1":{"code":200,"data":[{"url":"https://m8.music.126.net/1.mp3","size":32000,"md5":"abc"}]}}`), nil
	})
	track, err := resolve(pluginsdk.Ref{ID: "123"})
	if err != nil {
		t.Fatal(err)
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
	if track == nil || track.Title != "Song" || track.AudioURL != "" {
		t.Errorf("track = %+v", track)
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
	items, total, err := client.SearchSongs("keyword", 10, 0)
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
	client.SetMUSICU("user-music-u")

	items, total, err := client.SearchSongs("keyword", 10, 0)
	if err != nil || total != 1 || len(items) != 1 {
		t.Fatalf("search = %+v, %d, %v", items, total, err)
	}
	if items[0].ID != "456" || items[0].Title != "CloudSong" || items[0].Album != "CloudAlbum" || items[0].Artists[0] != "C" {
		t.Errorf("unexpected item: %+v", items[0])
	}
	if strings.Join(paths, ",") != "/eapi/v1/search/song/get,/eapi/search/get,/eapi/cloudsearch/pc" {
		t.Errorf("paths = %v", paths)
	}

	// 冷却期内跳过被限的接口，不再重复触发风控
	paths = nil
	now = now.Add(searchCooldown - time.Minute)
	if _, _, err := client.SearchSongs("keyword", 10, 8); err != nil {
		t.Fatal(err)
	}
	if strings.Join(paths, ",") != "/eapi/cloudsearch/pc" {
		t.Errorf("冷却期内 paths = %v", paths)
	}

	// 冷却结束后恢复优先使用主接口
	paths = nil
	now = now.Add(2 * time.Minute)
	_, _, _ = client.SearchSongs("keyword", 10, 0)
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
	_, _, err := client.SearchSongs("keyword", 10, 0)
	var pe *pluginsdk.Error
	if !errors.As(err, &pe) || pe.Code != "rate_limited" {
		t.Fatalf("全部接口风控时应返回 rate_limited, got %v", err)
	}
	// 全部接口都在冷却时仍尝试一次，而不是直接失败
	requests = 0
	if _, _, err := client.SearchSongs("keyword", 10, 0); err == nil || requests != 1 {
		t.Errorf("全部冷却时 requests = %d, err = %v", requests, err)
	}

	// 非风控错误不换接口
	var paths []string
	setTestClient(t, func(r *http.Request) (*http.Response, error) {
		paths = append(paths, r.URL.Path)
		return jsonResponse(`{"code":400}`), nil
	})
	if _, _, err := client.SearchSongs("keyword", 10, 0); err == nil || len(paths) != 1 {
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
