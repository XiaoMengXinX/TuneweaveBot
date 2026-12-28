package logging

import (
	"context"
	"fmt"
	"math/rand/v2"
	"path/filepath"
	"strings"
	"sync/atomic"

	"github.com/sirupsen/logrus"
)

type requestKey struct{}

type request struct {
	id     string
	module string
}

// 同一进程内顺序分配短 ID，随机起点减少重启后与当天旧日志重复的机会。
var sequence atomic.Uint32

func init() { sequence.Store(rand.Uint32()) }

func WithRequest(ctx context.Context, module string) context.Context {
	id := fmt.Sprintf("%06x", sequence.Add(1)&0xffffff)
	return context.WithValue(ctx, requestKey{}, request{id, module})
}

// InheritRequest 只将请求标记传给后台任务，保留任务自身的取消信号和截止时间。
func InheritRequest(task, parent context.Context) context.Context {
	if req, ok := parent.Value(requestKey{}).(request); ok {
		return context.WithValue(task, requestKey{}, req)
	}
	return task
}

var levels = [...]struct{ short, color string }{
	logrus.PanicLevel: {"PNC", "97;41"},
	logrus.FatalLevel: {"FTL", "97;41"},
	logrus.ErrorLevel: {"ERR", "91"},
	logrus.WarnLevel:  {"WRN", "93"},
	logrus.InfoLevel:  {"INF", "92"},
	logrus.DebugLevel: {"DBG", "94"},
	logrus.TraceLevel: {"TRC", "90"},
}

// LevelName 供面板按原有级别名称筛选日志。
func LevelName(short string) string {
	for i, l := range levels {
		if l.short == short {
			return strings.ToUpper(logrus.Level(i).String())
		}
	}
	return short
}

// 模块列覆盖内置模块和 youtubemusic 等音源，较长的插件名仍完整输出。
const moduleWidth = 12

type Formatter struct {
	File  bool
	Color bool
}

func (f Formatter) Format(entry *logrus.Entry) ([]byte, error) {
	var req request
	if entry.Context != nil {
		req, _ = entry.Context.Value(requestKey{}).(request)
	}
	module, _ := entry.Data["plugin"].(string)
	if module == "" {
		module, _ = entry.Data["module"].(string)
	}
	if module == "" {
		module = req.module
	}
	if module == "" {
		module = "core"
	}
	level := levels[entry.Level]
	ts := entry.Time.Local().Format("2006-01-02 15:04:05.000")
	var b strings.Builder
	if f.Color && !f.File {
		fmt.Fprintf(&b, "\x1b[90m%s | \x1b[%sm%s\x1b[90m | \x1b[96m%-*s\x1b[90m | \x1b[0m", ts, level.color, level.short, moduleWidth, module)
	} else {
		fmt.Fprintf(&b, "%s | %s | ", ts, level.short)
		if f.File {
			if req.id == "" {
				req.id = "------"
			}
			b.WriteString(req.id + " | ")
		}
		fmt.Fprintf(&b, "%-*s | ", moduleWidth, module)
	}
	b.WriteString(truncate(redact(entry.Message), 4096))
	if err := entry.Data[logrus.ErrorKey]; err != nil {
		b.WriteString("：" + Field(fmt.Sprint(err)))
	}
	if f.File && entry.Caller != nil {
		fmt.Fprintf(&b, " (%s:%d)", filepath.Base(entry.Caller.File), entry.Caller.Line)
	}
	b.WriteByte('\n')
	return []byte(b.String()), nil
}
