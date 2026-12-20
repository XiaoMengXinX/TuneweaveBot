package plugin

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/sirupsen/logrus"
	"gorm.io/gorm/logger"

	"github.com/XiaoMengXinX/TuneweaveBot/internal/provider"
	"github.com/XiaoMengXinX/TuneweaveBot/internal/store"
)

// 内存上限按插件生效：放不下初始内存的上限使加载失败；常驻实例的内存超过回收阈值时换成新实例。
func TestPluginMemoryLimit(t *testing.T) {
	if testing.Short() {
		t.Skip("short mode")
	}
	wasm := filepath.Join(t.TempDir(), "example.wasm")
	buildPlugin(t, "./plugins/example", wasm)
	st, err := store.Open(filepath.Join(t.TempDir(), "cache.db"), logger.Discard)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	log := logrus.New()
	log.SetLevel(logrus.PanicLevel)
	ctx := context.Background()
	runtime, err := NewRuntime(ctx, RuntimeConfig{ScratchDir: t.TempDir(), MediaDir: t.TempDir()}, st, log, nil)
	if err != nil {
		t.Fatal(err)
	}

	if p, err := runtime.loadPlugin(ctx, wasm, Settings{MemoryMB: 1}); err == nil {
		p.Close(ctx)
		t.Fatal("1MiB 的上限放不下插件的初始内存，应加载失败")
	}

	p, err := runtime.loadPlugin(ctx, wasm, Settings{Instances: 1})
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close(ctx)
	manager := &Manager{plugins: map[string]*Plugin{"example": p}, order: []string{"example"}, registry: &provider.Registry{}}
	memory := func() int64 { return manager.Info()[0].MemoryBytes }
	resident := memory()
	if resident <= 0 {
		t.Fatalf("常驻实例内存 = %d", resident)
	}
	temp, err := p.newInstance(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := memory(), resident+int64(temp.memoryBytes()); got != want {
		t.Fatalf("含临时实例内存 = %d, want %d", got, want)
	}
	before := memory()
	if _, ok := temp.module.Memory().Grow(1); !ok || memory() != before+(1<<16) {
		t.Fatalf("增长一页后内存 = %d, before %d", memory(), before)
	}
	runtime.discard(ctx, temp)
	if got := memory(); got != resident {
		t.Fatalf("临时实例释放后内存 = %d, want %d", got, resident)
	}
	match := func() string {
		t.Helper()
		if err := p.call(ctx, "provider.match", map[string]string{"text": "ex:42"}, nil, nil); err != nil {
			t.Fatal(err)
		}
		inst := <-p.pool
		p.pool <- inst
		return inst.name
	}
	first := match()
	if second := match(); second != first {
		t.Fatalf("内存未超过阈值时应复用实例: %s -> %s", first, second)
	}
	p.recycleAt = 0
	if recycled := match(); recycled == first {
		t.Fatal("内存超过阈值的实例应被替换")
	}
	inst := <-p.pool
	p.pool <- inst
	if got, want := memory(), int64(inst.memoryBytes()); got != want {
		t.Fatalf("实例替换后内存 = %d, want %d", got, want)
	}
	p.Close(ctx)
	if got := memory(); got != 0 {
		t.Fatalf("关闭后内存 = %d", got)
	}
}
