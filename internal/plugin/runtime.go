// Package plugin 运行 WASM 插件并提供 host 能力。
package plugin

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sirupsen/logrus"
	"github.com/tetratelabs/wazero"
	"github.com/tetratelabs/wazero/api"
	"github.com/tetratelabs/wazero/imports/wasi_snapshot_preview1"
	"golang.org/x/sync/semaphore"

	"github.com/XiaoMengXinX/TuneweaveBot/internal/fetch"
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
	cfg        RuntimeConfig
	states     sync.Map // module name -> *instanceState
	store      *store.Store
	log        *logrus.Logger
	httpClient *http.Client
	downloader *fetch.Downloader // media.download 用，落盘到 ScratchDir
	seq        atomic.Uint64
	tasks      *semaphore.Weighted // 限制重任务的临时实例数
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
		cfg:        cfg,
		store:      st,
		log:        log,
		httpClient: pluginHTTPClient(httpClient, cfg.AllowPrivateNetworks),
		downloader: fetch.New(cfg.ScratchDir, cfg.CallTimeout, 1),
		tasks:      semaphore.NewWeighted(int64(cfg.MaxTasks)),
	}, nil
}

// newEngine 建立一个带 WASI 与 host 模块的 wazero 运行时。内存上限是运行时级的设置，
// 所以每个插件各用一个，上限才能按插件区分。
func (r *Runtime) newEngine(ctx context.Context, memoryMB int) (wazero.Runtime, error) {
	engine := wazero.NewRuntimeWithConfig(ctx, wazero.NewRuntimeConfig().
		WithCloseOnContextDone(true).
		WithMemoryLimitPages(uint32(memoryMB)*16)) // 1 page = 64KiB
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

func pluginHTTPClient(base *http.Client, allowPrivate bool) *http.Client {
	transport := pluginTransport(privateNetworkDialer(allowPrivate))
	transport.Proxy = http.ProxyFromEnvironment
	if base != nil {
		if t, ok := base.Transport.(*http.Transport); ok {
			transport.Proxy = t.Proxy
		}
	}
	return hostCallClient(transport)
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

func hostCallClient(transport *http.Transport) *http.Client {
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
// 任何调用都不会超过 CallTimeout，早于两倍超时的文件必然已无人使用。
func (r *Runtime) discard(ctx context.Context, inst *instance) {
	inst.state.closeMedia()
	inst.state.endCall()
	_ = inst.module.Close(ctx)
	r.states.Delete(inst.name)
	sweepStale(r.cfg.ScratchDir, 2*r.cfg.CallTimeout)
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
	payloadRaw, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	input, err := json.Marshal(envelope{ABI: ABI, Action: action, Payload: payloadRaw})
	if err != nil {
		return err
	}
	alloc := i.module.ExportedFunction("alloc")
	dealloc := i.module.ExportedFunction("dealloc")
	handle := i.module.ExportedFunction("handle")
	if alloc == nil || dealloc == nil || handle == nil {
		return fmt.Errorf("插件 %s 缺少 alloc/dealloc/handle 导出", i.name)
	}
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
	free := func(ptr uint32) { _, _ = dealloc.Call(context.Background(), uint64(ptr)) }

	inPtr, err := write(input)
	if err != nil {
		return err
	}
	defer free(inPtr)
	blobPtr, err := write(blob)
	if err != nil {
		return err
	}
	if blobPtr != 0 {
		defer free(blobPtr)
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
	free(outPtr)

	var resp response
	if err := json.Unmarshal(raw, &resp); err != nil {
		return fmt.Errorf("解析插件响应失败: %w", err)
	}
	if !resp.OK {
		if resp.Error == nil {
			return &pluginError{Code: "internal", Message: "插件未返回错误详情"}
		}
		return resp.Error
	}
	if out != nil && len(resp.Data) != 0 {
		if err := json.Unmarshal(resp.Data, out); err != nil {
			// schema 不匹配是数据错误而非实例崩溃，包成 pluginError 让上层保留实例
			return &pluginError{Code: "invalid_response", Message: err.Error()}
		}
	}
	return nil
}

type Plugin struct {
	runtime      *Runtime
	manifest     Manifest
	path         string // 加载时的 wasm 文件路径，更新时原地替换
	engine       wazero.Runtime
	compiled     wazero.CompiledModule
	memoryMB     int    // 单个实例的内存上限
	recycleAt    uint32 // 常驻实例的内存超过这个字节数时换成新实例
	config       json.RawMessage
	httpClient   *http.Client // http.request 用，设置了插件代理时与 Runtime 的不同
	allowedHosts []string
	mediaCapable bool
	pool         chan *instance
	closed       atomic.Bool

	// credential 在扫码登录后会更新，重建实例时须用最新值，否则会退回旧 cookie
	credMu     sync.Mutex
	credential string
}

func (p *Plugin) cred() string {
	p.credMu.Lock()
	defer p.credMu.Unlock()
	return p.credential
}

func (p *Plugin) setCred(credential string) {
	p.credMu.Lock()
	p.credential = credential
	p.credMu.Unlock()
}

func (r *Runtime) loadPlugin(ctx context.Context, wasmPath string, settings Settings) (*Plugin, error) {
	wasm, err := readPluginFile(wasmPath)
	if err != nil {
		return nil, err
	}
	config := settings.Config
	if len(config) == 0 {
		config = json.RawMessage(`{}`)
	}
	p := &Plugin{runtime: r, config: config, path: wasmPath, httpClient: r.httpClient, memoryMB: settings.MemoryMB}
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
		_ = p.engine.Close(ctx)
		return nil, err
	}
	p.manifest = manifest
	p.allowedHosts = manifest.HTTPAllowedHosts
	p.mediaCapable = manifest.has("media")
	probe.state.plugin = manifest.Name
	probe.state.allowedHosts = p.allowedHosts
	probe.state.mediaCapable = p.mediaCapable

	if err := r.initInstance(ctx, probe, ""); err != nil {
		r.discard(ctx, probe)
		_ = p.engine.Close(ctx)
		return nil, err
	}

	// 阈值取初始化后的内存与上限的中点：实例刚建好时必然低于它，涨过一半余量才回收
	p.recycleAt = uint32((uint64(probe.module.Memory().Size()) + uint64(p.memoryMB)<<20) / 2)

	instances := settings.Instances
	if instances == 0 {
		instances = r.cfg.Instances
	}
	count := instanceCount(instances, manifest.Resources.Instances)
	p.pool = make(chan *instance, count)
	p.pool <- probe
	for i := 1; i < count; i++ {
		inst, err := r.instantiate(ctx, p, p.manifest.Name, p.allowedHosts)
		if err != nil {
			p.Close(ctx)
			return nil, err
		}
		if err := r.initInstance(ctx, inst, ""); err != nil {
			r.discard(ctx, inst)
			p.Close(ctx)
			return nil, err
		}
		p.pool <- inst
	}
	return p, nil
}

// compile 建立插件自己的运行时并编译 wasm。
func (p *Plugin) compile(ctx context.Context, wasm []byte) error {
	engine, err := p.runtime.newEngine(ctx, p.memoryMB)
	if err != nil {
		return err
	}
	compiled, err := engine.CompileModule(ctx, wasm)
	if err != nil {
		_ = engine.Close(ctx)
		return err
	}
	p.engine, p.compiled = engine, compiled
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

// probe 实例化一个探测实例并读取、校验 manifest；失败时探测实例已销毁。
// 探测阶段禁止 HTTP（空白名单）并加超时，防止插件卡住启动。
func (r *Runtime) probe(ctx context.Context, p *Plugin, nameHint string) (*instance, Manifest, error) {
	probeCtx, cancel := context.WithTimeout(ctx, r.cfg.CallTimeout)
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
func (r *Runtime) inspect(ctx context.Context, wasm []byte, nameHint string) (Manifest, error) {
	p := &Plugin{runtime: r, memoryMB: r.cfg.MemoryMB}
	if err := p.compile(ctx, wasm); err != nil {
		return Manifest{}, fmt.Errorf("编译插件失败: %w", err)
	}
	defer p.engine.Close(ctx)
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
		plugin:       pluginName,
		config:       p.config,
		kv:           r.store,
		allowedHosts: hosts,
		maxHTTPBytes: r.cfg.HTTPMaxBytes,
		httpClient:   p.httpClient,
		log:          r.log,
		mediaCapable: p.mediaCapable,
		mediaDir:     r.cfg.MediaDir,
		scratchDir:   r.cfg.ScratchDir,
		downloader:   r.downloader,
		allowPrivate: r.cfg.AllowPrivateNetworks,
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
		WithRandSource(rand.Reader)
	fsCfg := wazero.NewFSConfig().WithDirMount(r.cfg.ScratchDir, ScratchMount)
	if r.cfg.FSDir != "" {
		fsCfg = fsCfg.WithReadOnlyDirMount(r.cfg.FSDir, "/")
	}
	modCfg = modCfg.WithFSConfig(fsCfg)
	module, err := p.engine.InstantiateModule(withMemoryAllocator(ctx), p.compiled, modCfg)
	if err != nil {
		r.states.Delete(name)
		return nil, fmt.Errorf("实例化插件 %s 失败: %w", pluginName, err)
	}
	return &instance{module: module, state: state, name: name}, nil
}

func (r *Runtime) initInstance(ctx context.Context, inst *instance, credential string) error {
	callCtx, cancel := context.WithTimeout(ctx, r.cfg.CallTimeout)
	defer cancel()
	if err := inst.call(callCtx, "init", map[string]string{"credential": credential}, nil, nil); err != nil {
		return fmt.Errorf("初始化插件 %s 失败: %w", inst.state.plugin, err)
	}
	return nil
}

func (p *Plugin) acquire(ctx context.Context) (*instance, error) {
	select {
	case inst := <-p.pool:
		return inst, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (p *Plugin) release(inst *instance) {
	if p.closed.Load() {
		p.runtime.discard(context.Background(), inst)
		return
	}
	select {
	case p.pool <- inst:
	default:
		p.runtime.discard(context.Background(), inst)
	}
}

// call 执行一次插件动作，超时/崩溃的实例会被替换。
func (p *Plugin) call(ctx context.Context, action string, payload any, blob []byte, out any) (err error) {
	start := time.Now()
	defer func() { p.logCall(action, time.Since(start), err) }()
	if heavyActions[action] {
		return p.callFresh(ctx, action, payload, blob, out)
	}
	callCtx, cancel := context.WithTimeout(ctx, p.runtime.cfg.CallTimeout)
	defer cancel()

	inst, err := p.acquire(callCtx)
	if err != nil {
		return err
	}
	err = inst.call(callCtx, action, payload, blob, out)
	pe, failed := errors.AsType[*pluginError](err)
	if err == nil || failed {
		p.recycle(ctx, inst)
		if failed {
			return mapError(pe)
		}
		return nil
	}
	// 超时、trap 或内存错误：丢弃实例并补一个
	p.runtime.discard(context.Background(), inst)
	p.replace(ctx)
	return err
}

// recycle 把用完的常驻实例放回池中。wasm 线性内存只增不减，处理过大响应的实例会一直
// 占着峰值内存，所以超过 recycleAt 时换成新实例。
func (p *Plugin) recycle(ctx context.Context, inst *instance) {
	if inst.module.Memory().Size() <= p.recycleAt {
		p.release(inst)
		return
	}
	p.runtime.log.WithField("plugin", p.manifest.Name).Debugf("常驻实例内存达到 %dMiB，重建实例", inst.module.Memory().Size()>>20)
	p.runtime.discard(context.Background(), inst)
	p.replace(ctx)
}

// logCall 以 debug 级别记录一次插件调用；临时实例的耗时包含排队等待。
func (p *Plugin) logCall(action string, d time.Duration, err error) {
	kind := "常驻实例"
	if heavyActions[action] {
		kind = "临时实例"
	}
	entry := p.runtime.log.WithField("plugin", p.manifest.Name)
	if err != nil {
		entry.Debugf("调用 %s（%s）失败，耗时 %s: %v", action, kind, d.Round(time.Millisecond), err)
		return
	}
	entry.Debugf("调用 %s（%s）完成，耗时 %s", action, kind, d.Round(time.Millisecond))
}

// heavyActions 是耗时长、内存峰值高的动作，在临时实例中执行。
var heavyActions = map[string]bool{
	"provider.resolve":     true,
	"recognizer.recognize": true,
}

// callFresh 在临时实例中执行重任务，结束即销毁。这样常驻池不会被下载占满，
// 搜索等轻量调用无需排队；wasm 内存只增不减，销毁实例也是归还峰值内存的唯一方式。
func (p *Plugin) callFresh(ctx context.Context, action string, payload any, blob []byte, out any) error {
	r := p.runtime
	if err := r.tasks.Acquire(ctx, 1); err != nil {
		return err
	}
	defer r.tasks.Release(1)

	callCtx, cancel := context.WithTimeout(ctx, r.cfg.CallTimeout)
	defer cancel()
	inst, err := r.instantiate(callCtx, p, p.manifest.Name, p.allowedHosts)
	if err != nil {
		return err
	}
	defer r.discard(context.Background(), inst)
	if err := r.initInstance(callCtx, inst, p.cred()); err != nil {
		return err
	}
	err = inst.call(callCtx, action, payload, blob, out)
	if pe, ok := errors.AsType[*pluginError](err); ok {
		return mapError(pe)
	}
	return err
}

// broadcastCredential 执行 auth.apply 并记录最新凭据，供重建实例复用。
func (p *Plugin) broadcastCredential(ctx context.Context, credential string) error {
	err := p.broadcast(ctx, "auth.apply", map[string]string{"credential": credential})
	// 即便部分实例失败，也记录新凭据：重建实例会用它，优于退回加载时的旧值
	p.setCred(credential)
	return err
}

// broadcast 对池内每个实例各执行一次动作（如 auth.apply），避免多实例凭据不一致。
func (p *Plugin) broadcast(ctx context.Context, action string, payload any) error {
	if p.closed.Load() {
		return nil
	}
	callCtx, cancel := context.WithTimeout(ctx, p.runtime.cfg.CallTimeout)
	defer cancel()

	count := len(p.pool)
	var firstErr error
	for range count {
		var inst *instance
		select {
		case inst = <-p.pool:
		case <-callCtx.Done():
			return callCtx.Err()
		}
		err := inst.call(callCtx, action, payload, nil, nil)
		if err == nil {
			p.release(inst)
			continue
		}
		// 业务错误不代表实例损坏，释放回池即可；仅 trap/超时/内存错误才丢弃
		if pe, ok := errors.AsType[*pluginError](err); ok {
			p.release(inst)
			if firstErr == nil {
				firstErr = mapError(pe)
			}
			continue
		}
		p.runtime.discard(context.Background(), inst)
		p.replace(ctx)
		if firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

func (p *Plugin) replace(ctx context.Context) {
	if p.closed.Load() {
		return
	}
	// 用不随调用方取消的 ctx 重建，否则调用被取消后实例池会越缩越小直至挂死
	ctx = context.WithoutCancel(ctx)
	ctx, cancel := context.WithTimeout(ctx, p.runtime.cfg.CallTimeout)
	defer cancel()
	inst, err := p.runtime.instantiate(ctx, p, p.manifest.Name, p.allowedHosts)
	if err != nil {
		p.runtime.log.WithField("plugin", p.manifest.Name).Errorf("重建插件实例失败: %v", err)
		return
	}
	if err := p.runtime.initInstance(ctx, inst, p.cred()); err != nil {
		p.runtime.discard(ctx, inst)
		p.runtime.log.WithField("plugin", p.manifest.Name).Errorf("初始化重建实例失败: %v", err)
		return
	}
	p.release(inst)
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
	if !p.closed.CompareAndSwap(false, true) {
		return
	}
	for {
		select {
		case inst := <-p.pool:
			p.runtime.discard(ctx, inst)
		default:
			_ = p.engine.Close(ctx)
			return
		}
	}
}
