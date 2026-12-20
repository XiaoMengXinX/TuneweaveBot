package provider

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
)

// Registry 管理已启用的 provider，并负责默认 provider 与 provider:id 解析。
// 没有 provider 时默认 provider 为空，匹配无结果，未指定来源的搜索返回 ErrNoProvider。
type Registry struct {
	providers   map[string]Provider
	order       []string
	defaultName string
}

// NewRegistry 按注册顺序登记 provider。preferred 已注册时作为默认 provider，
// 否则选择第一个 provider。
func NewRegistry(preferred string, providers ...Provider) (*Registry, error) {
	r := &Registry{providers: make(map[string]Provider, len(providers))}
	for _, p := range providers {
		name := p.Name()
		if name == "" {
			return nil, fmt.Errorf("provider 名称不能为空")
		}
		if _, ok := r.providers[name]; ok {
			return nil, fmt.Errorf("provider %q 重复注册", name)
		}
		r.providers[name] = p
		r.order = append(r.order, name)
	}
	if _, ok := r.providers[preferred]; ok {
		r.defaultName = preferred
	} else if len(r.order) > 0 {
		r.defaultName = r.order[0]
	}
	return r, nil
}

// DefaultName 返回默认 provider 的名称，没有 provider 时为空。
func (r *Registry) DefaultName() string { return r.defaultName }

// DefaultRef 把不带来源的歌曲 ID 归到默认 provider。
func (r *Registry) DefaultRef(id string) (Ref, bool) {
	return Ref{Provider: r.defaultName, ID: id}, r.defaultName != ""
}

func (r *Registry) Get(name string) (Provider, bool) {
	p, ok := r.providers[name]
	return p, ok
}

// Lookup 把 provider 名或短 code 解析为已启用的 provider。
func (r *Registry) Lookup(nameOrCode string) (Provider, bool) {
	if p, ok := r.providers[nameOrCode]; ok {
		return p, true
	}
	for _, name := range r.order {
		if r.providers[name].Code() == nameOrCode {
			return r.providers[name], true
		}
	}
	return nil, false
}

func (r *Registry) Enabled() []Provider {
	out := make([]Provider, 0, len(r.order))
	for _, name := range r.order {
		out = append(out, r.providers[name])
	}
	return out
}

// Match 先识别 provider:id，再按默认 provider、注册顺序尝试各 provider 的 Match。
func (r *Registry) Match(ctx context.Context, text string) (*Ref, Provider, bool) {
	return r.match(ctx, text, false)
}

// MatchAutomatic 用于普通聊天消息，允许平台过滤无关链接。
func (r *Registry) MatchAutomatic(ctx context.Context, text string) (*Ref, Provider, bool) {
	return r.match(ctx, text, true)
}

func (r *Registry) match(ctx context.Context, text string, automatic bool) (*Ref, Provider, bool) {
	if ref, p, ok := r.matchExplicit(ctx, text, automatic); ok {
		return ref, p, true
	}
	// 默认 provider 优先，其余保持注册顺序
	order := r.order
	if i := slices.Index(order, r.defaultName); i > 0 {
		order = slices.Concat([]string{r.defaultName}, order[:i], order[i+1:])
	}
	for _, name := range order {
		p := r.providers[name]
		if !mayMatch(p, text) {
			continue
		}
		match := p.Match
		if filter, ok := p.(interface {
			MatchAutomatic(context.Context, string) (*Ref, bool)
		}); automatic && ok {
			match = filter.MatchAutomatic
		}
		ref, ok := match(ctx, text)
		if !ok || ref == nil {
			continue
		}
		ref.Provider = name
		return ref, p, true
	}
	return nil, nil, false
}

// MatchProvider 只在指定 provider 上匹配。
func (r *Registry) MatchProvider(ctx context.Context, name, text string) (*Ref, bool) {
	p, ok := r.providers[name]
	if !ok || !mayMatch(p, text) {
		return nil, false
	}
	ref, ok := p.Match(ctx, text)
	if !ok || ref == nil {
		return nil, false
	}
	ref.Provider = name
	return ref, true
}

// mayMatch 用 LinkHosts 在本地预筛，避免为不相关的链接占用插件实例。
// 不像链接的文本（纯 ID、URI）不预筛。
func mayMatch(p Provider, text string) bool {
	lp, ok := p.(LinkHostsProvider)
	if !ok || !LooksLikeLink(text) {
		return true
	}
	hosts := lp.LinkHosts()
	if len(hosts) == 0 {
		return true
	}
	text = strings.ToLower(text)
	for _, host := range hosts {
		if strings.Contains(text, strings.ToLower(host)) {
			return true
		}
	}
	return false
}

// matchExplicit 识别 provider:id。聊天消息里以来源名加冒号开头的文本未必是点歌，
// automatic 时只接受插件认可的 ID。
func (r *Registry) matchExplicit(ctx context.Context, text string, automatic bool) (*Ref, Provider, bool) {
	text = strings.TrimSpace(text)
	name, id, ok := strings.Cut(text, ":")
	if !ok || name == "" || id == "" {
		return nil, nil, false
	}
	// 支持 provider 名或短 code（如 ne:123）
	p, ok := r.Lookup(name)
	if !ok {
		return nil, nil, false
	}
	// 插件可识别带前缀的别名并标记需要归一的 ID。
	if ref, ok := r.MatchProvider(ctx, p.Name(), text); ok {
		return ref, p, true
	}
	if automatic {
		return nil, nil, false
	}
	return &Ref{Provider: p.Name(), ID: id}, p, true
}

func (r *Registry) Canonicalize(ctx context.Context, ref Ref) (Ref, error) {
	p, ok := r.providers[ref.Provider]
	if !ok {
		return Ref{}, fmt.Errorf("%w: provider %q", ErrNotFound, ref.Provider)
	}
	out, err := p.Canonicalize(ctx, ref)
	if err != nil {
		return Ref{}, err
	}
	if out.Provider == "" {
		out.Provider = ref.Provider
	}
	return out, nil
}

func (r *Registry) Resolve(ctx context.Context, ref Ref) (*Track, error) {
	p, ok := r.providers[ref.Provider]
	if !ok {
		return nil, fmt.Errorf("%w: provider %q", ErrNotFound, ref.Provider)
	}
	track, err := p.Resolve(ctx, ref)
	if track != nil && track.Ref.Provider == "" {
		track.Ref.Provider = ref.Provider
	}
	return track, err
}

// ShareURL 返回 inline 分享查询用的链接；provider 未实现 ShareURLProvider 时使用 PageURL。
func (r *Registry) ShareURL(ref Ref) string {
	p, ok := r.providers[ref.Provider]
	if !ok {
		return ref.URL
	}
	if sp, ok := p.(ShareURLProvider); ok {
		return sp.ShareURL(ref)
	}
	return p.PageURL(ref)
}

// Metadata 只获取展示元数据；provider 未实现 MetadataProvider 时回退到 Resolve。
func (r *Registry) Metadata(ctx context.Context, ref Ref) (*TrackSummary, error) {
	p, ok := r.providers[ref.Provider]
	if !ok {
		return nil, fmt.Errorf("%w: provider %q", ErrNotFound, ref.Provider)
	}
	if mp, ok := p.(MetadataProvider); ok {
		summary, err := mp.Metadata(ctx, ref)
		if summary != nil && summary.Ref.Provider == "" {
			summary.Ref.Provider = ref.Provider
		}
		return summary, err
	}
	track, err := p.Resolve(ctx, ref)
	if track == nil {
		return nil, err
	}
	// 无音频（VIP/无版权）不影响展示元数据，仍返回标题等信息
	var noAudio *NoAudioError
	if errors.As(err, &noAudio) {
		err = nil
	}
	return track.Summary(), err
}

// Recording 只请求录音元数据，缺少该能力时不能回退到 Resolve。
func (r *Registry) Recording(ctx context.Context, ref Ref, locale string) (*TrackSummary, error) {
	p, ok := r.providers[ref.Provider].(interface {
		Recording(context.Context, Ref, string) (*TrackSummary, error)
	})
	if !ok {
		return nil, ErrUnsupported
	}
	t, err := p.Recording(ctx, ref, locale)
	if err != nil {
		return nil, err
	}
	if t == nil || t.ID != ref.ID || (t.Provider != "" && t.Provider != ref.Provider) {
		return nil, ErrNoResult
	}
	return t, nil
}

func (r *Registry) Search(ctx context.Context, name, keyword string, limit, offset int) ([]TrackSummary, int, error) {
	return r.SearchLocale(ctx, name, keyword, limit, offset, "")
}

func (r *Registry) SearchLocale(ctx context.Context, name, keyword string, limit, offset int, locale string) ([]TrackSummary, int, error) {
	if name == "" {
		if name = r.defaultName; name == "" {
			return nil, 0, ErrNoProvider
		}
	}
	p, ok := r.providers[name]
	if !ok {
		return nil, 0, fmt.Errorf("%w: provider %q", ErrNotFound, name)
	}
	var items []TrackSummary
	var total int
	var err error
	if locale == "" {
		items, total, err = p.Search(ctx, keyword, limit, offset)
	} else if localized, ok := p.(interface {
		SearchLocale(context.Context, string, int, int, string) ([]TrackSummary, int, error)
	}); ok {
		items, total, err = localized.SearchLocale(ctx, keyword, limit, offset, locale)
	} else {
		return nil, 0, ErrUnsupported
	}
	if err != nil {
		return nil, 0, err
	}
	for i := range items {
		if items[i].Ref.Provider == "" {
			items[i].Ref.Provider = name
		}
	}
	return items, total, nil
}

func (r *Registry) Lyrics(ctx context.Context, ref Ref) (*Lyric, error) {
	p, ok := r.providers[ref.Provider]
	if !ok {
		return nil, fmt.Errorf("%w: provider %q", ErrNotFound, ref.Provider)
	}
	return p.Lyrics(ctx, ref)
}
