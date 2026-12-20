package plugin

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sirupsen/logrus"
	logtest "github.com/sirupsen/logrus/hooks/test"
	"gorm.io/gorm/logger"

	"github.com/XiaoMengXinX/TuneweaveBot/internal/provider"
	"github.com/XiaoMengXinX/TuneweaveBot/internal/store"
)

// lifecycleEnv 用真实 WASM 插件驱动 Load，模拟启动和每次重载。
type lifecycleEnv struct {
	t       *testing.T
	dir     string
	store   *store.Store
	log     *logrus.Logger
	logs    *logtest.Hook
	sources map[string]string // 音源名 -> 已构建的 wasm
	session string            // 只提供登录和识曲的插件
}

func newLifecycleEnv(t *testing.T, sources ...string) *lifecycleEnv {
	t.Helper()
	if testing.Short() {
		t.Skip("builds WASM fixtures")
	}
	st, err := store.Open(filepath.Join(t.TempDir(), "cache.db"), logger.Discard)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	log, hook := logtest.NewNullLogger()
	e := &lifecycleEnv{t: t, dir: t.TempDir(), store: st, log: log, logs: hook, sources: map[string]string{}}
	build := t.TempDir()
	for _, name := range sources {
		e.sources[name] = filepath.Join(build, name+".wasm")
		buildPlugin(t, "./internal/plugin/testdata/source.go", e.sources[name], "-X main.name="+name)
	}
	return e
}

// place 把已构建的音源放进插件目录。
func (e *lifecycleEnv) place(names ...string) {
	e.t.Helper()
	for _, name := range names {
		data, err := os.ReadFile(e.sources[name])
		if err != nil {
			e.t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(e.dir, name+".wasm"), data, 0o644); err != nil {
			e.t.Fatal(err)
		}
	}
}

func (e *lifecycleEnv) config(preferred string, disabled ...string) Config {
	cfg := Config{
		Dir: e.dir, Default: preferred,
		Runtime: RuntimeConfig{AllowPrivateNetworks: true, ScratchDir: e.t.TempDir(), MediaDir: e.t.TempDir()},
		Plugins: map[string]Settings{},
	}
	for _, name := range disabled {
		cfg.Plugins[name] = Settings{Disabled: true}
	}
	return cfg
}

func (e *lifecycleEnv) load(preferred string, disabled ...string) *Manager {
	e.t.Helper()
	e.logs.Reset()
	m, err := Load(context.Background(), e.config(preferred, disabled...), e.store, e.log, nil)
	if err != nil {
		e.t.Fatal(err)
	}
	e.t.Cleanup(func() { m.Close(context.Background()) })
	return m
}

func (e *lifecycleEnv) warned(part string) bool {
	for _, entry := range e.logs.AllEntries() {
		if entry.Level == logrus.WarnLevel && strings.Contains(entry.Message, part) {
			return true
		}
	}
	return false
}

// expectDefault 通过 registry 的可观察行为核对默认音源：不带来源的 ID 归属和匹配结果。
func (e *lifecycleEnv) expectDefault(m *Manager, want string) {
	e.t.Helper()
	if got := m.Providers().DefaultName(); got != want {
		e.t.Fatalf("默认音源 = %q，应为 %q", got, want)
	}
	ref, ok := m.Providers().DefaultRef("1")
	if ok != (want != "") || ref.Provider != want {
		e.t.Fatalf("DefaultRef = %+v, %v", ref, ok)
	}
	for _, info := range m.Info() {
		if info.Default != (info.Name == want) {
			e.t.Fatalf("插件 %s 的默认标记 = %v", info.Name, info.Default)
		}
	}
	if want == "" {
		return
	}
	matched, p, ok := m.Providers().Match(context.Background(), want+"-7")
	if !ok || p.Name() != want || matched.ID != "7" {
		e.t.Fatalf("默认音源 %s 无法匹配: %+v, %v", want, matched, ok)
	}
}

// 没有任何音源时宿主仍可加载：空目录、全部停用和只有其他能力的插件都不报错。
func TestLoadWithoutSources(t *testing.T) {
	e := newLifecycleEnv(t, "qqmusic")
	ctx := context.Background()
	expectEmpty := func(m *Manager) {
		t.Helper()
		e.expectDefault(m, "")
		if len(m.Providers().Enabled()) != 0 || !e.warned("没有已启用的音源插件") {
			t.Fatalf("应进入无音源状态并提示: %+v", e.logs.AllEntries())
		}
		if _, _, ok := m.Providers().Match(ctx, "https://example.com/song/1"); ok {
			t.Fatal("无音源时不应匹配任何文本")
		}
		if _, _, ok := m.Providers().MatchAutomatic(ctx, "qqmusic-1"); ok {
			t.Fatal("无音源时不应自动匹配")
		}
		if _, _, err := m.Providers().Search(ctx, "", "晴天", 10, 0); !errors.Is(err, provider.ErrNoProvider) {
			t.Fatalf("搜索错误 = %v", err)
		}
		if updates, checked, err := m.CheckUpdates(ctx); len(updates) != 0 || checked != 0 || err != nil {
			t.Fatalf("CheckUpdates = %v, %d, %v", updates, checked, err)
		}
	}

	// 空目录
	m := e.load("")
	expectEmpty(m)
	if len(m.Installed()) != 0 || len(m.Auths().Names()) != 0 || len(m.Recognizers()) != 0 || len(m.Commands()) != 0 || len(m.ConfigSchemas()) != 0 {
		t.Fatal("空插件集合应返回空列表")
	}

	// 配置里仍指定了未安装的默认音源
	expectEmpty(e.load("netease"))

	// 全部停用
	e.place("qqmusic")
	m = e.load("", "qqmusic")
	expectEmpty(m)
	if installed := m.Installed(); len(installed) != 1 || installed[0].Enabled || installed[0].Name != "qqmusic" {
		t.Fatalf("停用的插件应仍可管理: %+v", installed)
	}

	// 只有不提供音源的插件：它声明的登录和识曲能力照常可用
	if err := os.Remove(filepath.Join(e.dir, "qqmusic.wasm")); err != nil {
		t.Fatal(err)
	}
	buildPlugin(t, "./internal/plugin/testdata/credential.go", filepath.Join(e.dir, "session.wasm"))
	m = e.load("")
	expectEmpty(m)
	if len(m.Recognizers()) != 1 || len(m.Auths().Names()) != 1 || len(m.Info()) != 1 {
		t.Fatalf("非音源插件的能力未注册: %+v", m.Info())
	}
	// 默认音源指向不提供音源的插件时同样进入无音源状态
	expectEmpty(e.load("session"))
}

// 默认音源按配置优先，否则取加载顺序中的第一个音源；不可用时只影响本次运行。
func TestDefaultSourceSelection(t *testing.T) {
	e := newLifecycleEnv(t, "netease", "qqmusic", "youtubemusic")

	e.place("qqmusic")
	e.expectDefault(e.load(""), "qqmusic")
	// 配置指定 netease 但只装了其他音源：告警并改用可用音源
	e.expectDefault(e.load("netease"), "qqmusic")
	if !e.warned("默认音源 netease") {
		t.Fatal("默认音源不可用时应告警")
	}

	if err := os.Rename(filepath.Join(e.dir, "qqmusic.wasm"), filepath.Join(e.dir, "youtubemusic.wasm")); err != nil {
		t.Fatal(err)
	}
	e.place("youtubemusic")
	e.expectDefault(e.load(""), "youtubemusic")

	// 多个音源：留空时按文件名顺序取第一个，指定时使用指定的
	e.place("netease", "qqmusic")
	e.expectDefault(e.load(""), "netease")
	m := e.load("qqmusic")
	e.expectDefault(m, "qqmusic")
	if e.warned("默认音源") {
		t.Fatal("指定的默认音源可用时不应告警")
	}
	if got := len(m.Providers().Enabled()); got != 3 {
		t.Fatalf("已启用音源 = %d", got)
	}

	// 指定的默认音源被停用：改用其他音源；重启后结果一致；恢复启用后重新选中
	for range 2 {
		e.expectDefault(e.load("qqmusic", "qqmusic"), "netease")
		if !e.warned("默认音源 qqmusic") {
			t.Fatal("默认音源被停用时应告警")
		}
	}
	e.expectDefault(e.load("qqmusic"), "qqmusic")
}

// 无音源启动后安装首个音源，再逐个停用、卸载直到回到无音源状态。
func TestSourceLifecycle(t *testing.T) {
	e := newLifecycleEnv(t, "netease", "qqmusic")
	ctx := context.Background()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.ServeFile(w, r, e.sources[strings.Trim(r.URL.Path, "/")])
	}))
	defer srv.Close()

	m := e.load("netease")
	e.expectDefault(m, "")
	for _, name := range []string{"qqmusic", "netease"} {
		if got, err := m.Install(ctx, srv.URL+"/"+name); err != nil || got != name {
			t.Fatalf("Install = %q, %v", got, err)
		}
	}
	// 重载后配置的默认音源生效
	m = e.load("netease")
	e.expectDefault(m, "netease")

	// 停用当前默认音源：允许操作，重载后改用另一个
	if err := m.CheckDisable("netease"); err != nil {
		t.Fatal(err)
	}
	m = e.load("netease", "netease")
	e.expectDefault(m, "qqmusic")
	if err := m.CheckEnable(ctx, "netease"); err != nil {
		t.Fatal(err)
	}

	// 卸载默认音源和最后一个音源
	m = e.load("netease")
	if err := m.Uninstall("netease"); err != nil {
		t.Fatal(err)
	}
	m = e.load("netease")
	e.expectDefault(m, "qqmusic")
	if err := m.Uninstall("qqmusic"); err != nil {
		t.Fatal(err)
	}
	e.expectDefault(e.load("netease"), "")
}

// 真实的加载异常仍然报错并指出原因，不当作没有插件。
func TestLoadDiagnostics(t *testing.T) {
	e := newLifecycleEnv(t, "qqmusic")
	expectError := func(want string) {
		t.Helper()
		m, err := Load(context.Background(), e.config(""), e.store, e.log, nil)
		if err == nil {
			m.Close(context.Background())
			t.Fatalf("应报错并包含 %q", want)
		}
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("错误 = %v，应包含 %q", err, want)
		}
	}
	write := func(name string, data []byte) string {
		t.Helper()
		path := filepath.Join(e.dir, name)
		if err := os.WriteFile(path, data, 0o644); err != nil {
			t.Fatal(err)
		}
		return path
	}

	// 插件目录不存在，或路径是普通文件
	dir := e.dir
	for _, missing := range []string{filepath.Join(dir, "missing"), e.sources["qqmusic"]} {
		e.dir = missing
		expectError("插件目录")
	}
	e.dir = dir

	e.place("qqmusic")
	// 损坏的插件
	broken := write("broken.wasm", []byte("not a wasm module"))
	expectError("加载插件 broken 失败")
	if err := os.Remove(broken); err != nil {
		t.Fatal(err)
	}
	// 同一插件的两种格式
	dup := write("qqmusic.wasm.gz", nil)
	expectError("请只保留一个")
	if err := os.Remove(dup); err != nil {
		t.Fatal(err)
	}
	// 不同文件声明了相同的插件名
	data, _ := os.ReadFile(e.sources["qqmusic"])
	copyPath := write("copy.wasm", data)
	expectError("重复")
	if err := os.Remove(copyPath); err != nil {
		t.Fatal(err)
	}
	// 无权读取插件目录
	if os.Getuid() != 0 {
		if err := os.Chmod(e.dir, 0); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(e.dir, 0o755) })
		expectError("插件目录")
		if err := os.Chmod(e.dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	e.expectDefault(e.load(""), "qqmusic")
}

func TestManifestRejectsUnsupportedABI(t *testing.T) {
	m := Manifest{ABI: ABI + 1, Name: "demo", DisplayName: "Demo", Code: "dm", Capabilities: []string{"provider"}}
	if err := m.validate(); err == nil || !strings.Contains(err.Error(), "ABI") {
		t.Fatalf("不兼容的 ABI 应被拒绝: %v", err)
	}
}
