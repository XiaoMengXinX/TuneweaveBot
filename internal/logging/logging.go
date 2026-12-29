// Package logging 配置业务与 SQL 日志
package logging

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/mattn/go-isatty"
	"github.com/sirupsen/logrus"
	"gorm.io/gorm/logger"
)

type dailyFileHook struct {
	mu     sync.Mutex
	dir    string
	day    string
	f      *os.File
	closed bool
}

func (*dailyFileHook) Levels() []logrus.Level { return logrus.AllLevels }

func (w *dailyFileHook) Fire(entry *logrus.Entry) error {
	data, err := (Formatter{File: true}).Format(entry)
	if err != nil {
		return err
	}
	day := entry.Time.Local().Format("2006-01-02")
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return nil
	}
	if w.f == nil || day != w.day {
		if err := os.MkdirAll(w.dir, 0o755); err != nil {
			return err
		}
		f, err := os.OpenFile(filepath.Join(w.dir, day+".log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
		if err != nil {
			return err
		}
		if w.f != nil {
			_ = w.f.Close()
		}
		w.f, w.day = f, day
	}
	_, err = w.f.Write(data)
	return err
}

func (w *dailyFileHook) close() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.closed = true
	if w.f != nil {
		_ = w.f.Close()
	}
}

// Setup 在写文件前执行级别调整，确保两种输出使用相同的级别。
func Setup(level, dir string, hooks ...logrus.Hook) (*logrus.Logger, func()) {
	l := logrus.New()
	fd := os.Stdout.Fd()
	color := os.Getenv("NO_COLOR") == "" && os.Getenv("TERM") != "dumb" && (isatty.IsTerminal(fd) || isatty.IsCygwinTerminal(fd))
	l.SetFormatter(Formatter{Color: color})
	l.SetOutput(os.Stdout)
	l.SetReportCaller(true)
	lvl, err := logrus.ParseLevel(level)
	if err != nil {
		panic(err)
	}
	l.SetLevel(lvl)
	for _, hook := range hooks {
		l.AddHook(hook)
	}
	file := &dailyFileHook{dir: dir}
	l.AddHook(file)
	return l, file.close
}

// debug 记录全部 SQL，info 仅记录慢查询和错误
func GormLogger(l *logrus.Logger, level string) logger.Interface {
	var lvl logger.LogLevel
	switch level {
	case "debug":
		lvl = logger.Info
	case "info":
		lvl = logger.Warn
	default:
		lvl = logger.Error
	}
	return &gormLogger{log: l, level: lvl, slowThreshold: 200 * time.Millisecond}
}

type gormLogger struct {
	log           *logrus.Logger
	level         logger.LogLevel
	slowThreshold time.Duration
}

func (g *gormLogger) LogMode(level logger.LogLevel) logger.Interface {
	c := *g
	c.level = level
	return &c
}

func (g *gormLogger) Info(ctx context.Context, msg string, args ...any) {
	if g.level >= logger.Info {
		g.log.WithContext(ctx).WithField("module", "sql").Infof(msg, args...)
	}
}

func (g *gormLogger) Warn(ctx context.Context, msg string, args ...any) {
	if g.level >= logger.Warn {
		g.log.WithContext(ctx).WithField("module", "sql").Warnf(msg, args...)
	}
}

func (g *gormLogger) Error(ctx context.Context, msg string, args ...any) {
	if g.level >= logger.Error {
		g.log.WithContext(ctx).WithField("module", "sql").Errorf(msg, args...)
	}
}

// plugin_kv 等表的参数中包含登录凭据，日志只保留 SQL 占位符。
func (*gormLogger) ParamsFilter(_ context.Context, sql string, _ ...any) (string, []any) {
	return sql, nil
}

func (g *gormLogger) Trace(ctx context.Context, begin time.Time, fc func() (string, int64), err error) {
	if g.level <= logger.Silent {
		return
	}
	elapsed := time.Since(begin)
	switch {
	case errors.Is(err, context.Canceled) && ctx.Err() == context.Canceled:
		return
	case err != nil && g.level >= logger.Error && !errors.Is(err, logger.ErrRecordNotFound):
		sql, rows := fc()
		g.log.WithContext(ctx).WithField("module", "sql").Errorf("SQL 错误: %v [%.3fms] [rows:%v] %s", err, float64(elapsed.Nanoseconds())/1e6, rowsFormat(rows), sql)
	case elapsed > g.slowThreshold && g.level >= logger.Warn:
		sql, rows := fc()
		g.log.WithContext(ctx).WithField("module", "sql").Warnf("慢 SQL >= %v [%.3fms] [rows:%v] %s", g.slowThreshold, float64(elapsed.Nanoseconds())/1e6, rowsFormat(rows), sql)
	case g.level >= logger.Info:
		sql, rows := fc()
		g.log.WithContext(ctx).WithField("module", "sql").Infof("SQL [%.3fms] [rows:%v] %s", float64(elapsed.Nanoseconds())/1e6, rowsFormat(rows), sql)
	}
}

func rowsFormat(rows int64) any {
	if rows == -1 {
		return "-"
	}
	return rows
}
