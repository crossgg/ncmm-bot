package handler

import (
	"context"
	"fmt"
	"log"
	"time"

	botcore "github.com/crossgg/ncmm-bot/core"
	"github.com/crossgg/ncmm-bot/qqbot/bot"
)

type ConfigGetter interface {
	Get() ConfigData
	Save(*ConfigData) error
}

type ConfigData struct {
	AutoNotify         *bool
	AppID              string
	ClientSecret       string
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

// QQAdapter 将 QQ 官方机器人 API v2 适配为 botcore.BotAdapter。
type QQAdapter struct {
	client *bot.Client
}

func NewQQAdapter(client *bot.Client) *QQAdapter {
	return &QQAdapter{client: client}
}

func (a *QQAdapter) PlatformName() string      { return "QQ" }
func (a *QQAdapter) IDLabel() string           { return "OpenID" }
func (a *QQAdapter) EmphasizeFileUpload() bool { return true }
func (a *QQAdapter) AuthPolicy() botcore.AuthPolicy {
	return botcore.AuthPolicy{
		AllowUnboundChat:         false,
		AutoBindOnFirstMessage:   false,
		AllowBindCommand:         true,
		SilentIgnoreUnauthorized: false,
	}
}

func (a *QQAdapter) SendMessage(ctx context.Context, targetID, text string, opts botcore.ReplyOptions) error {
	resp, err := a.client.SendC2CMessage(ctx, targetID, text, opts.ReplyToID)
	if err != nil {
		return err
	}
	if resp != nil {
		log.Printf("[QQBot-Handler] 发送消息给 %s 成功 (msgID=%s, respID=%s)", targetID, opts.ReplyToID, resp.ID)
	}
	return nil
}

// SendQRCode 在 QQ 平台仅发送完整授权链接（保留 chainId，不发送二维码图片）。
func (a *QQAdapter) SendQRCode(ctx context.Context, targetID string, qr botcore.QRCodePrompt, replyToID string) error {
	hintMsg := fmt.Sprintf("👉 请使用手机点击以下授权链接完成登录（目标: %s）：\n%s\n\n⏰ 有效时间 5 分钟，在手机网易云音乐确认授权后将自动更新并绑定凭据；回复 /cancel 可随时取消。",
		qr.TargetDesc, qr.AuthURL)
	return a.SendMessage(ctx, targetID, hintMsg, botcore.ReplyOptions{ReplyToID: replyToID, Kind: "login"})
}

func (a *QQAdapter) SendNotify(ctx context.Context, targetID string, payload botcore.NotifyPayload) error {
	text := botcore.FormatNotifyText(payload)
	_, err := a.client.SendC2CMessage(ctx, targetID, text, "")
	return err
}

// Handler 封装基于 botcore.Handler 的 QQ 机器人消息处理器。
type Handler struct {
	core    *botcore.Handler
	adapter *QQAdapter
	store   botcore.ConfigStore
}

func NewHandler(client *bot.Client, cfgGetter ConfigGetter) *Handler {
	adapter := NewQQAdapter(client)
	store := &configStoreBridge{getter: cfgGetter}
	return &Handler{
		core:    botcore.NewHandler(adapter, store),
		adapter: adapter,
		store:   store,
	}
}

func (h *Handler) Adapter() *QQAdapter {
	return h.adapter
}

func (h *Handler) ConfigStore() botcore.ConfigStore {
	return h.store
}

func (h *Handler) HandleMessage(ctx context.Context, msg *bot.C2CMessage) {
	if msg == nil {
		return
	}
	atts := make([]botcore.Attachment, 0, len(msg.Attachments))
	for _, a := range msg.Attachments {
		atts = append(atts, botcore.Attachment{
			Filename: a.Filename,
			Size:     a.Size,
			URL:      a.URL,
		})
	}
	h.core.HandleMessage(ctx, &botcore.IncomingMessage{
		MessageID:   msg.ID,
		SenderID:    msg.Author.UserOpenID,
		ChatType:    "private",
		Text:        msg.Content,
		Attachments: atts,
	})
}

// CleanExpiredTempDirs 保留兼容导出，委托至 botcore。
func CleanExpiredTempDirs(tmpBase string, maxAge time.Duration) {
	botcore.CleanExpiredTempDirs(tmpBase, maxAge)
}
