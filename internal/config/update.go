package config

import (
	"fmt"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/pelletier/go-toml/v2"
	"github.com/pelletier/go-toml/v2/unstable"
)

// writeMu 串行化对配置文件的读取-修改-写回，面板与 bot 指令可能同时改写。
var writeMu sync.Mutex

var (
	bareKey       = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)
	sectionLine   = regexp.MustCompile(`^\s*\[\s*([^\[\]\s]+)\s*\]\s*(#.*)?$`)
	cacheChatLine = regexp.MustCompile(`^(\s*cache_chat\s*=\s*)[+-]?\d+(.*)$`)
)

func pluginHeader(name string) string {
	if !bareKey.MatchString(name) {
		name = strconv.Quote(name)
	}
	return "[plugins." + name + "]"
}

// UpdatePluginValue 修改 [plugins.<section>] 段内的某个字符串键。
func UpdatePluginValue(path, section, key, value string) error {
	return updatePluginLiteral(path, section, key, value)
}

// SetPluginBool 写入宿主管理的插件开关。
func SetPluginBool(path, name, key string, enabled bool) error {
	return updatePluginLiteral(path, name, key, enabled)
}

// updatePluginLiteral 把 [plugins.<section>] 段内的键设为给定的 TOML 字面量，缺键时插到段首，缺段时新建，
// 其余行（含注释）原样保留，原子写入。
func updatePluginLiteral(path, section, key string, value any) error {
	writeMu.Lock()
	defer writeMu.Unlock()
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	literal := fmt.Sprint(value)
	if str, ok := value.(string); ok {
		literal = strconv.Quote(str)
	}

	insert, r, err := pluginPosition(data, section, key)
	if err != nil {
		return err
	}
	var updated string
	if r.Length > 0 {
		updated = string(data[:r.Offset]) + literal + string(data[r.Offset+r.Length:])
	}
	if updated == "" {
		lines := strings.Split(string(data), "\n")
		if insert < 0 {
			lines = append(lines, "", pluginHeader(section))
			insert = len(lines)
		}
		updated = strings.Join(slices.Insert(lines, insert, key+" = "+literal), "\n")
	}
	var check struct {
		Plugins map[string]any `toml:"plugins"`
	}
	if err := toml.Unmarshal([]byte(updated), &check); err != nil {
		return fmt.Errorf("校验插件配置失败: %w", err)
	}
	values, _ := check.Plugins[section].(map[string]any)
	if values[key] != value {
		return fmt.Errorf("无法写入配置项 plugins.%s.%s", section, key)
	}
	return atomicWrite(path, []byte(updated))
}

// pluginPosition 返回表头后的插入行和现有键值的字节范围。
func pluginPosition(data []byte, section, key string) (int, unstable.Range, error) {
	// 按解析后的键定位，保留原文件中的引号、注释和其他配置。
	var parser unstable.Parser
	parser.Reset(data)
	var table []string
	insert := -1

	for parser.NextExpression() {
		node := parser.Expression()
		var keys []string
		for it := node.Key(); it.Next(); {
			keys = append(keys, string(it.Node().Data))
		}
		if node.Kind != unstable.KeyValue {
			table = keys
			if node.Kind == unstable.Table && slices.Equal(table, []string{"plugins", section}) {
				insert = parser.Shape(node.Child().Raw).Start.Line
			}
			continue
		}
		if key != "" && slices.Equal(append(table, keys...), []string{"plugins", section, key}) {
			r := node.Value().Raw
			return insert, r, nil
		}
	}
	if err := parser.Error(); err != nil {
		return -1, unstable.Range{}, err
	}
	return insert, unstable.Range{}, nil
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
