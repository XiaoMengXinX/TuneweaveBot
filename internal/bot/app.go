// Package bot 处理 Telegram 更新
package bot

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	tgb "github.com/go-telegram/bot"
	"github.com/go-telegram/bot/models"
	"github.com/sirupsen/logrus"
	"golang.org/x/sync/semaphore"

	"github.com/XiaoMengXinX/TuneweaveBot/internal/auth"
	"github.com/XiaoMengXinX/TuneweaveBot/internal/config"
	"github.com/XiaoMengXinX/TuneweaveBot/internal/fetch"
	"github.com/XiaoMengXinX/TuneweaveBot/internal/logging"
	"github.com/XiaoMengXinX/TuneweaveBot/internal/plugin"
	"github.com/XiaoMengXinX/TuneweaveBot/internal/provider"
	"github.com/XiaoMengXinX/TuneweaveBot/internal/selfupdate"
	"github.com/XiaoMengXinX/TuneweaveBot/internal/store"
	"github.com/XiaoMengXinX/TuneweaveBot/internal/tagging"
)

// startedAt 是进程启动时间，重载不重置。
var startedAt = time.Now()

// ErrReload /reload 触发的取消原因
var ErrReload = errors.New("reload requested")

// BuildInfo 编译信息，由 ldflags 注入
type BuildInfo struct {
	OfficialRelease bool
	RuntimeVer      string
	VersionName     string
	CommitSHA       string
	BuildTime       string
	BuildArch       string
}

type App struct {
	generation    uint64
	cfg           *config.Config
	cfgPath       string
	tg            *tgb.Bot
	me            *models.BotFullInfo
	store         *store.Store
	plugins       *plugin.Manager
	providers     *provider.Registry
	auth          *auth.Manager
	recognizers   []provider.Recognizer
	dl            *fetch.Downloader
	log           *logrus.Logger
	build         BuildInfo
	cacheDir      string
	http          *http.Client
	musicSem      *semaphore.Weighted
	statusSem     *semaphore.Weighted
	loginMu       sync.Mutex // 同时只允许一个登录会话
	loginCancelMu sync.Mutex // 保护 loginCancel 与 loginSurfaces
	loginCancel   context.CancelCauseFunc
	// loginSurfaces 记录当前会话的登录按钮消息，避免旧消息误取消新会话
	loginSurfaces map[surfaceKey]bool
	tokenMu       sync.Mutex                 // 保护 tokenWaiters
	tokenWaiters  map[surfaceKey]chan string // token 登录：提示消息 -> 接收用户回复的通道
	cacheChat     atomic.Int64               // 0 表示未设置缓存群
	warnMu        sync.Mutex                 // 保护登录检测、提醒和插件开关
	loginWatches  map[string]*loginWatch
	usernames     []string                  // bot 的全部有效用户名，主用户名在前
	uploadClient  *http.Client              // 流式上传音频用，超时同 [bot] upload_timeout
	pollCtx       context.Context           // 停止轮询时同时结束交互式登录
	reload        context.CancelCauseFunc   // 停止接收新消息并触发重载
	workCtx       context.Context           // handler 使用的 context，重载时不取消，进程退出时取消
	updateClient  *http.Client              // 官方 Release 使用宿主代理检查和下载主程序
	updateMu      sync.Mutex                // 保护 updateOffers
	updateOffers  map[string]updateOffer    // 更新按钮 token -> 待应用的更新
	updating      atomic.Bool               // 主程序更新与插件变更互斥
	cooldownMu    sync.Mutex                // 保护 cooldowns
	cooldowns     map[cooldownKey]time.Time // 冷却截止时间
	inflight      sync.WaitGroup            // 在途 handler，优雅退出时等待
	downloads     downloadTracker           // 排队与进行中的下载任务
	releases      resultCache[releaseKey, *provider.Track]
	covers        resultCache[string, *tagging.CoverSample]
	matches       resultCache[matchKey, provider.Ref] // 跨平台录音映射
	searches      searchCache                         // 搜索结果缓存
	web           webState
}

// RunResult 在插件、数据库和监听端口释放后交给主进程处理。
type RunResult struct {
	Reload bool
	Update *selfupdate.Update
}

func Run(ctx context.Context, cfg *config.Config, cfgPath string, log *logrus.Logger, build BuildInfo, client *http.Client) (RunResult, error) {
	cacheDir := "./cache"
	if err := os.MkdirAll(cacheDir, 0o755); err != nil {
		return RunResult{}, err
	}
	// 插件目录在首次启动时创建，之后可直接安装插件
	if err := os.MkdirAll(cfg.Plugins.Dir, 0o755); err != nil {
		return RunResult{}, fmt.Errorf("创建插件目录失败: %w", err)
	}

	st, err := store.Open(cfg.Database.Path, logging.GormLogger(log, cfg.Log.Level))
	if err != nil {
		return RunResult{}, err
	}
	defer st.Close()

	runCtx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	// 重载时停止轮询和定时检查，在途 handler 继续使用 runCtx。
	pollCtx, stopPolling := context.WithCancelCause(runCtx)
	defer stopPolling(nil)

	log.AddHook(expectedErrorHook{})

	plugins, err := plugin.Load(runCtx, pluginConfig(cfg, cacheDir), st, log, client)
	if err != nil {
		return RunResult{}, err
	}
	defer plugins.Close(context.Background())

	schemas := plugins.ConfigSchemas()
	completeMissingConfig(cfg, cfgPath, schemas, log)
	cfg.Plugins.ApplyAuthDefaults(schemas)

	a := &App{
		generation:   uint64(time.Now().UnixMicro()),
		cfg:          cfg,
		cfgPath:      cfgPath,
		store:        st,
		plugins:      plugins,
		providers:    plugins.Providers(),
		auth:         plugins.Auths(),
		recognizers:  plugins.Recognizers(),
		dl:           fetch.New(cacheDir, cfg.Download.Timeout.D(), cfg.Download.Retries, cfg.Plugins.AllowPrivateNetworks),
		log:          log,
		build:        build,
		cacheDir:     cacheDir,
		http:         &http.Client{Timeout: 60 * time.Second},
		musicSem:     semaphore.NewWeighted(int64(cfg.Download.Concurrency)),
		statusSem:    semaphore.NewWeighted(1),
		loginWatches: map[string]*loginWatch{},
		tokenWaiters: map[surfaceKey]chan string{},
		uploadClient: &http.Client{Timeout: cfg.Bot.UploadTimeout.D()},
		pollCtx:      pollCtx,
		reload:       stopPolling,
		workCtx:      runCtx,
		updateOffers: map[string]updateOffer{},
	}

	if build.OfficialRelease {
		a.updateClient = client
	}

	opts := []tgb.Option{
		tgb.WithServerURL(cfg.Bot.APIURL),
		tgb.WithHTTPClient(min(time.Minute, cfg.Bot.UploadTimeout.D()), &http.Client{Timeout: cfg.Bot.UploadTimeout.D()}),
		tgb.WithSkipGetMe(), // 统一在下方 GetMe 校验
		tgb.WithAllowedUpdates(tgb.AllowedUpdates{"message", "callback_query", "inline_query", "guest_message"}), // 避免沿用服务端设置而漏收回调

		// SDK 等待同步登记完成后才会结束轮询，业务仍异步执行。
		tgb.WithNotAsyncHandlers(),
		tgb.WithMiddlewares(a.asyncMiddleware, a.recoverMiddleware),
		tgb.WithDefaultHandler(a.handleDefault),
		tgb.WithErrorsHandler(func(err error) {
			// 停止或重载时中断的轮询请求不是错误
			if pollCtx.Err() == nil {
				log.Errorf("telegram: %v", err)
			}
		}),
	}
	if cfg.Bot.Debug {
		// SDK 原始请求与响应中可能有登录凭据，调试日志只记录方法。
		opts = append(opts, tgb.WithDebug(), tgb.WithDebugHandler(func(format string, args ...any) {
			if len(args) == 0 || !strings.HasPrefix(format, "request url:") {
				return
			}
			raw, _ := args[0].(string)
			if i := strings.LastIndexByte(raw, '/'); i >= 0 {
				log.Debugf("Telegram Bot API %s", raw[i+1:])
			}
		}))
	}
	tg, err := tgb.New(cfg.Bot.Token, opts...)
	if err != nil {
		return RunResult{}, err
	}
	a.tg = tg
	a.cacheChat.Store(cfg.Bot.CacheChat)

	me, err := tg.GetMe(runCtx)
	if err != nil {
		return RunResult{}, err
	}
	a.me = me
	a.usernames = botUsernames(runCtx, tg, me)
	log.Printf("%s 验证成功，用户名: @%s", me.Username, strings.Join(a.usernames, ", @"))

	a.registerHandlers(tg)
	a.setupCommands(runCtx, tg)
	stopWebApp := func(time.Duration) bool { return true }
	if cfg.WebApp.Enabled() {
		if stopWebApp, err = a.startWebApp(runCtx); err != nil {
			return RunResult{}, fmt.Errorf("启动面板服务失败: %w", err)
		}
		a.setupWebAppEntry(runCtx)
	}
	a.checkCredentials(pollCtx)
	a.notifyRollbacks(runCtx)
	var watchers sync.WaitGroup
	watchers.Go(func() { a.watchCookie(pollCtx) })
	watchers.Go(func() { a.watchUpdates(pollCtx) })
	tg.Start(pollCtx)

	cause := context.Cause(pollCtx)
	reload := runCtx.Err() == nil && errors.Is(cause, ErrReload)
	timeout := exitDrainTimeout
	if reload {
		log.Infoln("已停止接收新消息，等待当前任务完成后重载")
		timeout = reloadDrainTimeout
	}
	// 面板请求也会登记在途任务，先停止接收请求再等待。
	deadline := time.Now().Add(timeout)
	webDrained := stopWebApp(timeout)
	drained := a.waitInflight(time.Until(deadline))
	watchers.Wait()
	result := RunResult{Reload: reload}
	if restart, ok := cause.(*updateRestart); ok {
		if reload && webDrained && drained {
			result.Update = restart.update
		} else {
			log.Warnf("退出或等待请求超时，已取消主程序更新 %s", restart.update.Version)
			restart.update.Discard()
		}
	}
	return result, nil
}

// 重载、退出前等待在途任务的上限。
const (
	reloadDrainTimeout = 10 * time.Minute
	exitDrainTimeout   = 30 * time.Second
)

// requestReload 停止接收新消息，在途任务完成后重新加载配置与插件。
// 进行中的登录会话依赖新消息或长时间等待，直接结束。
func (a *App) requestReload() {
	a.reload(ErrReload)
}

// waitInflight 最多等待 timeout 让在途 handler 结束。
func (a *App) waitInflight(timeout time.Duration) bool {
	done := make(chan struct{})
	go func() {
		a.inflight.Wait()
		close(done)
	}()
	select {
	case <-done:
		return true
	case <-time.After(timeout):
		a.log.Warnln("等待在途请求超时，强制关闭")
		return false
	}
}

func (a *App) registerHandlers(tg *tgb.Bot) {
	registered := make(map[string]bool)
	register := func(name string, h tgb.HandlerFunc, m ...tgb.Middleware) {
		if registered[name] {
			return
		}
		registered[name] = true
		a.command(tg, name, h, m...)
	}
	register("start", a.handleStart)
	register("music", a.handleMusic)
	register("lyric", a.handleLyric)
	register("search", a.handleSearch)
	register("recognize", a.handleRecognize)
	register("about", a.handleAbout)
	register("status", a.handleStatus)
	register("help", a.handleHelp)
	register("rmcache", a.handleRmCache, a.adminOnly)
	register("reload", a.handleReload, a.adminOnly)
	register("checkupdate", a.handleCheckUpdate, a.adminOnly)
	register("plugin", a.handlePlugin, a.adminOnly)
	register("login", a.handleLogin, a.adminOnly)
	register("logout", a.handleLogout, a.adminOnly)
	register("setcachechat", a.handleSetCacheChat, a.adminOnly)

	// 插件声明的命令（/netease、/program 等）由 manifest 决定，不写死在宿主
	if a.plugins != nil {
		for _, pc := range a.plugins.Commands() {
			cmd := pc.Command
			switch cmd.CommandType() {
			case "provider":
				register(cmd.Name, a.handleProviderMusic(pc.Plugin))
			case "template":
				register(cmd.Name, a.handleTemplateMusic(pc.Plugin, cmd.Template))
			}
		}
	}

	tg.RegisterHandler(tgb.HandlerTypeCallbackQueryData, "music ", tgb.MatchTypePrefix, a.handleCallbackMusic)
	tg.RegisterHandler(tgb.HandlerTypeCallbackQueryData, "search ", tgb.MatchTypePrefix, a.handleCallbackSearch)
	tg.RegisterHandler(tgb.HandlerTypeCallbackQueryData, loginCallbackPrefix, tgb.MatchTypePrefix, a.handleCallbackLogin, a.adminOnly)
	tg.RegisterHandler(tgb.HandlerTypeCallbackQueryData, "cancellogin", tgb.MatchTypeExact, a.handleCallbackCancelLogin, a.adminOnly)
	tg.RegisterHandler(tgb.HandlerTypeCallbackQueryData, pluginCallbackPrefix, tgb.MatchTypePrefix, a.handleCallbackPlugin, a.adminOnly)
	tg.RegisterHandler(tgb.HandlerTypeCallbackQueryData, updateCallbackPrefix, tgb.MatchTypePrefix, a.handleCallbackUpdate, a.adminOnly)
	tg.RegisterHandlerMatchFunc(func(u *models.Update) bool { return u.InlineQuery != nil }, a.handleInline)
	tg.RegisterHandlerMatchFunc(func(u *models.Update) bool { return u.GuestMessage != nil }, a.handleGuest)
}

func (a *App) command(tg *tgb.Bot, name string, h tgb.HandlerFunc, m ...tgb.Middleware) {
	tg.RegisterHandlerMatchFunc(matchCommand(name, a.usernames), h, m...)
}

func botUsernames(ctx context.Context, tg *tgb.Bot, me *models.BotFullInfo) []string {
	names := []string{me.Username}
	active := me.ActiveUsernames
	// 旧版自建 Bot API 只在 getChat 中返回别名。
	if active == nil {
		chat, err := tg.GetChat(ctx, &tgb.GetChatParams{ChatID: me.ID})
		if err != nil {
			return names
		}
		active = chat.ActiveUsernames
	}
	for _, u := range active {
		if !slices.ContainsFunc(names, func(n string) bool { return strings.EqualFold(n, u) }) {
			names = append(names, u)
		}
	}
	return names
}

// matchCommand 匹配 /name 或 /name@用户名；用户名可以是 bot 的任一有效用户名，不区分大小写。
func matchCommand(name string, usernames []string) tgb.MatchFunc {
	return func(update *models.Update) bool {
		msg := update.Message
		if msg == nil || len(msg.Entities) == 0 {
			return false
		}
		e := msg.Entities[0]
		if e.Offset != 0 || e.Type != models.MessageEntityTypeBotCommand {
			return false
		}
		cmd := msg.Text[1:e.Length]
		if i := strings.IndexByte(cmd, '@'); i >= 0 {
			target := cmd[i+1:]
			return cmd[:i] == name && slices.ContainsFunc(usernames, func(u string) bool { return strings.EqualFold(u, target) })
		}
		return cmd == name
	}
}

// commandArguments 返回命令后的参数文本，只跳过命令与参数之间的一个分隔字符
func commandArguments(m *models.Message) string {
	e := m.Entities[0]
	if len(m.Text) == e.Length {
		return ""
	}
	return m.Text[e.Length+1:]
}

// pluginConfig 把 [plugins] 与各 [plugins.<name>] 段转换为插件加载配置。
func pluginConfig(cfg *config.Config, cacheDir string) plugin.Config {
	plugins := make(map[string]plugin.Settings, len(cfg.Plugins.Config))
	for name, values := range cfg.Plugins.Config {
		host := cfg.Plugins.Settings[name]
		settings := plugin.Settings{Disabled: host.Disabled, Instances: host.Instances, MemoryMB: host.MemoryMB, Proxy: host.Proxy}
		if raw, err := json.Marshal(values); err == nil {
			settings.Config = raw
		}
		plugins[name] = settings
	}
	return plugin.Config{
		Dir:     cfg.Plugins.Dir,
		Default: cfg.Plugins.Default,
		Runtime: plugin.RuntimeConfig{
			CallTimeout:          cfg.Plugins.CallTimeout.D(),
			MemoryMB:             cfg.Plugins.MemoryMB,
			HTTPMaxBytes:         cfg.Plugins.HTTPMaxBytes,
			AllowPrivateNetworks: cfg.Plugins.AllowPrivateNetworks,
			Instances:            cfg.Plugins.Instances,
			MaxTasks:             cfg.Download.Concurrency,
			FSDir:                cfg.Plugins.FSDir,
			MediaDir:             filepath.Join(cacheDir, "plugin-media"),
			ScratchDir:           filepath.Join(cacheDir, "plugin-scratch"),
			CompileCacheDir:      filepath.Join(cacheDir, "plugin-compiled"),
		},
		Plugins: plugins,
	}
}

// providerDisplay 把 provider 名解析为用户可读的显示名，未注册时回退到原名。
func (a *App) providerDisplay(name string) string {
	if p, ok := a.providers.Get(name); ok {
		return p.DisplayName()
	}
	return name
}
