package logging_test

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/sirupsen/logrus"

	"github.com/XiaoMengXinX/TuneweaveBot/internal/logging"
	"github.com/XiaoMengXinX/TuneweaveBot/internal/store"
)

func TestSQLLogCancellation(t *testing.T) {
	var buf bytes.Buffer
	l := logrus.New()
	l.SetOutput(&buf)
	logger := logging.GormLogger(l, "info")
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	for _, tc := range []struct {
		ctx     context.Context
		err     error
		wantLog bool
	}{
		{canceled, context.Canceled, false},
		{t.Context(), context.Canceled, true},
		{canceled, errors.New("database is locked"), true},
		{t.Context(), context.DeadlineExceeded, true},
	} {
		buf.Reset()
		logger.Trace(tc.ctx, time.Now(), func() (string, int64) { return "SELECT 1", 0 }, tc.err)
		if strings.Contains(buf.String(), tc.err.Error()) != tc.wantLog {
			t.Errorf("ctx=%v, err=%v, log=%q", tc.ctx.Err(), tc.err, buf.String())
		}
	}
}

func TestSQLLogOmitsCredentials(t *testing.T) {
	var buf bytes.Buffer
	l := logrus.New()
	l.SetOutput(&buf)
	st, err := store.Open(filepath.Join(t.TempDir(), "test.db"), logging.GormLogger(l, "debug"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	buf.Reset()
	if err := st.PluginKVSet("music", "cookie", []byte("private-cookie")); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(buf.String(), "plugin_kv") || strings.Contains(buf.String(), "private-cookie") {
		t.Fatal("expected parameterized SQL for plugin credentials")
	}
	buf.Reset()
	st.CachedSongs(t.Context(), []store.SongKey{{Provider: "music", TrackID: "test-track-id"}})
	if !strings.Contains(buf.String(), "VALUES (?,?)") || strings.Contains(buf.String(), "test-track-id") {
		t.Fatal("expected parameterized SQL for search results")
	}
}

func TestReloadClosesFileOutput(t *testing.T) {
	dir := t.TempDir()
	old, closeOld := logging.Setup("info", dir)
	old.Info("before reload")
	closeOld()
	old.Info("late message")

	current, closeCurrent := logging.Setup("info", dir)
	current.Info("after reload")
	closeCurrent()
	matches, err := filepath.Glob(filepath.Join(dir, "*.log"))
	if err != nil || len(matches) == 0 {
		t.Fatalf("日志文件 = %v, %v", matches, err)
	}
	var logs string
	for _, path := range matches {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		logs += string(data)
	}
	if !strings.Contains(logs, "before reload") || !strings.Contains(logs, "after reload") || strings.Contains(logs, "late message") {
		t.Fatalf("日志内容 = %q", logs)
	}
}

func TestRequestOutputs(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("NO_COLOR", "1")
	l, closeLog := logging.Setup("info", dir)
	var terminal bytes.Buffer
	l.SetOutput(&terminal)
	ts := time.Date(2026, 12, 28, 1, 2, 3, 456000000, time.Local)
	ctx, cancel := context.WithCancel(logging.WithRequest(t.Context(), "webapp"))
	l.WithTime(ts).WithContext(ctx).Info("开始")
	bg := logging.InheritRequest(t.Context(), ctx)
	cancel()
	if bg.Err() != nil {
		t.Fatal("request cancellation interrupted background task")
	}
	l.WithTime(ts).WithContext(bg).WithField("plugin", "kuwo").WithError(errors.New("timeout")).Warn("读取失败")
	l.WithTime(ts).Info("重载")
	closeLog()
	want := "2026-12-28 01:02:03.456 | INF | webapp       | 开始\n" +
		"2026-12-28 01:02:03.456 | WRN | kuwo         | 读取失败：timeout\n" +
		"2026-12-28 01:02:03.456 | INF | core         | 重载\n"
	if terminal.String() != want {
		t.Errorf("terminal: %q", terminal.String())
	}
	data, err := os.ReadFile(filepath.Join(dir, "2026-12-28.log"))
	if err != nil {
		t.Fatal(err)
	}
	ids := regexp.MustCompile(`(?m)^2026-12-28 01:02:03\.456 \| (?:INF|WRN) \| ([a-f0-9]{6}|------) \| .+ \(logging_test\.go:\d+\)$`).FindAllStringSubmatch(string(data), -1)
	if len(ids) != 3 || ids[0][1] == "------" || ids[0][1] != ids[1][1] || ids[2][1] != "------" || !bytes.Contains(data, []byte("kuwo         | 读取失败：timeout")) || bytes.Contains(data, []byte("\x1b")) {
		t.Errorf("file: %q", data)
	}
}

func TestColorOutput(t *testing.T) {
	var buf bytes.Buffer
	l := logrus.New()
	l.SetFormatter(logging.Formatter{Color: true})
	l.SetOutput(&buf)
	l.WithContext(logging.WithRequest(t.Context(), "telegram")).WithField("plugin", "youtubemusic").Info("消息")
	if !strings.Contains(buf.String(), "\x1b[92mINF") || !strings.HasSuffix(buf.String(), "youtubemusic\x1b[90m | \x1b[0m消息\n") {
		t.Fatalf("terminal: %q", buf.String())
	}
}

func TestSongSQLRequestID(t *testing.T) {
	var buf bytes.Buffer
	l := logrus.New()
	l.SetFormatter(logging.Formatter{File: true})
	l.SetOutput(&buf)
	st, err := store.Open(filepath.Join(t.TempDir(), "test.db"), logging.GormLogger(l, "debug"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	buf.Reset()
	ctx := logging.WithRequest(t.Context(), "telegram")
	l.WithContext(ctx).Info("lookup")
	songs := st.WithContext(ctx)
	song := store.SongInfo{Provider: "demo", TrackID: "123"}
	if err := songs.Save(&song); err != nil {
		t.Fatal(err)
	}
	if _, ok := songs.GetByRef("demo", "123"); !ok {
		t.Fatal("missing song")
	}
	if err := songs.RecordRequest(1, 2, song.ID, "message"); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
	if len(lines) < 4 {
		t.Fatalf("missing SQL log: %s", &buf)
	}
	id := strings.Split(lines[0], " | ")[2]
	for _, line := range lines[1:] {
		if id == "------" || !strings.Contains(line, " | "+id+" | sql ") {
			t.Fatalf("missing request id: %s", line)
		}
	}
}
