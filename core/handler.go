package botcore

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"gopkg.in/yaml.v3"
)

const ErrNoNcmmExe = "❌ 未检测到 ncmm 可执行程序：\n• 请在 WebUI 插件面板或配置文件中填写 ncmm_exe 绝对路径（如 D:\\ncmm\\ncmm.exe 或 /usr/local/bin/ncmm）；\n• 或确保将 ncmm 加入系统 PATH 环境变量后重启服务。"

type PhoneLoginSession struct {
	SenderID    string
	Cellphone   string
	CountryCode int64
	Mode        string // "ios" (默认免滑块) | "pc"
	Target      string // "main" 或自定义文件名如 "fan1.json"
	Captcha     string // 缓存验证码供 pc 模式 8860 新昵称注册使用
	Step        int    // 0: 等待输入验证码, 1: 等待输入新昵称 (8860)
	CreatedAt   time.Time
	ExpiresAt   time.Time
}

type safeBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (s *safeBuffer) Write(p []byte) (n int, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.buf.Write(p)
}

func (s *safeBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.buf.String()
}

type ExecRecord struct {
	Command       string
	Args          []string
	StartTime     time.Time
	EndTime       time.Time
	Duration      time.Duration
	IsRunning     bool
	StoppedByUser bool
	ExitCode      int
	Output        string
	Err           error
	buf           *safeBuffer
	cancel        context.CancelFunc
}

type LoginJSONResult struct {
	UID         int64  `json:"uid"`
	Nickname    string `json:"nickname"`
	AvatarURL   string `json:"avatarUrl"`
	CookiePath  string `json:"cookiePath"`
	AccountPath string `json:"accountPath"`
	Main        bool   `json:"main"`
}

// Handler 是跨 QQ / Telegram / 飞书共享的统一命令处理器。
type Handler struct {
	adapter BotAdapter
	store   ConfigStore

	loginMu     sync.Mutex
	isLogining  bool
	loginCancel context.CancelFunc

	phoneMu       sync.RWMutex
	phoneSessions map[string]*PhoneLoginSession

	execMu     sync.Mutex
	activeExec *ExecRecord
	lastExec   *ExecRecord
}

func NewHandler(adapter BotAdapter, store ConfigStore) *Handler {
	return &Handler{
		adapter:       adapter,
		store:         store,
		phoneSessions: make(map[string]*PhoneLoginSession),
	}
}

func (h *Handler) reply(ctx context.Context, targetID, text string, opts ReplyOptions) {
	sendCtx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if err := h.adapter.SendMessage(sendCtx, targetID, text, opts); err != nil {
		log.Printf("[%s-Handler] 发送消息给 %s 失败: %v", h.adapter.PlatformName(), targetID, err)
	}
}

func (h *Handler) replyText(ctx context.Context, targetID, text, replyToID string) {
	h.reply(ctx, targetID, text, ReplyOptions{ReplyToID: replyToID, Kind: "text"})
}

// HandleMessage 统一路由所有聊天平台传入的私聊消息与附件。
func (h *Handler) HandleMessage(ctx context.Context, msg *IncomingMessage) {
	if msg == nil {
		return
	}
	if msg.ChatType != "" && !strings.EqualFold(msg.ChatType, "private") && !strings.EqualFold(msg.ChatType, "p2p") {
		return
	}

	senderID := strings.TrimSpace(msg.SenderID)
	content := strings.TrimSpace(msg.Text)
	msgID := msg.MessageID
	if senderID == "" {
		return
	}

	// 兼容 Telegram 群/命令后缀如 /status@my_ncmm_bot
	content = stripBotMentionPrefix(content)

	log.Printf("[%s-Handler] 收到用户 %s 消息: %s (msgID=%s, attachments=%d)",
		h.adapter.PlatformName(), senderID, truncateForLog(content, 120), msgID, len(msg.Attachments))

	cfg := h.store.GetHostConfig()
	adminIDs := ParseAdminIDs(cfg.AdminIDs)
	idLabel := h.adapter.IDLabel()
	policy := h.adapter.AuthPolicy()
	chatID := strings.TrimSpace(msg.ChatID)
	isAuthorized := IsAdmin(cfg.AdminIDs, senderID) || (chatID != "" && IsAdmin(cfg.AdminIDs, chatID))
	lower := strings.ToLower(content)

	// 0. 严格静默模式（如 Telegram TG-B）：未配置管理员时完全拒绝对话，不回复任何消息
	if len(adminIDs) == 0 && !policy.AllowUnboundChat && policy.SilentIgnoreUnauthorized {
		log.Printf("[%s-Handler] 未配置管理员 %s，已静默忽略来自 %s 的消息", h.adapter.PlatformName(), idLabel, senderID)
		return
	}
	if len(adminIDs) > 0 && !isAuthorized && policy.SilentIgnoreUnauthorized {
		log.Printf("[%s-Handler] 收到非管理员 %s 的消息，已静默忽略", h.adapter.PlatformName(), senderID)
		return
	}

	// 0.5 私有租户开箱模式（如飞书 飞书-A）：未配置管理员 ID 时直接允许私聊对话，并自动记住默认通知接收人
	autoBoundNotice := false
	if len(adminIDs) == 0 && policy.AllowUnboundChat {
		if policy.AutoBindOnFirstMessage {
			if err := h.store.SaveAdminIDs(senderID); err != nil {
				log.Printf("[%s-Handler] 自动记住默认管理员/推送目标 %s 失败: %v", h.adapter.PlatformName(), senderID, err)
			} else {
				adminIDs = []string{senderID}
				isAuthorized = true
				autoBoundNotice = true
				log.Printf("[%s-Handler] 首次私聊已自动记住 %s (%s) 作为默认管理员与通知接收人", h.adapter.PlatformName(), idLabel, senderID)
			}
		} else {
			isAuthorized = true
		}
	}

	// 1. 查询当前用户 ID
	if lower == "/myid" || lower == "id" || lower == "/id" || lower == "whoami" {
		resp := fmt.Sprintf("你的 %s：\n%s", idLabel, senderID)
		if chatID != "" && chatID != senderID {
			resp += fmt.Sprintf("\n当前对话 ID：\n%s", chatID)
		}
		resp += "\n\n"
		if len(adminIDs) == 0 {
			if policy.AllowBindCommand {
				resp += "⚠️ 当前系统尚未绑定管理员。\n发送 /bind 可将此账号设为管理员，或在 NCMM Web 插件面板中填入该标识。"
			} else {
				resp += "⚠️ 当前系统尚未配置管理员，请在 NCMM Web 插件面板中填入该标识。"
			}
		} else if isAuthorized {
			resp += "✅ 您是当前系统的认证管理员。\n发送 /help 查看所有可用功能指令。"
		} else {
			resp += "🔒 您不是当前系统的管理员。"
		}
		h.replyText(ctx, senderID, resp, msgID)
		return
	}

	// 2. 绑定首个管理员（仅在平台启用 AllowBindCommand 时可用，如 QQ；Telegram 已禁用）
	if lower == "/bind" && policy.AllowBindCommand {
		if len(adminIDs) > 0 && !isAuthorized {
			h.replyText(ctx, senderID, fmt.Sprintf("❌ 系统已绑定其他管理员，如需添加多位管理员请在 NCMM Web 插件面板中用逗号追加 %s。", idLabel), msgID)
			return
		}
		if len(adminIDs) == 0 {
			if err := h.store.SaveAdminIDs(senderID); err != nil {
				h.replyText(ctx, senderID, "❌ 绑定管理员失败: "+err.Error(), msgID)
				return
			}
		}
		h.reply(ctx, senderID, fmt.Sprintf("🎉 恭喜！已成功将您的账号绑定为管理员！\n你的 %s：\n%s\n\n发送 /help 查看所有可用功能指令。", idLabel, senderID),
			ReplyOptions{ReplyToID: msgID, Kind: "text", Level: "success", Title: "管理员绑定成功"})
		return
	}

	// 3. 尚未绑定任何管理员且平台不允许无绑定对话时给出引导（如 QQ）
	if len(adminIDs) == 0 && !policy.AllowUnboundChat {
		welcome := fmt.Sprintf("👋 收到您的消息！\n你的 %s：\n%s\n\n⚠️ 当前系统尚未绑定管理员：\n• 发送 /bind 立即绑定当前账号为管理员\n• 或在 NCMM Web 插件面板中直接填入管理员 %s（支持逗号分隔多位管理员）",
			idLabel, senderID, idLabel)
		h.replyText(ctx, senderID, welcome, msgID)
		return
	}

	// 4. 管理员鉴权
	if !isAuthorized {
		h.replyText(ctx, senderID, fmt.Sprintf("你的 %s：\n%s\n\n🔒 权限不足：当前系统已绑定其他管理员，您无法使用控制功能。\n如需授权此账号，请在 NCMM Web 插件面板的管理员配置中用逗号追加该 %s。", idLabel, senderID, idLabel), msgID)
		return
	}

	if autoBoundNotice {
		notice := fmt.Sprintf("👋 已自动记住当前账号作为默认管理员与定时通知接收人：\n• %s: %s", idLabel, senderID)
		if chatID != "" && chatID != senderID {
			notice += fmt.Sprintf("\n• 对话 ID: %s", chatID)
		}
		notice += "\n后续打卡通知会自动推送到这里；如在多人企业团队使用或需更换/追加多位管理员，可在 NCMM Web 插件配置页修改。"
		h.reply(ctx, senderID, notice, ReplyOptions{ReplyToID: msgID, Kind: "text", Level: "success", Title: "已自动关联通知账号"})
	}

	// 5. 优先处理正在进行的手机验证码登录多轮交互
	if len(msg.Attachments) == 0 && h.processPhoneSessionInput(ctx, senderID, msgID, content) {
		return
	}

	// 6. 优先处理文件附件（如 .txt / .json Cookie 文件）
	if len(msg.Attachments) > 0 {
		h.handleAttachments(ctx, senderID, msgID, msg.Attachments)
		return
	}

	// 7. 指令路由
	switch {
	case lower == "/start" || lower == "/help" || lower == "help" || lower == "帮助" || lower == "/菜单" || lower == "/menu":
		h.handleHelp(ctx, senderID, msgID)

	case lower == "/status" || strings.HasPrefix(lower, "/status ") || lower == "/info" || lower == "状态":
		h.handleStatus(ctx, senderID, msgID)

	case strings.HasPrefix(lower, "/login phone") || lower == "/phone" || strings.HasPrefix(lower, "/phone "):
		h.handlePhoneLogin(ctx, senderID, msgID, content)

	case lower == "/cancel" || lower == "cancel" || lower == "取消":
		h.handleCancelSession(ctx, senderID, msgID)

	case lower == "/login" || lower == "/qrcode" || lower == "扫码" || strings.HasPrefix(lower, "/login ") || strings.HasPrefix(lower, "/qrcode "):
		h.handleQrcodeLogin(ctx, senderID, msgID, content)

	case lower == "/run" || strings.HasPrefix(lower, "/run ") || lower == "运行" || lower == "打卡":
		h.handleRunTask(ctx, senderID, msgID, content)

	case lower == "/yunbei" || strings.HasPrefix(lower, "/yunbei ") || lower == "云贝":
		h.handleYunbeiCommand(ctx, senderID, msgID, content)

	case lower == "/rank" || strings.HasPrefix(lower, "/rank ") || lower == "排行" || lower == "听歌排行":
		h.handleRankCommand(ctx, senderID, msgID, content)

	case lower == "/update" || strings.HasPrefix(lower, "/update ") || lower == "更新":
		h.handleUpdateCommand(ctx, senderID, msgID, content)

	case lower == "/stop" || lower == "停止":
		h.handleStopCommand(ctx, senderID, msgID)

	case lower == "/exec" || strings.HasPrefix(lower, "/exec ") || lower == "/cmd" || strings.HasPrefix(lower, "/cmd "):
		h.handleExecCommand(ctx, senderID, msgID, content)

	case lower == "/log" || strings.HasPrefix(lower, "/log ") || lower == "日志":
		h.handleLogCommand(ctx, senderID, msgID, msg.EditMessageID, content)

	case lower == "/cookie" || strings.HasPrefix(lower, "/cookie ") || IsCookieString(content):
		h.handleCookieUpdate(ctx, senderID, msgID, content)

	default:
		reply := fmt.Sprintf("🤖 未识别的指令: %s\n发送 /help 查看全部可用功能，发送 /status 查看当前运行状态。", truncateForLog(content, 80))
		h.replyText(ctx, senderID, reply, msgID)
	}
}

func (h *Handler) handleHelp(ctx context.Context, targetID, msgID string) {
	fileHint := "• 发送文件：直接发送包含 Cookie 的 .txt/.json 文件，自动解析绑定"
	if h.adapter.EmphasizeFileUpload() {
		fileHint = "• 发送文件（推荐）：直接发送 .txt/.json 文件，避开平台超长文本拦截"
	}

	menu := fmt.Sprintf(`📖【NCMM %s 机器人功能菜单】
------------------------
🔑 账号登录与 Cookie 更新：
• /phone <手机号> [main/文件名] [--mode ios|pc]
  手机验证码登录（默认 iOS 免滑块，支持多轮回复验证码）
• /login [main/文件名]
  扫码/链接授权登录（同步回显已扫码昵称）
%s
• /cookie [别名] <Cookie内容>
  粘贴 Cookie 文本自动识别主/辅账号更新

⚡ 常用任务与巡检：
• /run [task|fast|slow|sign|yunbei|musician|fansgroup|...]
  触发批量或单项任务（如 /run fast、/run sign）
• /yunbei [子任务] [账号]
  独立云贝任务（如 /yunbei chest,rain）
• /rank [账号]
  查看听歌总数、周榜、总榜与最近播放
• /exec <子命令> [参数...]
  远程执行任意 ncmm 命令
• /log [行数]   查看运行中或最近一次执行日志
• /stop         中止当前正在后台运行的任务
• /status       查看账号状态、宿主版本与运行任务
• /update [apply] 检查或应用 ncmm 宿主更新
• /cancel       取消进行中的登录会话
• /myid         查看我的 %s`, h.adapter.PlatformName(), fileHint, h.adapter.IDLabel())

	h.reply(ctx, targetID, menu, ReplyOptions{
		ReplyToID:   msgID,
		Kind:        "help",
		Level:       "info",
		Title:       fmt.Sprintf("NCMM %s 机器人功能菜单", h.adapter.PlatformName()),
		TaskRunning: h.isExecRunning(),
	})
}

func (h *Handler) isExecRunning() bool {
	h.execMu.Lock()
	defer h.execMu.Unlock()
	return h.activeExec != nil && h.activeExec.IsRunning
}

type accountStatusItem struct {
	Path     string
	Nickname string
	Exists   bool
}

func (h *Handler) handleStatus(ctx context.Context, targetID, msgID string) {
	cfg := h.store.GetHostConfig()
	ncmmHome := cfg.NCMMHome
	if ncmmHome == "" {
		ncmmHome = "."
	}

	var sb strings.Builder
	sb.WriteString("📊【NCMM 运行与账号状态】\n------------------------\n")

	// 1. 宿主版本
	if cfg.NCMMExe != "" {
		if ver := probeNcmmVersion(cfg.NCMMExe); ver != "" {
			sb.WriteString(fmt.Sprintf("📦 宿主版本: %s\n", ver))
		}
	} else {
		sb.WriteString("📦 宿主程序: ⚠️ 未检测到 ncmm\n")
	}

	// 2. 当前后台任务状态
	h.execMu.Lock()
	active := h.activeExec
	last := h.lastExec
	h.execMu.Unlock()

	if active != nil && active.IsRunning {
		sb.WriteString(fmt.Sprintf("⏳ 后台任务: 运行中 (%s, 已耗时 %v)\n", active.Command, time.Since(active.StartTime).Round(time.Second)))
	} else if last != nil {
		st := "✅ 成功"
		if last.StoppedByUser {
			st = "🛑 已手动中止"
		} else if last.Err != nil || last.ExitCode != 0 {
			st = fmt.Sprintf("❌ 失败(code=%d)", last.ExitCode)
		}
		sb.WriteString(fmt.Sprintf("🕒 最近任务: %s [%s, %s]\n", last.Command, st, last.EndTime.Format("15:04:05")))
	} else {
		sb.WriteString("💤 后台任务: 空闲\n")
	}

	// 3. 代理池状态
	proxiesFile := filepath.Join(ncmmHome, "proxies.yaml")
	if !FileExists(proxiesFile) {
		proxiesFile = filepath.Join(ncmmHome, "proxies.yml")
	}
	if FileExists(proxiesFile) {
		sb.WriteString("🌐 代理池: 已配置 (" + filepath.Base(proxiesFile) + ")\n")
	} else {
		sb.WriteString("🌐 代理池: 未配置节点（默认直连）\n")
	}

	// 4. 账号配置状态（支持读取 YAML 注释中的昵称）
	cfgPath := FindHostConfigPath(ncmmHome)
	if cfgPath == "" {
		sb.WriteString(fmt.Sprintf("\n⚠️ 未在 %s 找到 config.yaml 配置文件", ncmmHome))
		h.reply(ctx, targetID, sb.String(), ReplyOptions{ReplyToID: msgID, Kind: "status", Level: "warn", Title: "NCMM 运行与账号状态"})
		return
	}

	mainAcc, secAccs, err := parseHostAccounts(cfgPath, ncmmHome)
	if err != nil {
		sb.WriteString("\n❌ 读取 config.yaml 失败: " + err.Error())
		h.reply(ctx, targetID, sb.String(), ReplyOptions{ReplyToID: msgID, Kind: "status", Level: "error", Title: "NCMM 运行与账号状态"})
		return
	}

	sb.WriteString("\n")
	mainDesc := mainAcc.Path
	if mainDesc == "" {
		mainDesc = "未配置"
	}
	mainMark := "❌ 不存在"
	if mainAcc.Exists {
		mainMark = "✅ 正常"
	}
	if mainAcc.Nickname != "" {
		sb.WriteString(fmt.Sprintf("👑 主账号: %s（%s）\n   文件: %s\n", mainAcc.Nickname, mainMark, mainDesc))
	} else {
		sb.WriteString(fmt.Sprintf("👑 主账号: %s（%s）\n", mainDesc, mainMark))
	}

	sb.WriteString(fmt.Sprintf("\n👥 辅助账号 (%d 个):\n", len(secAccs)))
	for i, sec := range secAccs {
		mark := "❌ 不存在"
		if sec.Exists {
			mark = "✅ 正常"
		}
		if sec.Nickname != "" {
			sb.WriteString(fmt.Sprintf(" [%d] %s - %s (%s)\n", i+1, sec.Nickname, sec.Path, mark))
		} else {
			sb.WriteString(fmt.Sprintf(" [%d] %s (%s)\n", i+1, sec.Path, mark))
		}
	}

	h.reply(ctx, targetID, sb.String(), ReplyOptions{
		ReplyToID:   msgID,
		Kind:        "status",
		Level:       "info",
		Title:       "NCMM 运行与账号状态",
		TaskRunning: active != nil && active.IsRunning,
	})
}

func probeNcmmVersion(ncmmExe string) string {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, ncmmExe, "--version").CombinedOutput()
	if err != nil && len(out) == 0 {
		return ""
	}
	for _, line := range strings.Split(string(out), "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(strings.ToLower(line), "version:") {
			return strings.TrimSpace(line[len("version:"):])
		}
	}
	return ""
}

func parseHostAccounts(cfgPath, ncmmHome string) (accountStatusItem, []accountStatusItem, error) {
	data, err := os.ReadFile(cfgPath)
	if err != nil {
		return accountStatusItem{}, nil, err
	}

	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return accountStatusItem{}, nil, err
	}
	var mainItem accountStatusItem
	var secItems []accountStatusItem

	if len(doc.Content) == 0 || doc.Content[0].Kind != yaml.MappingNode {
		return mainItem, secItems, nil
	}
	accountsNode := findMapNode(doc.Content[0], "accounts")
	if accountsNode == nil || accountsNode.Kind != yaml.MappingNode {
		return mainItem, secItems, nil
	}

	if mainNode := findMapNode(accountsNode, "main"); mainNode != nil {
		mainItem.Path = strings.TrimSpace(mainNode.Value)
		mainItem.Nickname = extractNicknameComment(mainNode.LineComment)
		mainItem.Exists = FileExists(ResolveAccountPath(ncmmHome, mainItem.Path))
	}
	if secNode := findMapNode(accountsNode, "secondary"); secNode != nil && secNode.Kind == yaml.SequenceNode {
		for _, item := range secNode.Content {
			p := strings.TrimSpace(item.Value)
			if p == "" {
				continue
			}
			secItems = append(secItems, accountStatusItem{
				Path:     p,
				Nickname: extractNicknameComment(item.LineComment),
				Exists:   FileExists(ResolveAccountPath(ncmmHome, p)),
			})
		}
	}
	return mainItem, secItems, nil
}

func extractNicknameComment(comment string) string {
	comment = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(comment), "#"))
	for _, prefix := range []string{"昵称:", "昵称：", "nickname:", "Nickname:"} {
		if idx := strings.Index(comment, prefix); idx >= 0 {
			rest := strings.TrimSpace(comment[idx+len(prefix):])
			if sep := strings.IndexAny(rest, "|｜,，;"); sep >= 0 {
				rest = strings.TrimSpace(rest[:sep])
			}
			return rest
		}
	}
	return ""
}

// ParseRunArgs 将 /run 后的简写/参数规范化为真实的 ncmm 命令参数。
func ParseRunArgs(content string) ([]string, error) {
	trimmed := strings.TrimSpace(content)
	lower := strings.ToLower(trimmed)
	var rest string
	switch {
	case lower == "/run" || lower == "运行" || lower == "打卡":
		return []string{"task"}, nil
	case strings.HasPrefix(lower, "/run "):
		rest = strings.TrimSpace(trimmed[5:])
	default:
		rest = trimmed
	}
	if rest == "" {
		return []string{"task"}, nil
	}
	parts, err := SplitCommandArgs(rest)
	if err != nil {
		return nil, err
	}
	if len(parts) == 0 {
		return []string{"task"}, nil
	}

	first := strings.ToLower(parts[0])
	if strings.HasPrefix(first, "-") {
		return append([]string{"task"}, parts...), nil
	}

	switch first {
	case "task", "all":
		return append([]string{"task"}, parts[1:]...), nil
	case "fast":
		return append([]string{"task", "--only-fast"}, parts[1:]...), nil
	case "slow":
		return append([]string{"task", "--only-slow"}, parts[1:]...), nil
	case "sign", "yunbei", "musician", "musician-sign", "musician-vip", "fansgroup", "playids", "daily-song-share", "vip-member-gift", "note", "plugin":
		return append([]string{first}, parts[1:]...), nil
	case "fans":
		return append([]string{"fansgroup"}, parts[1:]...), nil
	case "dss":
		return append([]string{"daily-song-share"}, parts[1:]...), nil
	case "vip-gift", "vip":
		return append([]string{"vip-member-gift"}, parts[1:]...), nil
	default:
		return parts, nil
	}
}

func (h *Handler) handleRunTask(ctx context.Context, targetID, msgID, content string) {
	args, err := ParseRunArgs(content)
	if err != nil {
		h.replyText(ctx, targetID, "❌ 命令解析失败: "+err.Error(), msgID)
		return
	}
	if blockedMsg := checkBlockedExecArgs(args); blockedMsg != "" {
		h.replyText(ctx, targetID, blockedMsg, msgID)
		return
	}
	h.executeCommandAsync(ctx, targetID, msgID, args)
}

// ParseYunbeiArgs 解析 /yunbei [子任务] [账号文件] 为 ncmm yunbei 参数。
func ParseYunbeiArgs(content, ncmmHome string) ([]string, error) {
	trimmed := strings.TrimSpace(content)
	lower := strings.ToLower(trimmed)
	var rest string
	if strings.HasPrefix(lower, "/yunbei") {
		rest = strings.TrimSpace(trimmed[len("/yunbei"):])
	} else if trimmed == "云贝" {
		rest = ""
	} else {
		rest = trimmed
	}
	if rest == "" {
		return []string{"yunbei"}, nil
	}
	parts, err := SplitCommandArgs(rest)
	if err != nil {
		return nil, err
	}
	// 如果用户自己传了 --tasks / --cookie-file 等原生参数，直接透传
	for _, p := range parts {
		if strings.HasPrefix(p, "-") {
			return append([]string{"yunbei"}, parts...), nil
		}
	}

	args := []string{"yunbei"}
	var tasksArg, cookieArg string
	for _, p := range parts {
		lp := strings.ToLower(p)
		if strings.HasSuffix(lp, ".json") || lp == "main" || p == "主账号" {
			cookieArg = p
		} else if tasksArg == "" {
			tasksArg = p
		} else if cookieArg == "" {
			cookieArg = p
		}
	}
	if tasksArg != "" {
		args = append(args, "--tasks", tasksArg)
	}
	if cookieArg != "" {
		resolved := resolveUserAccountArg(ncmmHome, cookieArg)
		args = append(args, "--cookie-file", resolved)
	}
	return args, nil
}

func (h *Handler) handleYunbeiCommand(ctx context.Context, targetID, msgID, content string) {
	cfg := h.store.GetHostConfig()
	args, err := ParseYunbeiArgs(content, cfg.NCMMHome)
	if err != nil {
		h.replyText(ctx, targetID, "❌ 参数解析失败: "+err.Error(), msgID)
		return
	}
	h.executeCommandAsync(ctx, targetID, msgID, args)
}

func (h *Handler) handleRankCommand(ctx context.Context, targetID, msgID, content string) {
	cfg := h.store.GetHostConfig()
	if cfg.NCMMExe == "" {
		h.replyText(ctx, targetID, ErrNoNcmmExe, msgID)
		return
	}

	trimmed := strings.TrimSpace(content)
	lower := strings.ToLower(trimmed)
	var rest string
	switch {
	case strings.HasPrefix(lower, "/rank"):
		rest = strings.TrimSpace(trimmed[len("/rank"):])
	case strings.HasPrefix(trimmed, "听歌排行"):
		rest = strings.TrimSpace(trimmed[len("听歌排行"):])
	case strings.HasPrefix(trimmed, "排行"):
		rest = strings.TrimSpace(trimmed[len("排行"):])
	}

	args := []string{"playids", "--rank-only"}
	if rest != "" {
		cookiePath := resolveUserAccountArg(cfg.NCMMHome, strings.Fields(rest)[0])
		args = append(args, "--cookie-file", cookiePath)
	}

	h.replyText(ctx, targetID, "🔍 正在查询账号听歌总数、周榜与最近播放，请稍候...", msgID)

	cmdCtx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()

	cmd := exec.CommandContext(cmdCtx, cfg.NCMMExe, args...)
	cmd.Dir = cfg.NCMMHome
	out, err := cmd.CombinedOutput()
	clean := strings.TrimSpace(StripAnsi(string(out)))

	if err != nil {
		if cmd.ProcessState != nil && cmd.ProcessState.ExitCode() == 3 {
			h.reply(ctx, targetID, "⚠️ 宿主 ncmm 命中强制升级策略（退出码 3），请发送 /update apply 升级后重试。\n\n"+truncateOutput(clean, 600),
				ReplyOptions{ReplyToID: msgID, Kind: "text", Level: "warn", Title: "需要升级 ncmm"})
			return
		}
		h.replyText(ctx, targetID, fmt.Sprintf("❌ 查询排行失败: %v\n%s", err, truncateOutput(clean, 800)), msgID)
		return
	}

	if clean == "" {
		clean = "(未返回排行信息)"
	}
	h.reply(ctx, targetID, "🎵【听歌排行与最近播放】\n------------------------\n"+truncateOutput(clean, 2800),
		ReplyOptions{ReplyToID: msgID, Kind: "text", Level: "info", Title: "听歌排行与最近播放"})
}

func (h *Handler) handleUpdateCommand(ctx context.Context, targetID, msgID, content string) {
	cfg := h.store.GetHostConfig()
	if cfg.NCMMExe == "" {
		h.replyText(ctx, targetID, ErrNoNcmmExe, msgID)
		return
	}

	parts := strings.Fields(strings.ToLower(strings.TrimSpace(content)))
	doApply := len(parts) > 1 && (parts[1] == "apply" || parts[1] == "--apply" || parts[1] == "now" || parts[1] == "确认")

	if doApply {
		h.executeCommandAsync(ctx, targetID, msgID, []string{"update", "--apply"})
		return
	}

	h.replyText(ctx, targetID, "🔍 正在检查 ncmm 最新版本，请稍候...", msgID)

	cmdCtx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()

	cmd := exec.CommandContext(cmdCtx, cfg.NCMMExe, "update", "--json")
	cmd.Dir = cfg.NCMMHome
	out, err := cmd.CombinedOutput()
	if err != nil {
		h.replyText(ctx, targetID, fmt.Sprintf("❌ 检查更新失败: %v\n%s", err, truncateOutput(StripAnsi(string(out)), 600)), msgID)
		return
	}

	var st struct {
		CurrentVersion string `json:"current_version"`
		LatestVersion  string `json:"latest_version"`
		UpdateStatus   string `json:"update_status"`
		UpdatedVersion string `json:"updated_version"`
		LastError      string `json:"last_error"`
	}
	if json.Unmarshal(bytes.TrimSpace(out), &st) == nil && (st.CurrentVersion != "" || st.LatestVersion != "") {
		msg := fmt.Sprintf("📦【NCMM 版本检查】\n------------------------\n当前版本: %s\n最新版本: %s\n状态: %s",
			st.CurrentVersion, st.LatestVersion, st.UpdateStatus)
		if st.LastError != "" {
			msg += "\n提示: " + st.LastError
		}
		if st.LatestVersion != "" && st.LatestVersion != st.CurrentVersion {
			msg += "\n\n👉 发送 /update apply 可直接下载并应用更新（Docker 镜像环境如提示重启或拉取镜像按提示操作即可）。"
		} else {
			msg += "\n\n✅ 当前已是最新版本！"
		}
		h.reply(ctx, targetID, msg, ReplyOptions{ReplyToID: msgID, Kind: "text", Level: "info", Title: "NCMM 版本检查"})
		return
	}

	h.replyText(ctx, targetID, "📦 检查结果：\n"+truncateOutput(StripAnsi(string(out)), 1000), msgID)
}

func (h *Handler) handleStopCommand(ctx context.Context, targetID, msgID string) {
	h.execMu.Lock()
	active := h.activeExec
	if active == nil || !active.IsRunning {
		h.execMu.Unlock()
		h.replyText(ctx, targetID, "ℹ️ 当前没有正在后台运行的任务。", msgID)
		return
	}
	active.StoppedByUser = true
	cancelFn := active.cancel
	cmdDisplay := active.Command
	elapsed := time.Since(active.StartTime).Round(time.Second)
	h.execMu.Unlock()

	if cancelFn != nil {
		cancelFn()
	}
	h.reply(ctx, targetID, fmt.Sprintf("🛑 已发送中止信号：\n> %s（已运行 %v）\n\n稍后可发送 /log 查看中止前输出。", cmdDisplay, elapsed),
		ReplyOptions{ReplyToID: msgID, Kind: "text", Level: "warn", Title: "任务已中止"})
}

func checkBlockedExecArgs(args []string) string {
	if len(args) == 0 {
		return "⚠️ 请输入要执行的子命令，例如: /exec musician-sign"
	}
	sub := strings.ToLower(args[0])
	switch sub {
	case "web", "daemon":
		return fmt.Sprintf("⚠️ 无法在聊天中运行常驻服务指令: ncmm %s", sub)
	case "auth":
		return "🔒 出于安全原因，禁止通过聊天机器人远程执行 ncmm auth（密码重置/清空）命令。"
	case "plugin":
		if len(args) >= 3 && strings.EqualFold(args[1], "run") {
			pName := strings.ToLower(args[2])
			if pName == "qqbot" || pName == "tgbot" || pName == "feishu" {
				return fmt.Sprintf("⚠️ 禁止通过机器人重复启动常驻机器人插件: %s", pName)
			}
		}
	case "login":
		if len(args) > 1 {
			loginSub := strings.ToLower(args[1])
			if loginSub == "qrcode" {
				return "💡 扫码登录请直接发送 /login 指令（如 /login 或 /login main）。"
			}
			if loginSub == "phone" {
				hasModeWeb := false
				hasNonInteractive := false
				for i := 2; i < len(args); i++ {
					a := strings.ToLower(args[i])
					if a == "--send-only" || strings.HasPrefix(a, "--captcha") || a == "-p" || strings.HasPrefix(a, "--password") {
						hasNonInteractive = true
					}
					if a == "--mode=web" || a == "--addr" || strings.HasPrefix(a, "--addr=") || (a == "--mode" && i+1 < len(args) && strings.EqualFold(args[i+1], "web")) {
						hasModeWeb = true
					}
				}
				if hasModeWeb {
					return "⚠️ Web 滑块登录模式需要本机浏览器交互，无法在机器人聊天中运行；请改用 /phone（默认 iOS 免滑块）或在 WebUI 账号中心操作。"
				}
				if !hasNonInteractive {
					return "💡 手机验证码登录请直接发送 /phone 指令（支持私聊多轮回复验证码）。"
				}
			}
		}
	}
	return ""
}

func (h *Handler) handleExecCommand(ctx context.Context, targetID, msgID, content string) {
	var cmdStr string
	lower := strings.ToLower(content)
	if strings.HasPrefix(lower, "/exec") {
		cmdStr = strings.TrimSpace(content[5:])
	} else if strings.HasPrefix(lower, "/cmd") {
		cmdStr = strings.TrimSpace(content[4:])
	} else {
		cmdStr = strings.TrimSpace(content)
	}

	if cmdStr == "" {
		usage := `💡 /exec 指令用法说明：
------------------------
• 格式: /exec <子命令> [参数...]
• 示例: /exec musician-sign （音乐人日常签到领云豆）
• 示例: /exec fansgroup （执行乐迷团日常任务）
• 示例: /exec yunbei --tasks chest,rain （云贝定时宝箱与红包雨）
• 示例: /exec vip-member-gift （黑胶会员免费送/领）
• 示例: /exec playids --cookie-file fan1.json --play-mode web --count 1 --verify-rank
• 示例: /exec task --only-fast （仅执行快任务组）
• 示例: /exec plugin list （查看已安装插件）

可随时发送 /log 查看实时日志，或发送 /stop 中止任务。`
		h.replyText(ctx, targetID, usage, msgID)
		return
	}

	args, err := SplitCommandArgs(cmdStr)
	if err != nil {
		h.replyText(ctx, targetID, "❌ 命令解析失败: "+err.Error(), msgID)
		return
	}
	if blocked := checkBlockedExecArgs(args); blocked != "" {
		h.replyText(ctx, targetID, blocked, msgID)
		return
	}
	h.executeCommandAsync(ctx, targetID, msgID, args)
}

func (h *Handler) executeCommandAsync(ctx context.Context, targetID, msgID string, args []string) {
	cfg := h.store.GetHostConfig()
	if cfg.NCMMExe == "" {
		h.replyText(ctx, targetID, ErrNoNcmmExe, msgID)
		return
	}

	timeoutMin := cfg.ExecTimeoutMinutes
	if timeoutMin <= 0 {
		timeoutMin = 60
	}

	h.execMu.Lock()
	if h.activeExec != nil && h.activeExec.IsRunning {
		runningCmd := h.activeExec.Command
		elapsed := time.Since(h.activeExec.StartTime).Round(time.Second)
		h.execMu.Unlock()
		h.reply(ctx, targetID, fmt.Sprintf("⚠️ 当前已有命令正在后台执行中:\n> %s（已运行 %v）\n\n可发送 /log 查看进度，或发送 /stop 中止后再发起新命令。", runningCmd, elapsed),
			ReplyOptions{ReplyToID: msgID, Kind: "log", Level: "warn", TaskRunning: true})
		return
	}

	cmdCtx, cancel := context.WithTimeout(context.Background(), time.Duration(timeoutMin)*time.Minute)
	cmdDisplay := "ncmm " + strings.Join(args, " ")
	record := &ExecRecord{
		Command:   cmdDisplay,
		Args:      args,
		StartTime: time.Now(),
		IsRunning: true,
		buf:       &safeBuffer{},
		cancel:    cancel,
	}
	h.activeExec = record
	h.execMu.Unlock()

	h.reply(ctx, targetID, fmt.Sprintf("🚀 正在后台执行: %s\n任务已在后台运行中（超时上限 %d 分钟），可随时发送 /log 查看日志或 /stop 中止，结束后会自动推送结果。", cmdDisplay, timeoutMin),
		ReplyOptions{ReplyToID: msgID, Kind: "log", Level: "info", TaskRunning: true})

	go func() {
		defer cancel()

		cmd := exec.CommandContext(cmdCtx, cfg.NCMMExe, args...)
		cmd.Dir = cfg.NCMMHome
		cmd.Stdout = record.buf
		cmd.Stderr = record.buf

		err := cmd.Run()

		h.execMu.Lock()
		record.IsRunning = false
		record.EndTime = time.Now()
		record.Duration = record.EndTime.Sub(record.StartTime)
		record.Output = record.buf.String()
		record.Err = err
		stoppedByUser := record.StoppedByUser
		if cmd.ProcessState != nil {
			record.ExitCode = cmd.ProcessState.ExitCode()
		} else if err != nil {
			record.ExitCode = 1
		}
		h.lastExec = record
		if h.activeExec == record {
			h.activeExec = nil
		}
		h.execMu.Unlock()

		// 用户手动 /stop 时已给过回复，不再重复推送失败报告
		if stoppedByUser {
			return
		}

		dur := record.Duration.Round(100 * time.Millisecond)
		tail := strings.TrimSpace(GetLastLines(StripAnsi(record.Output), 8))
		if tail == "" {
			tail = "(无输出日志)"
		}
		tail = truncateOutput(tail, 1200)

		var level, title, statusLine string
		switch {
		case record.ExitCode == 3:
			level = "warn"
			title = "ncmm 需要升级（退出码 3）"
			statusLine = "⚠️ 命中强制升级策略（退出码 3），请发送 /update apply 升级宿主后重试！"
		case cmdCtx.Err() == context.DeadlineExceeded:
			level = "error"
			title = "后台任务执行超时"
			statusLine = fmt.Sprintf("❌ 执行超时（超过 %d 分钟被自动中止）", timeoutMin)
		case err != nil || record.ExitCode != 0:
			level = "error"
			title = "后台任务执行失败"
			statusLine = fmt.Sprintf("❌ 失败（退出码: %d，耗时: %v）", record.ExitCode, dur)
		default:
			level = "success"
			title = "后台任务执行完成"
			statusLine = fmt.Sprintf("✅ 成功（耗时: %v）", dur)
		}

		summary := fmt.Sprintf("📋【%s】\n命令: %s\n结果: %s\n\n--- 末尾输出 ---\n%s",
			title, record.Command, statusLine, tail)
		h.reply(context.Background(), targetID, summary, ReplyOptions{
			Kind:  "exec_done",
			Level: level,
			Title: title,
		})
	}()
}

func (h *Handler) handleLogCommand(ctx context.Context, targetID, msgID, editMsgID, content string) {
	lineCount := 15
	parts := strings.Fields(content)
	if len(parts) > 1 {
		if n, err := strconv.Atoi(parts[1]); err == nil && n > 0 {
			if n > 80 {
				lineCount = 80
			} else {
				lineCount = n
			}
		}
	}

	h.execMu.Lock()
	active := h.activeExec
	last := h.lastExec
	h.execMu.Unlock()

	if active != nil && active.IsRunning {
		clean := StripAnsi(active.buf.String())
		lastLines := GetLastLines(clean, lineCount)
		if strings.TrimSpace(lastLines) == "" {
			lastLines = "(任务刚启动，暂未产生日志)"
		}
		elapsed := time.Since(active.StartTime).Round(time.Second)
		resp := fmt.Sprintf("⏳ 任务正在运行中（已耗时 %v，刷新于 %s）:\n%s\n\n--- 最新输出（末尾 %d 行）---\n%s",
			elapsed, time.Now().Format("15:04:05"), active.Command, lineCount, truncateOutput(lastLines, 2800))
		h.reply(ctx, targetID, resp, ReplyOptions{
			ReplyToID:     msgID,
			EditMessageID: editMsgID,
			Kind:          "log",
			Level:         "info",
			TaskRunning:   true,
		})
		return
	}

	if last != nil {
		clean := StripAnsi(last.Output)
		lastLines := GetLastLines(clean, lineCount)
		if strings.TrimSpace(lastLines) == "" {
			lastLines = "(无输出日志)"
		}
		statusDesc := "✅ 成功"
		level := "success"
		if last.StoppedByUser {
			statusDesc = "🛑 已手动中止"
			level = "warn"
		} else if last.ExitCode == 3 {
			statusDesc = "⚠️ 需要升级 (code: 3)"
			level = "warn"
		} else if last.Err != nil || last.ExitCode != 0 {
			statusDesc = fmt.Sprintf("❌ 失败 (code: %d)", last.ExitCode)
			level = "error"
		}
		dur := last.Duration.Round(100 * time.Millisecond)
		endStr := last.EndTime.Format("15:04:05")
		resp := fmt.Sprintf("📄 最近执行记录: %s\n状态: %s（耗时: %v，完成于 %s）\n\n--- 日志内容（末尾 %d 行）---\n%s",
			last.Command, statusDesc, dur, endStr, lineCount, truncateOutput(lastLines, 2800))
		h.reply(ctx, targetID, resp, ReplyOptions{
			ReplyToID:     msgID,
			EditMessageID: editMsgID,
			Kind:          "log",
			Level:         level,
			TaskRunning:   false,
		})
		return
	}

	h.replyText(ctx, targetID, "ℹ️ 暂无最近执行记录。可通过 /run、/yunbei 或 /exec 运行任务后再发送 /log 查看。", msgID)
}

func (h *Handler) handleAttachments(ctx context.Context, targetID, msgID string, atts []Attachment) {
	for _, att := range atts {
		if att.Download == nil && att.URL == "" {
			continue
		}
		log.Printf("[%s-Handler] 收到用户 %s 附件: filename=%s, size=%d", h.adapter.PlatformName(), targetID, att.Filename, att.Size)

		if att.Size > 1024*1024 {
			h.replyText(ctx, targetID, fmt.Sprintf("⚠️ 附件【%s】体积过大（超过 1MB），已跳过处理。", att.Filename), msgID)
			continue
		}

		h.replyText(ctx, targetID, fmt.Sprintf("📥 收到附件【%s】，正在下载并识别网易云 Cookie 凭据...", att.Filename), msgID)

		var fileBytes []byte
		var err error
		if att.Download != nil {
			dlCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
			fileBytes, err = att.Download(dlCtx)
			cancel()
		} else {
			fileBytes, err = downloadURLBytes(ctx, att.URL)
		}
		if err != nil {
			h.replyText(ctx, targetID, fmt.Sprintf("❌ 下载附件【%s】失败: %v", att.Filename, err), msgID)
			continue
		}

		fileText := strings.TrimSpace(string(fileBytes))
		fileText = strings.TrimPrefix(fileText, "\xef\xbb\xbf")

		if !IsCookieString(fileText) {
			h.replyText(ctx, targetID, fmt.Sprintf("⚠️ 附件【%s】下载完成，但未检测到有效网易云 Cookie 凭据（请确认文件内容是否包含 MUSIC_U 等字段）。", att.Filename), msgID)
			continue
		}

		var alias string
		baseName := strings.TrimSuffix(att.Filename, filepath.Ext(att.Filename))
		if strings.EqualFold(baseName, "main") {
			alias = "main"
		} else if strings.HasPrefix(strings.ToLower(baseName), "fan_") {
			alias = baseName
		}

		h.processCookieString(ctx, targetID, msgID, alias, fileText, fmt.Sprintf("文件【%s】", att.Filename))
		return
	}
}

func downloadURLBytes(ctx context.Context, fileURL string) ([]byte, error) {
	dlCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()

	req, err := http.NewRequestWithContext(dlCtx, http.MethodGet, fileURL, nil)
	if err != nil {
		return nil, err
	}
	client := &http.Client{Timeout: 15 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("下载文件返回 HTTP %d", resp.StatusCode)
	}
	return io.ReadAll(io.LimitReader(resp.Body, 512*1024))
}

func (h *Handler) handleCookieUpdate(ctx context.Context, targetID, msgID, content string) {
	alias, cookieStr := ParseCookieInput(content)
	if cookieStr == "" {
		msg := "💡 Cookie 绑定与更新说明：\n" +
			"------------------------\n" +
			"1️⃣ 发送文件：\n" +
			"• 直接发送包含 Cookie 的【.txt】或【.json】文件，自动解析并覆盖对应账号\n\n" +
			"2️⃣ 扫码 / 手机验证码登录：\n" +
			"• /login [main/文件名] 获取扫码授权\n" +
			"• /phone <手机号> [main/文件名] 免滑块短信登录\n\n" +
			"3️⃣ 发送文本：\n" +
			"• 自动识别并保存: /cookie MUSIC_U=xxxxxx\n" +
			"• 指定绑定为主账号: /cookie main MUSIC_U=xxxxxx\n" +
			"• 指定绑定为副账号: /cookie fan1 MUSIC_U=xxxxxx"
		h.replyText(ctx, targetID, msg, msgID)
		return
	}

	h.processCookieString(ctx, targetID, msgID, alias, cookieStr, "文本指令")
}

func (h *Handler) processCookieString(ctx context.Context, targetID, msgID, alias, cookieStr, sourceDesc string) {
	cfg := h.store.GetHostConfig()
	if cfg.NCMMExe == "" {
		h.replyText(ctx, targetID, ErrNoNcmmExe, msgID)
		return
	}

	h.replyText(ctx, targetID, fmt.Sprintf("🔍 正在连接网易云验证来自%s的 Cookie 并自动识别账号身份...", sourceDesc), msgID)

	probeCtx, probeCancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer probeCancel()

	probeCmd := exec.CommandContext(probeCtx, cfg.NCMMExe, "login", "cookie", "--no-config-write", "--json-result", cookieStr)
	probeCmd.Dir = cfg.NCMMHome

	var probeOut, probeErr bytes.Buffer
	probeCmd.Stdout = &probeOut
	probeCmd.Stderr = &probeErr

	if err := probeCmd.Run(); err != nil {
		h.replyText(ctx, targetID, fmt.Sprintf("❌ Cookie 校验失败: %v\n%s", err, CleanOutput(probeErr.String(), probeOut.String())), msgID)
		return
	}

	res, ok := ParseLoginResult(probeOut.String())
	if !ok || res.UID == 0 {
		h.replyText(ctx, targetID, "❌ 登录成功但无法解析账号信息:\n"+CleanOutput(probeOut.String(), probeErr.String()), msgID)
		return
	}

	var isMain bool
	var targetFile string
	if alias != "" {
		if strings.EqualFold(alias, "main") || alias == "主账号" || alias == "主" {
			isMain = true
		} else {
			isMain = false
			if !strings.HasSuffix(strings.ToLower(alias), ".json") {
				targetFile = alias + ".json"
			} else {
				targetFile = alias
			}
		}
	} else {
		isMain, targetFile = detectAccountTarget(cfg.NCMMHome, res.UID)
	}

	finalArgs := []string{"login", "cookie", "--json-result"}
	if isMain {
		finalArgs = append(finalArgs, "--main", cookieStr)
	} else if targetFile != "" {
		finalArgs = append(finalArgs, "-o", targetFile, cookieStr)
	} else {
		finalArgs = append(finalArgs, cookieStr)
	}

	saveCtx, saveCancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer saveCancel()

	saveCmd := exec.CommandContext(saveCtx, cfg.NCMMExe, finalArgs...)
	saveCmd.Dir = cfg.NCMMHome
	var saveOut, saveErr bytes.Buffer
	saveCmd.Stdout = &saveOut
	saveCmd.Stderr = &saveErr

	if err := saveCmd.Run(); err != nil {
		h.replyText(ctx, targetID, fmt.Sprintf("❌ 保存 Cookie 到系统失败: %v\n%s", err, CleanOutput(saveErr.String(), saveOut.String())), msgID)
		return
	}

	savedPath := res.AccountPath
	if finalRes, ok := ParseLoginResult(saveOut.String()); ok && finalRes.AccountPath != "" {
		savedPath = finalRes.AccountPath
		isMain = finalRes.Main
	}

	accountType := "【辅助小号】"
	if isMain {
		accountType = "【主账号】"
	}

	reply := fmt.Sprintf("🎉 来自%s的 Cookie 自动识别并更新成功！\n------------------------\n身份类型: %s\n用户昵称: %s\n用户 UID: %d\n落盘位置: %s",
		sourceDesc, accountType, res.Nickname, res.UID, savedPath)
	h.reply(ctx, targetID, reply, ReplyOptions{ReplyToID: msgID, Kind: "text", Level: "success", Title: "Cookie 更新成功"})
}

func detectAccountTarget(ncmmHome string, uid int64) (isMain bool, targetFile string) {
	cfgPath := FindHostConfigPath(ncmmHome)
	if cfgPath == "" {
		return true, ""
	}
	data, err := os.ReadFile(cfgPath)
	if err != nil {
		return true, ""
	}
	var hostCfg struct {
		Accounts struct {
			Main      string   `yaml:"main"`
			Secondary []string `yaml:"secondary"`
		} `yaml:"accounts"`
	}
	_ = yaml.Unmarshal(data, &hostCfg)

	mainResolved := ResolveAccountPath(ncmmHome, hostCfg.Accounts.Main)
	if fileContainsUID(mainResolved, uid) {
		return true, ""
	}
	for _, sec := range hostCfg.Accounts.Secondary {
		if fileContainsUID(ResolveAccountPath(ncmmHome, sec), uid) {
			return false, sec
		}
	}
	uidStr := strconv.FormatInt(uid, 10)
	for _, sec := range hostCfg.Accounts.Secondary {
		if strings.Contains(sec, uidStr) {
			return false, sec
		}
	}
	if !FileExists(mainResolved) {
		return true, ""
	}
	return false, ""
}

func fileContainsUID(path string, uid int64) bool {
	if !FileExists(path) {
		return false
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	return strings.Contains(string(data), strconv.FormatInt(uid, 10))
}

// ParseQRLoginTarget 解析 /login [main|fan1.json] 目标归属。
func ParseQRLoginTarget(content string) (isMain bool, targetFile string) {
	trimmed := strings.TrimSpace(content)
	parts := strings.Fields(trimmed)
	if len(parts) < 2 {
		return false, ""
	}
	arg := strings.TrimSpace(parts[1])
	if strings.EqualFold(arg, "main") || arg == "-m" || arg == "--main" || arg == "主" || arg == "主账号" {
		return true, ""
	}
	if strings.HasPrefix(arg, "-") {
		return false, ""
	}
	if !strings.HasSuffix(strings.ToLower(arg), ".json") {
		arg += ".json"
	}
	return false, arg
}

func (h *Handler) handleQrcodeLogin(ctx context.Context, targetID, msgID, content string) {
	cfg := h.store.GetHostConfig()
	if cfg.NCMMExe == "" {
		h.replyText(ctx, targetID, ErrNoNcmmExe, msgID)
		return
	}

	h.loginMu.Lock()
	if h.isLogining {
		h.loginMu.Unlock()
		h.replyText(ctx, targetID, "⚠️ 当前已有一个扫码登录会话正在进行中，请在手机上确认或发送 /cancel 取消后重试。", msgID)
		return
	}
	qrCmdCtx, qrCancel := context.WithTimeout(context.Background(), 5*time.Minute)
	loginStart := time.Now()
	// 4.5 分钟内复用原消息 ID 作为被动回复（QQ 平台不消耗主动推送配额，超时则回落主动推送）
	qrReplyID := func() string {
		if time.Since(loginStart) < 270*time.Second {
			return msgID
		}
		return ""
	}
	h.isLogining = true
	h.loginCancel = qrCancel
	h.loginMu.Unlock()

	defer func() {
		qrCancel()
		h.loginMu.Lock()
		h.isLogining = false
		h.loginCancel = nil
		h.loginMu.Unlock()
	}()

	isMain, targetFile := ParseQRLoginTarget(content)
	targetDesc := "辅助账号（自动命名）"
	if isMain {
		targetDesc = "主账号"
	} else if targetFile != "" {
		targetDesc = "辅助账号 (" + targetFile + ")"
	}

	tmpBase := cfg.TmpDir
	if tmpBase == "" {
		tmpBase = os.TempDir()
	}
	qrDir := filepath.Join(tmpBase, fmt.Sprintf("qr_%d", time.Now().UnixNano()))
	_ = os.MkdirAll(qrDir, 0755)
	defer os.RemoveAll(qrDir)

	args := []string{"login", "qrcode", "--json-result", "-d", qrDir}
	if isMain {
		args = append(args, "--main")
	} else if targetFile != "" {
		args = append(args, "-o", targetFile)
	}

	h.replyText(ctx, targetID, fmt.Sprintf("📱 正在生成网易云音乐登录授权（目标: %s），请稍候...", targetDesc), msgID)

	cmd := exec.CommandContext(qrCmdCtx, cfg.NCMMExe, args...)
	cmd.Dir = cfg.NCMMHome

	stdoutPipe, err := cmd.StdoutPipe()
	if err != nil {
		h.replyText(ctx, targetID, "❌ 创建输出管道失败: "+err.Error(), msgID)
		return
	}
	var outputBuf safeBuffer
	cmd.Stderr = &outputBuf

	if err := cmd.Start(); err != nil {
		h.replyText(ctx, targetID, "❌ 启动登录命令失败: "+err.Error(), msgID)
		return
	}

	type qrReadyInfo struct {
		authURL  string
		filePath string
	}
	qrChan := make(chan qrReadyInfo, 1)

	reContentURL := regexp.MustCompile(`qrcode content:\s*(\S+)`)
	reCodeKey := regexp.MustCompile(`codekey=([a-zA-Z0-9-]+)`)
	reFile := regexp.MustCompile(`qrcode file:\s*(.+)$`)

	go func() {
		scanner := bufio.NewScanner(io.TeeReader(stdoutPipe, &outputBuf))
		scanner.Buffer(make([]byte, 0, 64*1024), 512*1024)
		var authURL, qrFile string
		sentQR := false
		sentScanned := false

		for scanner.Scan() {
			line := strings.TrimSpace(StripAnsi(scanner.Text()))
			if !sentQR {
				if m := reContentURL.FindStringSubmatch(line); len(m) > 1 {
					authURL = strings.TrimSpace(m[1])
				} else if authURL == "" {
					if m := reCodeKey.FindStringSubmatch(line); len(m) > 1 {
						authURL = "https://music.163.com/login?codekey=" + m[1]
					}
				}
				if m := reFile.FindStringSubmatch(line); len(m) > 1 {
					qrFile = strings.TrimSpace(m[1])
				}
				// 等拿到 authURL 且 (拿到 qrFile 或进入二维码 ASCII 打印) 时立即发出
				if authURL != "" && (qrFile != "" || strings.HasPrefix(line, "qrcode:")) {
					sentQR = true
					qrChan <- qrReadyInfo{authURL: authURL, filePath: qrFile}
				}
			}

			// 转发 802 已扫码昵称回显
			if !sentScanned && strings.Contains(line, "已扫码") {
				sentScanned = true
				h.replyText(context.Background(), targetID, "📲 "+line, qrReplyID())
			}
		}
		if !sentQR {
			if authURL != "" {
				qrChan <- qrReadyInfo{authURL: authURL, filePath: qrFile}
			} else {
				close(qrChan)
			}
		}
	}()

	select {
	case info, ok := <-qrChan:
		if ok && info.authURL != "" {
			var imgBytes []byte
			imgPath := info.filePath
			if imgPath == "" {
				imgPath = filepath.Join(qrDir, "qrcode.png")
			}
			for i := 0; i < 5; i++ {
				if b, rErr := os.ReadFile(imgPath); rErr == nil && len(b) > 0 {
					imgBytes = b
					break
				}
				time.Sleep(80 * time.Millisecond)
			}

			sendCtx, sendCancel := context.WithTimeout(context.Background(), 20*time.Second)
			sendErr := h.adapter.SendQRCode(sendCtx, targetID, QRCodePrompt{
				AuthURL:    info.authURL,
				ImageBytes: imgBytes,
				TargetDesc: targetDesc,
			}, msgID)
			sendCancel()
			if sendErr != nil {
				log.Printf("[%s-Handler] SendQRCode 失败，回退纯文本链接: %v", h.adapter.PlatformName(), sendErr)
				h.replyText(ctx, targetID, fmt.Sprintf("👉 请使用手机点击以下授权链接完成登录（目标: %s）：\n%s\n\n⏰ 有效时间 5 分钟，发送 /cancel 可随时取消。", targetDesc, info.authURL), msgID)
			}
		} else {
			h.replyText(ctx, targetID, "⚠️ 未能获取到扫码授权链接，请稍候查看错误提示或重试。", msgID)
		}
	case <-time.After(15 * time.Second):
		h.replyText(ctx, targetID, "⚠️ 获取扫码授权链接超时，请稍候重试。", msgID)
	}

	waitErr := cmd.Wait()
	out := outputBuf.String()

	if waitErr != nil {
		if qrCmdCtx.Err() == context.Canceled {
			h.replyText(context.Background(), targetID, "🛑 已取消本次扫码登录。", qrReplyID())
			return
		}
		cleanErr := CleanOutput(out, waitErr.Error())
		if strings.Contains(out, "8821") || strings.Contains(out, "风控") {
			h.reply(context.Background(), targetID,
				fmt.Sprintf("❌ 扫码触发网易云安全风控 (8821)！\n建议改用免滑块短信登录：/phone <手机号>\n\n详情: %s", cleanErr),
				ReplyOptions{ReplyToID: qrReplyID(), Kind: "login", Level: "error", Title: "扫码登录受风控拦截"})
			return
		}
		if strings.Contains(out, "已过期") || strings.Contains(out, "800") || qrCmdCtx.Err() == context.DeadlineExceeded {
			h.replyText(context.Background(), targetID, "⏳ 扫码登录已过期或超时，如需重试请再次发送 /login。", qrReplyID())
			return
		}
		h.replyText(context.Background(), targetID, fmt.Sprintf("❌ 扫码登录未完成: %s", cleanErr), qrReplyID())
		return
	}

	if res, ok := ParseLoginResult(out); ok && res.UID > 0 {
		accType := "【辅助账号】"
		if res.Main {
			accType = "【主账号】"
		}
		successMsg := fmt.Sprintf("🎉 扫码登录成功！\n------------------------\n身份类型: %s\n用户昵称: %s\n用户 UID: %d\n落盘位置: %s",
			accType, res.Nickname, res.UID, res.AccountPath)
		h.reply(context.Background(), targetID, successMsg, ReplyOptions{ReplyToID: qrReplyID(), Kind: "login", Level: "success", Title: "扫码登录成功"})
		return
	}

	nickname := "未知"
	if re := regexp.MustCompile(`nickname=([^\r\n]+)`); re.MatchString(out) {
		if m := re.FindStringSubmatch(out); len(m) > 1 {
			nickname = strings.TrimSpace(m[1])
		}
	}
	h.reply(context.Background(), targetID, fmt.Sprintf("🎉 登录成功！\n账号【%s】Cookie 已更新并自动回写到系统配置中！", nickname),
		ReplyOptions{ReplyToID: qrReplyID(), Kind: "login", Level: "success", Title: "扫码登录成功"})
}

func (h *Handler) handlePhoneLogin(ctx context.Context, targetID, msgID, content string) {
	cfg := h.store.GetHostConfig()
	if cfg.NCMMExe == "" {
		h.replyText(ctx, targetID, ErrNoNcmmExe, msgID)
		return
	}

	phone, ctcode, mode, target, err := ParsePhoneArgs(content)
	if err != nil {
		h.replyText(ctx, targetID, `💡 手机验证码登录用法：
/phone <手机号> [main/文件名] [--ctcode 区号] [--mode ios|pc]

默认使用 iOS App 免滑块短信通道，支持海外区号！
示例:
• /phone 13800138000
• /phone 13800138000 main
• /phone 13800138000 fan1.json
• /phone +85298765432
• /phone 13800138000 --mode pc（遇 8860 新号注册或特殊风控时切换）`, msgID)
		return
	}

	modeLabel := "iOS 免滑块"
	if mode == "pc" {
		modeLabel = "PC 通道"
	}

	h.replyText(ctx, targetID, fmt.Sprintf("📲 正在通过【%s】向 +%d %s 发送短信验证码，请稍候...", modeLabel, ctcode, MaskPhone(phone)), msgID)

	cmdCtx, cancel := context.WithTimeout(context.Background(), 35*time.Second)
	defer cancel()

	cmd := exec.CommandContext(cmdCtx, cfg.NCMMExe,
		"login", "phone", phone,
		"--mode", mode,
		"--countrycode", strconv.FormatInt(ctcode, 10),
		"--send-only",
	)
	cmd.Dir = cfg.NCMMHome

	var outBuf, errBuf bytes.Buffer
	cmd.Stdout = &outBuf
	cmd.Stderr = &errBuf

	if err := cmd.Run(); err != nil {
		errInfo := CleanOutput(errBuf.String(), outBuf.String())
		hint := ""
		if strings.Contains(errInfo, "-462") || strings.Contains(errInfo, "风控") {
			if mode == "ios" {
				hint = "\n\n💡 提示：可尝试 /phone " + phone + " --mode pc，或使用 /login 扫码 / WebUI 滑块登录。"
			} else {
				hint = "\n\n💡 提示：可尝试 /login 扫码登录或在 WebUI 使用网页滑块模式。"
			}
		}
		h.replyText(ctx, targetID, fmt.Sprintf("❌ 发送短信验证码失败: %v\n%s%s", err, errInfo, hint), msgID)
		return
	}

	session := &PhoneLoginSession{
		SenderID:    targetID,
		Cellphone:   phone,
		CountryCode: ctcode,
		Mode:        mode,
		Target:      target,
		Step:        0,
		CreatedAt:   time.Now(),
		ExpiresAt:   time.Now().Add(5 * time.Minute),
	}
	h.phoneMu.Lock()
	h.phoneSessions[targetID] = session
	h.phoneMu.Unlock()

	targetDesc := ""
	if target != "" {
		targetDesc = fmt.Sprintf("\n（登录成功后将绑定至: %s）", target)
	}

	reply := fmt.Sprintf("📲 短信验证码已通过【%s】发送至 +%d %s！%s\n\n请直接回复收到的 4~6 位数字验证码（如直接发送 123456 或 /code 123456）。\n⏰ 验证码 5 分钟内有效，回复 /cancel 可随时取消。",
		modeLabel, ctcode, MaskPhone(phone), targetDesc)
	h.replyText(ctx, targetID, reply, msgID)
}

func (h *Handler) processPhoneSessionInput(ctx context.Context, targetID, msgID, content string) bool {
	h.phoneMu.Lock()
	session, ok := h.phoneSessions[targetID]
	if !ok {
		h.phoneMu.Unlock()
		return false
	}
	if time.Now().After(session.ExpiresAt) {
		delete(h.phoneSessions, targetID)
		h.phoneMu.Unlock()
		h.replyText(ctx, targetID, "⏰ 手机验证码登录会话已超时失效，请重新发送 /phone 发起登录。", msgID)
		return false
	}
	h.phoneMu.Unlock()

	trimmed := strings.TrimSpace(content)
	lower := strings.ToLower(trimmed)

	if lower == "/cancel" || lower == "cancel" || lower == "取消" {
		h.phoneMu.Lock()
		delete(h.phoneSessions, targetID)
		h.phoneMu.Unlock()
		h.replyText(ctx, targetID, "🛑 已取消本次手机验证码登录。", msgID)
		return true
	}

	if strings.HasPrefix(lower, "/") && !strings.HasPrefix(lower, "/code") && !strings.HasPrefix(lower, "/name") {
		if strings.HasPrefix(lower, "/phone") || strings.HasPrefix(lower, "/login") {
			h.phoneMu.Lock()
			delete(h.phoneSessions, targetID)
			h.phoneMu.Unlock()
		}
		return false
	}

	if session.Step == 0 {
		captcha := trimmed
		if strings.HasPrefix(lower, "/code ") {
			captcha = strings.TrimSpace(trimmed[6:])
		} else if strings.HasPrefix(lower, "code ") {
			captcha = strings.TrimSpace(trimmed[5:])
		}
		if len(captcha) < 4 || len(captcha) > 8 {
			return false
		}
		h.handlePhoneVerifyCaptcha(ctx, targetID, msgID, session, captcha)
		return true
	}

	if session.Step == 1 {
		nickname := trimmed
		if strings.HasPrefix(lower, "/name ") {
			nickname = strings.TrimSpace(trimmed[6:])
		} else if strings.HasPrefix(lower, "name ") {
			nickname = strings.TrimSpace(trimmed[5:])
		}
		if nickname == "" {
			h.replyText(ctx, targetID, "⚠️ 昵称不能为空，请回复希望设置的新账号昵称（或回复 /cancel 取消）。", msgID)
			return true
		}
		h.handlePhoneSubmitNickname(ctx, targetID, msgID, session, nickname)
		return true
	}

	return false
}

func (h *Handler) handlePhoneVerifyCaptcha(ctx context.Context, targetID, msgID string, session *PhoneLoginSession, captcha string) {
	cfg := h.store.GetHostConfig()
	h.replyText(ctx, targetID, "⏳ 正在校验验证码并登录网易云音乐，请稍候...", msgID)

	args := []string{
		"login", "phone", session.Cellphone,
		"--mode", session.Mode,
		"--countrycode", strconv.FormatInt(session.CountryCode, 10),
		"--captcha", captcha,
		"--json-result",
	}
	args = appendLoginTargetArgs(args, session.Target)

	cmdCtx, cancel := context.WithTimeout(context.Background(), 1*time.Minute)
	defer cancel()

	cmd := exec.CommandContext(cmdCtx, cfg.NCMMExe, args...)
	cmd.Dir = cfg.NCMMHome

	var outBuf, errBuf bytes.Buffer
	cmd.Stdout = &outBuf
	cmd.Stderr = &errBuf

	err := cmd.Run()
	outStr := outBuf.String()
	errStr := errBuf.String()
	combinedOut := outStr + "\n" + errStr

	// 8860 二次放号 / 新号注册：仅 pc 模式支持 --nickname 注册
	if strings.Contains(combinedOut, "8860") || strings.Contains(combinedOut, "二次放号") {
		if session.Mode == "pc" {
			session.Step = 1
			session.Captcha = captcha
			session.ExpiresAt = time.Now().Add(5 * time.Minute)
			h.replyText(ctx, targetID, "⚠️ 检测到该号码为未注册新号或二次放号，请直接回复希望设置的新账号昵称（如直接发送 听歌达人 或 /name 听歌达人）。", msgID)
			return
		}
		h.phoneMu.Lock()
		delete(h.phoneSessions, targetID)
		h.phoneMu.Unlock()
		h.replyText(ctx, targetID, fmt.Sprintf("⚠️ 检测到该号码触发 8860（新号注册/二次放号），当前 iOS 模式不支持注册新号。\n请改用 PC 模式重新发起：\n/phone %s --mode pc", session.Cellphone), msgID)
		return
	}

	h.phoneMu.Lock()
	delete(h.phoneSessions, targetID)
	h.phoneMu.Unlock()

	if err != nil {
		clean := CleanOutput(errStr, outStr)
		hint := ""
		if session.Mode == "ios" && (strings.Contains(clean, "8810") || strings.Contains(clean, "8820") || strings.Contains(clean, "8830") || strings.Contains(clean, "-462")) {
			hint = fmt.Sprintf("\n\n💡 建议改用：/phone %s --mode pc 或 /login 扫码登录。", session.Cellphone)
		}
		h.replyText(ctx, targetID, fmt.Sprintf("❌ 登录失败: %v\n%s%s", err, clean, hint), msgID)
		return
	}

	res, ok := ParseLoginResult(outStr)
	if !ok || res.UID == 0 {
		h.replyText(ctx, targetID, "🎉 登录命令已执行完成:\n"+CleanOutput(outStr, errStr), msgID)
		return
	}

	accType := "【辅助账号】"
	if res.Main {
		accType = "【主账号】"
	}
	reply := fmt.Sprintf("🎉 手机验证码登录成功！\n------------------------\n身份类型: %s\n用户昵称: %s\n用户 UID: %d\n落盘位置: %s",
		accType, res.Nickname, res.UID, res.AccountPath)
	h.reply(ctx, targetID, reply, ReplyOptions{ReplyToID: msgID, Kind: "phone", Level: "success", Title: "手机验证码登录成功"})
}

func (h *Handler) handlePhoneSubmitNickname(ctx context.Context, targetID, msgID string, session *PhoneLoginSession, nickname string) {
	cfg := h.store.GetHostConfig()
	h.replyText(ctx, targetID, fmt.Sprintf("⏳ 正在为手机号注册新账号（昵称: %s），请稍候...", nickname), msgID)

	args := []string{
		"login", "phone", session.Cellphone,
		"--mode", "pc",
		"--countrycode", strconv.FormatInt(session.CountryCode, 10),
		"--captcha", session.Captcha,
		"--nickname", nickname,
		"--json-result",
	}
	args = appendLoginTargetArgs(args, session.Target)

	cmdCtx, cancel := context.WithTimeout(context.Background(), 1*time.Minute)
	defer cancel()

	cmd := exec.CommandContext(cmdCtx, cfg.NCMMExe, args...)
	cmd.Dir = cfg.NCMMHome

	var outBuf, errBuf bytes.Buffer
	cmd.Stdout = &outBuf
	cmd.Stderr = &errBuf

	err := cmd.Run()
	outStr := outBuf.String()
	errStr := errBuf.String()

	h.phoneMu.Lock()
	delete(h.phoneSessions, targetID)
	h.phoneMu.Unlock()

	if err != nil {
		h.replyText(ctx, targetID, fmt.Sprintf("❌ 注册新账号失败: %v\n%s", err, CleanOutput(errStr, outStr)), msgID)
		return
	}

	res, ok := ParseLoginResult(outStr)
	if !ok || res.UID == 0 {
		h.replyText(ctx, targetID, "🎉 注册命令已完成:\n"+CleanOutput(outStr, errStr), msgID)
		return
	}

	accType := "【辅助账号】"
	if res.Main {
		accType = "【主账号】"
	}
	reply := fmt.Sprintf("🎉 手机新账号注册并登录成功！\n------------------------\n身份类型: %s\n用户昵称: %s\n用户 UID: %d\n落盘位置: %s",
		accType, res.Nickname, res.UID, res.AccountPath)
	h.reply(ctx, targetID, reply, ReplyOptions{ReplyToID: msgID, Kind: "phone", Level: "success", Title: "手机新账号注册成功"})
}

func appendLoginTargetArgs(args []string, target string) []string {
	if target == "" {
		return args
	}
	if strings.EqualFold(target, "main") || target == "主" || target == "主账号" {
		return append(args, "--main")
	}
	if !strings.HasSuffix(strings.ToLower(target), ".json") {
		target += ".json"
	}
	return append(args, "-o", target)
}

func (h *Handler) handleCancelSession(ctx context.Context, targetID, msgID string) {
	canceledPhone := false
	h.phoneMu.Lock()
	if _, exists := h.phoneSessions[targetID]; exists {
		delete(h.phoneSessions, targetID)
		canceledPhone = true
	}
	h.phoneMu.Unlock()

	canceledQR := false
	h.loginMu.Lock()
	if h.isLogining && h.loginCancel != nil {
		h.loginCancel()
		canceledQR = true
	}
	h.loginMu.Unlock()

	switch {
	case canceledPhone && canceledQR:
		h.replyText(ctx, targetID, "🛑 已取消正在进行中的手机验证码与扫码登录会话。", msgID)
	case canceledPhone:
		h.replyText(ctx, targetID, "🛑 已取消正在进行中的手机验证码登录会话。", msgID)
	case canceledQR:
		h.replyText(ctx, targetID, "🛑 已发送取消信号，正在结束当前扫码登录会话。", msgID)
	default:
		h.replyText(ctx, targetID, "ℹ️ 当前没有进行中的登录会话。（如需中止后台任务请发送 /stop）", msgID)
	}
}

func resolveUserAccountArg(ncmmHome, raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	if strings.EqualFold(raw, "main") || raw == "主账号" || raw == "主" {
		if cfgPath := FindHostConfigPath(ncmmHome); cfgPath != "" {
			if mainAcc, _, err := parseHostAccounts(cfgPath, ncmmHome); err == nil && mainAcc.Path != "" {
				return ResolveAccountPath(ncmmHome, mainAcc.Path)
			}
		}
		return ResolveAccountPath(ncmmHome, "cookie.json")
	}
	if !strings.HasSuffix(strings.ToLower(raw), ".json") && !FileExists(raw) {
		raw += ".json"
	}
	return ResolveAccountPath(ncmmHome, raw)
}

// ParsePhoneArgs 解析 /phone 指令参数（支持 +区号、--ctcode、--mode ios|pc、main/文件名）。
func ParsePhoneArgs(content string) (phone string, ctcode int64, mode string, target string, err error) {
	ctcode = 86
	mode = "ios"
	content = strings.TrimSpace(content)
	var rest string
	lower := strings.ToLower(content)
	if strings.HasPrefix(lower, "/login phone") {
		rest = strings.TrimSpace(content[len("/login phone"):])
	} else if strings.HasPrefix(lower, "/phone") {
		rest = strings.TrimSpace(content[len("/phone"):])
	} else {
		rest = content
	}

	parts := strings.Fields(rest)
	if len(parts) == 0 {
		return "", 0, "", "", fmt.Errorf("请输入手机号码，例如: /phone 13800138000")
	}

	rawPhone := parts[0]
	if strings.HasPrefix(rawPhone, "+") {
		trimmed := strings.TrimPrefix(rawPhone, "+")
		if strings.HasPrefix(trimmed, "86") && len(trimmed) > 8 {
			ctcode = 86
			phone = trimmed[2:]
		} else if strings.HasPrefix(trimmed, "852") && len(trimmed) > 6 {
			ctcode = 852
			phone = trimmed[3:]
		} else if strings.HasPrefix(trimmed, "853") && len(trimmed) > 6 {
			ctcode = 853
			phone = trimmed[3:]
		} else if strings.HasPrefix(trimmed, "886") && len(trimmed) > 6 {
			ctcode = 886
			phone = trimmed[3:]
		} else if strings.HasPrefix(trimmed, "1") && len(trimmed) > 7 {
			ctcode = 1
			phone = trimmed[1:]
		} else {
			phone = trimmed
		}
	} else {
		phone = rawPhone
	}

	phone = strings.ReplaceAll(phone, "-", "")
	phone = strings.ReplaceAll(phone, " ", "")

	for i := 1; i < len(parts); i++ {
		arg := parts[i]
		lowerArg := strings.ToLower(arg)
		switch {
		case lowerArg == "--ctcode" || lowerArg == "--countrycode" || lowerArg == "-c":
			if i+1 < len(parts) {
				if cc, e := strconv.ParseInt(parts[i+1], 10, 64); e == nil && cc > 0 {
					ctcode = cc
				}
				i++
			}
		case lowerArg == "--mode" || lowerArg == "-m":
			if i+1 < len(parts) {
				m := strings.ToLower(strings.TrimSpace(parts[i+1]))
				if m == "ios" || m == "pc" {
					mode = m
				} else if m == "web" {
					return "", 0, "", "", fmt.Errorf("聊天机器人不支持 --mode web（需本机滑块页），请使用 ios 或 pc")
				}
				i++
			}
		case strings.HasPrefix(lowerArg, "--mode="):
			m := strings.TrimPrefix(lowerArg, "--mode=")
			if m == "ios" || m == "pc" {
				mode = m
			} else if m == "web" {
				return "", 0, "", "", fmt.Errorf("聊天机器人不支持 --mode web（需本机滑块页），请使用 ios 或 pc")
			}
		case lowerArg == "ios" || lowerArg == "pc":
			mode = lowerArg
		case lowerArg == "main" || arg == "主" || arg == "主账号":
			target = "main"
		case strings.HasSuffix(lowerArg, ".json"):
			target = arg
		default:
			if cc, e := strconv.ParseInt(arg, 10, 64); e == nil && len(arg) <= 4 {
				ctcode = cc
			} else {
				target = arg
			}
		}
	}

	if len(phone) < 5 {
		return "", 0, "", "", fmt.Errorf("手机号码格式不正确: %s", phone)
	}
	return phone, ctcode, mode, target, nil
}

func IsCookieString(s string) bool {
	upper := strings.ToUpper(s)
	return strings.Contains(upper, "MUSIC_U") ||
		strings.Contains(upper, "MUSIC_A_T") ||
		strings.Contains(upper, "_NTES_NUID") ||
		strings.Contains(upper, "__CSRF") ||
		strings.Contains(upper, "P_INFO=")
}

func ParseCookieInput(content string) (alias string, cookieStr string) {
	content = strings.TrimSpace(content)
	if strings.HasPrefix(strings.ToLower(content), "/cookie") {
		rest := strings.TrimSpace(content[7:])
		parts := strings.Fields(rest)
		if len(parts) >= 2 && !strings.Contains(parts[0], "=") {
			alias = parts[0]
			cookieStr = strings.TrimSpace(rest[len(alias):])
			return alias, cookieStr
		}
		return "", rest
	}
	return "", content
}

func MaskPhone(phone string) string {
	if len(phone) >= 7 {
		return phone[:3] + "****" + phone[len(phone)-4:]
	}
	return phone
}

func SplitCommandArgs(s string) ([]string, error) {
	var args []string
	var current strings.Builder
	inDoubleQuotes := false
	inSingleQuotes := false
	escaped := false

	for _, r := range s {
		if escaped {
			current.WriteRune(r)
			escaped = false
			continue
		}
		if r == '\\' {
			escaped = true
			continue
		}
		if r == '"' && !inSingleQuotes {
			inDoubleQuotes = !inDoubleQuotes
			continue
		}
		if r == '\'' && !inDoubleQuotes {
			inSingleQuotes = !inSingleQuotes
			continue
		}
		if (r == ' ' || r == '\t') && !inDoubleQuotes && !inSingleQuotes {
			if current.Len() > 0 {
				args = append(args, current.String())
				current.Reset()
			}
			continue
		}
		current.WriteRune(r)
	}
	if inDoubleQuotes || inSingleQuotes {
		return nil, fmt.Errorf("命令行引号未闭合")
	}
	if current.Len() > 0 {
		args = append(args, current.String())
	}
	return args, nil
}

var ansiRegex = regexp.MustCompile(`\x1b\[[0-9;]*[a-zA-Z]`)

func StripAnsi(str string) string {
	return ansiRegex.ReplaceAllString(str, "")
}

func GetLastLines(str string, n int) string {
	str = strings.ReplaceAll(str, "\r\n", "\n")
	lines := strings.Split(strings.TrimRight(str, "\n"), "\n")
	if len(lines) <= n {
		return strings.Join(lines, "\n")
	}
	return strings.Join(lines[len(lines)-n:], "\n")
}

func ParseLoginResult(out string) (LoginJSONResult, bool) {
	var res LoginJSONResult
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		line = strings.TrimPrefix(line, "NCMM_LOGIN_RESULT")
		line = strings.TrimSpace(line)
		if idx := strings.Index(line, "{"); idx >= 0 && strings.HasSuffix(line, "}") {
			if json.Unmarshal([]byte(line[idx:]), &res) == nil && res.UID > 0 {
				return res, true
			}
		}
	}
	return res, false
}

func CleanOutput(primary, fallback string) string {
	s := strings.TrimSpace(primary)
	if s == "" {
		s = strings.TrimSpace(fallback)
	}
	s = StripAnsi(s)
	return truncateOutput(s, 600)
}

func truncateOutput(s string, maxRunes int) string {
	runes := []rune(s)
	if len(runes) <= maxRunes {
		return s
	}
	return string(runes[:maxRunes]) + "\n...(输出过长已截断)"
}

func truncateForLog(s string, maxRunes int) string {
	s = strings.ReplaceAll(s, "\n", " ")
	runes := []rune(s)
	if len(runes) <= maxRunes {
		return s
	}
	return string(runes[:maxRunes]) + "..."
}

func stripBotMentionPrefix(content string) string {
	if !strings.HasPrefix(content, "/") {
		return content
	}
	fields := strings.Fields(content)
	if len(fields) == 0 {
		return content
	}
	cmd := fields[0]
	if atIdx := strings.Index(cmd, "@"); atIdx > 0 {
		newCmd := cmd[:atIdx]
		return newCmd + content[len(cmd):]
	}
	return content
}
