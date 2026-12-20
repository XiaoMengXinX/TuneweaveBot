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

// SetPluginBool 写入宿主管理的插件开关，保留原文件的注释和引号。
func SetPluginBool(path, section, key string, value bool) error {
	writeMu.Lock()
	defer writeMu.Unlock()
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	updated, err := setValue(data, []string{"plugins", section}, pluginHeader(section), key, strconv.FormatBool(value))
	if err != nil {
		return err
	}
	var check struct {
		Plugins map[string]any `toml:"plugins"`
	}
	if err := toml.Unmarshal(updated, &check); err != nil {
		return fmt.Errorf("校验插件配置失败: %w", err)
	}
	values, _ := check.Plugins[section].(map[string]any)
	if values[key] != value {
		return fmt.Errorf("无法写入配置项 plugins.%s.%s", section, key)
	}
	return atomicWrite(path, updated)
}

// SetDefaultPlugin 写入 [plugins] default，空字符串表示自动选择。
func SetDefaultPlugin(path, name string) error {
	// 环境变量会在加载时覆盖文件中的值，写入文件不会生效
	if env := envPrefix + "PLUGINS_DEFAULT"; os.Getenv(env) != "" {
		return fmt.Errorf("默认音源由环境变量 %s 指定，请修改或移除该变量", env)
	}
	writeMu.Lock()
	defer writeMu.Unlock()
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	updated, err := setValue(data, []string{"plugins"}, "[plugins]", "default", strconv.Quote(name))
	if err != nil {
		return err
	}
	var check struct {
		Plugins struct {
			Default string `toml:"default"`
		} `toml:"plugins"`
	}
	if err := toml.Unmarshal(updated, &check); err != nil {
		return fmt.Errorf("校验插件配置失败: %w", err)
	}
	if check.Plugins.Default != name {
		return fmt.Errorf("无法写入配置项 plugins.default")
	}
	return atomicWrite(path, updated)
}

// setValue 替换 table 中 key 的值；键不存在时插到表头之后，表不存在时在文件末尾新建。
// 保留原文件的注释和引号。
func setValue(data []byte, table []string, header, key, literal string) ([]byte, error) {
	insert, r, err := keyPosition(data, table, key)
	if err != nil {
		return nil, err
	}
	if r.Length > 0 {
		return slices.Concat(data[:r.Offset], []byte(literal), data[r.Offset+r.Length:]), nil
	}
	line := key + " = " + literal
	if insert < 0 {
		return []byte(strings.TrimRight(string(data), "\n") + "\n\n" + header + "\n" + line + "\n"), nil
	}
	return []byte(strings.Join(slices.Insert(strings.Split(string(data), "\n"), insert, line), "\n")), nil
}

// keyPosition 返回表头后的插入行和现有键值的字节范围。
func keyPosition(data []byte, target []string, key string) (int, unstable.Range, error) {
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
			if node.Kind == unstable.Table && slices.Equal(table, target) {
				insert = parser.Shape(node.Child().Raw).Start.Line
			}
			continue
		}
		if slices.Equal(slices.Concat(table, keys), append(slices.Clone(target), key)) {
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
