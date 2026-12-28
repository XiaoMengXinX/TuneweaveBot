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
	"testing/synctest"
	"time"

	"github.com/sirupsen/logrus"

	"github.com/XiaoMengXinX/TuneweaveBot/internal/config"
	"github.com/XiaoMengXinX/TuneweaveBot/internal/plugin"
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
		const leftover = "cache/song-123"
		if err := os.MkdirAll(leftover, 0700); err != nil {
			t.Fatal(err)
		}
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
			_, err := Run(t.Context(), ctx, cfg, cfgPath, log, BuildInfo{}, http.DefaultClient)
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
		if _, err := os.Stat(leftover); !os.IsNotExist(err) {
			t.Fatalf("%s: 临时目录未清理: %v", round, err)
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
	if _, err := Run(t.Context(), t.Context(), cfg, cfgPath, log, BuildInfo{}, http.DefaultClient); err == nil || !strings.Contains(err.Error(), "插件目录") {
		t.Fatalf("插件目录不可用时应报错: %v", err)
	}
}

func TestShutdownSkipsConfigCompletion(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	const src = "[plugins.demo]\n"
	if err := os.WriteFile(path, []byte(src), 0600); err != nil {
		t.Fatal(err)
	}
	schemas := []plugin.PluginConfigSchema{{
		Name: "demo", Fields: []plugin.ConfigField{{Key: "language", Type: "string", Default: "en"}},
	}}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	completeMissingConfig(ctx, config.Default(), path, schemas, logrus.New())
	if got, err := os.ReadFile(path); err != nil || string(got) != src {
		t.Fatalf("config after shutdown: %q, %v", got, err)
	}
}

func TestForcedShutdownWaitsForWebHandler(t *testing.T) {
	work, force := context.WithCancel(t.Context())
	defer force()
	a := &App{workCtx: work}
	started, release := make(chan struct{}), make(chan struct{})
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(started)
		<-release
	}))
	srv.Config.ConnState = a.trackWebConn
	srv.Start()
	defer srv.Close()
	clientDone := make(chan error, 1)
	go func() {
		resp, err := srv.Client().Get(srv.URL)
		if err == nil {
			resp.Body.Close()
		}
		clientDone <- err
	}()
	select {
	case err := <-clientDone:
		close(release)
		t.Fatalf("request ended before handler started: %v", err)
	case <-started:
	}
	force()
	result := make(chan error, 1)
	go func() {
		result <- a.drain(func(context.Context) bool {
			_ = srv.Config.Close()
			return false
		}, force)
	}()
	<-clientDone
	select {
	case <-result:
		close(release)
		t.Fatal("shutdown finished while the handler was still running")
	case <-time.After(50 * time.Millisecond):
	}
	close(release)
	if err := <-result; err != nil {
		t.Fatal(err)
	}
}

func TestTaskDrain(t *testing.T) {
	for _, how := range []string{"finish", "interrupt", "timeout"} {
		t.Run(how, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				work, force := context.WithCancel(t.Context())
				defer force()
				a := &App{workCtx: work, log: logrus.New()}
				release := make(chan struct{})
				finished := make(chan bool, 1)
				result := make(chan error, 1)
				go func() {
					result <- a.drain(func(ctx context.Context) bool {
						// 模拟一个已接收的面板请求在退出期间登记下载。
						a.goInflight(t.Context(), func(ctx context.Context) {
							select {
							case <-ctx.Done():
								finished <- false
							case <-release:
								finished <- true
							}
						})
						return true
					}, force)
				}()
				synctest.Wait()
				if len(result) != 0 || work.Err() != nil {
					t.Fatal("task was interrupted before shutdown deadline")
				}
				switch how {
				case "finish":
					close(release)
				case "interrupt":
					force()
				case "timeout":
					time.Sleep(drainTimeout)
				}
				if err := <-result; err != nil {
					t.Fatal(err)
				}
				if completed := <-finished; completed != (how == "finish") {
					t.Fatalf("task completed = %v", completed)
				}
			})
		})
	}
}

func TestDrainTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		work, cancel := context.WithCancel(t.Context())
		defer cancel()
		a := &App{workCtx: work, log: logrus.New()}
		release := make(chan struct{})
		defer close(release)
		a.goInflight(t.Context(), func(context.Context) { <-release })
		start := time.Now()
		err := a.drain(func(ctx context.Context) bool {
			<-ctx.Done()
			return false
		}, cancel)
		if err == nil || work.Err() == nil || time.Since(start) != drainTimeout+cancelTimeout {
			t.Fatalf("drain after %v: err=%v, work=%v", time.Since(start), err, work.Err())
		}
	})
}
