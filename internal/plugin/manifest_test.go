package plugin

import (
	"encoding/json"
	"fmt"
	"testing"
)

func validManifest() Manifest {
	return Manifest{
		Name:         "demo",
		DisplayName:  "Demo",
		Version:      "1.0.0",
		ABI:          ABI,
		Code:         "dm",
		Capabilities: []string{"provider"},
	}
}

func TestManifestAuthNotify(t *testing.T) {
	for _, tt := range []struct {
		fields string
		want   *bool
	}{
		{`"auth_required":false`, nil},
		{`"auth_required":true,"auth_notify":false`, new(false)},
		{`"auth_required":false,"auth_notify":true`, new(true)},
	} {
		var m Manifest
		if err := json.Unmarshal([]byte(`{"abi":2,"name":"demo","display_name":"Demo","code":"dm","capabilities":["auth"],`+tt.fields+`}`), &m); err != nil {
			t.Fatal(err)
		}
		if err := m.validate(); err != nil {
			t.Fatal(err)
		}
		manager := Manager{order: []string{"demo"}, plugins: map[string]*Plugin{
			"demo": {manifest: m, path: "custom.wasm.gz"},
		}}
		schemas := manager.ConfigSchemas()
		if len(schemas) != 1 || schemas[0].Name != "custom" || !schemas[0].HasAuth {
			t.Fatalf("unexpected schemas: %+v", schemas)
		}
		got := schemas[0].AuthNotify
		if (got == nil) != (tt.want == nil) || got != nil && *got != *tt.want {
			t.Errorf("auth_notify 与声明不符: %s", tt.fields)
		}
	}
}

func TestManifestValidate(t *testing.T) {
	m := validManifest()
	if err := m.validate(); err != nil {
		t.Fatalf("valid manifest: %v", err)
	}

	for _, tt := range []struct {
		name   string
		modify func(*Manifest)
	}{
		{"credential without auth", func(m *Manifest) { m.CredentialKeys = []string{"session"} }},
		{"duplicate credential", func(m *Manifest) {
			m.Capabilities = []string{"auth"}
			m.CredentialKeys = []string{"session", "session"}
		}},
		{"empty credential", func(m *Manifest) { m.Capabilities = []string{"auth"}; m.CredentialKeys = []string{""} }},
		{"bad name", func(m *Manifest) { m.Name = "Bad Name" }},
		{"bad code", func(m *Manifest) { m.Code = "TOOLONGCODE" }},
		{"bad abi", func(m *Manifest) { m.ABI = 1 }},
		{"reserved config key", func(m *Manifest) { m.ConfigSchema = []ConfigField{{Key: "proxy", Type: "string"}} }},
		{"bad capability", func(m *Manifest) { m.Capabilities = []string{"web"} }},
		{"bad command name", func(m *Manifest) { m.Commands = []Command{{Name: "Bad", Description: "示例描述"}} }},
		{"short description", func(m *Manifest) { m.Commands = []Command{{Name: "ok", Description: "ab"}} }},
		{"bad command type", func(m *Manifest) { m.Commands = []Command{{Name: "ok", Description: "示例描述", Type: "shell"}} }},
		{"template without args", func(m *Manifest) {
			m.Commands = []Command{{Name: "ok", Description: "示例描述", Type: "template", Template: "https://example.com/"}}
		}},
		{"bad config key", func(m *Manifest) { m.ConfigSchema = []ConfigField{{Key: "Bad", Type: "string"}} }},
		{"bad config type", func(m *Manifest) { m.ConfigSchema = []ConfigField{{Key: "k", Type: "float"}} }},
		{"duplicate config key", func(m *Manifest) {
			m.ConfigSchema = []ConfigField{{Key: "k", Type: "string"}, {Key: "k", Type: "int"}}
		}},
		{"int default not integer", func(m *Manifest) {
			m.ConfigSchema = []ConfigField{{Key: "k", Type: "int", Default: 1.5}}
		}},
		{"string default wrong type", func(m *Manifest) {
			m.ConfigSchema = []ConfigField{{Key: "k", Type: "string", Default: true}}
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			m := validManifest()
			tt.modify(&m)
			if err := m.validate(); err == nil {
				t.Error("expected validation error")
			}
		})
	}

	m = validManifest()
	m.Commands = []Command{{Name: "demo", Description: "示例描述", Type: "template", Template: "https://example.com/?id={args}"}}
	if err := m.validate(); err != nil {
		t.Errorf("valid template command: %v", err)
	}
	if got := m.Commands[0].CommandType(); got != "template" {
		t.Errorf("CommandType = %q", got)
	}

	m = validManifest()
	m.ConfigSchema = []ConfigField{
		{Key: "token", Type: "string", Default: "", Secret: true},
		{Key: "retries", Type: "int", Default: float64(3)},
		{Key: "verbose", Type: "bool", Default: true},
	}
	if err := m.validate(); err != nil {
		t.Errorf("valid config schema: %v", err)
	}

	m = validManifest()
	for i := range maxPluginCommands + 1 {
		m.Commands = append(m.Commands, Command{Name: fmt.Sprintf("cmd%d", i), Description: "示例描述"})
	}
	if err := m.validate(); err == nil {
		t.Error("too many commands should fail")
	}
}

func TestSearchLanguage(t *testing.T) {
	p := &Plugin{manifest: Manifest{ConfigSchema: []ConfigField{{Key: "language", Type: "string", Default: "zh-CN"}}}}
	for _, tc := range []struct{ config, want string }{
		{`{}`, "zh-CN"}, {`{"language":" "}`, "zh-CN"}, {`{"language":" ja "}`, "ja"},
	} {
		p.config = []byte(tc.config)
		if got := newProviderAdapter(p).SearchLanguage(); got != tc.want {
			t.Fatalf("language = %q, want %q", got, tc.want)
		}
	}
	p.manifest.ConfigSchema = nil
	if newProviderAdapter(p).SearchLanguage() != "" {
		t.Error("undeclared search language")
	}
}
