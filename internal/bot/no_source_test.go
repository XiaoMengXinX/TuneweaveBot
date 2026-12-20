package bot

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	tgb "github.com/go-telegram/bot"
	"github.com/go-telegram/bot/models"
	"gorm.io/gorm/logger"

	"github.com/XiaoMengXinX/TuneweaveBot/internal/plugin"
	"github.com/XiaoMengXinX/TuneweaveBot/internal/provider"
	"github.com/XiaoMengXinX/TuneweaveBot/internal/render"
	"github.com/XiaoMengXinX/TuneweaveBot/internal/store"
	"github.com/XiaoMengXinX/TuneweaveBot/internal/webapp"
)

// sentTexts 记录 bot 发给 Telegram 的全部文本。
type sentTexts struct {
	mu    sync.Mutex
	calls []string // "<方法> <文本>"
}

func (s *sentTexts) take() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	calls := s.calls
	s.calls = nil
	return calls
}

// newNoSourceApp 加载一个空插件目录，得到与真实启动相同的无音源状态。
func newNoSourceApp(t *testing.T) (*App, *tgb.Bot, *sentTexts) {
	t.Helper()
	sent := &sentTexts{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseMultipartForm(1 << 20); err != nil {
			t.Error(err)
		}
		method := r.URL.Path[strings.LastIndexByte(r.URL.Path, '/')+1:]
		sent.mu.Lock()
		sent.calls = append(sent.calls, method+" "+r.FormValue("text")+r.FormValue("results"))
		sent.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if method == "answerCallbackQuery" || method == "answerInlineQuery" {
			_, _ = io.WriteString(w, `{"ok":true,"result":true}`)
			return
		}
		_, _ = io.WriteString(w, `{"ok":true,"result":{"message_id":10,"chat":{"id":7,"type":"private"}}}`)
	}))
	t.Cleanup(srv.Close)
	tg, err := tgb.New("1:test", tgb.WithServerURL(srv.URL), tgb.WithSkipGetMe())
	if err != nil {
		t.Fatal(err)
	}
	a := newTestApp(tg)
	st, err := store.Open(filepath.Join(t.TempDir(), "cache.db"), logger.Discard)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	a.store = st
	m, err := plugin.Load(t.Context(), plugin.Config{
		Dir: t.TempDir(), Default: "netease",
		Runtime: plugin.RuntimeConfig{ScratchDir: t.TempDir(), MediaDir: t.TempDir()},
	}, st, a.log, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { m.Close(context.Background()) })
	a.plugins, a.providers, a.auth, a.recognizers = m, m.Providers(), m.Auths(), m.Recognizers()
	a.cfg.Plugins.Default = "netease"
	a.pollCtx, a.reload = context.WithCancelCause(a.workCtx)
	return a, tg, sent
}

// 无音源时命令给出明确提示，普通消息和链接保持安静。
func TestNoSourceTelegram(t *testing.T) {
	a, tg, sent := newNoSourceApp(t)
	ctx := t.Context()
	run := func(handler tgb.HandlerFunc, text string) []string {
		t.Helper()
		handler(ctx, tg, &models.Update{Message: commandMessage(text)})
		return sent.take()
	}
	last := func(calls []string) string {
		t.Helper()
		if len(calls) == 0 {
			t.Fatal("没有任何回复")
		}
		return calls[len(calls)-1]
	}

	for name, handler := range map[string]tgb.HandlerFunc{"/music": a.handleMusic, "/search": a.handleSearch, "/lyric": a.handleLyric} {
		for _, args := range []string{"晴天", "netease 晴天", "https://music.163.com/song?id=1"} {
			if got := last(run(handler, name+" "+args)); !strings.HasSuffix(got, " "+render.NoProvider) {
				t.Errorf("%s %s 的回复 = %q", name, args, got)
			}
		}
	}

	for _, text := range []string{"随便聊聊", "https://music.163.com/song?id=1", "https://example.com/unknown", "12345"} {
		m := commandMessage(text)
		m.Entities = nil
		a.handleDefault(ctx, tg, &models.Update{Message: m})
		if calls := sent.take(); len(calls) != 0 {
			t.Errorf("普通消息 %q 不应有回复: %v", text, calls)
		}
	}

	// 旧的纯数字深链和按钮没有可归属的音源
	if got := last(run(a.handleStart, "/start 12345")); !strings.Contains(got, "尚未启用音源插件") {
		t.Errorf("/start 应回到帮助: %q", got)
	}
	if got := last(run(a.handleHelp, "/help")); !strings.Contains(got, "/music") || !strings.Contains(got, "尚未启用音源插件") {
		t.Errorf("/help = %q", got)
	}
	a.handleCallbackMusic(ctx, tg, &models.Update{CallbackQuery: &models.CallbackQuery{ID: "q", From: models.User{ID: 7}, Data: "music 12345"}})
	if got := last(sent.take()); got != "answerCallbackQuery "+render.SearchExpired {
		t.Errorf("旧点歌按钮 = %q", got)
	}

	for query, want := range map[string]string{"search 晴天": render.NoProvider, "https://music.163.com/song?id=1": render.InlineHelpHint, "晴天": render.InlineHelpHint} {
		a.handleInline(ctx, tg, &models.Update{InlineQuery: &models.InlineQuery{ID: "inline", Query: query}})
		if got := last(sent.take()); !strings.HasPrefix(got, "answerInlineQuery ") || !strings.Contains(got, want) {
			t.Errorf("inline %q = %q", query, got)
		}
	}

	m := commandMessage("/plugin")
	m.From.ID, m.Chat.ID = 42, 42
	a.adminOnly(a.handlePlugin)(ctx, tg, &models.Update{Message: m})
	if got := last(sent.take()); !strings.Contains(got, "尚未安装插件") {
		t.Errorf("/plugin = %q", got)
	}
	if got := last(run(a.handleLogin, "/login")); !strings.HasSuffix(got, render.LoginUnavailable) {
		t.Errorf("/login = %q", got)
	}
	a.statusSem = a.musicSem
	if got := last(run(a.handleStatus, "/status")); strings.Contains(got, "[插件]") || strings.Contains(got, "[登录]") {
		t.Errorf("/status = %q", got)
	}
	if _, failure := a.recognizeVoice(ctx, &models.Voice{FileID: "voice"}); failure != render.RecognizeDisabled {
		t.Errorf("识曲提示 = %q", failure)
	}

	// 定时任务面对空插件集合
	a.checkCredentials(ctx)
	a.notifyPluginUpdates(ctx)
	if calls := sent.take(); len(calls) != 0 {
		t.Errorf("定时检查不应发消息: %v", calls)
	}
}

// 面板在无音源时返回空列表，并能保存默认音源设置。
func TestNoSourcePanel(t *testing.T) {
	a, _, _ := newNoSourceApp(t)
	encode := func(v any, err error) string {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		data, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	if got := encode(a.apiMe(nil, webapp.User{ID: 42})); !strings.Contains(got, `"providers":[]`) {
		t.Errorf("me = %s", got)
	}
	if got := encode(a.apiPlugins(nil, webapp.User{ID: 42})); !strings.Contains(got, `"plugins":[]`) || !strings.Contains(got, `"default":"netease"`) {
		t.Errorf("plugins = %s", got)
	}
	if got := encode(a.apiLoginState(httptest.NewRequest("GET", "/", nil), webapp.User{ID: 42})); !strings.Contains(got, `"providers":[]`) {
		t.Errorf("login = %s", got)
	}
	search := httptest.NewRequest("GET", "/?q=晴天", nil)
	a.web.guard = newWebGuard()
	if _, err := a.apiSearch(search, webapp.User{ID: 42}); err == nil || !strings.Contains(err.Error(), render.NoProvider) {
		t.Errorf("search = %v", err)
	}

	a.cfgPath = filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(a.cfgPath, []byte("[plugins]\ndefault = \"netease\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	setDefault := func(name string) error {
		body, _ := json.Marshal(map[string]string{"name": name})
		_, err := a.apiPluginSetDefault(httptest.NewRequest("POST", "/", strings.NewReader(string(body))), webapp.User{ID: 42})
		return err
	}
	if err := setDefault("qqmusic"); err == nil || context.Cause(a.pollCtx) != nil {
		t.Fatalf("未启用的音源不能设为默认: %v", err)
	}
	if err := setDefault(""); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(a.cfgPath); string(got) != "[plugins]\ndefault = \"\"\n" || context.Cause(a.pollCtx) != ErrReload {
		t.Fatalf("config = %q, reload = %v", got, context.Cause(a.pollCtx))
	}
}

// 生成的深链和按钮自带来源；旧版纯数字链接仍归到默认音源。
func TestRefLinksKeepSource(t *testing.T) {
	a := newTestApp(nil)
	ref := provider.Ref{Provider: fakeProviderName, ID: "123"}
	if got := a.encodeRef(ref); got != "ne_MTIz" {
		t.Errorf("encodeRef = %q", got)
	}
	for _, arg := range []string{"ne_MTIz", "123"} {
		if got, ok := a.parseStartParam(arg); !ok || got != ref {
			t.Errorf("parse %q = %+v, %v", arg, got, ok)
		}
	}
}
