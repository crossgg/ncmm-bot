package main

import (
	"context"
	"fmt"
	"log"

	"github.com/kardianos/service"
)

type program struct {
	app        *App
	cancelFunc context.CancelFunc
}

func (p *program) Start(s service.Service) error {
	ctx, cancel := context.WithCancel(context.Background())
	p.cancelFunc = cancel
	go func() {
		if err := p.app.Run(ctx); err != nil {
			log.Printf("[TGBot-Service] 运行退出: %v", err)
		}
	}()
	return nil
}

func (p *program) Stop(s service.Service) error {
	if p.cancelFunc != nil {
		p.cancelFunc()
	}
	p.app.Stop()
	return nil
}

func handleServiceAction(action string, app *App) error {
	svcConfig := &service.Config{
		Name:        "ncmm-tgbot",
		DisplayName: "NCMM Telegram 机器人后台服务",
		Description: "网易云音乐打卡助手 Telegram 机器人长轮询与通知中继后台守护服务",
		Arguments:   []string{"run"},
	}
	svc, err := service.New(&program{app: app}, svcConfig)
	if err != nil {
		return fmt.Errorf("创建服务对象失败: %w", err)
	}

	switch action {
	case "install":
		return svc.Install()
	case "uninstall", "remove":
		return svc.Uninstall()
	case "start":
		return svc.Start()
	case "stop":
		return svc.Stop()
	case "restart":
		_ = svc.Stop()
		return svc.Start()
	case "status":
		status, err := svc.Status()
		if err != nil {
			return err
		}
		fmt.Printf("服务状态: %v\n", status)
		return nil
	default:
		return fmt.Errorf("未知服务指令 %q", action)
	}
}
