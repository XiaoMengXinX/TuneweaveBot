package plugin

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sirupsen/logrus"
	"gorm.io/gorm/logger"

	"github.com/XiaoMengXinX/TuneweaveBot/internal/store"
)

// buildPlugin 把 pkg 构建为 WASM 插件，ldflags 追加到链接参数。
func buildPlugin(t *testing.T, pkg, out string, ldflags ...string) {
	t.Helper()
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("go", "build", "-buildmode=c-shared", "-trimpath", "-ldflags="+strings.Join(append([]string{"-s", "-w"}, ldflags...), " "), "-o", out, pkg)
	cmd.Dir = root
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS=wasip1", "GOARCH=wasm")
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build %s: %v\n%s", pkg, err, b)
	}
}

func TestInstallUninstall(t *testing.T) {
	if testing.Short() {
		t.Skip("short mode")
	}
	source := filepath.Join(t.TempDir(), "example.wasm")
	buildPlugin(t, "./plugins/example", source)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.ServeFile(w, r, source)
	}))
	defer srv.Close()

	dir := t.TempDir()
	buildPlugin(t, "./plugins/netease", filepath.Join(dir, "netease.wasm"))
	st, err := store.Open(filepath.Join(t.TempDir(), "cache.db"), logger.Discard)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	log := logrus.New()
	log.SetLevel(logrus.PanicLevel)
	ctx := context.Background()
	load := func() *Manager {
		t.Helper()
		m, err := Load(ctx, Config{
			Dir:     dir,
			Default: "netease",
			Runtime: RuntimeConfig{AllowPrivateNetworks: true, ScratchDir: t.TempDir(), MediaDir: t.TempDir()},
		}, st, log, nil)
		if err != nil {
			t.Fatal(err)
		}
		return m
	}

	m := load()
	name, err := m.Install(ctx, srv.URL)
	if err != nil || name != "example" {
		t.Fatalf("Install = %q, %v", name, err)
	}
	installed := filepath.Join(dir, "example.wasm.gz")
	if _, err := os.Stat(installed); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Install(ctx, srv.URL); err == nil {
		t.Error("重复安装应被拒绝")
	}
	m.Close(ctx)

	m = load()
	defer m.Close(ctx)
	if info := m.Info(); len(info) != 2 {
		t.Fatalf("info = %+v", info)
	}
	if err := m.CheckDisable("example"); err != nil {
		t.Error(err)
	}
	if err := m.CheckDisable("missing"); err == nil {
		t.Error("不存在的插件不能停用")
	}
	if err := m.Uninstall("example"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(installed); !os.IsNotExist(err) {
		t.Errorf("卸载后文件仍存在: %v", err)
	}
}
