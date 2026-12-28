package bot

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"testing"
	"time"

	tgb "github.com/go-telegram/bot"
	"github.com/go-telegram/bot/models"

	"github.com/XiaoMengXinX/TuneweaveBot/internal/plugin"
	"github.com/XiaoMengXinX/TuneweaveBot/internal/render"
	"github.com/XiaoMengXinX/TuneweaveBot/internal/selfupdate"
)

func TestUpdateOfferIsSingleUseAndExpires(t *testing.T) {
	a := &App{updateOffers: map[string]updateOffer{}}
	_, markup := a.offerUpdates(updateCheck{plugins: []plugin.Update{{Name: "netease", DisplayName: "网易云音乐"}}})
	token := markup.InlineKeyboard[0][0].CallbackData[len(updateCallbackPrefix):]

	offer, ok := a.takeUpdateOffer(token)
	if !ok || len(offer.names) != 1 || offer.names[0] != "netease" {
		t.Fatalf("take = %+v, %v", offer, ok)
	}
	if _, ok := a.takeUpdateOffer(token); ok {
		t.Error("按钮应只能使用一次")
	}

	a.updateOffers["old"] = updateOffer{names: []string{"netease"}, expires: time.Now().Add(-time.Second)}
	if _, ok := a.takeUpdateOffer("old"); ok {
		t.Error("过期按钮不应生效")
	}
}

// 重载只停止轮询：在途 handler 拿到的是 workCtx，不随轮询 ctx 取消。
func TestHandlersSurvivePollingStop(t *testing.T) {
	workCtx, cancelWork := context.WithCancel(context.Background())
	defer cancelWork()
	pollCtx, stopPolling := context.WithCancel(workCtx)
	a := &App{workCtx: workCtx}

	var got context.Context
	h := a.recoverMiddleware(func(ctx context.Context, _ *tgb.Bot, _ *models.Update) { got = ctx })
	stopPolling()
	h(pollCtx, nil, &models.Update{})
	if got.Err() != nil {
		t.Fatal("停止轮询后 handler 的 ctx 不应被取消")
	}
	cancelWork()
	if got.Err() == nil {
		t.Fatal("进程退出时 handler 的 ctx 应被取消")
	}
}

type releaseTransport struct{ t *testing.T }

func (tr releaseTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.String() != "https://api.github.com/repos/XiaoMengXinX/TuneweaveBot/releases/latest" {
		tr.t.Error("检查更新时不应下载主程序")
	}
	name := "TuneweaveBot_" + runtime.GOOS + "_" + runtime.GOARCH
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	body := fmt.Sprintf(`{"tag_name":"v1.1.0","assets":[{"name":%q,"size":123,"digest":"sha256:%s"}]}`, name, strings.Repeat("a", 64))
	return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}, nil
}

func TestBotUpdateWithoutPlugins(t *testing.T) {
	a, tg, sent := newNoSourceApp(t)
	a.build.VersionName = "v1.0.0"
	a.updateClient = &http.Client{Transport: releaseTransport{t}}
	a.updateOffers = make(map[string]updateOffer)
	a.notifyUpdates(t.Context())
	if calls := sent.take(); len(calls) != 1 || !strings.Contains(calls[0], "v1.0.0 → v1.1.0") {
		t.Fatalf("定时通知 = %v", calls)
	}
	m := commandMessage("/checkupdate")
	m.From.ID, m.Chat.ID = 42, 42
	a.adminOnly(a.handleCheckUpdate)(t.Context(), tg, &models.Update{Message: m})
	if calls := sent.take(); len(calls) != 2 || !strings.Contains(calls[1], "v1.0.0 → v1.1.0") {
		t.Fatalf("手动检查 = %v", calls)
	}

	a.web.guard = newWebGuard()
	handler := a.webHandler()
	post := func(id int64, path, body string, want int) []byte {
		t.Helper()
		req := httptest.NewRequest("POST", "/api/admin/"+path, strings.NewReader(body))
		req.Header.Set("Authorization", initDataScheme+signedInitData(a.cfg.Bot.Token, id))
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != want {
			t.Fatalf("%s HTTP %d, want %d", path, rec.Code, want)
		}
		return rec.Body.Bytes()
	}
	var response struct {
		Bot     struct{ From, To, Token string }
		Checked int
		Updates []updateDTO
	}
	if err := json.Unmarshal(post(42, "plugins/check", "{}", 200), &response); err != nil {
		t.Fatal(err)
	}
	b := response.Bot
	if b.From != "v1.0.0" || b.To != "v1.1.0" || b.Token == "" || response.Checked != 1 || len(response.Updates) != 0 {
		t.Fatal("无插件时面板应单独提供对应版本的主程序更新")
	}
	post(7, "bot/update", fmt.Sprintf(`{"token":%q}`, b.Token), 403)
	post(42, "bot/update", `{"token":"expired"}`, 409)
	a.updating.Store(true)
	post(42, "bot/update", fmt.Sprintf(`{"token":%q}`, b.Token), 409)
	a.updating.Store(false)
	pluginToken := a.saveUpdateOffer(updateOffer{names: []string{"demo"}})
	post(42, "bot/update", fmt.Sprintf(`{"token":%q}`, pluginToken), 409)
	offer, ok := a.takeUpdateOffer(b.Token)
	if !ok || offer.bot == nil || offer.bot.Version != b.To || a.pollCtx.Err() != nil {
		t.Fatal("检查和未授权请求不应安装主程序")
	}
	a.build.VersionName = b.To
	a.notifyUpdates(t.Context())
	if calls := sent.take(); len(calls) != 0 {
		t.Fatal("主程序已是最新时不应发送通知")
	}
}

func TestSeparateBotAndPluginOffers(t *testing.T) {
	a := &App{updateOffers: map[string]updateOffer{}, build: BuildInfo{VersionName: "v1.0.0"}}
	check := updateCheck{
		err:     fmt.Errorf("dial tcp private:443"),
		bot:     &selfupdate.Release{Version: "v1.1.0"},
		plugins: []plugin.Update{{Name: "netease", DisplayName: "网易云音乐"}},
	}
	text, markup := a.offerUpdates(check)
	if strings.Contains(text, "private") || !strings.Contains(text, "网易云音乐") || !strings.Contains(text, "v1.1.0") || len(markup.InlineKeyboard) != 2 {
		t.Fatalf("更新通知 = %q", text)
	}
	for _, row := range markup.InlineKeyboard {
		btn := row[0]
		offer, ok := a.takeUpdateOffer(strings.TrimPrefix(btn.CallbackData, updateCallbackPrefix))
		if !ok {
			t.Fatal("更新按钮无效")
		}
		switch btn.Text {
		case render.UpdateBot:
			if offer.bot != check.bot || len(offer.names) > 0 {
				t.Fatal("主程序更新不应安装插件")
			}
		case render.UpdatePlugins:
			if offer.bot != nil || len(offer.names) != 1 || offer.names[0] != "netease" {
				t.Fatal("插件更新不应替换主程序")
			}
		default:
			t.Fatalf("未知操作 %q", btn.Text)
		}
	}
}

func TestImpossibleUpdateSchedule(t *testing.T) {
	a := newTestApp(nil)
	a.cfg.Bot.UpdateCron = "0 0 30 2 *"
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	a.watchUpdates(ctx)
	if ctx.Err() != nil {
		t.Fatal("没有有效日期的计划应停止检查")
	}
}
