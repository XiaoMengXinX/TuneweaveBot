package pluginsdk

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"time"

	"github.com/XiaoMengXinX/TuneweaveBot/pluginsdk/internal/hostlink"
)

// ErrHostUnavailable 表示当前既不在 wasm 运行时，也没有用 plugintest 安装假宿主。
var ErrHostUnavailable = errors.New("pluginsdk: host is unavailable outside wasm; use plugintest in tests")

// callHost 调用宿主能力并把结果解码到 out；blob 是随请求传递的原始字节。
func callHost(name string, req any, blob []byte, out any) error {
	if hostlink.Current == nil {
		return ErrHostUnavailable
	}
	reqBytes, err := json.Marshal(req)
	if err != nil {
		return err
	}
	raw, err := hostlink.Current.Call(name, reqBytes, blob)
	if err != nil {
		return err
	}
	resp := response{Data: out}
	if err := json.Unmarshal(raw, &resp); err != nil {
		return err
	}
	if !resp.OK {
		if resp.Error == nil {
			return errors.New("pluginsdk: host call " + name + " failed")
		}
		return resp.Error
	}
	return nil
}

// Context 提供宿主能力。
type Context struct {
	deadline   time.Time
	legacyLogs bool
	// CanProbeMedia 表示宿主支持探测且插件声明了 MediaProbeHosts。
	CanProbeMedia bool
	CanBatchKV    bool // 宿主支持多键原子比较和更新。
}

// Deadline 返回当前调用的宿主截止时间。旧宿主未提供时 ok 为 false。
func (c *Context) Deadline() (deadline time.Time, ok bool) {
	if c == nil {
		return time.Time{}, false
	}
	return c.deadline, !c.deadline.IsZero()
}

// CallContext 为当前动作创建独立的 Go context。旧宿主未提供截止时间时仅支持主动取消。
func (c *Context) CallContext() (context.Context, context.CancelFunc) {
	if deadline, ok := c.Deadline(); ok {
		return context.WithDeadline(context.Background(), deadline)
	}
	return context.WithCancel(context.Background())
}

// Remaining 返回当前动作的剩余时间。已到期时返回 0，旧宿主未提供时 ok 为 false。
func (c *Context) Remaining() (left time.Duration, ok bool) {
	deadline, ok := c.Deadline()
	if !ok {
		return 0, false
	}
	return max(0, time.Until(deadline)), true
}

// 日志级别。
const (
	LevelDebug = "debug"
	LevelInfo  = "info"
	LevelWarn  = "warn"
	LevelError = "error"
)

// 旧宿主直接输出插件消息。遇到凭据、链接或多行内容时省略这条诊断的详情。
var sensitiveLog = regexp.MustCompile(`(?i)//|[\r\n\x1b]|\b(?:bearer\s|gh[pousr]_|github_pat_|[0-9]{5,}:[\w-]{20,})|(?:cookie|authorization|token|api[_-]?key|password|secret|sign(?:ature)?|sig|session(?:id)?|sid(?:[13]p|ts|rts|cc)?|login_info|music_u|sp_dc|qm_keyst|qqmusic_key|musickey|vkey|skey|ptsigx|codekey|authst|ticket)[\\"' \t]*[:=]`)

func (c *Context) logMessage(message string) string {
	if c != nil && c.legacyLogs && sensitiveLog.MatchString(message) {
		return "诊断信息可能包含凭据，详情已隐藏"
	}
	return message
}

// Log 写一条宿主日志，宿主会带上插件名。不要写入 cookie、token 等凭据内容。
func (c *Context) Log(level, message string) {
	_ = callHost("log", map[string]string{"level": level, "message": c.logMessage(message)}, nil, nil)
}

// Config 把 [plugins.<name>] 段解码到 v。
func (c *Context) Config(v any) error {
	var out struct {
		Config json.RawMessage `json:"config"`
	}
	if err := callHost("config.get", empty{}, nil, &out); err != nil {
		return err
	}
	return json.Unmarshal(out.Config, v)
}

// KVGet 读取本插件命名空间中的键。KV 跨实例、跨重启保留，会话状态应放在这里。
func (c *Context) KVGet(key string) (value []byte, found bool, err error) {
	var out struct {
		Value []byte `json:"value"`
		Found bool   `json:"found"`
	}
	if err := callHost("kv.get", map[string]string{"key": key}, nil, &out); err != nil {
		return nil, false, err
	}
	return out.Value, out.Found, nil
}

// KVSet 写入键。
func (c *Context) KVSet(key string, value []byte) error {
	return callHost("kv.set", map[string]string{"key": key}, value, nil)
}

// KVCompareAndSwap 仅当当前值等于 old 时写入。old 为 nil 表示仅在键不存在时创建。
func (c *Context) KVCompareAndSwap(key string, old, value []byte) (bool, error) {
	var swapped bool
	err := callHost("kv.cas", map[string]any{"key": key, "old": old}, value, &swapped)
	return swapped, err
}

// KVDelete 删除键。
func (c *Context) KVDelete(key string) error {
	return callHost("kv.delete", map[string]string{"key": key}, nil, nil)
}

// KVList 列出本插件命名空间中的键。
func (c *Context) KVList() ([]string, error) {
	var out struct {
		Keys []string `json:"keys"`
	}
	if err := callHost("kv.list", empty{}, nil, &out); err != nil {
		return nil, err
	}
	return out.Keys, nil
}

// KVChange 描述一个键的预期值和目标值。nil表示键不存在，空字节串表示存在的空值。
type KVChange struct {
	Old   []byte `json:"old"`
	Value []byte `json:"value"`
}

// KVCompareAndSwapMany 仅当所有键与预期一致时原子写入。调用前检查 CanBatchKV。
func (c *Context) KVCompareAndSwapMany(changes map[string]KVChange) (bool, error) {
	var swapped bool
	err := callHost("kv.cas_many", changes, nil, &swapped)
	return swapped, err
}
