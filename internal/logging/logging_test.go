package logging_test

import (
	"bytes"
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
