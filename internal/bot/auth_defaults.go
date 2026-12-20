package bot

import (
	"github.com/XiaoMengXinX/TuneweaveBot/internal/config"
	"github.com/XiaoMengXinX/TuneweaveBot/internal/plugin"
)

// applyOptionalAuthDefaults keeps anonymous-capable plugins quiet unless the
// configuration explicitly enables login notifications.
func applyOptionalAuthDefaults(cfg *config.Config, schemas []plugin.PluginConfigSchema) {
	for _, schema := range schemas {
		if !schema.HasAuth || schema.AuthRequired {
			continue
		}
		if _, configured := cfg.Plugins.Config[schema.Name]["auth_notify"]; configured {
			continue
		}
		settings := cfg.Plugins.Settings[schema.Name]
		settings.MuteAuthNotify = true
		cfg.Plugins.Settings[schema.Name] = settings
	}
}
