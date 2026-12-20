package plugin

import (
	"context"
	"encoding/json"

	"github.com/sirupsen/logrus"

	"github.com/XiaoMengXinX/TuneweaveBot/internal/store"
)

// Call 加载单个插件文件并调用一次 action，返回响应里的 data，供命令行调试插件使用。
func Call(ctx context.Context, cfg RuntimeConfig, st *store.Store, log *logrus.Logger, wasmPath string, config json.RawMessage, action string, payload json.RawMessage, blob []byte) (json.RawMessage, error) {
	runtime, err := NewRuntime(ctx, cfg, st, log, nil)
	if err != nil {
		return nil, err
	}
	p, err := runtime.loadPlugin(ctx, wasmPath, Settings{Instances: 1, Config: config})
	if err != nil {
		return nil, err
	}
	defer p.Close(ctx)
	if len(p.legacy) > 0 {
		if err := runtime.importCredentials(ctx, p); err != nil {
			return nil, err
		}
	}
	out := json.RawMessage("null")
	err = p.call(ctx, action, payload, blob, &out)
	return out, err
}
