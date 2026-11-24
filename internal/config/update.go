package config

import (
	"fmt"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
)

// writeMu 串行化对配置文件的读取-修改-写回，面板与 bot 指令可能同时改写。
var writeMu sync.Mutex

var (
	sectionLine   = regexp.MustCompile(`^\s*\[\s*([^\[\]\s]+)\s*\]\s*(#.*)?$`)
	cacheChatLine = regexp.MustCompile(`^(\s*cache_chat\s*=\s*)[+-]?\d+(.*)$`)
)

// keyLine 匹配 [plugins.<section>] 段内指定键的赋值行，保留行尾注释。
func keyLine(key string) *regexp.Regexp {
	return regexp.MustCompile(`^(\s*` + regexp.QuoteMeta(key) + `\s*=\s*)('[^']*'|"(?:[^"\\]|\\.)*"|\S*)(\s*(?:#.*)?)$`)
}

// UpdatePluginValue 修改 [plugins.<section>] 段内的某个字符串键。
func UpdatePluginValue(path, section, key, value string) error {
	return updatePluginLiteral(path, section, key, strconv.Quote(value))
}

// SetPluginEnabled 修改 [plugins.<name>] 的 enabled。
func SetPluginEnabled(path, name string, enabled bool) error {
	return updatePluginLiteral(path, name, "enabled", strconv.FormatBool(enabled))
}

// updatePluginLiteral 把 [plugins.<section>] 段内的键设为给定的 TOML 字面量，缺键时插到段首，缺段时新建，
// 其余行（含注释）原样保留，原子写入。
func updatePluginLiteral(path, section, key, literal string) error {
	writeMu.Lock()
	defer writeMu.Unlock()
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	lines := strings.Split(string(data), "\n")
	target := "plugins." + section
	kv := keyLine(key)

	inSection, sectionLineIdx := false, -1
	for i, line := range lines {
		if m := sectionLine.FindStringSubmatch(line); m != nil {
			if inSection {
				break
			}
			inSection = m[1] == target
			if inSection {
				sectionLineIdx = i
			}
			continue
		}
		if !inSection {
			continue
		}
		if m := kv.FindStringSubmatch(line); m != nil {
			lines[i] = m[1] + literal + m[3]
			return atomicWrite(path, []byte(strings.Join(lines, "\n")))
		}
	}
	if sectionLineIdx >= 0 {
		lines = slices.Insert(lines, sectionLineIdx+1, key+" = "+literal)
		return atomicWrite(path, []byte(strings.Join(lines, "\n")))
	}
	lines = append(lines, "", "[plugins."+section+"]", key+" = "+literal)
	return atomicWrite(path, []byte(strings.Join(lines, "\n")))
}

// UpdateCacheChat 修改 [bot] 中的 cache_chat，缺少时插入到段首
func UpdateCacheChat(path string, chatID int64) error {
	writeMu.Lock()
	defer writeMu.Unlock()
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	lines := strings.Split(string(data), "\n")
	value := strconv.FormatInt(chatID, 10)
	section, botLine := "", -1
	for i, line := range lines {
		if m := sectionLine.FindStringSubmatch(line); m != nil {
			section = m[1]
			if section == "bot" {
				botLine = i
			}
			continue
		}
		if section != "bot" {
			continue
		}
		if m := cacheChatLine.FindStringSubmatch(line); m != nil {
			lines[i] = m[1] + value + m[2]
			return atomicWrite(path, []byte(strings.Join(lines, "\n")))
		}
	}
	if botLine < 0 {
		return fmt.Errorf("配置文件 %s 中未找到 [bot] 配置段", path)
	}
	lines = slices.Insert(lines, botLine+1, "cache_chat = "+value)
	return atomicWrite(path, []byte(strings.Join(lines, "\n")))
}
