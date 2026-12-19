package bot

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	tgb "github.com/go-telegram/bot"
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
			_, _, err := a.ensureMusic(t.Context(), ref, ref, musicDelivery{status: func(msg string) error { last = msg; return nil }})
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
		if resolves.Load() != 1 {
			t.Fatalf("resolved %d times", resolves.Load())
		}
	})
}
