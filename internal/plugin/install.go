package plugin

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// 安装、启用、卸载都只改动插件目录或给出检查结果，调用方随后重新加载插件使其生效。
// 重新加载失败会让宿主退出，所以安装与启用都先试加载一次。

// Install 从 url 下载插件并写入插件目录，返回它的 manifest 名。
func (m *Manager) Install(ctx context.Context, url string) (string, error) {
	raw, err := m.fetch(ctx, url, maxPluginWasmBytes)
	if err != nil {
		return "", err
	}
	wasm, err := decompressWasm(raw)
	if err != nil {
		return "", err
	}
	manifest, err := m.runtime.inspect(ctx, wasm, "install")
	if err != nil {
		return "", err
	}
	name := manifest.Name
	// 以目录内容为准：上一次安装可能还没重新加载
	files, err := pluginFiles(m.dir)
	if err != nil {
		return "", err
	}
	for _, file := range files {
		if base, _ := pluginBaseName(filepath.Base(file)); base == name {
			return "", fmt.Errorf("插件 %s 已安装", name)
		}
	}
	path := filepath.Join(m.dir, name+".wasm.gz")
	data, err := encodeForPath(path, raw, wasm)
	if err != nil {
		return "", err
	}
	if err := replaceFile(path, data); err != nil {
		return "", err
	}
	if err := m.tryLoad(ctx, name, path); err != nil {
		return "", errors.Join(err, os.Remove(path))
	}
	return name, nil
}

// CheckEnable 确认一个已停用的插件可以加载。
func (m *Manager) CheckEnable(ctx context.Context, name string) error {
	for _, f := range m.disabled {
		if f.Name == name {
			return m.tryLoad(ctx, name, f.Path)
		}
	}
	return fmt.Errorf("插件 %s 不存在或已启用", name)
}

// CheckDisable 确认一个已加载的插件可以停用。
func (m *Manager) CheckDisable(name string) error {
	if _, ok := m.plugins[name]; !ok {
		return fmt.Errorf("插件 %s 不存在或已停用", name)
	}
	if name == m.defaultName {
		return fmt.Errorf("插件 %s 是默认 provider，不能停用", name)
	}
	return nil
}

// Uninstall 删除插件文件及其更新备份，保留它的配置段与 KV 数据。
func (m *Manager) Uninstall(name string) error {
	path, ok := m.file(name)
	if !ok {
		return fmt.Errorf("插件 %s 不存在", name)
	}
	if name == m.defaultName {
		return fmt.Errorf("插件 %s 是默认 provider，不能卸载", name)
	}
	if err := os.Remove(path); err != nil {
		return err
	}
	if err := os.Remove(backupPath(path)); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

// ConfigSection 返回插件在配置中的段名，也就是它的文件名去掉后缀。
func (m *Manager) ConfigSection(name string) (string, bool) {
	path, ok := m.file(name)
	if !ok {
		return "", false
	}
	base, _ := pluginBaseName(filepath.Base(path))
	return base, true
}

// file 返回已加载或已停用的插件文件路径。
func (m *Manager) file(name string) (string, bool) {
	if p, ok := m.plugins[name]; ok {
		return p.path, true
	}
	for _, f := range m.disabled {
		if f.Name == name {
			return f.Path, true
		}
	}
	return "", false
}

// tryLoad 用该插件的配置加载一次并立即关闭。
func (m *Manager) tryLoad(ctx context.Context, name, path string) error {
	settings := m.settings[name]
	settings.Instances = 1
	p, err := m.runtime.loadPlugin(ctx, path, settings)
	if err != nil {
		return err
	}
	defer p.Close(ctx)
	if _, ok := m.plugins[p.manifest.Name]; ok {
		return fmt.Errorf("插件名 %q 重复", p.manifest.Name)
	}
	return nil
}
