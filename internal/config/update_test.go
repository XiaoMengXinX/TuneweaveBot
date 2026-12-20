package config

import (
	"os"
	"path/filepath"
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
	want := "[plugins.netease]\nenabled = false # 是否加载该插件\nlevel = \"hires\"\n\n\n[plugins.spotify]\nenabled = false"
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
