package main

import (
	"fmt"
	"time"

	"github.com/XiaoMengXinX/TuneweaveBot/pluginsdk"
)

type session struct {
	credential string
	applies    int
	reject     bool
}

func init() {
	s := &session{}
	pluginsdk.Register(pluginsdk.Plugin{
		Manifest: pluginsdk.Manifest{Name: "session", DisplayName: "Session", Code: "session",
			CredentialKeys: []string{"credential", "access_token"},
			ConfigSchema:   []pluginsdk.ConfigField{{Key: "credential", Type: "string", Secret: true}, {Key: "quality", Type: "string"}},
		},
		Init: func(c *pluginsdk.Context, credential string) error {
			var cfg struct{ Credential string }
			if err := c.Config(&cfg); err != nil {
				return err
			}
			if cfg.Credential != "" {
				return fmt.Errorf("unexpected config credential")
			}
			s.credential = credential
			return nil
		},
		Auth:       s,
		Recognizer: s,
	})
}

func main() {}

func (s *session) Status(*pluginsdk.Context) (pluginsdk.AuthStatus, error) {
	return pluginsdk.AuthStatus{Account: fmt.Sprintf("%s/%d", s.credential, s.applies)}, nil
}

func (s *session) Begin(c *pluginsdk.Context, mode string) (*pluginsdk.AuthChallenge, error) {
	switch mode {
	case "panic":
		s.credential = "corrupt"
		panic("panic during login")
	case "sleep":
		time.Sleep(time.Hour)
	case "hold":
		c.Log("info", "hold")
	case "reject":
		s.reject = true
	}
	return &pluginsdk.AuthChallenge{}, nil
}

func (s *session) Apply(c *pluginsdk.Context, credential string) error {
	s.credential = credential
	s.applies++
	if err := c.KVSet("credential", []byte(credential)); err != nil {
		return err
	}
	if s.reject {
		return pluginsdk.Fail(pluginsdk.CodeAuthRequired, "rejected")
	}
	if credential == "hang" {
		for {
		}
	}
	return nil
}

func (s *session) Recognize(*pluginsdk.Context, []byte, string) (*pluginsdk.Ref, error) {
	return &pluginsdk.Ref{ID: s.credential}, nil
}
