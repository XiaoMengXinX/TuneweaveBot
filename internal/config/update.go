package config

import (
	"bytes"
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
	return insertValue(data, insert, header, key+" = "+literal), nil
}

func insertValue(data []byte, insert int, header, line string) []byte {
	if insert < 0 {
		return []byte(strings.TrimRight(string(data), "\n") + "\n\n" + header + "\n" + line + "\n")
	}
	return []byte(strings.Join(slices.Insert(strings.Split(string(data), "\n"), insert, line), "\n"))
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

// migrateUpdateCron 将 [plugins] 的旧计划移到 [bot]，保留原始值和行尾注释。
func migrateUpdateCron(data []byte) ([]byte, error) {
	_, old, err := keyPosition(data, []string{"plugins"}, "update_cron")
	if err != nil {
		return nil, err
	}
	var updated []byte
	var literal string
	if old.Length > 0 {
		start := bytes.LastIndexByte(data[:old.Offset], '\n') + 1
		_, rest, _ := bytes.Cut(data[old.Offset+old.Length:], []byte("\n"))
		updated = slices.Concat(data[:start], rest)
		literal = strings.TrimSuffix(string(data[old.Offset:len(data)-len(rest)]), "\n")
	} else {
		updated, literal = takeInlineCron(data)
		if literal == "" {
			return data, nil
		}
	}

	// 移除旧键前检测重复定义，避免把原本不合法的配置改成有效配置。
	var original map[string]any
	if err := toml.Unmarshal(data, &original); err != nil {
		return nil, err
	}
	bot, _ := original["bot"].(map[string]any)
	if _, set := bot["update_cron"]; set {
		return updated, nil
	}
	insert, _, err := keyPosition(updated, []string{"bot"}, "update_cron")
	if err != nil {
		return nil, err
	}
	if insert >= 0 || bot == nil {
		return insertValue(updated, insert, "[bot]", "update_cron = "+literal), nil
	}
	// 行内表必须在花括号内扩展；点分键不能再用 [bot] 重复声明表。
	_, inline, err := keyPosition(updated, nil, "bot")
	if err != nil {
		return nil, err
	}
	if inline.Length > 0 {
		field := "update_cron = " + literal
		if len(bot) > 0 {
			field += ", "
		}
		if old.Length > 0 && strings.Contains(literal[old.Length:], "#") {
			// 注释放在逗号后，下一行继续原有字段。
			field = "update_cron = " + literal[:old.Length] + "," + literal[old.Length:] + "\n"
		}
		return slices.Insert(updated, int(inline.Offset)+1, []byte(field)...), nil
	}
	return slices.Concat([]byte("bot.update_cron = "+literal+"\n"), updated), nil
}

func singleKey(node *unstable.Node, name string) bool {
	keys := node.Key()
	return keys.Next() && keys.IsLast() && string(keys.Node().Data) == name
}

// takeInlineCron 只移除根级 plugins 行内表中的旧键，保留其他插件的原文。
func takeInlineCron(data []byte) ([]byte, string) {
	var parser unstable.Parser
	parser.Reset(data)
	for parser.NextExpression() {
		node := parser.Expression()
		if node.Kind != unstable.KeyValue {
			break
		}
		if node.Value().Kind != unstable.InlineTable || !singleKey(node, "plugins") {
			continue
		}
		for fields := node.Value().Children(); fields.Next(); {
			field := fields.Node()
			if !singleKey(field, "update_cron") {
				continue
			}
			start := field.Raw.Offset
			end := start + field.Raw.Length
			rest := bytes.TrimLeft(data[end:], " \t")
			if len(rest) > 0 && rest[0] == ',' {
				rest = rest[1:]
			} else if before := bytes.TrimRight(data[:start], " \t"); bytes.HasSuffix(before, []byte(",")) {
				start = uint32(len(before) - 1)
			}
			return slices.Concat(data[:start], rest), string(parser.Raw(field.Value().Raw))
		}
	}
	return data, ""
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
