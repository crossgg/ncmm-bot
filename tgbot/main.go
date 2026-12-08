package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	botcore "github.com/crossgg/ncmm-bot/core"
	"github.com/crossgg/ncmm-bot/tgbot/bot"
	"github.com/crossgg/ncmm-bot/tgbot/handler"
	"github.com/crossgg/ncmm-bot/tgbot/server"
	"gopkg.in/yaml.v3"
)

type App struct {
	cm      *ConfigManager
	botCli  *bot.Client
	poller  *bot.Poller
	handler *handler.Handler
	relay   *botcore.NotifyRelay
	srv     *server.Server
	logger  *botcore.ManagedLogger
	baseDir string
	pollCtx context.Context
	mu      sync.Mutex
}

func NewApp(configPath, baseDir string, managedLog *botcore.ManagedLogger) (*App, error) {
	cm := NewConfigManager(configPath)
	cfg, err := cm.Load()
	if err != nil {
		return nil, fmt.Errorf("加载配置失败: %w", err)
	}
	if managedLog != nil {
		managedLog.Apply(cfg.IsLogEnabled(), cfg.LogRetentionDays)
	}

	botCli := bot.NewClient(cfg.BotToken, cfg.APIHost, cfg.Proxy)
	app := &App{
		cm:      cm,
		botCli:  botCli,
		logger:  managedLog,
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
	oldCfg := ha.app.cm.Get()
	newCfg := &Config{
		AutoNotify:         d.AutoNotify,
		BotToken:           d.BotToken,
		AdminChatID:        d.AdminChatID,
		Proxy:              d.Proxy,
		APIHost:            d.APIHost,
		ExecTimeoutMinutes: d.ExecTimeoutMinutes,
		LogEnabled:         oldCfg.LogEnabled,
		LogRetentionDays:   oldCfg.LogRetentionDays,
		Port:               d.Port,
		Host:               d.Host,
		NCMMHome:           d.NCMMHome,
		NCMMExe:            d.NCMMExe,
	}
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
		LogEnabled:         c.LogEnabled,
		LogRetentionDays:   c.LogRetentionDays,
		Port:               c.Port,
		Host:               c.Host,
		NCMMHome:           c.NCMMHome,
		NCMMExe:            c.NCMMExe,
	}
}

func (sa *serverAdapter) Save(d *server.ConfigDTO) error {
	oldCfg := sa.app.cm.Get()
	logEnabled := d.LogEnabled
	if logEnabled == nil {
		logEnabled = oldCfg.LogEnabled
	}
	retentionDays := d.LogRetentionDays
	if retentionDays <= 0 {
		retentionDays = oldCfg.LogRetentionDays
	}
	newCfg := &Config{
		AutoNotify:         d.AutoNotify,
		BotToken:           d.BotToken,
		AdminChatID:        d.AdminChatID,
		Proxy:              d.Proxy,
		APIHost:            d.APIHost,
		ExecTimeoutMinutes: d.ExecTimeoutMinutes,
		LogEnabled:         logEnabled,
		LogRetentionDays:   retentionDays,
		Port:               d.Port,
		Host:               d.Host,
		NCMMHome:           d.NCMMHome,
		NCMMExe:            d.NCMMExe,
	}
	if err := sa.app.cm.Save(newCfg); err != nil {
		return err
	}
	if sa.app.logger != nil {
		sa.app.logger.Apply(newCfg.IsLogEnabled(), newCfg.LogRetentionDays)
	}
	sa.app.botCli.UpdateConfig(newCfg.BotToken, newCfg.APIHost, newCfg.Proxy)
	return nil
}

func (a *App) GetStatus() (bot.Status, string, string) {
	return a.poller.GetStatus()
}

func (a *App) ClearLogs() error {
	if a.logger == nil {
		return nil
	}
	return a.logger.ClearFiles()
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
		if len(botcore.ParseAdminIDs(cfg.AdminChatID)) == 0 {
			log.Printf("[TGBot] ⚠️ 尚未配置管理员 Chat ID，当前将静默忽略所有对话消息；请在 ncmm web 插件中心填写你的纯数字 Chat ID")
		}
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

func readStdinDraftConfig(cfgPath string) Config {
	var cfg Config
	if data, err := os.ReadFile(cfgPath); err == nil {
		_ = yaml.Unmarshal(data, &cfg)
	}
	if fi, err := os.Stdin.Stat(); err == nil && (fi.Mode()&os.ModeCharDevice) == 0 {
		if raw, err := io.ReadAll(io.LimitReader(os.Stdin, 64<<10)); err == nil {
			raw = bytes.TrimSpace(raw)
			if len(raw) > 0 && string(raw) != "{}" {
				var draft Config
				if json.Unmarshal(raw, &draft) == nil {
					var present map[string]json.RawMessage
					_ = json.Unmarshal(raw, &present)
					if _, ok := present["bot_token"]; ok {
						cfg.BotToken = draft.BotToken
					}
					if _, ok := present["admin_chat_id"]; ok {
						cfg.AdminChatID = draft.AdminChatID
					}
					if _, ok := present["proxy"]; ok {
						cfg.Proxy = draft.Proxy
					}
					if _, ok := present["api_host"]; ok {
						cfg.APIHost = draft.APIHost
					}
				}
			}
		}
	}
	return cfg
}

func writeTestJSON(success bool, msg, errStr string) {
	out := map[string]any{"success": success}
	if msg != "" {
		out["message"] = msg
	}
	if errStr != "" {
		out["error"] = errStr
	}
	b, _ := json.Marshal(out)
	fmt.Println(string(b))
}

func runOneShotTest(action, cfgPath string) {
	cfg := readStdinDraftConfig(cfgPath)
	cli := bot.NewClient(cfg.BotToken, cfg.APIHost, cfg.Proxy)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	switch action {
	case "test-connect":
		me, err := cli.GetMe(ctx)
		if err != nil {
			writeTestJSON(false, "", bot.FormatFriendlyError(err))
			return
		}
		extra := ""
		if strings.TrimSpace(cfg.Proxy) != "" {
			extra = "（已通过代理连通）"
		}
		writeTestJSON(true, fmt.Sprintf("连接成功！机器人: @%s (%s)%s", me.Username, me.FirstName, extra), "")

	case "test-notify":
		admins := botcore.ParseAdminIDs(cfg.AdminChatID)
		if len(admins) == 0 {
			writeTestJSON(false, "", "请先填写管理员纯数字 Chat ID（可通过 @userinfobot 获取，不要填 @用户名）")
			return
		}
		for _, id := range admins {
			if strings.HasPrefix(id, "@") {
				writeTestJSON(false, "", fmt.Sprintf("Chat ID 格式错误 (%s)：请填写纯数字 ID（如 5123456789），不能填 @用户名", id))
				return
			}
		}
		adapter := handler.NewTGAdapter(cli)
		payload := botcore.NotifyPayload{
			Title:   "NCMM 测试通知",
			Content: "这是一条来自 NCMM 插件配置页的 Telegram 单项测试消息。收到此消息说明 Bot Token、代理与 Chat ID 链路完全正常！",
			Level:   "success",
			Time:    time.Now().Format("2006-01-02 15:04:05"),
		}
		var errs []string
		for _, id := range admins {
			if err := adapter.SendNotify(ctx, id, payload); err != nil {
				errs = append(errs, fmt.Sprintf("%s: %s", id, bot.FormatFriendlyError(err)))
			}
		}
		if len(errs) > 0 {
			writeTestJSON(false, "", strings.Join(errs, "; "))
			return
		}
		writeTestJSON(true, fmt.Sprintf("测试消息已成功发送至 Telegram（共 %d 位管理员）！", len(admins)), "")
	}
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

	if len(args) > 0 && (args[0] == "test-connect" || args[0] == "test-notify") {
		runOneShotTest(args[0], cfgPath)
		return
	}

	managedLog := botcore.NewManagedLogger(baseDir, "tgbot", botcore.DefaultLogMaxSizeBytes)
	log.SetOutput(managedLog)
	defer managedLog.Close()

	botcore.CleanExpiredTempDirs(filepath.Join(baseDir, "tmp"), 10*time.Minute)

	app, err := NewApp(cfgPath, baseDir, managedLog)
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
