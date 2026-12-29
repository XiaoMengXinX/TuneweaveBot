package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"runtime"
	"syscall"
	// 面板按用户时区统计，Windows 与精简容器里可能没有系统时区数据库
	_ "time/tzdata"

	"github.com/XiaoMengXinX/TuneweaveBot/internal/bot"
	"github.com/XiaoMengXinX/TuneweaveBot/internal/config"
	"github.com/XiaoMengXinX/TuneweaveBot/internal/logging"
)

var (
	releaseRepo string
	versionName = "v1.2.5"
	commitSHA   = ""
	buildTime   = ""
)

func main() {
	build := bot.BuildInfo{
		OfficialRelease: releaseRepo == "XiaoMengXinX/TuneweaveBot",
		RuntimeVer:      runtime.Version(),
		VersionName:     versionName,
		CommitSHA:       commitSHA,
		BuildTime:       buildTime,
		BuildArch:       fmt.Sprintf("%s/%s", runtime.GOOS, runtime.GOARCH),
	}

	flags := flag.NewFlagSet(os.Args[0], flag.ExitOnError)
	cfgPath := flags.String("c", "config.toml", "配置文件路径")
	pluginDir := flags.String("plugins", "./plugins", "gen-config 读取插件 schema 的目录")
	importFrom := flags.String("from", "", "import-db 要导入的源数据库（TuneweaveBot 或 Music163bot）")
	pluginCfg := flags.String("config", "{}", "plugin-call 传给插件的配置（JSON，对应 [plugins.<name>] 段）")
	blobPath := flags.String("blob", "", "plugin-call 随请求传给插件的二进制文件，如 recognizer.recognize 的音频")
	flags.Usage = func() {
		w := flags.Output()
		fmt.Fprintf(w, "Usage:\n")
		fmt.Fprintf(w, "  %s [-c config]			启动 bot\n", os.Args[0])
		fmt.Fprintf(w, "  %s gen-config [-plugins path]	生成带注释的配置模板到 stdout\n", os.Args[0])
		fmt.Fprintf(w, "  %s import-db -from database	从 Music163bot 迁移\n", os.Args[0])
		fmt.Fprintf(w, "  %s plugin-call [-config json] [-blob file] <wasm> <action> [payload]\n", os.Args[0])
		fmt.Fprintf(w, "						加载单个插件并调用一次 action，用于调试插件\n\n")
		fmt.Fprintf(w, "Options:\n")
		flags.PrintDefaults()
		fmt.Fprintf(w, "\nExample:\n")
		fmt.Fprintf(w, "  %s -c config.toml\n", os.Args[0])
		fmt.Fprintf(w, "  %s gen-config -plugins ./plugins > config.toml\n", os.Args[0])
		fmt.Fprintf(w, "  %s import-db -from ../Music163bot/cache.db\n", os.Args[0])
		fmt.Fprintf(w, "  %s plugin-call dist/plugins/example.wasm.gz provider.resolve '{\"ref\":{\"id\":\"42\"}}'\n", os.Args[0])
	}
	_ = flags.Parse(os.Args[1:])

	switch cmd := flags.Arg(0); cmd {
	case "gen-config", "import-db", "plugin-call":
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		// flag 遇到子命令即停止解析，子命令后的参数需再解析一次
		_ = flags.Parse(flags.Args()[1:]) // ExitOnError：解析失败时已退出
		run := func() error { return genConfig(ctx, *pluginDir) }
		switch cmd {
		case "import-db":
			run = func() error { return importDB(*cfgPath, *importFrom) }
		case "plugin-call":
			run = func() error { return pluginCall(ctx, flags.Args(), *pluginCfg, *blobPath) }
		}
		if err := run(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}

	workCtx, cancelWork := context.WithCancel(context.Background())
	defer cancelWork()
	stopCtx, stop := context.WithCancel(workCtx)
	defer stop()
	stopSignals := listenForShutdown(stop, cancelWork)
	defer stopSignals()

	for stopCtx.Err() == nil {
		cfg, err := config.Load(*cfgPath)
		if err != nil {
			fmt.Fprintf(os.Stderr, "加载配置失败: %v\n", err)
			os.Exit(1)
		}
		log, closeLog := logging.Setup(cfg.Log.Level, cfg.Log.Path, bot.ExpectedErrorHook{})
		log.Printf("TuneweaveBot %s 启动中", build.VersionName)

		// 插件 HTTP 统一走 [plugins] proxy
		pluginHTTP, err := cfg.Plugins.HTTPClient()
		if err != nil {
			log.Errorln(err)
			os.Exit(1)
		}

		result, err := bot.Run(workCtx, stopCtx, cfg, *cfgPath, log, build, pluginHTTP)
		pluginHTTP.CloseIdleConnections()
		if err != nil && (stopCtx.Err() == nil || !errors.Is(err, context.Canceled)) {
			log.Errorln(err)
			closeLog()
			os.Exit(1)
		}
		if stopCtx.Err() != nil || !result.Reload {
			if result.Update != nil {
				result.Update.Discard()
			}
			closeLog()
			break
		}
		if result.Update != nil {
			log.Infof("正在切换到 TuneweaveBot %s", result.Update.Version)
			if err := result.Update.Apply(); err == nil {
				return
			} else {
				log.Errorf("更新主程序失败，继续运行当前版本: %v", err)
			}
		}
		log.Println("/reload：重新加载配置中")
		closeLog()
	}
	fmt.Fprintln(os.Stderr, "TuneweaveBot 已退出。")
}

func listenForShutdown(stop, cancelWork context.CancelFunc) func() {
	signals := make(chan os.Signal, 2)
	signal.Notify(signals, os.Interrupt, syscall.SIGTERM)
	go func() {
		first, ok := <-signals
		if !ok {
			return
		}
		name := "Ctrl+C"
		if first == syscall.SIGTERM {
			name = "SIGTERM"
		}
		fmt.Fprintf(os.Stderr, "\n收到%s，停止接收新请求，等待当前任务完成。再次按Ctrl+C或发送SIGTERM可取消剩余任务。\n", name)
		stop()
		if _, ok := <-signals; ok {
			fmt.Fprintln(os.Stderr, "\n再次收到退出信号，正在取消剩余任务。")
			cancelWork()
			signal.Stop(signals)
		}
	}()
	return func() {
		signal.Stop(signals)
		close(signals)
	}
}
