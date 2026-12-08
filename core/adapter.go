package botcore

import "context"

// IncomingMessage 表示从任意聊天平台收到的统一消息事件。
type IncomingMessage struct {
	MessageID     string
	SenderID      string // QQ OpenID / Telegram ChatID / Feishu OpenID
	ChatID        string // 可选会话 ID（如飞书 oc_xxx 对话 ID），用于同时兼容用户 ID 与对话 ID 鉴权
	ChatType      string // "private" | "group"，留空按 "private" 处理
	Text          string
	Attachments   []Attachment
	IsCallback    bool   // Telegram 内联按钮回调触发
	EditMessageID string // 若非空，支持原地编辑刷新（如 Telegram 刷新日志）
}

// AuthPolicy 描述各聊天平台在未绑定管理员或非管理员发消息时的差异化安全策略。
type AuthPolicy struct {
	AllowUnboundChat         bool // 未配置管理员 ID 时是否允许直接私聊对话（飞书启用）
	AutoBindOnFirstMessage   bool // 首次私聊若未配置管理员，是否自动记住发送者用于接收后续通知（飞书启用）
	AllowBindCommand         bool // 是否允许通过 /bind 命令绑定首个管理员（QQ 启用，Telegram 禁用）
	SilentIgnoreUnauthorized bool // 未配置管理员或非管理员发消息时是否完全静默忽略（Telegram 启用）
}

// Attachment 表示用户发送的文件附件（如包含 Cookie 的 .txt/.json 文件）。
type Attachment struct {
	Filename string
	Size     int64
	URL      string
	Download func(ctx context.Context) ([]byte, error)
}

// QRCodePrompt 表示扫码登录提示信息。
type QRCodePrompt struct {
	AuthURL    string
	ImageBytes []byte
	TargetDesc string
}

// NotifyPayload 表示宿主推送给插件 /notify 接口的通知内容。
type NotifyPayload struct {
	Title   string `json:"title"`
	Content string `json:"content"`
	Level   string `json:"level"`
	Time    string `json:"time"`
	Host    string `json:"host"`
	Msg     string `json:"msg"`
	Text    string `json:"text"`
}

// ReplyOptions 提供给平台适配器的可选渲染提示。
type ReplyOptions struct {
	ReplyToID     string
	EditMessageID string
	Kind          string // "text" | "help" | "log" | "status" | "exec_done" | "notify" | "login" | "phone"
	Level         string // "info" | "success" | "warn" | "error"
	Title         string
	TaskRunning   bool
}

// BotAdapter 由各聊天平台插件实现（QQ / Telegram / 飞书）。
type BotAdapter interface {
	// PlatformName 返回平台显示名称，例如 "QQ"、"Telegram"、"飞书"。
	PlatformName() string
	// IDLabel 返回用户标识名称，例如 "OpenID"、"Chat ID"、"Open ID"。
	IDLabel() string
	// SupportsFileTip 返回是否需要在帮助中特别强调发文件避开文本风控（QQ 平台为 true）。
	EmphasizeFileUpload() bool
	// AuthPolicy 返回当前平台的鉴权与绑定策略。
	AuthPolicy() AuthPolicy
	// SendMessage 发送文本或带平台样式的消息。
	SendMessage(ctx context.Context, targetID, text string, opts ReplyOptions) error
	// SendQRCode 发送扫码授权链接（TG / 飞书可附带二维码图片与快捷按钮，QQ 仅发链接）。
	SendQRCode(ctx context.Context, targetID string, qr QRCodePrompt, replyToID string) error
	// SendNotify 推送来自宿主 /notify 的通知消息（飞书可渲染彩色卡片，TG 可发 HTML）。
	SendNotify(ctx context.Context, targetID string, payload NotifyPayload) error
}

// HostConfig 为核心指令处理器所需的宿主及安全配置。
type HostConfig struct {
	AdminIDs           string
	NCMMHome           string
	NCMMExe            string
	ExecTimeoutMinutes int
	TmpDir             string
}

// ConfigStore 提供读写宿主配置与管理员绑定的抽象。
type ConfigStore interface {
	GetHostConfig() HostConfig
	SaveAdminIDs(adminIDs string) error
}
