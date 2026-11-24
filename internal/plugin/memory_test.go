package plugin

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/sirupsen/logrus"
	"gorm.io/gorm/logger"

	"github.com/XiaoMengXinX/TuneweaveBot/internal/store"
)

// 内存上限按插件生效：放不下初始内存的上限使加载失败；常驻实例的内存超过上限一半时换成新实例。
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
	// 把上限调到当前内存的不到两倍，使实例超过阈值
	inst := <-p.pool
	p.memoryMB = int(inst.module.Memory().Size()>>20) + 1
	p.pool <- inst
	if recycled := match(); recycled == first {
		t.Fatal("内存超过上限一半的实例应被替换")
	}
}
