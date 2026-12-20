package bot

import (
	"testing"

	"github.com/XiaoMengXinX/TuneweaveBot/internal/config"
	"github.com/XiaoMengXinX/TuneweaveBot/internal/plugin"
)

func TestApplyOptionalAuthDefaults(t *testing.T) {
	cfg := config.Default()
	cfg.Plugins.Config = map[string]map[string]any{
		"guest":    {},
		"required": {},
		"explicit": {"auth_notify": true},
	}
	cfg.Plugins.Settings = map[string]config.PluginSettings{
		"guest":    {},
		"required": {},
		"explicit": {},
	}
	applyOptionalAuthDefaults(cfg, []plugin.PluginConfigSchema{
		{Name: "guest", HasAuth: true},
		{Name: "required", HasAuth: true, AuthRequired: true},
		{Name: "explicit", HasAuth: true},
	})

	if !cfg.Plugins.Settings["guest"].MuteAuthNotify {
		t.Fatal("可匿名插件应默认静默登录提醒")
	}
	if cfg.Plugins.Settings["required"].MuteAuthNotify {
		t.Fatal("必须登录的插件不应改变提醒默认值")
	}
	if cfg.Plugins.Settings["explicit"].MuteAuthNotify {
		t.Fatal("显式 auth_notify=true 应优先于默认值")
	}
}
