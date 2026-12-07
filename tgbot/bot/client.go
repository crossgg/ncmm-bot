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
	c.token = strings.TrimSpace(token)
	c.apiHost = normalizeAPIHost(apiHost)
	c.proxyURL = strings.TrimSpace(proxyURL)
	c.httpCli = buildHTTPClient(c.proxyURL, 25*time.Second)
	c.pollCli = buildHTTPClient(c.proxyURL, 45*time.Second)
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

func buildHTTPClient(proxyURL string, timeout time.Duration) *http.Client {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	if proxyURL != "" {
		if u, err := neturl.Parse(proxyURL); err == nil {
			tr.Proxy = http.ProxyURL(u)
		}
	}
	return &http.Client{
		Transport: tr,
		Timeout:   timeout,
	}
}

func (c *Client) endpoint(method string) (string, *http.Client, error) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.token == "" {
		return "", nil, fmt.Errorf("Telegram Bot Token 未配置")
	}
	return fmt.Sprintf("%s/bot%s/%s", c.apiHost, c.token, method), c.httpCli, nil
}

func (c *Client) pollEndpoint(method string) (string, *http.Client, error) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.token == "" {
		return "", nil, fmt.Errorf("Telegram Bot Token 未配置")
	}
	return fmt.Sprintf("%s/bot%s/%s", c.apiHost, c.token, method), c.pollCli, nil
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
		{Command: "bind", Description: "一键绑定当前账号为管理员"},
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
