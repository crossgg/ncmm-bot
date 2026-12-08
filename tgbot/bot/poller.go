package bot

import (
	"context"
	"log"
	"sync"
	"time"
)

type Status string

const (
	StatusDisconnected Status = "disconnected"
	StatusConnecting   Status = "connecting"
	StatusConnected    Status = "connected"
	StatusError        Status = "error"
)

type UpdateHandler func(ctx context.Context, upd *Update)

type Poller struct {
	client  *Client
	handler UpdateHandler

	mu        sync.RWMutex
	status    Status
	lastError string
	botName   string

	cancelFunc context.CancelFunc
	running    bool
}

func NewPoller(client *Client, handler UpdateHandler) *Poller {
	return &Poller{
		client:  client,
		handler: handler,
		status:  StatusDisconnected,
	}
}

func (p *Poller) GetStatus() (Status, string, string) {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.status, p.lastError, p.botName
}

func (p *Poller) setStatus(s Status, errStr, botName string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.status = s
	p.lastError = errStr
	if botName != "" {
		p.botName = botName
	}
}

func (p *Poller) Start(ctx context.Context) {
	p.mu.Lock()
	if p.running {
		p.mu.Unlock()
		return
	}
	runCtx, cancel := context.WithCancel(ctx)
	p.cancelFunc = cancel
	p.running = true
	p.mu.Unlock()

	go p.loop(runCtx)
}

func (p *Poller) Stop() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.cancelFunc != nil {
		p.cancelFunc()
		p.cancelFunc = nil
	}
	p.running = false
	p.status = StatusDisconnected
}

func (p *Poller) loop(ctx context.Context) {
	backoff := 2 * time.Second
	var offset int64

	for {
		select {
		case <-ctx.Done():
			p.setStatus(StatusDisconnected, "", "")
			return
		default:
		}

		p.setStatus(StatusConnecting, "", "")
		meCtx, meCancel := context.WithTimeout(ctx, 15*time.Second)
		me, err := p.client.GetMe(meCtx)
		meCancel()
		if err != nil {
			if ctx.Err() != nil {
				p.setStatus(StatusDisconnected, "", "")
				return
			}
			log.Printf("[TGBot-Poller] 校验 Bot Token 失败: %v，%s 后重试...", err, backoff)
			p.setStatus(StatusError, err.Error(), "")
			select {
			case <-ctx.Done():
				return
			case <-time.After(backoff):
			}
			if backoff < 30*time.Second {
				backoff *= 2
			}
			continue
		}

		display := me.FirstName
		if me.Username != "" {
			display = "@" + me.Username
		}
		p.setStatus(StatusConnected, "", display)
		backoff = 2 * time.Second
		log.Printf("[TGBot-Poller] Telegram 机器人已就绪: %s (id=%d)", display, me.ID)

		// 清除可能残留的旧 Webhook，避免 getUpdates 报 409 Conflict
		delCtx, delCancel := context.WithTimeout(ctx, 10*time.Second)
		if err := p.client.DeleteWebhook(delCtx, false); err != nil {
			log.Printf("[TGBot-Poller] 清理旧 Webhook 提示: %v", err)
		}
		delCancel()

		go func() {
			cmdCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			if err := p.client.SetMyCommands(cmdCtx); err != nil {
				log.Printf("[TGBot-Poller] 注册命令菜单失败: %v", err)
			} else {
				log.Printf("[TGBot-Poller] 已自动注册 Telegram / 命令菜单")
			}
		}()

		// 进入 Long Polling 主循环
		for {
			select {
			case <-ctx.Done():
				p.setStatus(StatusDisconnected, "", "")
				return
			default:
			}

			updates, err := p.client.GetUpdates(ctx, offset, 25)
			if err != nil {
				if ctx.Err() != nil {
					p.setStatus(StatusDisconnected, "", "")
					return
				}
				log.Printf("[TGBot-Poller] 拉取消息失败: %v，%s 后重连...", err, backoff)
				p.setStatus(StatusError, err.Error(), "")
				select {
				case <-ctx.Done():
					return
				case <-time.After(backoff):
				}
				if backoff < 30*time.Second {
					backoff *= 2
				}
				break
			}

			backoff = 2 * time.Second
			p.setStatus(StatusConnected, "", display)
			for i := range updates {
				upd := updates[i]
				if upd.UpdateID >= offset {
					offset = upd.UpdateID + 1
				}
				if p.handler != nil {
					uCopy := upd
					go p.handler(ctx, &uCopy)
				}
			}
		}
	}
}
