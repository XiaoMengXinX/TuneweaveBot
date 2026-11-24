package main

import (
	"github.com/XiaoMengXinX/TuneweaveBot/pluginsdk"
)

// authenticator 实现 pluginsdk.Authenticator，支持扫码与提交 MUSIC_U 两种登录。
type authenticator struct{}

func (authenticator) Status(*pluginsdk.Context) (pluginsdk.AuthStatus, error) {
	if !client.hasMUSICU() {
		return pluginsdk.AuthStatus{}, nil
	}
	valid, err := client.LoginStatusValid()
	return pluginsdk.AuthStatus{Authenticated: valid}, err
}

func (authenticator) Begin(_ *pluginsdk.Context, mode string) (*pluginsdk.AuthChallenge, error) {
	if mode == "token" {
		return &pluginsdk.AuthChallenge{
			Type:    pluginsdk.AuthToken,
			Content: "请回复本条消息，发送你的 MUSIC_U cookie",
			Key:     "music_u",
		}, nil
	}
	key, err := client.CreateQRLoginKey()
	if err != nil {
		return nil, err
	}
	return &pluginsdk.AuthChallenge{
		Type:      pluginsdk.AuthQR,
		Content:   qrLoginContent(key),
		Key:       key,
		ExpiresIn: 180,
	}, nil
}

// Submit 校验用户提交的 MUSIC_U，成功则返回凭据供宿主持久化。
func (authenticator) Submit(_ *pluginsdk.Context, _, token string) (*pluginsdk.AuthState, error) {
	// 校验要用待提交的 token 发请求；没有通过时换回原凭据，这个实例才不会掉登录
	prev := client.swapMUSICU(token)
	valid, err := client.LoginStatusValid()
	if err != nil {
		client.SetMUSICU(prev)
		return nil, err
	}
	if !valid {
		client.SetMUSICU(prev)
		return &pluginsdk.AuthState{State: pluginsdk.AuthExpired}, nil
	}
	return &pluginsdk.AuthState{
		State:      pluginsdk.AuthSuccess,
		Credential: token,
		Persist:    &pluginsdk.Persist{Section: "netease", Key: "music_u"},
	}, nil
}

func (authenticator) Poll(_ *pluginsdk.Context, key string) (*pluginsdk.AuthState, error) {
	status, nickname, musicU, err := client.CheckQRLogin(key)
	if err != nil {
		return nil, err
	}
	switch status {
	case qrExpired:
		return &pluginsdk.AuthState{State: pluginsdk.AuthExpired}, nil
	case qrWaiting:
		return &pluginsdk.AuthState{State: pluginsdk.AuthWaiting}, nil
	case qrScanned:
		return &pluginsdk.AuthState{State: pluginsdk.AuthScanned, Nickname: nickname}, nil
	case qrSuccess:
		client.SetMUSICU(musicU)
		return &pluginsdk.AuthState{
			State:      pluginsdk.AuthSuccess,
			Credential: musicU,
			Nickname:   nickname,
			Persist:    &pluginsdk.Persist{Section: "netease", Key: "music_u"},
		}, nil
	}
	return &pluginsdk.AuthState{State: pluginsdk.AuthWaiting}, nil
}

func (authenticator) Apply(c *pluginsdk.Context, credential string) error {
	client.SetMUSICU(credential)
	if credential == "" {
		return nil
	}
	if err := c.KVSet("music_u", []byte(credential)); err != nil {
		c.Log(pluginsdk.LevelWarn, "保存 MUSIC_U 失败: "+err.Error())
	}
	return nil
}
