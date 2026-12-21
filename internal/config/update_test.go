package config

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestUpdateCacheChat(t *testing.T) {
	for _, tt := range []struct {
		name     string
		original string
		chatID   int64
		want     string
	}{
		{
			name:     "insert",
			original: "[bot] # bot 注释\ntoken = \"x\"\n\n[netease]\nmusic_u = \"\"\n",
			chatID:   -100123,
			want:     "[bot] # bot 注释\ncache_chat = -100123\ntoken = \"x\"\n\n[netease]\nmusic_u = \"\"\n",
		},
		{
			name:     "replace",
			original: "[bot]\ntoken = \"x\"\ncache_chat = -100123 # 缓存群\n",
			chatID:   0,
			want:     "[bot]\ntoken = \"x\"\ncache_chat = 0 # 缓存群\n",
		},
		{
			name:     "other section",
			original: "[log]\ncache_chat = 1\n[bot]\ntoken = \"x\"\n",
			chatID:   42,
			want:     "[log]\ncache_chat = 1\n[bot]\ncache_chat = 42\ntoken = \"x\"\n",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "config.toml")
			if err := os.WriteFile(path, []byte(tt.original), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := UpdateCacheChat(path, tt.chatID); err != nil {
				t.Fatal(err)
			}
			after, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if string(after) != tt.want {
				t.Errorf("回写结果不符合预期:\n%s", after)
			}
		})
	}
}

func TestUpdateCacheChatLoad(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte("[bot]\ntoken = \"x\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := UpdateCacheChat(path, -100123); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Bot.CacheChat != -100123 {
		t.Errorf("cache_chat = %d", cfg.Bot.CacheChat)
	}
}

func TestUpdateCacheChatMissingSection(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte("[netease]\nmusic_u = \"\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := UpdateCacheChat(path, 1); err == nil {
		t.Error("缺少 [bot] 应报错")
	}
}

func TestSetPluginEnabled(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte("[plugins.netease]\nenabled = true # 是否加载该插件\nlevel = \"hires\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := SetPluginBool(path, "netease", "enabled", false); err != nil {
		t.Fatal(err)
	}
	if err := SetPluginBool(path, "spotify", "enabled", false); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	want := "[plugins.netease]\nenabled = false # 是否加载该插件\nlevel = \"hires\"\n\n[plugins.spotify]\nenabled = false\n"
	if string(got) != want {
		t.Errorf("config = %q, want %q", got, want)
	}
}

func TestQuotedPluginSetting(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	for _, input := range []string{"[plugins.\"demo\"]\n'auth_check' = true # keep\n", "plugins.demo.auth_check = true # keep\n"} {
		if err := os.WriteFile(path, []byte(input), 0600); err != nil {
			t.Fatal(err)
		}
		if err := SetPluginBool(path, "demo", "auth_check", false); err != nil {
			t.Fatal(err)
		}
		got, err := os.ReadFile(path)
		if err != nil || string(got) != strings.Replace(input, "true", "false", 1) {
			t.Fatalf("%s %v", got, err)
		}
	}
	const invalid = "[plugins.demo]\nenabled = true\nenabled = true\n"
	if err := os.WriteFile(path, []byte(invalid), 0600); err != nil {
		t.Fatal(err)
	}
	if err := SetPluginBool(path, "demo", "enabled", false); err == nil {
		t.Fatal("overwrote invalid config")
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != invalid {
		t.Fatal("original config changed")
	}
}

func TestSetDefaultPlugin(t *testing.T) {
	for _, tt := range []struct {
		name, original, value, want string
	}{
		{"replace", "[bot]\ntoken = \"x\"\n[plugins]\ndir = \"./plugins\"\ndefault = 'netease' # 默认音源\n\n[plugins.netease]\nenabled = true\n", "",
			"[bot]\ntoken = \"x\"\n[plugins]\ndir = \"./plugins\"\ndefault = \"\" # 默认音源\n\n[plugins.netease]\nenabled = true\n"},
		{"insert", "[bot]\ntoken = \"x\"\n[plugins] # 插件\ndir = \"./plugins\"\n", "qqmusic",
			"[bot]\ntoken = \"x\"\n[plugins] # 插件\ndefault = \"qqmusic\"\ndir = \"./plugins\"\n"},
		{"new table", "[bot]\ntoken = \"x\"\n\n[plugins.netease]\ndefault = \"keep\"\n", "netease",
			"[bot]\ntoken = \"x\"\n\n[plugins.netease]\ndefault = \"keep\"\n\n[plugins]\ndefault = \"netease\"\n"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "config.toml")
			if err := os.WriteFile(path, []byte(tt.original), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := SetDefaultPlugin(path, tt.value); err != nil {
				t.Fatal(err)
			}
			got, err := os.ReadFile(path)
			if err != nil || string(got) != tt.want {
				t.Fatalf("config = %q, %v", got, err)
			}
			cfg, err := Load(path)
			if err != nil {
				t.Fatal(err)
			}
			if cfg.Plugins.Default != tt.value {
				t.Fatalf("default = %q", cfg.Plugins.Default)
			}
		})
	}
}

func TestSetDefaultPluginEnvOverride(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	const original = "[plugins]\ndefault = \"netease\"\n"
	if err := os.WriteFile(path, []byte(original), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TUNEWEAVE_PLUGINS_DEFAULT", "qqmusic")
	if err := SetDefaultPlugin(path, ""); err == nil || !strings.Contains(err.Error(), "TUNEWEAVE_PLUGINS_DEFAULT") {
		t.Fatalf("环境变量覆盖时应拒绝写入: %v", err)
	}
	if got, _ := os.ReadFile(path); string(got) != original {
		t.Fatalf("config = %q", got)
	}
}

func TestMigrateUpdateCron(t *testing.T) {
	const bot = "[bot]\ntoken = 'x'\n"
	const plugin = "[plugins.demo]\nupdate_cron = 'plugin value'\n"
	for _, tt := range []struct {
		name, input, want, schedule string
	}{
		{"default", bot, bot, "0 4 * * *"},
		{"custom", bot + "[plugins]\n'update_cron' = '15 2 * * *' # nightly\ndir = 'dir'\n",
			"[bot]\nupdate_cron = '15 2 * * *' # nightly\ntoken = 'x'\n[plugins]\ndir = 'dir'\n", "15 2 * * *"},
		{"disabled", "[plugins]\nupdate_cron = ''\n" + bot,
			"[plugins]\n[bot]\nupdate_cron = ''\ntoken = 'x'\n", ""},
		{"bot wins", bot + "update_cron = ''\n[plugins]\nupdate_cron = '@daily'\n",
			bot + "update_cron = ''\n[plugins]\n", ""},
		{"dotted", "bot.token = 'x'\nplugins.update_cron = '@hourly'\n",
			"bot.update_cron = '@hourly'\nbot.token = 'x'\n", "@hourly"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			path := writeTemp(t, tt.input+plugin)
			for i := range 2 {
				cfg, err := Load(path)
				if err != nil {
					t.Fatal(err)
				}
				if cfg.Bot.UpdateCron != tt.schedule || cfg.Plugins.Config["demo"]["update_cron"] != "plugin value" {
					t.Fatalf("load %d: unexpected schedule %q or plugin config", i, cfg.Bot.UpdateCron)
				}
				if got, err := os.ReadFile(path); err != nil || string(got) != tt.want+plugin {
					t.Fatalf("migration %d: %q, %v", i, got, err)
				}
			}
		})
	}
}

func TestUpdateCronEnv(t *testing.T) {
	path := writeTemp(t, "[bot]\ntoken = 'x'\n[plugins]\nupdate_cron = '@weekly'")
	t.Setenv("TUNEWEAVE_BOT_UPDATE_CRON", "")
	cfg, err := Load(path)
	if err != nil || cfg.Bot.UpdateCron != "" {
		t.Fatalf("env: %v", err)
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != "[bot]\nupdate_cron = '@weekly'\ntoken = 'x'\n[plugins]\n" {
		t.Fatalf("unexpected file: %q, %v", got, err)
	}
}

func TestInvalidUpdateCron(t *testing.T) {
	for _, section := range []string{"", "[plugins]\n", "[plugins]\nupdate_cron = '@daily'\n"} {
		input := "[bot]\ntoken = 'x'\n" + section + "update_cron = 'bad'"
		path := writeTemp(t, input)
		if _, err := Load(path); err == nil || !strings.Contains(err.Error(), "update_cron") {
			t.Fatalf("invalid cron: %v", err)
		}
		if got, err := os.ReadFile(path); err != nil || string(got) != input {
			t.Fatal("invalid file changed")
		}
	}
}

func TestUpdateCronReadOnly(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("requires Unix directory permissions")
	}
	const input = "[bot]\ntoken = 'x'\n[plugins]\nupdate_cron = '@weekly'\n"
	path := writeTemp(t, input)
	dir := filepath.Dir(path)
	if err := os.Chmod(dir, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })
	cfg, err := Load(path)
	if err != nil || cfg.Bot.UpdateCron != "@weekly" {
		t.Fatalf("read-only load: %v", err)
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != input {
		t.Fatal("read-only file changed")
	}
}

func TestInlineUpdateCron(t *testing.T) {
	for _, tt := range []struct{ input, schedule string }{
		{"bot = { token = 'x' }\n[plugins]\nupdate_cron = '@weekly' # schedule\n", "@weekly"},
		{"plugins = { update_cron = '@daily', dir = 'demo' }\n[bot]\ntoken = 'x'\n", "@daily"},
		{"plugins = { dir = 'demo', update_cron = '' }\nbot = { token = 'x' }\n", ""},
		{"bot = { token = 'x', update_cron = '' }\nplugins = { update_cron = '@daily' }\n", ""},
	} {
		path := writeTemp(t, tt.input)
		cfg, err := Load(path)
		if err != nil || cfg.Bot.UpdateCron != tt.schedule || cfg.Bot.Token != "x" {
			t.Fatalf("%s: %v", tt.input, err)
		}
		got := readFile(t, path)
		if strings.Contains(tt.input, "# schedule") && !strings.Contains(got, "# schedule") {
			t.Fatal("丢失计划注释")
		}
		if strings.Count(got, "update_cron") != 1 || strings.Contains(tt.input, "dir = 'demo'") && cfg.Plugins.Dir != "demo" {
			t.Fatalf("unexpected migration: %s", got)
		}
	}
}

func TestUpdateCronWithoutBotSection(t *testing.T) {
	t.Setenv("TUNEWEAVE_BOT_TOKEN", "example")
	t.Setenv("TUNEWEAVE_PLUGINS_UPDATE_CRON", "@daily")
	path := writeTemp(t, "[plugins]\nupdate_cron = '@weekly'\n")
	cfg, err := Load(path)
	if err != nil || cfg.Bot.UpdateCron != "@weekly" {
		t.Fatalf("load: %v", err)
	}
	if got := readFile(t, path); !strings.Contains(got, "[bot]\nupdate_cron = '@weekly'") || strings.Contains(got, "example") {
		t.Fatalf("unexpected file: %q", got)
	}
}

func TestUpdateCronSymlink(t *testing.T) {
	path := writeTemp(t, "[bot]\r\ntoken = 'x'\r\n[plugins]\r\nupdate_cron = '@daily' # keep\r\n")
	link := filepath.Join(t.TempDir(), "bot.toml")
	if err := os.Symlink(path, link); err != nil {
		t.Skip(err)
	}
	if _, err := Load(link); err != nil {
		t.Fatal(err)
	}
	if target, err := os.Readlink(link); err != nil || target != path {
		t.Fatalf("symlink changed: %s, %v", target, err)
	}
	if got := readFile(t, path); got != "[bot]\r\nupdate_cron = '@daily' # keep\r\ntoken = 'x'\r\n[plugins]\r\n" {
		t.Fatalf("unexpected file: %q", got)
	}
}
