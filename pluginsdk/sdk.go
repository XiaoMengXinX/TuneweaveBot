// Package pluginsdk 是 TuneweaveBot WASM 插件的 Go SDK。
//
// 插件实现 Provider 等接口，在 init 中调用 Register（c-shared reactor 不会执行
// main，init 在宿主实例化时运行）：
//
//	func init() {
//		pluginsdk.Register(pluginsdk.Plugin{
//			Manifest: pluginsdk.Manifest{Name: "foo", DisplayName: "Foo", Version: "1.0.0", Code: "foo"},
//			Provider: provider{},
//		})
//	}
//
//	func main() {}
//
// 插件通过 Context 使用日志、KV、配置和媒体写入等宿主能力，HTTP 请求用
// NewHTTPClient 返回的 http.Client 发出。
package pluginsdk

import (
	"encoding/json"
	"errors"
	"fmt"
	"sync/atomic"
	"time"

	"github.com/XiaoMengXinX/TuneweaveBot/pluginsdk/internal/hostlink"
)

// ABI 是插件协议版本。
const ABI = 2

// 插件错误码，宿主据此决定给用户的提示。
const (
	CodeNoResult       = "no_result"
	CodeNotFound       = "not_found"
	CodeUnsupported    = "unsupported"
	CodeAuthRequired   = "auth_required"
	CodeRateLimited    = "rate_limited"
	CodeInvalidRequest = "invalid_request"
	CodeInternal       = "internal"
)

// Error 是带错误码的插件错误。Message 只写入宿主日志，不展示给用户。
type Error struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	LogSafe bool   `json:"log_safe,omitempty"`
}

func (e *Error) Error() string { return e.Code + ": " + e.Message }

// Fail 构造带错误码的插件错误；接口方法返回的其他错误按 CodeInternal 上报。
func Fail(code, message string) error { return &Error{Code: code, Message: message} }

// Provider 是点歌能力，实现 Match 与 Resolve 即可点歌。搜索、歌词等能力
// 通过同时实现 Searcher、LyricsProvider、MetadataProvider、Canonicalizer 提供。
type Provider interface {
	// Match 从用户输入中识别资源引用，无法识别时返回 nil。宿主会按 LinkHosts 预筛链接，
	// 只做本地解析，短链跳转以外不发起网络请求。
	Match(c *Context, text string) (*Ref, error)
	// Resolve 返回歌曲元数据与音频。拿不到音频时返回 Track 和 *NoAudio 错误，
	// 宿主仍会展示元数据。
	Resolve(c *Context, ref Ref) (*Track, error)
}

// AutomaticMatcher 仅在普通消息自动点歌时调用，可查询平台分类并忽略非音乐链接。
type AutomaticMatcher interface {
	MatchAutomatic(c *Context, text string) (*Ref, error)
}

// Searcher 是 Provider 的可选能力：按关键词搜索，total 为结果总数。
type Searcher interface {
	Search(c *Context, keyword string, limit, offset int) (items []TrackSummary, total int, err error)
}

// LocalizedSearcher 按指定语言查询，locale 为 BCP 47 标签。
type LocalizedSearcher interface {
	SearchLocale(c *Context, keyword string, limit, offset int, locale string) ([]TrackSummary, int, error)
}

// RecordingProvider 在跨平台匹配时按 ID 核对录音信息。空 locale 使用默认语言。
type RecordingProvider interface {
	Recording(c *Context, ref Ref, locale string) (*TrackSummary, error)
}

// ReleaseProvider 按 ID 获取发行方署名、日期和缩略图，仅用于核对录音。
type ReleaseProvider interface {
	Release(c *Context, ref Ref, locale string) (*Track, error)
}

// LyricsProvider 是 Provider 的可选能力：获取歌词。
type LyricsProvider interface {
	Lyrics(c *Context, ref Ref) (*Lyric, error)
}

// MetadataProvider 是 Provider 的可选能力：只获取展示用元数据。未实现时宿主改用
// Resolve，Resolve 需要下载或解密音频的插件应当实现它。
type MetadataProvider interface {
	Metadata(c *Context, ref Ref) (*TrackSummary, error)
}

// Canonicalizer 是 Provider 的可选能力：把节目、电台等子资源归一成可缓存的
// 歌曲 Ref。未实现时 Ref 原样使用。
type Canonicalizer interface {
	Canonicalize(c *Context, ref Ref) (Ref, error)
}

// Recognizer 是听歌识曲能力。
type Recognizer interface {
	// Recognize 识别一段音频，没有结果时返回 nil。
	Recognize(c *Context, audio []byte, mime string) (*Ref, error)
}

// Authenticator 是登录能力。Begin 返回的 AuthChallenge.Type 决定后续交互：
// AuthQR 与 AuthLink 需要同时实现 AuthPoller，AuthToken 需要实现 AuthSubmitter。
type Authenticator interface {
	// Status 报告当前凭据是否有效。网络错误应作为 error 返回，宿主不会据此判定失效。
	Status(c *Context) (AuthStatus, error)
	// Begin 发起登录；mode 为 "token" 时用户要求用 token 登录，否则为空。
	Begin(c *Context, mode string) (*AuthChallenge, error)
	// Apply 让当前实例改用新凭据。宿主对每个实例各调用一次，应同时写入 KV，
	// 使重建的实例在 Init 中读到它。
	Apply(c *Context, credential string) error
}

// AuthPoller 查询二维码或链接登录的进度。
type AuthPoller interface {
	Poll(c *Context, key string) (*AuthState, error)
}

// AuthSubmitter 校验用户提交的 token。
type AuthSubmitter interface {
	Submit(c *Context, key, token string) (*AuthState, error)
}

// Plugin 是插件的全部内容，未使用的能力留空。
type Plugin struct {
	Manifest Manifest
	// Init 在每个实例创建后调用一次，用于读取配置和凭据。声明CredentialKeys时，
	// credential取自主凭据KV键，否则为进程内最近一次登录凭据。
	Init       func(c *Context, credential string) error
	Provider   Provider
	Recognizer Recognizer
	Auth       Authenticator
}

var registered *Plugin

// Register 注册插件，须在 init 中调用一次。
func Register(p Plugin) { registered = &p }

type request struct {
	RedactLogs bool            `json:"redact_logs,omitempty"`
	DeadlineMS int64           `json:"deadline_ms,omitempty"`
	KVBatch    bool            `json:"kv_batch,omitempty"`
	MediaProbe bool            `json:"media_probe,omitempty"`
	ABI        int             `json:"abi"`
	Action     string          `json:"action"`
	Payload    json.RawMessage `json:"payload,omitempty"`
}

type response struct {
	OK    bool   `json:"ok"`
	Data  any    `json:"data,omitempty"`
	Error *Error `json:"error,omitempty"`
}

// 同一 WASM 实例串行处理动作。共享的 HTTP 客户端在发请求时读取本次调用，
// 以便没有 context 参数的第三方库也能使用当前截止时间。
var activeCall atomic.Pointer[Context]

func init() { hostlink.Handle = handle }

// handle 处理一次宿主调用，input 是请求信封，blob 是随请求传递的原始字节。
func handle(input, blob []byte) (out []byte) {
	var req request
	// 插件 panic 时也把错误返回给宿主
	defer func() {
		if r := recover(); r != nil {
			out = failure("panic", (&Context{legacyLogs: !req.RedactLogs}).logMessage(fmt.Sprint(r)))
		}
	}()

	if err := json.Unmarshal(input, &req); err != nil {
		return failure(CodeInvalidRequest, err.Error())
	}
	if req.ABI != ABI {
		return failure(CodeInvalidRequest, fmt.Sprintf("unsupported abi %d", req.ABI))
	}
	if registered == nil {
		return failure(CodeInternal, "plugin not registered")
	}
	ctx := &Context{legacyLogs: !req.RedactLogs, CanProbeMedia: req.MediaProbe && len(registered.Manifest.MediaProbeHosts) != 0, CanBatchKV: req.KVBatch}
	if req.DeadlineMS != 0 {
		ctx.deadline = time.UnixMilli(req.DeadlineMS)
	}
	activeCall.Store(ctx)
	defer activeCall.Store(nil)
	data, err := registered.dispatch(ctx, req.Action, req.Payload, blob)
	if err != nil {
		if pluginErr, ok := errors.AsType[*Error](err); ok {
			return failure(pluginErr.Code, ctx.logMessage(pluginErr.Message))
		}
		return failure(CodeInternal, ctx.logMessage(err.Error()))
	}
	out, err = json.Marshal(response{OK: true, Data: data})
	if err != nil {
		return failure(CodeInternal, ctx.logMessage(err.Error()))
	}
	return out
}

func failure(code, message string) []byte {
	out, _ := json.Marshal(response{Error: &Error{Code: code, Message: message}})
	return out
}

type empty struct{}

func (p *Plugin) dispatch(c *Context, action string, payload, blob []byte) (any, error) {
	var in struct {
		Text       string `json:"text"`
		Ref        Ref    `json:"ref"`
		Keyword    string `json:"keyword"`
		Locale     string `json:"locale"`
		Limit      int    `json:"limit"`
		Offset     int    `json:"offset"`
		Mime       string `json:"mime"`
		Mode       string `json:"mode"`
		Key        string `json:"key"`
		Token      string `json:"token"`
		Credential string `json:"credential"`
	}
	if len(payload) != 0 {
		if err := json.Unmarshal(payload, &in); err != nil {
			return nil, Fail(CodeInvalidRequest, err.Error())
		}
	}
	switch action {
	case "manifest":
		return p.manifest(), nil
	case "init":
		if p.Init == nil {
			return empty{}, nil
		}
		return empty{}, p.Init(c, in.Credential)
	}

	if p.Provider != nil {
		switch action {
		case "provider.match":
			match := p.Provider.Match
			if impl, ok := p.Provider.(AutomaticMatcher); in.Mode == "auto" && ok {
				match = impl.MatchAutomatic
			}
			ref, err := match(c, in.Text)
			return map[string]*Ref{"ref": ref}, err
		case "provider.resolve":
			track, err := p.Provider.Resolve(c, in.Ref)
			if noAudio, ok := errors.AsType[*NoAudio](err); ok && track != nil {
				return map[string]any{"track": track, "no_audio": noAudio}, nil
			}
			return map[string]*Track{"track": track}, err
		case "provider.canonicalize":
			ref := in.Ref
			var err error
			if impl, ok := p.Provider.(Canonicalizer); ok {
				ref, err = impl.Canonicalize(c, ref)
			}
			return map[string]Ref{"ref": ref}, err
		case "provider.metadata":
			if impl, ok := p.Provider.(MetadataProvider); ok {
				track, err := impl.Metadata(c, in.Ref)
				return map[string]*TrackSummary{"track": track}, err
			}
		case "provider.release":
			if impl, ok := p.Provider.(ReleaseProvider); ok {
				track, err := impl.Release(c, in.Ref, in.Locale)
				return map[string]*Track{"track": track}, err
			}
		case "provider.recording":
			if impl, ok := p.Provider.(RecordingProvider); ok {
				track, err := impl.Recording(c, in.Ref, in.Locale)
				return map[string]*TrackSummary{"track": track}, err
			}
		case "provider.search_locale":
			if impl, ok := p.Provider.(LocalizedSearcher); ok {
				items, total, err := impl.SearchLocale(c, in.Keyword, in.Limit, in.Offset, in.Locale)
				return map[string]any{"items": items, "total": total}, err
			}
		case "provider.search":
			if impl, ok := p.Provider.(Searcher); ok {
				items, total, err := impl.Search(c, in.Keyword, in.Limit, in.Offset)
				return map[string]any{"items": items, "total": total}, err
			}
		case "provider.lyrics":
			if impl, ok := p.Provider.(LyricsProvider); ok {
				return impl.Lyrics(c, in.Ref)
			}
		}
	}
	if p.Recognizer != nil && action == "recognizer.recognize" {
		ref, err := p.Recognizer.Recognize(c, blob, in.Mime)
		return map[string]*Ref{"ref": ref}, err
	}
	if p.Auth != nil {
		switch action {
		case "auth.status":
			return p.Auth.Status(c)
		case "auth.begin":
			return p.Auth.Begin(c, in.Mode)
		case "auth.apply":
			return empty{}, p.Auth.Apply(c, in.Credential)
		case "auth.poll":
			if impl, ok := p.Auth.(AuthPoller); ok {
				return impl.Poll(c, in.Key)
			}
		case "auth.submit":
			if impl, ok := p.Auth.(AuthSubmitter); ok {
				return impl.Submit(c, in.Key, in.Token)
			}
		}
	}
	return nil, Fail(CodeUnsupported, "unsupported action "+action)
}

// manifest 补上协议版本，并按实现的接口填写能力列表。
func (p *Plugin) manifest() any {
	capabilities := []string{}
	if p.Provider != nil {
		capabilities = append(capabilities, "provider")
	}
	if p.Recognizer != nil {
		capabilities = append(capabilities, "recognizer")
	}
	if p.Auth != nil {
		capabilities = append(capabilities, "auth")
	}
	if p.Manifest.Media {
		capabilities = append(capabilities, "media")
	}
	return struct {
		Manifest
		ABI          int      `json:"abi"`
		Capabilities []string `json:"capabilities"`
		PanicCode    bool     `json:"panic_code"`
	}{p.Manifest, ABI, capabilities, true}
}
