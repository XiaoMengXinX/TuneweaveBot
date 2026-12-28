// Package plugin 运行 WASM 插件并提供 host 能力。
package plugin

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"runtime/debug"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sirupsen/logrus"
	"github.com/tetratelabs/wazero"
	"github.com/tetratelabs/wazero/api"
	"github.com/tetratelabs/wazero/experimental"
	"github.com/tetratelabs/wazero/imports/wasi_snapshot_preview1"
	"golang.org/x/sync/semaphore"

	"github.com/XiaoMengXinX/TuneweaveBot/internal/fetch"
	"github.com/XiaoMengXinX/TuneweaveBot/internal/logging"
	"github.com/XiaoMengXinX/TuneweaveBot/internal/store"
)

type RuntimeConfig struct {
	CallTimeout          time.Duration
	MemoryMB             int // 单个实例的内存上限，插件可在 Settings 中另设
	HTTPMaxBytes         int64
	AllowPrivateNetworks bool
	Instances            int    // 常驻实例池大小，只处理轻量调用
	MaxTasks             int    // 全局同时进行的重任务（heavyActions）上限
	MediaDir             string // 插件经 media.* 写入的音频落盘目录
	FSDir                string // 只读挂进沙箱的宿主目录（插件按相对路径读，如密钥、设备文件）
	ScratchDir           string // 可写挂进沙箱 ScratchMount 的宿主目录
	CompileCacheDir      string // 宿主专用的编译缓存目录，留空时不缓存
}

const ScratchMount = "/scratch"

func (c RuntimeConfig) withDefaults() RuntimeConfig {
	if c.CallTimeout <= 0 {
		c.CallTimeout = 30 * time.Second
	}
	if c.MemoryMB <= 0 {
		c.MemoryMB = 128
	}
	if c.HTTPMaxBytes <= 0 {
		c.HTTPMaxBytes = 16 << 20
	}
	if c.Instances <= 0 {
		c.Instances = 2
	}
	if c.MaxTasks <= 0 {
		c.MaxTasks = 4
	}
	if c.MediaDir == "" {
		c.MediaDir = filepath.Join(os.TempDir(), "tuneweave-media")
	}
	if c.ScratchDir == "" {
		c.ScratchDir = filepath.Join(os.TempDir(), "tuneweave-scratch")
	}
	return c
}

type Runtime struct {
	cfg            RuntimeConfig
	states         sync.Map // module name -> *instanceState
	store          *store.Store
	log            *logrus.Logger
	httpClient     *http.Client
	maxCallTimeout time.Duration // 所有插件共用 scratch 目录，清理时按最长调用计算
	seq            atomic.Uint64
	tasks          *semaphore.Weighted // 限制重任务的临时实例数
}

func NewRuntime(ctx context.Context, cfg RuntimeConfig, st *store.Store, log *logrus.Logger, httpClient *http.Client) (*Runtime, error) {
	cfg = cfg.withDefaults()
	if cfg.FSDir != "" {
		if info, err := os.Stat(cfg.FSDir); err != nil || !info.IsDir() {
			log.Warnf("插件只读挂载目录 %q 不存在或不是目录，已禁用插件文件系统访问", cfg.FSDir)
			cfg.FSDir = ""
		}
	}
	// 两个目录只存放单次调用内的临时文件，启动时残留的都来自上次异常退出
	for _, dir := range []string{cfg.ScratchDir, cfg.MediaDir} {
		if err := resetDir(dir); err != nil {
			return nil, fmt.Errorf("重置插件临时目录 %q 失败: %w", dir, err)
		}
	}
	return &Runtime{
		cfg:            cfg,
		store:          st,
		log:            log,
		httpClient:     pluginHTTPClient(httpClient, cfg.AllowPrivateNetworks),
		maxCallTimeout: cfg.CallTimeout,
		tasks:          semaphore.NewWeighted(int64(cfg.MaxTasks)),
	}, nil
}

// newEngine 建立一个带 WASI 与 host 模块的 wazero 运行时。内存上限是运行时级的设置，
// 所以每个插件各用一个，上限才能按插件区分。cache 为 nil 时不缓存编译结果。
func (r *Runtime) newEngine(ctx context.Context, memoryMB int, cache wazero.CompilationCache) (wazero.Runtime, error) {
	config := wazero.NewRuntimeConfig().
		WithCloseOnContextDone(true).
		WithMemoryLimitPages(uint32(memoryMB) * 16) // 1 page = 64KiB
	if cache != nil {
		config = config.WithCompilationCache(cache)
	}
	engine := wazero.NewRuntimeWithConfig(ctx, config)
	if _, err := wasi_snapshot_preview1.Instantiate(ctx, engine); err != nil {
		_ = engine.Close(ctx)
		return nil, err
	}
	if _, err := engine.NewHostModuleBuilder("host").
		NewFunctionBuilder().WithFunc(r.hostCall).Export("call").
		NewFunctionBuilder().WithFunc(r.hostRead).Export("read").
		Instantiate(ctx); err != nil {
		_ = engine.Close(ctx)
		return nil, err
	}
	return engine, nil
}

// pluginHTTPClient 沿用 [plugins] proxy 或环境代理。请求经代理发出时宿主只连接代理，
// 代理可以在本机或内网；直连时在拨号处拒绝内网地址。
func pluginHTTPClient(base *http.Client, allowPrivate bool) *http.Client {
	proxy := http.ProxyFromEnvironment
	if base != nil {
		if t, ok := base.Transport.(*http.Transport); ok {
			proxy = t.Proxy
		}
	}
	if allowPrivate || proxy == nil {
		transport := pluginTransport(fetch.NetworkDialer(allowPrivate))
		transport.Proxy = proxy
		return hostCallClient(transport)
	}
	proxied := pluginTransport((&net.Dialer{Timeout: 30 * time.Second}).DialContext)
	proxied.Proxy = proxy
	return hostCallClient(fetch.ProxySplit{Direct: pluginTransport(fetch.NetworkDialer(false)), Proxied: proxied})
}

// proxiedHTTPClient 让请求全部经运维配置的代理发出。此时宿主只与代理建立连接，
// 目标地址由代理解析，所以不做内网地址检查，代理本身也可以在本机或内网。
func proxiedHTTPClient(proxy *url.URL) *http.Client {
	transport := pluginTransport((&net.Dialer{Timeout: 30 * time.Second}).DialContext)
	transport.Proxy = http.ProxyURL(proxy)
	return hostCallClient(transport)
}

func pluginTransport(dial func(context.Context, string, string) (net.Conn, error)) *http.Transport {
	return &http.Transport{
		DialContext:           dial,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          32,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ExpectContinueTimeout: time.Second,
		DisableCompression:    true,
	}
}

func hostCallClient(transport http.RoundTripper) *http.Client {
	return &http.Client{
		Transport: transport,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			// 由插件自己的 http.Client 处理重定向
			return http.ErrUseLastResponse
		},
	}
}

type instance struct {
	module api.Module
	state  *instanceState
	name   string
}

// discard 永久丢弃一个实例：清掉未完成的媒体写入与 HTTP 响应体、关闭模块、移除状态。
// 超时/崩溃的实例来不及删除自己在 scratch 下建的临时文件，这里顺带清理过期文件；
// 多个插件共享此目录，保留最长调用时限两倍以内的文件。
func (r *Runtime) discard(ctx context.Context, inst *instance) {
	inst.state.endCall()
	_ = inst.module.Close(ctx)
	r.states.Delete(inst.name)
	sweepStale(r.cfg.ScratchDir, 2*min(r.maxCallTimeout, math.MaxInt64/2))
}

func resetDir(dir string) error {
	if err := os.RemoveAll(dir); err != nil {
		return err
	}
	return os.MkdirAll(dir, 0o755)
}

func sweepStale(dir string, olderThan time.Duration) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	cutoff := time.Now().Add(-olderThan)
	for _, entry := range entries {
		if info, err := entry.Info(); err == nil && info.ModTime().Before(cutoff) {
			_ = os.RemoveAll(filepath.Join(dir, entry.Name()))
		}
	}
}

// call 执行一次插件动作，blob 是随请求传给插件的原始字节（如识曲音频）。
func (i *instance) call(ctx context.Context, action string, payload any, blob []byte, out any) error {
	req := envelope{RedactLogs: true, ABI: ABI, Action: action, Payload: payload, KVBatch: true, MediaProbe: len(i.state.mediaProbeHosts) > 0}
	if deadline, ok := ctx.Deadline(); ok {
		req.DeadlineMS = deadline.UnixMilli()
	}
	input, err := json.Marshal(req)
	if err != nil {
		return err
	}
	alloc := i.module.ExportedFunction("alloc")
	dealloc := i.module.ExportedFunction("dealloc")
	handle := i.module.ExportedFunction("handle")
	i.state.callDone = ctx.Done()
	defer i.state.endCall()

	// write 把数据复制进插件内存，返回的指针在调用结束时释放
	write := func(data []byte) (uint32, error) {
		if len(data) == 0 {
			return 0, nil
		}
		results, err := alloc.Call(ctx, uint64(len(data)))
		if err != nil {
			return 0, fmt.Errorf("插件分配内存失败: %w", err)
		}
		ptr := uint32(results[0])
		if !i.module.Memory().Write(ptr, data) {
			return 0, fmt.Errorf("写入插件内存失败")
		}
		return ptr, nil
	}
	inPtr, err := write(input)
	if err != nil {
		return err
	}
	blobPtr, err := write(blob)
	if err != nil {
		return err
	}

	results, err := handle.Call(ctx, uint64(inPtr), uint64(len(input)), uint64(blobPtr), uint64(len(blob)))
	if err != nil {
		return err
	}
	packed := results[0]
	outPtr, outLen := uint32(packed), uint32(packed>>32)
	data, ok := i.module.Memory().Read(outPtr, outLen)
	if !ok {
		return fmt.Errorf("读取插件输出失败")
	}
	raw := bytes.Clone(data)
	// 超时会让 wazero 关闭模块并释放线性内存。只有正常返回后才能再进入 WASM。
	for _, ptr := range [...]uint32{outPtr, blobPtr, inPtr} {
		if ptr == 0 {
			continue
		}
		if _, err := dealloc.Call(ctx, uint64(ptr)); err != nil {
			return err
		}
	}

	resp := response{Data: out}
	if err := json.Unmarshal(raw, &resp); err != nil {
		if _, ok := errors.AsType[*json.UnmarshalTypeError](err); ok {
			return &pluginError{Code: "invalid_response", Message: err.Error()}
		}
		return fmt.Errorf("解析插件响应失败: %w", err)
	}
	if !resp.OK {
		if resp.Error == nil {
			return &pluginError{Code: "internal", Message: "插件未返回错误详情"}
		}
		return resp.Error
	}
	return nil
}

type Plugin struct {
	runtime      *Runtime
	manifest     Manifest
	path         string // 加载时的 wasm 文件路径，更新时原地替换
	engine       wazero.Runtime
	compiled     wazero.CompiledModule
	cache        wazero.CompilationCache // 未配置编译缓存目录时为 nil
	cacheKey     string                  // 编译缓存的子目录名，由 wasm 内容决定
	memory       memoryAllocator
	timeout      time.Duration // 0 表示沿用全局超时
	memoryMB     int           // 单个实例的内存上限
	recycleAt    uint64        // 常驻实例的内存超过这个字节数时换成新实例
	config       json.RawMessage
	legacy       []json.RawMessage // 仅在启动期间保存旧配置中待导入的凭据
	httpClient   *http.Client      // http.request 用，设置了插件代理时与 Runtime 的不同
	allowedHosts []string
	mediaCapable bool
	pool         chan *instance // 每个位置对应一个实例，nil 表示下次取用时重建

	// 普通调用（含临时实例和重建）各占一份，登录和关闭独占全部份额。
	// 用 Weighted 让等待独占期间也能响应 context 取消。
	calls      *semaphore.Weighted
	closed     bool
	credential string
}

const exclusive = math.MaxInt64

func (r *Runtime) loadPlugin(ctx context.Context, wasmPath string, settings Settings) (*Plugin, error) {
	wasm, err := readPluginFile(wasmPath)
	if err != nil {
		return nil, err
	}
	p := &Plugin{runtime: r, path: wasmPath, httpClient: r.httpClient, memoryMB: settings.MemoryMB, timeout: settings.CallTimeout}
	if p.memoryMB == 0 {
		p.memoryMB = r.cfg.MemoryMB
	}
	if settings.Proxy != nil {
		p.httpClient = proxiedHTTPClient(settings.Proxy)
	}
	if err := p.compile(ctx, wasm); err != nil {
		return nil, fmt.Errorf("编译插件 %s 失败: %w", wasmPath, err)
	}

	probe, manifest, err := r.probe(ctx, p, pluginNameHint(wasmPath))
	if err != nil {
		p.release(ctx)
		return nil, err
	}
	p.manifest = manifest
	p.allowedHosts = manifest.HTTPAllowedHosts
	p.mediaCapable = manifest.has("media")
	probe.state.plugin = manifest.Name
	probe.state.kv = r.store
	probe.state.allowedHosts = p.allowedHosts
	probe.state.mediaCapable = p.mediaCapable
	probe.state.mediaProbeHosts = manifest.MediaProbeHosts

	if err := p.initFirst(ctx, probe, settings.Config); err != nil {
		r.discard(ctx, probe)
		p.release(ctx)
		return nil, err
	}

	// 阈值取初始化后的内存与上限的中点：实例刚建好时必然低于它，涨过一半余量才回收
	p.recycleAt = (probe.memoryBytes() + uint64(p.memoryMB)<<20) / 2

	instances := settings.Instances
	if instances == 0 {
		instances = r.cfg.Instances
	}
	count := instanceCount(instances, manifest.Resources.Instances)
	p.calls = semaphore.NewWeighted(exclusive)
	p.pool = make(chan *instance, count)
	p.pool <- probe
	for i := 1; i < count; i++ {
		inst, err := p.newInstance(ctx)
		if err != nil {
			p.Close(ctx)
			return nil, err
		}
		p.pool <- inst
	}
	return p, nil
}

// wazero 会在缓存目录内按版本和平台另建子目录。外层键也包含这两项，
// 这样升级运行时后，旧目录会和不再加载的插件缓存一起清理。
var wazeroVersion = func() string {
	if info, ok := debug.ReadBuildInfo(); ok {
		for _, dep := range info.Deps {
			if dep.Path == "github.com/tetratelabs/wazero" {
				return dep.Version
			}
		}
	}
	return "dev"
}()

func compileCacheKey(wasm []byte, version string) string {
	h := sha256.New()
	fmt.Fprintf(h, "%s/%s/%s\x00", version, runtime.GOOS, runtime.GOARCH)
	h.Write(wasm)
	return fmt.Sprintf("%x", h.Sum(nil))
}

// wazero 的磁盘缓存读写错误也会使 CompileModule 失败。此时直接编译，插件仍可使用。
func (p *Plugin) compile(ctx context.Context, wasm []byte) error {
	dir := p.runtime.cfg.CompileCacheDir
	if dir == "" {
		return p.compileModule(ctx, wasm, nil)
	}
	key := compileCacheKey(wasm, wazeroVersion)
	cache, err := wazero.NewCompilationCacheWithDir(filepath.Join(dir, key))
	if err == nil {
		if err = p.compileModule(ctx, wasm, cache); err == nil {
			p.cacheKey = key
			return nil
		}
		_ = cache.Close(ctx)
	}
	if compileErr := p.compileModule(ctx, wasm, nil); compileErr != nil {
		return compileErr
	}
	p.runtime.log.Warnf("使用插件编译缓存失败，改为直接编译: %v", err)
	return nil
}

func (p *Plugin) compileModule(ctx context.Context, wasm []byte, cache wazero.CompilationCache) error {
	engine, err := p.runtime.newEngine(ctx, p.memoryMB, cache)
	if err != nil {
		return err
	}
	compiled, err := engine.CompileModule(ctx, wasm)
	if err != nil {
		_ = engine.Close(ctx)
		return err
	}
	p.engine, p.compiled, p.cache = engine, compiled, cache
	return nil
}

// 使用 CompilationCache 时，wazero 把编译引擎的生命周期交给缓存管理。
func (p *Plugin) release(ctx context.Context) {
	_ = p.engine.Close(ctx)
	if p.cache != nil {
		_ = p.cache.Close(ctx)
	}
}

func checkExports(module wazero.CompiledModule) error {
	if len(module.ExportedMemories()) == 0 {
		return errors.New("插件未导出线性内存")
	}
	funcs := module.ExportedFunctions()
	for _, f := range []struct {
		name            string
		params, results []api.ValueType
	}{
		{"alloc", []byte{api.ValueTypeI32}, []byte{api.ValueTypeI32}},
		{"dealloc", []byte{api.ValueTypeI32}, nil},
		{"handle", []byte{api.ValueTypeI32, api.ValueTypeI32, api.ValueTypeI32, api.ValueTypeI32}, []byte{api.ValueTypeI64}},
	} {
		def := funcs[f.name]
		if def == nil || !bytes.Equal(def.ParamTypes(), f.params) || !bytes.Equal(def.ResultTypes(), f.results) {
			return fmt.Errorf("插件导出 %s 与 ABI v%d 不兼容", f.name, ABI)
		}
	}
	return nil
}

// instanceCount 以运维配置为准，manifest 的声明只作上限建议，并设硬上限防止耗尽内存。
func instanceCount(configured, manifestWant int) int {
	const hardMax = 16
	count := configured
	if manifestWant > 0 && manifestWant < count {
		count = manifestWant
	}
	if count < 1 {
		count = 1
	}
	if count > hardMax {
		count = hardMax
	}
	return count
}

func (p *Plugin) callTimeout() time.Duration {
	if p.timeout > 0 {
		return p.timeout
	}
	return p.runtime.cfg.CallTimeout
}

// probe 实例化一个探测实例并读取、校验 manifest；失败时探测实例已销毁。
// 探测阶段禁止 HTTP（空白名单）并加超时，防止插件卡住启动。
func (r *Runtime) probe(ctx context.Context, p *Plugin, nameHint string) (*instance, Manifest, error) {
	if err := checkExports(p.compiled); err != nil {
		return nil, Manifest{}, err
	}
	probeCtx, cancel := context.WithTimeout(ctx, p.callTimeout())
	defer cancel()
	inst, err := r.instantiate(probeCtx, p, nameHint, []string{})
	if err != nil {
		return nil, Manifest{}, err
	}
	var manifest Manifest
	if err := inst.call(probeCtx, "manifest", struct{}{}, nil, &manifest); err != nil {
		r.discard(ctx, inst)
		return nil, Manifest{}, fmt.Errorf("读取插件 manifest 失败: %w", err)
	}
	if err := manifest.validate(); err != nil {
		r.discard(ctx, inst)
		return nil, Manifest{}, err
	}
	return inst, manifest, nil
}

// inspect 编译 wasm 并读取其 manifest，用于替换前校验，不保留任何实例。
func (r *Runtime) inspect(ctx context.Context, wasm []byte, nameHint string, timeout time.Duration) (Manifest, error) {
	p := &Plugin{runtime: r, memoryMB: r.cfg.MemoryMB, timeout: timeout}
	if err := p.compileModule(ctx, wasm, nil); err != nil {
		return Manifest{}, fmt.Errorf("编译插件失败: %w", err)
	}
	defer p.release(ctx)
	inst, manifest, err := r.probe(ctx, p, nameHint)
	if err != nil {
		return Manifest{}, err
	}
	r.discard(ctx, inst)
	return manifest, nil
}

func (r *Runtime) instantiate(ctx context.Context, p *Plugin, pluginName string, hosts []string) (*instance, error) {
	name := fmt.Sprintf("plugin/%s/%d", pluginName, r.seq.Add(1))
	state := &instanceState{
		plugin:          pluginName,
		config:          p.config,
		allowedHosts:    hosts,
		mediaProbeHosts: p.manifest.MediaProbeHosts,
		maxHTTPBytes:    r.cfg.HTTPMaxBytes,
		httpClient:      p.httpClient,
		log:             r.log,
		mediaCapable:    p.mediaCapable,
		mediaDir:        r.cfg.MediaDir,
		scratchDir:      r.cfg.ScratchDir,
		downloader:      fetch.New(r.cfg.ScratchDir, p.callTimeout(), 1, r.cfg.AllowPrivateNetworks),
	}
	if p.manifest.Name != "" {
		state.kv = r.store
	}
	r.states.Store(name, state)
	// wazero 默认的时钟与随机源都是固定的假值，插件要靠真实时间判断 token 是否过期。
	// GOMEMLIMIT 让插件里的 Go runtime 在接近实例上限前加紧回收，把余下的四分之一
	// 留给不归它管理的数据段与栈；超出上限的 memory.grow 会使插件崩溃。
	modCfg := wazero.NewModuleConfig().
		WithName(name).
		WithStartFunctions("_initialize").
		WithEnv("GOMEMLIMIT", fmt.Sprintf("%dMiB", p.memoryMB*3/4)).
		WithSysWalltime().
		WithSysNanotime().
		// WASI 定时器默认空转。等待时也要响应本次调用的取消和超时。
		WithNanosleep(func(ns int64) {
			select {
			case <-time.After(time.Duration(ns)):
			case <-state.callDone:
			}
		}).
		WithRandSource(rand.Reader)
	fsCfg := wazero.NewFSConfig().WithDirMount(r.cfg.ScratchDir, ScratchMount)
	if r.cfg.FSDir != "" {
		fsCfg = fsCfg.WithReadOnlyDirMount(r.cfg.FSDir, "/")
	}
	modCfg = modCfg.WithFSConfig(fsCfg)
	state.callDone = ctx.Done()
	module, err := p.engine.InstantiateModule(experimental.WithMemoryAllocator(ctx, &p.memory), p.compiled, modCfg)
	if err != nil {
		r.states.Delete(name)
		return nil, fmt.Errorf("实例化插件 %s 失败: %w", pluginName, err)
	}
	return &instance{module: module, state: state, name: name}, nil
}

func (p *Plugin) initInstance(ctx context.Context, inst *instance) error {
	r := p.runtime
	credential := p.credential
	if keys := p.manifest.CredentialKeys; len(keys) > 0 {
		value, _, err := r.store.PluginKVGet(p.manifest.Name, keys[0])
		if err != nil {
			return err
		}
		credential = string(value)
	}
	callCtx, cancel := context.WithTimeout(ctx, p.callTimeout())
	defer cancel()
	if err := inst.call(callCtx, "init", map[string]string{"credential": credential}, nil, nil); err != nil {
		return fmt.Errorf("初始化插件 %s 失败: %w", inst.state.plugin, err)
	}
	return nil
}

func (p *Plugin) newInstance(ctx context.Context) (*instance, error) {
	r := p.runtime
	ctx, cancel := context.WithTimeout(ctx, p.callTimeout())
	defer cancel()
	inst, err := r.instantiate(ctx, p, p.manifest.Name, p.allowedHosts)
	if err != nil {
		return nil, err
	}
	if err := p.initInstance(ctx, inst); err != nil {
		r.discard(context.Background(), inst)
		return nil, err
	}
	return inst, nil
}

func (p *Plugin) acquire(ctx context.Context) (*instance, error) {
	select {
	case inst := <-p.pool:
		if inst != nil {
			return inst, nil
		}
		inst, err := p.newInstance(ctx)
		if err != nil {
			p.pool <- nil
		}
		return inst, err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// call 执行一次插件动作，超时/崩溃的实例会被替换。
func (p *Plugin) call(ctx context.Context, action string, payload any, blob []byte, out any) (err error) {
	start := time.Now()
	r := p.runtime
	callCtx, cancel := context.WithTimeout(ctx, p.callTimeout())
	defer cancel()
	phase := "排队"
	defer func() {
		elapsed := time.Since(start).Round(time.Millisecond)
		if errors.Is(err, context.DeadlineExceeded) {
			deadline, _ := callCtx.Deadline()
			entry := r.log.WithContext(ctx).WithField("plugin", p.manifest.Name)
			entry.Warnf("%s %s超时：%v (%s)", action, phase, callCtx.Err(), elapsed)
			entry.Debugf("%s 调用预算 %s", action, max(0, deadline.Sub(start)).Round(time.Millisecond))
			return
		}
		p.logCall(ctx, action, elapsed, err)
	}()
	heavy := heavyActions[action]
	if heavy {
		if err := r.tasks.Acquire(callCtx, 1); err != nil {
			return err
		}
		defer r.tasks.Release(1)
	}
	if err := p.calls.Acquire(callCtx, 1); err != nil {
		return err
	}
	defer p.calls.Release(1)
	if p.closed {
		return errors.New("插件已关闭")
	}

	phase = "获取实例"
	var inst *instance
	if heavy {
		inst, err = p.newInstance(callCtx)
	} else {
		inst, err = p.acquire(callCtx)
	}
	if err != nil {
		return err
	}
	phase = "执行"
	err = inst.call(callCtx, action, payload, blob, out)
	pe, businessError := errors.AsType[*pluginError](err)
	switch {
	case heavy:
		r.discard(context.Background(), inst)
	case err != nil && (!businessError || pe.Code == "panic" || pe.Code == "internal" && !p.manifest.PanicCode):
		// 超时、panic 或 trap 后把空位交回池，重建使用下一次调用的时间预算。
		r.discard(context.Background(), inst)
		p.pool <- nil
	default:
		p.recycle(callCtx, inst)
	}
	if businessError {
		pe.Message = logging.Field(pe.Message)
		// 音源和歌曲 ID 由点歌处理器记录，保留解析器返回的错误原文。
		if action == "provider.resolve" && pe.Code == "internal" {
			return errors.New(pe.Message)
		}
		return mapError(pe)
	}
	return err
}

// 4 GiB 时 wazero 的 Memory.Size 会溢出，按 64 KiB 页数计算。
func (i *instance) memoryBytes() uint64 {
	pages, _ := i.module.Memory().Grow(0)
	return uint64(pages) << 16
}

// wasm 线性内存只增不减，超过 recycleAt 时换成新实例。
func (p *Plugin) recycle(ctx context.Context, inst *instance) {
	if size := inst.memoryBytes(); size > p.recycleAt {
		log := p.runtime.log.WithContext(ctx).WithField("plugin", p.manifest.Name)
		log.Debugf("常驻实例内存达到 %dMiB，重建实例", size>>20)
		p.runtime.discard(context.Background(), inst)
		var err error
		inst, err = p.newInstance(ctx)
		if err != nil {
			log.Errorf("重建插件实例失败: %v", err)
		}
	}
	p.pool <- inst
}

// logCall 以 debug 级别记录一次插件调用；临时实例的耗时包含排队等待。
func (p *Plugin) logCall(ctx context.Context, action string, d time.Duration, err error) {
	kind := "常驻实例"
	if heavyActions[action] {
		kind = "临时实例"
	}
	entry := p.runtime.log.WithContext(ctx).WithField("plugin", p.manifest.Name)
	if err != nil {
		entry.Debugf("调用 %s（%s）失败：%v (%s)", action, kind, err, d.Round(time.Millisecond))
		return
	}
	entry.Debugf("调用 %s（%s）完成 (%s)", action, kind, d.Round(time.Millisecond))
}

// heavyActions 是耗时长、内存峰值高的动作，在临时实例中执行。
var heavyActions = map[string]bool{
	"provider.resolve":     true,
	"recognizer.recognize": true,
}

// broadcastCredential 独占插件，所有实例都接受新凭据后才供后续 init 使用。
func (p *Plugin) broadcastCredential(ctx context.Context, credential string) error {
	ctx, cancel := context.WithTimeout(ctx, p.callTimeout())
	defer cancel()
	if err := p.calls.Acquire(ctx, exclusive); err != nil {
		return err
	}
	defer p.calls.Release(exclusive)
	if p.closed {
		return errors.New("插件已关闭")
	}

	instances := make([]*instance, 0, cap(p.pool))
	defer func() {
		for _, inst := range instances {
			p.pool <- inst
		}
	}()
	for range cap(p.pool) {
		inst, err := p.acquire(ctx)
		if err != nil {
			return err
		}
		instances = append(instances, inst)
	}

	err := p.runtime.store.PluginTransaction(ctx, func(tx *store.Store) error {
		for _, inst := range instances {
			if err := inst.apply(ctx, tx, credential); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		// 数据库回滚后，实例内的凭据也必须重新初始化。
		for i, inst := range instances {
			p.runtime.discard(context.Background(), inst)
			instances[i] = nil
		}
		return err
	}
	if len(p.manifest.CredentialKeys) == 0 {
		p.credential = credential
	}
	return nil
}

var hintRe = regexp.MustCompile(`[^a-z0-9_-]+`)

// pluginNameHint 用文件名作为 manifest 读取前的临时命名空间。
func pluginNameHint(path string) string {
	base, _ := pluginBaseName(filepath.Base(path))
	name := strings.ToLower(base)
	name = hintRe.ReplaceAllString(name, "")
	if !nameRe.MatchString(name) {
		name = "probe"
	}
	return name
}

func (p *Plugin) Close(ctx context.Context) {
	_ = p.calls.Acquire(context.WithoutCancel(ctx), exclusive)
	defer p.calls.Release(exclusive)
	if p.closed {
		return
	}
	p.closed = true
	close(p.pool)
	for inst := range p.pool {
		if inst != nil {
			p.runtime.discard(ctx, inst)
		}
	}
	p.release(ctx)
}
