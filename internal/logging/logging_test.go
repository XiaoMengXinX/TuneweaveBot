package logging_test

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sirupsen/logrus"

	"github.com/XiaoMengXinX/TuneweaveBot/internal/logging"
	"github.com/XiaoMengXinX/TuneweaveBot/internal/store"
)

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
