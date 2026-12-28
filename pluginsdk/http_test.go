package pluginsdk

import (
	"context"
	"errors"
	"io"
	"syscall"
	"testing"
)

func TestLegacyLogProtection(t *testing.T) {
	legacy := &Context{legacyLogs: true}
	for _, msg := range []string{"GET https://cdn.example/path?sig=private failed", "Cookie: private", "__Secure-3PAPISID=private", "vkey=private", "token=private", "LOGIN_INFO=private"} {
		if legacy.logMessage(msg) == msg {
			t.Fatal(msg)
		}
	}
	if got := legacy.logMessage("歌曲 123 读取失败：unexpected EOF"); got != "歌曲 123 读取失败：unexpected EOF" {
		t.Fatal(got)
	}
}

func TestHostLogCause(t *testing.T) {
	const detail = "read tcp 192.0.2.1:443: connection reset by peer"
	if cause := (&Error{Message: detail, LogSafe: true}).LogCause(); cause == nil || cause.Error() != detail {
		t.Fatalf("lost HTTP detail: %v", cause)
	}
	for _, msg := range []string{"connection reset by peer", "Connection reset by peer", "no such host", "x509: certificate hostname mismatch", "HTTP 206 响应的 Content-Range 或 Content-Length 与请求不符"} {
		if cause := (&Error{Message: msg}).LogCause(); cause == nil || cause.Error() != msg {
			t.Fatalf("lost %q", msg)
		}
	}
	for _, msg := range []string{"SID=secret", "no such host: secret", "https://example.com/?sig=secret"} {
		if cause := (&Error{Message: msg}).LogCause(); cause != nil {
			t.Fatal("unexpected raw text")
		}
	}
}

func TestStreamReadError(t *testing.T) {
	for code, want := range map[int32]error{
		-2: context.DeadlineExceeded,
		-3: context.Canceled,
		-4: io.ErrUnexpectedEOF,
		-5: syscall.ECONNRESET,
	} {
		if !errors.Is(streamReadError(code), want) {
			t.Errorf("host.read %d: want %v", code, want)
		}
	}
	if err := streamReadError(-1); err.Error() != "pluginsdk: reading response body from host failed" {
		t.Fatalf("legacy host: %v", err)
	}
}
