package bot

import (
	"bufio"
	"context"
	"os"
	"strings"

	"github.com/mattn/go-isatty"
	"github.com/sirupsen/logrus"

	"github.com/XiaoMengXinX/TuneweaveBot/internal/config"
	"github.com/XiaoMengXinX/TuneweaveBot/internal/plugin"
)

// completeMissingConfig 检查插件声明但配置文件缺失的字段并补全：
// stdin 是终端时提示用户确认，非终端时自动补全。
func completeMissingConfig(ctx context.Context, cfg *config.Config, cfgPath string, schemas []plugin.PluginConfigSchema, log *logrus.Logger) {
	missing := config.MissingFields(cfg, schemas)
	if len(missing) == 0 || ctx.Err() != nil {
		return
	}

	var fields []string
	for _, s := range missing {
		for _, f := range s.Fields {
			fields = append(fields, "[plugins."+s.Name+"] "+f.Key)
		}
	}
	log.Infof("检测到配置缺失 %d 项: %s", len(fields), strings.Join(fields, ", "))

	if isatty.IsTerminal(os.Stdin.Fd()) {
		// 终端读入可能一直等到回车，退出信号应能中断等待。
		answer := make(chan bool, 1)
		go func() {
			answer <- promptYes("是否将缺失项写入 " + cfgPath + "?（会保留原有内容与注释）")
		}()
		select {
		case <-ctx.Done():
			return
		case yes := <-answer:
			if !yes {
				log.Infoln("已跳过配置补全")
				return
			}
		}
	}
	if err := config.CompleteConfig(cfgPath, missing); err != nil {
		log.Errorf("补全配置失败: %v", err)
		return
	}
	log.Infof("已补全配置到 %s", cfgPath)
}

func promptYes(question string) bool {
	os.Stdout.WriteString(question + " [y/N] ")
	line, err := bufio.NewReader(os.Stdin).ReadString('\n')
	if err != nil {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(line)) {
	case "y", "yes":
		return true
	default:
		return false
	}
}
