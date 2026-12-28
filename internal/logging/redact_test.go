package logging_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/sirupsen/logrus"

	"github.com/XiaoMengXinX/TuneweaveBot/internal/logging"
)

func TestDiagnosticFields(t *testing.T) {
	for _, key := range []string{"__Secure-3PAPISID", "__Secure-1PSIDRTS", "SAPISID3P", "LOGIN_INFO", "musickey", "vkey"} {
		for _, field := range []string{key + "=private", "/audio?" + key + "=private&size=42", `{\"` + key + `\":\"private\"}`} {
			if got := logging.Field(field); strings.Contains(got, "private") {
				t.Fatalf("leaked %s: %s", key, got)
			}
		}
	}
	for in, want := range map[string]string{
		"//user:private@cdn.example/private?sig=private": "//cdn.example",
		"Token=Bearer private":                           "Token=Bearer ***",
		"歌:123.4/+?":                                     "歌:123.4/+?",
		"bad\r\nERR\x1b":                                 `bad\r\nERR\x1b`,
		"Cookie: a=private; b=private":                   "Cookie: ***",
		"set-cookie: a=private; Path=/":                  "set-cookie: ***",
		"Authorization: Bearer private":                  "Authorization: ***",
		"GET https://u:private@cdn.example:8443/private?sig=private#private failed": "GET https://cdn.example:8443 failed",
		"https://cdn.example/%zz?key=private":                                       "https://cdn.example",
		"sid=private":                                                               "sid=***",
		"access_token=private&code=E_9":                                             "access_token=***&code=E_9",
		"Bearer private expired":                                                    "Bearer *** expired",
		"token=private，耗时 3s":                                                       "token=***，耗时 3s",
		"github_pat_private":                                                        "***",
		"123456:abcdefghijklmnopqrstuvwxyz":                                         "***",
		`{"accessToken":"private value","code":407}`:                                `{"accessToken":***,"code":407}`,
	} {
		if got := logging.Field(logging.Field(in)); got != want {
			t.Errorf("%q: got %q, want %q", in, got, want)
		}
	}
	if got := logging.Field(strings.Repeat("长", 800)); got != strings.Repeat("长", 512)+"…" {
		t.Fatal("unexpected field length")
	}
}

func TestRedactOutputs(t *testing.T) {
	e := logrus.NewEntry(logrus.New()).WithError(errors.New("read tcp: connection reset by peer token=private"))
	e.Message = "歌曲 a.b/1 收到 E_407 https://cdn.example/private?key=private\nCookie: a=private; b=private"
	for _, file := range []bool{false, true} {
		line, err := (logging.Formatter{File: file}).Format(e)
		got := string(line)
		if err != nil || strings.Contains(got, "private") || strings.Count(got, "\n") != 1 || !strings.Contains(got, "a.b/1 收到 E_407 https://cdn.example") || !strings.Contains(got, "connection reset by peer") {
			t.Fatalf("file=%t: %q, %v", file, got, err)
		}
	}
}
