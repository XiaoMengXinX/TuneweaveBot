package pluginsdk

// Ref 是 provider 内的资源引用，也是宿主的缓存键。
// Sub 用于区分节目、专辑等子资源，Canonicalize 后归一为可缓存的歌曲 Ref。
type Ref struct {
	Provider string `json:"provider,omitempty"`
	ID       string `json:"id"`
	Sub      string `json:"sub,omitempty"`
	URL      string `json:"url,omitempty"`
	// PageURL 与 ShareText 是展示用链接，Track 的同名字段优先。
	PageURL   string `json:"page_url,omitempty"`
	ShareText string `json:"share_text,omitempty"`
	// ResolveData 在同一请求内传递归一化时已取得的元数据，不参与缓存键。
	ResolveData string `json:"resolve_data,omitempty"`
}

// DownloadPolicy 是宿主下载 Track.AudioURL 时采用的策略，零值使用下载器默认行为。
type DownloadPolicy struct {
	HostReplace      map[string]string `json:"host_replace,omitempty"`
	ForceHTTPS       bool              `json:"force_https,omitempty"`
	ForceMultiThread bool              `json:"force_multi_thread,omitempty"`
}

// Track.TagFormat 的取值，空串表示不写标签。
const (
	// TagFormatID3 按文件类型写成 ID3、Vorbis comment 或 iTunes ilst，TagPayload 为 Tags。
	TagFormatID3 = "id3"
	// TagFormatNetease163Key 写入网易云的 163 key，TagPayload 为 163KeyMarker 的数据。
	TagFormatNetease163Key = "netease163key"
)

// Track 是解析后的可下载歌曲。
type Track struct {
	Ref
	Title      string   `json:"title"`
	Artists    []string `json:"artists"`
	Album      string   `json:"album"`
	DurationMS int      `json:"duration_ms"`
	CoverURL   string   `json:"cover_url,omitempty"`
	// AudioURL 是音频下载地址；插件自行写入音频时填 MediaSink.Ref()。
	AudioURL     string            `json:"audio_url,omitempty"`
	Ext          string            `json:"ext,omitempty"`
	Size         int64             `json:"size,omitempty"`
	BitRate      int               `json:"bit_rate,omitempty"` // bps
	MD5          string            `json:"md5,omitempty"`
	PageURL      string            `json:"page_url,omitempty"`
	ShareText    string            `json:"share_text,omitempty"`
	ProviderName string            `json:"provider_name,omitempty"`
	TagFormat    string            `json:"tag_format,omitempty"`
	TagPayload   any               `json:"tag_payload,omitempty"`
	Download     DownloadPolicy    `json:"download,omitzero"`
	Extra        map[string]string `json:"extra,omitempty"`
}

// Tags 是 TagFormatID3 对应的 TagPayload。
type Tags struct {
	Title        string   `json:"title"`
	Artists      []string `json:"artists"`
	Album        string   `json:"album"`
	AlbumArtists []string `json:"album_artists,omitempty"`
	Date         string   `json:"date,omitempty"` // YYYY、YYYY-MM 或 YYYY-MM-DD
	TrackNumber  int      `json:"track_number,omitempty"`
	TrackTotal   int      `json:"track_total,omitempty"`
	DiscNumber   int      `json:"disc_number,omitempty"`
	DiscTotal    int      `json:"disc_total,omitempty"`
	Composers    []string `json:"composers,omitempty"`
	Copyright    string   `json:"copyright,omitempty"`
	// Custom 写成 TXXX、同名 Vorbis 字段或 ----:com.apple.iTunes:<key>
	Custom map[string]string `json:"custom,omitempty"`
}

// TrackSummary 是搜索结果与展示用的轻量歌曲信息。
type TrackSummary struct {
	Ref
	Title      string   `json:"title"`
	Artists    []string `json:"artists"`
	Album      string   `json:"album"`
	DurationMS int      `json:"duration_ms"`
}

// Lyric 是歌词及生成文件名所需的元数据。
type Lyric struct {
	LRC     string   `json:"lrc"`
	Title   string   `json:"title"`
	Artists []string `json:"artists"`
	Album   string   `json:"album"`
}

// NoAudio 是 Resolve 返回的错误：歌曲存在，但当前账号或地区拿不到音频。
// 与 Track 一起返回时宿主仍会展示元数据。
type NoAudio struct {
	Code   int    `json:"code"`
	Fee    int    `json:"fee"`
	Reason string `json:"reason,omitempty"` // 给用户看的原因，空时宿主显示通用提示
}

func (e *NoAudio) Error() string { return "no audio: " + e.Reason }

// AuthStatus 是当前的登录状态。
type AuthStatus struct {
	Authenticated bool   `json:"authenticated"`
	Account       string `json:"account,omitempty"`
}

// AuthChallenge.Type 的取值，决定宿主与用户的交互方式。
const (
	AuthQR    = "qr"    // Content 为扫码文本或 data:image/png;base64,...，宿主轮询 AuthPoller
	AuthLink  = "link"  // Content 作为链接发出，宿主轮询 AuthPoller
	AuthToken = "token" // Content 是提示文案，用户回复后宿主调用 AuthSubmitter
)

// AuthChallenge 是一次登录流程的起始信息。
type AuthChallenge struct {
	Type      string `json:"type"`
	Content   string `json:"content"`
	Key       string `json:"key"`
	ExpiresIn int    `json:"expires_in,omitempty"` // 秒
}

// AuthState.State 的取值。
const (
	AuthWaiting = "waiting"
	AuthScanned = "scanned"
	AuthSuccess = "success"
	AuthExpired = "expired"
)

// Deprecated: 仅兼容旧版ABI v2插件。新宿主忽略此字段，由Apply保存凭据到插件KV。
type Persist struct {
	Section string `json:"section"`
	Key     string `json:"key"`
}

// AuthState 是登录轮询或提交的结果。State 为 AuthSuccess 时宿主把 Credential
// 交给每个实例的 Authenticator.Apply。
type AuthState struct {
	State      string   `json:"state"`
	Credential string   `json:"credential,omitempty"`
	Nickname   string   `json:"nickname,omitempty"`
	Persist    *Persist `json:"persist,omitempty"`
}

// Manifest 声明插件的身份、命令与所需权限。能力列表由 Register 按 Plugin
// 中实现的接口填写。
type Manifest struct {
	Name        string `json:"name"`         // ^[a-z0-9][a-z0-9_-]{0,31}$，用于配置与命令
	DisplayName string `json:"display_name"` // 展示给用户的名称
	Version     string `json:"version"`
	Commit      string `json:"commit,omitempty"`     // 构建所用的 git commit
	BuildTime   string `json:"build_time,omitempty"` // 构建时间（RFC 3339）
	// UpdateURL 与 VersionURL 是最新 wasm 与 version.json 的地址，须同时声明，
	// 宿主据此检查和应用更新。
	UpdateURL  string `json:"update_url,omitempty"`
	VersionURL string `json:"version_url,omitempty"`
	Code       string `json:"code"` // ^[a-z0-9]{1,8}$，用于 Telegram 回调参数
	// CredentialKeys 首项为Apply写入的主凭据KV键，后续为退出登录时清除的关联键。
	CredentialKeys []string `json:"credential_keys,omitempty"`
	// AuthRequired 为 true 时，未登录会暂停该插件的下载。
	AuthRequired bool `json:"auth_required"`
	// AuthNotify 指定未登录时是否默认提醒管理员。nil 表示默认开启，宿主配置优先。
	AuthNotify       *bool     `json:"auth_notify,omitempty"`
	AuthFallback     string    `json:"auth_fallback,omitempty"` // 登录失效时用于搜索和匹配同一首歌的 provider
	DefaultTagFormat string    `json:"default_tag_format,omitempty"`
	Commands         []Command `json:"commands,omitempty"`
	Resources        Resources `json:"resources,omitzero"`
	// HTTPAllowedHosts 是允许访问的主机，支持 *.example.com；为空时禁止一切 HTTP。
	HTTPAllowedHosts []string `json:"http_allowed_hosts,omitempty"`
	// MediaProbeHosts 单独声明允许下载器探测文件头的 HTTPS 主机。
	MediaProbeHosts []string `json:"media_probe_hosts,omitempty"`
	// LinkHosts 是 Match 能识别的链接域名。声明后，像链接的文本只有包含其中某个
	// 域名时宿主才调用 Match。
	LinkHosts    []string      `json:"link_hosts,omitempty"`
	ConfigSchema []ConfigField `json:"config_schema,omitempty"`
	// Media 申请 media 能力：Context.OpenMedia 与 Context.DownloadToScratch。
	Media bool `json:"-"`
}

// Command 是插件声明的 Telegram 命令。
type Command struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Usage       string `json:"usage,omitempty"`
	// Type 为 CommandTemplate 时先用 Template 生成链接（{args} 替换为参数）再解析，
	// 默认把参数直接交给本插件。
	Type     string `json:"type,omitempty"`
	Template string `json:"template,omitempty"`
}

// CommandTemplate 是 Command.Type 的模板类型。
const CommandTemplate = "template"

// Resources 是插件的资源声明。
type Resources struct {
	// Instances 是插件支持的最大常驻实例数，运维配置超过它时按它截断。
	Instances int `json:"instances,omitempty"`
}

// ConfigField 声明 [plugins.<name>] 段的一个配置项，宿主据此生成和补全配置。
// enabled、auth_check、auth_notify、instances、call_timeout、memory_mb、proxy、github_token 由宿主解释，不能用作 Key。
type ConfigField struct {
	Key     string `json:"key"`
	Type    string `json:"type"` // string | int | bool
	Default any    `json:"default,omitempty"`
	Comment string `json:"comment,omitempty"`
	// Secret 为 true 时配置模板只写空值，面板不显示内容。
	Secret bool `json:"secret,omitempty"`
}
