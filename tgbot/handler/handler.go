package handler

import (
	"context"
	"fmt"
	"html"
	"strconv"
	"strings"

	botcore "github.com/crossgg/ncmm-bot/core"
	"github.com/crossgg/ncmm-bot/tgbot/bot"
)

type ConfigGetter interface {
	Get() ConfigData
	Save(*ConfigData) error
}

type ConfigData struct {
	AutoNotify         *bool
	BotToken           string
	AdminChatID        string
	Proxy              string
	APIHost            string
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
		AdminIDs:           c.AdminChatID,
		NCMMHome:           c.NCMMHome,
		NCMMExe:            c.NCMMExe,
		ExecTimeoutMinutes: c.ExecTimeoutMinutes,
		TmpDir:             c.TmpDir,
	}
}

func (b *configStoreBridge) SaveAdminIDs(adminIDs string) error {
	c := b.getter.Get()
	c.AdminChatID = adminIDs
	return b.getter.Save(&c)
}

// TGAdapter 实现 botcore.BotAdapter，提供 Telegram 专属快捷按钮、二维码图片发送与 HTML 通知排版。
type TGAdapter struct {
	client *bot.Client
}

func NewTGAdapter(client *bot.Client) *TGAdapter {
	return &TGAdapter{client: client}
}

func (a *TGAdapter) PlatformName() string      { return "Telegram" }
func (a *TGAdapter) IDLabel() string           { return "Chat ID" }
func (a *TGAdapter) EmphasizeFileUpload() bool { return false }
func (a *TGAdapter) AuthPolicy() botcore.AuthPolicy {
	return botcore.AuthPolicy{
		AllowUnboundChat:         false,
		AutoBindOnFirstMessage:   false,
		AllowBindCommand:         false,
		SilentIgnoreUnauthorized: true,
	}
}

func (a *TGAdapter) SendMessage(ctx context.Context, targetID, text string, opts botcore.ReplyOptions) error {
	markup := buildInlineKeyboard(opts)
	if opts.EditMessageID != "" {
		if err := a.client.EditMessageText(ctx, targetID, opts.EditMessageID, text, "", markup); err == nil {
			return nil
		}
	}
	return a.client.SendMessage(ctx, targetID, text, "", markup, opts.ReplyToID)
}

func (a *TGAdapter) SendQRCode(ctx context.Context, targetID string, qr botcore.QRCodePrompt, replyToID string) error {
	markup := &bot.InlineKeyboardMarkup{
		InlineKeyboard: [][]bot.InlineKeyboardButton{
			{
				{Text: "👉 打开网易云音乐确认授权", URL: qr.AuthURL},
			},
			{
				{Text: "🛑 取消本次登录", CallbackData: "cmd:/cancel"},
			},
		},
	}

	caption := fmt.Sprintf("📱 网易云音乐扫码授权（目标: %s）\n请使用手机扫描上方二维码，或直接点击下方按钮唤起网易云 App 确认登录。\n⏰ 有效时间 5 分钟。", qr.TargetDesc)

	if len(qr.ImageBytes) > 0 {
		if err := a.client.SendPhoto(ctx, targetID, qr.ImageBytes, "qrcode.png", caption, markup, replyToID); err == nil {
			return nil
		}
	}
	return a.client.SendMessage(ctx, targetID, caption+"\n\n"+qr.AuthURL, "", markup, replyToID)
}

func (a *TGAdapter) SendNotify(ctx context.Context, targetID string, payload botcore.NotifyPayload) error {
	botcore.NormalizeNotifyPayload(&payload, "")
	icon := "📢"
	switch strings.ToLower(strings.TrimSpace(payload.Level)) {
	case "error":
		icon = "⚠️"
	case "warn":
		icon = "🔔"
	case "success":
		icon = "✅"
	}
	htmlText := fmt.Sprintf("%s <b>%s</b>\n🕒 <code>%s</code>\n\n%s",
		icon,
		html.EscapeString(payload.Title),
		html.EscapeString(payload.Time),
		html.EscapeString(payload.Content),
	)
	markup := &bot.InlineKeyboardMarkup{
		InlineKeyboard: [][]bot.InlineKeyboardButton{
			{
				{Text: "📊 查看状态", CallbackData: "cmd:/status"},
				{Text: "📄 查看日志", CallbackData: "cmd:/log"},
			},
		},
	}
	return a.client.SendMessage(ctx, targetID, htmlText, "HTML", markup, "")
}

func buildInlineKeyboard(opts botcore.ReplyOptions) *bot.InlineKeyboardMarkup {
	switch opts.Kind {
	case "help":
		return &bot.InlineKeyboardMarkup{
			InlineKeyboard: [][]bot.InlineKeyboardButton{
				{
					{Text: "🚀 全量打卡", CallbackData: "cmd:/run"},
					{Text: "⚡ 快速任务", CallbackData: "cmd:/run fast"},
				},
				{
					{Text: "💰 云贝宝箱/红包雨", CallbackData: "cmd:/yunbei chest,rain"},
					{Text: "🎵 听歌排行", CallbackData: "cmd:/rank"},
				},
				{
					{Text: "📊 查看状态", CallbackData: "cmd:/status"},
					{Text: "📱 扫码登录", CallbackData: "cmd:/login"},
				},
				{
					{Text: "📄 查看日志", CallbackData: "cmd:/log"},
					{Text: "🛑 停止任务", CallbackData: "cmd:/stop"},
				},
			},
		}
	case "status":
		row2 := []bot.InlineKeyboardButton{
			{Text: "📄 查看日志", CallbackData: "cmd:/log"},
			{Text: "🔄 检查更新", CallbackData: "cmd:/update"},
		}
		if opts.TaskRunning {
			row2 = []bot.InlineKeyboardButton{
				{Text: "📄 查看实时日志", CallbackData: "cmd:/log"},
				{Text: "🛑 停止任务", CallbackData: "cmd:/stop"},
			}
		}
		return &bot.InlineKeyboardMarkup{
			InlineKeyboard: [][]bot.InlineKeyboardButton{
				{
					{Text: "🚀 立即打卡", CallbackData: "cmd:/run"},
					{Text: "💰 云贝任务", CallbackData: "cmd:/yunbei chest,rain"},
				},
				row2,
			},
		}
	case "log":
		if opts.TaskRunning {
			return &bot.InlineKeyboardMarkup{
				InlineKeyboard: [][]bot.InlineKeyboardButton{
					{
						{Text: "🔄 刷新日志", CallbackData: "refresh:/log"},
						{Text: "🛑 停止任务", CallbackData: "cmd:/stop"},
					},
				},
			}
		}
		return &bot.InlineKeyboardMarkup{
			InlineKeyboard: [][]bot.InlineKeyboardButton{
				{
					{Text: "🔄 刷新日志", CallbackData: "refresh:/log"},
					{Text: "📊 查看状态", CallbackData: "cmd:/status"},
				},
			},
		}
	case "exec_done":
		return &bot.InlineKeyboardMarkup{
			InlineKeyboard: [][]bot.InlineKeyboardButton{
				{
					{Text: "📄 查看完整日志", CallbackData: "cmd:/log 30"},
					{Text: "📊 查看状态", CallbackData: "cmd:/status"},
				},
			},
		}
	default:
		return nil
	}
}

type Handler struct {
	client  *bot.Client
	core    *botcore.Handler
	adapter *TGAdapter
	store   botcore.ConfigStore
}

func NewHandler(client *bot.Client, cfgGetter ConfigGetter) *Handler {
	adapter := NewTGAdapter(client)
	store := &configStoreBridge{getter: cfgGetter}
	return &Handler{
		client:  client,
		core:    botcore.NewHandler(adapter, store),
		adapter: adapter,
		store:   store,
	}
}

func (h *Handler) Adapter() *TGAdapter {
	return h.adapter
}

func (h *Handler) ConfigStore() botcore.ConfigStore {
	return h.store
}

func (h *Handler) HandleUpdate(ctx context.Context, upd *bot.Update) {
	if upd == nil {
		return
	}

	if upd.CallbackQuery != nil {
		cb := upd.CallbackQuery
		_ = h.client.AnswerCallbackQuery(ctx, cb.ID, "")
		if cb.Message == nil {
			return
		}
		chatID := strconv.FormatInt(cb.Message.Chat.ID, 10)
		data := strings.TrimSpace(cb.Data)
		var text, editMsgID string
		if strings.HasPrefix(data, "refresh:") {
			text = strings.TrimPrefix(data, "refresh:")
			editMsgID = strconv.FormatInt(cb.Message.MessageID, 10)
		} else if strings.HasPrefix(data, "cmd:") {
			text = strings.TrimPrefix(data, "cmd:")
		} else {
			text = data
		}
		h.core.HandleMessage(ctx, &botcore.IncomingMessage{
			MessageID:     strconv.FormatInt(cb.Message.MessageID, 10),
			SenderID:      chatID,
			ChatType:      cb.Message.Chat.Type,
			Text:          text,
			IsCallback:    true,
			EditMessageID: editMsgID,
		})
		return
	}

	if upd.Message != nil {
		m := upd.Message
		if m.From != nil && m.From.IsBot {
			return
		}
		chatID := strconv.FormatInt(m.Chat.ID, 10)
		text := strings.TrimSpace(m.Text)
		if text == "" {
			text = strings.TrimSpace(m.Caption)
		}

		var atts []botcore.Attachment
		if m.Document != nil && m.Document.FileID != "" {
			fileID := m.Document.FileID
			atts = append(atts, botcore.Attachment{
				Filename: m.Document.FileName,
				Size:     m.Document.FileSize,
				Download: func(dlCtx context.Context) ([]byte, error) {
					return h.client.DownloadFile(dlCtx, fileID)
				},
			})
		}

		h.core.HandleMessage(ctx, &botcore.IncomingMessage{
			MessageID:   strconv.FormatInt(m.MessageID, 10),
			SenderID:    chatID,
			ChatType:    m.Chat.Type,
			Text:        text,
			Attachments: atts,
		})
	}
}
