package main

import (
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"github.com/XiaoMengXinX/TuneweaveBot/pluginsdk"
)

// 保留 URL 边界，避免把分享文案、相邻链接里的数字拼进 ID。
var linkPattern = regexp.MustCompile(`(?i)(?:[a-z][a-z0-9+.\-]*://|(?:[\w-]+\.)+[\w-]+/)[\w.\-@?^=%&:/~+#]*`)

func positiveID(value string) int {
	id, err := strconv.Atoi(value)
	if err != nil || id <= 0 {
		return 0
	}
	return id
}

func matchLink(text string) *pluginsdk.Ref {
	if !strings.Contains(text, "163") {
		return nil
	}
	for _, raw := range linkPattern.FindAllString(text, -1) {
		raw = strings.TrimRight(raw, ".:")
		if !strings.Contains(raw, "://") {
			raw = "https://" + raw
		}
		u, err := url.Parse(raw)
		if err != nil || !webURL(u) {
			continue
		}
		switch strings.ToLower(u.Host) {
		case "163cn.tv", "163cn.link":
			u = resolveShortLink(client.http, u)
			if u == nil {
				continue
			}
		}
		if ref := musicLinkRef(u); ref != nil {
			return ref
		}
	}
	return nil
}

func webURL(u *url.URL) bool {
	return u.User == nil && (u.Scheme == "http" || u.Scheme == "https")
}

// 只读取短链的第一次跳转，目标与普通链接走相同的校验。
func resolveShortLink(client *http.Client, u *url.URL) *url.URL {
	c := *client
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := c.Get(u.String())
	if err != nil {
		return nil
	}
	defer resp.Body.Close()
	location, err := resp.Location()
	if err != nil || !webURL(location) {
		return nil
	}
	return location
}

func musicLinkRef(u *url.URL) *pluginsdk.Ref {
	host := strings.ToLower(u.Hostname())
	if host != "music.163.com" && !strings.HasSuffix(host, ".music.163.com") {
		return nil
	}
	// 网页版把路由和参数放在 # 后，移动版还可能带 /m/ 前缀。
	path := strings.Trim(u.Path, "/")
	if (path == "" || path == "m") && u.Fragment != "" {
		route, err := url.Parse(u.EscapedFragment())
		if err != nil || route.Host != "" || route.Scheme != "" {
			return nil
		}
		path = strings.Trim(route.Path, "/")
		u = route
	}
	path = strings.TrimPrefix(path, "m/")
	kind, value, _ := strings.Cut(path, "/")
	if value == "" || (kind == "song" && value == "media/outer/url") {
		value = u.Query().Get("id")
	}
	id := positiveID(value)
	if id == 0 {
		return nil
	}
	switch kind {
	case "song":
		ref := songRef(id)
		ref.URL = songURL(id)
		return ref
	case "program", "dj":
		return &pluginsdk.Ref{Provider: providerName, ID: strconv.Itoa(id), Sub: "program", URL: programURL(id), PageURL: programURL(id)}
	}
	return nil
}
