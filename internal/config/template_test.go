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
		Name:         "demo",
		DisplayName:  "示例",
		HasAuth:      true,
		AuthRequired: true,
		Fields: []plugin.ConfigField{
			{Key: "token", Type: "string", Default: "", Secret: true, Comment: "访问凭据"},
			{Key: "region", Type: "string", Default: "cn", Comment: "区域"},
			{Key: "retries", Type: "int", Default: float64(3)},
			{Key: "verbose", Type: "bool", Default: true},
		},
	}}

	out := GenerateTemplate(schemas)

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

func TestGenerateTemplateOptionalAuthIsQuiet(t *testing.T) {
	out := GenerateTemplate([]plugin.PluginConfigSchema{{
		Name:         "guest",
		DisplayName:  "访客平台",
		HasAuth:      true,
		AuthRequired: false,
	}})
	if !strings.Contains(string(out), "auth_check = true") || !strings.Contains(string(out), "auth_notify = false") {
		t.Fatal("可匿名插件应默认保留检查并关闭提醒")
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
