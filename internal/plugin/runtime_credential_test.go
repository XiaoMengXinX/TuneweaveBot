package plugin

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/sirupsen/logrus"
	"gorm.io/gorm/logger"

	"github.com/XiaoMengXinX/TuneweaveBot/internal/provider"
	"github.com/XiaoMengXinX/TuneweaveBot/internal/store"
)

// 在 WASM 调用 host.log 时暂停，让一个常驻实例保持占用。
type holdLog struct {
	once    sync.Once
	entered chan struct{}
	resume  chan struct{}
}

func (l *holdLog) Write(b []byte) (int, error) {
	l.once.Do(func() {
		close(l.entered)
		<-l.resume
	})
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
	hold := &holdLog{entered: make(chan struct{}), resume: make(chan struct{})}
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
	// 覆盖未声明凭据键的ABI v2插件在进程内的广播和回滚。
	p.manifest.CredentialKeys = nil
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

func TestCredentialMigrationAndLogout(t *testing.T) {
	if testing.Short() {
		t.Skip("short mode")
	}
	wasm := filepath.Join(t.TempDir(), "session.wasm")
	buildPlugin(t, "./internal/plugin/testdata/credential.go", wasm)
	db := filepath.Join(t.TempDir(), "sessions.db")
	ctx := t.Context()
	open := func(config string) (*AuthAdapter, *store.Store, func()) {
		t.Helper()
		st, err := store.Open(db, logger.Discard)
		if err != nil {
			t.Fatal(err)
		}

		r, err := NewRuntime(ctx, RuntimeConfig{Instances: 2, ScratchDir: t.TempDir(), MediaDir: t.TempDir()}, st, logrus.New(), nil)
		if err != nil {
			t.Fatal(err)
		}
		p, err := r.loadPlugin(ctx, wasm, Settings{Config: []byte(config)})
		if err != nil {
			t.Fatal(err)
		}
		closeDB := func() { p.Close(ctx); st.Close() }
		return &AuthAdapter{plugin: p}, st, closeDB
	}
	const old = `{"CREDENTIAL":"old","quality":"high"}`
	a, st, closeDB := open(old)
	if _, found, err := st.PluginKVGet("session", "credential"); err != nil || found {
		t.Fatal("trial load imported a credential")
	}
	if err := a.plugin.runtime.importCredentials(ctx, a.plugin); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if status, err := a.Status(ctx); err != nil || status.Account != "old/1" {
			t.Fatal("import did not reach all instances")
		}
	}
	fields := a.plugin.manifest.configFields()
	if len(fields) != 1 || fields[0].Key != "quality" {
		t.Fatal("credential in generated config")
	}
	if v, ok, e := st.PluginKVGet("session", "credential"); e != nil || !ok || string(v) != "old" {
		t.Fatal("missing import")
	}
	if err := a.Apply(ctx, "new"); err != nil {
		t.Fatal(err)
	}
	if err := st.PluginKVSet("session", "credential", []byte("rotated")); err != nil {
		t.Fatal(err)
	}
	ref, err := (&RecognizerAdapter{plugin: a.plugin}).Recognize(ctx, nil, "")
	if err != nil || ref.ID != "rotated" {
		t.Fatal("temporary instance replayed old session")
	}
	closeDB()
	a, st, closeDB = open(`{"credential":123,"CREDENTIAL":"stale"}`)
	if err := a.plugin.runtime.importCredentials(ctx, a.plugin); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if status, err := a.Status(ctx); err != nil || status.Account != "rotated/0" {
			t.Fatal("lost rotation after restart")
		}
	}
	for _, pair := range [][2]string{{"session", "access_token"}, {"session", "cache"}, {"other", "credential"}} {
		if err := st.PluginKVSet(pair[0], pair[1], []byte("fixture")); err != nil {
			t.Fatal(err)
		}
	}
	if err := a.Logout(ctx); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if status, err := a.Status(ctx); err != nil || status.Account != "/0" {
			t.Fatal("instance retained old session")
		}
	}
	if _, ok, err := st.PluginKVGet("session", "access_token"); err != nil || ok {
		t.Fatal("derived credential retained")
	}
	for _, pair := range [][2]string{{"session", "cache"}, {"other", "credential"}} {
		if _, ok, err := st.PluginKVGet(pair[0], pair[1]); err != nil || !ok {
			t.Fatal("unrelated key lost")
		}
	}
	closeDB()
	a, _, closeDB = open(old)
	defer closeDB()
	if err := a.plugin.runtime.importCredentials(ctx, a.plugin); err != nil {
		t.Fatal(err)
	}
	if status, err := a.Status(ctx); err != nil || status.Account != "/0" {
		t.Fatal("old config restored after logout")
	}
	if err := a.Apply(ctx, "new"); err != nil {
		t.Fatal(err)
	}
	if status, err := a.Status(ctx); err != nil || status.Account != "new/1" {
		t.Fatal("new login failed")
	}
}

func TestCredentialImportAfterValidation(t *testing.T) {
	if testing.Short() {
		t.Skip("short mode")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "netease.wasm")
	buildPlugin(t, "./plugins/netease", path)
	st, err := store.Open(filepath.Join(t.TempDir(), "db"), logger.Discard)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := t.Context()
	cfg := Config{
		Dir: dir, Default: "netease",
		Runtime: RuntimeConfig{ScratchDir: t.TempDir(), MediaDir: t.TempDir()},
		Plugins: map[string]Settings{"netease": {Config: []byte(`{"MUSIC_U":"fixture"}`)}},
	}
	// 同名插件让整组加载失败
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	duplicate := filepath.Join(dir, "other.wasm")
	if err := os.WriteFile(duplicate, data, 0o644); err != nil {
		t.Fatal(err)
	}
	if m, err := Load(ctx, cfg, st, logrus.New(), nil); err == nil {
		m.Close(ctx)
		t.Fatal("accepted duplicate plugin name")
	}
	if _, ok, err := st.PluginKVGet("netease", "music_u"); err != nil || ok {
		t.Fatal("failed startup changed stored credentials")
	}
	if err := os.Remove(duplicate); err != nil {
		t.Fatal(err)
	}
	m, err := Load(ctx, cfg, st, logrus.New(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close(ctx)
	if value, ok, err := st.PluginKVGet("netease", "music_u"); err != nil || !ok || string(value) != "fixture" {
		t.Fatal("missing credential after successful startup")
	}
}
