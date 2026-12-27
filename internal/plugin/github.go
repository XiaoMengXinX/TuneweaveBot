package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"
)

var githubDownload = regexp.MustCompile(`^https://github\.com/([a-zA-Z0-9-]+/[a-zA-Z0-9_.-]+)/releases/latest/download/([a-zA-Z0-9_.+-]+)$`)

func (m *Manager) githubRelease(ctx context.Context, manifest Manifest, token string) (updateFile, updateFile, error) {
	version := githubDownload.FindStringSubmatch(manifest.VersionURL)
	wasm := githubDownload.FindStringSubmatch(manifest.UpdateURL)
	if version == nil || wasm == nil || version[1] != wasm[1] || version[2] == wasm[2] ||
		strings.HasSuffix(version[1], "/.") || strings.HasSuffix(version[1], "/..") {
		return updateFile{}, updateFile{}, errors.New("配置 github_token 后，版本和插件地址须指向同一 GitHub 仓库的 releases/latest/download 下的不同附件")
	}

	base := "https://api.github.com/repos/" + version[1] + "/releases/"
	body, err := m.fetch(ctx, updateFile{url: base + "latest", token: token, accept: "application/vnd.github+json"}, 1<<20)
	if err != nil {
		return updateFile{}, updateFile{}, err
	}
	var release struct {
		Assets []struct {
			ID   int64  `json:"id"`
			Name string `json:"name"`
		} `json:"assets"`
	}
	if err := json.Unmarshal(body, &release); err != nil {
		return updateFile{}, updateFile{}, fmt.Errorf("解析 GitHub Release 失败: %w", err)
	}
	// 只信任附件 ID，鉴权请求的域名和路径由宿主构造。
	var info, plugin updateFile
	for _, asset := range release.Assets {
		if asset.ID <= 0 {
			continue
		}
		file := updateFile{url: fmt.Sprintf("%sassets/%d", base, asset.ID), token: token, accept: "application/octet-stream"}
		switch asset.Name {
		case version[2]:
			info = file
		case wasm[2]:
			plugin = file
		}
	}
	if info.url == "" || plugin.url == "" {
		return updateFile{}, updateFile{}, fmt.Errorf("GitHub Release 须包含 %s 和 %s", version[2], wasm[2])
	}
	return info, plugin, nil
}

func githubRedirect(req *http.Request, via []*http.Request) error {
	host := strings.ToLower(req.URL.Hostname())
	port := req.URL.Port()
	subdomain, storage := strings.CutSuffix(host, ".githubusercontent.com")
	if len(via) >= 10 || req.URL.Scheme != "https" || req.URL.User != nil ||
		(port != "" && port != "443") ||
		(host != "api.github.com" && host != "github.com" && !(storage && subdomain != "")) {
		return errors.New("GitHub 更新地址重定向异常")
	}
	req.Header.Del("Referer")
	if host != "api.github.com" {
		req.Header.Del("Authorization")
	}
	return nil
}
