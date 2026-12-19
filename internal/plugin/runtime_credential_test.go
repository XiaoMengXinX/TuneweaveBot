package plugin

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/sirupsen/logrus"
	"gorm.io/gorm/logger"

	"github.com/XiaoMengXinX/TuneweaveBot/internal/provider"
	"github.com/XiaoMengXinX/TuneweaveBot/internal/store"
)

// 在 WASM 调用 host.log 时暂停，让一个常驻实例保持占用。
type holdLog struct {
	entered chan struct{}
	resume  chan struct{}
}

func (l holdLog) Write(b []byte) (int, error) {
	close(l.entered)
	<-l.resume
	return len(b), nil
}

func TestRuntimeCredential(t *testing.T) {
	if testing.Short() {
		t.Skip("short mode")
	}
	wasm := filepath.Join(t.TempDir(), "session.wasm")
	buildPlugin(t, "./internal/plugin/testdata/credential.go", wasm)
	ctx := t.Context()
	log := logrus.New()
	hold := holdLog{make(chan struct{}), make(chan struct{})}
	log.SetOutput(hold)
	st, err := store.Open(filepath.Join(t.TempDir(), "cache.db"), logger.Discard)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	r, err := NewRuntime(ctx, RuntimeConfig{Instances: 2, ScratchDir: t.TempDir(), MediaDir: t.TempDir()}, st, log, nil)
	if err != nil {
		t.Fatal(err)
	}
	p, err := r.loadPlugin(ctx, wasm, Settings{})
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close(ctx)
	auth := AuthAdapter{plugin: p}
	recognizer := RecognizerAdapter{plugin: p}
	check := func(credential string, applies int) {
		t.Helper()
		if value, found, err := st.PluginKVGet("session", "credential"); err != nil || !found || string(value) != credential {
			t.Fatal("credential in shared KV differs from the last successful login")
		}
		for range cap(p.pool) {
			status, err := auth.Status(ctx)
			if err != nil || status.Account != fmt.Sprintf("%s/%d", credential, applies) {
				t.Fatalf("status = %+v, %v, want %s/%d", status, err, credential, applies)
			}
		}
		ref, err := recognizer.Recognize(ctx, nil, "")
		if err != nil || ref.ID != credential {
			t.Fatalf("recognize = %+v, %v, want %s", ref, err, credential)
		}
		live := 0
		r.states.Range(func(any, any) bool { live++; return true })
		if live != cap(p.pool) || len(p.pool) != cap(p.pool) {
			t.Fatalf("live = %d, pool = %d/%d", live, len(p.pool), cap(p.pool))
		}
	}

	busy := make(chan error, 1)
	go func() {
		_, err := auth.Begin(ctx, "hold")
		busy <- err
	}()
	select {
	case <-hold.entered:
	case err := <-busy:
		t.Fatalf("Begin returned before hold: %v", err)
	}
	wait, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
	err = auth.Apply(wait, "expired")
	cancel()
	if !errors.Is(err, context.DeadlineExceeded) {
		close(hold.resume)
		t.Fatalf("Apply while busy = %v", err)
	}

	// 两次并发登录都应恰好更新每个常驻实例一次，最后一次也决定临时实例的凭据。
	results := make(chan error, 2)
	for _, credential := range []string{"first", "second"} {
		go func() { results <- auth.Apply(ctx, credential) }()
	}
	close(hold.resume)
	if err := <-busy; err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := <-results; err != nil {
			t.Fatal(err)
		}
	}
	ref, err := recognizer.Recognize(ctx, nil, "")
	if err != nil || (ref.ID != "first" && ref.ID != "second") {
		t.Fatalf("recognize after login = %+v, %v", ref, err)
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if err := auth.Apply(canceled, "canceled"); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled Apply = %v", err)
	}
	check(ref.ID, 2)

	// 被标记的实例回到队尾，第二次 Apply 在修改本地状态后失败。
	if _, err := auth.Begin(ctx, "reject"); err != nil {
		t.Fatal(err)
	}
	if err := auth.Apply(ctx, "rejected"); !errors.Is(err, provider.ErrAuthRequired) {
		t.Fatalf("Apply rejected = %v", err)
	}
	check(ref.ID, 0)

	wait, cancel = context.WithTimeout(ctx, 100*time.Millisecond)
	err = auth.Apply(wait, "hang")
	cancel()
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Apply hang = %v", err)
	}
	check(ref.ID, 0)
	if _, err := auth.Begin(ctx, "panic"); err == nil {
		t.Fatal("expected panic to fail the call")
	}
	check(ref.ID, 0)
	wait, cancel = context.WithTimeout(ctx, 100*time.Millisecond)
	_, err = auth.Begin(wait, "sleep")
	deadlineErr := wait.Err()
	cancel()
	if err == nil || !errors.Is(deadlineErr, context.DeadlineExceeded) {
		t.Fatalf("sleep was not interrupted by deadline: %v", err)
	}
	check(ref.ID, 0)
	if err := auth.Apply(ctx, "latest"); err != nil {
		t.Fatal(err)
	}
	check("latest", 1)

	p.recycleAt = 0
	check("latest", 1)
	check("latest", 0)
}
