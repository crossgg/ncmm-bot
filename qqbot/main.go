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
	"github.com/crossgg/ncmm-bot/qqbot/bot"
	"github.com/crossgg/ncmm-bot/qqbot/handler"
	"github.com/crossgg/ncmm-bot/qqbot/server"
	"gopkg.in/yaml.v3"
)

type App struct {
	cm      *ConfigManager
	botCli  *bot.Client
	gw      *bot.GatewayManager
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

	botCli := bot.NewClient(cfg.AppID, cfg.ClientSecret)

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

	gw := bot.NewGatewayManager(botCli, h.HandleMessage)
	app.gw = gw

	sAdapter := &serverAdapter{app: app}
	srv := server.NewServer(sAdapter, botCli, app, relay)
	app.srv = srv

	return app, nil
}

type handlerAdapter struct {
	app *App
}

func (ha *handlerAdapter) Get() handler.ConfigData {
	c := ha.app.cm.Get()
	return handler.ConfigData{
		AutoNotify:         c.AutoNotify,
		AppID:              c.AppID,
		ClientSecret:       c.ClientSecret,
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
		AppID:              d.AppID,
		ClientSecret:       d.ClientSecret,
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
	if oldCfg.AppID != newCfg.AppID || oldCfg.ClientSecret != newCfg.ClientSecret {
		ha.app.botCli.UpdateCredentials(newCfg.AppID, newCfg.ClientSecret)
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
		AppID:              c.AppID,
		ClientSecret:       c.ClientSecret,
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
		AppID:              d.AppID,
		ClientSecret:       d.ClientSecret,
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
	sa.app.botCli.UpdateCredentials(newCfg.AppID, newCfg.ClientSecret)
	return nil
}

func (a *App) GetStatus() (bot.GatewayStatus, string) {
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
	if cfg.AppID != "" && cfg.ClientSecret != "" {
		log.Println("[QQBot] 重新启动 QQ 网关连接...")
		a.gw.Start(a.gwCtx)
	}
}

func (a *App) Run(ctx context.Context) error {
	a.mu.Lock()
	a.gwCtx = ctx
	a.mu.Unlock()

	cfg := a.cm.Get()
	if cfg.AppID != "" && cfg.ClientSecret != "" {
		log.Println("[QQBot] 启动 QQ 机器人 WebSocket 长连接网关...")
		a.gw.Start(ctx)
	} else {
		log.Printf("[QQBot] ⚠️ 尚未配置 QQ 机器人凭证 (AppID / ClientSecret)，请访问 Web 面板进行在线配置: http://%s:%d", cfg.Host, cfg.Port)
	}

	return a.srv.Start(ctx)
}

func (a *App) Stop() {
	a.gw.Stop()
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
					if _, ok := present["app_id"]; ok {
						cfg.AppID = draft.AppID
					}
					if _, ok := present["client_secret"]; ok {
						cfg.ClientSecret = draft.ClientSecret
					}
					if _, ok := present["admin_openid"]; ok {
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
	cli := bot.NewClient(cfg.AppID, cfg.ClientSecret)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	switch action {
	case "test-connect":
		if _, err := cli.TestCredentials(ctx); err != nil {
			writeTestJSON(false, "", err.Error())
			return
		}
		writeTestJSON(true, "凭证校验通过，成功连接腾讯 QQ 开放平台网关（不消耗推送额度）！", "")

	case "test-notify":
		admins := botcore.ParseAdminIDs(cfg.AdminOpenID)
		if len(admins) == 0 {
			writeTestJSON(false, "", "请先填写管理员 OpenID（或在 QQ 私聊机器人发送 /myid / /bind 获取）")
			return
		}
		adapter := handler.NewQQAdapter(cli)
		payload := botcore.NotifyPayload{
			Title:   "NCMM 测试通知",
			Content: "这是一条来自 NCMM 插件配置页的 QQ 单项测试推送消息。收到此消息说明通知链路工作完全正常！",
			Level:   "success",
			Time:    time.Now().Format("2006-01-02 15:04:05"),
		}
		var errs []string
		for _, id := range admins {
			if err := adapter.SendNotify(ctx, id, payload); err != nil {
				errs = append(errs, fmt.Sprintf("%s: %v", id, err))
			}
		}
		if len(errs) > 0 {
			writeTestJSON(false, "", strings.Join(errs, "; "))
			return
		}
		writeTestJSON(true, fmt.Sprintf("测试消息已成功发送至 QQ 私聊（共 %d 位管理员）！", len(admins)), "")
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

	managedLog := botcore.NewManagedLogger(baseDir, "qqbot", botcore.DefaultLogMaxSizeBytes)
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
				fmt.Println("用法: ncmm-qqbot service <install|uninstall|start|stop|restart|status>")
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
		log.Println("[QQBot] 收到退出信号，正在关闭...")
		cancel()
		app.Stop()
	}()

	cfg := app.cm.Get()
	fmt.Println("==================================================")
	fmt.Println("🤖 NCMM QQ 机器人插件已启动")
	fmt.Printf("🌐 在线配置管理面板: http://%s:%d\n", cfg.Host, cfg.Port)
	fmt.Printf("📢 本地通知中继地址: http://127.0.0.1:%d/notify\n", cfg.Port)
	fmt.Println("💡 提示: 初次使用请在 ncmm web 插件中心或上方 Web 地址填写 AppID/密钥")
	fmt.Println("==================================================")

	if err := app.Run(ctx); err != nil {
		log.Printf("程序运行退出: %v", err)
	}
}

func printUsage() {
	fmt.Println(`NCMM QQ 机器人伴生守护插件 (ncmm-qqbot)

使用方式:
  ncmm-qqbot                   前台运行守护进程并输出实时日志
  ncmm-qqbot run               同上
  ncmm-qqbot help              查看帮助信息

伴生模式:
  安装并启用插件后，当启动 'ncmm web' 时，系统会自动在后台拉起本插件；
  当 'ncmm web' 停止时，本插件也会自动优雅退出，无需注册任何系统开机自启服务！

内部通信:
  默认监听 127.0.0.1:5606，纯本地回环通信，在 Docker 和宿主机上均无需对外暴露或映射端口。`)
}
