package config

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pelletier/go-toml/v2"

	"github.com/XiaoMengXinX/TuneweaveBot/internal/plugin"
)

func TestGenerateTemplate(t *testing.T) {
	schemas := []plugin.PluginConfigSchema{{
		Name:        "demo",
		DisplayName: "示例",
		HasAuth:     true,
		Fields: []plugin.ConfigField{
			{Key: "token", Type: "string", Default: "", Secret: true, Comment: "访问凭据"},
			{Key: "region", Type: "string", Default: "cn", Comment: "区域"},
			{Key: "retries", Type: "int", Default: float64(3)},
			{Key: "verbose", Type: "bool", Default: true},
		},
	}}

	out := GenerateTemplate(schemas)
	bot, rest, _ := strings.Cut(string(out), "[webapp]")
	if !strings.Contains(bot, "update_cron = ") || strings.Contains(rest, "update_cron = ") {
		t.Fatal("更新计划应只出现在 [bot] 段")
	}

	if !strings.Contains(string(out), "[plugins.demo]") {
		t.Fatal("模板缺少 [plugins.demo] 段")
	}
	if !strings.Contains(string(out), "token = \"\"") {
		t.Error("secret 字段应写空值")
	}
	if !strings.Contains(string(out), "retries = 3") {
		t.Error("int 默认值应渲染为整数")
	}
	if !strings.Contains(string(out), "verbose = true") {
		t.Error("bool 默认值应渲染为 true")
	}

	// 生成的宿主段必须能通过严格模式解析（插件段已被剥离）
	stripped, sections, err := extractPluginSections(out)
	if err != nil {
		t.Fatalf("剥离插件段失败: %v", err)
	}
	cfg := Default()
	dec := toml.NewDecoder(bytes.NewReader(stripped))
	dec.DisallowUnknownFields()
	if err := dec.Decode(cfg); err != nil {
		t.Fatalf("宿主段严格解析失败: %v", err)
	}
	if sections["demo"]["auth_check"] != true || sections["demo"]["auth_notify"] != true {
		t.Error("登录检测和提醒默认开启")
	}
}

func TestGenerateTemplateAuthNotify(t *testing.T) {
	out := GenerateTemplate([]plugin.PluginConfigSchema{
		{Name: "quiet", HasAuth: true, AuthNotify: new(false)},
		{Name: "alerts", HasAuth: true, AuthNotify: new(true)},
		{Name: "plain", AuthNotify: new(true)},
	})
	_, sections, err := extractPluginSections(out)
	if err != nil {
		t.Fatal(err)
	}
	if sections["quiet"]["auth_check"] != true || sections["quiet"]["auth_notify"] != false || sections["alerts"]["auth_notify"] != true {
		t.Error("模板应按插件声明设置提醒并保留登录检测")
	}
	if _, ok := sections["plain"]["auth_notify"]; ok {
		t.Error("未提供登录能力的插件不生成提醒配置")
	}
}

func TestGenerateTemplateFullLoad(t *testing.T) {
	out := GenerateTemplate(nil)
	// 补全必填项后应能完整加载
	filled := strings.Replace(string(out), `token = ""`, `token = "123:abc"`, 1)
	filled = strings.Replace(filled, `default = ""`, `default = "x"`, 1)

	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte(filled), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(path); err != nil {
		t.Fatalf("补全后加载失败: %v", err)
	}
}

func TestDottedPluginSection(t *testing.T) {
	const section = "demo.v2"
	schema := plugin.PluginConfigSchema{Name: section, HasAuth: true, AuthNotify: new(false), Fields: []plugin.ConfigField{{Key: "token", Type: "string", Default: ""}}}
	for _, src := range []string{"template", "complete", "toggle"} {
		t.Run(src, func(t *testing.T) {
			file := filepath.Join(t.TempDir(), "config.toml")
			var data []byte
			if src == "template" {
				data = GenerateTemplate([]plugin.PluginConfigSchema{schema})
			}
			if err := os.WriteFile(file, data, 0600); err != nil {
				t.Fatal(err)
			}
			if src == "complete" {
				if err := CompleteConfig(file, []plugin.PluginConfigSchema{schema}); err != nil {
					t.Fatal(err)
				}
			}
			if err := SetPluginBool(file, section, "auth_notify", true); err != nil {
				t.Fatal(err)
			}
			raw, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			var got struct {
				Plugins map[string]any `toml:"plugins"`
			}
			if err := toml.Unmarshal(raw, &got); err != nil {
				t.Fatal(err)
			}
			values, _ := got.Plugins[section].(map[string]any)
			if got.Plugins["demo"] != nil || values["auth_notify"] != true {
				t.Fatal("plugin name was split")
			}
		})
	}
}
