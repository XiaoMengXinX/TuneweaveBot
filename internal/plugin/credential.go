package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/XiaoMengXinX/TuneweaveBot/internal/store"
)

// 这些ABI v2版本已在Apply中保存凭据，但尚未声明登录相关的KV键。
func (m *Manifest) legacyCredentialKeys() []string {
	if !m.has("auth") {
		return nil
	}
	switch m.Name {
	case "netease":
		return []string{"music_u", "expired"}
	case "qqmusic", "youtubemusic":
		return []string{"cookie", "expired"}
	case "spotify":
		return []string{"sp_dc", "web_token"}
	}
	return nil
}

func (p *Plugin) initFirst(ctx context.Context, inst *instance, config json.RawMessage) error {
	if keys := p.manifest.CredentialKeys; len(keys) > 0 && len(config) > 0 {
		var cfg map[string]json.RawMessage
		if err := json.Unmarshal(config, &cfg); err != nil {
			return err
		}
		// Go解码结构体时也接受大小写不同的字段名。
		for key, value := range cfg {
			if strings.EqualFold(key, keys[0]) {
				p.legacy = append(p.legacy, value)
				delete(cfg, key)
			}
		}
		if len(p.legacy) > 0 {
			data, err := json.Marshal(cfg)
			if err != nil {
				return err
			}
			config = data
		}
	}
	p.config = config
	inst.state.config = config
	return p.initInstance(ctx, inst)
}

// 整组插件校验通过后才导入。此时实例池已建好，尚未对外提供服务。
func (r *Runtime) importCredentials(ctx context.Context, plugins ...*Plugin) error {
	return r.store.PluginTransaction(ctx, func(tx *store.Store) error {
		for _, p := range plugins {
			if err := p.importCredential(ctx, tx); err != nil {
				return fmt.Errorf("导入插件 %s 登录凭据失败: %w", p.manifest.Name, err)
			}
			p.legacy = nil
		}
		return nil
	})
}

func (p *Plugin) importCredential(ctx context.Context, tx *store.Store) error {
	// 空值记录主动退出，也优先于旧配置。
	_, found, err := tx.PluginKVGet(p.manifest.Name, p.manifest.CredentialKeys[0])
	if err != nil || found {
		return err
	}
	if len(p.legacy) > 1 {
		return errors.New("配置中存在多个同名登录凭据字段")
	}
	var credential string
	if err := json.Unmarshal(p.legacy[0], &credential); err != nil {
		return errors.New("插件登录凭据须为字符串")
	}
	if credential == "" {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, p.runtime.cfg.CallTimeout)
	defer cancel()
	for range cap(p.pool) {
		inst := <-p.pool
		err := inst.apply(ctx, tx, credential)
		p.pool <- inst
		if err != nil {
			return err
		}
	}
	return nil
}

func (i *instance) apply(ctx context.Context, tx *store.Store, credential string) error {
	prev := i.state.kv
	i.state.kv = tx
	defer func() { i.state.kv = prev }()
	err := i.call(ctx, "auth.apply", map[string]string{"credential": credential}, nil, nil)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if pe, ok := errors.AsType[*pluginError](err); ok {
		return mapError(pe)
	}
	return err
}

func (a *AuthAdapter) CanLogout() bool { return len(a.plugin.manifest.CredentialKeys) > 0 }

func (a *AuthAdapter) Logout(ctx context.Context) error {
	p := a.plugin
	keys := p.manifest.CredentialKeys
	if len(keys) == 0 {
		return errors.New("插件未声明登录凭据")
	}
	ctx, cancel := context.WithTimeout(ctx, p.runtime.cfg.CallTimeout)
	defer cancel()
	if err := p.calls.Acquire(ctx, exclusive); err != nil {
		return err
	}
	defer p.calls.Release(exclusive)
	if p.closed {
		return errors.New("插件已关闭")
	}
	err := p.runtime.store.PluginTransaction(ctx, func(tx *store.Store) error {
		if err := tx.PluginKVSet(p.manifest.Name, keys[0], []byte{}); err != nil {
			return err
		}
		for _, key := range keys[1:] {
			if err := tx.PluginKVDelete(p.manifest.Name, key); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	// 旧实例可能仍有内存中的访问令牌。下次调用从数据库重新初始化。
	for range cap(p.pool) {
		if inst := <-p.pool; inst != nil {
			p.runtime.discard(context.Background(), inst)
		}
		p.pool <- nil
	}
	return nil
}

func (m *Manifest) configFields() []ConfigField {
	if len(m.CredentialKeys) == 0 {
		return m.ConfigSchema
	}
	return slices.DeleteFunc(slices.Clone(m.ConfigSchema), func(f ConfigField) bool { return strings.EqualFold(f.Key, m.CredentialKeys[0]) })
}
