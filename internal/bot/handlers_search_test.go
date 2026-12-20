package bot

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	tgb "github.com/go-telegram/bot"
	"github.com/go-telegram/bot/models"
	"gorm.io/gorm/logger"

	"github.com/XiaoMengXinX/TuneweaveBot/internal/provider"
	"github.com/XiaoMengXinX/TuneweaveBot/internal/render"
	"github.com/XiaoMengXinX/TuneweaveBot/internal/store"
)

func TestSearchEscapesResults(t *testing.T) {
	var result string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/editMessageText") {
			if err := r.ParseMultipartForm(1 << 20); err != nil {
				t.Error(err)
			}
			result = r.FormValue("text")
		}
		_, _ = io.WriteString(w, `{"ok":true,"result":{"message_id":10,"chat":{"id":42,"type":"private"}}}`)
	}))
	t.Cleanup(srv.Close)
	tg, err := tgb.New("1:test", tgb.WithServerURL(srv.URL), tgb.WithSkipGetMe())
	testBotURLs.Store(tg, srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	a := newTestApp(tg)
	p := newFakeProvider()
	p.searchFn = func(context.Context, string, int, int) ([]provider.TrackSummary, int, error) {
		return []provider.TrackSummary{{
			Ref:     provider.Ref{Provider: fakeProviderName, ID: "1"},
			Title:   "<album> & 预",
			Artists: []string{"<gv>", "A&B"},
		}}, 1, nil
	}
	setTestProvider(t, a, p)
	a.handleSearch(t.Context(), tg, &models.Update{Message: &models.Message{
		ID:       1,
		Text:     "/search album",
		Chat:     models.Chat{ID: 42, Type: models.ChatTypePrivate},
		Entities: []models.MessageEntity{{Type: models.MessageEntityTypeBotCommand, Length: len("/search")}},
	}})
	if want := "<code>第[1/1]页</code>\n<code>1. </code> <code>&lt;album&gt; &amp; 预 - &lt;gv&gt;/A&amp;B</code>\n"; result != want {
		t.Errorf("search result = %q, want %q", result, want)
	}
}

type searchTelegram struct {
	edits   []string
	answers []string
	markups []models.InlineKeyboardMarkup
	offsets []int
	audios  []string
}

func newSearchTest(t *testing.T, total int) (*App, *tgb.Bot, *searchTelegram) {
	t.Helper()
	fake := &searchTelegram{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if err := r.ParseMultipartForm(1 << 20); err != nil {
			t.Error(err)
		}
		switch {
		case strings.HasSuffix(r.URL.Path, "/editMessageText"):
			fake.edits = append(fake.edits, r.FormValue("text"))
			var markup models.InlineKeyboardMarkup
			if err := json.Unmarshal([]byte(r.FormValue("reply_markup")), &markup); err != nil {
				t.Error(err)
			}
			fake.markups = append(fake.markups, markup)
		case strings.HasSuffix(r.URL.Path, "/answerCallbackQuery"):
			fake.answers = append(fake.answers, r.FormValue("text")+r.FormValue("url"))
			_, _ = io.WriteString(w, `{"ok":true,"result":true}`)
			return
		case strings.HasSuffix(r.URL.Path, "/sendAudio"):
			fake.audios = append(fake.audios, r.FormValue("chat_id")+" "+r.FormValue("audio")+" "+r.FormValue("reply_parameters"))
		case strings.HasSuffix(r.URL.Path, "/deleteMessage"):
			_, _ = io.WriteString(w, `{"ok":true,"result":true}`)
			return
		}
		_, _ = io.WriteString(w, `{"ok":true,"result":{"message_id":10,"chat":{"id":42,"type":"private"}}}`)
	}))
	t.Cleanup(srv.Close)
	tg, err := tgb.New("1:test", tgb.WithServerURL(srv.URL), tgb.WithSkipGetMe())
	testBotURLs.Store(tg, srv.URL)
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
	if err := st.Save(&store.SongInfo{Provider: fakeProviderName, TrackID: "1", SongName: "Song 1", FileID: "cached-audio"}); err != nil {
		t.Fatal(err)
	}
	p := newFakeProvider()
	p.searchFn = func(_ context.Context, _ string, limit, offset int) ([]provider.TrackSummary, int, error) {
		fake.offsets = append(fake.offsets, offset)
		var items []provider.TrackSummary
		for id := offset + 1; id <= min(offset+limit, total); id++ {
			items = append(items, provider.TrackSummary{
				Ref:     provider.Ref{Provider: fakeProviderName, ID: strconv.Itoa(id)},
				Title:   fmt.Sprintf("Song %d", id),
				Artists: []string{"Artist"},
			})
		}
		return items, total, nil
	}
	setTestProvider(t, a, p)
	return a, tg, fake
}

func searchCommand(chat models.Chat) *models.Message {
	return &models.Message{
		ID:       1,
		Text:     "/search 晴天",
		Chat:     chat,
		From:     &models.User{ID: 42},
		Entities: []models.MessageEntity{{Type: models.MessageEntityTypeBotCommand, Length: len("/search")}},
	}
}

func searchPress(t *testing.T, handler tgb.HandlerFunc, tg *tgb.Bot, data string, from int64, reply *models.Message, sent time.Time) {
	t.Helper()
	chat := models.Chat{ID: 42, Type: models.ChatTypePrivate}
	if reply != nil {
		chat = reply.Chat
	}
	handler(t.Context(), tg, &models.Update{CallbackQuery: &models.CallbackQuery{
		ID:      "query",
		From:    models.User{ID: from},
		Data:    data,
		Message: models.MaybeInaccessibleMessage{Message: &models.Message{ID: 10, Date: int(sent.Unix()), Chat: chat, ReplyToMessage: reply}},
	}})
}

func TestSearchPagination(t *testing.T) {
	a, tg, fake := newSearchTest(t, 19)
	command := searchCommand(models.Chat{ID: 42, Type: models.ChatTypePrivate})
	a.handleSearch(t.Context(), tg, &models.Update{Message: command})
	hash := searchHash("晴天")
	edited := *command
	edited.Text = "/search 七里香"
	for _, press := range []struct {
		page  int
		reply *models.Message
	}{{2, command}, {3, command}, {4, command}, {2, &edited}, {2, nil}} {
		a.cooldowns = nil
		searchPress(t, a.handleCallbackSearch, tg, fmt.Sprintf("search %d %s", press.page, hash), 42, press.reply, time.Now())
	}

	// 首次搜索取回全部可展示的结果，之后翻页都取自缓存
	if want := []int{0}; fmt.Sprint(fake.offsets) != fmt.Sprint(want) {
		t.Errorf("offsets = %v, want %v", fake.offsets, want)
	}
	if want := []string{"", "", render.NoMoreResults, render.SearchExpired, render.SearchExpired}; strings.Join(fake.answers, "|") != strings.Join(want, "|") {
		t.Errorf("answers = %q, want %q", fake.answers, want)
	}
	if len(fake.edits) != 3 {
		t.Fatalf("edits = %d, want 3", len(fake.edits))
	}
	for i, tt := range []struct {
		first, last int
		pages       []string
	}{
		{first: 1, last: 8, pages: []string{"search 2 " + hash}},
		{first: 9, last: 16, pages: []string{"search 1 " + hash, "search 3 " + hash}},
		{first: 17, last: 19, pages: []string{"search 2 " + hash}},
	} {
		page := i + 1
		if !strings.HasPrefix(fake.edits[i], render.SearchPage(page, 3)+render.SearchItem(tt.first, fmt.Sprintf("Song %d", tt.first), "Artist")) ||
			!strings.HasSuffix(fake.edits[i], render.SearchItem(tt.last, fmt.Sprintf("Song %d", tt.last), "Artist")) {
			t.Errorf("page %d text = %q", page, fake.edits[i])
		}
		rows := fake.markups[i].InlineKeyboard
		songs := rows[0]
		if len(songs) != tt.last-tt.first+1 || songs[0].Text != strconv.Itoa(tt.first) || songs[0].CallbackData != "music ne_"+base64.RawURLEncoding.EncodeToString([]byte(strconv.Itoa(tt.first))) {
			t.Errorf("page %d song buttons = %+v", page, songs)
		}
		var pages []string
		if len(rows) > 1 {
			for _, button := range rows[1] {
				pages = append(pages, button.CallbackData)
			}
		}
		if fmt.Sprint(pages) != fmt.Sprint(tt.pages) {
			t.Errorf("page %d buttons = %v, want %v", page, pages, tt.pages)
		}
	}
}

func TestSearchMaxPage(t *testing.T) {
	a, tg, fake := newSearchTest(t, 100)
	command := searchCommand(models.Chat{ID: 42, Type: models.ChatTypePrivate})
	hash := searchHash("晴天")
	for page := 5; page <= 6; page++ {
		a.cooldowns = nil
		searchPress(t, a.handleCallbackSearch, tg, fmt.Sprintf("search %d %s", page, hash), 42, command, time.Now())
	}
	if fmt.Sprint(fake.offsets) != "[0]" || len(fake.markups) != 1 {
		t.Fatalf("offsets = %v, edits = %d; want only page 5", fake.offsets, len(fake.markups))
	}
	if !strings.HasPrefix(fake.edits[0], render.SearchPage(5, 5)+render.SearchItem(33, "Song 33", "Artist")) {
		t.Errorf("page 5 text = %q", fake.edits[0])
	}
	if rows := fake.markups[0].InlineKeyboard; len(rows) != 2 || len(rows[1]) != 1 || rows[1][0].CallbackData != "search 4 "+hash {
		t.Errorf("page 5 buttons = %+v, want only previous page", rows)
	}
	if want := []string{"", render.SearchExpired}; strings.Join(fake.answers, "|") != strings.Join(want, "|") {
		t.Errorf("answers = %q, want %q", fake.answers, want)
	}
}

func TestSearchCallbackChecks(t *testing.T) {
	group := models.Chat{ID: -100123, Type: models.ChatTypeSupergroup}
	hash := searchHash("晴天")
	type press struct {
		music bool
		from  int64
		sent  time.Duration
	}
	for _, tt := range []struct {
		name     string
		presses  []press
		want     []string
		requests int
		audios   int
	}{
		{name: "expired page", presses: []press{{from: 42, sent: -11 * time.Minute}}, want: []string{render.SearchExpired}},
		{name: "expired music", presses: []press{{music: true, from: 42, sent: -11 * time.Minute}}, want: []string{render.SearchExpired}},
		{name: "other user page", presses: []press{{from: 7}}, want: []string{render.SearchNotOwner}},
		{name: "other user music", presses: []press{{music: true, from: 7}}, want: []string{render.SearchNotOwner}},
		{name: "page cooldown", presses: []press{{from: 42}, {from: 42}}, want: []string{"", render.Cooldown(5)}, requests: 1},
		{name: "music cooldown", presses: []press{{music: true, from: 42}, {music: true, from: 42}}, want: []string{render.CallbackText, render.Cooldown(10)}, audios: 1},
		{name: "separate cooldowns", presses: []press{{from: 42}, {music: true, from: 42}}, want: []string{"", render.CallbackText}, requests: 1, audios: 1},
		{name: "other user not cooled down", presses: []press{{from: 7}, {from: 42}}, want: []string{render.SearchNotOwner, ""}, requests: 1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			a, tg, fake := newSearchTest(t, 19)
			command := searchCommand(group)
			for _, p := range tt.presses {
				handler, data := a.handleCallbackSearch, "search 2 "+hash
				if p.music {
					handler, data = a.handleCallbackMusic, "music 1"
				}
				searchPress(t, handler, tg, data, p.from, command, time.Now().Add(p.sent))
			}
			if strings.Join(fake.answers, "|") != strings.Join(tt.want, "|") {
				t.Errorf("answers = %q, want %q", fake.answers, tt.want)
			}
			if len(fake.offsets) != tt.requests {
				t.Errorf("search requests = %d, want %d", len(fake.offsets), tt.requests)
			}
			if len(fake.audios) != tt.audios {
				t.Fatalf("audios = %q, want %d", fake.audios, tt.audios)
			}
			for _, audio := range fake.audios {
				if !strings.HasPrefix(audio, "-100123 cached-audio ") || !strings.Contains(audio, `"message_id":1`) {
					t.Errorf("audio = %q, want cached song in group replying to /search", audio)
				}
			}
		})
	}
}

func TestParseProviderArgs(t *testing.T) {
	a := newTestApp(nil)
	for _, tt := range []struct {
		args     string
		provider string
		keyword  string
	}{
		{args: "ne 晴天", provider: "netease", keyword: "晴天"},
		{args: "netease 晴天 七里香", provider: "netease", keyword: "晴天 七里香"},
		{args: "晴天", keyword: "晴天"},
		{args: "unknown 晴天", keyword: "unknown 晴天"},
	} {
		provider, keyword := a.parseProviderArgs(tt.args)
		if provider != tt.provider || keyword != tt.keyword {
			t.Errorf("parseProviderArgs(%q) = %q, %q; want %q, %q", tt.args, provider, keyword, tt.provider, tt.keyword)
		}
	}
	// provider:id 形式由 Registry.Match 解析（/rmcache 在 parseRefArg 失败后回退到它）
	if ref, _, ok := a.providers.Match(context.Background(), "ne:123"); !ok || ref.Provider != "netease" || ref.ID != "123" {
		t.Errorf("Match(ne:123) = %+v, %v", ref, ok)
	}
}

func TestSearchCallbackDataLength(t *testing.T) {
	a := newTestApp(nil)
	keyboard := a.searchKeyboard([]provider.Ref{{Provider: "netease", ID: strconv.FormatInt(math.MaxInt64, 10)}}, 33, searchMaxPage-1, true, searchHash(strings.Repeat("晴", 4096)))
	for _, row := range keyboard.InlineKeyboard {
		for _, button := range row {
			if n := len(button.CallbackData); n == 0 || n > 64 {
				t.Errorf("callback data %q has %d bytes, want 1-64", button.CallbackData, n)
			}
		}
	}
}

func TestSearchCache(t *testing.T) {
	a := newTestApp(nil)
	p := newFakeProvider()
	var calls atomic.Int32
	release := make(chan struct{})
	p.searchFn = func(_ context.Context, keyword string, limit, offset int) ([]provider.TrackSummary, int, error) {
		calls.Add(1)
		<-release
		switch keyword {
		case "失败":
			return nil, 0, errors.New("rate limited")
		case "空":
			return nil, 0, nil
		}
		if limit != searchFetchLimit || offset != 0 {
			t.Errorf("limit/offset = %d/%d, want %d/0", limit, offset, searchFetchLimit)
		}
		items := make([]provider.TrackSummary, 50)
		for i := range items {
			items[i] = provider.TrackSummary{Ref: provider.Ref{ID: strconv.Itoa(i)}}
		}
		return items, 300, nil
	}
	setTestProvider(t, a, p)

	// 并发的相同搜索只请求一次
	var wg sync.WaitGroup
	for range 3 {
		wg.Go(func() {
			if items, err := a.searchTracks(t.Context(), "", "晴天"); err != nil || len(items) != searchFetchLimit {
				t.Errorf("searchTracks = %d 条, %v", len(items), err)
			}
		})
	}
	time.Sleep(20 * time.Millisecond)
	close(release)
	wg.Wait()
	if calls.Load() != 1 {
		t.Fatalf("并发搜索请求了 %d 次, want 1", calls.Load())
	}

	// 默认 provider 写全名或留空、关键词多余的空格都命中同一份缓存
	if _, ok := a.cachedSearch(fakeProviderName, "  晴天 "); !ok {
		t.Error("规范化后的关键词应命中缓存")
	}
	if _, err := a.searchTracks(t.Context(), fakeProviderName, "晴天"); err != nil || calls.Load() != 1 {
		t.Errorf("命中缓存不应再请求, calls = %d", calls.Load())
	}

	// 出错不缓存；没有结果的搜索缓存较短的时间
	for range 2 {
		if _, err := a.searchTracks(t.Context(), "", "失败"); err == nil {
			t.Error("应返回错误")
		}
		if items, err := a.searchTracks(t.Context(), "", "空"); err != nil || len(items) != 0 {
			t.Errorf("空结果 = %d 条, %v", len(items), err)
		}
	}
	if calls.Load() != 4 {
		t.Errorf("出错的搜索应每次重试、空结果应命中缓存, calls = %d", calls.Load())
	}
	expiry := func(keyword string) time.Duration {
		a.searches.mu.Lock()
		defer a.searches.mu.Unlock()
		e := a.searches.entries[a.searchCacheKeyOf("", keyword)]
		return e.expires.Sub(e.at)
	}
	if expiry("晴天") != searchCacheTTL || expiry("空") != searchEmptyTTL {
		t.Errorf("缓存时长 = %v / %v", expiry("晴天"), expiry("空"))
	}

	// 过期后重新请求
	key := a.searchCacheKeyOf("", "晴天")
	a.searches.mu.Lock()
	entry := a.searches.entries[key]
	entry.expires = time.Now()
	a.searches.entries[key] = entry
	a.searches.mu.Unlock()
	if _, ok := a.cachedSearch("", "晴天"); ok {
		t.Error("过期的结果不应命中")
	}
}

func TestSearchCacheEviction(t *testing.T) {
	var c searchCache
	now := time.Now()
	for i := range searchCacheSize + 10 {
		c.put(searchCacheKey{keyword: strconv.Itoa(i)}, nil, now.Add(time.Duration(i)*time.Millisecond))
	}
	if len(c.entries) != searchCacheSize {
		t.Fatalf("缓存条目 = %d, want %d", len(c.entries), searchCacheSize)
	}
	if _, ok := c.get(searchCacheKey{keyword: "0"}, now); ok {
		t.Error("最早写入的条目应被淘汰")
	}
	if _, ok := c.get(searchCacheKey{keyword: strconv.Itoa(searchCacheSize + 9)}, now); !ok {
		t.Error("最新写入的条目应保留")
	}
}
