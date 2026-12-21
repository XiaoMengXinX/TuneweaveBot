// Package selfupdate 下载并安装官方 GitHub Release 中的主程序。
package selfupdate

import (
	"context"
	"crypto/sha256"
	"debug/buildinfo"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"golang.org/x/mod/semver"
)

const (
	repository  = "XiaoMengXinX/TuneweaveBot"
	latestURL   = "https://api.github.com/repos/" + repository + "/releases/latest"
	commandPath = "github.com/" + repository + "/cmd/tuneweavebot"
)

type asset struct {
	Name   string `json:"name"`
	Size   int64  `json:"size"`
	Digest string `json:"digest"`
}

func assetName() string {
	name := "TuneweaveBot_" + runtime.GOOS + "_" + runtime.GOARCH
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	return name
}

func get(ctx context.Context, client *http.Client, address string) (io.ReadCloser, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		// GitHub 的下载重定向包含临时签名。
		if e, ok := errors.AsType[*url.Error](err); ok {
			err = e.Err
		}
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		return nil, fmt.Errorf("GitHub HTTP %d", resp.StatusCode)
	}
	return resp.Body, nil
}

func latest(ctx context.Context, client *http.Client, current string) (string, asset, error) {
	body, err := get(ctx, client, latestURL)
	if err != nil {
		return "", asset{}, err
	}
	defer body.Close()
	var release struct {
		Tag        string  `json:"tag_name"`
		Draft      bool    `json:"draft"`
		Prerelease bool    `json:"prerelease"`
		Assets     []asset `json:"assets"`
	}
	if err := json.NewDecoder(io.LimitReader(body, 1<<20)).Decode(&release); err != nil {
		return "", asset{}, err
	}
	tag := release.Tag
	if release.Draft || release.Prerelease || tag == "" || semver.Canonical(tag) != tag || semver.Prerelease(tag) != "" {
		return "", asset{}, errors.New("GitHub 未返回有效的正式版本")
	}
	if semver.Compare(tag, current) <= 0 {
		return "", asset{}, nil
	}
	for _, a := range release.Assets {
		if a.Name == assetName() {
			sum, ok := strings.CutPrefix(a.Digest, "sha256:")
			if _, err := hex.DecodeString(sum); !ok || err != nil || len(sum) != sha256.Size*2 || a.Size <= 0 {
				return "", asset{}, errors.New("主程序附件缺少有效的大小或 SHA256")
			}
			return tag, a, nil
		}
	}
	return "", asset{}, fmt.Errorf("%s 缺少 %s", tag, assetName())
}

// Update 持有已校验的同目录临时文件。停止 Bot 后调用 Apply，放弃更新时调用 Discard。
type Update struct {
	Version        string
	target, staged string
	original       os.FileInfo
}

// Release 固定管理员看到的版本、平台附件和校验值。
type Release struct {
	Version string
	current string
	asset   asset
	client  *http.Client
}

// Check 只读取正式版元数据。已经是最新版本时返回 nil。
func Check(ctx context.Context, client *http.Client, current string) (*Release, error) {
	if !semver.IsValid(current) {
		return nil, errors.New("无法确定当前主程序版本")
	}
	c := *client
	c.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		host := strings.ToLower(req.URL.Hostname())
		if req.URL.Scheme != "https" || (host != "github.com" && !strings.HasSuffix(host, ".githubusercontent.com")) || len(via) >= 10 {
			return errors.New("GitHub 更新地址重定向异常")
		}
		return nil
	}
	tag, a, err := latest(ctx, &c, current)
	if err != nil || tag == "" {
		return nil, err
	}
	return &Release{Version: tag, current: current, asset: a, client: &c}, nil
}

// Prepare 在管理员确认后下载并校验指定版本。
func (r *Release) Prepare(ctx context.Context) (*Update, error) {
	path, err := os.Executable()
	if err != nil {
		return nil, err
	}
	path, err = filepath.EvalSymlinks(path)
	if err != nil {
		return nil, err
	}
	// 运维可能已经在进程运行期间手动部署了另一个版本。
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if err := checkBinary(path, r.current); err != nil {
		return nil, fmt.Errorf("当前程序文件已变更: %w", err)
	}
	return stage(ctx, r.client, path, r.Version, r.asset, info)
}

func stage(ctx context.Context, client *http.Client, path, tag string, a asset, info os.FileInfo) (*Update, error) {
	body, err := get(ctx, client, "https://github.com/"+repository+"/releases/download/"+tag+"/"+a.Name)
	if err != nil {
		return nil, err
	}
	defer body.Close()
	f, err := os.CreateTemp(filepath.Dir(path), ".tuneweave-update-*")
	if err != nil {
		return nil, err
	}
	u := &Update{Version: tag, target: path, staged: f.Name(), original: info}
	err = errors.Join(writeBinary(f, body, a, info.Mode().Perm()), f.Close())
	if err == nil {
		err = checkBinary(u.staged, tag)
	}
	if err != nil {
		u.Discard()
		return nil, err
	}
	return u, nil
}

func writeBinary(f *os.File, body io.Reader, a asset, mode os.FileMode) error {
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(f, h), io.LimitReader(body, a.Size+1))
	if err != nil {
		return err
	}
	if n != a.Size || !strings.EqualFold("sha256:"+hex.EncodeToString(h.Sum(nil)), a.Digest) {
		return errors.New("主程序大小或 SHA256 校验失败")
	}
	if err := f.Chmod(mode); err != nil {
		return err
	}
	return f.Sync()
}

func checkBinary(path, tag string) error {
	info, err := buildinfo.ReadFile(path)
	if err != nil {
		return err
	}
	var goos, arch string
	for _, s := range info.Settings {
		switch s.Key {
		case "GOOS":
			goos = s.Value
		case "GOARCH":
			arch = s.Value
		}
	}
	if info.Path != commandPath || info.Main.Version != tag || goos != runtime.GOOS || arch != runtime.GOARCH {
		return fmt.Errorf("主程序构建信息与 %s %s 不匹配", tag, assetName())
	}
	return nil
}

func (u *Update) Discard() { _ = os.Remove(u.staged) }

// Apply 保留一份旧程序。新进程无法启动时，恢复磁盘上的旧版本。
func (u *Update) Apply() error {
	return u.apply(restart)
}

func (u *Update) apply(start func(string) error) error {
	defer u.Discard()
	current, err := os.Lstat(u.target)
	if err != nil {
		return err
	}
	if !os.SameFile(u.original, current) {
		return errors.New("下载期间主程序已被替换")
	}
	backup := u.target + ".previous"
	if prev, err := os.Lstat(backup); err == nil {
		if !prev.Mode().IsRegular() {
			return fmt.Errorf("备份路径已被占用: %s", backup)
		}
		info, err := buildinfo.ReadFile(backup)
		if err != nil || info.Path != commandPath {
			return fmt.Errorf("备份路径已被其他文件占用: %s", backup)
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	if err := replace(u.target, u.staged, backup); err != nil {
		return err
	}
	if err := start(u.target); err != nil {
		return errors.Join(err, os.Rename(backup, u.target))
	}
	return nil
}
