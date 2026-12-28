package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"time"

	"github.com/sirupsen/logrus"
	gormlogger "gorm.io/gorm/logger"

	"github.com/XiaoMengXinX/TuneweaveBot/internal/logging"
	"github.com/XiaoMengXinX/TuneweaveBot/internal/plugin"
	"github.com/XiaoMengXinX/TuneweaveBot/internal/store"
)

// pluginCall 加载一个插件文件、调用一次 action 并把响应打印到 stdout，插件日志输出到 stderr。
// KV 使用内存数据库，调用结束即丢弃。
func pluginCall(ctx context.Context, args []string, pluginConfig, blobPath string) error {
	if len(args) < 2 || len(args) > 3 {
		return fmt.Errorf("用法: plugin-call [-config json] [-blob file] <wasm> <action> [payload]")
	}
	payload := json.RawMessage(`{}`)
	if len(args) == 3 {
		payload = json.RawMessage(args[2])
	}
	for name, raw := range map[string]json.RawMessage{"payload": payload, "-config": json.RawMessage(pluginConfig)} {
		if !json.Valid(raw) {
			return fmt.Errorf("%s 不是合法的 JSON", name)
		}
	}
	var blob []byte
	if blobPath != "" {
		var err error
		if blob, err = os.ReadFile(blobPath); err != nil {
			return err
		}
	}

	st, err := store.Open(":memory:", gormlogger.Default.LogMode(gormlogger.Silent))
	if err != nil {
		return fmt.Errorf("打开内存数据库失败: %w", err)
	}
	defer st.Close()
	log := logrus.New()
	log.SetOutput(os.Stderr)
	log.SetFormatter(logging.Formatter{})
	log.SetLevel(logrus.DebugLevel)

	scratch, err := os.MkdirTemp("", "tuneweave-plugin-call-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(scratch)
	out, err := plugin.Call(ctx, plugin.RuntimeConfig{
		CallTimeout: time.Minute,
		ScratchDir:  scratch,
		MediaDir:    scratch,
	}, st, log, args[0], json.RawMessage(pluginConfig), args[1], payload, blob)
	if err != nil {
		return err
	}
	var pretty bytes.Buffer
	if err := json.Indent(&pretty, out, "", "  "); err != nil {
		return err
	}
	fmt.Println(pretty.String())
	return nil
}
