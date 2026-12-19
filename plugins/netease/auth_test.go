package main

import (
	"errors"
	"net/http"
	"testing"

	"github.com/XiaoMengXinX/TuneweaveBot/pluginsdk"
)

func TestLoginStatus(t *testing.T) {
	for _, tc := range []struct {
		body     string
		loggedIn bool
		errCode  string
	}{
		{`{"code":200,"profile":{"userId":42}}`, true, ""},
		{`{"code":200,"profile":null}`, false, ""},
		{`{"code":301}`, false, ""},
		{`{"code":405}`, false, pluginsdk.CodeRateLimited},
		{`{"code":500}`, false, pluginsdk.CodeInternal},
		{`{}`, false, pluginsdk.CodeInternal},
	} {
		setTestClient(t, func(*http.Request) (*http.Response, error) {
			return jsonResponse(tc.body), nil
		})
		client.SetMUSICU("test")
		status, err := (authenticator{}).Status(nil)
		var code string
		if err != nil {
			pe, ok := errors.AsType[*pluginsdk.Error](err)
			if !ok {
				t.Fatalf("unexpected error: %v", err)
			}
			code = pe.Code
		}
		if status.Authenticated != tc.loggedIn || code != tc.errCode {
			t.Errorf("status for %s = %+v, %v", tc.body, status, err)
		}
	}
}
