package bot

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	tgb "github.com/go-telegram/bot"
	"github.com/sirupsen/logrus"
	"gorm.io/gorm/logger"

	"github.com/XiaoMengXinX/TuneweaveBot/internal/fetch"
	"github.com/XiaoMengXinX/TuneweaveBot/internal/provider"
	"github.com/XiaoMengXinX/TuneweaveBot/internal/render"
	"github.com/XiaoMengXinX/TuneweaveBot/internal/store"
)

func TestConcurrentMusic(t *testing.T) {
	const requests = 4
	var posted, resolves, uploads, reused atomic.Int32
	allQueued := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch filepath.Base(r.URL.Path) {
		case "song":
			_, _ = w.Write(guestTestAudio())
			return
		case "sendMessage":
			if posted.Add(1) == requests {
				close(allQueued)
			}
		case "deleteMessage", "sendChatAction":
			_, _ = io.WriteString(w, `{"ok":true,"result":true}`)
			return
		case "sendAudio":
			if err := r.ParseMultipartForm(1 << 20); err != nil {
				t.Error(err)
				return
			}
			if r.FormValue("audio") == "audio-id" {
				reused.Add(1)
			} else if len(r.MultipartForm.File["audio"]) == 1 {
				uploads.Add(1)
			} else {
				t.Error("missing audio")
			}
			_, _ = io.WriteString(w, `{"ok":true,"result":{"audio":{"file_id":"audio-id"}}}`)
			return
		}
		_, _ = io.WriteString(w, `{"ok":true,"result":{"message_id":42}}`)
	}))
	defer srv.Close()
	tg, err := tgb.New("1:test", tgb.WithServerURL(srv.URL), tgb.WithSkipGetMe())
	if err != nil {
		t.Fatal(err)
	}
	a := newTestApp(tg)
	a.cfg.Bot.APIURL = srv.URL
	a.cfg.Plugins.AllowPrivateNetworks = true
	a.cacheDir = t.TempDir()
	a.dl = fetch.New(a.cacheDir, 10*time.Second, 0, true)
	a.store, err = store.Open(filepath.Join(t.TempDir(), "cache.db"), logger.Discard)
	if err != nil {
		t.Fatal(err)
	}
	defer a.store.Close()
	p := newFakeProvider()
	p.resolveFn = func(ctx context.Context, ref provider.Ref) (*provider.Track, error) {
		resolves.Add(1)
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-allQueued:
		}
		return &provider.Track{Ref: ref, Title: "Song", Artists: []string{"Artist"}, AudioURL: srv.URL + "/song", Ext: "mp3"}, nil
	}
	setTestProvider(t, a, p)
	a.auth.SetAvailable(p.Name(), true)
	ref := provider.Ref{Provider: p.Name(), ID: "1"}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	var wg sync.WaitGroup
	for i := range requests {
		wg.Go(func() {
			id := int64(i + 1)
			target := musicTarget{chatID: id, origin: requestOrigin{userID: id, chatID: id, source: sourceLink}}
			if err := a.processMusic(ctx, ref, target, nil); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if resolves.Load() != 1 || uploads.Load() != 1 || reused.Load() != requests-1 {
		t.Fatalf("resolves=%d uploads=%d reused=%d", resolves.Load(), uploads.Load(), reused.Load())
	}
	for i := range requests {
		if summary, err := a.store.UserSummary(int64(i + 1)); err != nil || summary.Songs != 1 {
			t.Errorf("user %d: %+v %v", i+1, summary, err)
		}
	}
	if entries, err := os.ReadDir(a.cacheDir); err != nil || len(entries) != 0 {
		t.Fatalf("leftover files: %v %v", entries, err)
	}
}

func TestMusicRefreshOnForbidden(t *testing.T) {
	for _, tc := range []struct {
		name         string
		retries      int
		statuses     []int
		wantResolves int
		retryData    string
	}{
		{"new URL", 3, []int{403, 200}, 2, "skip-denied"},
		{"still forbidden", 3, []int{403, 403}, 2, ""},
		{"retries disabled", 0, []int{403}, 1, ""},
		{"last attempt forbidden", 1, []int{500, 403}, 1, ""},
		{"refresh consumes retry", 2, []int{403, 500, 500}, 2, "skip-denied"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var gets, uploads atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch filepath.Base(r.URL.Path) {
				case "denied", "fresh":
					if r.Method == http.MethodHead {
						return
					}
					i := int(gets.Add(1)) - 1
					if i >= len(tc.statuses) {
						t.Error("unexpected extra download")
						w.WriteHeader(http.StatusForbidden)
						return
					}
					if status := tc.statuses[i]; status != http.StatusOK {
						w.WriteHeader(status)
						return
					}
					_, _ = w.Write(guestTestAudio())
				case "sendAudio":
					uploads.Add(1)
					_, _ = io.WriteString(w, `{"ok":true,"result":{"audio":{"file_id":"uploaded"}}}`)
				default:
					_, _ = io.WriteString(w, `{"ok":true,"result":true}`)
				}
			}))
			defer srv.Close()
			tg, err := tgb.New("1:test", tgb.WithServerURL(srv.URL), tgb.WithSkipGetMe())
			if err != nil {
				t.Fatal(err)
			}
			a := newTestApp(tg)
			var logs bytes.Buffer
			a.log.SetOutput(&logs)
			a.log.SetLevel(logrus.InfoLevel)
			a.cfg.Bot.APIURL = srv.URL
			a.cfg.Plugins.AllowPrivateNetworks = true
			a.cfg.Download.Retries = tc.retries
			a.cacheDir = t.TempDir()
			a.dl = fetch.New(a.cacheDir, time.Second, tc.retries, true)
			a.store, err = store.Open(":memory:", logger.Discard)
			if err != nil {
				t.Fatal(err)
			}
			defer a.store.Close()
			p := newFakeProvider()
			resolves := 0
			p.resolveFn = func(ctx context.Context, ref provider.Ref) (*provider.Track, error) {
				resolves++
				path := "/denied"
				wantData := "original"
				if resolves == 2 {
					path = "/fresh"
					if tc.retryData != "" {
						wantData = tc.retryData
					}
				}
				if ref.ResolveData != wantData {
					t.Errorf("resolve %d: got data %q, want %q", resolves, ref.ResolveData, wantData)
				}
				return &provider.Track{Ref: ref, Title: path[1:], Ext: "mp3", AudioURL: srv.URL + path,
					Extra: map[string]string{"retry_resolve_data": tc.retryData}}, nil
			}
			setTestProvider(t, a, p)
			a.auth.SetAvailable(p.Name(), true)
			ref := provider.Ref{Provider: p.Name(), ID: "1", ResolveData: "original"}
			song, _, err := a.downloadOnce(t.Context(), ref, ref, musicDelivery{chatID: 1, status: func(context.Context, string) error { return nil }})
			if tc.statuses[len(tc.statuses)-1] == http.StatusOK {
				if err != nil || song.SongName != "fresh" || song.FileID != "uploaded" || uploads.Load() != 1 {
					t.Fatalf("refresh: %v, song=%s, uploads=%d", err, song.SongName, uploads.Load())
				}
			} else if err == nil || uploads.Load() != 0 {
				t.Fatalf("denied: %v, uploads=%d", err, uploads.Load())
			}
			if resolves != tc.wantResolves || int(gets.Load()) != len(tc.statuses) {
				t.Fatalf("resolves=%d, media requests=%d", resolves, gets.Load())
			}
			if strings.Contains(logs.String(), "重新解析后发送成功") != (resolves == 2 && err == nil) ||
				strings.Contains(logs.String(), "重新解析后，音频") != (resolves == 2 && err != nil) {
				t.Fatalf("refresh outcome: %s", &logs)
			}
		})
	}
}

func TestOversizeBeforeDownload(t *testing.T) {
	tg, rec := newTestBot(t)
	a := newTestApp(tg)
	p := newFakeProvider()
	p.resolveFn = func(_ context.Context, ref provider.Ref) (*provider.Track, error) {
		return &provider.Track{Ref: ref, Size: cloudUploadLimit + 1, AudioURL: "invalid"}, nil
	}
	setTestProvider(t, a, p)
	a.auth.SetAvailable(p.Name(), true)
	var err error
	a.store, err = store.Open(filepath.Join(t.TempDir(), "cache.db"), logger.Discard)
	if err != nil {
		t.Fatal(err)
	}
	defer a.store.Close()
	err = a.processMusic(t.Context(), provider.Ref{Provider: p.Name(), ID: "1"}, musicTarget{chatID: 1}, nil)
	if !errors.Is(err, errUploadTooLarge) || rec.has("/sendAudio") {
		t.Fatalf("oversize: %v", err)
	}
}

func TestShareRateLimit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a := newTestApp(nil)
		var buf bytes.Buffer
		a.log.SetOutput(&buf)
		a.log.SetLevel(logrus.ErrorLevel)
		var err error
		a.store, err = store.Open(filepath.Join(t.TempDir(), "cache.db"), logger.Discard)
		if err != nil {
			t.Fatal(err)
		}
		defer a.store.Close()
		started, release := make(chan struct{}), make(chan struct{})
		var resolves atomic.Int32
		p := newFakeProvider()
		p.resolveFn = func(context.Context, provider.Ref) (*provider.Track, error) {
			if resolves.Add(1) == 1 {
				close(started)
			}
			<-release
			return nil, provider.ErrRateLimited
		}
		setTestProvider(t, a, p)
		a.auth.SetAvailable(p.Name(), true)
		ref := provider.Ref{Provider: p.Name(), ID: "1"}
		request := func() {
			var last string
			_, _, err := a.ensureMusic(t.Context(), ref, ref, musicDelivery{status: func(_ context.Context, msg string) error { last = msg; return nil }})
			a.logMusicError(t.Context(), err)
			if !errors.Is(err, provider.ErrRateLimited) || last != render.PlatformLimited {
				t.Errorf("status=%q err=%v", last, err)
			}
		}
		var wg sync.WaitGroup
		wg.Go(request)
		<-started
		wg.Go(request)
		synctest.Wait()
		close(release)
		wg.Wait()
		if strings.Count(buf.String(), "level=error") != 1 {
			t.Errorf("expected one shared error: %s", &buf)
		}
		if resolves.Load() != 1 {
			t.Fatalf("resolved %d times", resolves.Load())
		}
	})
}
