package bot

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/sirupsen/logrus"

	"github.com/XiaoMengXinX/TuneweaveBot/internal/logging"
	"github.com/XiaoMengXinX/TuneweaveBot/internal/provider"
	"github.com/XiaoMengXinX/TuneweaveBot/internal/render"
)

func TestExpectedErrorHook(t *testing.T) {
	for _, tt := range []struct {
		msg  string
		want string
	}{
		{msg: "bad request, Bad Request: not enough rights to send text messages to the chat", want: "level=warning"},
		{msg: "bad request, Bad Request: TOPIC_CLOSED", want: "level=warning"},
		{msg: "bad request, Bad Request: message to edit not found", want: "level=warning"},
		{msg: "bad request, Bad Request: message to delete not found", want: "level=warning"},
		{msg: "too many requests, Too Many Requests: retry after 8: retry_after 8", want: "level=warning"},
		{msg: "bad request, Bad Request: can't parse entities", want: "level=error"},
		{msg: render.UploadTooLarge, want: "level=info"},
	} {
		var buf bytes.Buffer
		log := logrus.New()
		log.SetOutput(&buf)
		log.AddHook(ExpectedErrorHook{})
		log.Errorln(tt.msg)
		if !strings.Contains(buf.String(), tt.want) {
			t.Errorf("%q logged as %q, want %s", tt.msg, buf.String(), tt.want)
		}
	}
}

func TestNoAudioLog(t *testing.T) {
	var buf bytes.Buffer
	a := &App{log: logrus.New()}
	a.log.SetOutput(&buf)
	a.logMusicError(t.Context(), &musicFailure{provider: "netease", cause: &provider.NoAudioError{Reason: "无版权或已下架"}})
	for _, part := range []string{"level=info", "plugin=netease", "无可用音源：无版权或已下架"} {
		if !strings.Contains(buf.String(), part) {
			t.Fatalf("missing %q: %s", part, &buf)
		}
	}
}

func TestRequestLogLevels(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	dir := t.TempDir()
	log, closeLog := logging.Setup("debug", dir, ExpectedErrorHook{})
	var terminal bytes.Buffer
	log.SetOutput(&terminal)
	a := &App{log: log, workCtx: t.Context()}
	ctx := logging.WithRequest(t.Context(), "webapp")
	log.WithContext(ctx).Info("开始")
	a.goInflight(ctx, func(bg context.Context) {
		log.WithContext(bg).WithField("plugin", "kuwo").Error("TOPIC_CLOSED")
	})
	a.inflight.Wait()
	closeLog()
	if !strings.Contains(terminal.String(), " | WRN | kuwo         | TOPIC_CLOSED") {
		t.Fatalf("terminal: %q", terminal.String())
	}
	days, err := logDays(dir)
	if err != nil {
		t.Fatal(err)
	}
	var entries []logEntry
	for _, day := range days {
		dayLogs, err := readLogs(dir, day, "")
		if err != nil {
			t.Fatal(err)
		}
		entries = append(entries, dayLogs...)
	}
	if len(entries) != 2 || entries[0].Level != "WARNING" || entries[1].Level != "INFO" {
		t.Fatalf("entries: %+v", entries)
	}
	id := entries[0].RequestID
	if id == "" || id != entries[1].RequestID || entries[0].Module != "kuwo" || entries[1].Module != "webapp" ||
		entries[0].Message != "TOPIC_CLOSED" || strings.Contains(terminal.String(), id) {
		t.Fatalf("entries: %+v, terminal: %q", entries, terminal.String())
	}
}
