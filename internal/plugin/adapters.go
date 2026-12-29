package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/XiaoMengXinX/TuneweaveBot/internal/logging"
	"github.com/XiaoMengXinX/TuneweaveBot/internal/provider"
)

// ProviderAdapter 把插件包装成 provider.Provider。
type ProviderAdapter struct {
	plugin         *Plugin
	searchLanguage string
}

func (a *ProviderAdapter) Name() string         { return a.plugin.manifest.Name }
func (a *ProviderAdapter) DisplayName() string  { return a.plugin.manifest.DisplayName }
func (a *ProviderAdapter) Code() string         { return a.plugin.manifest.Code }
func (a *ProviderAdapter) AuthFallback() string { return a.plugin.manifest.AuthFallback }
func (a *ProviderAdapter) LinkHosts() []string  { return a.plugin.manifest.LinkHosts }

func (a *ProviderAdapter) Match(ctx context.Context, text string) (*provider.Ref, bool) {
	return a.match(ctx, map[string]string{"text": text})
}

func (a *ProviderAdapter) MatchAutomatic(ctx context.Context, text string) (*provider.Ref, bool) {
	return a.match(ctx, map[string]string{"text": text, "mode": "auto"})
}

func (a *ProviderAdapter) match(ctx context.Context, input map[string]string) (*provider.Ref, bool) {
	var out struct {
		Ref *provider.Ref `json:"ref"`
	}
	if err := a.plugin.call(ctx, "provider.match", input, nil, &out); err != nil {
		// 匹配失败与出错需要区分：出错时记录日志，否则会被当成"不是链接"而无从排查
		a.plugin.runtime.log.WithContext(ctx).WithField("plugin", a.plugin.manifest.Name).Warnf("provider.match 失败: %v", err)
		return nil, false
	}
	if out.Ref == nil {
		return nil, false
	}
	return out.Ref, true
}

func (a *ProviderAdapter) Canonicalize(ctx context.Context, ref provider.Ref) (provider.Ref, error) {
	var out struct {
		Ref provider.Ref `json:"ref"`
	}
	if err := a.plugin.call(ctx, "provider.canonicalize", map[string]any{"ref": ref}, nil, &out); err != nil {
		return provider.Ref{}, err
	}
	return out.Ref, nil
}

func (a *ProviderAdapter) Resolve(ctx context.Context, ref provider.Ref) (*provider.Track, error) {
	ctx = context.WithValue(ctx, downloadTrackKey{}, ref.ID)
	var out struct {
		Track   *provider.Track `json:"track"`
		NoAudio *struct {
			Code   int    `json:"code"`
			Fee    int    `json:"fee"`
			Reason string `json:"reason"`
		} `json:"no_audio"`
	}
	if err := a.plugin.call(ctx, "provider.resolve", map[string]any{"ref": ref}, nil, &out); err != nil {
		return out.Track, err
	}
	if out.NoAudio != nil {
		return out.Track, &provider.NoAudioError{Code: out.NoAudio.Code, Fee: out.NoAudio.Fee, Reason: out.NoAudio.Reason}
	}
	return out.Track, nil
}

// Metadata 只取展示元数据。插件未实现 provider.metadata 时回退到 resolve，
// 并删掉 resolve 顺带落盘的媒体文件。
func (a *ProviderAdapter) Metadata(ctx context.Context, ref provider.Ref) (*provider.TrackSummary, error) {
	var out struct {
		Track *provider.TrackSummary `json:"track"`
	}
	err := a.plugin.call(ctx, "provider.metadata", map[string]any{"ref": ref}, nil, &out)
	if err == nil {
		if out.Track == nil {
			return nil, provider.ErrNoResult
		}
		return out.Track, nil
	}
	if !errors.Is(err, provider.ErrUnsupported) {
		return nil, fmt.Errorf("歌曲 %s 获取详情失败：%w", logging.Field(ref.ID), err)
	}

	track, err := a.Resolve(ctx, ref)
	if track == nil {
		return nil, err
	}
	if path := a.plugin.runtime.mediaPath(track.AudioURL); path != "" {
		_ = os.Remove(path)
	}
	// 无音频（VIP/无版权）不影响展示元数据
	var noAudio *provider.NoAudioError
	if errors.As(err, &noAudio) {
		err = nil
	}
	return track.Summary(), err
}

func (a *ProviderAdapter) Release(ctx context.Context, ref provider.Ref, locale string) (*provider.Track, error) {
	var out struct {
		Track *provider.Track `json:"track"`
	}
	err := a.plugin.call(ctx, "provider.release", map[string]any{"ref": ref, "locale": locale}, nil, &out)
	return out.Track, err
}

func (a *ProviderAdapter) Recording(ctx context.Context, ref provider.Ref, locale string) (*provider.TrackSummary, error) {
	var out struct {
		Track *provider.TrackSummary `json:"track"`
	}
	err := a.plugin.call(ctx, "provider.recording", map[string]any{"ref": ref, "locale": locale}, nil, &out)
	return out.Track, err
}

func (a *ProviderAdapter) PageURL(ref provider.Ref) string {
	if ref.PageURL != "" {
		return ref.PageURL
	}
	return ref.URL
}

func (a *ProviderAdapter) ShareURL(ref provider.Ref) string {
	if ref.ShareText != "" {
		return ref.ShareText
	}
	return a.PageURL(ref)
}

func (a *ProviderAdapter) SearchLanguage() string { return a.searchLanguage }

func newProviderAdapter(p *Plugin) *ProviderAdapter {
	a := &ProviderAdapter{plugin: p}
	for _, field := range p.manifest.ConfigSchema {
		if field.Key != "language" || field.Type != "string" || field.Secret {
			continue
		}
		a.searchLanguage, _ = field.Default.(string)
		var cfg struct{ Language string }
		if json.Unmarshal(p.config, &cfg) == nil {
			if lang := strings.TrimSpace(cfg.Language); lang != "" {
				a.searchLanguage = lang
			}
		}
		break
	}
	return a
}

func (a *ProviderAdapter) Search(ctx context.Context, keyword string, limit, offset int) ([]provider.TrackSummary, int, error) {
	return a.SearchLocale(ctx, keyword, limit, offset, "")
}

func (a *ProviderAdapter) SearchLocale(ctx context.Context, keyword string, limit, offset int, locale string) ([]provider.TrackSummary, int, error) {
	var out struct {
		Items []provider.TrackSummary `json:"items"`
		Total int                     `json:"total"`
	}
	action := "provider.search"
	in := map[string]any{"keyword": keyword, "limit": limit, "offset": offset}
	if locale != "" {
		action = "provider.search_locale"
		in["locale"] = locale
	}
	err := a.plugin.call(ctx, action, in, nil, &out)
	if err != nil {
		return nil, 0, err
	}
	return out.Items, out.Total, nil
}

func (a *ProviderAdapter) Lyrics(ctx context.Context, ref provider.Ref) (*provider.Lyric, error) {
	var out provider.Lyric
	if err := a.plugin.call(ctx, "provider.lyrics", map[string]any{"ref": ref}, nil, &out); err != nil {
		return nil, fmt.Errorf("歌曲 %s 获取歌词失败：%w", logging.Field(ref.ID), err)
	}
	return &out, nil
}

// RecognizerAdapter 把插件包装成 provider.Recognizer。
type RecognizerAdapter struct {
	plugin *Plugin
}

func (a *RecognizerAdapter) Name() string { return a.plugin.manifest.Name }

func (a *RecognizerAdapter) Recognize(ctx context.Context, audio []byte, mime string) (*provider.Ref, error) {
	var out struct {
		Ref *provider.Ref `json:"ref"`
	}
	err := a.plugin.call(ctx, "recognizer.recognize", map[string]string{"mime": mime}, audio, &out)
	if err != nil {
		return nil, err
	}
	if out.Ref == nil {
		return nil, provider.ErrNoResult
	}
	if out.Ref.Provider == "" {
		out.Ref.Provider = a.Name()
	}
	return out.Ref, nil
}

// AuthAdapter 把插件包装成 provider.Authenticator。
type AuthAdapter struct {
	plugin *Plugin
}

func (a *AuthAdapter) Required() bool { return a.plugin.manifest.AuthRequired }

func (a *AuthAdapter) Name() string { return a.plugin.manifest.Name }

func (a *AuthAdapter) Status(ctx context.Context) (provider.AuthStatus, error) {
	var out provider.AuthStatus
	err := a.plugin.call(ctx, "auth.status", struct{}{}, nil, &out)
	return out, err
}

func (a *AuthAdapter) Begin(ctx context.Context, mode string) (*provider.AuthChallenge, error) {
	var out provider.AuthChallenge
	if err := a.plugin.call(ctx, "auth.begin", map[string]string{"mode": mode}, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (a *AuthAdapter) Poll(ctx context.Context, key string) (*provider.AuthState, error) {
	var out provider.AuthState
	if err := a.plugin.call(ctx, "auth.poll", map[string]string{"key": key}, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (a *AuthAdapter) Submit(ctx context.Context, key, token string) (*provider.AuthState, error) {
	var out provider.AuthState
	if err := a.plugin.call(ctx, "auth.submit", map[string]string{"key": key, "token": token}, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (a *AuthAdapter) Apply(ctx context.Context, credential string) error {
	// 广播到实例池并记录新凭据，避免其它实例及重建实例继续使用旧凭据
	return a.plugin.broadcastCredential(ctx, credential)
}
