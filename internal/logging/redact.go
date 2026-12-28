package logging

import (
	"net/url"
	"regexp"
	"strings"
)

var (
	// Cookie 可能包含多个用分号分隔的键值，Authorization 也可能带空格。
	credentialHeader = regexp.MustCompile(`(?i)(\b(?:(?:set-)?cookie|(?:proxy-)?authorization)["']?[ \t]*[:=][ \t]*)[^\r\n]*`)
	credentialValue  = regexp.MustCompile(`(?i)(\b(?:[\w-]*token|api[_-]?key|password|secret|sign(?:ature)?|sig|session(?:id)?|(?:__secure-[13]p)?(?:apisid|sid(?:ts|rts|cc)?)|sapisid(?:[13]p)?|hsid|ssid|login_info|music_u|sp_dc|qm_keyst|qqmusic_key|musickey|vkey|p_skey|skey|ptsigx|codekey|authst|ticket)["']?[ \t]*[:=][ \t]*(?:bearer[ \t]+)?|\bbearer[ \t]+)("(?:[^"\\\r\n]|\\.)*"|'[^'\r\n]*'|[^\s&,;，；]+)`)
	knownToken       = regexp.MustCompile(`\b(?:github_pat_\w+|gh[pousr]_\w+|[0-9]{5,}:[A-Za-z0-9_-]{20,})`)
	httpURL          = regexp.MustCompile(`(?i)(?:https?:)?//[^\s"<>，；]+`)
	control          = strings.NewReplacer("\r", `\r`, "\n", `\n`, "\x1b", `\x1b`, "\x00", `\x00`)
)

// 签名也可能位于路径中。只解析 authority，避免错误的转义字符影响主机名提取。
func logURL(raw string) string {
	scheme, rest, _ := strings.Cut(raw, "//")
	if i := strings.IndexAny(rest, "/?#"); i >= 0 {
		rest = rest[:i]
	}
	u, err := url.Parse(scheme + "//" + rest)
	if err != nil || u.Hostname() == "" {
		return "[URL]"
	}
	return scheme + "//" + u.Host
}

func redact(s string) string {
	// Go 的 %q 和嵌套 JSON 会把键名两侧的引号转义。
	if strings.Contains(s, `\"`) {
		s = strings.ReplaceAll(s, `\"`, `"`)
	}
	if strings.Contains(s, "//") {
		s = httpURL.ReplaceAllStringFunc(s, logURL)
	}
	if strings.ContainsAny(s, ":=") {
		s = credentialHeader.ReplaceAllString(s, "${1}***")
	}
	if strings.ContainsAny(s, ":= \t") {
		s = credentialValue.ReplaceAllString(s, "${1}***")
	}
	if strings.Contains(s, ":") || strings.Contains(s, "gh") || strings.Contains(s, "github_pat_") {
		s = knownToken.ReplaceAllString(s, "***")
	}
	return control.Replace(s)
}

// Field 用于上游返回的单个诊断字段，限制异常长的内容，给同一行的其他字段留出空间。
func Field(s string) string {
	s = redact(s)
	return truncate(s, 512)
}

func truncate(s string, limit int) string {
	if len(s) <= limit {
		return s
	}
	for i := range s {
		if limit == 0 {
			return s[:i] + "…"
		}
		limit--
	}
	return s
}
