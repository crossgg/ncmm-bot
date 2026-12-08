package handler

import (
	"context"
	"log"
	"strings"
	"time"

	botcore "github.com/crossgg/ncmm-bot/core"
	"github.com/crossgg/ncmm-bot/feishu/bot"
)

type ConfigGetter interface {
	Get() ConfigData
	Save(*ConfigData) error
}

type ConfigData struct {
	AutoNotify         *bool
	Domain             string
	AppID              string
	AppSecret          string
	AdminOpenID        string
	ExecTimeoutMinutes int
	Port               int
	Host               string
	NCMMHome           string
	NCMMExe            string
	TmpDir             string
}

type configStoreBridge struct {
	getter ConfigGetter
}

func (b *configStoreBridge) GetHostConfig() botcore.HostConfig {
	c := b.getter.Get()
	return botcore.HostConfig{
		AdminIDs:           c.AdminOpenID,
		NCMMHome:           c.NCMMHome,
		NCMMExe:            c.NCMMExe,
		ExecTimeoutMinutes: c.ExecTimeoutMinutes,
		TmpDir:             c.TmpDir,
	}
}

func (b *configStoreBridge) SaveAdminIDs(adminIDs string) error {
	c := b.getter.Get()
	c.AdminOpenID = adminIDs
	return b.getter.Save(&c)
}

// FeishuAdapter 实现 botcore.BotAdapter，通知与扫码采用飞书彩色交互卡片，日志采用简洁纯文本便于复制。
type FeishuAdapter struct {
	client *bot.Client
}

func NewFeishuAdapter(client *bot.Client) *FeishuAdapter {
	return &FeishuAdapter{client: client}
}

func (a *FeishuAdapter) PlatformName() string      { return "飞书" }
func (a *FeishuAdapter) IDLabel() string           { return "Open ID" }
func (a *FeishuAdapter) EmphasizeFileUpload() bool { return false }
func (a *FeishuAdapter) AuthPolicy() botcore.AuthPolicy {
	return botcore.AuthPolicy{
		AllowUnboundChat:         true,
		AutoBindOnFirstMessage:   true,
		AllowBindCommand:         false,
		SilentIgnoreUnauthorized: false,
	}
}

func (a *FeishuAdapter) SendMessage(ctx context.Context, targetID, text string, opts botcore.ReplyOptions) error {
	// /log 日志与普通短提示走纯文本（方便手机/电脑直接长按复制）
	// 帮助菜单、状态总览、任务完成报告、登录成功结果等带标题的场景走飞书彩色卡片
	useCard := opts.Title != "" && opts.Kind != "log" && opts.Kind != "text"
	if useCard {
		cardJSON := bot.BuildInfoCard(opts.Title, time.Now().Format("15:04:05"), text, opts.Level)
		if err := a.client.SendCard(ctx, targetID, cardJSON); err == nil {
			return nil
		}
	}
	return a.client.SendText(ctx, targetID, text)
}

func (a *FeishuAdapter) SendQRCode(ctx context.Context, targetID string, qr botcore.QRCodePrompt, replyToID string) error {
	var imageKey string
	if len(qr.ImageBytes) > 0 {
		key, err := a.client.UploadImage(ctx, qr.ImageBytes)
		if err != nil {
			log.Printf("[Feishu-Handler] 上传二维码图片失败，将发送无图授权卡片: %v", err)
		} else {
			imageKey = key
		}
	}
	cardJSON := bot.BuildQRCodeCard(qr.TargetDesc, qr.AuthURL, imageKey)
	return a.client.SendCard(ctx, targetID, cardJSON)
}

func (a *FeishuAdapter) SendNotify(ctx context.Context, targetID string, payload botcore.NotifyPayload) error {
	botcore.NormalizeNotifyPayload(&payload, "")
	icon := "📢 "
	switch strings.ToLower(strings.TrimSpace(payload.Level)) {
	case "error":
		icon = "⚠️ "
	case "warn":
		icon = "🔔 "
	case "success":
		icon = "✅ "
	}
	cardJSON := bot.BuildInfoCard(icon+payload.Title, payload.Time, payload.Content, payload.Level)
	if err := a.client.SendCard(ctx, targetID, cardJSON); err != nil {
		// 卡片失败时回退纯文本，确保告警不漏发
		return a.client.SendText(ctx, targetID, botcore.FormatNotifyText(payload))
	}
	return nil
}

type Handler struct {
	client  *bot.Client
	core    *botcore.Handler
	adapter *FeishuAdapter
	store   botcore.ConfigStore
}

func NewHandler(client *bot.Client, cfgGetter ConfigGetter) *Handler {
	adapter := NewFeishuAdapter(client)
	store := &configStoreBridge{getter: cfgGetter}
	return &Handler{
		client:  client,
		core:    botcore.NewHandler(adapter, store),
		adapter: adapter,
		store:   store,
	}
}

func (h *Handler) Adapter() *FeishuAdapter {
	return h.adapter
}

func (h *Handler) ConfigStore() botcore.ConfigStore {
	return h.store
}

func (h *Handler) HandleEvent(ctx context.Context, ev *bot.IncomingEvent) {
	if ev == nil {
		return
	}
	var atts []botcore.Attachment
	if ev.MsgType == "file" && ev.FileKey != "" {
		msgID := ev.MessageID
		fileKey := ev.FileKey
		atts = append(atts, botcore.Attachment{
			Filename: ev.FileName,
			Download: func(dlCtx context.Context) ([]byte, error) {
				return h.client.DownloadMessageFile(dlCtx, msgID, fileKey)
			},
		})
	}
	h.core.HandleMessage(ctx, &botcore.IncomingMessage{
		MessageID:   ev.MessageID,
		SenderID:    ev.SenderID,
		ChatID:      ev.ChatID,
		ChatType:    ev.ChatType,
		Text:        ev.Text,
		Attachments: atts,
	})
}
