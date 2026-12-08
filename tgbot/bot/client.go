package bot

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	neturl "net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

const DefaultAPIHost = "https://api.telegram.org"

type Client struct {
	mu       sync.RWMutex
	token    string
	apiHost  string
	proxyURL string
	proxyErr error
	httpCli  *http.Client
	pollCli  *http.Client
}

func NewClient(token, apiHost, proxyURL string) *Client {
	c := &Client{}
	c.UpdateConfig(token, apiHost, proxyURL)
	return c
}

func (c *Client) UpdateConfig(token, apiHost, proxyURL string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.token = normalizeBotToken(token)
	c.apiHost = normalizeAPIHost(apiHost)
	normProxy, parsedProxy, err := normalizeProxyURL(proxyURL)
	c.proxyURL = normProxy
	c.proxyErr = err
	c.httpCli = buildHTTPClient(parsedProxy, 25*time.Second)
	c.pollCli = buildHTTPClient(parsedProxy, 45*time.Second)
}

func normalizeBotToken(raw string) string {
	s := strings.TrimSpace(raw)
	// 兼容误复制的 "bot123456:ABC..." 前缀
	if len(s) > 4 && strings.EqualFold(s[:3], "bot") && s[3] >= '0' && s[3] <= '9' && strings.Contains(s, ":") {
		s = s[3:]
	}
	return s
}

func normalizeAPIHost(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return DefaultAPIHost
	}
	if !strings.HasPrefix(raw, "http://") && !strings.HasPrefix(raw, "https://") {
		raw = "https://" + raw
	}
	return strings.TrimRight(raw, "/")
}

func normalizeProxyURL(raw string) (string, *neturl.URL, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", nil, nil
	}
	if !strings.Contains(s, "://") {
		s = "http://" + s
	}
	u, err := neturl.Parse(s)
	if err != nil || u.Host == "" {
		return s, nil, fmt.Errorf("代理地址格式无效 (%q)，请填写如 socks5://127.0.0.1:7891 或 http://127.0.0.1:7890", raw)
	}
	switch strings.ToLower(u.Scheme) {
	case "http", "https", "socks5", "socks5h":
		return u.String(), u, nil
	default:
		return s, nil, fmt.Errorf("不支持的代理协议 %q，仅支持 socks5://、http://、https://", u.Scheme)
	}
}

func buildHTTPClient(parsedProxy *neturl.URL, timeout time.Duration) *http.Client {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	if parsedProxy != nil {
		tr.Proxy = http.ProxyURL(parsedProxy)
	}
	return &http.Client{
		Transport: tr,
		Timeout:   timeout,
	}
}

func (c *Client) endpoint(method string) (string, *http.Client, error) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.proxyErr != nil {
		return "", nil, c.proxyErr
	}
	if c.token == "" {
		return "", nil, fmt.Errorf("Telegram Bot Token 未配置")
	}
	return fmt.Sprintf("%s/bot%s/%s", c.apiHost, c.token, method), c.httpCli, nil
}

func (c *Client) pollEndpoint(method string) (string, *http.Client, error) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.proxyErr != nil {
		return "", nil, c.proxyErr
	}
	if c.token == "" {
		return "", nil, fmt.Errorf("Telegram Bot Token 未配置")
	}
	return fmt.Sprintf("%s/bot%s/%s", c.apiHost, c.token, method), c.pollCli, nil
}

// FormatFriendlyError 将常见 Telegram API / 网络错误补充为易于排查的中文提示。
func FormatFriendlyError(err error) string {
	if err == nil {
		return ""
	}
	msg := err.Error()
	lower := strings.ToLower(msg)
	switch {
	case strings.Contains(lower, "bot can't initiate conversation"):
		return msg + "（提示：Telegram 规定用户必须先在客户端打开该机器人点一次 Start，机器人才能主动发送消息）"
	case strings.Contains(lower, "chat not found"):
		return msg + "（提示：请确认填写的是纯数字 Chat ID 而非 @用户名，且已先在 Telegram 中对该机器人点过 Start）"
	case strings.Contains(lower, "unauthorized") || strings.Contains(lower, "(401)"):
		return msg + "（提示：Bot Token 无效，请核对 @BotFather 给出的完整 Token）"
	case strings.Contains(lower, "conflict") || strings.Contains(lower, "(409)"):
		return msg + "（提示：存在其他实例正在拉取同一 Bot 消息或旧 Webhook 冲突）"
	default:
		return msg
	}
}

type apiResponse struct {
	OK          bool            `json:"ok"`
	Result      json.RawMessage `json:"result"`
	ErrorCode   int             `json:"error_code"`
	Description string          `json:"description"`
}

func (c *Client) doJSON(ctx context.Context, usePollClient bool, method string, payload any, out any) error {
	var u string
	var cli *http.Client
	var err error
	if usePollClient {
		u, cli, err = c.pollEndpoint(method)
	} else {
		u, cli, err = c.endpoint(method)
	}
	if err != nil {
		return err
	}

	var bodyReader io.Reader
	if payload != nil {
		b, err := json.Marshal(payload)
		if err != nil {
			return err
		}
		bodyReader = bytes.NewReader(b)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, bodyReader)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := cli.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4*1024*1024))
	if err != nil {
		return err
	}

	var ar apiResponse
	if err := json.Unmarshal(raw, &ar); err != nil {
		return fmt.Errorf("Telegram API %s 返回异常 (HTTP %d): %s", method, resp.StatusCode, string(raw))
	}
	if !ar.OK {
		return fmt.Errorf("Telegram API %s 错误 (%d): %s", method, ar.ErrorCode, ar.Description)
	}
	if out != nil && len(ar.Result) > 0 {
		if err := json.Unmarshal(ar.Result, out); err != nil {
			return fmt.Errorf("解析 Telegram API %s 结果失败: %w", method, err)
		}
	}
	return nil
}

type User struct {
	ID        int64  `json:"id"`
	IsBot     bool   `json:"is_bot"`
	FirstName string `json:"first_name"`
	Username  string `json:"username"`
}

type Chat struct {
	ID   int64  `json:"id"`
	Type string `json:"type"`
}

type Document struct {
	FileID   string `json:"file_id"`
	FileName string `json:"file_name"`
	FileSize int64  `json:"file_size"`
}

type Message struct {
	MessageID int64     `json:"message_id"`
	From      *User     `json:"from,omitempty"`
	Chat      Chat      `json:"chat"`
	Date      int64     `json:"date"`
	Text      string    `json:"text,omitempty"`
	Caption   string    `json:"caption,omitempty"`
	Document  *Document `json:"document,omitempty"`
}

type CallbackQuery struct {
	ID      string   `json:"id"`
	From    User     `json:"from"`
	Message *Message `json:"message,omitempty"`
	Data    string   `json:"data,omitempty"`
}

type Update struct {
	UpdateID      int64          `json:"update_id"`
	Message       *Message       `json:"message,omitempty"`
	CallbackQuery *CallbackQuery `json:"callback_query,omitempty"`
}

type InlineKeyboardButton struct {
	Text         string `json:"text"`
	URL          string `json:"url,omitempty"`
	CallbackData string `json:"callback_data,omitempty"`
}

type InlineKeyboardMarkup struct {
	InlineKeyboard [][]InlineKeyboardButton `json:"inline_keyboard"`
}

type BotCommand struct {
	Command     string `json:"command"`
	Description string `json:"description"`
}

func (c *Client) GetMe(ctx context.Context) (*User, error) {
	var u User
	if err := c.doJSON(ctx, false, "getMe", nil, &u); err != nil {
		return nil, err
	}
	return &u, nil
}

func (c *Client) DeleteWebhook(ctx context.Context, dropPending bool) error {
	return c.doJSON(ctx, false, "deleteWebhook", map[string]any{
		"drop_pending_updates": dropPending,
	}, nil)
}

func (c *Client) SetMyCommands(ctx context.Context) error {
	cmds := []BotCommand{
		{Command: "help", Description: "查看功能菜单与快捷按钮"},
		{Command: "status", Description: "查看宿主版本、账号与运行状态"},
		{Command: "run", Description: "立即执行批量或单项打卡任务"},
		{Command: "yunbei", Description: "独立执行云贝中心任务"},
		{Command: "rank", Description: "查询听歌总数、周榜与最近播放"},
		{Command: "login", Description: "扫码/链接登录（附带二维码图片）"},
		{Command: "phone", Description: "手机验证码登录（默认 iOS 免滑块）"},
		{Command: "cookie", Description: "粘贴 Cookie 自动识别更新账号"},
		{Command: "exec", Description: "远程执行任意 ncmm 子命令"},
		{Command: "log", Description: "查看实时或最近一次执行日志"},
		{Command: "stop", Description: "中止当前正在后台运行的任务"},
		{Command: "update", Description: "检查或应用 ncmm 宿主更新"},
		{Command: "cancel", Description: "取消进行中的登录会话"},
		{Command: "myid", Description: "查看当前 Chat ID"},
	}
	return c.doJSON(ctx, false, "setMyCommands", map[string]any{"commands": cmds}, nil)
}

func (c *Client) GetUpdates(ctx context.Context, offset int64, timeoutSec int) ([]Update, error) {
	if timeoutSec <= 0 {
		timeoutSec = 25
	}
	payload := map[string]any{
		"offset":          offset,
		"timeout":         timeoutSec,
		"allowed_updates": []string{"message", "callback_query"},
	}
	var updates []Update
	if err := c.doJSON(ctx, true, "getUpdates", payload, &updates); err != nil {
		return nil, err
	}
	return updates, nil
}

func (c *Client) SendMessage(ctx context.Context, chatID, text string, parseMode string, markup *InlineKeyboardMarkup, replyToMsgID string) error {
	chunks := splitMessageChunks(text, 3900)
	for i, chunk := range chunks {
		req := map[string]any{
			"chat_id":                  chatID,
			"text":                     chunk,
			"disable_web_page_preview": true,
		}
		if parseMode != "" {
			req["parse_mode"] = parseMode
		}
		if i == 0 && replyToMsgID != "" {
			if id, err := strconv.ParseInt(replyToMsgID, 10, 64); err == nil && id > 0 {
				req["reply_to_message_id"] = id
			}
		}
		// 仅在最后一片附带内联键盘按钮
		if i == len(chunks)-1 && markup != nil {
			req["reply_markup"] = markup
		}
		if err := c.doJSON(ctx, false, "sendMessage", req, nil); err != nil {
			// HTML 语法容错回退纯文本
			if parseMode != "" {
				delete(req, "parse_mode")
				if err2 := c.doJSON(ctx, false, "sendMessage", req, nil); err2 == nil {
					continue
				}
			}
			return err
		}
	}
	return nil
}

func (c *Client) EditMessageText(ctx context.Context, chatID, messageID, text, parseMode string, markup *InlineKeyboardMarkup) error {
	msgIDInt, err := strconv.ParseInt(messageID, 10, 64)
	if err != nil || msgIDInt <= 0 {
		return fmt.Errorf("invalid message_id: %s", messageID)
	}
	runes := []rune(text)
	if len(runes) > 3950 {
		text = string(runes[:3950]) + "\n...(已截断)"
	}
	req := map[string]any{
		"chat_id":                  chatID,
		"message_id":               msgIDInt,
		"text":                     text,
		"disable_web_page_preview": true,
	}
	if parseMode != "" {
		req["parse_mode"] = parseMode
	}
	if markup != nil {
		req["reply_markup"] = markup
	}
	err = c.doJSON(ctx, false, "editMessageText", req, nil)
	if err != nil && strings.Contains(strings.ToLower(err.Error()), "message is not modified") {
		return nil
	}
	return err
}

func (c *Client) SendPhoto(ctx context.Context, chatID string, imgBytes []byte, filename, caption string, markup *InlineKeyboardMarkup, replyToMsgID string) error {
	u, cli, err := c.endpoint("sendPhoto")
	if err != nil {
		return err
	}

	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	_ = mw.WriteField("chat_id", chatID)
	if caption != "" {
		_ = mw.WriteField("caption", caption)
	}
	if replyToMsgID != "" {
		if id, e := strconv.ParseInt(replyToMsgID, 10, 64); e == nil && id > 0 {
			_ = mw.WriteField("reply_to_message_id", strconv.FormatInt(id, 10))
		}
	}
	if markup != nil {
		if mb, e := json.Marshal(markup); e == nil {
			_ = mw.WriteField("reply_markup", string(mb))
		}
	}
	if filename == "" {
		filename = "qrcode.png"
	}
	fw, err := mw.CreateFormFile("photo", filename)
	if err != nil {
		return err
	}
	if _, err := fw.Write(imgBytes); err != nil {
		return err
	}
	if err := mw.Close(); err != nil {
		return err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, &buf)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())

	resp, err := cli.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1024*1024))
	var ar apiResponse
	if err := json.Unmarshal(raw, &ar); err != nil {
		return fmt.Errorf("sendPhoto 返回异常 (HTTP %d): %s", resp.StatusCode, string(raw))
	}
	if !ar.OK {
		return fmt.Errorf("sendPhoto 错误 (%d): %s", ar.ErrorCode, ar.Description)
	}
	return nil
}

func (c *Client) AnswerCallbackQuery(ctx context.Context, callbackID, text string) error {
	if callbackID == "" {
		return nil
	}
	req := map[string]any{"callback_query_id": callbackID}
	if text != "" {
		req["text"] = text
	}
	return c.doJSON(ctx, false, "answerCallbackQuery", req, nil)
}

func (c *Client) DownloadFile(ctx context.Context, fileID string) ([]byte, error) {
	var f struct {
		FilePath string `json:"file_path"`
	}
	if err := c.doJSON(ctx, false, "getFile", map[string]any{"file_id": fileID}, &f); err != nil {
		return nil, err
	}
	if f.FilePath == "" {
		return nil, fmt.Errorf("getFile 返回空 file_path")
	}

	c.mu.RLock()
	fileURL := fmt.Sprintf("%s/file/bot%s/%s", c.apiHost, c.token, f.FilePath)
	cli := c.httpCli
	c.mu.RUnlock()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, fileURL, nil)
	if err != nil {
		return nil, err
	}
	resp, err := cli.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("下载文件返回 HTTP %d", resp.StatusCode)
	}
	return io.ReadAll(io.LimitReader(resp.Body, 1024*1024))
}

func splitMessageChunks(text string, limit int) []string {
	runes := []rune(text)
	if len(runes) <= limit {
		return []string{text}
	}
	var chunks []string
	for len(runes) > 0 {
		if len(runes) <= limit {
			chunks = append(chunks, string(runes))
			break
		}
		cut := limit
		for i := limit; i > limit/2; i-- {
			if runes[i-1] == '\n' {
				cut = i
				break
			}
		}
		chunks = append(chunks, string(runes[:cut]))
		runes = runes[cut:]
	}
	return chunks
}
