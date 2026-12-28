package bot

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/XiaoMengXinX/TuneweaveBot/internal/config"
	"github.com/XiaoMengXinX/TuneweaveBot/internal/plugin"
	"github.com/XiaoMengXinX/TuneweaveBot/internal/webapp"
)

func TestPluginManagement(t *testing.T) {
	if testing.Short() {
		t.Skip("builds WASM fixtures")
	}
	a, tg, telegram := newSearchTest(t, 0)
	dir := t.TempDir()
	for name, src := range map[string]string{"example": "./plugins/example", "other": "./internal/plugin/testdata/credential.go"} {
		cmd := exec.Command("go", "build", "-buildmode=c-shared", "-trimpath", "-ldflags=-s -w", "-o", filepath.Join(dir, name+".wasm"), src)
		cmd.Dir = "../.."
		cmd.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS=wasip1", "GOARCH=wasm")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("build %s: %v\n%s", src, err, out)
		}
	}
	a.cfgPath = filepath.Join(t.TempDir(), "config.toml")
	const disabled = "[plugins.other]\nenabled = false\n"
	if err := os.WriteFile(a.cfgPath, []byte(disabled), 0600); err != nil {
		t.Fatal(err)
	}
	load := func(off bool) {
		t.Helper()
		m, err := plugin.Load(t.Context(), plugin.Config{
			Dir: dir, Default: "example",
			Runtime: plugin.RuntimeConfig{ScratchDir: t.TempDir(), MediaDir: t.TempDir()},
			Plugins: map[string]plugin.Settings{"other": {Disabled: off}},
		}, a.store, a.log, nil)
		if err != nil {
			t.Fatal(err)
		}
		a.plugins, a.providers, a.auth = m, m.Providers(), m.Auths()
		a.generation++
		a.pollCtx, a.reload = context.WithCancelCause(a.workCtx)
	}
	checkConfig := func(want string, reloaded bool) {
		t.Helper()
		b, err := os.ReadFile(a.cfgPath)
		if err != nil || string(b) != want || (context.Cause(a.pollCtx) == ErrReload) != reloaded {
			t.Fatalf("config = %q, err = %v, reload = %v", b, err, context.Cause(a.pollCtx))
		}
	}
	load(true)
	defer func() { a.plugins.Close(context.Background()) }()
	result, err := a.apiPlugins(nil, webapp.User{})
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(result)
	if err != nil || !strings.Contains(string(data), `"memory_bytes":`+strconv.FormatInt(a.plugins.Info()[0].MemoryBytes, 10)) {
		t.Fatalf("插件列表内存: %s, %v", data, err)
	}
	press := func(data string, user int64) {
		searchPress(t, a.adminOnly(a.handleCallbackPlugin), tg, data, user, nil, time.Now())
	}
	text, list := a.pluginPage(a.pluginStatuses(), "list", 0)
	if !strings.Contains(text, "已停用") || len(list.InlineKeyboard[0]) != 2 || len(list.InlineKeyboard[1]) != 2 {
		t.Fatalf("插件列表: %s, %+v", text, list)
	}
	ask := list.InlineKeyboard[1][1].CallbackData
	press(ask, 42)
	confirm := telegram.markups[0].InlineKeyboard[0]
	press(confirm[1].CallbackData, 42)
	checkConfig(disabled, false)
	press(ask, 42)
	press(confirm[0].CallbackData, 7)
	checkConfig(disabled, false)
	press(confirm[0].CallbackData, 42)
	checkConfig("[plugins.other]\nenabled = true\n", true)
	a.plugins.Close(t.Context())
	load(false)
	press(confirm[0].CallbackData, 42)
	if !strings.Contains(telegram.answers[len(telegram.answers)-1], "/plugin") {
		t.Fatal("旧按钮应提示刷新")
	}
	disable := func(name, body string) error {
		r := httptest.NewRequest("POST", "/", strings.NewReader(body))
		r.SetPathValue("name", name)
		_, err := a.apiPluginSetEnabled(r, webapp.User{ID: 42})
		return err
	}
	if disable("session", "{}") == nil {
		t.Fatal("缺少 enabled 时应拒绝变更")
	}
	checkConfig("[plugins.other]\nenabled = true\n", false)
	_, details := a.pluginPage(a.pluginStatuses(), "detail", 1)
	settings := details.InlineKeyboard[0]
	if len(settings) != 2 {
		t.Fatalf("缺少登录开关：%v", settings)
	}
	press(settings[1].CallbackData, 7)
	checkConfig("[plugins.other]\nenabled = true\n", false)
	press(settings[1].CallbackData, 42)
	checkConfig("[plugins.other]\nauth_notify = false\nenabled = true\n", false)
	configPage, err := a.apiConfig(nil, webapp.User{})
	if err != nil {
		t.Fatal(err)
	}
	configData, err := json.Marshal(configPage)
	if err != nil || !strings.Contains(string(configData), `"plugins.other"`) || !strings.Contains(string(configData), `"auth_notify"`) {
		t.Fatal("missing plugin settings")
	}
	for _, schema := range a.plugins.ConfigSchemas() {
		if schema.HasAuth && schema.Name != "other" {
			t.Fatal("schema must use the plugin filename")
		}
	}
	item := a.pluginStatuses()[1]
	if item.AuthNotify || !item.AuthCheck {
		t.Fatal("关闭掉登录提醒影响了登录检测")
	}
	if err := disable("session", `{"enabled":false}`); err != nil {
		t.Fatal(err)
	}
	checkConfig("[plugins.other]\nauth_notify = false\nenabled = false\n", true)

	// 当前默认音源也可以停用
	a.pollCtx, a.reload = context.WithCancelCause(a.workCtx)
	if err := disable("example", `{"enabled":false}`); err != nil {
		t.Fatal(err)
	}
	checkConfig("[plugins.other]\nauth_notify = false\nenabled = false\n\n[plugins.example]\nenabled = false\n", true)
}

func TestPluginUpdateTokenPrivacy(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte(`[bot]
token = "123456:ABC"
[plugins.kuwo]
github_token = "private-token"
`), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	settings := pluginConfig(cfg, "").Plugins["kuwo"]
	if settings.GitHubToken != "private-token" || strings.Contains(string(settings.Config), "private-token") {
		t.Fatal("update token was not isolated from plugin config")
	}
	a := &App{cfg: cfg, plugins: &plugin.Manager{}}
	page, err := a.apiConfig(nil, webapp.User{})
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(page)
	if err != nil || strings.Contains(string(data), "private-token") || !strings.Contains(string(data), `"github_token"`) {
		t.Fatal("admin config should only report whether the token is set")
	}
}

func TestPluginCallTimeoutConfig(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte(`[bot]
token = "123456:ABC"
[plugins]
call_timeout = "30s"
[plugins.01-kuwo]
call_timeout = "45s"
`), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	pc := pluginConfig(cfg, "")
	s := pc.Plugins["01-kuwo"]
	if pc.Runtime.CallTimeout != 30*time.Second || s.CallTimeout != 45*time.Second || strings.Contains(string(s.Config), "call_timeout") {
		t.Fatalf("global %s, override %s, plugin config %s", pc.Runtime.CallTimeout, s.CallTimeout, s.Config)
	}
	a := &App{cfg: cfg, plugins: &plugin.Manager{}}
	page, err := a.apiConfig(nil, webapp.User{})
	if err != nil {
		t.Fatal(err)
	}
	for _, section := range page.(map[string]any)["sections"].([]configSection) {
		if section.Name == "plugins.01-kuwo" {
			for _, item := range section.Items {
				if item.Key == "call_timeout" && item.Value == "45s" && !item.Secret {
					return
				}
			}
		}
	}
	t.Fatal("plugin timeout missing from admin config")
}
