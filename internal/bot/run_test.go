package bot

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sirupsen/logrus"

	"github.com/XiaoMengXinX/TuneweaveBot/internal/config"
)

// 全新目录、没有插件目录时 Run 能启动到开始轮询；重启后仍然如此，旧计划只迁移一次。
func TestRunWithoutPlugins(t *testing.T) {
	polling := make(chan struct{}, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "/getMe"):
			_, _ = io.WriteString(w, `{"ok":true,"result":{"id":1,"is_bot":true,"first_name":"T","username":"testbot","active_usernames":["testbot"]}}`)
		case strings.HasSuffix(r.URL.Path, "/getUpdates"):
			select {
			case polling <- struct{}{}:
			default:
			}
			time.Sleep(50 * time.Millisecond)
			_, _ = io.WriteString(w, `{"ok":true,"result":[]}`)
		default:
			_, _ = io.WriteString(w, `{"ok":true,"result":true}`)
		}
	}))
	defer srv.Close()

	t.Chdir(t.TempDir())
	const cfgPath = "config.toml"
	bot := "token = \"1:test\"\napi_url = \"" + srv.URL + "\"\n\n"
	const plugins = "[plugins]\ndir = \"./plugins\"\ndefault = \"netease\"\n"
	const disabled = "update_cron = \"\"\n"
	content := "[bot]\n" + bot + plugins + disabled
	if err := os.WriteFile(cfgPath, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	log := logrus.New()
	log.SetOutput(io.Discard)

	want := "[bot]\n" + disabled + bot + plugins
	for _, round := range []string{"首次启动", "重启"} {
		cfg, err := config.Load(cfgPath)
		if err != nil {
			t.Fatal(err)
		}
		if cfg.Bot.UpdateCron != "" {
			t.Fatalf("%s: 定时检查应保持关闭", round)
		}
		cfg.Log.Path = filepath.Join(t.TempDir(), "log")
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		go func() {
			_, err := Run(ctx, cfg, cfgPath, log, BuildInfo{}, http.DefaultClient)
			done <- err
		}()
		select {
		case <-polling:
		case err := <-done:
			cancel()
			t.Fatalf("%s: Run 提前返回: %v", round, err)
		case <-time.After(30 * time.Second):
			cancel()
			t.Fatalf("%s: 未开始轮询", round)
		}
		if info, err := os.Stat("plugins"); err != nil || !info.IsDir() {
			t.Fatalf("%s: 应创建插件目录: %v", round, err)
		}
		cancel()
		if err := <-done; err != nil {
			t.Fatalf("%s: %v", round, err)
		}
		if got, _ := os.ReadFile(cfgPath); string(got) != want {
			t.Fatalf("%s: 迁移后的配置错误: %q", round, got)
		}
	}

	// 插件目录的路径被普通文件占用时报错并指出原因
	if err := os.Remove("plugins"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile("plugins", nil, 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Run(t.Context(), cfg, cfgPath, log, BuildInfo{}, http.DefaultClient); err == nil || !strings.Contains(err.Error(), "插件目录") {
		t.Fatalf("插件目录不可用时应报错: %v", err)
	}
}
