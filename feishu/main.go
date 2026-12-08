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
	"github.com/crossgg/ncmm-bot/feishu/bot"
	"github.com/crossgg/ncmm-bot/feishu/handler"
	"github.com/crossgg/ncmm-bot/feishu/server"
	"gopkg.in/yaml.v3"
)

type App struct {
	cm      *ConfigManager
	botCli  *bot.Client
	gw      *bot.Gateway
	handler *handler.Handler
	relay   *botcore.NotifyRelay
	srv     *server.Server
	logger  *botcore.ManagedLogger
	baseDir string
	gwCtx   context.Context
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

	botCli := bot.NewClient(cfg.AppID, cfg.AppSecret, cfg.Domain)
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

	gw := bot.NewGateway(botCli, h.HandleEvent)
	app.gw = gw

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
		Domain:             c.Domain,
		AppID:              c.AppID,
		AppSecret:          c.AppSecret,
		AdminOpenID:        c.AdminOpenID,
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
		Domain:             d.Domain,
		AppID:              d.AppID,
		AppSecret:          d.AppSecret,
		AdminOpenID:        d.AdminOpenID,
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
	if oldCfg.AppID != newCfg.AppID || oldCfg.AppSecret != newCfg.AppSecret || oldCfg.Domain != newCfg.Domain {
		ha.app.botCli.UpdateConfig(newCfg.AppID, newCfg.AppSecret, newCfg.Domain)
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
		Domain:             c.Domain,
		AppID:              c.AppID,
		AppSecret:          c.AppSecret,
		AdminOpenID:        c.AdminOpenID,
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
		Domain:             d.Domain,
		AppID:              d.AppID,
		AppSecret:          d.AppSecret,
		AdminOpenID:        d.AdminOpenID,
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
	sa.app.botCli.UpdateConfig(newCfg.AppID, newCfg.AppSecret, newCfg.Domain)
	return nil
}

func (a *App) GetStatus() (bot.Status, string) {
	return a.gw.GetStatus()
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
	a.gw.Stop()
	cfg := a.cm.Get()
	if cfg.AppID != "" && cfg.AppSecret != "" && a.gwCtx != nil {
		log.Println("[Feishu] 重新建立飞书官方长连接...")
		a.gw.Start(a.gwCtx)
	}
}

func (a *App) Run(ctx context.Context) error {
	a.mu.Lock()
	a.gwCtx = ctx
	a.mu.Unlock()

	cfg := a.cm.Get()
	if cfg.AppID != "" && cfg.AppSecret != "" {
		log.Println("[Feishu] 正在启动飞书机器人官方长连接...")
		a.gw.Start(ctx)
	} else {
		log.Printf("[Feishu] ⚠️ 尚未配置 App ID / App Secret，请在 ncmm web 插件中心或 http://%s:%d 中填写", cfg.Host, cfg.Port)
	}
	return a.srv.Start(ctx)
}

func (a *App) Stop() {
	a.gw.Stop()
}

func readStdinDraftConfig(cfgPath string) Config {
	cfg := Config{Domain: bot.DomainFeishu}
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
					if _, ok := present["domain"]; ok {
						cfg.Domain = draft.Domain
					}
					if _, ok := present["app_id"]; ok {
						cfg.AppID = draft.AppID
					}
					if _, ok := present["app_secret"]; ok {
						cfg.AppSecret = draft.AppSecret
					}
					if _, ok := present["admin_open_id"]; ok {
						cfg.AdminOpenID = draft.AdminOpenID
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
	cli := bot.NewClient(cfg.AppID, cfg.AppSecret, cfg.Domain)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	switch action {
	case "test-connect":
		if err := cli.TestCredentials(ctx); err != nil {
			writeTestJSON(false, "", err.Error())
			return
		}
		_, _, dom, _ := cli.Credentials()
		label := "飞书（国内版）"
		if dom == bot.DomainLark {
			label = "Lark（国际版）"
		}
		writeTestJSON(true, fmt.Sprintf("%s应用凭证校验通过，可以正常连接开放平台！", label), "")

	case "test-notify":
		targets := botcore.ParseAdminIDs(cfg.AdminOpenID)
		if len(targets) == 0 {
			writeTestJSON(false, "", "尚未填写接收 ID：飞书留空时可直接去飞书私聊机器人对话并在首次私聊自动记住你的 Open ID；若要现在测试主动推送，请先填写 Open ID (ou_xxx) 或对话 ID (oc_xxx)")
			return
		}
		adapter := handler.NewFeishuAdapter(cli)
		payload := botcore.NotifyPayload{
			Title:   "NCMM 测试通知",
			Content: "这是一条来自 NCMM 插件配置页的飞书单项测试卡片消息。收到此卡片说明凭证与推送链路完全正常！",
			Level:   "success",
			Time:    time.Now().Format("2006-01-02 15:04:05"),
		}
		var errs []string
		for _, id := range targets {
			if err := adapter.SendNotify(ctx, id, payload); err != nil {
				errs = append(errs, fmt.Sprintf("%s: %v", id, err))
			}
		}
		if len(errs) > 0 {
			writeTestJSON(false, "", strings.Join(errs, "; "))
			return
		}
		writeTestJSON(true, fmt.Sprintf("测试彩色卡片已成功发送至飞书（共 %d 个目标）！", len(targets)), "")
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

	managedLog := botcore.NewManagedLogger(baseDir, "feishu", botcore.DefaultLogMaxSizeBytes)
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
				fmt.Println("用法: ncmm-feishu service <install|uninstall|start|stop|restart|status>")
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
		log.Println("[Feishu] 收到退出信号，正在关闭...")
		cancel()
		app.Stop()
	}()

	cfg := app.cm.Get()
	fmt.Println("==================================================")
	fmt.Println("🐦 NCMM 飞书 / Lark 机器人插件已启动")
	fmt.Printf("🌐 在线配置管理面板: http://%s:%d\n", cfg.Host, cfg.Port)
	fmt.Printf("📢 本地通知中继地址: http://127.0.0.1:%d/notify\n", cfg.Port)
	fmt.Println("==================================================")

	if err := app.Run(ctx); err != nil {
		log.Printf("程序运行退出: %v", err)
	}
}

func printUsage() {
	fmt.Println(`NCMM 飞书 / Lark 机器人伴生守护插件 (ncmm-feishu)

使用方式:
  ncmm-feishu                  前台运行守护进程
  ncmm-feishu run              同上
  ncmm-feishu help             查看帮助信息

伴生模式:
  启用插件后随 'ncmm web' 自动启停，默认监听 127.0.0.1:5608，采用飞书官方长连接模式，无需公网 IP 或端口映射。`)
}
