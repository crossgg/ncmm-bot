package bot

import (
	"context"
	"encoding/json"
	"log"
	"strings"
	"sync"
	"time"

	larkcore "github.com/larksuite/oapi-sdk-go/v3/core"
	"github.com/larksuite/oapi-sdk-go/v3/event/dispatcher"
	larkim "github.com/larksuite/oapi-sdk-go/v3/service/im/v1"
	larkws "github.com/larksuite/oapi-sdk-go/v3/ws"
)

type Status string

const (
	StatusDisconnected Status = "disconnected"
	StatusConnecting   Status = "connecting"
	StatusConnected    Status = "connected"
	StatusError        Status = "error"
)

type IncomingEvent struct {
	MessageID string
	SenderID  string
	ChatID    string
	ChatType  string
	MsgType   string
	Text      string
	FileKey   string
	FileName  string
}

type EventHandler func(ctx context.Context, ev *IncomingEvent)

type Gateway struct {
	client  *Client
	handler EventHandler

	mu        sync.RWMutex
	status    Status
	lastError string
	running   bool
	cancel    context.CancelFunc
	wsCli     *larkws.Client

	dedupMu sync.Mutex
	seenAt  map[string]time.Time
}

func NewGateway(client *Client, handler EventHandler) *Gateway {
	return &Gateway{
		client:  client,
		handler: handler,
		status:  StatusDisconnected,
		seenAt:  make(map[string]time.Time),
	}
}

func (g *Gateway) GetStatus() (Status, string) {
	g.mu.RLock()
	defer g.mu.RUnlock()
	return g.status, g.lastError
}

func (g *Gateway) setStatus(s Status, errStr string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.status = s
	g.lastError = errStr
}

func (g *Gateway) markSeen(id string) bool {
	if id == "" {
		return true
	}
	now := time.Now()
	g.dedupMu.Lock()
	defer g.dedupMu.Unlock()
	for k, t := range g.seenAt {
		if now.Sub(t) > time.Hour {
			delete(g.seenAt, k)
		}
	}
	if _, exists := g.seenAt[id]; exists {
		return false
	}
	g.seenAt[id] = now
	return true
}

func (g *Gateway) Start(ctx context.Context) {
	g.mu.Lock()
	if g.running {
		g.mu.Unlock()
		return
	}
	appID, appSecret, _, baseURL := g.client.Credentials()
	if appID == "" || appSecret == "" {
		g.mu.Unlock()
		return
	}

	runCtx, cancel := context.WithCancel(ctx)
	g.cancel = cancel
	g.running = true
	g.status = StatusConnecting
	g.lastError = ""

	evDispatcher := dispatcher.NewEventDispatcher("", "").
		OnP2MessageReceiveV1(func(cbCtx context.Context, event *larkim.P2MessageReceiveV1) error {
			g.handleMessageEvent(runCtx, event)
			return nil
		})

	wsCli := larkws.NewClient(
		appID,
		appSecret,
		larkws.WithEventHandler(evDispatcher),
		larkws.WithDomain(baseURL),
		larkws.WithAutoReconnect(true),
		larkws.WithLogLevel(larkcore.LogLevelWarn),
		larkws.WithOnReady(func() {
			log.Printf("[Feishu-WS] 飞书官方长连接建立成功！(%s)", baseURL)
			g.setStatus(StatusConnected, "")
		}),
		larkws.WithOnReconnecting(func() {
			log.Printf("[Feishu-WS] 飞书长连接正在重连...")
			g.setStatus(StatusConnecting, "")
		}),
		larkws.WithOnReconnected(func() {
			log.Printf("[Feishu-WS] 飞书长连接重连成功！")
			g.setStatus(StatusConnected, "")
		}),
		larkws.WithOnDisconnected(func() {
			log.Printf("[Feishu-WS] 飞书长连接已断开")
			g.setStatus(StatusDisconnected, "")
		}),
		larkws.WithOnError(func(err error) {
			if err != nil {
				log.Printf("[Feishu-WS] 飞书长连接错误: %v", err)
				g.setStatus(StatusError, err.Error())
			}
		}),
	)
	g.wsCli = wsCli
	g.mu.Unlock()

	go func() {
		if err := wsCli.Start(runCtx); err != nil && runCtx.Err() == nil {
			log.Printf("[Feishu-WS] 长连接退出: %v", err)
			g.setStatus(StatusError, err.Error())
		}
		g.mu.Lock()
		g.running = false
		g.mu.Unlock()
	}()
}

func (g *Gateway) Stop() {
	g.mu.Lock()
	cancel := g.cancel
	wsCli := g.wsCli
	g.cancel = nil
	g.wsCli = nil
	g.running = false
	g.status = StatusDisconnected
	g.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	if wsCli != nil {
		wsCli.Close()
	}
}

func (g *Gateway) handleMessageEvent(ctx context.Context, event *larkim.P2MessageReceiveV1) {
	if event == nil || event.Event == nil || event.Event.Message == nil || event.Event.Sender == nil {
		return
	}
	// 忽略机器人自己发出的消息
	if event.Event.Sender.SenderType != nil && !strings.EqualFold(*event.Event.Sender.SenderType, "user") {
		return
	}

	msg := event.Event.Message
	msgID := deref(msg.MessageId)
	if !g.markSeen(msgID) {
		return
	}

	var senderOpenID string
	if event.Event.Sender.SenderId != nil {
		senderOpenID = deref(event.Event.Sender.SenderId.OpenId)
	}
	chatID := deref(msg.ChatId)
	chatType := deref(msg.ChatType)
	msgType := deref(msg.MessageType)
	rawContent := deref(msg.Content)

	ev := &IncomingEvent{
		MessageID: msgID,
		SenderID:  senderOpenID,
		ChatID:    chatID,
		ChatType:  chatType,
		MsgType:   msgType,
	}

	switch msgType {
	case "text":
		var body struct {
			Text string `json:"text"`
		}
		if json.Unmarshal([]byte(rawContent), &body) == nil {
			ev.Text = strings.TrimSpace(body.Text)
		}
	case "file":
		var body struct {
			FileKey  string `json:"file_key"`
			FileName string `json:"file_name"`
		}
		if json.Unmarshal([]byte(rawContent), &body) == nil {
			ev.FileKey = body.FileKey
			ev.FileName = body.FileName
		}
	case "post":
		ev.Text = extractPostPlainText(rawContent)
	default:
		return
	}

	if g.handler != nil {
		go g.handler(ctx, ev)
	}
}

func extractPostPlainText(raw string) string {
	var body struct {
		Content [][]struct {
			Tag  string `json:"tag"`
			Text string `json:"text"`
		} `json:"content"`
	}
	if json.Unmarshal([]byte(raw), &body) != nil {
		return ""
	}
	var sb strings.Builder
	for _, line := range body.Content {
		for _, elem := range line {
			if elem.Text != "" {
				sb.WriteString(elem.Text)
			}
		}
		sb.WriteString("\n")
	}
	return strings.TrimSpace(sb.String())
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}
