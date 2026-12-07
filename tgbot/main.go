package main

import (
	"context"
	"fmt"
	"io"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	botcore "github.com/crossgg/ncmm-bot/core"
	"github.com/crossgg/ncmm-bot/tgbot/bot"
	"github.com/crossgg/ncmm-bot/tgbot/handler"
	"github.com/crossgg/ncmm-bot/tgbot/server"
)

type App struct {
	cm      *ConfigManager
	botCli  *bot.Client
	poller  *bot.Poller
	handler *handler.Handler
	relay   *botcore.NotifyRelay
	srv     *server.Server
	baseDir string
	pollCtx context.Context
	mu      sync.Mutex
}

func NewApp(configPath, baseDir string) (*App, error) {
	cm := NewConfigManager(configPath)
	cfg, err := cm.Load()
	if err != nil {
		return nil, fmt.Errorf("加载配置失败: %w", err)
	}

	botCli := bot.NewClient(cfg.BotToken, cfg.APIHost, cfg.Proxy)
	app := &App{
		cm:      cm,
		botCli:  botCli,
		baseDir: baseDir,
	}

	hAdapter := &handlerAdapter{app: app}
	h := handler.NewHandler(botCli, hAdapter)
	app.handler = h

	relay := botcore.NewNotifyRelay(h.Adapter(), h.ConfigStore())
	app.relay = relay

	poller := bot.NewPoller(botCli, h.HandleUpdate)
	app.poller = poller

	sAdapter := &serverAdapter{app: app}
	app.srv = server.NewServer(sAdapter, botCli, app, relay)
	return app, nil
}

type handlerAdapter struct {
	app *App
}

func (ha *handlerAdapter) Get() handler.ConfigData {
	c := ha.app.cm.Get()
	return handler.ConfigData{
		AutoNotify:         c.AutoNotify,
		BotToken:           c.BotToken,
		AdminChatID:        c.AdminChatID,
		Proxy:              c.Proxy,
		APIHost:            c.APIHost,
		ExecTimeoutMinutes: c.ExecTimeoutMinutes,
		Port:               c.Port,
		Host:               c.Host,
		NCMMHome:           c.NCMMHome,
		NCMMExe:            c.NCMMExe,
		TmpDir:             filepath.Join(ha.app.baseDir, "tmp"),
	}
}

func (ha *handlerAdapter) Save(d *handler.ConfigData) error {
	newCfg := &Config{
		AutoNotify:         d.AutoNotify,
		BotToken:           d.BotToken,
		AdminChatID:        d.AdminChatID,
		Proxy:              d.Proxy,
		APIHost:            d.APIHost,
		ExecTimeoutMinutes: d.ExecTimeoutMinutes,
		Port:               d.Port,
		Host:               d.Host,
		NCMMHome:           d.NCMMHome,
		NCMMExe:            d.NCMMExe,
	}
	oldCfg := ha.app.cm.Get()
	if err := ha.app.cm.Save(newCfg); err != nil {
		return err
	}
	if oldCfg.BotToken != newCfg.BotToken || oldCfg.Proxy != newCfg.Proxy || oldCfg.APIHost != newCfg.APIHost {
		ha.app.botCli.UpdateConfig(newCfg.BotToken, newCfg.APIHost, newCfg.Proxy)
		go ha.app.Restart(context.Background())
	}
	return nil
}

type serverAdapter struct {
	app *App
}

func (sa *serverAdapter) Get() server.ConfigDTO {
	c := sa.app.cm.Get()
	return server.ConfigDTO{
		AutoNotify:         c.AutoNotify,
		BotToken:           c.BotToken,
		AdminChatID:        c.AdminChatID,
		Proxy:              c.Proxy,
		APIHost:            c.APIHost,
		ExecTimeoutMinutes: c.ExecTimeoutMinutes,
		Port:               c.Port,
		Host:               c.Host,
		NCMMHome:           c.NCMMHome,
		NCMMExe:            c.NCMMExe,
	}
}

func (sa *serverAdapter) Save(d *server.ConfigDTO) error {
	newCfg := &Config{
		AutoNotify:         d.AutoNotify,
		BotToken:           d.BotToken,
		AdminChatID:        d.AdminChatID,
		Proxy:              d.Proxy,
		APIHost:            d.APIHost,
		ExecTimeoutMinutes: d.ExecTimeoutMinutes,
		Port:               d.Port,
		Host:               d.Host,
		NCMMHome:           d.NCMMHome,
		NCMMExe:            d.NCMMExe,
	}
	if err := sa.app.cm.Save(newCfg); err != nil {
		return err
	}
	sa.app.botCli.UpdateConfig(newCfg.BotToken, newCfg.APIHost, newCfg.Proxy)
	return nil
}

func (a *App) GetStatus() (bot.Status, string, string) {
	return a.poller.GetStatus()
}

func (a *App) Restart(ctx context.Context) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.poller.Stop()
	cfg := a.cm.Get()
	if cfg.BotToken != "" && a.pollCtx != nil {
		log.Println("[TGBot] 重新启动 Telegram Long Polling...")
		a.poller.Start(a.pollCtx)
	}
}

func (a *App) Run(ctx context.Context) error {
	a.mu.Lock()
	a.pollCtx = ctx
	a.mu.Unlock()

	cfg := a.cm.Get()
	if cfg.BotToken != "" {
		log.Println("[TGBot] 启动 Telegram 机器人长轮询监听...")
		a.poller.Start(ctx)
	} else {
		log.Printf("[TGBot] ⚠️ 尚未配置 Bot Token，请在 ncmm web 插件中心或 http://%s:%d 中填写", cfg.Host, cfg.Port)
	}
	return a.srv.Start(ctx)
}

func (a *App) Stop() {
	a.poller.Stop()
}

func main() {
	args := os.Args[1:]
	if len(args) > 0 && (args[0] == "-h" || args[0] == "--help" || args[0] == "help") {
		printUsage()
		return
	}

	exeDir, _ := os.Executable()
	baseDir := filepath.Dir(exeDir)
	cfgPath := filepath.Join(baseDir, "config.yaml")

	logPath := filepath.Join(baseDir, "tgbot.log")
	rotator, err := botcore.NewRotatingFileWriter(logPath, 5*1024*1024, 1)
	if err == nil {
		log.SetOutput(io.MultiWriter(os.Stdout, rotator))
		defer rotator.Close()
	}

	botcore.CleanExpiredTempDirs(filepath.Join(baseDir, "tmp"), 10*time.Minute)

	app, err := NewApp(cfgPath, baseDir)
	if err != nil {
		log.Fatalf("初始化应用失败: %v", err)
	}

	if len(args) > 0 {
		switch args[0] {
		case "service":
			if len(args) < 2 {
				fmt.Println("用法: ncmm-tgbot service <install|uninstall|start|stop|restart|status>")
				os.Exit(1)
			}
			if err := handleServiceAction(args[1], app); err != nil {
				fmt.Printf("执行服务操作失败: %v\n", err)
				os.Exit(1)
			}
			return
		case "run":
		}
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	sigChan := make(chan os.Signal, 1)
	signal.Notify(sigChan, os.Interrupt, syscall.SIGTERM)

	go func() {
		<-sigChan
		log.Println("[TGBot] 收到退出信号，正在关闭...")
		cancel()
		app.Stop()
	}()

	cfg := app.cm.Get()
	fmt.Println("==================================================")
	fmt.Println("✈️ NCMM Telegram 机器人插件已启动")
	fmt.Printf("🌐 在线配置管理面板: http://%s:%d\n", cfg.Host, cfg.Port)
	fmt.Printf("📢 本地通知中继地址: http://127.0.0.1:%d/notify\n", cfg.Port)
	fmt.Println("==================================================")

	if err := app.Run(ctx); err != nil {
		log.Printf("程序运行退出: %v", err)
	}
}

func printUsage() {
	fmt.Println(`NCMM Telegram 机器人伴生守护插件 (ncmm-tgbot)

使用方式:
  ncmm-tgbot                   前台运行守护进程
  ncmm-tgbot run               同上
  ncmm-tgbot help              查看帮助信息

伴生模式:
  启用插件后随 'ncmm web' 自动启停，默认监听 127.0.0.1:5607，采用纯出站 Long Polling，无需任何公网端口映射。`)
}
